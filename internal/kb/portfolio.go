package kb

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"

	"github.com/pya-h/JobMate/internal/compute"
	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/workspace"
)

const (
	ProudProjectsFile   = "proud-projects.md"
	ComplexProblemsFile = "complex-problems.md"
	AnswerBankFile      = "answer-bank.md"
	PreferencesFile     = "preferences.md"
	AutoMinedTag        = "[AUTO-MINED — REVIEW]"
)

func ProjectID(title string) string {
	return "pp-" + compute.HashBLAKE3Hex([]byte(strings.TrimSpace(title)))[:8]
}

// ProjectIDForRepo derives a collision-resistant ID from owner/repo identity
// when a repository URL is available, avoiding collisions on shared repo names.
func ProjectIDForRepo(repoURL, title string) string {
	key := strings.TrimSpace(repoURL)
	if key == "" {
		key = strings.TrimSpace(title)
	}
	return "pp-" + compute.HashBLAKE3Hex([]byte(strings.ToLower(key)))[:8]
}

func ProblemID(title string) string {
	return "sp-" + compute.HashBLAKE3Hex([]byte(strings.TrimSpace(title)))[:8]
}

func ReadProudProjectsFile(kbDir string) ([]domain.ProudProject, error) {
	path, err := workspace.Confine(kbDir, ProudProjectsFile)
	if err != nil {
		return nil, fmt.Errorf("confine %s: %w", ProudProjectsFile, err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return []domain.ProudProject{}, nil
		}
		return nil, fmt.Errorf("read %s: %w", ProudProjectsFile, err)
	}
	body := stripTopHeading(string(data), "proud projects")
	return parseProudProjects(body, domain.Provenance{File: ProudProjectsFile}), nil
}

func WriteProudProjectsFile(kbDir string, items []domain.ProudProject) error {
	var sb strings.Builder
	sb.WriteString("## Proud projects\n")
	for _, p := range items {
		sb.WriteString("\n### ")
		sb.WriteString(singleLine(p.Title))
		sb.WriteString("\n")
		if p.ID != "" {
			fmt.Fprintf(&sb, "- ID: %s\n", singleLine(p.ID))
		}
		if p.RepoURL != "" {
			fmt.Fprintf(&sb, "- Repo: %s\n", singleLine(p.RepoURL))
		}
		if p.LiveURL != "" {
			fmt.Fprintf(&sb, "- Live: %s\n", singleLine(p.LiveURL))
		}
		if p.Summary != "" {
			fmt.Fprintf(&sb, "- Summary: %s\n", singleLine(p.Summary))
		}
		if len(p.Stack) > 0 {
			fmt.Fprintf(&sb, "- Stack: %s\n", joinListField(p.Stack))
		}
		if len(p.ArchitectureHighlights) > 0 {
			fmt.Fprintf(&sb, "- Architecture: %s\n", joinListField(p.ArchitectureHighlights))
		}
		if len(p.ImpactMetrics) > 0 {
			fmt.Fprintf(&sb, "- Impact: %s\n", joinListField(p.ImpactMetrics))
		}
		if p.Status == domain.ItemAutoMined {
			fmt.Fprintf(&sb, "- Status: %s\n", AutoMinedTag)
		} else if p.Status != "" {
			fmt.Fprintf(&sb, "- Status: %s\n", singleLine(string(p.Status)))
		}
	}
	return writeKBFileAtomic(kbDir, ProudProjectsFile, []byte(sb.String()))
}

func UpsertProudProjectFile(kbDir string, item domain.ProudProject) (domain.ProudProject, bool, error) {
	return upsertProudProjectFile(kbDir, item, mergeAutoMinedProject)
}

// UpsertReviewedProudProjectFile stores an auto-mined project whose text was
// already reviewed by the AI analyzer. The reviewed summary, highlights, and
// metrics replace earlier drafts so raw README headings do not linger.
func UpsertReviewedProudProjectFile(kbDir string, item domain.ProudProject) (domain.ProudProject, bool, error) {
	return upsertProudProjectFile(kbDir, item, mergeReviewedProject)
}

func projectMatches(existing, candidate domain.ProudProject) bool {
	if candidate.ID != "" && existing.ID == candidate.ID {
		return true
	}
	exRepo := strings.TrimRight(strings.TrimSpace(existing.RepoURL), "/")
	candRepo := strings.TrimRight(strings.TrimSpace(candidate.RepoURL), "/")
	if exRepo != "" && candRepo != "" {
		return strings.EqualFold(exRepo, candRepo)
	}
	if candRepo != "" && strings.EqualFold(exRepo, candRepo) {
		return true
	}
	return candidate.Title != "" && strings.EqualFold(existing.Title, candidate.Title)
}

func upsertProudProjectFile(kbDir string, item domain.ProudProject, merge func(prev, next domain.ProudProject) domain.ProudProject) (domain.ProudProject, bool, error) {
	items, err := ReadProudProjectsFile(kbDir)
	if err != nil {
		return domain.ProudProject{}, false, err
	}
	if item.ID == "" {
		item.ID = ProjectIDForRepo(item.RepoURL, item.Title)
	}
	if item.Status == "" {
		item.Status = domain.ItemConfirmed
	}
	item.Provenance = domain.Provenance{File: ProudProjectsFile}

	replaced := false
	for i := range items {
		if projectMatches(items[i], item) {
			// Preserve user-confirmed or archived decisions so dismissed junk repos are not re-added.
			if (items[i].Status == domain.ItemConfirmed || items[i].Status == domain.ItemArchived) && item.Status == domain.ItemAutoMined {
				return items[i], false, nil
			}
			item.ID = items[i].ID
			if item.Status == domain.ItemAutoMined {
				item = merge(items[i], item)
			}
			if reflect.DeepEqual(items[i], item) {
				return items[i], false, nil
			}
			items[i] = item
			replaced = true
			break
		}
	}
	if !replaced {
		items = append(items, item)
	}
	if err := WriteProudProjectsFile(kbDir, items); err != nil {
		return domain.ProudProject{}, false, err
	}
	return item, true, nil
}

func mergeStringsFold(base, incoming []string) []string {
	out := make([]string, 0, len(base)+len(incoming))
	seen := make(map[string]struct{}, len(base)+len(incoming))
	for _, list := range [][]string{base, incoming} {
		for _, v := range list {
			clean := singleLine(v)
			if clean == "" {
				continue
			}
			key := strings.ToLower(clean)
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			out = append(out, clean)
		}
	}
	return out
}

func mergeAutoMinedProject(prev, next domain.ProudProject) domain.ProudProject {
	if next.RepoURL == "" {
		next.RepoURL = prev.RepoURL
	}
	if next.LiveURL == "" {
		next.LiveURL = prev.LiveURL
	}
	if next.Summary == "" {
		next.Summary = prev.Summary
	} else if len(prev.Summary) > len(next.Summary) && !strings.Contains(strings.ToLower(prev.Summary), "no description") {
		next.Summary = prev.Summary
	}
	next.Stack = mergeStringsFold(prev.Stack, next.Stack)
	next.ArchitectureHighlights = mergeStringsFold(prev.ArchitectureHighlights, next.ArchitectureHighlights)
	next.ImpactMetrics = mergeStringsFold(prev.ImpactMetrics, next.ImpactMetrics)
	return next
}

func mergeReviewedProject(prev, next domain.ProudProject) domain.ProudProject {
	if next.RepoURL == "" {
		next.RepoURL = prev.RepoURL
	}
	if next.LiveURL == "" {
		next.LiveURL = prev.LiveURL
	}
	if next.Summary == "" {
		next.Summary = prev.Summary
	}
	next.Stack = mergeStringsFold(prev.Stack, next.Stack)
	return next
}

// RemoveAutoMinedProjectFile deletes auto-mined projects matching the
// candidate's ID, repo URL, or title (when repo URLs do not conflict),
// returning the removed project IDs. Confirmed and archived entries are kept
// because the user has already decided on them.
func RemoveAutoMinedProjectFile(kbDir string, candidate domain.ProudProject) ([]string, error) {
	items, err := ReadProudProjectsFile(kbDir)
	if err != nil {
		return nil, err
	}
	out := make([]domain.ProudProject, 0, len(items))
	var removedIDs []string
	for _, it := range items {
		if projectMatches(it, candidate) && it.Status == domain.ItemAutoMined {
			removedIDs = append(removedIDs, it.ID)
			continue
		}
		out = append(out, it)
	}
	if len(removedIDs) == 0 {
		return nil, nil
	}
	if err := WriteProudProjectsFile(kbDir, out); err != nil {
		return nil, err
	}
	return removedIDs, nil
}

func mergeAutoMinedProblem(prev, next domain.SolvedProblem) domain.SolvedProblem {
	if next.ProjectRef == "" {
		next.ProjectRef = prev.ProjectRef
	}
	if next.CommitSHA == "" {
		next.CommitSHA = prev.CommitSHA
	}
	if next.CommitURL == "" {
		next.CommitURL = prev.CommitURL
	}
	if next.Symptom == "" {
		next.Symptom = prev.Symptom
	}
	if next.RootCause == "" {
		next.RootCause = prev.RootCause
	}
	if next.SolutionAndTradeoffs == "" {
		next.SolutionAndTradeoffs = prev.SolutionAndTradeoffs
	}
	if next.Impact == "" {
		next.Impact = prev.Impact
	}
	next.Tags = mergeStringsFold(prev.Tags, next.Tags)
	next.Provenance.SourceRefs = mergeStringsFold(prev.Provenance.SourceRefs, next.Provenance.SourceRefs)
	return next
}

func RemoveProudProjectFile(kbDir, idOrTitle string) (domain.ProudProject, bool, error) {
	items, err := ReadProudProjectsFile(kbDir)
	if err != nil {
		return domain.ProudProject{}, false, err
	}
	target := strings.TrimSpace(idOrTitle)
	out := make([]domain.ProudProject, 0, len(items))
	var removed domain.ProudProject
	found := false
	for _, it := range items {
		if !found && (it.ID == target || strings.EqualFold(it.Title, target)) {
			removed = it
			found = true
			continue
		}
		out = append(out, it)
	}
	if !found {
		return domain.ProudProject{}, false, nil
	}
	if err := WriteProudProjectsFile(kbDir, out); err != nil {
		return domain.ProudProject{}, false, err
	}
	return removed, true, nil
}

func ReadSolvedProblemsFile(kbDir string) ([]domain.SolvedProblem, error) {
	path, err := workspace.Confine(kbDir, ComplexProblemsFile)
	if err != nil {
		return nil, fmt.Errorf("confine %s: %w", ComplexProblemsFile, err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return []domain.SolvedProblem{}, nil
		}
		return nil, fmt.Errorf("read %s: %w", ComplexProblemsFile, err)
	}
	body := stripTopHeading(string(data), "complex problems")
	return parseSolvedProblems(body, domain.Provenance{File: ComplexProblemsFile}), nil
}

func WriteSolvedProblemsFile(kbDir string, items []domain.SolvedProblem) error {
	var sb strings.Builder
	sb.WriteString("## Complex problems\n")
	for _, p := range items {
		sb.WriteString("\n### ")
		sb.WriteString(singleLine(p.Title))
		sb.WriteString("\n")
		if p.ID != "" {
			fmt.Fprintf(&sb, "- ID: %s\n", singleLine(p.ID))
		}
		if p.ProjectRef != "" {
			fmt.Fprintf(&sb, "- Project: %s\n", singleLine(p.ProjectRef))
		}
		if p.CommitSHA != "" {
			fmt.Fprintf(&sb, "- Commit: %s\n", singleLine(p.CommitSHA))
		}
		if p.CommitURL != "" {
			fmt.Fprintf(&sb, "- Commit URL: %s\n", singleLine(p.CommitURL))
		}
		if len(p.Provenance.SourceRefs) > 0 {
			fmt.Fprintf(&sb, "- Sources: %s\n", joinListField(p.Provenance.SourceRefs))
		}
		if p.Symptom != "" {
			fmt.Fprintf(&sb, "- Symptom: %s\n", singleLine(p.Symptom))
		}
		if p.RootCause != "" {
			fmt.Fprintf(&sb, "- Root Cause: %s\n", singleLine(p.RootCause))
		}
		if p.SolutionAndTradeoffs != "" {
			fmt.Fprintf(&sb, "- Solution: %s\n", singleLine(p.SolutionAndTradeoffs))
		}
		if p.Impact != "" {
			fmt.Fprintf(&sb, "- Impact: %s\n", singleLine(p.Impact))
		}
		if len(p.Tags) > 0 {
			fmt.Fprintf(&sb, "- Tags: %s\n", joinListField(p.Tags))
		}
		if p.Status == domain.ItemAutoMined {
			fmt.Fprintf(&sb, "- Status: %s\n", AutoMinedTag)
		} else if p.Status != "" {
			fmt.Fprintf(&sb, "- Status: %s\n", singleLine(string(p.Status)))
		}
	}
	return writeKBFileAtomic(kbDir, ComplexProblemsFile, []byte(sb.String()))
}

func UpsertSolvedProblemFile(kbDir string, item domain.SolvedProblem) (domain.SolvedProblem, bool, error) {
	items, err := ReadSolvedProblemsFile(kbDir)
	if err != nil {
		return domain.SolvedProblem{}, false, err
	}
	if item.ID == "" {
		identity := item.Title
		if item.ProjectRef != "" || item.CommitSHA != "" {
			identity = strings.Join([]string{item.ProjectRef, item.CommitSHA, item.Title}, ":")
		}
		item.ID = ProblemID(identity)
	}
	if item.Status == "" {
		item.Status = domain.ItemConfirmed
	}
	item.Provenance.File = ComplexProblemsFile

	matched := make([]int, 0, 1)
	itemSources := problemSourceRefs(item)
	for i := range items {
		if items[i].ID == item.ID || sameProblemCommit(items[i], item) || sameProblemTitle(items[i], item) ||
			sharesSourceRef(itemSources, problemSourceRefs(items[i])) {
			if (items[i].Status == domain.ItemConfirmed || items[i].Status == domain.ItemArchived) && item.Status == domain.ItemAutoMined {
				return items[i], false, nil
			}
			matched = append(matched, i)
		}
	}
	if len(matched) == 0 {
		items = append(items, item)
	} else {
		item.ID = items[matched[0]].ID
		if item.Status == domain.ItemAutoMined {
			for _, idx := range matched {
				item = mergeAutoMinedProblem(items[idx], item)
			}
		}
		if len(matched) == 1 && reflect.DeepEqual(items[matched[0]], item) {
			return items[matched[0]], false, nil
		}
		matchedSet := make(map[int]struct{}, len(matched))
		for _, i := range matched {
			matchedSet[i] = struct{}{}
		}
		out := make([]domain.SolvedProblem, 0, len(items)-len(matched)+1)
		for i, existing := range items {
			if i == matched[0] {
				out = append(out, item)
				continue
			}
			if _, ok := matchedSet[i]; !ok {
				out = append(out, existing)
			}
		}
		items = out
	}
	if err := WriteSolvedProblemsFile(kbDir, items); err != nil {
		return domain.SolvedProblem{}, false, err
	}
	return item, true, nil
}

func problemSourceRefs(p domain.SolvedProblem) []string {
	refs := append([]string(nil), p.Provenance.SourceRefs...)
	if p.CommitURL != "" {
		refs = append(refs, p.CommitURL)
	}
	if p.CommitSHA != "" {
		shaRef := "sha:" + strings.ToLower(p.CommitSHA)
		if projectRef := strings.ToLower(strings.TrimSpace(p.ProjectRef)); projectRef != "" {
			shaRef = "sha:" + projectRef + ":" + strings.ToLower(p.CommitSHA)
		}
		refs = append(refs, shaRef)
	}
	return refs
}

func sameProblemCommit(left, right domain.SolvedProblem) bool {
	return left.CommitSHA != "" && strings.EqualFold(left.CommitSHA, right.CommitSHA) &&
		sameProblemProject(left.ProjectRef, right.ProjectRef)
}

func sameProblemTitle(left, right domain.SolvedProblem) bool {
	if !strings.EqualFold(strings.TrimSpace(left.Title), strings.TrimSpace(right.Title)) ||
		!sameProblemProject(left.ProjectRef, right.ProjectRef) {
		return false
	}
	return len(problemSourceRefs(left)) == 0 && len(problemSourceRefs(right)) == 0
}

func sameProblemProject(left, right string) bool {
	return strings.EqualFold(strings.TrimSpace(left), strings.TrimSpace(right))
}

func sharesSourceRef(left, right []string) bool {
	seen := make(map[string]struct{}, len(left))
	for _, ref := range left {
		seen[strings.ToLower(strings.TrimSpace(ref))] = struct{}{}
	}
	for _, ref := range right {
		if _, ok := seen[strings.ToLower(strings.TrimSpace(ref))]; ok {
			return true
		}
	}
	return false
}

func RemoveSolvedProblemFile(kbDir, idOrTitle string) (domain.SolvedProblem, bool, error) {
	items, err := ReadSolvedProblemsFile(kbDir)
	if err != nil {
		return domain.SolvedProblem{}, false, err
	}
	target := strings.TrimSpace(idOrTitle)
	out := make([]domain.SolvedProblem, 0, len(items))
	var removed domain.SolvedProblem
	found := false
	for _, it := range items {
		if !found && (it.ID == target || strings.EqualFold(it.Title, target)) {
			removed = it
			found = true
			continue
		}
		out = append(out, it)
	}
	if !found {
		return domain.SolvedProblem{}, false, nil
	}
	if err := WriteSolvedProblemsFile(kbDir, out); err != nil {
		return domain.SolvedProblem{}, false, err
	}
	return removed, true, nil
}

func AppendAnswerBankEntry(kbDir, question, answer string) error {
	q := strings.TrimSpace(question)
	a := strings.TrimSpace(answer)
	if q == "" || a == "" {
		return domain.NewError(domain.ErrKindValidationFailed, "kb.AppendAnswerBankEntry", "question and answer required", domain.ErrValidationFailed)
	}
	path, err := workspace.Confine(kbDir, AnswerBankFile)
	if err != nil {
		return fmt.Errorf("confine %s: %w", AnswerBankFile, err)
	}
	existing, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("read %s: %w", AnswerBankFile, err)
	}
	targetQ := strings.ToLower(singleLine(q))
	if len(existing) > 0 {
		raw := string(existing)
		sections := strings.Split(raw, "\n### ")
		if len(sections) > 1 {
			for i := 1; i < len(sections); i++ {
				head, _, _ := strings.Cut(sections[i], "\n")
				if strings.ToLower(strings.TrimSpace(head)) == targetQ {
					sections[i] = singleLine(q) + "\n" + a + "\n"
					return writeKBFileAtomic(kbDir, AnswerBankFile, []byte(strings.Join(sections, "\n### ")))
				}
			}
		}
	}
	var sb strings.Builder
	if len(existing) == 0 {
		sb.WriteString("## Answer bank\n")
	} else {
		sb.Write(existing)
		if !strings.HasSuffix(string(existing), "\n") {
			sb.WriteByte('\n')
		}
	}
	fmt.Fprintf(&sb, "\n### %s\n%s\n", singleLine(q), a)
	return writeKBFileAtomic(kbDir, AnswerBankFile, []byte(sb.String()))
}

func AppendPreferenceEntry(kbDir, pref string) error {
	clean := strings.TrimSpace(pref)
	if clean == "" {
		return domain.NewError(domain.ErrKindValidationFailed, "kb.AppendPreferenceEntry", "empty preference", domain.ErrValidationFailed)
	}
	path, err := workspace.Confine(kbDir, PreferencesFile)
	if err != nil {
		return fmt.Errorf("confine %s: %w", PreferencesFile, err)
	}
	existing, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("read %s: %w", PreferencesFile, err)
	}
	normalized := strings.ToLower(singleLine(clean))
	if len(existing) > 0 {
		for _, line := range strings.Split(string(existing), "\n") {
			t := strings.TrimSpace(line)
			if strings.HasPrefix(t, "- ") || strings.HasPrefix(t, "* ") {
				if strings.ToLower(strings.TrimSpace(t[2:])) == normalized {
					return nil
				}
			}
		}
	}
	var sb strings.Builder
	if len(existing) == 0 {
		sb.WriteString("## Preferences\n")
	} else {
		sb.Write(existing)
		if !strings.HasSuffix(string(existing), "\n") {
			sb.WriteByte('\n')
		}
	}
	fmt.Fprintf(&sb, "- %s\n", singleLine(clean))
	return writeKBFileAtomic(kbDir, PreferencesFile, []byte(sb.String()))
}

func stripTopHeading(raw, expected string) string {
	lines := strings.Split(raw, "\n")
	out := make([]string, 0, len(lines))
	skipped := false
	for _, line := range lines {
		t := strings.TrimSpace(line)
		if !skipped && strings.HasPrefix(t, "## ") {
			h := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(t, "## ")))
			if h == expected {
				skipped = true
				continue
			}
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

func singleLine(s string) string {
	return strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
}

func joinListField(items []string) string {
	clean := make([]string, 0, len(items))
	for _, it := range items {
		s := singleLine(it)
		if s == "" {
			continue
		}
		s = strings.ReplaceAll(s, "\\", "\\\\")
		s = strings.ReplaceAll(s, ";", "\\;")
		clean = append(clean, s)
	}
	return strings.Join(clean, "; ")
}

func writeKBFileAtomic(kbDir, name string, data []byte) error {
	if err := os.MkdirAll(kbDir, 0o700); err != nil {
		return fmt.Errorf("mkdir kb dir: %w", err)
	}
	dst, err := workspace.Confine(kbDir, name)
	if err != nil {
		return fmt.Errorf("confine %s: %w", name, err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".kb-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp %s: %w", name, err)
	}
	tmpName := tmp.Name()
	ok := false
	defer func() {
		if !ok {
			if rmErr := os.Remove(tmpName); rmErr != nil && !os.IsNotExist(rmErr) {
				return
			}
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		if cErr := tmp.Close(); cErr != nil {
			return fmt.Errorf("write %s: %w (close: %w)", name, err, cErr)
		}
		return fmt.Errorf("write %s: %w", name, err)
	}
	if err := tmp.Sync(); err != nil {
		if cErr := tmp.Close(); cErr != nil {
			return fmt.Errorf("fsync %s: %w (close: %w)", name, err, cErr)
		}
		return fmt.Errorf("fsync %s: %w", name, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close %s: %w", name, err)
	}
	if err := os.Rename(tmpName, dst); err != nil {
		return fmt.Errorf("rename %s: %w", name, err)
	}
	ok = true
	return nil
}
