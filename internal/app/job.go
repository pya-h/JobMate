package app

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/pya-h/JobMate/internal/ai/redact"
	"github.com/pya-h/JobMate/internal/ai/router"
	"github.com/pya-h/JobMate/internal/browser/cdp"
	"github.com/pya-h/JobMate/internal/compute"
	"github.com/pya-h/JobMate/internal/deliver/humanize"
	"github.com/pya-h/JobMate/internal/deliver/plan"
	"github.com/pya-h/JobMate/internal/deliver/render"
	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/fetch"
	"github.com/pya-h/JobMate/internal/kb"
	"github.com/pya-h/JobMate/internal/ports"
	"github.com/pya-h/JobMate/internal/qa"
	"github.com/pya-h/JobMate/internal/workspace"
)

type JobOptions struct {
	OfflineLinks      bool
	DeterministicOnly bool
	Fetcher           *fetch.Fetcher
	PrintEngine       cdp.PrintEngine
	Now               func() time.Time
}

type JobResult struct {
	UserSlug        string          `json:"user_slug"`
	Slug            string          `json:"slug"`
	JobID           string          `json:"job_id"`
	Title           string          `json:"title"`
	Company         string          `json:"company"`
	ATSType         string          `json:"ats_type,omitempty"`
	ApplyURL        string          `json:"apply_url"`
	BundleDir       string          `json:"bundle_dir"`
	PDFRendered     bool            `json:"pdf_rendered"`
	CoverLetterSent bool            `json:"cover_letter_included"`
	ATSScore        qa.ATSScorecard `json:"ats_score"`
	QAPassed        bool            `json:"qa_passed"`
	QAIssues        []qa.Issue      `json:"qa_issues,omitempty"`
	HumanizerFixes  int             `json:"humanizer_fixes"`
	PDFPages        int             `json:"pdf_pages,omitempty"`
	PDFReadingOrder bool            `json:"pdf_reading_order"`
	ScaleUsed       float64         `json:"scale_used,omitempty"`
	ModelUsed       string          `json:"model_used,omitempty"`
}

type AuditOptions struct {
	OfflineLinks bool
}

type AuditResult struct {
	UserSlug  string             `json:"user_slug"`
	Slug      string             `json:"slug"`
	BundleDir string             `json:"bundle_dir"`
	Passed    bool               `json:"passed"`
	ATSScore  qa.ATSScorecard    `json:"ats_score"`
	PDF       qa.PDFVerification `json:"pdf"`
	Humanizer humanize.Report    `json:"humanizer"`
	Issues    []qa.Issue         `json:"issues,omitempty"`
	Links     []qa.LinkStatus    `json:"links,omitempty"`
	MetricCnt int                `json:"metric_count"`
}

// ProcessJobURL executes the single-job vertical slice: fetch -> plan ->
// humanize -> render -> CDP PDF balance -> deterministic QA -> pending bundle.
func (s *Service) ProcessJobURL(ctx context.Context, userSlug, rawURL string, opts JobOptions) (JobResult, error) {
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn().UTC()

	ws, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return JobResult{}, err
	}
	if err := ws.EnsureDirs(); err != nil {
		return JobResult{}, fmt.Errorf("ensure workspace dirs: %w", err)
	}

	compiled, err := s.loadOrCompileKB(ctx, ws)
	if err != nil {
		return JobResult{}, err
	}

	st, owned, _, dbErr := s.openStoreIfAvailable(ctx, cfg)
	if dbErr != nil {
		s.emitWarning("job", ws.UserSlug, fmt.Sprintf("continuing without postgres persistence: %v", dbErr))
		st = nil
	}
	if owned && st != nil {
		defer st.Close()
	}
	var userID int64
	if st != nil {
		user, uErr := st.EnsureUser(ctx, ws.UserSlug)
		if uErr != nil {
			return JobResult{}, fmt.Errorf("ensure user: %w", uErr)
		}
		userID = user.ID
	}

	var result JobResult
	run := func() error {
		fetcher := opts.Fetcher
		if fetcher == nil {
			fetcher = fetch.NewFetcher(fetch.Options{Now: nowFn})
		}
		job, found, fErr := fetcher.FetchJob(ctx, rawURL)
		if fErr != nil {
			return fmt.Errorf("fetch job %s: %w", rawURL, fErr)
		}
		if !found {
			return domain.NewError(domain.ErrKindNotFound, "app.ProcessJobURL", "no job posting found at URL", domain.ErrNotFound)
		}

		if st != nil {
			if js, ok := st.(ports.JobApplicationStore); ok {
				if uErr := js.UpsertJob(ctx, userID, job); uErr != nil {
					s.emitWarning("job", ws.UserSlug, fmt.Sprintf("persist job: %v", uErr))
				}
			}
		}

		hOpts := humanize.Options{
			SanitizeUnicode:   cfg.Humanizer.SanitizeInvisibleUnicode,
			EnforceBurstiness: cfg.Humanizer.EnforceBurstiness,
			BannedPhrases:     compiled.WritingRules.BannedPhrases,
			VoiceProfile:      compiled.VoiceProfile,
		}
		if st != nil {
			if hs, ok := st.(ports.HumanizerStore); ok {
				if tells, tErr := hs.ListActiveLearnedAITells(ctx, userID); tErr == nil {
					hOpts.LearnedTells = tells
				}
				if rules, rErr := humanize.BuildNegativePromptRules(ctx, hs, userID, cfg.AI.PinnedModel, 8); rErr == nil {
					hOpts.NegativeRules = rules
				}
			}
		}

		var aiRouter *router.Router
		if !opts.DeterministicOnly {
			provs, _, _ := s.BuildProviders(cfg)
			if len(provs) > 0 {
				rOpts := router.Options{
					Mode:                   cfg.AI.Mode,
					PinnedModel:            cfg.AI.PinnedModel,
					ForceCheapForTrivial:   cfg.AI.ForceCheapForTrivial,
					AllowTrainingProviders: cfg.Privacy.AllowTrainingProviders,
					RedactPIIForCloud:      cfg.Privacy.RedactPIIForCloud,
					MaxRequestsPerRun:      cfg.Limits.MaxAIRequestsPerRun,
					DailyCloudTokenBudget:  cfg.Limits.DailyCloudTokenBudget,
					Redactor:               redact.New(compiled.Identity),
					UserID:                 userID,
				}
				if ais, ok := st.(ports.AIStore); ok && st != nil {
					rOpts.AIStore = ais
				}
				aiRouter = router.New(rOpts, provs...)
			}
		}
		hOpts.Router = aiRouter

		selPlan := plan.Build(ctx, plan.Input{
			KB:                  compiled,
			Job:                 job,
			Config:              cfg,
			Router:              aiRouter,
			NegativeConstraints: hOpts.NegativeRules,
		})

		totalFixes := humanizePlan(ctx, &selPlan, hOpts)

		resumeHTML, err := render.RenderResumeHTML(compiled, selPlan, cfg.Resume, now, 1.0)
		if err != nil {
			return fmt.Errorf("render resume html: %w", err)
		}
		resumeHTML, surgFixes := qa.SurgicalFixResumeHTML(ctx, resumeHTML, compiled, hOpts)
		totalFixes += surgFixes

		var engine cdp.PrintEngine
		var ownEngine bool
		if opts.PrintEngine != nil {
			engine = opts.PrintEngine
		} else if _, ok := cdp.ResolveBrowserBinary(cfg.Browser.ChromiumPath); ok {
			eng, oErr := cdp.Open(ctx, cdp.Options{
				ChromiumPath: cfg.Browser.ChromiumPath,
				Headless:     cfg.Browser.Headless,
				MaxTabs:      cfg.Browser.MaxTabs,
			})
			if oErr != nil {
				s.emitWarning("job", ws.UserSlug, fmt.Sprintf("CDP browser unavailable, skipping PDF render: %v", oErr))
			} else {
				engine = eng
				ownEngine = true
			}
		} else {
			s.emitWarning("job", ws.UserSlug, "no working Chromium/Chrome binary found; writing HTML deliverables without PDF")
		}
		if ownEngine && engine != nil {
			defer func() {
				if cErr := engine.Close(); cErr != nil {
					s.emitWarning("job", ws.UserSlug, fmt.Sprintf("close CDP browser: %v", cErr))
				}
			}()
		}

		var resumePDF []byte
		var scaleUsed float64
		if engine != nil {
			bal, bErr := qa.BalanceAndRenderPDF(
				ctx,
				engine,
				cfg.Resume,
				compiled.Identity.FullName,
				func(scale float64) (string, error) {
					h, rErr := render.RenderResumeHTML(compiled, selPlan, cfg.Resume, now, scale)
					if rErr != nil {
						return "", fmt.Errorf("render balanced resume html: %w", rErr)
					}
					fixed, _ := qa.SurgicalFixResumeHTML(ctx, h, compiled, hOpts)
					return fixed, nil
				},
				func() bool {
					return plan.TrimLowestRelevanceBullet(&selPlan)
				},
			)
			if bErr != nil {
				s.emitWarning("job", ws.UserSlug, fmt.Sprintf("PDF render failed: %v", bErr))
			} else {
				resumePDF = bal.PDFBytes
				scaleUsed = bal.ScaleUsed
				if finalHTML, rErr := render.RenderResumeHTML(compiled, selPlan, cfg.Resume, now, scaleUsed); rErr == nil {
					resumeHTML, _ = qa.SurgicalFixResumeHTML(ctx, finalHTML, compiled, hOpts)
				}
			}
		}

		var coverHTML, coverText string
		var coverPDF []byte
		if selPlan.IncludeCoverLetter {
			coverHTML, coverText, err = render.RenderCoverLetterHTML(compiled, job, selPlan, now)
			if err != nil {
				return fmt.Errorf("render cover letter: %w", err)
			}
			if engine != nil && coverHTML != "" {
				if pdfBytes, pErr := engine.RenderPDF(ctx, coverHTML, 1.0); pErr == nil {
					coverPDF = pdfBytes
				} else {
					s.emitWarning("job", ws.UserSlug, fmt.Sprintf("cover letter PDF render failed: %v", pErr))
				}
			}
		}

		answersMD := render.RenderApplicationAnswersMD(selPlan, nil)

		slug := buildBundleSlug(job)
		otherCompanies := collectOtherCompanies(ws, slug)
		qaRes := qa.VerifyBundle(ctx, qa.BundleInput{
			KB:              compiled,
			Job:             job,
			Config:          cfg,
			ResumeHTML:      resumeHTML,
			ResumePDF:       resumePDF,
			CoverLetterHTML: coverHTML,
			CoverLetterText: coverText,
			AnswersMD:       answersMD,
			MatchedKeywords: selPlan.MatchedKeywords,
			OtherCompanies:  otherCompanies,
			OfflineLinks:    opts.OfflineLinks,
			HumanizerOpts:   hOpts,
		})
		qaRes.HumanizerReport.Fixes += totalFixes

		if st != nil && totalFixes > 0 {
			if hs, ok := st.(ports.HumanizerStore); ok {
				rulesHit := make([]string, 0, len(qaRes.HumanizerReport.Findings))
				for _, f := range qaRes.HumanizerReport.Findings {
					rulesHit = append(rulesHit, f.RuleID)
				}
				evID := "hev-" + compute.HashBLAKE3Hex([]byte(slug + "\n" + selPlan.ModelUsed + "\n" + now.Format(time.RFC3339Nano)))[:12]
				if evErr := hs.InsertHumanizerEvent(ctx, userID, ports.HumanizerEvent{
					ID:         evID,
					DocKind:    "resume_bundle",
					Model:      selPlan.ModelUsed,
					BeforeText: fmt.Sprintf("%d automated fixes applied", totalFixes),
					AfterText:  fmt.Sprintf("%d remaining findings", len(qaRes.HumanizerReport.Findings)),
					RulesHit:   rulesHit,
				}); evErr != nil {
					s.emitWarning("job", ws.UserSlug, fmt.Sprintf("record humanizer event: %v", evErr))
				}
			}
		}

		issueMsgs := make([]string, 0, len(qaRes.Issues))
		for _, iss := range qaRes.Issues {
			issueMsgs = append(issueMsgs, fmt.Sprintf("[%s] %s: %s", iss.Code, iss.Doc, iss.Message))
		}
		notesMD := render.RenderNotesMD(render.NotesInput{
			Job:             job,
			Plan:            selPlan,
			Config:          cfg,
			ATSScore:        qaRes.ATSScore.Total,
			ATSDetails:      qaRes.ATSScore.Details,
			QAIssues:        issueMsgs,
			HumanizerReport: qaRes.HumanizerReport,
			Blocker:         domain.BlockerPrepareOnly,
			PDFPages:        qaRes.PDF.PageCount,
			PDFReadingOrder: qaRes.PDF.ReadingOrderOK,
		})

		handoffBytes, err := render.RenderHandoffJSON(render.HandoffPayload{
			Slug:               slug,
			JobID:              job.CanonicalID,
			Title:              job.Title,
			Company:            job.Company,
			ATSType:            job.ATSType,
			ApplyURL:           job.ApplyURL,
			Blocker:            domain.BlockerPrepareOnly,
			IncludeCoverLetter: selPlan.IncludeCoverLetter,
			ATSScore:           qaRes.ATSScore.Total,
			QAPassed:           qaRes.Passed,
			MatchedKeywords:    selPlan.MatchedKeywords,
			RequiredSkills:     job.RequiredSkills,
			Answers:            selPlan.Answers,
			GeneratedAt:        now,
		})
		if err != nil {
			return fmt.Errorf("render handoff json: %w", err)
		}

		bundleDir, err := workspace.Confine(ws.PendingDir, slug)
		if err != nil {
			return fmt.Errorf("confine bundle dir: %w", err)
		}
		if err := writeBundleAtomically(bundleDir, map[string][]byte{
			"resume.html":            []byte(resumeHTML),
			"application-answers.md": []byte(answersMD),
			"notes.md":               []byte(notesMD),
			"handoff.json":           handoffBytes,
		}, resumePDF, coverHTML, coverText, coverPDF); err != nil {
			return fmt.Errorf("write bundle: %w", err)
		}

		if st != nil {
			if js, ok := st.(ports.JobApplicationStore); ok {
				bulletIDs := collectPlanBulletIDs(selPlan)
				readyAt := now
				if err := js.UpsertApplication(ctx, userID, domain.ApplicationRecord{
					JobID:        job.CanonicalID,
					Slug:         slug,
					State:        domain.StateReadyPending,
					Channel:      domain.ChannelManual,
					BulletIDs:    bulletIDs,
					DiscoveredAt: job.FirstSeenAt,
					ReadyAt:      &readyAt,
					Blocker:      domain.BlockerPrepareOnly,
					Outcome:      domain.OutcomePending,
				}); err != nil {
					s.emitWarning("job", ws.UserSlug, fmt.Sprintf("persist application: %v", err))
				}
			}
		}

		result = JobResult{
			UserSlug:        ws.UserSlug,
			Slug:            slug,
			JobID:           job.CanonicalID,
			Title:           job.Title,
			Company:         job.Company,
			ATSType:         job.ATSType,
			ApplyURL:        job.ApplyURL,
			BundleDir:       bundleDir,
			PDFRendered:     len(resumePDF) > 0,
			CoverLetterSent: selPlan.IncludeCoverLetter,
			ATSScore:        qaRes.ATSScore,
			QAPassed:        qaRes.Passed,
			QAIssues:        qaRes.Issues,
			HumanizerFixes:  totalFixes,
			PDFPages:        qaRes.PDF.PageCount,
			PDFReadingOrder: qaRes.PDF.ReadingOrderOK,
			ScaleUsed:       scaleUsed,
			ModelUsed:       selPlan.ModelUsed,
		}
		return nil
	}

	if err := s.withWorkspaceLock(ctx, st, userID, run); err != nil {
		return JobResult{}, err
	}
	s.events.Emit(Event{
		Kind:      EventJobCompleted,
		Stage:     "job",
		Message:   fmt.Sprintf("prepared bundle %s (ATS %d/100, qa_passed=%t)", result.Slug, result.ATSScore.Total, result.QAPassed),
		UserSlug:  ws.UserSlug,
		Timestamp: time.Now().UTC(),
		Data: map[string]any{
			"job_id":    result.JobID,
			"slug":      result.Slug,
			"ats_score": result.ATSScore.Total,
			"qa_passed": result.QAPassed,
		},
	})
	return result, nil
}

// AuditDeliverable runs full deterministic QA, humanizer inspection, PDF
// reading-order verification, and ATS scoring on an existing bundle slug.
func (s *Service) AuditDeliverable(ctx context.Context, userSlug, slug string, opts AuditOptions) (AuditResult, error) {
	ws, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return AuditResult{}, err
	}
	bundleDir, err := locateBundleDir(ws, slug)
	if err != nil {
		return AuditResult{}, err
	}

	compiled, err := s.loadOrCompileKB(ctx, ws)
	if err != nil {
		return AuditResult{}, err
	}

	resumeHTML, err := readOptionalString(filepath.Join(bundleDir, "resume.html"))
	if err != nil {
		return AuditResult{}, fmt.Errorf("read resume.html: %w", err)
	}
	resumePDF, err := readOptionalBytes(filepath.Join(bundleDir, "resume.pdf"))
	if err != nil {
		return AuditResult{}, fmt.Errorf("read resume.pdf: %w", err)
	}
	coverHTML, err := readOptionalString(filepath.Join(bundleDir, "cover-letter.html"))
	if err != nil {
		return AuditResult{}, fmt.Errorf("read cover-letter.html: %w", err)
	}
	coverText, err := readOptionalString(filepath.Join(bundleDir, "cover-letter.txt"))
	if err != nil {
		return AuditResult{}, fmt.Errorf("read cover-letter.txt: %w", err)
	}
	answersMD, err := readOptionalString(filepath.Join(bundleDir, "application-answers.md"))
	if err != nil {
		return AuditResult{}, fmt.Errorf("read application-answers.md: %w", err)
	}

	var job domain.NormalizedJob
	var handoff render.HandoffPayload
	if rawH, hErr := readOptionalBytes(filepath.Join(bundleDir, "handoff.json")); hErr == nil && len(rawH) > 0 {
		if uErr := json.Unmarshal(rawH, &handoff); uErr != nil {
			s.emitWarning("audit", ws.UserSlug, fmt.Sprintf("parse handoff.json: %v", uErr))
		}
		job.CanonicalID = handoff.JobID
		job.Title = handoff.Title
		job.Company = handoff.Company
		job.ATSType = handoff.ATSType
		job.ApplyURL = handoff.ApplyURL
		job.RequiredSkills = handoff.RequiredSkills
	}

	hOpts := humanize.Options{
		SanitizeUnicode:   cfg.Humanizer.SanitizeInvisibleUnicode,
		EnforceBurstiness: cfg.Humanizer.EnforceBurstiness,
		BannedPhrases:     compiled.WritingRules.BannedPhrases,
		VoiceProfile:      compiled.VoiceProfile,
	}

	st, owned, _, dbErr := s.openStoreIfAvailable(ctx, cfg)
	if dbErr == nil && st != nil {
		if owned {
			defer st.Close()
		}
		if user, found, uErr := st.FindUser(ctx, ws.UserSlug); uErr == nil && found {
			if js, ok := st.(ports.JobApplicationStore); ok && handoff.JobID != "" {
				if storedJob, jFound, jErr := js.GetJob(ctx, user.ID, handoff.JobID); jErr == nil && jFound {
					job = storedJob
				}
			}
			if hs, ok := st.(ports.HumanizerStore); ok {
				if tells, tErr := hs.ListActiveLearnedAITells(ctx, user.ID); tErr == nil {
					hOpts.LearnedTells = tells
				}
			}
		}
	}

	otherCompanies := collectOtherCompanies(ws, slug)
	qaRes := qa.VerifyBundle(ctx, qa.BundleInput{
		KB:              compiled,
		Job:             job,
		Config:          cfg,
		ResumeHTML:      resumeHTML,
		ResumePDF:       resumePDF,
		CoverLetterHTML: coverHTML,
		CoverLetterText: coverText,
		AnswersMD:       answersMD,
		MatchedKeywords: handoff.MatchedKeywords,
		OtherCompanies:  otherCompanies,
		OfflineLinks:    opts.OfflineLinks,
		HumanizerOpts:   hOpts,
	})

	return AuditResult{
		UserSlug:  ws.UserSlug,
		Slug:      slug,
		BundleDir: bundleDir,
		Passed:    qaRes.Passed,
		ATSScore:  qaRes.ATSScore,
		PDF:       qaRes.PDF,
		Humanizer: qaRes.HumanizerReport,
		Issues:    qaRes.Issues,
		Links:     qaRes.Links,
		MetricCnt: qaRes.MetricCount,
	}, nil
}

// RecordHumanizerEdit feeds user edits back into learned_ai_tells and
// humanizer_events for self-improving humanization across future generations.
func (s *Service) RecordHumanizerEdit(ctx context.Context, userSlug, docKind, model, beforeText, afterText string) ([]humanize.CandidateTell, error) {
	ws, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return nil, err
	}
	st, owned, _, dbErr := s.openStoreIfAvailable(ctx, cfg)
	if dbErr != nil {
		return nil, dbErr
	}
	if st == nil {
		return humanize.DiffLearnedTells(beforeText, afterText), nil
	}
	if owned {
		defer st.Close()
	}
	user, err := st.EnsureUser(ctx, ws.UserSlug)
	if err != nil {
		return nil, fmt.Errorf("ensure user: %w", err)
	}
	hs, ok := st.(ports.HumanizerStore)
	if !ok {
		return humanize.DiffLearnedTells(beforeText, afterText), nil
	}
	cands, err := humanize.RecordEdit(ctx, hs, user.ID, docKind, model, beforeText, afterText)
	if err != nil {
		return nil, fmt.Errorf("record humanizer edit: %w", err)
	}
	return cands, nil
}

func (s *Service) loadOrCompileKB(ctx context.Context, ws workspace.Paths) (domain.CompiledKB, error) {
	res, err := kb.Compile(ctx, ws.KBDir, ws.StateDir, s.seams.KBChunkParser)
	if err != nil {
		return domain.CompiledKB{}, fmt.Errorf("compile kb: %w", err)
	}
	return res.Compiled, nil
}

func humanizePlan(ctx context.Context, p *plan.SelectionPlan, opts humanize.Options) int {
	fixes := 0
	runLine := func(s string) string {
		if strings.TrimSpace(s) == "" {
			return s
		}
		rep := humanize.Run(ctx, s, opts)
		fixes += rep.Fixes
		return rep.CleanedText
	}
	p.FocusLine = runLine(p.FocusLine)
	for i := range p.SummaryLines {
		p.SummaryLines[i] = runLine(p.SummaryLines[i])
	}
	for ei := range p.Experiences {
		for bi := range p.Experiences[ei].Bullets {
			p.Experiences[ei].Bullets[bi].Text = runLine(p.Experiences[ei].Bullets[bi].Text)
		}
	}
	for pi := range p.SelectedProjects {
		p.SelectedProjects[pi].Summary = runLine(p.SelectedProjects[pi].Summary)
	}
	if p.CoverLetter != nil {
		p.CoverLetter.Opening = runLine(p.CoverLetter.Opening)
		p.CoverLetter.ProofParagraph = runLine(p.CoverLetter.ProofParagraph)
		p.CoverLetter.CompanyPara = runLine(p.CoverLetter.CompanyPara)
		p.CoverLetter.GapParagraph = runLine(p.CoverLetter.GapParagraph)
		p.CoverLetter.Closing = runLine(p.CoverLetter.Closing)
	}
	for ai := range p.Answers {
		if p.Answers[ai].NeedsUserInput {
			continue
		}
		p.Answers[ai].Answer = runLine(p.Answers[ai].Answer)
	}
	return fixes
}

func buildBundleSlug(job domain.NormalizedJob) string {
	co := job.CompanySlug
	if co == "" {
		co = "company"
	}
	role := sanitizeSlug(job.NormalizedTitle)
	if role == "" {
		role = "role"
	}
	shortID := job.CanonicalID
	if len(shortID) > 6 {
		shortID = shortID[:6]
	}
	slug := co + "-" + role
	if len(slug) > 56 {
		slug = strings.TrimRight(slug[:56], "-")
	}
	if shortID != "" {
		slug += "-" + shortID
	}
	return slug
}

func sanitizeSlug(s string) string {
	var b strings.Builder
	lastDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			lastDash = false
		} else if !lastDash && b.Len() > 0 {
			b.WriteByte('-')
			lastDash = true
		}
	}
	return strings.Trim(b.String(), "-")
}

func collectPlanBulletIDs(p plan.SelectionPlan) []string {
	var ids []string
	for _, e := range p.Experiences {
		for _, b := range e.Bullets {
			ids = append(ids, e.ExperienceID+":"+b.BulletID)
		}
	}
	return ids
}

func collectOtherCompanies(ws workspace.Paths, excludeSlug string) []string {
	seen := make(map[string]struct{})
	var out []string
	for _, base := range []string{ws.PendingDir, ws.AppliedDir} {
		entries, err := os.ReadDir(base)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() || e.Name() == excludeSlug {
				continue
			}
			raw, err := os.ReadFile(filepath.Join(base, e.Name(), "handoff.json"))
			if err != nil {
				continue
			}
			var h render.HandoffPayload
			if err := json.Unmarshal(raw, &h); err != nil {
				continue
			}
			name := strings.TrimSpace(h.Company)
			if name == "" {
				continue
			}
			key := strings.ToLower(name)
			if _, dup := seen[key]; dup {
				continue
			}
			seen[key] = struct{}{}
			out = append(out, name)
		}
	}
	return out
}

func locateBundleDir(ws workspace.Paths, slug string) (string, error) {
	for _, base := range []string{ws.PendingDir, ws.AppliedDir, ws.ArchiveDir} {
		dir, err := workspace.Confine(base, slug)
		if err != nil {
			return "", fmt.Errorf("invalid bundle slug %q: %w", slug, err)
		}
		if info, statErr := os.Stat(dir); statErr == nil && info.IsDir() {
			return dir, nil
		}
	}
	return "", domain.NewError(domain.ErrKindNotFound, "app.AuditDeliverable", fmt.Sprintf("bundle %q not found in pending, applied, or archive", slug), domain.ErrNotFound)
}

func readOptionalBytes(path string) ([]byte, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	return b, nil
}

func readOptionalString(path string) (string, error) {
	b, err := readOptionalBytes(path)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func writeBundleAtomically(bundleDir string, files map[string][]byte, resumePDF []byte, coverHTML, coverText string, coverPDF []byte) (retErr error) {
	parent := filepath.Dir(bundleDir)
	tmpDir, err := os.MkdirTemp(parent, ".bundle-tmp-*")
	if err != nil {
		return fmt.Errorf("create temp bundle dir: %w", err)
	}
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			if rmErr := os.RemoveAll(tmpDir); rmErr != nil && retErr == nil {
				retErr = fmt.Errorf("cleanup temp bundle dir: %w", rmErr)
			}
		}
	}()

	for name, content := range files {
		if err := os.WriteFile(filepath.Join(tmpDir, name), content, 0o600); err != nil {
			return fmt.Errorf("write %s: %w", name, err)
		}
	}
	if len(resumePDF) > 0 {
		if err := os.WriteFile(filepath.Join(tmpDir, "resume.pdf"), resumePDF, 0o600); err != nil {
			return fmt.Errorf("write resume.pdf: %w", err)
		}
	}
	if coverHTML != "" {
		if err := os.WriteFile(filepath.Join(tmpDir, "cover-letter.html"), []byte(coverHTML), 0o600); err != nil {
			return fmt.Errorf("write cover-letter.html: %w", err)
		}
	}
	if coverText != "" {
		if err := os.WriteFile(filepath.Join(tmpDir, "cover-letter.txt"), []byte(coverText), 0o600); err != nil {
			return fmt.Errorf("write cover-letter.txt: %w", err)
		}
	}
	if len(coverPDF) > 0 {
		if err := os.WriteFile(filepath.Join(tmpDir, "cover-letter.pdf"), coverPDF, 0o600); err != nil {
			return fmt.Errorf("write cover-letter.pdf: %w", err)
		}
	}

	if _, err := os.Stat(bundleDir); err == nil {
		if rmErr := os.RemoveAll(bundleDir); rmErr != nil {
			return fmt.Errorf("replace existing bundle dir: %w", rmErr)
		}
	}
	if err := os.Rename(tmpDir, bundleDir); err != nil {
		return fmt.Errorf("move bundle into place: %w", err)
	}
	cleanupTmp = false
	return nil
}
