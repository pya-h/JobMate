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

func simHashBands(h uint64) (b0, b1, b2, b3 int) {
	return int(h & 0xffff),
		int((h >> 16) & 0xffff),
		int((h >> 32) & 0xffff),
		int((h >> 48) & 0xffff)
}

func (s *PostgresStore) UpsertJob(ctx context.Context, userID int64, job domain.NormalizedJob) error {
	sourceRefsJSON, err := marshalSliceOrDefault(job.SourceRefs, "[]")
	if err != nil {
		return fmt.Errorf("marshal source_refs: %w", err)
	}
	reqSkillsJSON, err := marshalSliceOrDefault(job.RequiredSkills, "[]")
	if err != nil {
		return fmt.Errorf("marshal required_skills: %w", err)
	}
	optSkillsJSON, err := marshalSliceOrDefault(job.OptionalSkills, "[]")
	if err != nil {
		return fmt.Errorf("marshal optional_skills: %w", err)
	}
	sectionsJSON, err := json.Marshal(job.DescriptionSections)
	if err != nil {
		return fmt.Errorf("marshal description_sections: %w", err)
	}
	signalsJSON, err := marshalSliceOrDefault(job.AssessmentSignals, "[]")
	if err != nil {
		return fmt.Errorf("marshal assessment_signals: %w", err)
	}
	var compJSON []byte
	if job.CompensationParsed != nil {
		compJSON, err = json.Marshal(job.CompensationParsed)
		if err != nil {
			return fmt.Errorf("marshal compensation_parsed: %w", err)
		}
	}
	b0, b1, b2, b3 := simHashBands(job.SimHash64)
	_, err = s.pool.Exec(ctx, `
		INSERT INTO jobs (
			canonical_id, user_id, simhash_64, band0, band1, band2, band3,
			source_refs, title, normalized_title, company, company_slug, company_domain,
			apply_url, ats_type, location_raw, work_mode, timezone_bounds,
			compensation_parsed, required_skills, optional_skills, raw_description,
			description_sections, posted_at, first_seen_at, last_seen_at, repost_count,
			assessment_signals
		) VALUES (
			$1, $2, $3, $4, $5, $6, $7,
			$8, $9, $10, $11, $12, $13,
			$14, $15, $16, $17, $18,
			$19, $20, $21, $22,
			$23, $24, $25, $26, $27,
			$28
		)
		ON CONFLICT (user_id, canonical_id) DO UPDATE SET
			simhash_64 = EXCLUDED.simhash_64,
			band0 = EXCLUDED.band0,
			band1 = EXCLUDED.band1,
			band2 = EXCLUDED.band2,
			band3 = EXCLUDED.band3,
			source_refs = EXCLUDED.source_refs,
			title = EXCLUDED.title,
			normalized_title = EXCLUDED.normalized_title,
			company = EXCLUDED.company,
			company_slug = EXCLUDED.company_slug,
			company_domain = EXCLUDED.company_domain,
			apply_url = EXCLUDED.apply_url,
			ats_type = EXCLUDED.ats_type,
			location_raw = EXCLUDED.location_raw,
			work_mode = EXCLUDED.work_mode,
			timezone_bounds = EXCLUDED.timezone_bounds,
			compensation_parsed = EXCLUDED.compensation_parsed,
			required_skills = EXCLUDED.required_skills,
			optional_skills = EXCLUDED.optional_skills,
			raw_description = EXCLUDED.raw_description,
			description_sections = EXCLUDED.description_sections,
			posted_at = EXCLUDED.posted_at,
			last_seen_at = EXCLUDED.last_seen_at,
			repost_count = EXCLUDED.repost_count,
			assessment_signals = EXCLUDED.assessment_signals
	`,
		job.CanonicalID, userID, int64(job.SimHash64), b0, b1, b2, b3,
		sourceRefsJSON, job.Title, job.NormalizedTitle, job.Company, job.CompanySlug, job.CompanyDomain,
		job.ApplyURL, job.ATSType, job.LocationRaw, job.WorkMode, job.TimezoneBounds,
		compJSON, reqSkillsJSON, optSkillsJSON, job.RawDescription,
		sectionsJSON, job.PostedAt, job.FirstSeenAt, job.LastSeenAt, int(job.RepostCount),
		signalsJSON,
	)
	if err != nil {
		return domain.NewError(domain.ErrKindTransport, "store.UpsertJob", "upsert job", err)
	}
	return nil
}

func (s *PostgresStore) GetJob(ctx context.Context, userID int64, canonicalID string) (domain.NormalizedJob, bool, error) {
	var job domain.NormalizedJob
	var simhash int64
	var repost int
	var refsRaw, compRaw, reqRaw, optRaw, secRaw, sigRaw []byte
	err := s.pool.QueryRow(ctx, `
		SELECT canonical_id, simhash_64, source_refs, title, normalized_title,
		       company, company_slug, company_domain, apply_url, ats_type,
		       location_raw, work_mode, timezone_bounds, compensation_parsed,
		       required_skills, optional_skills, raw_description, description_sections,
		       posted_at, first_seen_at, last_seen_at, repost_count, assessment_signals
		FROM jobs
		WHERE user_id = $1 AND canonical_id = $2
	`, userID, canonicalID).Scan(
		&job.CanonicalID, &simhash, &refsRaw, &job.Title, &job.NormalizedTitle,
		&job.Company, &job.CompanySlug, &job.CompanyDomain, &job.ApplyURL, &job.ATSType,
		&job.LocationRaw, &job.WorkMode, &job.TimezoneBounds, &compRaw,
		&reqRaw, &optRaw, &job.RawDescription, &secRaw,
		&job.PostedAt, &job.FirstSeenAt, &job.LastSeenAt, &repost, &sigRaw,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.NormalizedJob{}, false, nil
		}
		return domain.NormalizedJob{}, false, domain.NewError(domain.ErrKindTransport, "store.GetJob", "query job", err)
	}
	job.SimHash64 = uint64(simhash)
	if repost > 0 {
		job.RepostCount = uint32(repost)
	}
	if err := unmarshalIfPresent(refsRaw, &job.SourceRefs); err != nil {
		return domain.NormalizedJob{}, false, fmt.Errorf("unmarshal source_refs: %w", err)
	}
	if len(compRaw) > 0 && string(compRaw) != "null" {
		var comp domain.CompensationRange
		if err := json.Unmarshal(compRaw, &comp); err != nil {
			return domain.NormalizedJob{}, false, fmt.Errorf("unmarshal compensation_parsed: %w", err)
		}
		job.CompensationParsed = &comp
	}
	if err := unmarshalIfPresent(reqRaw, &job.RequiredSkills); err != nil {
		return domain.NormalizedJob{}, false, fmt.Errorf("unmarshal required_skills: %w", err)
	}
	if err := unmarshalIfPresent(optRaw, &job.OptionalSkills); err != nil {
		return domain.NormalizedJob{}, false, fmt.Errorf("unmarshal optional_skills: %w", err)
	}
	if err := unmarshalIfPresent(secRaw, &job.DescriptionSections); err != nil {
		return domain.NormalizedJob{}, false, fmt.Errorf("unmarshal description_sections: %w", err)
	}
	if err := unmarshalIfPresent(sigRaw, &job.AssessmentSignals); err != nil {
		return domain.NormalizedJob{}, false, fmt.Errorf("unmarshal assessment_signals: %w", err)
	}
	return job, true, nil
}

func (s *PostgresStore) UpsertApplication(ctx context.Context, userID int64, rec domain.ApplicationRecord) error {
	bulletsJSON, err := marshalSliceOrDefault(rec.BulletIDs, "[]")
	if err != nil {
		return fmt.Errorf("marshal bullet_ids: %w", err)
	}
	_, err = s.pool.Exec(ctx, `
		INSERT INTO applications (
			slug, user_id, job_id, state, channel, resume_variant, bullet_ids,
			discovered_at, ready_at, submitted_at, updated_at, blocker, outcome, next_followup_at
		) VALUES (
			$1, $2, $3, $4, $5, $6, $7,
			$8, $9, $10, now(), $11, $12, $13
		)
		ON CONFLICT (user_id, slug) DO UPDATE SET
			job_id = EXCLUDED.job_id,
			state = EXCLUDED.state,
			channel = EXCLUDED.channel,
			resume_variant = EXCLUDED.resume_variant,
			bullet_ids = EXCLUDED.bullet_ids,
			ready_at = EXCLUDED.ready_at,
			submitted_at = EXCLUDED.submitted_at,
			updated_at = now(),
			blocker = EXCLUDED.blocker,
			outcome = EXCLUDED.outcome,
			next_followup_at = EXCLUDED.next_followup_at
	`,
		rec.Slug, userID, rec.JobID, string(rec.State), string(rec.Channel), rec.ResumeVariant, bulletsJSON,
		rec.DiscoveredAt, rec.ReadyAt, rec.SubmittedAt, string(rec.Blocker), string(rec.Outcome), rec.NextFollowupAt,
	)
	if err != nil {
		return domain.NewError(domain.ErrKindTransport, "store.UpsertApplication", "upsert application", err)
	}
	return nil
}

func (s *PostgresStore) GetApplicationBySlug(ctx context.Context, userID int64, slug string) (domain.ApplicationRecord, bool, error) {
	var rec domain.ApplicationRecord
	var state, channel, blocker, outcome string
	var bulletsRaw []byte
	err := s.pool.QueryRow(ctx, `
		SELECT slug, job_id, state, channel, resume_variant, bullet_ids,
		       discovered_at, ready_at, submitted_at, updated_at, blocker, outcome, next_followup_at
		FROM applications
		WHERE user_id = $1 AND slug = $2
	`, userID, slug).Scan(
		&rec.Slug, &rec.JobID, &state, &channel, &rec.ResumeVariant, &bulletsRaw,
		&rec.DiscoveredAt, &rec.ReadyAt, &rec.SubmittedAt, &rec.UpdatedAt, &blocker, &outcome, &rec.NextFollowupAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.ApplicationRecord{}, false, nil
		}
		return domain.ApplicationRecord{}, false, domain.NewError(domain.ErrKindTransport, "store.GetApplicationBySlug", "query application", err)
	}
	rec.State = domain.ApplicationState(state)
	rec.Channel = domain.ApplicationChannel(channel)
	rec.Blocker = domain.BlockerCode(blocker)
	rec.Outcome = domain.ApplicationOutcome(outcome)
	if err := unmarshalIfPresent(bulletsRaw, &rec.BulletIDs); err != nil {
		return domain.ApplicationRecord{}, false, fmt.Errorf("unmarshal bullet_ids: %w", err)
	}
	return rec, true, nil
}

func (s *PostgresStore) ListApplications(ctx context.Context, userID int64, state domain.ApplicationState) ([]domain.ApplicationRecord, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT slug, job_id, state, channel, resume_variant, bullet_ids,
		       discovered_at, ready_at, submitted_at, updated_at, blocker, outcome, next_followup_at
		FROM applications
		WHERE user_id = $1 AND ($2 = '' OR state = $2)
		ORDER BY updated_at DESC, slug ASC
	`, userID, string(state))
	if err != nil {
		return nil, domain.NewError(domain.ErrKindTransport, "store.ListApplications", "query applications", err)
	}
	defer rows.Close()

	out := make([]domain.ApplicationRecord, 0)
	for rows.Next() {
		var rec domain.ApplicationRecord
		var st, ch, bl, oc string
		var bulletsRaw []byte
		if err := rows.Scan(
			&rec.Slug, &rec.JobID, &st, &ch, &rec.ResumeVariant, &bulletsRaw,
			&rec.DiscoveredAt, &rec.ReadyAt, &rec.SubmittedAt, &rec.UpdatedAt, &bl, &oc, &rec.NextFollowupAt,
		); err != nil {
			return nil, domain.NewError(domain.ErrKindTransport, "store.ListApplications", "scan application", err)
		}
		rec.State = domain.ApplicationState(st)
		rec.Channel = domain.ApplicationChannel(ch)
		rec.Blocker = domain.BlockerCode(bl)
		rec.Outcome = domain.ApplicationOutcome(oc)
		if err := unmarshalIfPresent(bulletsRaw, &rec.BulletIDs); err != nil {
			return nil, fmt.Errorf("unmarshal bullet_ids: %w", err)
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, domain.NewError(domain.ErrKindTransport, "store.ListApplications", "iterate applications", err)
	}
	return out, nil
}

func marshalSliceOrDefault(v any, empty string) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("json marshal: %w", err)
	}
	if string(b) == "null" {
		return []byte(empty), nil
	}
	return b, nil
}

func unmarshalIfPresent(raw []byte, dst any) error {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return fmt.Errorf("json unmarshal: %w", err)
	}
	return nil
}

var _ ports.JobApplicationStore = (*PostgresStore)(nil)
