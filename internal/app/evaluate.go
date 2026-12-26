package app

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/pya-h/JobMate/internal/compute"
	"github.com/pya-h/JobMate/internal/config"
	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/fetch"
	"github.com/pya-h/JobMate/internal/filter"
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
	RDAP            *filter.RDAPChecker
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

// EvaluateJobs runs deterministic Stage-4 filtering, scam/agency detection,
// tri-state geopolitical triage, language detection, Skill-DAG coverage, and
// section-weighted BM25F ranking with 0 LLM calls.
func (s *Service) EvaluateJobs(ctx context.Context, userSlug string, opts EvaluateOptions) (EvaluateResult, error) {
	start := time.Now()
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn().UTC()

	ws, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return EvaluateResult{}, err
	}
	if err := ws.EnsureDirs(); err != nil {
		return EvaluateResult{}, fmt.Errorf("ensure workspace dirs: %w", err)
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

	jobs := opts.Jobs
	if len(jobs) == 0 {
		jobs, err = s.loadStoredJobs(ctx, ws, st, userID, opts.Limit)
		if err != nil {
			return EvaluateResult{}, err
		}
	}
	if len(jobs) == 0 {
		return EvaluateResult{
			UserSlug:         ws.UserSlug,
			RunID:            fmt.Sprintf("eval-%d", now.Unix()),
			RejectedByReason: map[string]int{},
		}, nil
	}

	packSkills, packAgencies := loadLocalPackExtensions(ws)
	opts.ExtraSkills = append(opts.ExtraSkills, packSkills...)
	opts.ExtraAgencies = append(opts.ExtraAgencies, packAgencies...)

	evals, _, err := EvaluateBatch(ctx, jobs, compiled, cfg, opts, st, userID, now)
	if err != nil {
		return EvaluateResult{}, err
	}

	runID := fmt.Sprintf("eval-%d", now.Unix())
	res := EvaluateResult{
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

	if err := s.persistEvaluations(ctx, ws, st, userID, evals); err != nil {
		return res, err
	}

	sort.Slice(evals, func(i, j int) bool { return evals[i].ScoreTotal > evals[j].ScoreTotal })
	for i := 0; i < len(evals) && len(res.TopCandidateIDs) < 10; i++ {
		if evals[i].EligibilityStatus != domain.EligibilityIneligible && len(evals[i].ScamFlags) == 0 {
			res.TopCandidateIDs = append(res.TopCandidateIDs, evals[i].JobID)
		}
	}
	res.DurationMs = time.Since(start).Milliseconds()
	return res, nil
}

// EvaluateBatch executes the pure-Go Stage-4 pipeline over a slice of jobs.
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
	lex := compute.DefaultLexiconBundle(extraSkills...)
	dag := compute.NewSkillDAG()
	ranker := compute.NewRanker(dag)
	langDet := compute.NewLanguageDetector()
	cleaner := compute.NewHTMLCleaner()

	targetLangs := opts.TargetLanguages
	if len(targetLangs) == 0 {
		targetLangs = []string{"en"}
	}
	triageCfg := filter.TriageConfig{
		ResidenceCountry:            cfg.Filters.Location.ResidenceCountry,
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
	sourceCounts := make(map[string]int)

	for i, job := range jobs {
		cd := cleaned[i]
		det := langDet.Detect(string(cd.Text))
		detectedLangs[i] = det.Language

		var cachedBrief *domain.CompanyIntelBrief
		if evalStore != nil && job.CompanySlug != "" {
			if b, found, bErr := evalStore.GetCompanyBrief(ctx, userID, job.CompanySlug); bErr == nil && found {
				if b.TTLExpiresAt.IsZero() || now.Before(b.TTLExpiresAt) {
					cp := b
					cachedBrief = &cp
				}
			}
		}

		freshHrs := 48.0
		if job.PostedAt != nil && !job.PostedAt.IsZero() {
			freshHrs = math.Max(0, now.Sub(*job.PostedAt).Hours())
		} else if !job.FirstSeenAt.IsZero() {
			freshHrs = math.Max(0, now.Sub(job.FirstSeenAt).Hours())
		}

		tr := filter.EvaluateTriage(ctx, filter.TriageInput{
			Job:              job,
			DetectedLanguage: det.Language,
			FreshnessDays:    freshHrs / 24.0,
			CachedBrief:      cachedBrief,
			Lexicon:          lex,
		}, triageCfg, opts.RDAP)
		triageResults[i] = tr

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
		candidates[i] = ports.CandidateDoc{
			ID:             job.CanonicalID,
			Title:          []byte(job.Title),
			MustHave:       must,
			NiceToHave:     nice,
			Body:           cd.Text,
			Skills:         tr.ExtractedSkills,
			SeniorityFit:   estimateSeniorityFit(job.Title),
			TimezoneFit:    estimateTimezoneFit(job, cfg.Filters.Location.MinTimezoneOverlapHours),
			CompFit:        estimateCompFit(job.CompensationParsed, cfg.Compensation.MinFloor),
			FreshnessHours: freshHrs,
			RepostCount:    job.RepostCount,
		}
	}

	ranker.TotalSeen = len(jobs)
	for _, job := range jobs {
		srcKey := job.ATSType
		if len(job.SourceRefs) > 0 && job.SourceRefs[0].SourceID != "" {
			srcKey = job.SourceRefs[0].SourceID
		}
		ranker.SourceCounts[job.CanonicalID] = sourceCounts[srcKey]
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
		cov := dag.ScoreCoverage(userSkills, tr.ExtractedSkills, nil)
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

	packSkills, packAgencies := loadLocalPackExtensions(ws)
	_, whys, err := EvaluateBatch(ctx, []domain.NormalizedJob{job}, compiled, cfg, EvaluateOptions{
		ExtraSkills:   packSkills,
		ExtraAgencies: packAgencies,
	}, st, userID, time.Now().UTC())
	if err != nil {
		return WhyResult{}, err
	}
	return whys[0], nil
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
	jobs, err := s.loadStoredJobs(ctx, ws, st, userID, 500)
	if err != nil {
		return DigestResult{}, err
	}
	evals, err := s.loadStoredEvaluations(ctx, ws, st, userID, 500)
	if err != nil {
		return DigestResult{}, err
	}
	if len(evals) == 0 && len(jobs) > 0 {
		compiled, kbErr := s.loadOrCompileKB(ctx, ws)
		if kbErr != nil {
			s.emitWarning("digest", ws.UserSlug, fmt.Sprintf("continuing without compiled kb: %v", kbErr))
		}
		evals, _, err = EvaluateBatch(ctx, jobs, compiled, cfg, EvaluateOptions{}, st, userID, time.Now().UTC())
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
		limit = 500
	}
	if st != nil {
		if ss, ok := st.(ports.SourceStore); ok {
			jobs, err := ss.ListJobs(ctx, userID, limit)
			if err == nil && len(jobs) > 0 {
				return jobs, nil
			}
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
	if limit > 0 && len(jobs) > limit {
		jobs = jobs[:limit]
	}
	return jobs, nil
}

func (s *Service) loadStoredEvaluations(ctx context.Context, ws workspace.Paths, st ports.Store, userID int64, limit int) ([]domain.EvaluationResult, error) {
	if st != nil {
		if es, ok := st.(ports.EvaluationStore); ok {
			evs, err := es.ListEvaluations(ctx, userID, limit)
			if err == nil && len(evs) > 0 {
				return evs, nil
			}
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
	data, err := json.MarshalIndent(evals, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal evaluations.json: %w", err)
	}
	if err := os.WriteFile(filepath.Join(ws.StateDir, "evaluations.json"), data, 0o600); err != nil {
		return fmt.Errorf("write evaluations.json: %w", err)
	}
	return nil
}

func estimateSeniorityFit(title string) float64 {
	t := strings.ToLower(title)
	switch {
	case strings.Contains(t, "intern") || strings.Contains(t, "trainee"):
		return 0.4
	case strings.Contains(t, "principal") || strings.Contains(t, "vp ") || strings.Contains(t, "director"):
		return 0.7
	case strings.Contains(t, "senior") || strings.Contains(t, "staff") || strings.Contains(t, "lead"):
		return 1.0
	default:
		return 0.9
	}
}

func estimateTimezoneFit(job domain.NormalizedJob, minOverlap int) float64 {
	if job.WorkMode == "remote" && job.TimezoneBounds == "" {
		return 0.85
	}
	if strings.Contains(strings.ToLower(job.LocationRaw), "worldwide") || strings.Contains(strings.ToLower(job.LocationRaw), "anywhere") {
		return 1.0
	}
	if minOverlap > 0 && job.TimezoneBounds != "" {
		if idx := strings.Index(job.TimezoneBounds, "UTC+"); idx >= 0 {
			rest := job.TimezoneBounds[idx+4:]
			fields := strings.FieldsFunc(rest, func(r rune) bool { return r < '0' || r > '9' })
			if len(fields) > 0 {
				if n, err := strconv.Atoi(fields[0]); err == nil && n >= 0 {
					return 0.8
				}
			}
		}
	}
	return 0.65
}

func estimateCompFit(comp *domain.CompensationRange, minFloor float64) float64 {
	if comp == nil || (comp.Min == 0 && comp.Max == 0) {
		return 0.5 // neutral when undisclosed
	}
	if minFloor <= 0 {
		return 0.8
	}
	top := comp.Max
	if top == 0 {
		top = comp.Min
	}
	if top >= minFloor {
		return 1.0
	}
	if top >= minFloor*0.85 {
		return 0.6
	}
	return 0.2
}

func round3(v float64) float64 {
	return math.Round(v*1000) / 1000
}

// loadLocalPackExtensions merges verified data-only registry pack payloads
// saved under state/packs/*.json into Stage-4 lexicon and agency lists.
func loadLocalPackExtensions(ws workspace.Paths) (skills, agencies []string) {
	dir := filepath.Join(ws.StateDir, "packs")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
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
		skills = append(skills, payload.SkillLexicon...)
		agencies = append(agencies, payload.StaffingAgencies...)
	}
	return skills, agencies
}
