package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/ports"
)

func (s *PostgresStore) UpsertEvaluation(ctx context.Context, userID int64, ev domain.EvaluationResult) error {
	disqJSON, err := marshalSliceOrDefault(ev.Disqualifiers, "[]")
	if err != nil {
		return fmt.Errorf("marshal disqualifiers: %w", err)
	}
	notesJSON, err := marshalSliceOrDefault(ev.EligibilityNotes, "[]")
	if err != nil {
		return fmt.Errorf("marshal eligibility_notes: %w", err)
	}
	bdJSON, err := json.Marshal(ev.ScoreBreakdown)
	if err != nil {
		return fmt.Errorf("marshal score_breakdown: %w", err)
	}
	riskJSON, err := marshalSliceOrDefault(ev.RiskFlags, "[]")
	if err != nil {
		return fmt.Errorf("marshal risk_flags: %w", err)
	}
	scamJSON, err := marshalSliceOrDefault(ev.ScamFlags, "[]")
	if err != nil {
		return fmt.Errorf("marshal scam_flags: %w", err)
	}
	sponJSON, err := marshalSliceOrDefault(ev.SponsorRegistryHits, "[]")
	if err != nil {
		return fmt.Errorf("marshal sponsor_registry_hits: %w", err)
	}

	_, err = s.pool.Exec(ctx, `
		INSERT INTO evaluations (
			job_id, user_id, track, hard_filter_passed, disqualifiers,
			eligibility_status, eligibility_notes, score_total, score_breakdown,
			risk_flags, scam_flags, agency_flag, sponsor_registry_hits,
			evaluated_at, selection_run_id
		) VALUES (
			$1, $2, $3, $4, $5,
			$6, $7, $8, $9,
			$10, $11, $12, $13,
			$14, $15
		)
		ON CONFLICT (user_id, job_id) DO UPDATE SET
			track = EXCLUDED.track,
			hard_filter_passed = EXCLUDED.hard_filter_passed,
			disqualifiers = EXCLUDED.disqualifiers,
			eligibility_status = EXCLUDED.eligibility_status,
			eligibility_notes = EXCLUDED.eligibility_notes,
			score_total = EXCLUDED.score_total,
			score_breakdown = EXCLUDED.score_breakdown,
			risk_flags = EXCLUDED.risk_flags,
			scam_flags = EXCLUDED.scam_flags,
			agency_flag = EXCLUDED.agency_flag,
			sponsor_registry_hits = EXCLUDED.sponsor_registry_hits,
			evaluated_at = EXCLUDED.evaluated_at,
			selection_run_id = EXCLUDED.selection_run_id
	`,
		ev.JobID, userID, string(ev.Track), ev.HardFilterPassed, disqJSON,
		string(ev.EligibilityStatus), notesJSON, ev.ScoreTotal, bdJSON,
		riskJSON, scamJSON, ev.AgencyFlag, sponJSON,
		ev.EvaluatedAt, ev.SelectionRunID,
	)
	if err != nil {
		return domain.NewError(domain.ErrKindTransport, "store.UpsertEvaluation", "upsert evaluation", err)
	}
	return nil
}

func (s *PostgresStore) GetEvaluation(ctx context.Context, userID int64, jobID string) (domain.EvaluationResult, bool, error) {
	var ev domain.EvaluationResult
	var track, elig string
	var disqRaw, notesRaw, bdRaw, riskRaw, scamRaw, sponRaw []byte
	err := s.pool.QueryRow(ctx, `
		SELECT job_id, track, hard_filter_passed, disqualifiers,
		       eligibility_status, eligibility_notes, score_total, score_breakdown,
		       risk_flags, scam_flags, agency_flag, sponsor_registry_hits,
		       evaluated_at, selection_run_id
		FROM evaluations
		WHERE user_id = $1 AND job_id = $2
	`, userID, jobID).Scan(
		&ev.JobID, &track, &ev.HardFilterPassed, &disqRaw,
		&elig, &notesRaw, &ev.ScoreTotal, &bdRaw,
		&riskRaw, &scamRaw, &ev.AgencyFlag, &sponRaw,
		&ev.EvaluatedAt, &ev.SelectionRunID,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.EvaluationResult{}, false, nil
		}
		return domain.EvaluationResult{}, false, domain.NewError(domain.ErrKindTransport, "store.GetEvaluation", "query evaluation", err)
	}
	ev.Track = domain.Track(track)
	ev.EligibilityStatus = domain.EligibilityStatus(elig)
	if err := unmarshalEvalJSON(&ev, disqRaw, notesRaw, bdRaw, riskRaw, scamRaw, sponRaw); err != nil {
		return domain.EvaluationResult{}, false, err
	}
	return ev, true, nil
}

func (s *PostgresStore) ListEvaluations(ctx context.Context, userID int64, limit int) ([]domain.EvaluationResult, error) {
	if limit <= 0 {
		limit = 200
	}
	rows, err := s.pool.Query(ctx, `
		SELECT job_id, track, hard_filter_passed, disqualifiers,
		       eligibility_status, eligibility_notes, score_total, score_breakdown,
		       risk_flags, scam_flags, agency_flag, sponsor_registry_hits,
		       evaluated_at, selection_run_id
		FROM evaluations
		WHERE user_id = $1
		ORDER BY score_total DESC, job_id ASC
		LIMIT $2
	`, userID, limit)
	if err != nil {
		return nil, domain.NewError(domain.ErrKindTransport, "store.ListEvaluations", "query evaluations", err)
	}
	defer rows.Close()

	out := make([]domain.EvaluationResult, 0)
	for rows.Next() {
		var ev domain.EvaluationResult
		var track, elig string
		var disqRaw, notesRaw, bdRaw, riskRaw, scamRaw, sponRaw []byte
		if err := rows.Scan(
			&ev.JobID, &track, &ev.HardFilterPassed, &disqRaw,
			&elig, &notesRaw, &ev.ScoreTotal, &bdRaw,
			&riskRaw, &scamRaw, &ev.AgencyFlag, &sponRaw,
			&ev.EvaluatedAt, &ev.SelectionRunID,
		); err != nil {
			return nil, domain.NewError(domain.ErrKindTransport, "store.ListEvaluations", "scan evaluation", err)
		}
		ev.Track = domain.Track(track)
		ev.EligibilityStatus = domain.EligibilityStatus(elig)
		if err := unmarshalEvalJSON(&ev, disqRaw, notesRaw, bdRaw, riskRaw, scamRaw, sponRaw); err != nil {
			return nil, err
		}
		out = append(out, ev)
	}
	if err := rows.Err(); err != nil {
		return nil, domain.NewError(domain.ErrKindTransport, "store.ListEvaluations", "iterate evaluations", err)
	}
	return out, nil
}

func unmarshalEvalJSON(ev *domain.EvaluationResult, disqRaw, notesRaw, bdRaw, riskRaw, scamRaw, sponRaw []byte) error {
	if err := unmarshalIfPresent(disqRaw, &ev.Disqualifiers); err != nil {
		return fmt.Errorf("unmarshal disqualifiers: %w", err)
	}
	if err := unmarshalIfPresent(notesRaw, &ev.EligibilityNotes); err != nil {
		return fmt.Errorf("unmarshal eligibility_notes: %w", err)
	}
	if err := unmarshalIfPresent(bdRaw, &ev.ScoreBreakdown); err != nil {
		return fmt.Errorf("unmarshal score_breakdown: %w", err)
	}
	if err := unmarshalIfPresent(riskRaw, &ev.RiskFlags); err != nil {
		return fmt.Errorf("unmarshal risk_flags: %w", err)
	}
	if err := unmarshalIfPresent(scamRaw, &ev.ScamFlags); err != nil {
		return fmt.Errorf("unmarshal scam_flags: %w", err)
	}
	if err := unmarshalIfPresent(sponRaw, &ev.SponsorRegistryHits); err != nil {
		return fmt.Errorf("unmarshal sponsor_registry_hits: %w", err)
	}
	return nil
}

func (s *PostgresStore) UpsertCompanyBrief(ctx context.Context, userID int64, brief domain.CompanyIntelBrief) error {
	raw, err := json.Marshal(brief)
	if err != nil {
		return fmt.Errorf("marshal company brief: %w", err)
	}
	_, err = s.pool.Exec(ctx, `
		INSERT INTO companies (company_slug, user_id, brief, researched_at, ttl_expires_at)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (user_id, company_slug) DO UPDATE SET
			brief = EXCLUDED.brief,
			researched_at = EXCLUDED.researched_at,
			ttl_expires_at = EXCLUDED.ttl_expires_at
	`, brief.CompanySlug, userID, raw, brief.ResearchedAt, brief.TTLExpiresAt)
	if err != nil {
		return domain.NewError(domain.ErrKindTransport, "store.UpsertCompanyBrief", "upsert company brief", err)
	}
	return nil
}

func (s *PostgresStore) GetCompanyBrief(ctx context.Context, userID int64, companySlug string) (domain.CompanyIntelBrief, bool, error) {
	var raw []byte
	err := s.pool.QueryRow(ctx, `
		SELECT brief FROM companies WHERE user_id = $1 AND company_slug = $2
	`, userID, companySlug).Scan(&raw)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.CompanyIntelBrief{}, false, nil
		}
		return domain.CompanyIntelBrief{}, false, domain.NewError(domain.ErrKindTransport, "store.GetCompanyBrief", "query company brief", err)
	}
	var brief domain.CompanyIntelBrief
	if err := json.Unmarshal(raw, &brief); err != nil {
		return domain.CompanyIntelBrief{}, false, fmt.Errorf("unmarshal company brief: %w", err)
	}
	return brief, true, nil
}

func (s *PostgresStore) FindJobByIDOrURL(ctx context.Context, userID int64, idOrURL string) (domain.NormalizedJob, bool, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT canonical_id, simhash_64, source_refs, title, normalized_title,
		       company, company_slug, company_domain, apply_url, ats_type,
		       location_raw, work_mode, timezone_bounds, compensation_parsed,
		       required_skills, optional_skills, raw_description, description_sections,
		       posted_at, first_seen_at, last_seen_at, repost_count, assessment_signals
		FROM jobs
		WHERE user_id = $1 AND (canonical_id = $2 OR apply_url = $2)
		LIMIT 1
	`, userID, idOrURL)
	if err != nil {
		return domain.NormalizedJob{}, false, domain.NewError(domain.ErrKindTransport, "store.FindJobByIDOrURL", "query job", err)
	}
	defer rows.Close()
	list, err := scanJobs(rows)
	if err != nil {
		return domain.NormalizedJob{}, false, err
	}
	if len(list) == 0 {
		return domain.NormalizedJob{}, false, nil
	}
	return list[0], true, nil
}

var _ ports.EvaluationStore = (*PostgresStore)(nil)
