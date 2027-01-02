package kb

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/pya-h/JobMate/internal/applog"
	"github.com/pya-h/JobMate/internal/compute"
	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/pdfextract"
	"github.com/pya-h/JobMate/internal/ports"
)

const CompiledSchemaVersion uint32 = 2

type AnswerBankItem = domain.AnswerBankEntry

type CompileResult struct {
	Compiled        domain.CompiledKB
	AnswerBank      []AnswerBankItem
	Preferences     []string
	FilesScanned    int
	FilesRehashed   int
	ChunksTotal     int
	ChunksReused    int
	ChunksReparsed  int
	WarmLoad        bool
	DurationMs      int64
	CompiledKBPath  string
	UnchangedHashes bool
}

// Compile incrementally hashes kbDir (.md/.html/.txt, skipping kb/imports/),
// reuses unchanged chunks from previous compiled_kb.json, extracts VoiceProfile
// and AnswerBank entries, and writes state/compiled_kb.json atomically.
func Compile(ctx context.Context, kbDir, stateDir string, parser ports.KBChunkParser) (CompileResult, error) {
	start := time.Now()
	if parser == nil {
		parser = compute.NewKBChunkParser()
	}
	compiledPath := filepath.Join(stateDir, "compiled_kb.json")
	prev, hasPrev := loadCompiledIfPresent(compiledPath)

	rawFiles, fileHashes, err := walkKBFiles(ctx, kbDir)
	if err != nil {
		return CompileResult{}, err
	}

	// Fast warm path: when every file path and BLAKE3 hash matches compiled_kb.json
	// and the schema version matches, skip chunking and parsing.
	if hasPrev && prev.SchemaVersion == CompiledSchemaVersion && mapsEqual(prev.SourceHashes, fileHashes) {
		chunksTotal := len(prev.ChunkHashes)
		return CompileResult{
			Compiled:        prev,
			AnswerBank:      prev.AnswerBank,
			Preferences:     prev.Preferences,
			FilesScanned:    len(rawFiles),
			FilesRehashed:   0,
			ChunksTotal:     chunksTotal,
			ChunksReused:    chunksTotal,
			ChunksReparsed:  0,
			WarmLoad:        true,
			UnchangedHashes: true,
			DurationMs:      time.Since(start).Milliseconds(),
			CompiledKBPath:  compiledPath,
		}, nil
	}

	changedFiles := 0
	for _, f := range rawFiles {
		if !hasPrev || prev.SourceHashes[f.RelPath] != fileHashes[f.RelPath] {
			changedFiles++
		}
	}

	chunks, err := parser.ParseKBFiles(ctx, rawFiles)
	if err != nil {
		return CompileResult{}, fmt.Errorf("parse kb chunks: %w", err)
	}

	chunkHashes := make(map[string]string, len(chunks))
	reused := 0
	reparsed := 0
	for _, ch := range chunks {
		chunkHashes[ch.ChunkID] = ch.HashHex
		if hasPrev && prev.ChunkHashes[ch.ChunkID] == ch.HashHex {
			reused++
		} else {
			reparsed++
		}
	}

	compiled := domain.CompiledKB{
		SchemaVersion: CompiledSchemaVersion,
		CompiledAt:    time.Now().UTC(),
		SourceHashes:  fileHashes,
		ChunkHashes:   chunkHashes,
	}
	answerBank := make([]AnswerBankItem, 0)
	preferences := make([]string, 0)
	voiceSamples := make([]string, 0)

	// Process profile.md chunks last so explicit user edits in profile.md win
	// over incidental mentions in other KB docs while still allowing other files
	// to fill empty fields or untouched starter placeholders.
	orderedChunks := make([]ports.KBChunk, len(chunks))
	copy(orderedChunks, chunks)
	sort.SliceStable(orderedChunks, func(i, j int) bool {
		pi := strings.EqualFold(orderedChunks[i].RelPath, ProfileFile)
		pj := strings.EqualFold(orderedChunks[j].RelPath, ProfileFile)
		if pi != pj {
			return !pi && pj
		}
		return false
	})

	for _, ch := range orderedChunks {
		prov := domain.Provenance{File: ch.RelPath, LineStart: ch.LineStart, LineEnd: ch.LineEnd}
		body := string(ch.Body)
		heading := canonicalHeading(ch.Heading)

		switch heading {
		case "identity":
			parseIdentity(&compiled.Identity, body)
			extractInlineIdentityHints(&compiled.Identity, body)
		case "links":
			parseLinks(&compiled.Identity.Links, body)
		case "skills":
			compiled.Skills = append(compiled.Skills, parseSkills(body)...)
		case "experience":
			exps, stories := parseExperience(body, prov)
			compiled.Experiences = append(compiled.Experiences, exps...)
			compiled.STARStories = append(compiled.STARStories, stories...)
		case "projects":
			compiled.Projects = append(compiled.Projects, parseProjects(body, prov)...)
		case "proud projects":
			pp := parseProudProjects(body, prov)
			compiled.ProudProjects = append(compiled.ProudProjects, pp...)
			for _, item := range pp {
				if item.Status != domain.ItemAutoMined {
					voiceSamples = append(voiceSamples, item.Summary)
				}
			}
		case "complex problems":
			sp := parseSolvedProblems(body, prov)
			compiled.SolvedProblems = append(compiled.SolvedProblems, sp...)
			for _, item := range sp {
				if item.Status != domain.ItemAutoMined {
					voiceSamples = append(voiceSamples, item.SolutionAndTradeoffs)
				}
			}
		case "education":
			compiled.Education = append(compiled.Education, parseEducation(body)...)
		case "never claim", "never claims":
			compiled.NeverClaims = append(compiled.NeverClaims, parseNeverClaims(body)...)
		case "writing rules":
			parseWritingRules(&compiled.WritingRules, body)
		case "preferences":
			preferences = append(preferences, parseBulletLines(body)...)
		case "answer bank":
			items := parseAnswerBank(body, prov)
			answerBank = append(answerBank, items...)
			for _, item := range items {
				voiceSamples = append(voiceSamples, item.Answer)
			}
		case "stories", "star stories":
			compiled.STARStories = append(compiled.STARStories, parseSTARStories(body, prov)...)
		case "connections", "learned facts":
			// Imported contact lists and append-only factual logs are not user prose samples.
		default:
			if stories := parseSTARStories(body, prov); len(stories) > 0 {
				compiled.STARStories = append(compiled.STARStories, stories...)
			}
			// Extract inline contact & profile links from free-form resume/CV headers
			// when they have not been populated by an explicit ## Identity section.
			extractInlineIdentityHints(&compiled.Identity, body)
			if trimmed := strings.TrimSpace(body); len(trimmed) > 40 {
				voiceSamples = append(voiceSamples, trimmed)
			}
		}
	}

	compiled.Skills = mergeSkills(compiled.Skills)
	compiled.AnswerBank = answerBank
	compiled.Preferences = preferences
	compiled.BaseTemplates = discoverBaseTemplates(kbDir)
	compiled.VoiceProfile = extractVoiceProfile(voiceSamples)
	if err := writeJSONAtomic(compiledPath, compiled); err != nil {
		return CompileResult{}, err
	}

	return CompileResult{
		Compiled:       compiled,
		AnswerBank:     answerBank,
		Preferences:    preferences,
		FilesScanned:   len(rawFiles),
		FilesRehashed:  changedFiles,
		ChunksTotal:    len(chunks),
		ChunksReused:   reused,
		ChunksReparsed: reparsed,
		WarmLoad:       false,
		DurationMs:     time.Since(start).Milliseconds(),
		CompiledKBPath: compiledPath,
	}, nil
}

// WalkKBFiles exposes the same traversal Compile uses: KB source documents
// (.md/.html/.htm/.txt/.pdf) with imports/, templates/, dotfiles, and symlinks
// excluded. It returns file contents keyed by slash-relative path plus a
// BLAKE3 hash per file.
func WalkKBFiles(kbDir string) ([]ports.RawKBFile, map[string]string, error) {
	return walkKBFiles(context.Background(), kbDir)
}

// WalkKBFilesContext is the context-aware variant of WalkKBFiles.
func WalkKBFilesContext(ctx context.Context, kbDir string) ([]ports.RawKBFile, map[string]string, error) {
	return walkKBFiles(ctx, kbDir)
}

func mergeSkills(skills []domain.SkillEntry) []domain.SkillEntry {
	if len(skills) <= 1 {
		return skills
	}
	rank := func(m domain.SkillMaturity) int {
		switch m {
		case domain.SkillProduction:
			return 3
		case domain.SkillProject:
			return 2
		case domain.SkillExposure:
			return 1
		case domain.SkillAbsent:
			return 0
		default:
			return 0
		}
	}
	idxByKey := make(map[string]int, len(skills))
	out := make([]domain.SkillEntry, 0, len(skills))
	for _, sk := range skills {
		key := strings.ToLower(strings.TrimSpace(sk.CanonicalName))
		if key == "" {
			continue
		}
		idx, ok := idxByKey[key]
		if !ok {
			idxByKey[key] = len(out)
			out = append(out, sk)
			continue
		}
		cur := &out[idx]
		if rank(sk.Maturity) > rank(cur.Maturity) {
			cur.Maturity = sk.Maturity
		}
		if sk.YearsEstimate > cur.YearsEstimate {
			cur.YearsEstimate = sk.YearsEstimate
		}
		if sk.LastUsedYear > cur.LastUsedYear {
			cur.LastUsedYear = sk.LastUsedYear
		}
		if cur.Category == "" && sk.Category != "" {
			cur.Category = sk.Category
		}
		if len(sk.Aliases) > 0 {
			seen := make(map[string]bool, len(cur.Aliases))
			for _, a := range cur.Aliases {
				seen[strings.ToLower(a)] = true
			}
			for _, a := range sk.Aliases {
				low := strings.ToLower(a)
				if a != "" && !seen[low] {
					cur.Aliases = append(cur.Aliases, a)
					seen[low] = true
				}
			}
		}
		if len(sk.EvidenceRefs) > 0 {
			seen := make(map[string]bool, len(cur.EvidenceRefs))
			for _, ref := range cur.EvidenceRefs {
				seen[ref] = true
			}
			for _, ref := range sk.EvidenceRefs {
				if ref != "" && !seen[ref] {
					cur.EvidenceRefs = append(cur.EvidenceRefs, ref)
					seen[ref] = true
				}
			}
		}
	}
	return out
}

func walkKBFiles(ctx context.Context, kbDir string) ([]ports.RawKBFile, map[string]string, error) {
	files := make([]ports.RawKBFile, 0)
	hashes := make(map[string]string)

	if _, err := os.Stat(kbDir); err != nil {
		if os.IsNotExist(err) {
			return files, hashes, nil
		}
		return nil, nil, fmt.Errorf("stat kb dir %s: %w", kbDir, err)
	}

	err := filepath.WalkDir(kbDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(kbDir, path)
		if err != nil {
			return fmt.Errorf("rel path: %w", err)
		}
		if d.IsDir() {
			if rel == "imports" || rel == "templates" || (strings.HasPrefix(d.Name(), ".") && rel != ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if strings.HasPrefix(d.Name(), ".") {
			return nil
		}
		lower := strings.ToLower(d.Name())
		isPDF := strings.HasSuffix(lower, ".pdf")
		if !isPDF && !strings.HasSuffix(lower, ".md") && !strings.HasSuffix(lower, ".html") && !strings.HasSuffix(lower, ".htm") && !strings.HasSuffix(lower, ".txt") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("read kb file %s: %w", rel, err)
		}
		relSlash := filepath.ToSlash(rel)
		rawHash := compute.HashBLAKE3Hex(data)
		content := data
		if isPDF {
			ext, pErr := pdfextract.Extract(ctx, data)
			if pErr != nil || strings.TrimSpace(ext.Text) == "" {
				// Record the hash so unreadable or scanned PDFs do not trigger repeated parsing on warm runs.
				hashes[relSlash] = rawHash
				applog.FromContext(ctx).Warn("kb_compile", "skipped unreadable or scanned PDF", map[string]any{"file": relSlash})
				return nil //nolint:nilerr // unreadable/scanned PDFs are skipped gracefully after hashing
			}
			content = []byte(ext.Text)
		}
		hashes[relSlash] = rawHash
		files = append(files, ports.RawKBFile{
			RelPath: relSlash,
			Content: content,
		})
		return nil
	})
	if err != nil {
		return nil, nil, fmt.Errorf("walk kb dir: %w", err)
	}
	sort.Slice(files, func(i, j int) bool {
		return files[i].RelPath < files[j].RelPath
	})
	return files, hashes, nil
}

func loadCompiledIfPresent(path string) (domain.CompiledKB, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return domain.CompiledKB{}, false
	}
	var c domain.CompiledKB
	if err := json.Unmarshal(data, &c); err != nil {
		return domain.CompiledKB{}, false
	}
	return c, true
}

func writeJSONAtomic(path string, v any) (retErr error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("mkdir %s: %w", filepath.Dir(path), err)
	}
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal %s: %w", path, err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".compiled-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}
	tmpName := tmp.Name()
	success := false
	defer func() {
		if !success {
			if rmErr := os.Remove(tmpName); rmErr != nil && !os.IsNotExist(rmErr) && retErr == nil {
				retErr = fmt.Errorf("cleanup temp file: %w", rmErr)
			}
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		if cErr := tmp.Close(); cErr != nil {
			return fmt.Errorf("write temp file: %w (close: %w)", err, cErr)
		}
		return fmt.Errorf("write temp file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		if cErr := tmp.Close(); cErr != nil {
			return fmt.Errorf("fsync temp file: %w (close: %w)", err, cErr)
		}
		return fmt.Errorf("fsync temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp file: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("rename %s: %w", path, err)
	}
	success = true
	return nil
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if bv, ok := b[k]; !ok || bv != v {
			return false
		}
	}
	return true
}

func parseKVLines(body string) map[string]string {
	out := make(map[string]string)
	for _, line := range strings.Split(body, "\n") {
		t := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(t, "- "):
			t = strings.TrimSpace(t[2:])
		case strings.HasPrefix(t, "* "):
			t = strings.TrimSpace(t[2:])
		}
		k, v, ok := strings.Cut(t, ":")
		if !ok {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(strings.Trim(k, "*_`")))
		// Handle "- **Full Name:** Jane" where the closing "**" lands after ":".
		val := strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(v), "*_"))
		if key != "" && val != "" {
			out[key] = val
		}
	}
	return out
}

func parseBulletLines(body string) []string {
	out := make([]string, 0)
	for _, line := range strings.Split(body, "\n") {
		t := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(t, "- "):
			out = append(out, strings.TrimSpace(t[2:]))
		case strings.HasPrefix(t, "* "):
			out = append(out, strings.TrimSpace(t[2:]))
		}
	}
	return out
}

var (
	htmlCommentRe     = regexp.MustCompile(`(?s)<!--.*?-->`)
	skillYearsRe      = regexp.MustCompile(`(?i)^(\d+(?:\.\d+)?)\s*(?:y|yr|yrs|year|years)$`)
	mdLinkRe          = regexp.MustCompile(`\[([^\]]+)\]\((https?://[^)\s]+)\)`)
	headingNumberRe   = regexp.MustCompile(`^\d+(?:\.\d+)*[.)]?\s+`)
	rawHTTPURLRe      = regexp.MustCompile(`https?://[^\s"'<>)\],;]+`)
	bareProfileHostRe = regexp.MustCompile(`(?i)\b((?:www\.)?(?:github|linkedin)\.com/[A-Za-z0-9._-]+(?:/[A-Za-z0-9._-]+)*)`)
	inlineEmailRe     = regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`)
	inlinePhoneRe     = regexp.MustCompile(`(?:\+\d{1,3}[\s\-]?)?(?:\(?\d{2,4}\)?[\s\-])\d{3,4}[\s\-]\d{3,4}`)
	contractionRe     = regexp.MustCompile(`(?i)\b(?:n't|'re|'ve|'ll|'d|'m|it's|that's|there's|here's|what's|who's|let's)\b`)
)

func canonicalHeading(raw string) string {
	h := strings.ToLower(strings.TrimSpace(raw))
	h = headingNumberRe.ReplaceAllString(h, "")
	h = strings.TrimSpace(h)
	switch h {
	case "identity", "candidate profile", "personal info", "personal information",
		"contact", "contact information", "about", "about me", "profile",
		"identity and logistics", "identity & logistics", "basics":
		return "identity"
	case "links", "profiles", "online profiles", "social links", "urls",
		"links & profiles", "links and profiles":
		return "links"
	case "skills", "technical skills", "core skills", "tech stack", "technologies", "competencies":
		return "skills"
	case "experience", "work experience", "professional experience", "employment", "career history":
		return "experience"
	case "projects", "selected projects", "key projects", "personal projects":
		return "projects"
	case "education", "academic background", "degrees":
		return "education"
	default:
		return h
	}
}

func discoverBaseTemplates(kbDir string) []domain.BaseTemplate {
	tplDir := filepath.Join(kbDir, "templates")
	if _, err := os.Stat(tplDir); err != nil {
		return nil
	}
	var out []domain.BaseTemplate
	err := filepath.WalkDir(tplDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil //nolint:nilerr // skip unreadable entries and continue scanning siblings
		}
		if d.IsDir() || d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		lower := strings.ToLower(d.Name())
		if !strings.HasSuffix(lower, ".html") && !strings.HasSuffix(lower, ".htm") {
			return nil
		}
		rel, relErr := filepath.Rel(kbDir, path)
		if relErr != nil {
			return fmt.Errorf("relative template path: %w", relErr)
		}
		kind := "resume"
		if strings.Contains(lower, "cover") {
			kind = "cover_letter"
		}
		stem := strings.TrimSuffix(d.Name(), filepath.Ext(d.Name()))
		out = append(out, domain.BaseTemplate{
			ID:       "tpl-" + stem,
			Kind:     kind,
			HTMLPath: filepath.ToSlash(rel),
		})
		return nil
	})
	if err != nil {
		return out
	}
	sort.Slice(out, func(i, j int) bool { return out[i].HTMLPath < out[j].HTMLPath })
	return out
}

func splitListField(v string) []string {
	if strings.TrimSpace(v) == "" {
		return nil
	}
	if !strings.Contains(v, ";") {
		return splitCSVField(v)
	}
	var out []string
	var cur strings.Builder
	escaped := false
	flush := func() {
		if s := strings.TrimSpace(cur.String()); s != "" {
			out = append(out, s)
		}
		cur.Reset()
	}
	for _, r := range v {
		if escaped {
			cur.WriteRune(r)
			escaped = false
			continue
		}
		if r == '\\' {
			escaped = true
			continue
		}
		if r == ';' {
			flush()
			continue
		}
		cur.WriteRune(r)
	}
	if escaped {
		cur.WriteRune('\\')
	}
	flush()
	return out
}

func splitCSVField(v string) []string {
	if strings.TrimSpace(v) == "" {
		return nil
	}
	var out []string
	var cur strings.Builder
	depth := 0
	inQuote := false
	escaped := false

	flush := func() {
		if s := strings.TrimSpace(cur.String()); s != "" {
			out = append(out, s)
		}
		cur.Reset()
	}

	for _, r := range v {
		if inQuote {
			cur.WriteRune(r)
			if escaped {
				escaped = false
				continue
			}
			if r == '\\' {
				escaped = true
				continue
			}
			if r == '"' {
				inQuote = false
			}
			continue
		}
		switch r {
		case '"':
			inQuote = true
			cur.WriteRune(r)
		case '(', '[', '{':
			depth++
			cur.WriteRune(r)
		case ')', ']', '}':
			if depth > 0 {
				depth--
			}
			cur.WriteRune(r)
		case ',':
			if depth == 0 {
				flush()
				continue
			}
			cur.WriteRune(r)
		default:
			cur.WriteRune(r)
		}
	}
	flush()
	return out
}

func parseIdentity(id *domain.Identity, body string) {
	kv := parseKVLines(body)
	setIfPresent := func(dst *string, canonicalKey string, keys ...string) {
		for _, k := range keys {
			v, ok := kv[k]
			if !ok {
				continue
			}
			v = strings.TrimSpace(v)
			if v == "" {
				continue
			}
			// Never overwrite a real value with an untouched starter placeholder.
			if *dst != "" && !IsStarterIdentityValue(canonicalKey, *dst) && IsStarterIdentityValue(canonicalKey, v) {
				return
			}
			if *dst == "" || IsStarterIdentityValue(canonicalKey, *dst) || !IsStarterIdentityValue(canonicalKey, v) {
				*dst = v
			}
			return
		}
	}
	setIfPresent(&id.FullName, "full name", "full name", "name")
	setIfPresent(&id.DisplayName, "display name", "display name")
	setIfPresent(&id.Email, "email", "email", "e-mail")
	setIfPresent(&id.Phone, "phone", "phone", "mobile", "tel", "telephone")
	setIfPresent(&id.ResidenceCountry, "residence country", "residence country", "country", "location", "residence", "current location", "based in", "city")
	setIfPresent(&id.Timezone, "timezone", "timezone", "time zone")
	setIfPresent(&id.RelocationWillingness, "relocation", "relocation", "relocation willingness")
	setIfPresent(&id.NoticePeriod, "notice period", "notice period", "notice", "availability", "start date")
	for _, k := range []string{"citizenship", "nationality"} {
		if v, ok := kv[k]; ok {
			id.CitizenshipCountries = appendUniqueFold(id.CitizenshipCountries, splitListField(v))
		}
	}
	for _, k := range []string{"work authorization", "work auth", "visa", "work permit"} {
		if v, ok := kv[k]; ok {
			id.WorkAuthorizationFacts = appendUniqueFold(id.WorkAuthorizationFacts, splitListField(v))
		}
	}
	if v, ok := kv["languages"]; ok {
		for _, part := range splitCSVField(v) {
			name, level, hasLevel := strings.Cut(part, "(")
			name = strings.TrimSpace(name)
			if name == "" {
				continue
			}
			level = strings.TrimSuffix(strings.TrimSpace(level), ")")
			if !hasLevel || level == "" {
				level = "unspecified"
			}
			found := false
			for i := range id.Languages {
				if strings.EqualFold(id.Languages[i].Name, name) {
					if level != "unspecified" && (id.Languages[i].Level == "" || strings.EqualFold(id.Languages[i].Level, "unspecified")) {
						id.Languages[i].Level = level
					}
					found = true
					break
				}
			}
			if !found {
				id.Languages = append(id.Languages, domain.LanguageSkill{Name: name, Level: level})
			}
		}
	}
}

func extractInlineIdentityHints(id *domain.Identity, body string) {
	if id.Email == "" || IsStarterIdentityValue("email", id.Email) {
		if m := inlineEmailRe.FindString(body); m != "" && !strings.EqualFold(m, "you@example.com") {
			id.Email = m
		}
	}
	if id.Phone == "" {
		if m := inlinePhoneRe.FindString(body); m != "" {
			id.Phone = strings.TrimSpace(m)
		}
	}
	lower := strings.ToLower(body)
	if strings.Contains(lower, "github.com/") || strings.Contains(lower, "linkedin.com/") ||
		strings.Contains(lower, "portfolio:") || strings.Contains(lower, "website:") {
		parseLinks(&id.Links, body)
	}
}

func appendUniqueFold(dst, add []string) []string {
	for _, item := range add {
		v := strings.TrimSpace(item)
		if v == "" {
			continue
		}
		dup := false
		for _, ex := range dst {
			if strings.EqualFold(ex, v) {
				dup = true
				break
			}
		}
		if !dup {
			dst = append(dst, v)
		}
	}
	return dst
}

func addGitHubLink(links *domain.IdentityLinks, raw string) {
	u := strings.TrimRight(strings.TrimSpace(raw), ".,;)")
	if u == "" {
		return
	}
	if !strings.Contains(u, "://") {
		u = "https://" + u
	}
	lower := strings.ToLower(u)
	if !strings.Contains(lower, "github.com/") {
		return
	}
	if links.GitHub == "" {
		links.GitHub = u
	}
	for _, ex := range links.GitHubs {
		if strings.EqualFold(strings.TrimRight(ex, "/"), strings.TrimRight(u, "/")) {
			return
		}
	}
	links.GitHubs = append(links.GitHubs, u)
}

func isKnownLinkLabel(label string) bool {
	lower := strings.ToLower(strings.TrimSpace(label))
	switch lower {
	case "portfolio", "website", "x", "twitter":
		return true
	default:
		return strings.Contains(lower, "github") || strings.Contains(lower, "linkedin")
	}
}

func parseItemStatus(rawStatus, content string) domain.ItemStatus {
	switch strings.ToLower(strings.TrimSpace(rawStatus)) {
	case string(domain.ItemArchived):
		return domain.ItemArchived
	case string(domain.ItemAutoMined), "auto-mined":
		return domain.ItemAutoMined
	case string(domain.ItemConfirmed):
		return domain.ItemConfirmed
	}
	if strings.Contains(strings.ToUpper(content), "[AUTO-MINED") {
		return domain.ItemAutoMined
	}
	return domain.ItemConfirmed
}

func parseLinks(links *domain.IdentityLinks, body string) {
	seenCustom := make(map[string]bool, len(links.Custom))
	for _, existing := range links.Custom {
		seenCustom[strings.ToLower(strings.TrimRight(strings.TrimSpace(existing), "/"))] = true
	}
	appendCustom := func(val string) {
		v := strings.TrimRight(strings.TrimSpace(val), ".,;)")
		if v == "" {
			return
		}
		key := strings.ToLower(v)
		if seenCustom[key] {
			return
		}
		seenCustom[key] = true
		links.Custom = append(links.Custom, v)
	}
	assignURL := func(label, urlVal string) {
		urlVal = strings.TrimRight(strings.TrimSpace(urlVal), ".,;)")
		if urlVal == "" {
			return
		}
		if !strings.Contains(urlVal, "://") && (strings.Contains(strings.ToLower(urlVal), "github.com/") || strings.Contains(strings.ToLower(urlVal), "linkedin.com/")) {
			urlVal = "https://" + urlVal
		}
		lowerLabel := strings.ToLower(strings.TrimSpace(label))
		lowerURL := strings.ToLower(urlVal)
		switch {
		case strings.Contains(lowerLabel, "github") || strings.Contains(lowerURL, "github.com/"):
			addGitHubLink(links, urlVal)
		case strings.Contains(lowerLabel, "linkedin") || strings.Contains(lowerURL, "linkedin.com/"):
			if links.LinkedIn == "" || strings.EqualFold(lowerLabel, "linkedin") {
				links.LinkedIn = urlVal
			} else {
				appendCustom(urlVal)
			}
		case lowerLabel == "portfolio":
			links.Portfolio = urlVal
		case lowerLabel == "website":
			links.Website = urlVal
		case lowerLabel == "x" || lowerLabel == "twitter":
			links.X = urlVal
		default:
			appendCustom(urlVal)
		}
	}

	for _, rawLine := range strings.Split(body, "\n") {
		line := strings.TrimSpace(rawLine)
		line = strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(line, "- "), "* "))
		if line == "" {
			continue
		}
		// Extract all inline markdown links on the line (handles multi-link lines and "Portfolio: [Site](url)").
		mdMatches := mdLinkRe.FindAllStringSubmatch(line, -1)
		if len(mdMatches) > 0 {
			prefixKey := ""
			if before, _, ok := strings.Cut(line, "["); ok {
				if k, _, hasColon := strings.Cut(before, ":"); hasColon {
					prefixKey = strings.ToLower(strings.TrimSpace(strings.Trim(k, "*_`")))
				}
			}
			for _, m := range mdMatches {
				label := m[1]
				if prefixKey != "" && !isKnownLinkLabel(label) {
					label = prefixKey
				}
				assignURL(label, m[2])
			}
			continue
		}
		k, v, hasKV := strings.Cut(line, ":")
		if hasKV && !strings.HasPrefix(v, "//") {
			key := strings.ToLower(strings.TrimSpace(strings.Trim(k, "*_`")))
			val := strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(v), "*_"))
			if key != "" && val != "" {
				// Support comma/semicolon-separated multiple URLs on a single GitHub: line.
				if strings.Contains(key, "github") {
					tokens := strings.FieldsFunc(val, func(r rune) bool { return r == ',' || r == ';' || r == ' ' || r == '\t' })
					matchedAny := false
					for _, tok := range tokens {
						if strings.Contains(strings.ToLower(tok), "github.com/") || strings.HasPrefix(strings.ToLower(tok), "http") {
							addGitHubLink(links, tok)
							matchedAny = true
						}
					}
					if matchedAny {
						continue
					}
				}
				assignURL(key, val)
				continue
			}
		}
		// Bare HTTP(S) URLs and scheme-less github.com / linkedin.com URLs.
		httpMatches := rawHTTPURLRe.FindAllString(line, -1)
		if len(httpMatches) > 0 {
			for _, u := range httpMatches {
				assignURL("", u)
			}
			continue
		}
		for _, u := range bareProfileHostRe.FindAllString(line, -1) {
			assignURL("", u)
		}
	}
}

func parseSkills(body string) []domain.SkillEntry {
	out := make([]domain.SkillEntry, 0)
	for _, line := range parseBulletLines(body) {
		raw := strings.TrimSpace(line)
		if raw == "" {
			continue
		}
		entry := domain.SkillEntry{
			Maturity: domain.SkillProject,
		}
		parts := strings.Split(raw, "|")
		namePart := strings.TrimSpace(parts[0])
		if namePart == "" {
			continue
		}
		// Extract parenthetical metadata such as "Go (production, 5 years)".
		if len(parts) == 1 {
			if idx := strings.LastIndex(namePart, "("); idx > 0 && strings.HasSuffix(namePart, ")") {
				meta := strings.TrimSuffix(namePart[idx+1:], ")")
				entry.CanonicalName = strings.TrimSpace(namePart[:idx])
				for _, tok := range splitCSVField(meta) {
					applySkillToken(&entry, tok)
				}
				if entry.CanonicalName != "" {
					out = append(out, entry)
				}
				continue
			}
		}
		entry.CanonicalName = namePart
		for _, p := range parts[1:] {
			applySkillToken(&entry, strings.TrimSpace(p))
		}
		out = append(out, entry)
	}
	return out
}

func applySkillToken(entry *domain.SkillEntry, tok string) {
	if tok == "" {
		return
	}
	lower := strings.ToLower(tok)
	switch lower {
	case "production":
		entry.Maturity = domain.SkillProduction
		return
	case "project":
		entry.Maturity = domain.SkillProject
		return
	case "exposure":
		entry.Maturity = domain.SkillExposure
		return
	case "absent":
		entry.Maturity = domain.SkillAbsent
		return
	}
	if strings.HasPrefix(lower, "aliases:") || strings.HasPrefix(lower, "alias:") {
		_, rest, _ := strings.Cut(tok, ":")
		entry.Aliases = append(entry.Aliases, splitCSVField(rest)...)
		return
	}
	if m := skillYearsRe.FindStringSubmatch(lower); len(m) == 2 {
		if y, err := strconv.ParseFloat(m[1], 64); err == nil {
			entry.YearsEstimate = y
			return
		}
	}
	if yr, err := strconv.Atoi(lower); err == nil && yr >= 1980 && yr <= 2100 {
		entry.LastUsedYear = yr
		return
	}
	if y, err := strconv.ParseFloat(lower, 64); err == nil && y >= 0 && y < 80 {
		entry.YearsEstimate = y
		return
	}
	if entry.Category == "" {
		entry.Category = tok
	}
}

func splitSubsections(body string) []struct{ title, content string } {
	var sections []struct{ title, content string }
	var currTitle string
	var buf []string
	flush := func() {
		if currTitle == "" && len(buf) == 0 {
			return
		}
		sections = append(sections, struct{ title, content string }{
			title:   currTitle,
			content: strings.TrimSpace(strings.Join(buf, "\n")),
		})
	}
	for _, line := range strings.Split(body, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "### ") {
			flush()
			currTitle = strings.TrimSpace(trimmed[4:])
			buf = buf[:0]
			continue
		}
		buf = append(buf, line)
	}
	flush()
	return sections
}

func parseExperience(body string, prov domain.Provenance) ([]domain.Experience, []domain.STARStory) {
	exps := make([]domain.Experience, 0)
	stories := make([]domain.STARStory, 0)
	for i, sec := range splitSubsections(body) {
		if sec.title == "" {
			continue
		}
		role, rest, _ := strings.Cut(sec.title, "@")
		company := strings.TrimSpace(rest)
		dates := ""
		if idx := strings.LastIndex(company, "("); idx >= 0 && strings.HasSuffix(company, ")") {
			dates = strings.TrimSuffix(company[idx+1:], ")")
			company = strings.TrimSpace(company[:idx])
		}
		startDate, endDate := splitDateRange(dates)
		bullets := make([]domain.BulletFact, 0)
		for j, text := range parseBulletLines(sec.content) {
			lower := strings.ToLower(text)
			if strings.HasPrefix(lower, "situation:") ||
				strings.HasPrefix(lower, "task:") ||
				strings.HasPrefix(lower, "action:") ||
				strings.HasPrefix(lower, "result:") ||
				strings.HasPrefix(lower, "skills:") {
				continue
			}
			bullets = append(bullets, domain.BulletFact{
				ID:              fmt.Sprintf("exp-%d-b-%d", i+1, j+1),
				Text:            text,
				Confidentiality: domain.ConfidentialityPublic,
				Provenance:      prov,
			})
		}
		exps = append(exps, domain.Experience{
			ID:        fmt.Sprintf("exp-%d", i+1),
			RoleTitle: strings.TrimSpace(role),
			Company:   company,
			StartDate: strings.TrimSpace(startDate),
			EndDate:   strings.TrimSpace(endDate),
			Bullets:   bullets,
		})
		if st := parseSTARBlock(sec.title, sec.content, prov, i+1); st != nil {
			stories = append(stories, *st)
		}
	}
	return exps, stories
}

func parseProjects(body string, prov domain.Provenance) []domain.Project {
	out := make([]domain.Project, 0)
	for i, sec := range splitSubsections(body) {
		if sec.title == "" {
			continue
		}
		kv := parseKVLines(sec.content)
		bullets := make([]domain.BulletFact, 0)
		for j, text := range parseBulletLines(sec.content) {
			lower := strings.ToLower(text)
			if strings.HasPrefix(lower, "repo:") || strings.HasPrefix(lower, "live:") || strings.HasPrefix(lower, "stack:") {
				continue
			}
			bullets = append(bullets, domain.BulletFact{
				ID:              fmt.Sprintf("proj-%d-b-%d", i+1, j+1),
				Text:            text,
				Confidentiality: domain.ConfidentialityPublic,
				Provenance:      prov,
			})
		}
		out = append(out, domain.Project{
			ID:      fmt.Sprintf("proj-%d", i+1),
			Name:    sec.title,
			RepoURL: kv["repo"],
			LiveURL: kv["live"],
			Stack:   splitListField(kv["stack"]),
			Bullets: bullets,
		})
	}
	return out
}

func parseProudProjects(body string, prov domain.Provenance) []domain.ProudProject {
	out := make([]domain.ProudProject, 0)
	for _, sec := range splitSubsections(body) {
		if sec.title == "" {
			continue
		}
		kv := parseKVLines(sec.content)
		status := parseItemStatus(kv["status"], sec.content)
		summary := kv["summary"]
		if summary == "" {
			summary = nonKVSummary(sec.content, "id:", "repo:", "live:", "summary:", "stack:", "architecture:", "impact:", "status:")
		}
		if summary == "" {
			summary = sec.title
		}
		id := kv["id"]
		if id == "" {
			id = ProjectID(sec.title)
		}
		out = append(out, domain.ProudProject{
			ID:                     id,
			Title:                  sec.title,
			RepoURL:                kv["repo"],
			LiveURL:                kv["live"],
			Summary:                summary,
			Stack:                  splitListField(kv["stack"]),
			ArchitectureHighlights: splitListField(kv["architecture"]),
			ImpactMetrics:          splitListField(kv["impact"]),
			Status:                 status,
			Provenance:             prov,
		})
	}
	return out
}

func splitDateRange(dates string) (start, end string) {
	d := strings.TrimSpace(dates)
	if d == "" {
		return "", ""
	}
	for _, sep := range []string{" – ", " — ", " - ", "–", "—"} {
		if left, right, ok := strings.Cut(d, sep); ok {
			return strings.TrimSpace(left), strings.TrimSpace(right)
		}
	}
	lower := strings.ToLower(d)
	if idx := strings.Index(lower, " to "); idx >= 0 {
		return strings.TrimSpace(d[:idx]), strings.TrimSpace(d[idx+len(" to "):])
	}
	// Avoid splitting single YYYY-MM dates on their internal hyphen.
	if strings.Count(d, "-") == 1 {
		left, right, _ := strings.Cut(d, "-")
		left = strings.TrimSpace(left)
		right = strings.TrimSpace(right)
		if len(left) != 4 || len(right) != 2 {
			return left, right
		}
	}
	return d, ""
}

func nonKVSummary(content string, prefixes ...string) string {
	var parts []string
	for _, rawLine := range strings.Split(content, "\n") {
		t := strings.TrimSpace(rawLine)
		t = strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(t, "- "), "* "))
		if t == "" {
			continue
		}
		lower := strings.ToLower(t)
		skip := false
		for _, p := range prefixes {
			if strings.HasPrefix(lower, p) {
				skip = true
				break
			}
		}
		if skip {
			continue
		}
		parts = append(parts, t)
	}
	return strings.Join(parts, " ")
}

func parseSolvedProblems(body string, prov domain.Provenance) []domain.SolvedProblem {
	out := make([]domain.SolvedProblem, 0)
	for _, sec := range splitSubsections(body) {
		if sec.title == "" {
			continue
		}
		kv := parseKVLines(sec.content)
		status := parseItemStatus(kv["status"], sec.content)
		id := kv["id"]
		if id == "" {
			id = ProblemID(sec.title)
		}
		out = append(out, domain.SolvedProblem{
			ID:                   id,
			Title:                sec.title,
			ProjectRef:           kv["project"],
			CommitSHA:            kv["commit"],
			CommitURL:            kv["commit url"],
			Symptom:              kv["symptom"],
			RootCause:            kv["root cause"],
			SolutionAndTradeoffs: kv["solution"],
			Impact:               kv["impact"],
			Tags:                 splitListField(kv["tags"]),
			Status:               status,
			Provenance: domain.Provenance{
				File:       prov.File,
				LineStart:  prov.LineStart,
				LineEnd:    prov.LineEnd,
				SourceRefs: splitListField(kv["sources"]),
			},
		})
	}
	return out
}

func parseEducation(body string) []domain.Education {
	out := make([]domain.Education, 0)
	for _, sec := range splitSubsections(body) {
		if sec.title == "" {
			continue
		}
		deg, rest, _ := strings.Cut(sec.title, "@")
		inst := strings.TrimSpace(rest)
		dates := ""
		if idx := strings.LastIndex(inst, "("); idx >= 0 && strings.HasSuffix(inst, ")") {
			dates = strings.TrimSuffix(inst[idx+1:], ")")
			inst = strings.TrimSpace(inst[:idx])
		}
		startDate, endDate := splitDateRange(dates)
		out = append(out, domain.Education{
			Degree:      strings.TrimSpace(deg),
			Institution: inst,
			StartDate:   startDate,
			EndDate:     endDate,
			Notes:       sec.content,
		})
	}
	for _, line := range parseBulletLines(body) {
		if strings.Contains(line, "|") {
			parts := strings.Split(line, "|")
			ed := domain.Education{
				Institution: strings.TrimSpace(parts[0]),
			}
			if len(parts) > 1 {
				ed.Degree = strings.TrimSpace(parts[1])
			}
			if len(parts) > 2 {
				ed.Field = strings.TrimSpace(parts[2])
			}
			if len(parts) > 3 {
				ed.StartDate = strings.TrimSpace(parts[3])
			}
			if len(parts) > 4 {
				ed.EndDate = strings.TrimSpace(parts[4])
			}
			if ed.Institution != "" || ed.Degree != "" {
				out = append(out, ed)
			}
			continue
		}
		if strings.Contains(line, "@") {
			deg, rest, _ := strings.Cut(line, "@")
			inst := strings.TrimSpace(rest)
			dates := ""
			if idx := strings.LastIndex(inst, "("); idx >= 0 && strings.HasSuffix(inst, ")") {
				dates = strings.TrimSuffix(inst[idx+1:], ")")
				inst = strings.TrimSpace(inst[:idx])
			}
			startDate, endDate := splitDateRange(dates)
			out = append(out, domain.Education{
				Degree:      strings.TrimSpace(deg),
				Institution: inst,
				StartDate:   startDate,
				EndDate:     endDate,
			})
		}
	}
	return out
}

func parseNeverClaims(body string) []domain.NeverClaim {
	out := make([]domain.NeverClaim, 0)
	for i, line := range parseBulletLines(body) {
		parts := strings.Split(line, "|")
		pattern := strings.TrimSpace(parts[0])
		if pattern == "" {
			continue
		}
		reason := ""
		sev := "hard"
		if len(parts) == 2 {
			p1 := strings.TrimSpace(parts[1])
			switch strings.ToLower(p1) {
			case "warn", "warning":
				sev = "warn"
			case "hard", "error":
				sev = "hard"
			default:
				reason = p1
			}
		} else if len(parts) > 2 {
			reason = strings.TrimSpace(parts[1])
			switch strings.ToLower(strings.TrimSpace(parts[2])) {
			case "warn", "warning":
				sev = "warn"
			case "hard", "error":
				sev = "hard"
			}
		}
		if strings.Contains(strings.ToLower(reason), "[warn]") {
			sev = "warn"
		}
		out = append(out, domain.NeverClaim{
			ID:               fmt.Sprintf("nc-%d", i+1),
			PatternOrConcept: pattern,
			Reason:           reason,
			Severity:         sev,
		})
	}
	return out
}

func parseWritingRules(rules *domain.WritingRules, body string) {
	kv := parseKVLines(body)
	if v, ok := kv["banned"]; ok {
		rules.BannedPhrases = append(rules.BannedPhrases, splitCSVField(v)...)
	}
	if v, ok := kv["voice"]; ok {
		rules.VoiceNotes = v
	}
	if v, ok := kv["formatting"]; ok {
		rules.FormattingOverrides = v
	}
	// Free-form bullets under ## Writing rules are prose guidance, not banned phrases;
	// explicit bans use "banned: ..." lines.
	var extraNotes []string
	for _, line := range parseBulletLines(body) {
		lower := strings.ToLower(line)
		if strings.HasPrefix(lower, "banned:") || strings.HasPrefix(lower, "voice:") || strings.HasPrefix(lower, "formatting:") {
			continue
		}
		extraNotes = append(extraNotes, line)
	}
	if len(extraNotes) > 0 {
		joined := strings.Join(extraNotes, " ")
		if rules.VoiceNotes == "" {
			rules.VoiceNotes = joined
		} else {
			rules.VoiceNotes = rules.VoiceNotes + " " + joined
		}
	}
}

func parseAnswerBank(body string, prov domain.Provenance) []AnswerBankItem {
	out := make([]AnswerBankItem, 0)
	for _, sec := range splitSubsections(body) {
		if sec.title == "" || sec.content == "" {
			continue
		}
		out = append(out, AnswerBankItem{
			ID:         fmt.Sprintf("ab-%s", compute.HashBLAKE3Hex([]byte(sec.title))[:10]),
			Question:   sec.title,
			Answer:     sec.content,
			Provenance: prov,
		})
	}
	return out
}

func parseSTARStories(body string, prov domain.Provenance) []domain.STARStory {
	out := make([]domain.STARStory, 0)
	for i, sec := range splitSubsections(body) {
		if st := parseSTARBlock(sec.title, sec.content, prov, i+1); st != nil {
			out = append(out, *st)
		}
	}
	return out
}

func parseSTARBlock(title, body string, prov domain.Provenance, seq int) *domain.STARStory {
	kv := parseKVLines(body)
	if kv["situation"] == "" && kv["action"] == "" && kv["result"] == "" {
		return nil
	}
	return &domain.STARStory{
		ID:         fmt.Sprintf("star-%d-%s", seq, compute.HashBLAKE3Hex([]byte(title))[:6]),
		Title:      title,
		Situation:  kv["situation"],
		Task:       kv["task"],
		Action:     kv["action"],
		Result:     kv["result"],
		SkillTags:  splitCSVField(kv["skills"]),
		Provenance: prov,
	}
}

func extractVoiceProfile(samples []string) domain.VoiceProfile {
	var sentenceLens []float64
	contractions := 0
	wordsTotal := 0
	openers := make(map[string]int)

	for _, s := range samples {
		cleaned := stripVoiceNoise(s)
		parts := strings.FieldsFunc(cleaned, func(r rune) bool {
			return r == '.' || r == '!' || r == '?'
		})
		for _, p := range parts {
			words := strings.Fields(strings.TrimSpace(p))
			if len(words) < 3 {
				continue
			}
			sentenceLens = append(sentenceLens, float64(len(words)))
			wordsTotal += len(words)
			opener := strings.ToLower(strings.Trim(words[0], "\"'`()[]{},:;—–- \t"))
			if containsLetter(opener) {
				openers[opener]++
			}
			for _, w := range words {
				if contractionRe.MatchString(w) {
					contractions++
				}
			}
		}
	}

	if len(sentenceLens) == 0 {
		return domain.VoiceProfile{}
	}
	var sum float64
	for _, l := range sentenceLens {
		sum += l
	}
	avg := sum / float64(len(sentenceLens))
	var variance float64
	for _, l := range sentenceLens {
		d := l - avg
		variance += d * d
	}
	stddev := math.Sqrt(variance / float64(len(sentenceLens)))
	var rate float64
	if wordsTotal > 0 {
		rate = float64(contractions) / float64(wordsTotal)
	}

	type kvPair struct {
		word  string
		count int
	}
	pairs := make([]kvPair, 0, len(openers))
	for w, c := range openers {
		pairs = append(pairs, kvPair{word: w, count: c})
	}
	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i].count != pairs[j].count {
			return pairs[i].count > pairs[j].count
		}
		return pairs[i].word < pairs[j].word
	})
	top := make([]string, 0, 5)
	for i := 0; i < len(pairs) && i < 5; i++ {
		top = append(top, pairs[i].word)
	}

	return domain.VoiceProfile{
		AvgSentenceLen:  math.Round(avg*100) / 100,
		LenStdDev:       math.Round(stddev*100) / 100,
		ContractionRate: math.Round(rate*10000) / 10000,
		CommonOpeners:   top,
	}
}

func stripVoiceNoise(s string) string {
	s = htmlCommentRe.ReplaceAllString(s, " ")
	lines := strings.Split(s, "\n")
	out := make([]string, 0, len(lines))
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		for strings.HasPrefix(line, "#") {
			line = strings.TrimLeft(line, "#")
		}
		line = strings.TrimSpace(line)
		for _, prefix := range []string{"- ", "* ", "> "} {
			if strings.HasPrefix(line, prefix) {
				line = strings.TrimSpace(line[len(prefix):])
				break
			}
		}
		if line != "" {
			out = append(out, line)
		}
	}
	return strings.Join(out, "\n")
}

func containsLetter(s string) bool {
	for _, r := range s {
		if unicode.IsLetter(r) {
			return true
		}
	}
	return false
}
