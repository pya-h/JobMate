package app

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/pya-h/JobMate/internal/compute"
	"github.com/pya-h/JobMate/internal/config"
	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/fetch"
	"github.com/pya-h/JobMate/internal/filter"
	"github.com/pya-h/JobMate/internal/form"
	"github.com/pya-h/JobMate/internal/osint"
	"github.com/pya-h/JobMate/internal/ports"
	"github.com/pya-h/JobMate/internal/sources/packs"
	"github.com/pya-h/JobMate/internal/workspace"
)

type EvaluateOptions struct {
	Jobs            []domain.NormalizedJob // optional override for testing/batch
	Limit           int
	TargetLanguages []string
	ExtraSkills     []string
	ExtraAgencies   []string
	ExtraEOR        []string
	ExtraDisq       []string
	RDAP            *filter.RDAPChecker
	StateDir        string
	HTMLCleaner     ports.HTMLCleaner
	Ranker          ports.Ranker
	OnProgress      func(current, total int)
	Now             func() time.Time
}

type EvaluateResult struct {
	UserSlug         string         `json:"user_slug"`
	RunID            string         `json:"run_id"`
	JobsEvaluated    int            `json:"jobs_evaluated"`
	EligibleCount    int            `json:"eligible_count"`
	NeedsResearchCnt int            `json:"needs_research_count"`
	IneligibleCount  int            `json:"ineligible_count"`
	ScamFlaggedCount int            `json:"scam_flagged_count"`
	AgencyCount      int            `json:"agency_count"`
	RejectedByReason map[string]int `json:"rejected_by_reason,omitempty"`
	DurationMs       int64          `json:"duration_ms"`
	AICalls          int            `json:"ai_calls"`
	TopCandidateIDs  []string       `json:"top_candidate_ids,omitempty"`
}

type WhyResult struct {
	Job              domain.NormalizedJob    `json:"job"`
	Evaluation       domain.EvaluationResult `json:"evaluation"`
	DetectedLanguage string                  `json:"detected_language,omitempty"`
	MatchedSkills    []string                `json:"matched_skills,omitempty"`
	PropagatedSkills []string                `json:"propagated_skills,omitempty"`
	GapFlags         []string                `json:"gap_flags,omitempty"`
}

type DigestEntry struct {
	JobID       string   `json:"job_id"`
	Title       string   `json:"title"`
	Company     string   `json:"company"`
	ApplyURL    string   `json:"apply_url"`
	Score       float64  `json:"score"`
	Track       string   `json:"track"`
	Eligibility string   `json:"eligibility"`
	Agency      bool     `json:"agency,omitempty"`
	ScamFlags   []string `json:"scam_flags,omitempty"`
	Notes       []string `json:"notes,omitempty"`
}

type DigestResult struct {
	UserSlug         string         `json:"user_slug"`
	GeneratedAt      time.Time      `json:"generated_at"`
	TotalEvaluated   int            `json:"total_evaluated"`
	TopEligible      []DigestEntry  `json:"top_eligible,omitempty"`
	NeedsResearch    []DigestEntry  `json:"needs_research,omitempty"`
	RejectedByReason map[string]int `json:"rejected_by_reason,omitempty"`
	ScamCount        int            `json:"scam_count"`
	AgencyCount      int            `json:"agency_count"`
	AICalls          int            `json:"ai_calls"`
}

// EvaluateJobs runs deterministic filtering, scam/agency detection,
// tri-state geopolitical triage, language detection, Skill-DAG coverage, and
// section-weighted BM25F ranking with 0 LLM calls.
func (s *Service) EvaluateJobs(ctx context.Context, userSlug string, opts EvaluateOptions) (EvaluateResult, error) {
	ctx, logRun := s.startProcessLog(ctx, userSlug, "evaluate", "Job Evaluation & Ranking")
	start := time.Now()
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn().UTC()

	ws, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		logRun.Finish(err, "")
		return EvaluateResult{}, err
	}
	if err := ws.EnsureDirs(); err != nil {
		logRun.Finish(err, "")
		return EvaluateResult{}, fmt.Errorf("ensure workspace dirs: %w", err)
	}
	compiled, kbErr := s.loadOrCompileKB(ctx, ws)
	if kbErr != nil {
		logRun.Warn("kb", fmt.Sprintf("continuing without compiled kb: %v", kbErr), nil)
		s.emitWarning("evaluate", ws.UserSlug, fmt.Sprintf("continuing without compiled kb: %v", kbErr))
	}

	st, owned, _, dbErr := s.openStoreIfAvailable(ctx, cfg)
	if dbErr != nil {
		logRun.Warn("store", fmt.Sprintf("postgres unavailable, using local json: %v", dbErr), nil)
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

	jobs := opts.Jobs
	if len(jobs) == 0 {
		jobs, err = s.loadStoredJobs(ctx, ws, st, userID, opts.Limit)
		if err != nil {
			logRun.Finish(err, "")
			return EvaluateResult{}, err
		}
	}
	if len(jobs) == 0 {
		logRun.Info("empty", "no stored jobs to evaluate", nil)
		logRun.Finish(nil, "0 jobs")
		// Emit completion so UI progress never waits on an evaluation that had nothing to do.
		s.emitEvent(Event{
			Kind:      EventProgress,
			Stage:     "evaluate",
			Message:   "no discovered jobs to evaluate yet; run discovery first",
			UserSlug:  ws.UserSlug,
			Timestamp: time.Now().UTC(),
			Data:      map[string]any{"phase": "done", "operation": "evaluate", "current": 0, "total": 0, "jobs_evaluated": 0},
		})
		return EvaluateResult{
			UserSlug:         ws.UserSlug,
			RunID:            fmt.Sprintf("eval-%d", now.Unix()),
			RejectedByReason: map[string]int{},
		}, nil
	}
	logRun.Info("start", fmt.Sprintf("evaluating %d jobs", len(jobs)), map[string]any{"count": len(jobs)})
	s.emitEvent(Event{
		Kind:      EventProgress,
		Stage:     "evaluate",
		Message:   fmt.Sprintf("evaluating %d stored jobs", len(jobs)),
		UserSlug:  ws.UserSlug,
		Timestamp: time.Now().UTC(),
		Data:      map[string]any{"phase": "start", "current": 0, "total": len(jobs)},
	})

	packExt := loadLocalPackExtensions(ws)
	opts.ExtraSkills = append(opts.ExtraSkills, packExt.Skills...)
	opts.ExtraAgencies = append(opts.ExtraAgencies, packExt.Agencies...)
	opts.ExtraEOR = append(opts.ExtraEOR, packExt.EORProviders...)
	opts.ExtraDisq = append(opts.ExtraDisq, packExt.Disqualifiers...)
	if opts.StateDir == "" {
		opts.StateDir = ws.StateDir
	}
	if opts.HTMLCleaner == nil {
		opts.HTMLCleaner = s.seams.HTMLCleaner
	}
	if opts.Ranker == nil {
		opts.Ranker = s.seams.Ranker
	}
	if opts.OnProgress == nil {
		opts.OnProgress = func(current, total int) {
			s.emitEvent(Event{
				Kind:      EventProgress,
				Stage:     "evaluate",
				Message:   fmt.Sprintf("evaluated %d/%d jobs", current, total),
				UserSlug:  ws.UserSlug,
				Timestamp: time.Now().UTC(),
				Data:      map[string]any{"phase": "progress", "operation": "evaluate", "current": current, "total": total},
			})
		}
	}

	var (
		evals []domain.EvaluationResult
		runID string
		res   EvaluateResult
	)
	run := func() error {
		var bErr error
		evals, _, bErr = EvaluateBatch(ctx, jobs, compiled, cfg, opts, st, userID, now)
		if bErr != nil {
			return bErr
		}
		runID = fmt.Sprintf("eval-%d", now.Unix())
		res = EvaluateResult{
			UserSlug:         ws.UserSlug,
			RunID:            runID,
			JobsEvaluated:    len(evals),
			RejectedByReason: make(map[string]int),
			DurationMs:       time.Since(start).Milliseconds(),
		}
		for i := range evals {
			evals[i].SelectionRunID = runID
			switch evals[i].EligibilityStatus {
			case domain.EligibilityEligible:
				res.EligibleCount++
			case domain.EligibilityNeedsDeepResearch:
				res.NeedsResearchCnt++
			case domain.EligibilityIneligible:
				res.IneligibleCount++
				for _, d := range evals[i].Disqualifiers {
					res.RejectedByReason[d]++
				}
			}
			if len(evals[i].ScamFlags) > 0 {
				res.ScamFlaggedCount++
			}
			if evals[i].AgencyFlag {
				res.AgencyCount++
			}
		}
		return s.persistEvaluations(ctx, ws, st, userID, evals)
	}
	if err := s.withWorkspaceLock(ctx, st, userID, ws.UserSlug, run); err != nil {
		logRun.Finish(err, "")
		return res, err
	}

	sort.Slice(evals, func(i, j int) bool { return evals[i].ScoreTotal > evals[j].ScoreTotal })
	for i := 0; i < len(evals) && len(res.TopCandidateIDs) < 10; i++ {
		if evals[i].EligibilityStatus != domain.EligibilityIneligible && len(evals[i].ScamFlags) == 0 {
			res.TopCandidateIDs = append(res.TopCandidateIDs, evals[i].JobID)
		}
	}
	res.DurationMs = time.Since(start).Milliseconds()
	logRun.Info("summary", fmt.Sprintf("evaluated=%d eligible=%d needs_research=%d ineligible=%d", res.JobsEvaluated, res.EligibleCount, res.NeedsResearchCnt, res.IneligibleCount), map[string]any{
		"rejected_by_reason": res.RejectedByReason,
		"duration_ms":        res.DurationMs,
	})
	s.emitEvent(Event{
		Kind:      EventProgress,
		Stage:     "evaluate",
		Message:   fmt.Sprintf("evaluated %d jobs (%d eligible, %d needs research)", res.JobsEvaluated, res.EligibleCount, res.NeedsResearchCnt),
		UserSlug:  ws.UserSlug,
		Timestamp: time.Now().UTC(),
		Data: map[string]any{
			"phase":                "done",
			"operation":            "evaluate",
			"current":              res.JobsEvaluated,
			"total":                res.JobsEvaluated,
			"jobs_evaluated":       res.JobsEvaluated,
			"eligible_count":       res.EligibleCount,
			"needs_research_count": res.NeedsResearchCnt,
			"ineligible_count":     res.IneligibleCount,
			"scam_count":           res.ScamFlaggedCount,
			"agency_count":         res.AgencyCount,
		},
	})
	logRun.Finish(nil, fmt.Sprintf("evaluated=%d eligible=%d needs_research=%d ineligible=%d", res.JobsEvaluated, res.EligibleCount, res.NeedsResearchCnt, res.IneligibleCount))
	return res, nil
}

// EvaluateBatch executes the pure-Go filtering and ranking pipeline over a slice of jobs.
func EvaluateBatch(
	ctx context.Context,
	jobs []domain.NormalizedJob,
	kb domain.CompiledKB,
	cfg config.Config,
	opts EvaluateOptions,
	st ports.Store,
	userID int64,
	now time.Time,
) ([]domain.EvaluationResult, []WhyResult, error) {
	extraSkills := make([]string, 0, len(kb.Skills)+len(opts.ExtraSkills))
	userSkills := make(map[string]float64, len(kb.Skills))
	for _, sk := range kb.Skills {
		extraSkills = append(extraSkills, sk.CanonicalName)
		userSkills[strings.ToLower(strings.TrimSpace(sk.CanonicalName))] = compute.MaturityWeight(sk.Maturity)
	}
	extraSkills = append(extraSkills, opts.ExtraSkills...)
	lex := compute.DefaultLexiconBundleWithExtras(extraSkills, opts.ExtraEOR, opts.ExtraDisq)
	dag := compute.NewSkillDAG()
	defaultRanker := compute.NewRanker(dag)
	var ranker ports.Ranker = defaultRanker
	if opts.Ranker != nil {
		ranker = opts.Ranker
	}
	langDet := compute.NewLanguageDetector()
	var cleaner ports.HTMLCleaner = compute.NewHTMLCleaner()
	if opts.HTMLCleaner != nil {
		cleaner = opts.HTMLCleaner
	}

	targetLangs := opts.TargetLanguages
	if len(targetLangs) == 0 {
		targetLangs = []string{"en"}
	}
	triageCfg := filter.TriageConfig{
		ResidenceCountry:            firstNonEmptyStr(cfg.Filters.Location.ResidenceCountry, kb.Identity.ResidenceCountry),
		CitizenshipCountries:        kb.Identity.CitizenshipCountries,
		AllowedRegions:              cfg.Filters.Location.AllowedRegions,
		RequiresEOROrContractor:     cfg.Filters.Location.RequiresEOROrContractor,
		PrimaryTitles:               cfg.Filters.PrimaryTitles,
		PlanBTitles:                 cfg.Filters.PlanBTitles,
		ExcludedTerms:               cfg.Filters.ExcludedTerms,
		AllowedWorkModes:            cfg.Filters.WorkModes,
		TargetLanguages:             targetLangs,
		FreshnessMaxDays:            cfg.Filters.FreshnessMaxDays,
		DeepCountryRestrictionCheck: cfg.Filters.Location.DeepCountryRestrictionCheck,
		ExtraAgencies:               opts.ExtraAgencies,
	}

	rawHTMLs := make([]ports.RawHTML, len(jobs))
	for i, j := range jobs {
		rawHTMLs[i] = ports.RawHTML{ID: j.CanonicalID, URL: j.ApplyURL, Body: []byte(j.RawDescription)}
	}
	cleaned, err := cleaner.CleanBatch(ctx, rawHTMLs)
	if err != nil {
		return nil, nil, fmt.Errorf("clean batch: %w", err)
	}

	var evalStore ports.EvaluationStore
	if st != nil {
		if es, ok := st.(ports.EvaluationStore); ok {
			evalStore = es
		}
	}

	triageResults := make([]filter.TriageResult, len(jobs))
	detectedLangs := make([]string, len(jobs))
	candidates := make([]ports.CandidateDoc, len(jobs))
	mustSkillLists := make([][]string, len(jobs))
	optSkillLists := make([][]string, len(jobs))
	sourceCounts := make(map[string]int)

	for i, job := range jobs {
		cd := cleaned[i]
		det := langDet.Detect(string(cd.Text))
		detectedLangs[i] = det.Language

		var cachedBrief *domain.CompanyIntelBrief
		if job.CompanySlug != "" {
			if evalStore != nil {
				if b, found, bErr := evalStore.GetCompanyBrief(ctx, userID, job.CompanySlug); bErr == nil && found {
					if b.TTLExpiresAt.IsZero() || now.Before(b.TTLExpiresAt) {
						cp := b
						cachedBrief = &cp
					}
				}
			}
			if cachedBrief == nil && opts.StateDir != "" {
				if b, found := loadLocalBrief(opts.StateDir, job.CompanySlug); found {
					if b.TTLExpiresAt.IsZero() || now.Before(b.TTLExpiresAt) {
						cp := b
						cachedBrief = &cp
					}
				}
			}
		}

		cachedCanaryOK := loadCachedCanaryOK(opts.StateDir, job, now)

		freshHrs := 48.0
		if job.PostedAt != nil && !job.PostedAt.IsZero() {
			freshHrs = math.Max(0, now.Sub(*job.PostedAt).Hours())
		} else if !job.FirstSeenAt.IsZero() {
			freshHrs = math.Max(0, now.Sub(job.FirstSeenAt).Hours())
		}

		tr := filter.EvaluateTriage(ctx, filter.TriageInput{
			Job:                   job,
			DetectedLanguage:      det.Language,
			FreshnessDays:         freshHrs / 24.0,
			CachedBrief:           cachedBrief,
			CachedCountryCanaryOK: cachedCanaryOK,
			Lexicon:               lex,
		}, triageCfg, opts.RDAP)
		triageResults[i] = tr
		if opts.OnProgress != nil && ((i+1)%10 == 0 || i+1 == len(jobs)) {
			opts.OnProgress(i+1, len(jobs))
		}

		srcKey := job.ATSType
		if len(job.SourceRefs) > 0 && job.SourceRefs[0].SourceID != "" {
			srcKey = job.SourceRefs[0].SourceID
		}
		sourceCounts[srcKey]++

		must := cd.Sections["must_have"]
		if len(must) == 0 && job.DescriptionSections.MustHave != "" {
			must = []byte(job.DescriptionSections.MustHave)
		}
		nice := cd.Sections["nice_to_have"]
		if len(nice) == 0 && job.DescriptionSections.NiceToHave != "" {
			nice = []byte(job.DescriptionSections.NiceToHave)
		}
		if len(must) > 0 {
			mustSkillLists[i] = uniqueEvalStrings(append(lex.ExtractSkills(string(must)), job.RequiredSkills...))
		} else if len(job.RequiredSkills) > 0 {
			mustSkillLists[i] = uniqueEvalStrings(job.RequiredSkills)
		}
		if len(nice) > 0 {
			optSkillLists[i] = uniqueEvalStrings(append(lex.ExtractSkills(string(nice)), job.OptionalSkills...))
		} else if len(job.OptionalSkills) > 0 {
			optSkillLists[i] = uniqueEvalStrings(job.OptionalSkills)
		}

		scoreSkills := make([]string, 0, len(mustSkillLists[i])+len(tr.ExtractedSkills))
		scoreSkills = append(scoreSkills, mustSkillLists[i]...)
		if len(optSkillLists[i]) > 0 {
			optSet := make(map[string]struct{}, len(optSkillLists[i]))
			for _, sk := range optSkillLists[i] {
				optSet[strings.ToLower(strings.TrimSpace(sk))] = struct{}{}
			}
			for _, sk := range tr.ExtractedSkills {
				if _, isOpt := optSet[strings.ToLower(strings.TrimSpace(sk))]; !isOpt {
					scoreSkills = append(scoreSkills, sk)
				}
			}
		} else {
			scoreSkills = append(scoreSkills, tr.ExtractedSkills...)
		}
		scoreSkills = uniqueEvalStrings(scoreSkills)
		if job.TimezoneBounds == "" {
			job.TimezoneBounds = compute.ExtractTimezoneBounds(job.LocationRaw, job.RawDescription)
		}
		candidates[i] = ports.CandidateDoc{
			ID:             job.CanonicalID,
			SourceID:       srcKey,
			Title:          []byte(job.Title),
			MustHave:       must,
			NiceToHave:     nice,
			Body:           cd.Text,
			Skills:         scoreSkills,
			OptionalSkills: optSkillLists[i],
			SeniorityFit:   estimateSeniorityFit(job.Title, cfg.Filters.PrimaryTitles),
			TimezoneFit:    estimateTimezoneFit(job, kb.Identity.Timezone, cfg.Filters.Location.MinTimezoneOverlapHours),
			CompFit:        estimateCompFit(job.CompensationParsed, cfg.Compensation.MinFloor, cfg.Compensation.Currency, cfg.Compensation.Period),
			FreshnessHours: freshHrs,
			RepostCount:    job.RepostCount,
		}
	}

	queryTerms := append([]string(nil), cfg.Filters.PrimaryTitles...)
	queryTerms = append(queryTerms, cfg.Filters.PlanBTitles...)
	for _, sk := range kb.Skills {
		queryTerms = append(queryTerms, sk.CanonicalName)
	}
	cards, err := ranker.ScoreBatch(ctx, candidates, ports.RankProfile{
		TargetTerms:    queryTerms,
		SkillWeights:   userSkills,
		MinScore:       cfg.Filters.MinScore,
		FreshnessHalfL: 168,
		TotalSeen:      len(jobs),
		SourceCounts:   sourceCounts,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("score batch: %w", err)
	}
	if len(cards) != len(jobs) {
		return nil, nil, domain.NewError(domain.ErrKindValidationFailed, "app.EvaluateBatch", fmt.Sprintf("ranker returned %d scorecards for %d jobs", len(cards), len(jobs)), nil)
	}

	evals := make([]domain.EvaluationResult, len(jobs))
	whys := make([]WhyResult, len(jobs))
	for i, job := range jobs {
		tr := triageResults[i]
		sc := cards[i]
		total := sc.Total
		// Apply track bonus/penalty and scam/agency penalties cleanly.
		if tr.Track == domain.TrackRejected {
			total *= 0.65
		}
		if len(tr.ScamFlags) > 0 {
			total *= 0.25
		}
		if tr.AgencyFlag {
			total *= 0.90
		}

		ev := domain.EvaluationResult{
			JobID:             job.CanonicalID,
			Track:             tr.Track,
			HardFilterPassed:  tr.HardFilterPassed,
			Disqualifiers:     tr.Disqualifiers,
			EligibilityStatus: tr.EligibilityStatus,
			EligibilityNotes:  tr.EligibilityNotes,
			ScoreTotal:        math.Round(total*100) / 100,
			ScoreBreakdown: domain.ScoreBreakdown{
				BM25FText:           round3(sc.BM25F),
				SkillDAGCoverage:    round3(sc.SkillDAG),
				SeniorityFit:        round3(candidates[i].SeniorityFit),
				TimezoneFit:         round3(candidates[i].TimezoneFit),
				CompensationFit:     round3(candidates[i].CompFit),
				FreshnessDecay:      round3(sc.Freshness),
				GhostJobPenalty:     round3(sc.GhostPen),
				UCBExplorationBonus: round3(sc.UCBBonus),
			},
			RiskFlags:           tr.RiskFlags,
			ScamFlags:           tr.ScamFlags,
			AgencyFlag:          tr.AgencyFlag,
			SponsorRegistryHits: tr.SponsorRegistryHits,
			EvaluatedAt:         now,
		}
		reqCov := candidates[i].Skills
		optCov := candidates[i].OptionalSkills
		cov := dag.ScoreCoverage(userSkills, reqCov, optCov)
		matched := make([]string, 0, len(cov.Matched))
		for k := range cov.Matched {
			matched = append(matched, k)
		}
		sort.Strings(matched)
		sort.Strings(cov.Propagated)
		sort.Strings(cov.GapFlags)

		evals[i] = ev
		whys[i] = WhyResult{
			Job:              job,
			Evaluation:       ev,
			DetectedLanguage: detectedLangs[i],
			MatchedSkills:    matched,
			PropagatedSkills: cov.Propagated,
			GapFlags:         cov.GapFlags,
		}
	}
	return evals, whys, nil
}

// ExplainJob implements `jobmate why <job-id|url>`, explaining any stored
// (including rejected) or live-fetched posting in full detail.
func (s *Service) ExplainJob(ctx context.Context, userSlug, idOrURL string) (WhyResult, error) {
	ws, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return WhyResult{}, err
	}
	compiled, kbErr := s.loadOrCompileKB(ctx, ws)
	if kbErr != nil {
		s.emitWarning("evaluate", ws.UserSlug, fmt.Sprintf("continuing without compiled kb: %v", kbErr))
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

	var (
		job   domain.NormalizedJob
		found bool
	)
	if st != nil {
		if es, ok := st.(ports.EvaluationStore); ok {
			var fErr error
			job, found, fErr = es.FindJobByIDOrURL(ctx, userID, idOrURL)
			if fErr != nil {
				s.emitWarning("why", ws.UserSlug, fmt.Sprintf("store lookup failed: %v", fErr))
			}
		}
	}
	if !found {
		if localJobs, lErr := s.loadStoredJobs(ctx, ws, nil, 0, 500); lErr == nil {
			for _, j := range localJobs {
				if j.CanonicalID == idOrURL || j.ApplyURL == idOrURL || strings.HasPrefix(j.CanonicalID, idOrURL) {
					job = j
					found = true
					break
				}
			}
		}
	}
	if !found && (strings.HasPrefix(idOrURL, "http://") || strings.HasPrefix(idOrURL, "https://")) {
		fetcher := fetch.NewFetcher(fetch.Options{})
		fetched, ok, fErr := fetcher.FetchJob(ctx, idOrURL)
		if fErr != nil {
			return WhyResult{}, fmt.Errorf("fetch job %s: %w", idOrURL, fErr)
		}
		if ok {
			job = fetched
			found = true
		}
	}
	if !found {
		return WhyResult{}, domain.NewError(domain.ErrKindNotFound, "app.ExplainJob", "job not found: "+idOrURL, domain.ErrNotFound)
	}

	packExt := loadLocalPackExtensions(ws)
	_, whys, err := EvaluateBatch(ctx, []domain.NormalizedJob{job}, compiled, cfg, EvaluateOptions{
		ExtraSkills:   packExt.Skills,
		ExtraAgencies: packExt.Agencies,
		ExtraEOR:      packExt.EORProviders,
		ExtraDisq:     packExt.Disqualifiers,
		StateDir:      ws.StateDir,
		HTMLCleaner:   s.seams.HTMLCleaner,
		Ranker:        s.seams.Ranker,
	}, st, userID, time.Now().UTC())
	if err != nil {
		return WhyResult{}, err
	}
	res := whys[0]

	// Prefer persisted evaluation so corpus-level BM25F/UCB scores stay
	// consistent with evaluate and digest output.
	if persisted, ok := s.loadSingleEvaluation(ctx, ws, st, userID, job.CanonicalID); ok {
		res.Evaluation = persisted
	}
	return res, nil
}

// BuildDigest generates Digest v1 summarizing top eligible candidates,
// NEEDS_DEEP_RESEARCH shortlist, and never-silent rejection reasons.
func (s *Service) BuildDigest(ctx context.Context, userSlug string, topN int) (DigestResult, error) {
	if topN <= 0 {
		topN = 10
	}
	ws, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return DigestResult{}, err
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
	jobs, err := s.loadStoredJobs(ctx, ws, st, userID, 2000)
	if err != nil {
		return DigestResult{}, err
	}
	evals, err := s.loadStoredEvaluations(ctx, ws, st, userID, 2000)
	if err != nil {
		return DigestResult{}, err
	}
	if len(evals) == 0 && len(jobs) > 0 {
		compiled, kbErr := s.loadOrCompileKB(ctx, ws)
		if kbErr != nil {
			s.emitWarning("digest", ws.UserSlug, fmt.Sprintf("continuing without compiled kb: %v", kbErr))
		}
		packExt := loadLocalPackExtensions(ws)
		evals, _, err = EvaluateBatch(ctx, jobs, compiled, cfg, EvaluateOptions{
			ExtraSkills:   packExt.Skills,
			ExtraAgencies: packExt.Agencies,
			ExtraEOR:      packExt.EORProviders,
			ExtraDisq:     packExt.Disqualifiers,
			StateDir:      ws.StateDir,
			HTMLCleaner:   s.seams.HTMLCleaner,
			Ranker:        s.seams.Ranker,
		}, st, userID, time.Now().UTC())
		if err != nil {
			return DigestResult{}, err
		}
	}
	jobByID := make(map[string]domain.NormalizedJob, len(jobs))
	for _, j := range jobs {
		jobByID[j.CanonicalID] = j
	}
	sort.Slice(evals, func(i, j int) bool { return evals[i].ScoreTotal > evals[j].ScoreTotal })

	dig := DigestResult{
		UserSlug:         ws.UserSlug,
		GeneratedAt:      time.Now().UTC(),
		TotalEvaluated:   len(evals),
		RejectedByReason: make(map[string]int),
	}
	for _, ev := range evals {
		if len(ev.ScamFlags) > 0 {
			dig.ScamCount++
		}
		if ev.AgencyFlag {
			dig.AgencyCount++
		}
		j := jobByID[ev.JobID]
		ent := DigestEntry{
			JobID:       ev.JobID,
			Title:       j.Title,
			Company:     j.Company,
			ApplyURL:    j.ApplyURL,
			Score:       ev.ScoreTotal,
			Track:       string(ev.Track),
			Eligibility: string(ev.EligibilityStatus),
			Agency:      ev.AgencyFlag,
			ScamFlags:   ev.ScamFlags,
			Notes:       ev.EligibilityNotes,
		}
		switch ev.EligibilityStatus {
		case domain.EligibilityEligible:
			if len(dig.TopEligible) < topN {
				dig.TopEligible = append(dig.TopEligible, ent)
			}
		case domain.EligibilityNeedsDeepResearch:
			if len(dig.NeedsResearch) < topN {
				dig.NeedsResearch = append(dig.NeedsResearch, ent)
			}
		case domain.EligibilityIneligible:
			for _, d := range ev.Disqualifiers {
				dig.RejectedByReason[d]++
			}
		}
	}
	return dig, nil
}

func (s *Service) loadStoredJobs(ctx context.Context, ws workspace.Paths, st ports.Store, userID int64, limit int) ([]domain.NormalizedJob, error) {
	if limit <= 0 {
		limit = 2000
	}
	if st != nil {
		if ss, ok := st.(ports.SourceStore); ok {
			jobs, err := ss.ListJobs(ctx, userID, limit)
			if err != nil {
				return nil, fmt.Errorf("list jobs from store: %w", err)
			}
			return jobs, nil
		}
	}
	raw, err := os.ReadFile(filepath.Join(ws.StateDir, "jobs.json"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("read jobs.json: %w", err)
	}
	var jobs []domain.NormalizedJob
	if err := json.Unmarshal(raw, &jobs); err != nil {
		return nil, fmt.Errorf("decode jobs.json: %w", err)
	}
	// Sort newest-first so applying limit returns recent postings instead of oldest ones.
	sort.SliceStable(jobs, func(i, j int) bool {
		ti := jobs[i].FirstSeenAt
		if jobs[i].PostedAt != nil && !jobs[i].PostedAt.IsZero() {
			ti = *jobs[i].PostedAt
		}
		tj := jobs[j].FirstSeenAt
		if jobs[j].PostedAt != nil && !jobs[j].PostedAt.IsZero() {
			tj = *jobs[j].PostedAt
		}
		return ti.After(tj)
	})
	if limit > 0 && len(jobs) > limit {
		jobs = jobs[:limit]
	}
	return jobs, nil
}

func (s *Service) loadStoredEvaluations(ctx context.Context, ws workspace.Paths, st ports.Store, userID int64, limit int) ([]domain.EvaluationResult, error) {
	if st != nil {
		if es, ok := st.(ports.EvaluationStore); ok {
			evs, err := es.ListEvaluations(ctx, userID, limit)
			if err != nil {
				return nil, fmt.Errorf("list evaluations from store: %w", err)
			}
			return evs, nil
		}
	}
	raw, err := os.ReadFile(filepath.Join(ws.StateDir, "evaluations.json"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("read evaluations.json: %w", err)
	}
	var evs []domain.EvaluationResult
	if err := json.Unmarshal(raw, &evs); err != nil {
		return nil, fmt.Errorf("decode evaluations.json: %w", err)
	}
	return evs, nil
}

func (s *Service) persistEvaluations(ctx context.Context, ws workspace.Paths, st ports.Store, userID int64, evals []domain.EvaluationResult) error {
	if st != nil {
		if es, ok := st.(ports.EvaluationStore); ok {
			for _, ev := range evals {
				if err := es.UpsertEvaluation(ctx, userID, ev); err != nil {
					return fmt.Errorf("upsert evaluation %s: %w", ev.JobID, err)
				}
			}
			return nil
		}
	}
	if err := os.MkdirAll(ws.StateDir, 0o700); err != nil {
		return fmt.Errorf("create state dir: %w", err)
	}
	evalPath := filepath.Join(ws.StateDir, "evaluations.json")
	merged := make(map[string]domain.EvaluationResult, len(evals))
	if raw, rErr := os.ReadFile(evalPath); rErr == nil {
		var existing []domain.EvaluationResult
		if json.Unmarshal(raw, &existing) == nil {
			for _, ex := range existing {
				if ex.JobID != "" {
					merged[ex.JobID] = ex
				}
			}
		}
	}
	for _, ev := range evals {
		if ev.JobID != "" {
			merged[ev.JobID] = ev
		}
	}
	out := make([]domain.EvaluationResult, 0, len(merged))
	for _, ev := range merged {
		out = append(out, ev)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ScoreTotal != out[j].ScoreTotal {
			return out[i].ScoreTotal > out[j].ScoreTotal
		}
		return out[i].JobID < out[j].JobID
	})
	data, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal evaluations.json: %w", err)
	}
	if err := atomicWriteFile(evalPath, data, 0o600); err != nil {
		return fmt.Errorf("write evaluations.json: %w", err)
	}
	return nil
}

func (s *Service) loadSingleEvaluation(ctx context.Context, ws workspace.Paths, st ports.Store, userID int64, jobID string) (domain.EvaluationResult, bool) {
	if st != nil {
		if es, ok := st.(ports.EvaluationStore); ok {
			if ev, found, err := es.GetEvaluation(ctx, userID, jobID); err == nil && found {
				return ev, true
			}
		}
	}
	evals, err := s.loadStoredEvaluations(ctx, ws, nil, 0, 1000)
	if err != nil {
		return domain.EvaluationResult{}, false
	}
	for _, ev := range evals {
		if ev.JobID == jobID {
			return ev, true
		}
	}
	return domain.EvaluationResult{}, false
}

func loadLocalBrief(stateDir, slug string) (domain.CompanyIntelBrief, bool) {
	p := filepath.Join(stateDir, "companies", slug+".json")
	raw, err := os.ReadFile(p)
	if err != nil {
		return domain.CompanyIntelBrief{}, false
	}
	var brief domain.CompanyIntelBrief
	if err := json.Unmarshal(raw, &brief); err != nil {
		return domain.CompanyIntelBrief{}, false
	}
	return brief, true
}

func loadCachedCanaryOK(stateDir string, job domain.NormalizedJob, now time.Time) *bool {
	if stateDir == "" {
		return nil
	}
	keys := []string{
		slugifyCompany(job.CanonicalID),
		formCacheKey("", job.ApplyURL),
		slugifyCompany(job.ApplyURL),
	}
	for _, k := range keys {
		if k == "" || k == "unknown" {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(stateDir, "forms", k+".json"))
		if err != nil {
			continue
		}
		var capRes form.CaptureResult
		if json.Unmarshal(raw, &capRes) != nil {
			continue
		}
		if !capRes.Schema.CapturedAt.IsZero() && now.Sub(capRes.Schema.CapturedAt) > osint.TTLCanaryDefault {
			continue
		}
		if capRes.Schema.CountryDropdownHasUsr != nil {
			v := *capRes.Schema.CountryDropdownHasUsr
			return &v
		}
	}
	return nil
}

var (
	reInternWord    = regexp.MustCompile(`\b(?:intern|internship|trainee)\b`)
	reJuniorWord    = regexp.MustCompile(`\b(?:junior|entry|associate)\b`)
	rePrincipalWord = regexp.MustCompile(`\b(?:principal|distinguished|vp|director)\b`)
	reSeniorWord    = regexp.MustCompile(`\b(?:staff|lead|senior|sr\.?)\b`)
)

func seniorityRank(title string) int {
	t := strings.ToLower(title)
	switch {
	case reInternWord.MatchString(t):
		return 1
	case reJuniorWord.MatchString(t):
		return 2
	case rePrincipalWord.MatchString(t):
		return 5
	case reSeniorWord.MatchString(t):
		return 4
	default:
		return 3
	}
}

func estimateSeniorityFit(title string, primaryTitles []string) float64 {
	jobRank := seniorityRank(title)
	targetRank := 4
	if len(primaryTitles) > 0 {
		sum := 0
		for _, pt := range primaryTitles {
			sum += seniorityRank(pt)
		}
		targetRank = int(math.Round(float64(sum) / float64(len(primaryTitles))))
	}
	diff := jobRank - targetRank
	if diff < 0 {
		diff = -diff
	}
	switch diff {
	case 0:
		return 1.0
	case 1:
		return 0.85
	case 2:
		return 0.6
	default:
		return 0.35
	}
}

var tzCodeOffsets = map[string]float64{
	"utc": 0, "gmt": 0,
	"est": -5, "edt": -4, "cst": -6, "cdt": -5, "mst": -7, "mdt": -6, "pst": -8, "pdt": -7,
	"cet": 1, "cest": 2, "eet": 2, "eest": 3, "ist": 5.5, "irst": 3.5, "irdt": 4.5, "jst": 9, "aest": 10,
}

func parseUTCOffset(raw string) (float64, bool) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return 0, false
	}
	for _, pfx := range []string{"utc", "gmt"} {
		if idx := strings.Index(s, pfx); idx >= 0 {
			rest := s[idx+len(pfx):]
			if len(rest) == 0 || (rest[0] != '+' && rest[0] != '-') {
				return 0, true
			}
			sign := 1.0
			if rest[0] == '-' {
				sign = -1.0
			}
			rest = rest[1:]
			numStr := ""
			for i := 0; i < len(rest); i++ {
				ch := rest[i]
				if (ch >= '0' && ch <= '9') || ch == ':' || ch == '.' {
					numStr += string(ch)
				} else {
					break
				}
			}
			if numStr == "" {
				return 0, false
			}
			if hStr, mStr, ok := strings.Cut(numStr, ":"); ok {
				h, err1 := strconv.ParseFloat(hStr, 64)
				m, err2 := strconv.ParseFloat(mStr, 64)
				if err1 == nil && err2 == nil {
					return sign * (h + m/60.0), true
				}
			}
			if h, err := strconv.ParseFloat(numStr, 64); err == nil {
				return sign * h, true
			}
		}
	}
	for _, tok := range strings.FieldsFunc(s, func(r rune) bool { return r < 'a' || r > 'z' }) {
		if off, ok := tzCodeOffsets[tok]; ok {
			return off, true
		}
	}
	return 0, false
}

func estimateTimezoneFit(job domain.NormalizedJob, userTZ string, minOverlap int) float64 {
	loc := strings.ToLower(job.LocationRaw)
	if strings.Contains(loc, "worldwide") || strings.Contains(loc, "anywhere") {
		return 1.0
	}
	if job.WorkMode == "remote" && job.TimezoneBounds == "" {
		return 0.85
	}
	if jobOff, ok := parseUTCOffset(job.TimezoneBounds); ok {
		if userOff, uok := parseUTCOffset(userTZ); uok {
			diff := math.Abs(jobOff - userOff)
			overlap := math.Max(0, 8.0-diff)
			need := float64(minOverlap)
			if need <= 0 {
				need = 4.0
			}
			if overlap >= need {
				return math.Min(1.0, 0.7+0.3*(overlap/8.0))
			}
			return math.Max(0.2, overlap/need*0.65)
		}
		return 0.8
	}
	return 0.65
}

func uniqueEvalStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		k := strings.ToLower(strings.TrimSpace(s))
		if k == "" {
			continue
		}
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		out = append(out, s)
	}
	return out
}

func estimateCompFit(comp *domain.CompensationRange, minFloor float64, floorCurrency, floorPeriod string) float64 {
	if comp == nil || (comp.Min == 0 && comp.Max == 0) {
		return 0.5 // neutral when undisclosed
	}
	if minFloor <= 0 {
		return 0.8
	}
	cCur := strings.ToUpper(strings.TrimSpace(comp.Currency))
	fCur := strings.ToUpper(strings.TrimSpace(floorCurrency))
	if cCur != "" && fCur != "" && cCur != fCur {
		return 0.5 // avoid cross-currency comparison without FX rates
	}
	top := comp.Max
	if top == 0 {
		top = comp.Min
	}
	topAnnual := annualizeComp(top, comp.Period)
	floorAnnual := annualizeComp(minFloor, floorPeriod)
	if topAnnual <= 0 || floorAnnual <= 0 {
		return 0.5
	}
	if topAnnual >= floorAnnual {
		return 1.0
	}
	if topAnnual >= floorAnnual*0.85 {
		return 0.6
	}
	return 0.2
}

func annualizeComp(amount float64, period string) float64 {
	switch strings.ToLower(strings.TrimSpace(period)) {
	case "hourly", "hour", "hr":
		return amount * 2080
	case "daily", "day":
		return amount * 260
	case "weekly", "week", "wk":
		return amount * 52
	case "monthly", "month", "mo":
		return amount * 12
	case "", "annual", "annually", "yearly", "year", "yr":
		return amount
	default:
		return amount
	}
}

func round3(v float64) float64 {
	return math.Round(v*1000) / 1000
}

// PackExtensions holds declarative extensions loaded from verified local
// registry packs under state/packs/*.json.
type PackExtensions struct {
	Skills        []string
	Agencies      []string
	EORProviders  []string
	Disqualifiers []string
	AITells       []string
}

const maxPackJSONBytes = 16 * 1024 * 1024

// loadLocalPackExtensions merges verified data-only registry pack payloads
// saved under state/packs/*.json into lexicon, agency, EOR, disqualifier, and
// humanizer lists.
func loadLocalPackExtensions(ws workspace.Paths) PackExtensions {
	var ext PackExtensions
	dir := filepath.Join(ws.StateDir, "packs")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ext
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		info, sErr := e.Info()
		if sErr != nil || info.Size() > maxPackJSONBytes {
			continue
		}
		raw, rErr := os.ReadFile(filepath.Join(dir, e.Name()))
		if rErr != nil {
			continue
		}
		var payload packs.PackPayload
		if json.Unmarshal(raw, &payload) != nil {
			continue
		}
		ext.Skills = append(ext.Skills, payload.SkillLexicon...)
		ext.Agencies = append(ext.Agencies, payload.StaffingAgencies...)
		ext.EORProviders = append(ext.EORProviders, payload.EORProviders...)
		ext.Disqualifiers = append(ext.Disqualifiers, payload.Disqualifiers...)
		ext.AITells = append(ext.AITells, payload.AITellPatterns...)
	}
	ext.Skills = uniqueEvalStrings(ext.Skills)
	ext.Agencies = uniqueEvalStrings(ext.Agencies)
	ext.EORProviders = uniqueEvalStrings(ext.EORProviders)
	ext.Disqualifiers = uniqueEvalStrings(ext.Disqualifiers)
	ext.AITells = uniqueEvalStrings(ext.AITells)
	return ext
}
