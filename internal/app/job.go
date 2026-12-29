package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/pya-h/JobMate/internal/ai/router"
	"github.com/pya-h/JobMate/internal/browser/cdp"
	"github.com/pya-h/JobMate/internal/compute"
	"github.com/pya-h/JobMate/internal/config"
	"github.com/pya-h/JobMate/internal/deliver/humanize"
	"github.com/pya-h/JobMate/internal/deliver/plan"
	"github.com/pya-h/JobMate/internal/deliver/render"
	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/fetch"
	"github.com/pya-h/JobMate/internal/form"
	"github.com/pya-h/JobMate/internal/kb"
	"github.com/pya-h/JobMate/internal/osint"
	"github.com/pya-h/JobMate/internal/ports"
	"github.com/pya-h/JobMate/internal/qa"
	"github.com/pya-h/JobMate/internal/sources/snowball"
	"github.com/pya-h/JobMate/internal/workspace"
)

type JobOptions struct {
	OfflineLinks      bool
	DeterministicOnly bool
	Fetcher           *fetch.Fetcher
	FormHTTPClient    *http.Client
	PrintEngine       cdp.PrintEngine
	Browser           form.BrowserCapturer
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
	SnowballAdded   int             `json:"snowball_added,omitempty"`
	FormFieldsCount int             `json:"form_fields_count,omitempty"`
	Blocker         string          `json:"blocker,omitempty"`
}

type AuditOptions struct {
	OfflineLinks bool
}

type AuditResult struct {
	UserSlug   string               `json:"user_slug"`
	Slug       string               `json:"slug"`
	BundleDir  string               `json:"bundle_dir"`
	Passed     bool                 `json:"passed"`
	ATSScore   qa.ATSScorecard      `json:"ats_score"`
	PDF        qa.PDFVerification   `json:"pdf"`
	Humanizer  humanize.Report      `json:"humanizer"`
	Issues     []qa.Issue           `json:"issues,omitempty"`
	Links      []qa.LinkStatus      `json:"links,omitempty"`
	Provenance []qa.ProvenanceEntry `json:"provenance,omitempty"`
	MetricCnt  int                  `json:"metric_count"`
}

type bundlePrepInput struct {
	WS                workspace.Paths
	Cfg               config.Config
	Compiled          domain.CompiledKB
	Store             ports.Store
	UserID            int64
	Slug              string
	Job               domain.NormalizedJob
	Brief             *domain.CompanyIntelBrief
	Form              *form.CaptureResult
	OfflineLinks      bool
	DeterministicOnly bool
	PrintEngine       cdp.PrintEngine
	Blocker           domain.BlockerCode
	BlockerDetail     string
	Now               time.Time
}

type bundlePrepOutput struct {
	BundleDir       string
	ResumePDFPath   string
	CoverPDFPath    string
	PDFRendered     bool
	CoverLetterSent bool
	ATSScore        qa.ATSScorecard
	QAPassed        bool
	QAIssues        []qa.Issue
	HumanizerFixes  int
	PDFPages        int
	PDFReadingOrder bool
	ScaleUsed       float64
	ModelUsed       string
	PendingQs       []string
	Provenance      []qa.ProvenanceEntry
	BulletIDs       []string
}

// ProcessJobURL executes the single-job vertical slice: fetch -> snowball ->
// OSINT brief -> form capture & canary -> plan -> humanize -> render ->
// CDP PDF balance -> deterministic QA -> pending bundle & ledger update.
func (s *Service) ProcessJobURL(ctx context.Context, userSlug, rawURL string, opts JobOptions) (JobResult, error) {
	ctx, logRun := s.startProcessLog(ctx, userSlug, "job", "Single Job Pipeline")
	logRun.Info("start", "processing job URL", map[string]any{"url": rawURL, "deterministic": opts.DeterministicOnly, "offline_links": opts.OfflineLinks})
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn().UTC()

	ws, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		logRun.Finish(err, "")
		return JobResult{}, err
	}
	if err := ws.EnsureDirs(); err != nil {
		logRun.Finish(err, "")
		return JobResult{}, fmt.Errorf("ensure workspace dirs: %w", err)
	}

	compiled, err := s.loadOrCompileKB(ctx, ws)
	if err != nil {
		logRun.Finish(err, "")
		return JobResult{}, err
	}

	st, owned, _, dbErr := s.openStoreIfAvailable(ctx, cfg)
	if dbErr != nil {
		logRun.Warn("store", fmt.Sprintf("continuing without postgres persistence: %v", dbErr), nil)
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
			logRun.Finish(uErr, "")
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

		snowballAdded := 0
		if cfg.Sources.Snowball {
			urls := append([]string{rawURL, job.ApplyURL}, snowball.ExtractURLsFromText(job.RawDescription)...)
			sbSources := snowball.ExtractBatch(urls, "job_url")
			snowballAdded = s.mergeDiscoveredSources(ctx, ws, cfg, st, userID, sbSources)
		}

		var brief *domain.CompanyIntelBrief
		if job.CompanySlug != "" {
			if b, ok := s.resolveBriefForJob(ctx, ws, cfg, st, userID, compiled.Identity, job, opts.DeterministicOnly || opts.OfflineLinks, nowFn); ok {
				brief = &b
			}
		}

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

		browserCap := opts.Browser
		if browserCap == nil {
			if cdpEng, ok := engine.(*cdp.CDPEngine); ok {
				browserCap = cdpEng
			}
		}

		var formCap *form.CaptureResult
		if job.ApplyURL != "" {
			if fc, ok := s.captureAndClassifyFormForJob(ctx, ws, cfg, st, userID, compiled, job, opts.FormHTTPClient, browserCap, opts.OfflineLinks, nowFn); ok {
				formCap = &fc
			}
		}

		blocker := domain.BlockerPrepareOnly
		blockerDetail := ""
		if formCap != nil && formCap.PrimaryBlocker != domain.BlockerNone {
			blocker = formCap.PrimaryBlocker
			blockerDetail = formCap.PrimaryBlockerNotes
		}

		slug := buildBundleSlug(job)
		prepOut, err := s.prepareTailoredBundle(ctx, bundlePrepInput{
			WS:                ws,
			Cfg:               cfg,
			Compiled:          compiled,
			Store:             st,
			UserID:            userID,
			Slug:              slug,
			Job:               job,
			Brief:             brief,
			Form:              formCap,
			OfflineLinks:      opts.OfflineLinks,
			DeterministicOnly: opts.DeterministicOnly,
			PrintEngine:       engine,
			Blocker:           blocker,
			BlockerDetail:     blockerDetail,
			Now:               now,
		})
		if err != nil {
			return err
		}

		readyAt := now
		rec := domain.ApplicationRecord{
			JobID:        job.CanonicalID,
			Slug:         slug,
			State:        domain.StateReadyPending,
			Channel:      domain.ChannelManual,
			BulletIDs:    prepOut.BulletIDs,
			DiscoveredAt: job.FirstSeenAt,
			ReadyAt:      &readyAt,
			UpdatedAt:    now,
			Blocker:      blocker,
			Outcome:      domain.OutcomePending,
		}
		ledger := loadApplicationsLedger(ws.StateDir)
		ledger[slug] = rec
		if wErr := saveApplicationsLedger(ws.StateDir, ledger); wErr != nil {
			s.emitWarning("job", ws.UserSlug, fmt.Sprintf("save applications ledger: %v", wErr))
		}
		if st != nil {
			if js, ok := st.(ports.JobApplicationStore); ok {
				if err := js.UpsertApplication(ctx, userID, rec); err != nil {
					s.emitWarning("job", ws.UserSlug, fmt.Sprintf("persist application: %v", err))
				}
			}
		}

		fieldCnt := 0
		if formCap != nil {
			fieldCnt = len(formCap.Schema.Fields)
		}
		result = JobResult{
			UserSlug:        ws.UserSlug,
			Slug:            slug,
			JobID:           job.CanonicalID,
			Title:           job.Title,
			Company:         job.Company,
			ATSType:         job.ATSType,
			ApplyURL:        job.ApplyURL,
			BundleDir:       prepOut.BundleDir,
			PDFRendered:     prepOut.PDFRendered,
			CoverLetterSent: prepOut.CoverLetterSent,
			ATSScore:        prepOut.ATSScore,
			QAPassed:        prepOut.QAPassed,
			QAIssues:        prepOut.QAIssues,
			HumanizerFixes:  prepOut.HumanizerFixes,
			PDFPages:        prepOut.PDFPages,
			PDFReadingOrder: prepOut.PDFReadingOrder,
			ScaleUsed:       prepOut.ScaleUsed,
			ModelUsed:       prepOut.ModelUsed,
			SnowballAdded:   snowballAdded,
			FormFieldsCount: fieldCnt,
			Blocker:         string(blocker),
		}
		return nil
	}

	if err := s.withWorkspaceLock(ctx, st, userID, ws.UserSlug, run); err != nil {
		logRun.Finish(err, "")
		return JobResult{}, err
	}
	logRun.Info("summary", fmt.Sprintf("bundle=%s ats=%d qa_passed=%t model=%s blocker=%s", result.Slug, result.ATSScore.Total, result.QAPassed, result.ModelUsed, result.Blocker), map[string]any{
		"pdf_rendered":   result.PDFRendered,
		"humanizer_fix":  result.HumanizerFixes,
		"form_fields":    result.FormFieldsCount,
		"snowball_added": result.SnowballAdded,
	})
	logRun.Finish(nil, fmt.Sprintf("slug=%s ats=%d qa_passed=%t", result.Slug, result.ATSScore.Total, result.QAPassed))
	s.emitEvent(Event{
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

func (s *Service) prepareTailoredBundle(ctx context.Context, in bundlePrepInput) (bundlePrepOutput, error) {
	packExt := loadLocalPackExtensions(in.WS)
	hOpts := humanize.Options{
		Disabled:          !in.Cfg.Humanizer.Enabled,
		SanitizeUnicode:   in.Cfg.Humanizer.SanitizeInvisibleUnicode,
		EnforceBurstiness: in.Cfg.Humanizer.EnforceBurstiness,
		BannedPhrases:     in.Compiled.WritingRules.BannedPhrases,
		NeverClaims:       in.Compiled.NeverClaims,
		VoiceProfile:      in.Compiled.VoiceProfile,
	}
	seenTells := make(map[string]struct{})
	for _, pat := range packExt.AITells {
		p := strings.TrimSpace(pat)
		key := strings.ToLower(p)
		if p == "" {
			continue
		}
		if _, dup := seenTells[key]; dup {
			continue
		}
		seenTells[key] = struct{}{}
		hOpts.LearnedTells = append(hOpts.LearnedTells, ports.LearnedAITell{
			ID:      "pack:" + slugToken(p),
			Pattern: p,
			Kind:    "phrase",
			Active:  true,
		})
	}
	if in.Store != nil && in.UserID > 0 {
		if hs, ok := in.Store.(ports.HumanizerStore); ok {
			if tells, tErr := hs.ListActiveLearnedAITells(ctx, in.UserID); tErr == nil {
				for _, t := range tells {
					key := strings.ToLower(strings.TrimSpace(t.Pattern))
					if _, dup := seenTells[key]; dup {
						continue
					}
					seenTells[key] = struct{}{}
					hOpts.LearnedTells = append(hOpts.LearnedTells, t)
				}
			}
			negModel := ""
			if in.Cfg.AI.Mode == domain.AIModePinned {
				negModel = in.Cfg.AI.PinnedModel
			}
			if rules, rErr := humanize.BuildNegativePromptRules(ctx, hs, in.UserID, negModel, 8); rErr == nil {
				hOpts.NegativeRules = rules
			}
		}
	}

	var aiRouter *router.Router
	if !in.DeterministicOnly {
		aiRouter = s.newAIRouter(in.WS.UserSlug, in.Cfg, in.Compiled.Identity, in.Store, in.UserID, "bundle:"+in.Slug)
	}
	hOpts.Router = aiRouter

	var formSchema *domain.CapturedFormSchema
	if in.Form != nil {
		formSchema = &in.Form.Schema
	}

	selPlan := plan.Build(ctx, plan.Input{
		KB:                  in.Compiled,
		Job:                 in.Job,
		Brief:               in.Brief,
		Form:                formSchema,
		Config:              in.Cfg,
		Router:              aiRouter,
		NegativeConstraints: hOpts.NegativeRules,
	})

	totalFixes := 0
	var fixedRules []string
	if !hOpts.Disabled {
		totalFixes, fixedRules = humanizePlan(ctx, &selPlan, hOpts)
	}

	resumeHTML, err := render.RenderResumeHTML(in.Compiled, selPlan, in.Cfg.Resume, in.Now, 1.0)
	if err != nil {
		return bundlePrepOutput{}, fmt.Errorf("render resume html: %w", err)
	}
	if !hOpts.Disabled {
		var surgFixes int
		resumeHTML, surgFixes = qa.SurgicalFixResumeHTML(ctx, resumeHTML, in.Compiled, hOpts)
		totalFixes += surgFixes
	}

	var resumePDF []byte
	var scaleUsed float64
	if in.PrintEngine != nil {
		// Disable LLM routing during binary-search layout retries to avoid redundant AI calls.
		balOpts := hOpts
		balOpts.Router = nil
		bal, bErr := qa.BalanceAndRenderPDF(
			ctx,
			in.PrintEngine,
			in.Cfg.Resume,
			in.Compiled.Identity.FullName,
			func(scale float64) (string, error) {
				h, rErr := render.RenderResumeHTML(in.Compiled, selPlan, in.Cfg.Resume, in.Now, scale)
				if rErr != nil {
					return "", fmt.Errorf("render balanced resume html: %w", rErr)
				}
				if balOpts.Disabled {
					return h, nil
				}
				fixed, _ := qa.SurgicalFixResumeHTML(ctx, h, in.Compiled, balOpts)
				return fixed, nil
			},
			func() bool {
				return plan.TrimLowestRelevanceBullet(&selPlan)
			},
		)
		if bErr != nil {
			s.emitWarning("job", in.WS.UserSlug, fmt.Sprintf("PDF render failed: %v", bErr))
		} else {
			resumePDF = bal.PDFBytes
			scaleUsed = bal.ScaleUsed
			if finalHTML, rErr := render.RenderResumeHTML(in.Compiled, selPlan, in.Cfg.Resume, in.Now, scaleUsed); rErr == nil {
				if !balOpts.Disabled {
					resumeHTML, _ = qa.SurgicalFixResumeHTML(ctx, finalHTML, in.Compiled, balOpts)
				} else {
					resumeHTML = finalHTML
				}
			}
		}
	}

	var coverHTML, coverText string
	var coverPDF []byte
	if selPlan.IncludeCoverLetter {
		coverHTML, coverText, err = render.RenderCoverLetterHTML(in.Compiled, in.Job, selPlan, in.Now)
		if err != nil {
			return bundlePrepOutput{}, fmt.Errorf("render cover letter: %w", err)
		}
		if in.PrintEngine != nil && coverHTML != "" {
			if pdfBytes, pErr := in.PrintEngine.RenderPDF(ctx, coverHTML, 1.0); pErr == nil {
				coverPDF = pdfBytes
			} else {
				s.emitWarning("job", in.WS.UserSlug, fmt.Sprintf("cover letter PDF render failed: %v", pErr))
			}
		}
	}

	answersMD := render.RenderApplicationAnswersMD(selPlan, formSchema)

	var pendingQs []string
	for _, a := range selPlan.Answers {
		if a.NeedsUserInput && strings.TrimSpace(a.Question) != "" {
			pendingQs = append(pendingQs, a.Question)
			s.queuePendingQuestionInline(ctx, in.WS, in.Store, in.UserID, in.Job.CanonicalID, a.Question)
		}
	}

	otherCompanies := collectOtherCompanies(in.WS, in.Slug)
	qaRes := qa.VerifyBundle(ctx, qa.BundleInput{
		KB:              in.Compiled,
		Job:             in.Job,
		Form:            formSchema,
		Config:          in.Cfg,
		ResumeHTML:      resumeHTML,
		ResumePDF:       resumePDF,
		CoverLetterHTML: coverHTML,
		CoverLetterText: coverText,
		AnswersMD:       answersMD,
		MatchedKeywords: selPlan.MatchedKeywords,
		OtherCompanies:  otherCompanies,
		OfflineLinks:    in.OfflineLinks,
		HumanizerOpts:   hOpts,
	})
	qaRes.HumanizerReport.Fixes += totalFixes

	if in.Store != nil && in.UserID > 0 && totalFixes > 0 {
		if hs, ok := in.Store.(ports.HumanizerStore); ok {
			rulesHit := append([]string(nil), fixedRules...)
			for _, f := range qaRes.HumanizerReport.Findings {
				rulesHit = append(rulesHit, f.RuleID)
			}
			rulesHit = uniqueEvalStrings(rulesHit)
			evID := "hev-" + compute.HashBLAKE3Hex([]byte(in.Slug + "\n" + selPlan.ModelUsed + "\n" + in.Now.Format(time.RFC3339Nano)))[:12]
			if evErr := hs.InsertHumanizerEvent(ctx, in.UserID, ports.HumanizerEvent{
				ID:         evID,
				DocKind:    "resume_bundle",
				Model:      selPlan.ModelUsed,
				BeforeText: fmt.Sprintf("%d automated fixes applied", totalFixes),
				AfterText:  fmt.Sprintf("%d remaining findings", len(qaRes.HumanizerReport.Findings)),
				RulesHit:   rulesHit,
			}); evErr != nil {
				s.emitWarning("job", in.WS.UserSlug, fmt.Sprintf("record humanizer event: %v", evErr))
			}
		}
	}

	issueMsgs := make([]string, 0, len(qaRes.Issues))
	for _, iss := range qaRes.Issues {
		issueMsgs = append(issueMsgs, fmt.Sprintf("[%s] %s: %s", iss.Code, iss.Doc, iss.Message))
	}
	blocker := in.Blocker
	if blocker == domain.BlockerNone {
		blocker = domain.BlockerPrepareOnly
	}
	notesMD := render.RenderNotesMD(render.NotesInput{
		Job:             in.Job,
		Plan:            selPlan,
		Brief:           in.Brief,
		Form:            formSchema,
		Config:          in.Cfg,
		ATSScore:        qaRes.ATSScore.Total,
		ATSDetails:      qaRes.ATSScore.Details,
		QAIssues:        issueMsgs,
		HumanizerReport: qaRes.HumanizerReport,
		PendingQs:       pendingQs,
		Blocker:         blocker,
		BlockerDetail:   in.BlockerDetail,
		PDFPages:        qaRes.PDF.PageCount,
		PDFReadingOrder: qaRes.PDF.ReadingOrderOK,
	})

	companyURL := ""
	if in.Job.CompanyDomain != "" {
		companyURL = "https://" + in.Job.CompanyDomain
	}
	var clName *string
	if selPlan.IncludeCoverLetter {
		s := "cover-letter.pdf"
		clName = &s
	}
	var fields []domain.FormField
	var hasOwnWords bool
	var hasAIDirectedInstruction bool
	var prefill []render.PrefillField
	if formSchema != nil {
		fields = formSchema.Fields
		hasOwnWords = formSchema.HasOwnWordsClause
		hasAIDirectedInstruction = formSchema.HasAIDirectedInstruction
		for _, f := range formSchema.Fields {
			if f.Classification == domain.FieldConsentGate && (f.MappedKBKey == "own_words_attestation" || f.RequiresUserRewrite) {
				continue
			}
			if f.SuggestedValue == "" {
				continue
			}
			sel := ""
			if f.ID != "" && !strings.HasPrefix(f.ID, "f_") && !strings.HasPrefix(f.ID, "gh_") {
				sel = fmt.Sprintf(`[id="%s"]`, strings.ReplaceAll(f.ID, `"`, `\"`))
			} else if f.Name != "" {
				sel = fmt.Sprintf(`[name="%s"]`, strings.ReplaceAll(f.Name, `"`, `\"`))
			}
			prefill = append(prefill, render.PrefillField{Selector: sel, Label: f.Label, Value: f.SuggestedValue})
		}
	}

	handoffBytes, err := render.RenderHandoffJSON(render.HandoffPayload{
		Slug:                     in.Slug,
		JobID:                    in.Job.CanonicalID,
		Title:                    in.Job.Title,
		Company:                  in.Job.Company,
		ATSType:                  in.Job.ATSType,
		ApplyURL:                 in.Job.ApplyURL,
		CompanyURL:               companyURL,
		Status:                   "MANUAL_HANDOFF",
		Blocker:                  blocker,
		BlockerDetail:            in.BlockerDetail,
		HasOwnWordsClause:        hasOwnWords,
		HasAIDirectedInstruction: hasAIDirectedInstruction,
		IncludeCoverLetter:       selPlan.IncludeCoverLetter,
		ATSScore:                 qaRes.ATSScore.Total,
		QAPassed:                 qaRes.Passed,
		MatchedKeywords:          selPlan.MatchedKeywords,
		RequiredSkills:           in.Job.RequiredSkills,
		Files: &render.HandoffFiles{
			ResumePDF:      "resume.pdf",
			CoverLetterPDF: clName,
			AnswersMD:      "application-answers.md",
			NotesMD:        "notes.md",
		},
		PrefillFields: prefill,
		Fields:        fields,
		Answers:       selPlan.Answers,
		GeneratedAt:   in.Now,
	})
	if err != nil {
		return bundlePrepOutput{}, fmt.Errorf("render handoff json: %w", err)
	}

	bundleDir, err := workspace.Confine(in.WS.PendingDir, in.Slug)
	if err != nil {
		return bundlePrepOutput{}, fmt.Errorf("confine bundle dir: %w", err)
	}
	if err := writeBundleAtomically(bundleDir, map[string][]byte{
		"resume.html":            []byte(resumeHTML),
		"application-answers.md": []byte(answersMD),
		"notes.md":               []byte(notesMD),
		"handoff.json":           handoffBytes,
	}, resumePDF, coverHTML, coverText, coverPDF); err != nil {
		return bundlePrepOutput{}, fmt.Errorf("write bundle: %w", err)
	}

	resumePDFPath := ""
	if len(resumePDF) > 0 {
		resumePDFPath = filepath.Join(bundleDir, "resume.pdf")
	}
	coverPDFPath := ""
	if len(coverPDF) > 0 {
		coverPDFPath = filepath.Join(bundleDir, "cover-letter.pdf")
	}

	return bundlePrepOutput{
		BundleDir:       bundleDir,
		ResumePDFPath:   resumePDFPath,
		CoverPDFPath:    coverPDFPath,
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
		PendingQs:       pendingQs,
		Provenance:      qaRes.Provenance,
		BulletIDs:       collectPlanBulletIDs(selPlan),
	}, nil
}

func (s *Service) resolveBriefForJob(
	ctx context.Context,
	ws workspace.Paths,
	cfg config.Config,
	st ports.Store,
	userID int64,
	identity domain.Identity,
	job domain.NormalizedJob,
	offline bool,
	nowFn func() time.Time,
) (domain.CompanyIntelBrief, bool) {
	now := nowFn().UTC()
	if cached, ok := s.loadCachedBrief(ctx, st, userID, ws.StateDir, job.CompanySlug); ok && osint.IsBriefFresh(cached, now) {
		return cached, true
	}
	if offline || s.resolveSearchProvider(cfg) == nil {
		return domain.CompanyIntelBrief{}, false
	}
	sr := s.buildSearchRouter(cfg)
	req := osint.ResearchRequest{
		CompanyName:   job.Company,
		CompanySlug:   job.CompanySlug,
		ResidenceHint: firstNonEmptyStr(cfg.Filters.Location.ResidenceCountry, identity.ResidenceCountry),
		Now:           nowFn,
	}
	if rt := s.newAIRouter(ws.UserSlug, cfg, identity, st, userID, "osint:"+job.CompanySlug); rt != nil {
		req.Synthesizer = routerProvider{r: rt, name: "router", costTier: "routed"}
	}
	res, err := osint.Research(ctx, sr, req)
	if err != nil {
		s.emitWarning("osint", ws.UserSlug, fmt.Sprintf("company research skipped for %s: %v", job.Company, err))
		return domain.CompanyIntelBrief{}, false
	}
	if err := s.saveCachedBrief(ctx, st, userID, ws.StateDir, res.Brief); err != nil {
		s.emitWarning("osint", ws.UserSlug, fmt.Sprintf("save company brief: %v", err))
	}
	return res.Brief, true
}

func (s *Service) captureAndClassifyFormForJob(
	ctx context.Context,
	ws workspace.Paths,
	cfg config.Config,
	st ports.Store,
	userID int64,
	compiled domain.CompiledKB,
	job domain.NormalizedJob,
	httpClient *http.Client,
	browserCap form.BrowserCapturer,
	offlineLinks bool,
	nowFn func() time.Time,
) (form.CaptureResult, bool) {
	cacheKey := formCacheKey(job.CanonicalID, job.ApplyURL)
	cachePath := filepath.Join(ws.StateDir, "forms", cacheKey+".json")
	now := nowFn().UTC()
	if raw, rErr := os.ReadFile(cachePath); rErr == nil {
		var cached form.CaptureResult
		if json.Unmarshal(raw, &cached) == nil && len(cached.Schema.Fields) > 0 {
			if cached.Schema.CapturedAt.IsZero() || now.Sub(cached.Schema.CapturedAt) < osint.TTLCanaryDefault {
				s.classifyCapturedForm(ctx, st, userID, compiled, cfg, &cached, false, "", "", job.CompensationParsed)
				return cached, true
			}
		}
	}
	if offlineLinks && !isLoopbackURL(job.ApplyURL) {
		return form.CaptureResult{}, false
	}
	capRes, err := form.CaptureForm(ctx, job.ApplyURL, form.CaptureOptions{
		JobID:      job.CanonicalID,
		HTTPClient: httpClient,
		Browser:    browserCap,
		Now:        nowFn,
	})
	if err != nil {
		return form.CaptureResult{}, false
	}
	s.classifyCapturedForm(ctx, st, userID, compiled, cfg, &capRes, false, "", "", job.CompensationParsed)
	if err := os.MkdirAll(filepath.Dir(cachePath), 0o700); err == nil {
		if raw, mErr := json.MarshalIndent(capRes, "", "  "); mErr == nil {
			if wErr := atomicWriteFile(cachePath, raw, 0o600); wErr != nil {
				s.emitWarning("form", ws.UserSlug, fmt.Sprintf("persist form cache: %v", wErr))
			}
		}
	}
	return capRes, true
}

func (s *Service) queuePendingQuestionInline(ctx context.Context, ws workspace.Paths, st ports.Store, userID int64, jobID, question string) {
	qID := "q-" + compute.HashBLAKE3Hex([]byte(jobID + "\n" + strings.ToLower(strings.TrimSpace(question))))[:10]
	q := ports.PendingQuestion{
		ID:          qID,
		QuestionKey: qID,
		Question:    question,
		JobID:       jobID,
		Status:      "pending",
		PersistToKB: true,
		CreatedAt:   time.Now().UTC(),
	}
	if st != nil && userID > 0 {
		if err := st.UpsertPendingQuestion(ctx, userID, q); err != nil {
			s.emitWarning("questions", ws.UserSlug, fmt.Sprintf("queue pending question: %v", err))
			return
		}
		if err := s.mirrorPendingQuestionsJSON(ctx, st, userID, ws.StateDir); err != nil {
			s.emitWarning("questions", ws.UserSlug, fmt.Sprintf("mirror pending questions: %v", err))
		}
		return
	}
	existing, err := readPendingQuestionsJSON(ws.StateDir, false)
	if err != nil {
		return
	}
	for _, e := range existing {
		if e.ID == qID {
			return
		}
	}
	existing = append(existing, q)
	if err := writePendingQuestionsJSON(ws.StateDir, existing); err != nil {
		s.emitWarning("questions", ws.UserSlug, fmt.Sprintf("write pending_questions.json: %v", err))
	}
}

// AuditDeliverable runs full deterministic QA, humanizer inspection, PDF
// reading-order verification, line-by-line data-kb-ref provenance mapping, and
// ATS scoring on an existing bundle slug.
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

	packExt := loadLocalPackExtensions(ws)
	hOpts := humanize.Options{
		Disabled:          !cfg.Humanizer.Enabled,
		SanitizeUnicode:   cfg.Humanizer.SanitizeInvisibleUnicode,
		EnforceBurstiness: cfg.Humanizer.EnforceBurstiness,
		BannedPhrases:     compiled.WritingRules.BannedPhrases,
		NeverClaims:       compiled.NeverClaims,
		VoiceProfile:      compiled.VoiceProfile,
	}
	for _, pat := range packExt.AITells {
		p := strings.TrimSpace(pat)
		if p == "" {
			continue
		}
		hOpts.LearnedTells = append(hOpts.LearnedTells, ports.LearnedAITell{
			ID:      "pack:" + slugToken(p),
			Pattern: p,
			Kind:    "phrase",
			Active:  true,
		})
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
					hOpts.LearnedTells = append(hOpts.LearnedTells, tells...)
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
		UserSlug:   ws.UserSlug,
		Slug:       slug,
		BundleDir:  bundleDir,
		Passed:     qaRes.Passed,
		ATSScore:   qaRes.ATSScore,
		PDF:        qaRes.PDF,
		Humanizer:  qaRes.HumanizerReport,
		Issues:     qaRes.Issues,
		Links:      qaRes.Links,
		Provenance: qaRes.Provenance,
		MetricCnt:  qaRes.MetricCount,
	}, nil
}

// RecordHumanizerEdit feeds user edits back into learned_ai_tells and
// humanizer_events for self-improving humanization across future generations.
func (s *Service) RecordHumanizerEdit(ctx context.Context, userSlug, docKind, model, beforeText, afterText string) ([]humanize.CandidateTell, error) {
	ws, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return nil, err
	}
	if !cfg.Humanizer.Enabled || !cfg.Humanizer.LearnFromEdits {
		return nil, nil
	}
	var ignoreTerms []string
	if compiled, cErr := s.loadOrCompileKB(ctx, ws); cErr == nil {
		for _, sk := range compiled.Skills {
			ignoreTerms = append(ignoreTerms, sk.CanonicalName)
			ignoreTerms = append(ignoreTerms, sk.Aliases...)
		}
		for _, e := range compiled.Experiences {
			ignoreTerms = append(ignoreTerms, e.Company)
		}
		for _, p := range compiled.Projects {
			ignoreTerms = append(ignoreTerms, p.Name)
		}
		for _, pp := range compiled.ProudProjects {
			ignoreTerms = append(ignoreTerms, pp.Title)
		}
	}

	st, owned, _, dbErr := s.openStoreIfAvailable(ctx, cfg)
	if dbErr != nil {
		return nil, dbErr
	}
	if st == nil {
		return humanize.DiffLearnedTells(beforeText, afterText, ignoreTerms...), nil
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
		return humanize.DiffLearnedTells(beforeText, afterText, ignoreTerms...), nil
	}
	cands, err := humanize.RecordEdit(ctx, hs, user.ID, docKind, model, beforeText, afterText, ignoreTerms...)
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

func humanizePlan(ctx context.Context, p *plan.SelectionPlan, opts humanize.Options) (int, []string) {
	fixes := 0
	var rules []string
	runLine := func(s string) string {
		if strings.TrimSpace(s) == "" {
			return s
		}
		before := humanize.Inspect(s, opts)
		rep := humanize.Run(ctx, s, opts)
		if rep.Fixes > 0 {
			for _, f := range before.Findings {
				rules = append(rules, f.RuleID)
			}
		}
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
	return fixes, uniqueEvalStrings(rules)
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

	// Preserve user-generated prep artifacts across bundle regeneration.
	for _, preserve := range []string{"prep-app", "study-guide.md"} {
		src := filepath.Join(bundleDir, preserve)
		if info, sErr := os.Stat(src); sErr == nil {
			dst := filepath.Join(tmpDir, preserve)
			if info.IsDir() {
				if cErr := copyDirRecursive(src, dst); cErr != nil {
					return fmt.Errorf("preserve %s: %w", preserve, cErr)
				}
			} else if cErr := copyFileBytes(src, dst, info.Mode().Perm()); cErr != nil {
				return fmt.Errorf("preserve %s: %w", preserve, cErr)
			}
		}
	}

	bakDir := ""
	if _, err := os.Stat(bundleDir); err == nil {
		bakDir = filepath.Join(parent, fmt.Sprintf(".bundle-bak-%d", time.Now().UnixNano()))
		if mvErr := os.Rename(bundleDir, bakDir); mvErr != nil {
			return fmt.Errorf("backup existing bundle dir: %w", mvErr)
		}
	}
	if err := os.Rename(tmpDir, bundleDir); err != nil {
		if bakDir != "" {
			if rbErr := os.Rename(bakDir, bundleDir); rbErr != nil {
				return fmt.Errorf("move bundle into place (%w) and rollback failed (%w)", err, rbErr)
			}
		}
		return fmt.Errorf("move bundle into place: %w", err)
	}
	cleanupTmp = false
	if bakDir != "" {
		if rmErr := os.RemoveAll(bakDir); rmErr != nil {
			return fmt.Errorf("remove old bundle backup: %w", rmErr)
		}
	}
	return nil
}

func copyFileBytes(src, dst string, perm os.FileMode) (retErr error) {
	in, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("open %s: %w", src, err)
	}
	defer func() {
		if cErr := in.Close(); cErr != nil && retErr == nil {
			retErr = cErr
		}
	}()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, perm)
	if err != nil {
		return fmt.Errorf("create %s: %w", dst, err)
	}
	if _, err := io.Copy(out, in); err != nil {
		if cErr := out.Close(); cErr != nil {
			return fmt.Errorf("copy %s: %w (close: %w)", src, err, cErr)
		}
		return fmt.Errorf("copy %s: %w", src, err)
	}
	if err := out.Close(); err != nil {
		return fmt.Errorf("close %s: %w", dst, err)
	}
	return nil
}

func copyDirRecursive(srcDir, dstDir string) error {
	if err := os.MkdirAll(dstDir, 0o700); err != nil {
		return fmt.Errorf("mkdir %s: %w", dstDir, err)
	}
	entries, err := os.ReadDir(srcDir)
	if err != nil {
		return fmt.Errorf("readdir %s: %w", srcDir, err)
	}
	for _, e := range entries {
		srcPath := filepath.Join(srcDir, e.Name())
		dstPath := filepath.Join(dstDir, e.Name())
		info, err := e.Info()
		if err != nil {
			return fmt.Errorf("stat %s: %w", srcPath, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		if e.IsDir() {
			if err := copyDirRecursive(srcPath, dstPath); err != nil {
				return err
			}
			continue
		}
		if err := copyFileBytes(srcPath, dstPath, info.Mode().Perm()); err != nil {
			return err
		}
	}
	return nil
}
