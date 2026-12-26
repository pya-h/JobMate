package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/pya-h/JobMate/internal/apply"
	"github.com/pya-h/JobMate/internal/browser/cdp"
	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/form"
	"github.com/pya-h/JobMate/internal/ports"
	"github.com/pya-h/JobMate/internal/prep"
	"github.com/pya-h/JobMate/internal/workspace"
)

// BatchTarget describes one role processed during a non-blocking run batch.
type BatchTarget struct {
	Slug       string
	JobID      string
	Company    string
	CompanyURL string
	ApplyURL   string
	ApplyMode  domain.ApplyMode // optional per-target override for tests/policies
	QAClean    bool
	ATSScore   int
	HumanHits  int
}

// RunBatchOptions configures jobmate run.
type RunBatchOptions struct {
	Targets    []BatchTarget
	Unattended bool
	ApplyMode  domain.ApplyMode
	HTTPClient *http.Client
	Browser    form.BrowserCapturer
	Submitter  cdp.FormSubmitter
	Now        func() time.Time
}

// RunReportPayload extends domain.RunReport with detailed metrics and markdown path.
type RunReportPayload struct {
	domain.RunReport
	BlockerBreakdown map[string]int `json:"blocker_breakdown,omitempty"`
	ATSScores        map[string]int `json:"ats_scores,omitempty"`
	HumanizerHits    int            `json:"humanizer_hits"`
	ReportPath       string         `json:"report_path"`
}

// RunBatch executes a non-blocking batch over targets: every blocker writes
// handoff.json and continues uninterrupted to the next job, then writes a
// timestamped run report in output/reports/.
func (s *Service) RunBatch(ctx context.Context, userSlug string, opts RunBatchOptions) (RunReportPayload, error) {
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	started := nowFn().UTC()

	ws, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return RunReportPayload{}, err
	}
	if err := ws.EnsureDirs(); err != nil {
		return RunReportPayload{}, fmt.Errorf("ensure workspace dirs: %w", err)
	}
	compiled, kbErr := s.loadOrCompileKB(ctx, ws)
	if kbErr != nil {
		s.emitWarning("run", ws.UserSlug, fmt.Sprintf("continuing without compiled kb: %v", kbErr))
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

	// Open plain-CDP browser lazily only when no custom submitter is provided
	// and at least one target could actually auto-submit.
	submitter := opts.Submitter
	var ownedCDP *cdp.CDPEngine
	defaultMode := opts.ApplyMode
	if defaultMode == "" {
		defaultMode = cfg.Automation.ApplyMode
	}
	if submitter == nil && anyAutoEligibleMode(opts.Targets, defaultMode) {
		if eng, cErr := cdp.Open(ctx, cdp.Options{
			ChromiumPath: cfg.Browser.ChromiumPath,
			Headless:     cfg.Browser.Headless,
			MaxTabs:      cfg.Browser.MaxTabs,
		}); cErr == nil {
			ownedCDP = eng
			submitter = eng
			defer func() {
				if closeErr := ownedCDP.Close(); closeErr != nil {
					s.emitWarning("run", ws.UserSlug, fmt.Sprintf("close browser: %v", closeErr))
				}
			}()
		} else {
			s.emitWarning("run", ws.UserSlug, fmt.Sprintf("CDP unavailable, falling back to handoff: %v", cErr))
		}
	}

	ledger := loadApplicationsLedger(ws.StateDir)
	appliedToday := countAppliedSince(ledger, started.Truncate(24*time.Hour))

	runID := fmt.Sprintf("run-%s", started.Format("20060102T150405Z"))
	report := RunReportPayload{
		RunReport: domain.RunReport{
			RunID:            runID,
			UserSlug:         ws.UserSlug,
			StartedAt:        started,
			DiscoveredCount:  len(opts.Targets),
			RejectedByReason: make(map[string]int),
		},
		BlockerBreakdown: make(map[string]int),
		ATSScores:        make(map[string]int),
	}

	for _, tgt := range opts.Targets {
		slug := strings.TrimSpace(tgt.Slug)
		if slug == "" {
			slug = slugifyCompany(tgt.Company + "-" + tgt.ApplyURL)
		}
		mode := tgt.ApplyMode
		if mode == "" {
			mode = defaultMode
		}
		s.events.Emit(Event{
			Kind:      EventProgress,
			Stage:     "run",
			Message:   fmt.Sprintf("processing %s (%s)", slug, mode),
			UserSlug:  ws.UserSlug,
			Timestamp: nowFn().UTC(),
		})

		capRes, capErr := form.CaptureForm(ctx, tgt.ApplyURL, form.CaptureOptions{
			JobID:      tgt.JobID,
			HTTPClient: opts.HTTPClient,
			Browser:    opts.Browser,
			Now:        nowFn,
		})
		if capErr != nil {
			capRes = form.CaptureResult{
				Schema: domain.CapturedFormSchema{
					JobID:         tgt.JobID,
					ApplyURL:      tgt.ApplyURL,
					CapturedAt:    nowFn().UTC(),
					Capturability: domain.CapturabilityBlockedSPA,
					BlockerDetail: capErr.Error(),
				},
			}
		}
		form.ClassifyAndSuggest(ctx, &capRes, form.ClassifyOptions{
			KB:                compiled,
			MemoryStore:       st,
			UserID:            userID,
			HowDidYouHear:     cfg.Answers.HowDidYouHear,
			EEOPolicy:         cfg.Answers.EEOPolicy,
			ResidenceOverride: cfg.Filters.Location.ResidenceCountry,
		})
		// Save capture cache for subsequent approve/retry reuse without re-fetching.
		cachePath := filepath.Join(ws.StateDir, "forms", slugifyCompany(slug)+".json")
		if err := os.MkdirAll(filepath.Dir(cachePath), 0o700); err == nil {
			if raw, mErr := json.MarshalIndent(capRes, "", "  "); mErr == nil {
				if wErr := atomicWriteFile(cachePath, raw, 0o600); wErr != nil {
					s.emitWarning("run", ws.UserSlug, fmt.Sprintf("persist form cache failed: %v", wErr))
				}
			}
		}

		approved := false
		if mode == domain.ApplyModeConfirmEach && !opts.Unattended {
			ok, answered, aErr := s.interactor.RequestApproval(ctx, ApprovalRequest{
				Slug:    slug,
				Company: tgt.Company,
				Role:    slug,
				Summary: tgt.ApplyURL,
			})
			if aErr == nil && answered {
				approved = ok
			}
		}

		out, exErr := apply.Execute(ctx, apply.Request{
			Workspace:    ws,
			Slug:         slug,
			JobID:        tgt.JobID,
			Company:      tgt.Company,
			CompanyURL:   tgt.CompanyURL,
			ApplyURL:     tgt.ApplyURL,
			Capture:      capRes,
			QAClean:      tgt.QAClean,
			UserApproved: approved,
			Submitter:    submitter,
			Policy: apply.Policy{
				ApplyMode:              mode,
				DailyApplyCap:          cfg.Limits.DailyApplyCap,
				PerCompanyCooldownDays: cfg.Limits.PerCompanyCooldownDays,
				AppliedToday:           appliedToday,
				AlreadyAppliedJob:      isAlreadyApplied(ledger, tgt.JobID, slug),
				CompanyLastAppliedAt:   lastAppliedForCompany(ledger, tgt.Company),
			},
			Now: nowFn,
		})
		if exErr != nil {
			s.emitWarning("run", ws.UserSlug, fmt.Sprintf("execute %s failed: %v", slug, exErr))
			report.PendingSlugs = append(report.PendingSlugs, slug)
			report.BlockerBreakdown["EXEC_ERROR"]++
			continue
		}

		report.HumanizerHits += tgt.HumanHits
		if tgt.ATSScore > 0 {
			report.ATSScores[slug] = tgt.ATSScore
		}
		report.DeterministicSaved++

		now := nowFn().UTC()
		rec := domain.ApplicationRecord{
			JobID:        tgt.JobID,
			Slug:         slug,
			State:        out.State,
			Channel:      out.Channel,
			DiscoveredAt: now,
			UpdatedAt:    now,
			Blocker:      out.Blocker,
			Outcome:      domain.OutcomePending,
		}
		if out.Submitted {
			rec.SubmittedAt = &now
			appliedToday++
			report.AppliedSlugs = append(report.AppliedSlugs, slug)
		} else {
			report.PendingSlugs = append(report.PendingSlugs, slug)
			blKey := string(out.Blocker)
			if out.AwaitApproval {
				blKey = "AWAITING_APPROVAL"
			}
			if blKey != "" {
				report.BlockerBreakdown[blKey]++
			}
		}
		ledger[slug] = rec
		if js, ok := st.(ports.JobApplicationStore); ok && userID > 0 {
			if uErr := js.UpsertApplication(ctx, userID, rec); uErr != nil {
				s.emitWarning("run", ws.UserSlug, fmt.Sprintf("persist application %s: %v", slug, uErr))
			}
		}

		s.events.Emit(Event{
			Kind:      EventJobCompleted,
			Stage:     "run",
			Message:   fmt.Sprintf("%s -> %s", slug, out.State),
			UserSlug:  ws.UserSlug,
			Timestamp: now,
			Data: map[string]any{
				"slug":    slug,
				"state":   string(out.State),
				"blocker": string(out.Blocker),
			},
		})
	}

	// Pull pending questions count and never-silent rejected summary when available.
	if st != nil && userID > 0 {
		if qs, qErr := st.ListPendingQuestions(ctx, userID, true); qErr == nil {
			report.PendingQuestionsCount = len(qs)
		}
		if es, ok := st.(ports.EvaluationStore); ok {
			if evals, eErr := es.ListEvaluations(ctx, userID, 500); eErr == nil {
				for _, ev := range evals {
					if !ev.HardFilterPassed || ev.EligibilityStatus == domain.EligibilityIneligible {
						report.RejectedCount++
						for _, d := range ev.Disqualifiers {
							report.RejectedByReason[d]++
						}
					}
				}
			}
		}
	}

	if err := saveApplicationsLedger(ws.StateDir, ledger); err != nil {
		s.emitWarning("run", ws.UserSlug, fmt.Sprintf("save applications ledger: %v", err))
	}

	report.FinishedAt = nowFn().UTC()
	reportPath, err := writeRunReport(ws, report)
	if err != nil {
		return report, fmt.Errorf("write run report: %w", err)
	}
	report.ReportPath = reportPath

	s.events.Emit(Event{
		Kind:      EventRunSummary,
		Stage:     "run",
		Message:   fmt.Sprintf("applied=%d pending=%d report=%s", len(report.AppliedSlugs), len(report.PendingSlugs), reportPath),
		UserSlug:  ws.UserSlug,
		Timestamp: report.FinishedAt,
	})
	return report, nil
}

// ApproveApplication submits or declines an awaiting_approval bundle.
func (s *Service) ApproveApplication(ctx context.Context, userSlug, slug string, approve bool, submitter cdp.FormSubmitter) (apply.Outcome, error) {
	ws, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return apply.Outcome{}, err
	}
	if err := ws.EnsureDirs(); err != nil {
		return apply.Outcome{}, fmt.Errorf("ensure workspace dirs: %w", err)
	}
	ledger := loadApplicationsLedger(ws.StateDir)
	if slug == "" {
		// Pick the first awaiting_approval application when omitted.
		var keys []string
		for k, rec := range ledger {
			if rec.State == domain.StateAwaitingApproval {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		if len(keys) == 0 {
			return apply.Outcome{}, domain.NewError(domain.ErrKindNotFound, "app.ApproveApplication", "no applications awaiting approval", domain.ErrNotFound)
		}
		slug = keys[0]
	}

	pendingDir, err := workspace.Confine(ws.PendingDir, slug)
	if err != nil {
		return apply.Outcome{}, fmt.Errorf("confine pending dir: %w", err)
	}
	handoffRaw, err := os.ReadFile(filepath.Join(pendingDir, "handoff.json"))
	if err != nil {
		return apply.Outcome{}, domain.NewError(domain.ErrKindNotFound, "app.ApproveApplication", fmt.Sprintf("handoff not found for %q", slug), err)
	}
	var hp apply.HandoffPayload
	if err := json.Unmarshal(handoffRaw, &hp); err != nil {
		return apply.Outcome{}, fmt.Errorf("decode handoff.json: %w", err)
	}

	now := time.Now().UTC()
	if !approve {
		hp.Blocker = domain.BlockerUserDeclined
		hp.BlockerDetail = "user declined submission"
		handoffPath, hErr := apply.WriteHandoff(pendingDir, hp)
		if hErr != nil {
			return apply.Outcome{}, fmt.Errorf("write declined handoff: %w", hErr)
		}
		rec := ledger[slug]
		rec.Slug = slug
		rec.State = domain.StateManualHandoff
		rec.Blocker = domain.BlockerUserDeclined
		rec.UpdatedAt = now
		ledger[slug] = rec
		if wErr := saveApplicationsLedger(ws.StateDir, ledger); wErr != nil {
			s.emitWarning("approve", ws.UserSlug, fmt.Sprintf("save applications ledger: %v", wErr))
		}
		return apply.Outcome{
			Slug:        slug,
			State:       domain.StateManualHandoff,
			Blocker:     domain.BlockerUserDeclined,
			BundleDir:   pendingDir,
			HandoffPath: handoffPath,
			Channel:     domain.ChannelManual,
		}, nil
	}

	compiled, kbErr := s.loadOrCompileKB(ctx, ws)
	if kbErr != nil {
		s.emitWarning("approve", ws.UserSlug, fmt.Sprintf("continuing without compiled kb: %v", kbErr))
	}
	capRes := loadCachedForm(ws.StateDir, slug)
	if len(capRes.Schema.Fields) == 0 {
		var cErr error
		capRes, cErr = form.CaptureForm(ctx, hp.ApplyURL, form.CaptureOptions{Now: time.Now})
		if cErr != nil {
			return apply.Outcome{}, fmt.Errorf("recapture form for approval: %w", cErr)
		}
	}
	form.ClassifyAndSuggest(ctx, &capRes, form.ClassifyOptions{
		KB:                compiled,
		HowDidYouHear:     cfg.Answers.HowDidYouHear,
		EEOPolicy:         cfg.Answers.EEOPolicy,
		ResidenceOverride: cfg.Filters.Location.ResidenceCountry,
	})

	if submitter == nil {
		eng, cErr := cdp.Open(ctx, cdp.Options{
			ChromiumPath: cfg.Browser.ChromiumPath,
			Headless:     cfg.Browser.Headless,
			MaxTabs:      cfg.Browser.MaxTabs,
		})
		if cErr != nil {
			return apply.Outcome{}, fmt.Errorf("open browser for approve: %w", cErr)
		}
		defer func() {
			if closeErr := eng.Close(); closeErr != nil {
				s.emitWarning("approve", ws.UserSlug, fmt.Sprintf("close browser: %v", closeErr))
			}
		}()
		submitter = eng
	}

	out, err := apply.Execute(ctx, apply.Request{
		Workspace:    ws,
		Slug:         slug,
		ApplyURL:     hp.ApplyURL,
		CompanyURL:   hp.CompanyURL,
		Capture:      capRes,
		QAClean:      true,
		UserApproved: true,
		Submitter:    submitter,
		Policy: apply.Policy{
			ApplyMode:     domain.ApplyModeConfirmEach,
			DailyApplyCap: cfg.Limits.DailyApplyCap,
		},
	})
	if err != nil {
		return apply.Outcome{}, fmt.Errorf("approve execute: %w", err)
	}
	rec := ledger[slug]
	rec.Slug = slug
	rec.State = out.State
	rec.Channel = out.Channel
	rec.Blocker = out.Blocker
	rec.UpdatedAt = now
	if out.Submitted {
		rec.SubmittedAt = &now
	}
	ledger[slug] = rec
	if wErr := saveApplicationsLedger(ws.StateDir, ledger); wErr != nil {
		s.emitWarning("approve", ws.UserSlug, fmt.Sprintf("save applications ledger: %v", wErr))
	}
	return out, nil
}

// MarkApplicationState transitions an application bundle/state manually.
func (s *Service) MarkApplicationState(ctx context.Context, userSlug, slug string, state domain.ApplicationState) (domain.ApplicationRecord, error) {
	ws, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return domain.ApplicationRecord{}, err
	}
	switch state {
	case domain.StateApplied:
		if _, err := apply.TransitionFolder(ws, slug, ws.AppliedDir); err != nil {
			return domain.ApplicationRecord{}, fmt.Errorf("move to applied: %w", err)
		}
	case domain.StateArchived:
		if _, err := apply.TransitionFolder(ws, slug, ws.ArchiveDir); err != nil {
			return domain.ApplicationRecord{}, fmt.Errorf("move to archive: %w", err)
		}
	case domain.StateReadyPending, domain.StateManualHandoff, domain.StateAwaitingApproval:
		if _, err := apply.TransitionFolder(ws, slug, ws.PendingDir); err != nil {
			return domain.ApplicationRecord{}, fmt.Errorf("move to pending: %w", err)
		}
	case domain.StateDiscovered, domain.StateFilteredOut, domain.StateCandidate,
		domain.StateEligibilityRejected, domain.StateExpired, domain.StateSkipped,
		domain.StateResearching, domain.StateNeedsUserInput, domain.StateTailoring,
		domain.StateQAFailed, domain.StateSubmitting, domain.StateAssessmentPrep,
		domain.StateInterviewing, domain.StateOffer, domain.StateRejected,
		domain.StateWithdrawn:
	}
	now := time.Now().UTC()
	ledger := loadApplicationsLedger(ws.StateDir)
	rec := ledger[slug]
	rec.Slug = slug
	rec.State = state
	rec.UpdatedAt = now
	if state == domain.StateApplied && rec.SubmittedAt == nil {
		rec.SubmittedAt = &now
	}
	if rec.Outcome == "" {
		rec.Outcome = domain.OutcomePending
	}
	ledger[slug] = rec
	if err := saveApplicationsLedger(ws.StateDir, ledger); err != nil {
		return domain.ApplicationRecord{}, fmt.Errorf("save ledger: %w", err)
	}
	if st, owned, _, dbErr := s.openStoreIfAvailable(ctx, cfg); dbErr == nil && st != nil {
		if owned {
			defer st.Close()
		}
		if u, uErr := st.EnsureUser(ctx, ws.UserSlug); uErr == nil {
			if js, ok := st.(ports.JobApplicationStore); ok {
				if uErr := js.UpsertApplication(ctx, u.ID, rec); uErr != nil {
					s.emitWarning("mark", ws.UserSlug, fmt.Sprintf("db upsert application: %v", uErr))
				}
			}
		}
	}
	return rec, nil
}

// GetLastReport loads the latest saved JSON run report.
func (s *Service) GetLastReport(userSlug string) (RunReportPayload, error) {
	ws, _, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return RunReportPayload{}, err
	}
	entries, err := os.ReadDir(ws.ReportsDir)
	if err != nil {
		return RunReportPayload{}, domain.NewError(domain.ErrKindNotFound, "app.GetLastReport", "no reports found", err)
	}
	var jsonFiles []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".json") {
			jsonFiles = append(jsonFiles, e.Name())
		}
	}
	if len(jsonFiles) == 0 {
		return RunReportPayload{}, domain.NewError(domain.ErrKindNotFound, "app.GetLastReport", "no reports found", domain.ErrNotFound)
	}
	sort.Strings(jsonFiles)
	path := filepath.Join(ws.ReportsDir, jsonFiles[len(jsonFiles)-1])
	raw, err := os.ReadFile(path)
	if err != nil {
		return RunReportPayload{}, fmt.Errorf("read report: %w", err)
	}
	var rep RunReportPayload
	if err := json.Unmarshal(raw, &rep); err != nil {
		return RunReportPayload{}, fmt.Errorf("decode report: %w", err)
	}
	return rep, nil
}

// GeneratePrep creates an offline interactive practice prep-app and study guide inside the bundle folder.
func (s *Service) GeneratePrep(ctx context.Context, userSlug, slug string) (prep.Result, error) {
	ws, _, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return prep.Result{}, err
	}
	bundleDir := ""
	for _, root := range []string{ws.AppliedDir, ws.PendingDir, ws.ArchiveDir} {
		cand, cErr := workspace.Confine(root, slug)
		if cErr != nil {
			continue
		}
		if info, sErr := os.Stat(cand); sErr == nil && info.IsDir() {
			bundleDir = cand
			break
		}
	}
	if bundleDir == "" {
		return prep.Result{}, domain.NewError(domain.ErrKindNotFound, "app.GeneratePrep", fmt.Sprintf("application bundle %q not found", slug), domain.ErrNotFound)
	}

	var skills []string
	if kb, kbErr := s.loadOrCompileKB(ctx, ws); kbErr == nil {
		for _, sk := range kb.Skills {
			skills = append(skills, sk.CanonicalName)
		}
	}
	res, err := prep.Generate(bundleDir, prep.Input{
		Slug:        slug,
		Role:        slug,
		Skills:      skills,
		GeneratedAt: time.Now().UTC(),
	})
	if err != nil {
		return prep.Result{}, fmt.Errorf("generate prep: %w", err)
	}
	return res, nil
}

func writeRunReport(ws workspace.Paths, rep RunReportPayload) (string, error) {
	if err := os.MkdirAll(ws.ReportsDir, 0o700); err != nil {
		return "", fmt.Errorf("mkdir reports dir: %w", err)
	}
	stem := rep.RunID
	mdPath := filepath.Join(ws.ReportsDir, stem+".md")
	jsonPath := filepath.Join(ws.ReportsDir, stem+".json")
	rep.ReportPath = mdPath

	var sb strings.Builder
	fmt.Fprintf(&sb, "# JobMate Run Report — %s\n\n", rep.RunID)
	fmt.Fprintf(&sb, "- **User:** %s\n", rep.UserSlug)
	fmt.Fprintf(&sb, "- **Started:** %s\n", rep.StartedAt.Format(time.RFC3339))
	fmt.Fprintf(&sb, "- **Finished:** %s\n", rep.FinishedAt.Format(time.RFC3339))
	fmt.Fprintf(&sb, "- **Discovered / Processed:** %d\n", rep.DiscoveredCount)
	fmt.Fprintf(&sb, "- **Applied:** %d\n", len(rep.AppliedSlugs))
	fmt.Fprintf(&sb, "- **Pending / Manual Handoff:** %d\n", len(rep.PendingSlugs))
	fmt.Fprintf(&sb, "- **Rejected (never-silent):** %d\n", rep.RejectedCount)
	fmt.Fprintf(&sb, "- **Pending Questions:** %d\n", rep.PendingQuestionsCount)
	fmt.Fprintf(&sb, "- **AI Calls:** %d (cloud tokens: %d, local tokens: %d)\n", rep.AICallsCount, rep.CloudTokensUsed, rep.LocalTokensUsed)
	fmt.Fprintf(&sb, "- **Humanizer Hits:** %d\n", rep.HumanizerHits)
	fmt.Fprintf(&sb, "- **Deterministic Savings:** %d items handled without LLM calls\n\n", rep.DeterministicSaved)

	if len(rep.AppliedSlugs) > 0 {
		sb.WriteString("## Applied\n")
		for _, slug := range rep.AppliedSlugs {
			fmt.Fprintf(&sb, "- `%s`\n", slug)
		}
		sb.WriteString("\n")
	}
	if len(rep.PendingSlugs) > 0 {
		sb.WriteString("## Pending / Handoff\n")
		for _, slug := range rep.PendingSlugs {
			fmt.Fprintf(&sb, "- `%s`\n", slug)
		}
		sb.WriteString("\n")
	}
	if len(rep.BlockerBreakdown) > 0 {
		sb.WriteString("## Blockers\n")
		for k, v := range rep.BlockerBreakdown {
			fmt.Fprintf(&sb, "- `%s`: %d\n", k, v)
		}
		sb.WriteString("\n")
	}
	if len(rep.RejectedByReason) > 0 {
		sb.WriteString("## Rejected Reasons\n")
		for k, v := range rep.RejectedByReason {
			fmt.Fprintf(&sb, "- `%s`: %d\n", k, v)
		}
		sb.WriteString("\n")
	}
	if len(rep.ATSScores) > 0 {
		sb.WriteString("## ATS Scores\n")
		for k, v := range rep.ATSScores {
			fmt.Fprintf(&sb, "- `%s`: %d/100\n", k, v)
		}
	}

	if err := atomicWriteFile(mdPath, []byte(sb.String()), 0o600); err != nil {
		return "", err
	}
	rawJSON, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return "", fmt.Errorf("marshal report json: %w", err)
	}
	if err := atomicWriteFile(jsonPath, rawJSON, 0o600); err != nil {
		return "", err
	}
	return mdPath, nil
}

func anyAutoEligibleMode(targets []BatchTarget, defaultMode domain.ApplyMode) bool {
	if defaultMode == domain.ApplyModeFullAuto || defaultMode == domain.ApplyModeConfirmEach {
		return true
	}
	for _, t := range targets {
		if t.ApplyMode == domain.ApplyModeFullAuto || t.ApplyMode == domain.ApplyModeConfirmEach {
			return true
		}
	}
	return false
}

func loadApplicationsLedger(stateDir string) map[string]domain.ApplicationRecord {
	out := make(map[string]domain.ApplicationRecord)
	raw, err := os.ReadFile(filepath.Join(stateDir, "applications.json"))
	if err != nil {
		return out
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return make(map[string]domain.ApplicationRecord)
	}
	return out
}

func saveApplicationsLedger(stateDir string, ledger map[string]domain.ApplicationRecord) error {
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return fmt.Errorf("mkdir state dir: %w", err)
	}
	raw, err := json.MarshalIndent(ledger, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal applications ledger: %w", err)
	}
	return atomicWriteFile(filepath.Join(stateDir, "applications.json"), raw, 0o600)
}

func loadCachedForm(stateDir, slug string) form.CaptureResult {
	p := filepath.Join(stateDir, "forms", slugifyCompany(slug)+".json")
	raw, err := os.ReadFile(p)
	if err != nil {
		return form.CaptureResult{}
	}
	var capRes form.CaptureResult
	if err := json.Unmarshal(raw, &capRes); err != nil {
		return form.CaptureResult{}
	}
	return capRes
}

func countAppliedSince(ledger map[string]domain.ApplicationRecord, cutoff time.Time) int {
	n := 0
	for _, rec := range ledger {
		if rec.State == domain.StateApplied && rec.SubmittedAt != nil && !rec.SubmittedAt.Before(cutoff) {
			n++
		}
	}
	return n
}

func isAlreadyApplied(ledger map[string]domain.ApplicationRecord, jobID, slug string) bool {
	if rec, ok := ledger[slug]; ok && rec.State == domain.StateApplied {
		return true
	}
	if jobID != "" {
		for _, rec := range ledger {
			if rec.JobID == jobID && rec.State == domain.StateApplied {
				return true
			}
		}
	}
	return false
}

func lastAppliedForCompany(ledger map[string]domain.ApplicationRecord, company string) *time.Time {
	prefix := slugifyCompany(company)
	if prefix == "" || prefix == "unknown" {
		return nil
	}
	var latest *time.Time
	for slug, rec := range ledger {
		if rec.State != domain.StateApplied || rec.SubmittedAt == nil {
			continue
		}
		if strings.HasPrefix(strings.ToLower(slug), prefix+"-") || strings.EqualFold(slug, prefix) {
			if latest == nil || rec.SubmittedAt.After(*latest) {
				t := *rec.SubmittedAt
				latest = &t
			}
		}
	}
	return latest
}
