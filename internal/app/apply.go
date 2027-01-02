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
	"github.com/pya-h/JobMate/internal/compute"
	"github.com/pya-h/JobMate/internal/config"
	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/fetch"
	"github.com/pya-h/JobMate/internal/form"
	"github.com/pya-h/JobMate/internal/osint"
	"github.com/pya-h/JobMate/internal/ports"
	"github.com/pya-h/JobMate/internal/prep"
	"github.com/pya-h/JobMate/internal/workspace"
)

// BatchTarget describes one role processed during a non-blocking run batch.
type BatchTarget struct {
	Slug           string
	JobID          string
	Title          string
	Company        string
	CompanyURL     string
	ApplyURL       string
	ApplyMode      domain.ApplyMode // optional per-target override for tests/policies
	QAClean        bool
	ATSScore       int
	HumanHits      int
	RequiredSkills []string
}

// RunBatchOptions configures jobmate run.
type RunBatchOptions struct {
	Targets     []BatchTarget
	Unattended  bool
	ApplyMode   domain.ApplyMode
	HTTPClient  *http.Client
	Browser     form.BrowserCapturer
	Submitter   cdp.FormSubmitter
	PrintEngine cdp.PrintEngine
	Events      EventSink
	Now         func() time.Time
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
	ctx, logRun := s.startProcessLog(ctx, userSlug, "run", "Batch Application Run")
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	started := nowFn().UTC()

	ws, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		logRun.Finish(err, "")
		return RunReportPayload{}, err
	}
	if err := ws.EnsureDirs(); err != nil {
		logRun.Finish(err, "")
		return RunReportPayload{}, fmt.Errorf("ensure workspace dirs: %w", err)
	}
	compiled, kbErr := s.loadOrCompileKB(ctx, ws)
	if kbErr != nil {
		logRun.Warn("kb", fmt.Sprintf("continuing without compiled kb: %v", kbErr), nil)
		s.emitWarning("run", ws.UserSlug, fmt.Sprintf("continuing without compiled kb: %v", kbErr))
	}

	st, owned, _, dbErr := s.openStoreIfAvailable(ctx, cfg)
	if dbErr != nil {
		logRun.Warn("store", fmt.Sprintf("postgres unavailable: %v", dbErr), nil)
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

	sink := s.events
	if opts.Events != nil {
		sink = opts.Events
	}

	var report RunReportPayload
	execBatch := func() error {
		targets := opts.Targets
		ledger := s.loadMergedApplicationsLedger(ctx, ws, st, userID)
		storedJobs, sjErr := s.loadStoredJobs(ctx, ws, st, userID, 10000)
		if sjErr != nil {
			s.emitWarning("run", ws.UserSlug, fmt.Sprintf("load stored jobs: %v", sjErr))
		}
		jobCompanySlug := make(map[string]string, len(storedJobs))
		storedByID := make(map[string]domain.NormalizedJob, len(storedJobs))
		storedByURL := make(map[string]domain.NormalizedJob, len(storedJobs))
		for _, j := range storedJobs {
			if j.CanonicalID != "" {
				storedByID[j.CanonicalID] = j
				if j.CompanySlug != "" {
					jobCompanySlug[j.CanonicalID] = j.CompanySlug
				}
			}
			if j.ApplyURL != "" {
				storedByURL[j.ApplyURL] = j
			}
		}

		if len(targets) == 0 {
			targets = s.selectStoredBatchTargets(ctx, ws, st, userID, compiled, cfg, storedJobs, ledger, nowFn().UTC())
		}

		// Open plain-CDP browser lazily only when no custom submitter/print engine
		// is provided and at least one target needs PDF rendering or could auto-submit.
		submitter := opts.Submitter
		browserCap := opts.Browser
		printEng := opts.PrintEngine
		if printEng == nil {
			if pe, ok := submitter.(cdp.PrintEngine); ok {
				printEng = pe
			}
		}
		defaultMode := opts.ApplyMode
		if defaultMode == "" {
			defaultMode = cfg.Automation.ApplyMode
		}
		needsCDP := len(targets) > 0 && (anyAutoEligibleMode(targets, defaultMode) || (printEng == nil && opts.Submitter == nil))
		if submitter == nil && needsCDP {
			if eng, cErr := cdp.Open(ctx, cdp.Options{
				ChromiumPath: cfg.Browser.ChromiumPath,
				Headless:     cfg.Browser.Headless,
				MaxTabs:      cfg.Browser.MaxTabs,
			}); cErr == nil {
				submitter = eng
				if browserCap == nil {
					browserCap = eng
				}
				if printEng == nil {
					printEng = eng
				}
				defer func() {
					if closeErr := eng.Close(); closeErr != nil {
						s.emitWarning("run", ws.UserSlug, fmt.Sprintf("close browser: %v", closeErr))
					}
				}()
			} else {
				s.emitWarning("run", ws.UserSlug, fmt.Sprintf("CDP unavailable, falling back to handoff: %v", cErr))
			}
		}

		appliedToday := countAppliedSince(ledger, started.Truncate(24*time.Hour))
		runID := fmt.Sprintf("run-%s-%09d", started.Format("20060102T150405Z"), started.Nanosecond())
		report = RunReportPayload{
			RunReport: domain.RunReport{
				RunID:            runID,
				UserSlug:         ws.UserSlug,
				StartedAt:        started,
				DiscoveredCount:  len(targets),
				RejectedByReason: make(map[string]int),
			},
			BlockerBreakdown: make(map[string]int),
			ATSScores:        make(map[string]int),
		}

		logRun.Info("start", fmt.Sprintf("selected %d targets (default_mode=%s unattended=%t)", len(targets), defaultMode, opts.Unattended), map[string]any{
			"targets":      len(targets),
			"default_mode": string(defaultMode),
			"unattended":   opts.Unattended,
		})
		sink.Emit(Event{
			Kind:      EventProgress,
			Stage:     "run",
			Message:   fmt.Sprintf("starting batch run over %d target(s) (%s)", len(targets), defaultMode),
			UserSlug:  ws.UserSlug,
			Timestamp: nowFn().UTC(),
			Data: map[string]any{
				"phase":   "start",
				"current": 0,
				"total":   len(targets),
				"mode":    string(defaultMode),
			},
		})

		for i, tgt := range targets {
			slug := strings.TrimSpace(tgt.Slug)
			if slug == "" {
				slug = slugifyCompany(tgt.Company + "-" + tgt.ApplyURL)
			}
			mode := tgt.ApplyMode
			if mode == "" {
				mode = defaultMode
			}
			sink.Emit(Event{
				Kind:      EventProgress,
				Stage:     "run",
				Message:   fmt.Sprintf("[%d/%d] processing %s (%s)", i+1, len(targets), slug, mode),
				UserSlug:  ws.UserSlug,
				Timestamp: nowFn().UTC(),
				Data: map[string]any{
					"phase":   "process",
					"current": i + 1,
					"total":   len(targets),
					"slug":    slug,
					"mode":    string(mode),
				},
			})

			resumePDF, coverPDF := existingBundlePDFs(ws, slug)
			hasBundle := false
			if pDir, cErr := workspace.Confine(ws.PendingDir, slug); cErr == nil {
				if info, sErr := os.Stat(filepath.Join(pDir, "resume.html")); sErr == nil && !info.IsDir() {
					hasBundle = true
				}
				if hasBundle && !tgt.QAClean {
					if raw, rErr := os.ReadFile(filepath.Join(pDir, "handoff.json")); rErr == nil {
						var hp apply.HandoffPayload
						if json.Unmarshal(raw, &hp) == nil {
							if hp.QAPassed != nil {
								tgt.QAClean = *hp.QAPassed
							}
							if tgt.ATSScore == 0 && hp.ATSScore > 0 {
								tgt.ATSScore = hp.ATSScore
							}
						}
					}
				}
			}

			var job domain.NormalizedJob
			hasJob := false
			if j, ok := storedByID[tgt.JobID]; ok {
				job, hasJob = j, true
			} else if j, ok := storedByURL[tgt.ApplyURL]; ok {
				job, hasJob = j, true
			} else if strings.TrimSpace(tgt.Title) != "" {
				job = domain.NormalizedJob{
					CanonicalID:    firstNonEmptyStr(tgt.JobID, slug),
					Title:          tgt.Title,
					Company:        firstNonEmptyStr(tgt.Company, "Company"),
					CompanySlug:    slugifyCompany(firstNonEmptyStr(tgt.Company, slug)),
					ApplyURL:       tgt.ApplyURL,
					RequiredSkills: tgt.RequiredSkills,
					FirstSeenAt:    nowFn().UTC(),
					LastSeenAt:     nowFn().UTC(),
				}
				hasJob = true
			} else if !hasBundle && tgt.ApplyURL != "" {
				f := fetch.NewFetcher(fetch.Options{HTTPClient: opts.HTTPClient, Now: nowFn})
				if fetched, found, fErr := f.FetchJob(ctx, tgt.ApplyURL); fErr == nil && found {
					job, hasJob = fetched, true
					tgt.JobID = firstNonEmptyStr(tgt.JobID, fetched.CanonicalID)
					tgt.Title = firstNonEmptyStr(tgt.Title, fetched.Title)
					tgt.Company = firstNonEmptyStr(tgt.Company, fetched.Company)
					if len(tgt.RequiredSkills) == 0 && len(fetched.RequiredSkills) > 0 {
						tgt.RequiredSkills = fetched.RequiredSkills
					}
					if strings.TrimSpace(tgt.Slug) == "" {
						slug = buildBundleSlug(fetched)
					}
				}
			}

			cacheKey := formCacheKey(tgt.JobID, tgt.ApplyURL)
			cachePath := filepath.Join(ws.StateDir, "forms", cacheKey+".json")
			var capRes form.CaptureResult
			capLoaded := false
			if raw, rErr := os.ReadFile(cachePath); rErr == nil {
				var cached form.CaptureResult
				if json.Unmarshal(raw, &cached) == nil && len(cached.Schema.Fields) > 0 &&
					(cached.Schema.CapturedAt.IsZero() || nowFn().UTC().Sub(cached.Schema.CapturedAt) < 24*time.Hour) {
					capRes = cached
					capLoaded = true
				}
			}
			if !capLoaded {
				var capErr error
				capRes, capErr = form.CaptureForm(ctx, tgt.ApplyURL, form.CaptureOptions{
					JobID:      tgt.JobID,
					HTTPClient: opts.HTTPClient,
					Browser:    browserCap,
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
			}
			s.classifyCapturedForm(ctx, st, userID, compiled, cfg, &capRes, false, resumePDF, coverPDF, job.CompensationParsed)

			// Save capture cache under the canonical formCacheKey for reuse across job/triage/approve.
			if !capLoaded {
				if mkErr := os.MkdirAll(filepath.Dir(cachePath), 0o700); mkErr == nil {
					if raw, mErr := json.MarshalIndent(capRes, "", "  "); mErr == nil {
						if wErr := atomicWriteFile(cachePath, raw, 0o600); wErr != nil {
							s.emitWarning("run", ws.UserSlug, fmt.Sprintf("persist form cache failed: %v", wErr))
						}
					}
				}
			}

			var bulletIDs []string
			prepModelUsed := ""
			if !hasBundle && hasJob {
				canaryExcluded := capRes.Schema.CountryDropdownHasUsr != nil && !*capRes.Schema.CountryDropdownHasUsr
				var brief *domain.CompanyIntelBrief
				if !canaryExcluded && job.CompanySlug != "" {
					if b, ok := s.resolveBriefForJob(ctx, ws, cfg, st, userID, compiled.Identity, job, opts.Unattended && s.resolveSearchProvider(cfg) == nil, nowFn); ok {
						brief = &b
					}
				}
				blockerHint := capRes.PrimaryBlocker
				blockerDetail := capRes.PrimaryBlockerNotes
				if blockerHint == domain.BlockerNone {
					blockerHint = domain.BlockerPrepareOnly
				}
				prepOut, pErr := s.prepareTailoredBundle(ctx, bundlePrepInput{
					WS:                ws,
					Cfg:               cfg,
					Compiled:          compiled,
					Store:             st,
					UserID:            userID,
					Slug:              slug,
					Job:               job,
					Brief:             brief,
					Form:              &capRes,
					OfflineLinks:      true,
					DeterministicOnly: canaryExcluded,
					PrintEngine:       printEng,
					Blocker:           blockerHint,
					BlockerDetail:     blockerDetail,
					Now:               nowFn().UTC(),
				})
				if pErr != nil {
					s.emitWarning("run", ws.UserSlug, fmt.Sprintf("prepare bundle for %s failed: %v", slug, pErr))
					report.PendingSlugs = append(report.PendingSlugs, slug)
					report.BlockerBreakdown["PREP_ERROR"]++
					continue
				}
				if prepOut.ResumePDFPath != "" {
					resumePDF = prepOut.ResumePDFPath
				}
				if prepOut.CoverPDFPath != "" {
					coverPDF = prepOut.CoverPDFPath
				}
				tgt.QAClean = prepOut.QAPassed
				tgt.ATSScore = prepOut.ATSScore.Total
				tgt.HumanHits = prepOut.HumanizerFixes
				bulletIDs = prepOut.BulletIDs
				prepModelUsed = prepOut.ModelUsed
				// Refresh form file upload suggestions after PDFs are rendered.
				s.classifyCapturedForm(ctx, st, userID, compiled, cfg, &capRes, false, resumePDF, coverPDF, job.CompensationParsed)
			}

			approved := false
			declined := false
			if mode == domain.ApplyModeConfirmEach && !opts.Unattended {
				roleLabel := tgt.Title
				if roleLabel == "" {
					roleLabel = slug
				}
				ok, answered, aErr := s.interactor.RequestApproval(ctx, ApprovalRequest{
					Slug:    slug,
					Company: tgt.Company,
					Role:    roleLabel,
					Summary: tgt.ApplyURL,
				})
				if aErr == nil && answered {
					if ok {
						approved = true
					} else {
						declined = true
					}
				}
			}

			out, exErr := apply.Execute(ctx, apply.Request{
				Workspace:      ws,
				Slug:           slug,
				JobID:          tgt.JobID,
				Title:          tgt.Title,
				Company:        tgt.Company,
				CompanyURL:     tgt.CompanyURL,
				ApplyURL:       tgt.ApplyURL,
				Capture:        capRes,
				QAClean:        tgt.QAClean,
				ATSScore:       tgt.ATSScore,
				RequiredSkills: tgt.RequiredSkills,
				UserApproved:   approved,
				UserDeclined:   declined,
				Submitter:      submitter,
				ResumePDFPath:  resumePDF,
				CoverPDFPath:   coverPDF,
				Policy: apply.Policy{
					ApplyMode:              mode,
					DailyApplyCap:          cfg.Limits.DailyApplyCap,
					PerCompanyCooldownDays: cfg.Limits.PerCompanyCooldownDays,
					AppliedToday:           appliedToday,
					AlreadyAppliedJob:      isAlreadyApplied(ledger, tgt.JobID, slug),
					CompanyLastAppliedAt:   lastAppliedForCompany(ws, ledger, jobCompanySlug, tgt.Company),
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
			if prepModelUsed == "" || prepModelUsed == "deterministic" {
				report.DeterministicSaved++
			}

			now := nowFn().UTC()
			rec := ledger[slug]
			rec.JobID = tgt.JobID
			rec.Slug = slug
			rec.State = out.State
			rec.Channel = out.Channel
			if len(bulletIDs) > 0 {
				rec.BulletIDs = bulletIDs
			}
			if rec.DiscoveredAt.IsZero() {
				rec.DiscoveredAt = now
			}
			rec.UpdatedAt = now
			rec.Blocker = out.Blocker
			if rec.Outcome == "" {
				rec.Outcome = domain.OutcomePending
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

			logRun.Info("target", fmt.Sprintf("%s -> %s (blocker=%s)", slug, out.State, out.Blocker), map[string]any{
				"slug":    slug,
				"state":   string(out.State),
				"blocker": string(out.Blocker),
				"mode":    string(mode),
				"detail":  out.BlockerDetail,
			})
			sink.Emit(Event{
				Kind:      EventJobCompleted,
				Stage:     "run",
				Message:   fmt.Sprintf("%s -> %s", slug, out.State),
				UserSlug:  ws.UserSlug,
				Timestamp: now,
				Data: map[string]any{
					"phase":   "done_item",
					"current": i + 1,
					"total":   len(targets),
					"slug":    slug,
					"state":   string(out.State),
					"blocker": string(out.Blocker),
				},
			})
		}

		// Pull pending questions, never-silent rejected summary, and AI call stats (with offline fallback).
		if st != nil && userID > 0 {
			if qs, qErr := st.ListPendingQuestions(ctx, userID, true); qErr == nil {
				report.PendingQuestionsCount = len(qs)
			}
			if ais, ok := st.(ports.AIStore); ok {
				if aiSum, aErr := ais.SummarizeAICallsSince(ctx, userID, started); aErr == nil {
					report.AICallsCount = aiSum.Calls
					report.CloudTokensUsed = aiSum.CloudTokens
					report.LocalTokensUsed = aiSum.LocalTokens
				}
			}
		} else {
			if qs, qErr := readPendingQuestionsJSON(ws.StateDir, true); qErr == nil {
				report.PendingQuestionsCount = len(qs)
			}
		}
		if evals, eErr := s.loadStoredEvaluations(ctx, ws, st, userID, 10000); eErr == nil {
			for _, ev := range evals {
				if !ev.HardFilterPassed || ev.EligibilityStatus == domain.EligibilityIneligible {
					report.RejectedCount++
					for _, d := range ev.Disqualifiers {
						report.RejectedByReason[d]++
					}
				}
			}
		}

		if err := saveApplicationsLedger(ws.StateDir, ledger); err != nil {
			s.emitWarning("run", ws.UserSlug, fmt.Sprintf("save applications ledger: %v", err))
		}

		report.FinishedAt = nowFn().UTC()
		reportPath, rErr := writeRunReport(ws, report)
		if rErr != nil {
			return fmt.Errorf("write run report: %w", rErr)
		}
		report.ReportPath = reportPath

		sink.Emit(Event{
			Kind:      EventRunSummary,
			Stage:     "run",
			Message:   fmt.Sprintf("applied=%d pending=%d report=%s", len(report.AppliedSlugs), len(report.PendingSlugs), reportPath),
			UserSlug:  ws.UserSlug,
			Timestamp: report.FinishedAt,
			Data: map[string]any{
				"phase":             "done",
				"current":           len(targets),
				"total":             len(targets),
				"applied":           len(report.AppliedSlugs),
				"pending":           len(report.PendingSlugs),
				"awaiting_approval": report.BlockerBreakdown["AWAITING_APPROVAL"],
				"rejected_count":    report.RejectedCount,
				"blocker_breakdown": report.BlockerBreakdown,
				"report_path":       reportPath,
			},
		})
		return nil
	}

	if err := s.withWorkspaceLock(ctx, st, userID, ws.UserSlug, execBatch); err != nil {
		logRun.Finish(err, "")
		return report, err
	}
	logRun.Finish(nil, fmt.Sprintf("applied=%d pending=%d rejected=%d", len(report.AppliedSlugs), len(report.PendingSlugs), report.RejectedCount))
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
	if slug != "" {
		s.invalidateCachedAudit(ws.UserSlug, slug)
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

	var result apply.Outcome
	err = s.withWorkspaceLock(ctx, st, userID, ws.UserSlug, func() error {
		ledger := s.loadMergedApplicationsLedger(ctx, ws, st, userID)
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
				return domain.NewError(domain.ErrKindNotFound, "app.ApproveApplication", "no applications awaiting approval", domain.ErrNotFound)
			}
			slug = keys[0]
		}

		if rec, exists := ledger[slug]; exists && rec.State != domain.StateAwaitingApproval {
			return domain.NewError(domain.ErrKindConflict, "app.ApproveApplication", fmt.Sprintf("application %q is in state %s (expected awaiting_approval)", slug, rec.State), domain.ErrConflict)
		}

		pendingDir, cErr := workspace.Confine(ws.PendingDir, slug)
		if cErr != nil {
			return fmt.Errorf("confine pending dir: %w", cErr)
		}
		handoffRaw, rErr := os.ReadFile(filepath.Join(pendingDir, "handoff.json"))
		if rErr != nil {
			return domain.NewError(domain.ErrKindNotFound, "app.ApproveApplication", fmt.Sprintf("handoff not found for %q", slug), rErr)
		}
		var hp apply.HandoffPayload
		if uErr := json.Unmarshal(handoffRaw, &hp); uErr != nil {
			return fmt.Errorf("decode handoff.json: %w", uErr)
		}

		now := time.Now().UTC()
		if !approve {
			hp.Status = "MANUAL_HANDOFF"
			hp.Blocker = domain.BlockerUserDeclined
			hp.BlockerDetail = "user declined submission"
			handoffPath, hErr := apply.WriteHandoff(pendingDir, hp)
			if hErr != nil {
				return fmt.Errorf("write declined handoff: %w", hErr)
			}
			rec := ledger[slug]
			rec.Slug = slug
			rec.JobID = firstNonEmptyStr(rec.JobID, hp.JobID)
			rec.State = domain.StateManualHandoff
			rec.Blocker = domain.BlockerUserDeclined
			rec.UpdatedAt = now
			if rec.Outcome == "" {
				rec.Outcome = domain.OutcomePending
			}
			ledger[slug] = rec
			if wErr := saveApplicationsLedger(ws.StateDir, ledger); wErr != nil {
				s.emitWarning("approve", ws.UserSlug, fmt.Sprintf("save applications ledger: %v", wErr))
			}
			if js, ok := st.(ports.JobApplicationStore); ok && userID > 0 {
				if uErr := js.UpsertApplication(ctx, userID, rec); uErr != nil {
					s.emitWarning("approve", ws.UserSlug, fmt.Sprintf("db upsert application: %v", uErr))
				}
			}
			result = apply.Outcome{
				Slug:        slug,
				State:       domain.StateManualHandoff,
				Blocker:     domain.BlockerUserDeclined,
				BundleDir:   pendingDir,
				HandoffPath: handoffPath,
				Channel:     domain.ChannelManual,
			}
			return nil
		}

		compiled, kbErr := s.loadOrCompileKB(ctx, ws)
		if kbErr != nil {
			s.emitWarning("approve", ws.UserSlug, fmt.Sprintf("continuing without compiled kb: %v", kbErr))
		}
		var browserCap form.BrowserCapturer
		if submitter == nil {
			eng, oErr := cdp.Open(ctx, cdp.Options{
				ChromiumPath: cfg.Browser.ChromiumPath,
				Headless:     cfg.Browser.Headless,
				MaxTabs:      cfg.Browser.MaxTabs,
			})
			if oErr != nil {
				return fmt.Errorf("open browser for approve: %w", oErr)
			}
			defer func() {
				if closeErr := eng.Close(); closeErr != nil {
					s.emitWarning("approve", ws.UserSlug, fmt.Sprintf("close browser: %v", closeErr))
				}
			}()
			submitter = eng
			browserCap = eng
		} else if bc, ok := submitter.(form.BrowserCapturer); ok {
			browserCap = bc
		}

		resumePDF, coverPDF := existingBundlePDFs(ws, slug)
		capRes := loadCachedForm(ws.StateDir, formCacheKey(hp.JobID, hp.ApplyURL), slug)
		if len(capRes.Schema.Fields) == 0 {
			var fErr error
			capRes, fErr = form.CaptureForm(ctx, hp.ApplyURL, form.CaptureOptions{
				Browser: browserCap,
				Now:     time.Now,
			})
			if fErr != nil {
				return fmt.Errorf("recapture form for approval: %w", fErr)
			}
		}

		storedJobs, sjErr := s.loadStoredJobs(ctx, ws, st, userID, 10000)
		if sjErr != nil {
			s.emitWarning("approve", ws.UserSlug, fmt.Sprintf("load stored jobs: %v", sjErr))
		}
		jobCompanySlug := make(map[string]string, len(storedJobs))
		var jobComp *domain.CompensationRange
		for _, j := range storedJobs {
			if j.CanonicalID != "" && j.CompanySlug != "" {
				jobCompanySlug[j.CanonicalID] = j.CompanySlug
			}
			if (hp.JobID != "" && j.CanonicalID == hp.JobID) || (hp.ApplyURL != "" && j.ApplyURL == hp.ApplyURL) {
				jobComp = j.CompensationParsed
			}
		}
		s.classifyCapturedForm(ctx, st, userID, compiled, cfg, &capRes, false, resumePDF, coverPDF, jobComp)

		qaClean := false
		if hp.QAPassed != nil {
			qaClean = *hp.QAPassed
		}

		out, exErr := apply.Execute(ctx, apply.Request{
			Workspace:      ws,
			Slug:           slug,
			JobID:          hp.JobID,
			Title:          hp.Title,
			Company:        hp.Company,
			ApplyURL:       hp.ApplyURL,
			CompanyURL:     hp.CompanyURL,
			Capture:        capRes,
			QAClean:        qaClean,
			ATSScore:       hp.ATSScore,
			RequiredSkills: hp.RequiredSkills,
			UserApproved:   true,
			Submitter:      submitter,
			ResumePDFPath:  resumePDF,
			CoverPDFPath:   coverPDF,
			Policy: apply.Policy{
				ApplyMode:              domain.ApplyModeConfirmEach,
				DailyApplyCap:          cfg.Limits.DailyApplyCap,
				PerCompanyCooldownDays: cfg.Limits.PerCompanyCooldownDays,
				AppliedToday:           countAppliedSince(ledger, now.Truncate(24*time.Hour)),
				AlreadyAppliedJob:      isAlreadyApplied(ledger, hp.JobID, slug),
				CompanyLastAppliedAt:   lastAppliedForCompany(ws, ledger, jobCompanySlug, hp.Company),
			},
		})
		if exErr != nil {
			return fmt.Errorf("approve execute: %w", exErr)
		}
		rec := ledger[slug]
		rec.Slug = slug
		rec.JobID = firstNonEmptyStr(rec.JobID, hp.JobID)
		rec.State = out.State
		rec.Channel = out.Channel
		rec.Blocker = out.Blocker
		rec.UpdatedAt = now
		if rec.Outcome == "" {
			rec.Outcome = domain.OutcomePending
		}
		if out.Submitted {
			rec.SubmittedAt = &now
		}
		ledger[slug] = rec
		if wErr := saveApplicationsLedger(ws.StateDir, ledger); wErr != nil {
			s.emitWarning("approve", ws.UserSlug, fmt.Sprintf("save applications ledger: %v", wErr))
		}
		if js, ok := st.(ports.JobApplicationStore); ok && userID > 0 {
			if uErr := js.UpsertApplication(ctx, userID, rec); uErr != nil {
				s.emitWarning("approve", ws.UserSlug, fmt.Sprintf("db upsert application: %v", uErr))
			}
		}
		result = out
		return nil
	})
	return result, err
}

// MarkApplicationState transitions an application bundle/state manually.
func (s *Service) MarkApplicationState(ctx context.Context, userSlug, slug string, state domain.ApplicationState) (domain.ApplicationRecord, error) {
	if !domain.IsValidApplicationState(state) {
		return domain.ApplicationRecord{}, domain.NewError(domain.ErrKindValidationFailed, "app.MarkApplicationState", fmt.Sprintf("invalid application state %q", state), domain.ErrValidationFailed)
	}
	ws, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return domain.ApplicationRecord{}, err
	}
	s.invalidateCachedAudit(ws.UserSlug, slug)
	st, owned, _, dbErr := s.openStoreIfAvailable(ctx, cfg)
	if dbErr != nil {
		s.emitWarning("mark", ws.UserSlug, fmt.Sprintf("postgres unavailable: %v", dbErr))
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
	var rec domain.ApplicationRecord
	err = s.withWorkspaceLock(ctx, st, userID, ws.UserSlug, func() error {
		switch state {
		case domain.StateApplied:
			if _, tErr := apply.TransitionFolder(ws, slug, ws.AppliedDir); tErr != nil {
				return fmt.Errorf("move to applied: %w", tErr)
			}
		case domain.StateArchived:
			if _, tErr := apply.TransitionFolder(ws, slug, ws.ArchiveDir); tErr != nil {
				return fmt.Errorf("move to archive: %w", tErr)
			}
		case domain.StateReadyPending, domain.StateManualHandoff, domain.StateAwaitingApproval:
			if _, tErr := apply.TransitionFolder(ws, slug, ws.PendingDir); tErr != nil {
				return fmt.Errorf("move to pending: %w", tErr)
			}
		case domain.StateDiscovered, domain.StateFilteredOut, domain.StateCandidate,
			domain.StateEligibilityRejected, domain.StateExpired, domain.StateSkipped,
			domain.StateResearching, domain.StateNeedsUserInput, domain.StateTailoring,
			domain.StateQAFailed, domain.StateSubmitting, domain.StateAssessmentPrep,
			domain.StateInterviewing, domain.StateOffer, domain.StateRejected,
			domain.StateWithdrawn:
		}
		now := time.Now().UTC()
		ledger := s.loadMergedApplicationsLedger(ctx, ws, st, userID)
		var exists bool
		rec, exists = ledger[slug]
		if !exists {
			if _, _, locErr := locateBundleWithBucket(ws, slug); locErr != nil {
				return domain.NewError(domain.ErrKindNotFound, "app.MarkApplicationState", fmt.Sprintf("application %q not found", slug), domain.ErrNotFound)
			}
		}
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
		if wErr := saveApplicationsLedger(ws.StateDir, ledger); wErr != nil {
			return fmt.Errorf("save ledger: %w", wErr)
		}
		if st != nil && userID > 0 {
			if js, ok := st.(ports.JobApplicationStore); ok {
				if uErr := js.UpsertApplication(ctx, userID, rec); uErr != nil {
					s.emitWarning("mark", ws.UserSlug, fmt.Sprintf("db upsert application: %v", uErr))
				}
			}
		}
		return nil
	})
	return rec, err
}

// ListReports loads all saved JSON run reports sorted newest first.
func (s *Service) ListReports(userSlug string) ([]RunReportPayload, error) {
	ws, _, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(ws.ReportsDir)
	if err != nil {
		return nil, domain.NewError(domain.ErrKindNotFound, "app.ListReports", "no reports found", err)
	}
	var jsonFiles []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".json") {
			jsonFiles = append(jsonFiles, e.Name())
		}
	}
	if len(jsonFiles) == 0 {
		return nil, domain.NewError(domain.ErrKindNotFound, "app.ListReports", "no reports found", domain.ErrNotFound)
	}
	sort.Sort(sort.Reverse(sort.StringSlice(jsonFiles)))
	out := make([]RunReportPayload, 0, len(jsonFiles))
	for _, name := range jsonFiles {
		raw, rErr := os.ReadFile(filepath.Join(ws.ReportsDir, name))
		if rErr != nil {
			continue
		}
		var rep RunReportPayload
		if json.Unmarshal(raw, &rep) == nil {
			out = append(out, rep)
		}
	}
	return out, nil
}

// GetLastReport loads the latest saved JSON run report.
func (s *Service) GetLastReport(userSlug string) (RunReportPayload, error) {
	reps, err := s.ListReports(userSlug)
	if err != nil {
		return RunReportPayload{}, err
	}
	if len(reps) == 0 {
		return RunReportPayload{}, domain.NewError(domain.ErrKindNotFound, "app.GetLastReport", "no reports found", domain.ErrNotFound)
	}
	return reps[0], nil
}

// GeneratePrep creates an offline interactive practice prep-app and study guide
// calibrated to the bundle's role, required skills, KB gaps, and assessment signals.
func (s *Service) GeneratePrep(ctx context.Context, userSlug, slug string) (prep.Result, error) {
	ws, cfg, err := s.resolveUserAndConfig(userSlug)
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

	in := prep.Input{
		Slug:        slug,
		Role:        slug,
		GeneratedAt: time.Now().UTC(),
	}

	var hp apply.HandoffPayload
	if raw, rErr := os.ReadFile(filepath.Join(bundleDir, "handoff.json")); rErr == nil {
		if json.Unmarshal(raw, &hp) == nil {
			in.Company = firstNonEmptyStr(in.Company, hp.Company)
			in.Role = firstNonEmptyStr(hp.Title, in.Role)
			in.Skills = append(in.Skills, hp.RequiredSkills...)
		}
	}

	compiled, kbErr := s.loadOrCompileKB(ctx, ws)
	userSkills := make(map[string]float64)
	if kbErr == nil {
		for _, sk := range compiled.Skills {
			userSkills[strings.ToLower(strings.TrimSpace(sk.CanonicalName))] = compute.MaturityWeight(sk.Maturity)
		}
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

	jobID := hp.JobID
	if jobID == "" {
		ledger := s.loadMergedApplicationsLedger(ctx, ws, st, userID)
		if rec, ok := ledger[slug]; ok {
			jobID = rec.JobID
		}
	}

	var companySlug string
	if jobs, jErr := s.loadStoredJobs(ctx, ws, st, userID, 10000); jErr == nil {
		for _, j := range jobs {
			if (jobID != "" && j.CanonicalID == jobID) || (hp.ApplyURL != "" && j.ApplyURL == hp.ApplyURL) {
				in.Company = firstNonEmptyStr(j.Company, in.Company)
				in.Role = firstNonEmptyStr(j.Title, in.Role)
				companySlug = j.CompanySlug
				in.Skills = append(in.Skills, j.RequiredSkills...)
				in.Assessments = append(in.Assessments, j.AssessmentSignals...)
				break
			}
		}
	}

	if companySlug != "" {
		if brief, ok := s.loadCachedBrief(ctx, st, userID, ws.StateDir, companySlug); ok {
			in.Assessments = append(in.Assessments, brief.AssessmentHints...)
		}
	}

	if len(in.Skills) > 0 && len(userSkills) > 0 {
		dag := compute.NewSkillDAG()
		cov := dag.ScoreCoverage(userSkills, in.Skills, nil)
		// Put explicit skill gaps first so study focus emphasizes weak areas.
		prioritized := make([]string, 0, len(in.Skills))
		prioritized = append(prioritized, cov.GapFlags...)
		prioritized = append(prioritized, in.Skills...)
		in.Skills = uniqueEvalStrings(prioritized)
	} else if len(in.Skills) == 0 && kbErr == nil {
		for _, sk := range compiled.Skills {
			in.Skills = append(in.Skills, sk.CanonicalName)
		}
	}
	in.Assessments = uniqueEvalStrings(in.Assessments)

	var res prep.Result
	err = s.withWorkspaceLock(ctx, st, userID, ws.UserSlug, func() error {
		var gErr error
		res, gErr = prep.Generate(bundleDir, in)
		if gErr != nil {
			return fmt.Errorf("generate prep: %w", gErr)
		}
		return nil
	})
	return res, err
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
		keys := make([]string, 0, len(rep.BlockerBreakdown))
		for k := range rep.BlockerBreakdown {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			fmt.Fprintf(&sb, "- `%s`: %d\n", k, rep.BlockerBreakdown[k])
		}
		sb.WriteString("\n")
	}
	if len(rep.RejectedByReason) > 0 {
		sb.WriteString("## Rejected Reasons\n")
		keys := make([]string, 0, len(rep.RejectedByReason))
		for k := range rep.RejectedByReason {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			fmt.Fprintf(&sb, "- `%s`: %d\n", k, rep.RejectedByReason[k])
		}
		sb.WriteString("\n")
	}
	if len(rep.ATSScores) > 0 {
		sb.WriteString("## ATS Scores\n")
		keys := make([]string, 0, len(rep.ATSScores))
		for k := range rep.ATSScores {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			fmt.Fprintf(&sb, "- `%s`: %d/100\n", k, rep.ATSScores[k])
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

func loadCachedForm(stateDir string, keys ...string) form.CaptureResult {
	for _, k := range keys {
		clean := strings.TrimSpace(k)
		if clean == "" {
			continue
		}
		p := filepath.Join(stateDir, "forms", slugifyCompany(clean)+".json")
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var capRes form.CaptureResult
		if err := json.Unmarshal(raw, &capRes); err == nil && len(capRes.Schema.Fields) > 0 {
			if !capRes.Schema.CapturedAt.IsZero() && time.Since(capRes.Schema.CapturedAt) > osint.TTLCanaryDefault {
				continue
			}
			return capRes
		}
	}
	return form.CaptureResult{}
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

func (s *Service) selectStoredBatchTargets(
	ctx context.Context,
	ws workspace.Paths,
	st ports.Store,
	userID int64,
	compiled domain.CompiledKB,
	cfg config.Config,
	jobs []domain.NormalizedJob,
	ledger map[string]domain.ApplicationRecord,
	now time.Time,
) []BatchTarget {
	if len(jobs) == 0 {
		return nil
	}
	evals, evErr := s.loadStoredEvaluations(ctx, ws, st, userID, 10000)
	if evErr != nil {
		s.emitWarning("run", ws.UserSlug, fmt.Sprintf("load stored evaluations: %v", evErr))
	}
	evaluatedIDs := make(map[string]struct{}, len(evals))
	for _, ev := range evals {
		evaluatedIDs[ev.JobID] = struct{}{}
	}
	var unevaluated []domain.NormalizedJob
	for _, j := range jobs {
		if _, ok := evaluatedIDs[j.CanonicalID]; !ok {
			unevaluated = append(unevaluated, j)
		}
	}
	if len(unevaluated) > 0 {
		packExt := loadLocalPackExtensions(ws)
		freshEvals, _, bErr := EvaluateBatch(ctx, unevaluated, compiled, cfg, EvaluateOptions{
			ExtraSkills:   packExt.Skills,
			ExtraAgencies: packExt.Agencies,
			ExtraEOR:      packExt.EORProviders,
			ExtraDisq:     packExt.Disqualifiers,
			StateDir:      ws.StateDir,
			HTMLCleaner:   s.seams.HTMLCleaner,
			Ranker:        s.seams.Ranker,
		}, st, userID, now)
		if bErr != nil {
			s.emitWarning("run", ws.UserSlug, fmt.Sprintf("evaluate stored jobs: %v", bErr))
			if len(evals) == 0 {
				return nil
			}
		} else {
			evals = append(evals, freshEvals...)
			if pErr := s.persistEvaluations(ctx, ws, st, userID, evals); pErr != nil {
				s.emitWarning("run", ws.UserSlug, fmt.Sprintf("persist evaluations: %v", pErr))
			}
		}
	}
	jobByID := make(map[string]domain.NormalizedJob, len(jobs))
	for _, j := range jobs {
		jobByID[j.CanonicalID] = j
	}
	sort.Slice(evals, func(i, j int) bool { return evals[i].ScoreTotal > evals[j].ScoreTotal })

	maxN := cfg.Workspace.MaxCandidatesPerRun
	if maxN <= 0 {
		maxN = 15
	}
	var out []BatchTarget
	for _, ev := range evals {
		if len(out) >= maxN {
			break
		}
		if !ev.HardFilterPassed || ev.EligibilityStatus == domain.EligibilityIneligible || len(ev.ScamFlags) > 0 || ev.ScoreTotal < cfg.Filters.MinScore {
			continue
		}
		job, ok := jobByID[ev.JobID]
		if !ok || strings.TrimSpace(job.ApplyURL) == "" {
			continue
		}
		slug := buildBundleSlug(job)
		if isAlreadyApplied(ledger, job.CanonicalID, slug) {
			continue
		}
		if rec, exists := ledger[slug]; exists {
			if rec.State == domain.StateAwaitingApproval || rec.State == domain.StateArchived || rec.State == domain.StateSkipped {
				continue
			}
			switch rec.Blocker {
			case domain.BlockerUserDeclined, domain.BlockerOwnWordsRequired, domain.BlockerAIInstructionReview, domain.BlockerAntiBot, domain.BlockerAuthRequired, domain.BlockerEmailVerification, domain.BlockerCountryExcluded:
				continue
			case domain.BlockerNone, domain.BlockerSPA, domain.BlockerMissingRequiredFact, domain.BlockerDailyCapReached, domain.BlockerDuplicateJob, domain.BlockerCompanyCooldown, domain.BlockerPrepareOnly:
				// These blockers may be resolved on a later batch run.
			}
		}
		tgt := BatchTarget{
			Slug:           slug,
			JobID:          job.CanonicalID,
			Title:          job.Title,
			Company:        job.Company,
			ApplyURL:       job.ApplyURL,
			QAClean:        false,
			RequiredSkills: job.RequiredSkills,
		}
		if raw, rErr := os.ReadFile(filepath.Join(ws.PendingDir, slug, "handoff.json")); rErr == nil {
			var hp apply.HandoffPayload
			if json.Unmarshal(raw, &hp) == nil {
				if hp.QAPassed != nil {
					tgt.QAClean = *hp.QAPassed
				}
				tgt.ATSScore = hp.ATSScore
			}
		}
		out = append(out, tgt)
	}
	return out
}

func (s *Service) loadMergedApplicationsLedger(ctx context.Context, ws workspace.Paths, st ports.Store, userID int64) map[string]domain.ApplicationRecord {
	ledger := loadApplicationsLedger(ws.StateDir)
	if js, ok := st.(ports.JobApplicationStore); ok && userID > 0 {
		if rows, err := js.ListApplications(ctx, userID, ""); err == nil {
			for _, rec := range rows {
				existing, has := ledger[rec.Slug]
				if !has || rec.UpdatedAt.After(existing.UpdatedAt) {
					ledger[rec.Slug] = rec
				}
			}
		}
	}
	return ledger
}

func existingBundlePDFs(ws workspace.Paths, slug string) (resumePDF, coverPDF string) {
	dir, err := workspace.Confine(ws.PendingDir, slug)
	if err != nil {
		return "", ""
	}
	rp := filepath.Join(dir, "resume.pdf")
	if info, sErr := os.Stat(rp); sErr == nil && !info.IsDir() {
		resumePDF = rp
	}
	cp := filepath.Join(dir, "cover-letter.pdf")
	if info, sErr := os.Stat(cp); sErr == nil && !info.IsDir() {
		coverPDF = cp
	}
	return resumePDF, coverPDF
}

func lastAppliedForCompany(ws workspace.Paths, ledger map[string]domain.ApplicationRecord, jobCompanySlug map[string]string, company string) *time.Time {
	targetSlug := slugifyCompany(company)
	if targetSlug == "" || targetSlug == "unknown" {
		return nil
	}
	var latest *time.Time
	for slug, rec := range ledger {
		if rec.State != domain.StateApplied || rec.SubmittedAt == nil {
			continue
		}
		matched := strings.HasPrefix(strings.ToLower(slug), targetSlug+"-") || strings.EqualFold(slug, targetSlug)
		if !matched && rec.JobID != "" {
			if cs, ok := jobCompanySlug[rec.JobID]; ok && slugifyCompany(cs) == targetSlug {
				matched = true
			}
		}
		if !matched {
			for _, root := range []string{ws.AppliedDir, ws.PendingDir, ws.ArchiveDir} {
				raw, rErr := os.ReadFile(filepath.Join(root, slug, "handoff.json"))
				if rErr != nil {
					continue
				}
				var hp apply.HandoffPayload
				if json.Unmarshal(raw, &hp) == nil && hp.Company != "" && slugifyCompany(hp.Company) == targetSlug {
					matched = true
					break
				}
			}
		}
		if matched {
			if latest == nil || rec.SubmittedAt.After(*latest) {
				t := *rec.SubmittedAt
				latest = &t
			}
		}
	}
	return latest
}
