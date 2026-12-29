package app

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/pya-h/JobMate/internal/deliver/humanize"
	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/ports"
	"github.com/pya-h/JobMate/internal/workspace"
)

type JobListFilter struct {
	Query       string  `json:"query,omitempty"`
	Eligibility string  `json:"eligibility,omitempty"`
	MinScore    float64 `json:"min_score,omitempty"`
	OnlyScam    bool    `json:"only_scam,omitempty"`
	OnlyAgency  bool    `json:"only_agency,omitempty"`
	Limit       int     `json:"limit,omitempty"`
}

type JobListItem struct {
	Job        domain.NormalizedJob     `json:"job"`
	Evaluation *domain.EvaluationResult `json:"evaluation,omitempty"`
}

type ApplicationBundleSummary struct {
	Slug                 string                   `json:"slug"`
	Bucket               string                   `json:"bucket"` // pending, applied, archive
	State                domain.ApplicationState  `json:"state"`
	JobID                string                   `json:"job_id,omitempty"`
	Company              string                   `json:"company,omitempty"`
	Role                 string                   `json:"role,omitempty"`
	ApplyURL             string                   `json:"apply_url,omitempty"`
	Blocker              domain.BlockerCode       `json:"blocker,omitempty"`
	BlockerNote          string                   `json:"blocker_note,omitempty"`
	ATSScore             int                      `json:"ats_score,omitempty"`
	QAPassed             bool                     `json:"qa_passed,omitempty"`
	HasResumePDF         bool                     `json:"has_resume_pdf"`
	HasCoverPDF          bool                     `json:"has_cover_pdf"`
	HasPrepApp           bool                     `json:"has_prep_app"`
	HasReceipt           bool                     `json:"has_receipt"`
	HasAttemptScreenshot bool                     `json:"has_attempt_screenshot"`
	Files                []string                 `json:"files"`
	UpdatedAt            time.Time                `json:"updated_at"`
	Record               domain.ApplicationRecord `json:"record"`
}

type BundleDetails struct {
	Summary     ApplicationBundleSummary `json:"summary"`
	HandoffJSON json.RawMessage          `json:"handoff,omitempty"`
	NotesMD     string                   `json:"notes_md,omitempty"`
	AnswersMD   string                   `json:"answers_md,omitempty"`
	Audit       *AuditResult             `json:"audit,omitempty"`
}

var deliverableContentTypes = map[string]string{
	".html": "text/html; charset=utf-8",
	".htm":  "text/html; charset=utf-8",
	".pdf":  "application/pdf",
	".txt":  "text/plain; charset=utf-8",
	".md":   "text/plain; charset=utf-8",
	".json": "application/json; charset=utf-8",
	".png":  "image/png",
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
	".css":  "text/css; charset=utf-8",
	".js":   "application/javascript; charset=utf-8",
}

// ListJobs returns discovered jobs merged with their latest evaluation scores,
// filtered in-memory so the web UI can search and inspect candidates quickly.
func (s *Service) ListJobs(ctx context.Context, userSlug string, f JobListFilter) ([]JobListItem, error) {
	ws, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return nil, err
	}
	st, owned, _, dbErr := s.openStoreIfAvailable(ctx, cfg)
	if dbErr != nil {
		st = nil
		owned = false
	}
	if owned && st != nil {
		defer st.Close()
	}
	var userID int64
	if st != nil {
		if u, uErr := st.EnsureUser(ctx, ws.UserSlug); uErr == nil {
			userID = u.ID
		}
	}

	limit := f.Limit
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	jobs, err := s.loadStoredJobs(ctx, ws, st, userID, 1000)
	if err != nil {
		return nil, err
	}
	evals, err := s.loadStoredEvaluations(ctx, ws, st, userID, 1000)
	if err != nil {
		return nil, err
	}
	evalByJob := make(map[string]domain.EvaluationResult, len(evals))
	for _, ev := range evals {
		evalByJob[ev.JobID] = ev
	}

	q := strings.ToLower(strings.TrimSpace(f.Query))
	elig := strings.ToUpper(strings.TrimSpace(f.Eligibility))

	items := make([]JobListItem, 0, len(jobs))
	for _, j := range jobs {
		var evPtr *domain.EvaluationResult
		if ev, ok := evalByJob[j.CanonicalID]; ok {
			evCopy := ev
			evPtr = &evCopy
		}
		if elig != "" && elig != "ALL" {
			if evPtr == nil || strings.ToUpper(string(evPtr.EligibilityStatus)) != elig {
				continue
			}
		}
		if f.MinScore > 0 {
			if evPtr == nil || evPtr.ScoreTotal < f.MinScore {
				continue
			}
		}
		if f.OnlyScam && (evPtr == nil || len(evPtr.ScamFlags) == 0) {
			continue
		}
		if f.OnlyAgency && (evPtr == nil || !evPtr.AgencyFlag) {
			continue
		}
		if q != "" {
			haystack := strings.ToLower(j.Title + " " + j.Company + " " + j.LocationRaw + " " + j.CanonicalID + " " + j.ApplyURL)
			if !strings.Contains(haystack, q) {
				continue
			}
		}
		items = append(items, JobListItem{Job: j, Evaluation: evPtr})
	}

	sort.Slice(items, func(i, j int) bool {
		si, sj := -1.0, -1.0
		if items[i].Evaluation != nil {
			si = items[i].Evaluation.ScoreTotal
		}
		if items[j].Evaluation != nil {
			sj = items[j].Evaluation.ScoreTotal
		}
		if si != sj {
			return si > sj
		}
		return items[i].Job.LastSeenAt.After(items[j].Job.LastSeenAt)
	})
	if len(items) > limit {
		items = items[:limit]
	}
	return items, nil
}

// ListApplications scans pending, applied, and archive folders merged with
// persisted application records.
func (s *Service) ListApplications(ctx context.Context, userSlug, bucket string) ([]ApplicationBundleSummary, error) {
	ws, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return nil, err
	}
	ledger := loadApplicationsLedger(ws.StateDir)

	if st, owned, _, dbErr := s.openStoreIfAvailable(ctx, cfg); dbErr == nil && st != nil {
		if owned {
			defer st.Close()
		}
		if u, uErr := st.EnsureUser(ctx, ws.UserSlug); uErr == nil {
			if as, ok := st.(ports.JobApplicationStore); ok {
				if recs, lErr := as.ListApplications(ctx, u.ID, ""); lErr == nil {
					for _, rec := range recs {
						if rec.Slug == "" {
							continue
						}
						existing, has := ledger[rec.Slug]
						if !has || rec.UpdatedAt.After(existing.UpdatedAt) {
							ledger[rec.Slug] = rec
						}
					}
				}
			}
		}
	}

	want := strings.ToLower(strings.TrimSpace(bucket))
	buckets := []struct {
		name string
		dir  string
	}{
		{name: "pending", dir: ws.PendingDir},
		{name: "applied", dir: ws.AppliedDir},
		{name: "archive", dir: ws.ArchiveDir},
	}

	out := make([]ApplicationBundleSummary, 0)
	for _, b := range buckets {
		if want != "" && want != "all" && want != b.name {
			continue
		}
		entries, rErr := os.ReadDir(b.dir)
		if rErr != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			slug := e.Name()
			dir := filepath.Join(b.dir, slug)
			info, sErr := e.Info()
			modTime := time.Now().UTC()
			if sErr == nil {
				modTime = info.ModTime().UTC()
			}
			sum := buildBundleSummary(b.name, slug, dir, modTime, ledger[slug])
			out = append(out, sum)
		}
	}

	sort.Slice(out, func(i, j int) bool {
		return out[i].UpdatedAt.After(out[j].UpdatedAt)
	})
	return out, nil
}

// GetBundleDetails returns rich preview metadata for one application bundle.
func (s *Service) GetBundleDetails(ctx context.Context, userSlug, slug string) (BundleDetails, error) {
	ws, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return BundleDetails{}, err
	}
	bucket, bundleDir, err := locateBundleWithBucket(ws, slug)
	if err != nil {
		return BundleDetails{}, err
	}
	ledger := loadApplicationsLedger(ws.StateDir)
	if st, owned, _, dbErr := s.openStoreIfAvailable(ctx, cfg); dbErr == nil && st != nil {
		if owned {
			defer st.Close()
		}
		if u, uErr := st.EnsureUser(ctx, ws.UserSlug); uErr == nil {
			if as, ok := st.(ports.JobApplicationStore); ok {
				if recs, lErr := as.ListApplications(ctx, u.ID, ""); lErr == nil {
					for _, rec := range recs {
						if rec.Slug == slug {
							existing, has := ledger[slug]
							if !has || rec.UpdatedAt.After(existing.UpdatedAt) {
								ledger[slug] = rec
							}
							break
						}
					}
				}
			}
		}
	}

	modTime := time.Now().UTC()
	if info, sErr := os.Stat(bundleDir); sErr == nil {
		modTime = info.ModTime().UTC()
	}
	details := BundleDetails{
		Summary: buildBundleSummary(bucket, slug, bundleDir, modTime, ledger[slug]),
	}
	if raw, rErr := os.ReadFile(filepath.Join(bundleDir, "handoff.json")); rErr == nil && json.Valid(raw) {
		details.HandoffJSON = raw
	}
	if raw, rErr := os.ReadFile(filepath.Join(bundleDir, "notes.md")); rErr == nil {
		details.NotesMD = string(raw)
	}
	if raw, rErr := os.ReadFile(filepath.Join(bundleDir, "application-answers.md")); rErr == nil {
		details.AnswersMD = string(raw)
	}
	modNano := modTime.UnixNano()
	if cached, ok := s.getCachedAudit(ws.UserSlug, slug, modNano); ok {
		details.Audit = &cached
	} else if audit, aErr := s.AuditDeliverable(ctx, userSlug, slug, AuditOptions{OfflineLinks: true}); aErr == nil {
		s.putCachedAudit(ws.UserSlug, slug, modNano, audit)
		details.Audit = &audit
	}
	return details, nil
}

// SaveBundleAnswers atomically updates application-answers.md and feeds the
// diff into RecordHumanizerEdit so future drafts avoid phrases the user edited out.
func (s *Service) SaveBundleAnswers(ctx context.Context, userSlug, slug, model, afterText string) ([]humanize.CandidateTell, error) {
	ws, _, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return nil, err
	}
	s.invalidateCachedAudit(ws.UserSlug, slug)
	_, bundleDir, err := locateBundleWithBucket(ws, slug)
	if err != nil {
		return nil, err
	}
	ansPath := filepath.Join(bundleDir, "application-answers.md")
	beforeBytes, rErr := os.ReadFile(ansPath)
	if rErr != nil && !os.IsNotExist(rErr) {
		return nil, fmt.Errorf("read existing answers: %w", rErr)
	}
	beforeText := string(beforeBytes)

	if err := atomicWriteFile(ansPath, []byte(afterText), 0o600); err != nil {
		return nil, fmt.Errorf("save answers: %w", err)
	}
	if strings.TrimSpace(beforeText) == strings.TrimSpace(afterText) {
		return nil, nil
	}
	cands, err := s.RecordHumanizerEdit(ctx, userSlug, "application_answers", model, beforeText, afterText)
	if err != nil {
		return nil, err
	}
	return cands, nil
}

// ResolveDeliverableFile confines preview reads strictly inside the bundle
// directory and allows only safe deliverable media/text extensions.
func (s *Service) ResolveDeliverableFile(userSlug, slug, relFile string) (string, string, error) {
	ws, _, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return "", "", err
	}
	if strings.ContainsRune(relFile, '\\') || strings.ContainsRune(relFile, 0) {
		return "", "", domain.NewError(domain.ErrKindValidationFailed, "app.ResolveDeliverableFile", "invalid file path", domain.ErrValidationFailed)
	}
	_, bundleDir, err := locateBundleWithBucket(ws, slug)
	if err != nil {
		return "", "", err
	}
	target, err := workspace.Confine(bundleDir, relFile)
	if err != nil {
		return "", "", domain.NewError(domain.ErrKindValidationFailed, "app.ResolveDeliverableFile", "path escapes bundle directory", err)
	}
	ext := strings.ToLower(filepath.Ext(target))
	ct, ok := deliverableContentTypes[ext]
	if !ok {
		return "", "", domain.NewError(domain.ErrKindValidationFailed, "app.ResolveDeliverableFile", fmt.Sprintf("file type %q not previewable", ext), domain.ErrValidationFailed)
	}
	info, err := os.Stat(target)
	if err != nil {
		if os.IsNotExist(err) {
			return "", "", domain.NewError(domain.ErrKindNotFound, "app.ResolveDeliverableFile", "deliverable file not found", domain.ErrNotFound)
		}
		return "", "", fmt.Errorf("stat deliverable: %w", err)
	}
	if info.IsDir() {
		return "", "", domain.NewError(domain.ErrKindValidationFailed, "app.ResolveDeliverableFile", "cannot serve directory", domain.ErrValidationFailed)
	}
	return target, ct, nil
}

// ResolveReportFile returns a confined markdown/json report path under output/reports.
func (s *Service) ResolveReportFile(userSlug, name string) (string, string, error) {
	ws, _, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return "", "", err
	}
	target, err := workspace.Confine(ws.ReportsDir, name)
	if err != nil {
		return "", "", domain.NewError(domain.ErrKindValidationFailed, "app.ResolveReportFile", "invalid report path", err)
	}
	ext := strings.ToLower(filepath.Ext(target))
	var ct string
	switch ext {
	case ".md":
		ct = "text/plain; charset=utf-8"
	case ".json":
		ct = "application/json; charset=utf-8"
	default:
		return "", "", domain.NewError(domain.ErrKindValidationFailed, "app.ResolveReportFile", "report extension not allowed", domain.ErrValidationFailed)
	}
	info, err := os.Stat(target)
	if err != nil {
		if os.IsNotExist(err) {
			return "", "", domain.NewError(domain.ErrKindNotFound, "app.ResolveReportFile", "report not found", domain.ErrNotFound)
		}
		return "", "", fmt.Errorf("stat report: %w", err)
	}
	if info.IsDir() {
		return "", "", domain.NewError(domain.ErrKindValidationFailed, "app.ResolveReportFile", "cannot serve directory", domain.ErrValidationFailed)
	}
	return target, ct, nil
}

func locateBundleWithBucket(ws workspace.Paths, slug string) (string, string, error) {
	if strings.TrimSpace(slug) == "" || strings.ContainsRune(slug, '\\') || strings.ContainsRune(slug, 0) {
		return "", "", domain.NewError(domain.ErrKindValidationFailed, "app.locateBundleWithBucket", "invalid bundle slug", domain.ErrValidationFailed)
	}
	buckets := []struct {
		name string
		dir  string
	}{
		{name: "pending", dir: ws.PendingDir},
		{name: "applied", dir: ws.AppliedDir},
		{name: "archive", dir: ws.ArchiveDir},
	}
	for _, b := range buckets {
		cand, err := workspace.Confine(b.dir, slug)
		if err != nil {
			return "", "", domain.NewError(domain.ErrKindValidationFailed, "app.locateBundleWithBucket", "invalid bundle slug", err)
		}
		if info, sErr := os.Stat(cand); sErr == nil && info.IsDir() {
			return b.name, cand, nil
		}
	}
	return "", "", domain.NewError(domain.ErrKindNotFound, "app.locateBundleWithBucket", fmt.Sprintf("application bundle %q not found", slug), domain.ErrNotFound)
}

func buildBundleSummary(bucket, slug, dir string, modTime time.Time, rec domain.ApplicationRecord) ApplicationBundleSummary {
	sum := ApplicationBundleSummary{
		Slug:      slug,
		Bucket:    bucket,
		State:     rec.State,
		JobID:     rec.JobID,
		Blocker:   rec.Blocker,
		UpdatedAt: modTime,
		Record:    rec,
	}
	if sum.State == "" {
		switch bucket {
		case "applied":
			sum.State = domain.StateApplied
		case "archive":
			sum.State = domain.StateArchived
		default:
			sum.State = domain.StateReadyPending
		}
	}
	if !rec.UpdatedAt.IsZero() && rec.UpdatedAt.After(sum.UpdatedAt) {
		sum.UpdatedAt = rec.UpdatedAt
	}

	if entries, err := os.ReadDir(dir); err == nil {
		for _, e := range entries {
			if !e.IsDir() {
				name := e.Name()
				sum.Files = append(sum.Files, name)
				switch name {
				case "resume.pdf":
					sum.HasResumePDF = true
				case "cover-letter.pdf":
					sum.HasCoverPDF = true
				case "submission-receipt.png":
					sum.HasReceipt = true
				case "submission-attempt.png":
					sum.HasAttemptScreenshot = true
				}
			}
		}
		sort.Strings(sum.Files)
	}
	if info, err := os.Stat(filepath.Join(dir, "prep-app", "index.html")); err == nil && !info.IsDir() {
		sum.HasPrepApp = true
	}

	if raw, err := os.ReadFile(filepath.Join(dir, "handoff.json")); err == nil {
		var h struct {
			JobID       string             `json:"job_id"`
			Company     string             `json:"company"`
			Title       string             `json:"title"`
			Role        string             `json:"role"`
			ApplyURL    string             `json:"apply_url"`
			Blocker     domain.BlockerCode `json:"blocker"`
			BlockerNote string             `json:"blocker_detail"`
			ATSScore    int                `json:"ats_score"`
			QAPassed    bool               `json:"qa_passed"`
		}
		if json.Unmarshal(raw, &h) == nil {
			if sum.JobID == "" {
				sum.JobID = h.JobID
			}
			if sum.Company == "" {
				sum.Company = h.Company
			}
			if sum.Role == "" {
				sum.Role = strings.TrimSpace(h.Title)
				if sum.Role == "" {
					sum.Role = strings.TrimSpace(h.Role)
				}
			}
			if sum.ApplyURL == "" {
				sum.ApplyURL = h.ApplyURL
			}
			if sum.Blocker == "" {
				sum.Blocker = h.Blocker
			}
			sum.BlockerNote = h.BlockerNote
			sum.ATSScore = h.ATSScore
			sum.QAPassed = h.QAPassed
		}
	}
	return sum
}
