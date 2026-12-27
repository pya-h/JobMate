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
	items, err := ReadProudProjectsFile(kbDir)
	if err != nil {
		return domain.ProudProject{}, false, err
	}
	if item.ID == "" {
		item.ID = ProjectID(item.Title)
	}
	if item.Status == "" {
		item.Status = domain.ItemConfirmed
	}
	item.Provenance = domain.Provenance{File: ProudProjectsFile}

	replaced := false
	for i := range items {
		if items[i].ID == item.ID || strings.EqualFold(items[i].Title, item.Title) ||
			(item.RepoURL != "" && strings.EqualFold(items[i].RepoURL, item.RepoURL)) {
			// Preserve user-confirmed status and edits unless explicitly overwritten.
			if items[i].Status == domain.ItemConfirmed && item.Status == domain.ItemAutoMined {
				return items[i], false, nil
			}
			item.ID = items[i].ID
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
		item.ID = ProblemID(item.Title)
	}
	if item.Status == "" {
		item.Status = domain.ItemConfirmed
	}
	item.Provenance = domain.Provenance{File: ComplexProblemsFile}

	replaced := false
	for i := range items {
		if items[i].ID == item.ID || strings.EqualFold(items[i].Title, item.Title) ||
			(item.CommitSHA != "" && strings.EqualFold(items[i].CommitSHA, item.CommitSHA)) {
			if items[i].Status == domain.ItemConfirmed && item.Status == domain.ItemAutoMined {
				return items[i], false, nil
			}
			item.ID = items[i].ID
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
	if err := WriteSolvedProblemsFile(kbDir, items); err != nil {
		return domain.SolvedProblem{}, false, err
	}
	return item, true, nil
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
