// Package applog records deep per-operation step-by-step JSONL logs under
// workspace state/logs/, filtered by JOBMATE_LOG_LEVEL (default: info).
package applog

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	EnvLogLevel       = "JOBMATE_LOG_LEVEL"
	maxLogFileBytes   = 8 * 1024 * 1024
	maxTotalRuns      = 300
	maxRunsPerCat     = 50
	defaultListLimit  = 100
	defaultEntryLimit = 500
	indexFileName     = "index.json"
)

// Level represents structured log severity.
type Level int

const (
	LevelDebug Level = iota
	LevelInfo
	LevelWarn
	LevelError
)

func (l Level) String() string {
	switch l {
	case LevelDebug:
		return "debug"
	case LevelInfo:
		return "info"
	case LevelWarn:
		return "warn"
	case LevelError:
		return "error"
	default:
		return "info"
	}
}

// ParseLevel converts a level string to Level, defaulting to LevelInfo.
func ParseLevel(raw string) Level {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "debug", "trace":
		return LevelDebug
	case "info", "":
		return LevelInfo
	case "warn", "warning":
		return LevelWarn
	case "error", "err":
		return LevelError
	default:
		return LevelInfo
	}
}

// LevelFromEnv reads JOBMATE_LOG_LEVEL via getenv (or os.Getenv when nil).
func LevelFromEnv(getenv func(string) string) Level {
	if getenv == nil {
		getenv = os.Getenv
	}
	return ParseLevel(getenv(EnvLogLevel))
}

// RunMeta summarizes one logged operation run in index.json.
type RunMeta struct {
	RunID      string     `json:"run_id"`
	UserSlug   string     `json:"user_slug"`
	Category   string     `json:"category"`
	Title      string     `json:"title"`
	Status     string     `json:"status"`
	StartedAt  time.Time  `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	DurationMs int64      `json:"duration_ms"`
	Summary    string     `json:"summary,omitempty"`
	DebugCount int        `json:"debug_count"`
	InfoCount  int        `json:"info_count"`
	WarnCount  int        `json:"warn_count"`
	ErrorCount int        `json:"error_count"`
	LogFile    string     `json:"log_file"`
	MinLevel   string     `json:"min_level"`
}

// Entry represents a single step-by-step log record inside a run JSONL file.
type Entry struct {
	Seq       int            `json:"seq"`
	Timestamp time.Time      `json:"timestamp"`
	Level     string         `json:"level"`
	Stage     string         `json:"stage,omitempty"`
	Message   string         `json:"message"`
	Fields    map[string]any `json:"fields,omitempty"`
	Error     string         `json:"error,omitempty"`
}

// CategorySummary aggregates run history for an operation category.
type CategorySummary struct {
	Category       string     `json:"category"`
	Label          string     `json:"label"`
	RunCount       int        `json:"run_count"`
	LatestRunAt    *time.Time `json:"latest_run_at,omitempty"`
	LatestStatus   string     `json:"latest_status,omitempty"`
	RecentErrors   int        `json:"recent_errors"`
	RecentWarnings int        `json:"recent_warnings"`
}

// RunDetail bundles metadata and filtered step entries for one run.
type RunDetail struct {
	Meta         RunMeta `json:"meta"`
	Entries      []Entry `json:"entries"`
	TotalEntries int     `json:"total_entries"`
	LogLevel     string  `json:"log_level"`
}

type categoryDef struct {
	key   string
	label string
}

var knownCategories = []categoryDef{
	{"collect", "KB Collect"},
	{"mining", "Portfolio Mining"},
	{"discover", "Discovery"},
	{"discover_web", "Web Discovery"},
	{"evaluate", "Evaluate"},
	{"research", "Company Research"},
	{"form_inspect", "Form Inspect"},
	{"job", "Job Prepare"},
	{"apply", "Apply Runs"},
	{"providers", "Providers"},
	{"db", "DB Backup"},
}

var (
	indexMuRegistry sync.Mutex
	indexLocks      = make(map[string]*sync.Mutex)
	safeRunIDRE     = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,95}$`)
)

func lockForDir(logsDir string) *sync.Mutex {
	abs, err := filepath.Abs(logsDir)
	if err != nil {
		abs = logsDir
	}
	indexMuRegistry.Lock()
	defer indexMuRegistry.Unlock()
	m, ok := indexLocks[abs]
	if !ok {
		m = &sync.Mutex{}
		indexLocks[abs] = m
	}
	return m
}

// CategoryLabel returns the display name for a known operation category.
func CategoryLabel(category string) string {
	for _, c := range knownCategories {
		if c.key == category {
			return c.label
		}
	}
	if category == "" {
		return "General"
	}
	parts := strings.Split(strings.ReplaceAll(category, "_", " "), " ")
	for i, p := range parts {
		if len(p) > 0 {
			parts[i] = strings.ToUpper(p[:1]) + p[1:]
		}
	}
	return strings.Join(parts, " ")
}

func sanitizeSegment(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			b.WriteRune(r)
		} else if b.Len() > 0 && b.String()[b.Len()-1] != '_' {
			b.WriteByte('_')
		}
	}
	out := strings.Trim(b.String(), "_-")
	if out == "" {
		return "general"
	}
	if len(out) > 48 {
		out = out[:48]
	}
	return out
}

func newRunID(now time.Time, category string) string {
	var rnd [3]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return fmt.Sprintf("%s-%s-%d", category, now.UTC().Format("20060102T150405Z"), now.UnixNano()%1_000_000)
	}
	return fmt.Sprintf("%s-%s-%s", category, now.UTC().Format("20060102T150405Z"), hex.EncodeToString(rnd[:]))
}

type ctxKey struct{}

// WithRun attaches r to ctx so downstream packages can emit deep step logs.
func WithRun(ctx context.Context, r *Run) context.Context {
	if r == nil {
		return ctx
	}
	return context.WithValue(ctx, ctxKey{}, r)
}

// FromContext returns the attached *Run, or a safe no-op *Run when none exists.
func FromContext(ctx context.Context) *Run {
	if ctx == nil {
		return nopRun
	}
	if r, ok := ctx.Value(ctxKey{}).(*Run); ok && r != nil {
		return r
	}
	return nopRun
}

var nopRun = &Run{nop: true}

// Run writes structured JSONL entries for a single operation execution.
type Run struct {
	nop      bool
	logsDir  string
	minLevel Level

	mu       sync.Mutex
	meta     RunMeta
	filePath string
	file     *os.File
	bytesOut int64
	seq      int
	finished bool
}

// StartRun creates a new JSONL log file and registers it as "running" in index.json.
func StartRun(logsDir, userSlug, category, title string, minLevel Level) (*Run, error) {
	if strings.TrimSpace(logsDir) == "" {
		return nopRun, nil
	}
	cat := sanitizeSegment(category)
	now := time.Now().UTC()
	runID := newRunID(now, cat)
	relFile := filepath.ToSlash(filepath.Join(cat, now.Format("20060102T150405Z")+"_"+runID+".jsonl"))
	fullPath := filepath.Join(logsDir, filepath.FromSlash(relFile))
	if err := os.MkdirAll(filepath.Dir(fullPath), 0o700); err != nil {
		return nil, fmt.Errorf("create log dir: %w", err)
	}
	f, err := os.OpenFile(fullPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open log file: %w", err)
	}
	meta := RunMeta{
		RunID:     runID,
		UserSlug:  userSlug,
		Category:  cat,
		Title:     strings.TrimSpace(title),
		Status:    "running",
		StartedAt: now,
		LogFile:   relFile,
		MinLevel:  minLevel.String(),
	}
	if meta.Title == "" {
		meta.Title = CategoryLabel(cat)
	}
	r := &Run{
		logsDir:  logsDir,
		minLevel: minLevel,
		meta:     meta,
		filePath: fullPath,
		file:     f,
	}
	if err := upsertIndex(logsDir, meta); err != nil {
		if cErr := f.Close(); cErr != nil {
			return nil, errors.Join(err, cErr)
		}
		return nil, err
	}
	return r, nil
}

// RunID returns the unique identifier for this run.
func (r *Run) RunID() string {
	if r == nil || r.nop {
		return ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.meta.RunID
}

// Debug logs a debug-level step message.
func (r *Run) Debug(stage, msg string, fields map[string]any) {
	r.log(LevelDebug, stage, msg, nil, fields)
}

// Info logs an info-level step message.
func (r *Run) Info(stage, msg string, fields map[string]any) {
	r.log(LevelInfo, stage, msg, nil, fields)
}

// Warn logs a warning-level step message.
func (r *Run) Warn(stage, msg string, fields map[string]any) {
	r.log(LevelWarn, stage, msg, nil, fields)
}

// Error logs an error-level step message with an optional underlying error.
func (r *Run) Error(stage, msg string, err error, fields map[string]any) {
	r.log(LevelError, stage, msg, err, fields)
}

func (r *Run) log(lvl Level, stage, msg string, err error, fields map[string]any) {
	if r == nil || r.nop {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.finished {
		return
	}
	switch lvl {
	case LevelDebug:
		r.meta.DebugCount++
	case LevelInfo:
		r.meta.InfoCount++
	case LevelWarn:
		r.meta.WarnCount++
	case LevelError:
		r.meta.ErrorCount++
	}
	if lvl < r.minLevel || r.file == nil || r.bytesOut >= maxLogFileBytes {
		return
	}
	r.seq++
	ent := Entry{
		Seq:       r.seq,
		Timestamp: time.Now().UTC(),
		Level:     lvl.String(),
		Stage:     strings.TrimSpace(stage),
		Message:   msg,
	}
	if len(fields) > 0 {
		ent.Fields = fields
	}
	if err != nil {
		ent.Error = err.Error()
	}
	line, mErr := json.Marshal(ent)
	if mErr != nil {
		return
	}
	line = append(line, '\n')
	if r.bytesOut+int64(len(line)) > maxLogFileBytes {
		return
	}
	n, wErr := r.file.Write(line)
	if wErr == nil {
		r.bytesOut += int64(n)
	}
}

// Finish closes the JSONL file and records final status, duration, and counts.
func (r *Run) Finish(err error, summary string) {
	if r == nil || r.nop {
		return
	}
	r.mu.Lock()
	if r.finished {
		r.mu.Unlock()
		return
	}
	if err != nil {
		r.meta.ErrorCount++
		if r.file != nil && r.minLevel <= LevelError && r.bytesOut < maxLogFileBytes {
			r.seq++
			ent := Entry{
				Seq:       r.seq,
				Timestamp: time.Now().UTC(),
				Level:     LevelError.String(),
				Stage:     r.meta.Category,
				Message:   "operation failed",
				Error:     err.Error(),
			}
			if line, mErr := json.Marshal(ent); mErr == nil {
				line = append(line, '\n')
				if n, wErr := r.file.Write(line); wErr == nil {
					r.bytesOut += int64(n)
				}
			}
		}
	}
	r.finished = true
	now := time.Now().UTC()
	r.meta.FinishedAt = &now
	r.meta.DurationMs = now.Sub(r.meta.StartedAt).Milliseconds()
	if summary != "" {
		r.meta.Summary = summary
	} else if err != nil {
		r.meta.Summary = err.Error()
	}
	switch {
	case err != nil:
		r.meta.Status = "failed"
	case r.meta.ErrorCount > 0 || r.meta.WarnCount > 0:
		r.meta.Status = "completed_with_warnings"
	default:
		r.meta.Status = "completed"
	}
	if r.file != nil {
		if err := r.file.Close(); err != nil {
			r.file = nil
		} else {
			r.file = nil
		}
	}
	meta := r.meta
	logsDir := r.logsDir
	r.mu.Unlock()

	if err := upsertIndex(logsDir, meta); err != nil {
		return
	}
}

func loadIndexUnlocked(logsDir string) ([]RunMeta, error) {
	path := filepath.Join(logsDir, indexFileName)
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []RunMeta{}, nil
		}
		return nil, fmt.Errorf("read log index: %w", err)
	}
	var runs []RunMeta
	if uErr := json.Unmarshal(raw, &runs); uErr != nil {
		// Quarantine corrupted index so future runs can keep logging cleanly.
		corruptDst := fmt.Sprintf("%s.corrupt.%d", path, time.Now().UTC().UnixNano())
		if rErr := os.Rename(path, corruptDst); rErr != nil {
			return nil, fmt.Errorf("quarantine corrupt log index (%w): %w", uErr, rErr)
		}
		return []RunMeta{}, nil //nolint:nilerr // intentional recovery after quarantining corrupt index.json
	}
	return runs, nil
}

func saveIndexUnlocked(logsDir string, runs []RunMeta) error {
	if err := os.MkdirAll(logsDir, 0o700); err != nil {
		return fmt.Errorf("mkdir logs dir: %w", err)
	}
	raw, err := json.MarshalIndent(runs, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal log index: %w", err)
	}
	tmp, err := os.CreateTemp(logsDir, ".index-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp index: %w", err)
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
	if _, err := tmp.Write(raw); err != nil {
		if cErr := tmp.Close(); cErr != nil {
			return fmt.Errorf("write temp index: %w", errors.Join(err, cErr))
		}
		return fmt.Errorf("write temp index: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp index: %w", err)
	}
	if err := os.Rename(tmpName, filepath.Join(logsDir, indexFileName)); err != nil {
		return fmt.Errorf("rename temp index: %w", err)
	}
	ok = true
	return nil
}

func upsertIndex(logsDir string, meta RunMeta) error {
	mu := lockForDir(logsDir)
	mu.Lock()
	defer mu.Unlock()

	runs, err := loadIndexUnlocked(logsDir)
	if err != nil {
		return err
	}
	replaced := false
	for i := range runs {
		if runs[i].RunID == meta.RunID {
			runs[i] = meta
			replaced = true
			break
		}
	}
	if !replaced {
		runs = append(runs, meta)
	}
	sort.SliceStable(runs, func(i, j int) bool {
		return runs[i].StartedAt.After(runs[j].StartedAt)
	})

	// Prune oldest finished entries beyond per-category and total caps; never evict active running entries.
	catCount := make(map[string]int)
	kept := make([]RunMeta, 0, min(len(runs), maxTotalRuns))
	var evicted []string
	for _, r := range runs {
		if r.Status != "running" && (len(kept) >= maxTotalRuns || catCount[r.Category] >= maxRunsPerCat) {
			if r.LogFile != "" {
				evicted = append(evicted, r.LogFile)
			}
			continue
		}
		catCount[r.Category]++
		kept = append(kept, r)
	}
	for _, rel := range evicted {
		p := filepath.Join(logsDir, filepath.FromSlash(rel))
		if err := ensureInside(logsDir, p); err == nil {
			if rmErr := os.Remove(p); rmErr != nil && !os.IsNotExist(rmErr) {
				return fmt.Errorf("remove evicted log: %w", rmErr)
			}
		}
	}
	return saveIndexUnlocked(logsDir, kept)
}

func ensureInside(baseDir, target string) error {
	absBase, err := filepath.Abs(baseDir)
	if err != nil {
		return fmt.Errorf("abs base: %w", err)
	}
	absTarget, err := filepath.Abs(target)
	if err != nil {
		return fmt.Errorf("abs target: %w", err)
	}
	rel, err := filepath.Rel(absBase, absTarget)
	if err != nil {
		return fmt.Errorf("rel path: %w", err)
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("log path escapes logs dir")
	}
	return nil
}

// ListCategories returns summaries for every known operation category plus any
// extra categories present in index.json.
func ListCategories(logsDir string) ([]CategorySummary, error) {
	mu := lockForDir(logsDir)
	mu.Lock()
	runs, err := loadIndexUnlocked(logsDir)
	mu.Unlock()
	if err != nil {
		return nil, err
	}

	byCat := make(map[string]*CategorySummary, len(knownCategories))
	order := make([]string, 0, len(knownCategories))
	for _, def := range knownCategories {
		cs := &CategorySummary{Category: def.key, Label: def.label}
		byCat[def.key] = cs
		order = append(order, def.key)
	}
	for _, r := range runs {
		cs, ok := byCat[r.Category]
		if !ok {
			cs = &CategorySummary{Category: r.Category, Label: CategoryLabel(r.Category)}
			byCat[r.Category] = cs
			order = append(order, r.Category)
		}
		cs.RunCount++
		cs.RecentErrors += r.ErrorCount
		cs.RecentWarnings += r.WarnCount
		if cs.LatestRunAt == nil || r.StartedAt.After(*cs.LatestRunAt) {
			t := r.StartedAt
			cs.LatestRunAt = &t
			cs.LatestStatus = r.Status
		}
	}
	out := make([]CategorySummary, 0, len(order))
	for _, k := range order {
		if cs, ok := byCat[k]; ok && cs != nil {
			out = append(out, *cs)
		}
	}
	return out, nil
}

// ListRuns returns recorded runs newest-first matching optional category/status filters.
func ListRuns(logsDir, category, status string, limit int) ([]RunMeta, error) {
	if limit <= 0 {
		limit = defaultListLimit
	}
	mu := lockForDir(logsDir)
	mu.Lock()
	runs, err := loadIndexUnlocked(logsDir)
	mu.Unlock()
	if err != nil {
		return nil, err
	}
	catFilter := strings.ToLower(strings.TrimSpace(category))
	statusFilter := strings.ToLower(strings.TrimSpace(status))
	out := make([]RunMeta, 0, min(len(runs), limit))
	for _, r := range runs {
		if catFilter != "" && catFilter != "all" && !strings.EqualFold(r.Category, catFilter) {
			continue
		}
		if statusFilter != "" && !strings.EqualFold(r.Status, statusFilter) {
			continue
		}
		out = append(out, r)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

// ReadRun loads metadata and filtered step entries for a single run ID.
func ReadRun(logsDir, runID, minLevel, stage, query string, limit int) (RunDetail, error) {
	id := strings.TrimSpace(runID)
	if !safeRunIDRE.MatchString(id) {
		return RunDetail{}, fmt.Errorf("invalid run id %q", runID)
	}
	if limit <= 0 {
		limit = defaultEntryLimit
	}
	mu := lockForDir(logsDir)
	mu.Lock()
	runs, err := loadIndexUnlocked(logsDir)
	mu.Unlock()
	if err != nil {
		return RunDetail{}, err
	}
	var meta RunMeta
	found := false
	for _, r := range runs {
		if r.RunID == id {
			meta = r
			found = true
			break
		}
	}
	if !found {
		return RunDetail{}, os.ErrNotExist
	}

	fullPath := filepath.Join(logsDir, filepath.FromSlash(meta.LogFile))
	if err := ensureInside(logsDir, fullPath); err != nil {
		return RunDetail{}, err
	}
	f, err := os.Open(fullPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return RunDetail{Meta: meta, Entries: []Entry{}, LogLevel: meta.MinLevel}, nil
		}
		return RunDetail{}, fmt.Errorf("open log file: %w", err)
	}
	defer func() {
		if cErr := f.Close(); cErr != nil {
			return
		}
	}()

	lvlFilter := LevelDebug
	if strings.TrimSpace(minLevel) != "" {
		lvlFilter = ParseLevel(minLevel)
	}
	stageFilter := strings.ToLower(strings.TrimSpace(stage))
	qFilter := strings.ToLower(strings.TrimSpace(query))

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	entries := make([]Entry, 0)
	total := 0
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var ent Entry
		if json.Unmarshal([]byte(line), &ent) != nil {
			continue
		}
		total++
		if ParseLevel(ent.Level) < lvlFilter {
			continue
		}
		if stageFilter != "" && !strings.EqualFold(ent.Stage, stageFilter) {
			continue
		}
		if qFilter != "" {
			hay := strings.ToLower(ent.Stage + " " + ent.Message + " " + ent.Error)
			if !strings.Contains(hay, qFilter) && (len(ent.Fields) == 0 || !strings.Contains(strings.ToLower(string(line)), qFilter)) {
				continue
			}
		}
		if len(entries) < limit {
			entries = append(entries, ent)
		}
	}
	if scErr := sc.Err(); scErr != nil {
		return RunDetail{}, fmt.Errorf("scan log file: %w", scErr)
	}
	return RunDetail{
		Meta:         meta,
		Entries:      entries,
		TotalEntries: total,
		LogLevel:     meta.MinLevel,
	}, nil
}
