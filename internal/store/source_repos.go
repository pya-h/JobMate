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

func (s *PostgresStore) UpsertSource(ctx context.Context, userID int64, src ports.SourceRecord) error {
	sel := src.SelectorCache
	if len(sel) == 0 {
		sel = json.RawMessage("{}")
	}
	if src.RefreshIntervalS <= 0 {
		src.RefreshIntervalS = 43200
	}
	if src.Status == "" {
		src.Status = "active"
	}
	if src.Origin == "" {
		src.Origin = "seed"
	}
	if src.HealthScore == 0 && src.FailureCount == 0 && src.LastPolledAt == nil {
		src.HealthScore = 1.0
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO sources (
			id, user_id, name, origin, discovered_via, adapter, endpoint_url,
			selector_cache, refresh_interval_s, etag, last_modified, last_polled_at,
			health_score, failure_count, status, updated_at
		) VALUES (
			$1, $2, $3, $4, $5, $6, $7,
			$8, $9, $10, $11, $12,
			$13, $14, $15, now()
		)
		ON CONFLICT (user_id, id) DO UPDATE SET
			name = EXCLUDED.name,
			origin = EXCLUDED.origin,
			discovered_via = EXCLUDED.discovered_via,
			adapter = EXCLUDED.adapter,
			endpoint_url = EXCLUDED.endpoint_url,
			selector_cache = EXCLUDED.selector_cache,
			refresh_interval_s = EXCLUDED.refresh_interval_s,
			etag = EXCLUDED.etag,
			last_modified = EXCLUDED.last_modified,
			last_polled_at = EXCLUDED.last_polled_at,
			health_score = EXCLUDED.health_score,
			failure_count = EXCLUDED.failure_count,
			status = EXCLUDED.status,
			updated_at = now()
	`,
		src.ID, userID, src.Name, src.Origin, src.DiscoveredVia, src.Adapter, src.EndpointURL,
		[]byte(sel), src.RefreshIntervalS, src.ETag, src.LastModified, src.LastPolledAt,
		src.HealthScore, src.FailureCount, src.Status,
	)
	if err != nil {
		return domain.NewError(domain.ErrKindTransport, "store.UpsertSource", "upsert source", err)
	}
	return nil
}

func (s *PostgresStore) GetSource(ctx context.Context, userID int64, id string) (ports.SourceRecord, bool, error) {
	var src ports.SourceRecord
	var selRaw []byte
	err := s.pool.QueryRow(ctx, `
		SELECT id, name, origin, discovered_via, adapter, endpoint_url,
		       selector_cache, refresh_interval_s, etag, last_modified, last_polled_at,
		       health_score, failure_count, status, created_at, updated_at
		FROM sources
		WHERE user_id = $1 AND id = $2
	`, userID, id).Scan(
		&src.ID, &src.Name, &src.Origin, &src.DiscoveredVia, &src.Adapter, &src.EndpointURL,
		&selRaw, &src.RefreshIntervalS, &src.ETag, &src.LastModified, &src.LastPolledAt,
		&src.HealthScore, &src.FailureCount, &src.Status, &src.CreatedAt, &src.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ports.SourceRecord{}, false, nil
		}
		return ports.SourceRecord{}, false, domain.NewError(domain.ErrKindTransport, "store.GetSource", "query source", err)
	}
	if len(selRaw) > 0 {
		src.SelectorCache = json.RawMessage(append([]byte(nil), selRaw...))
	}
	return src, true, nil
}

func (s *PostgresStore) ListSources(ctx context.Context, userID int64, status string) ([]ports.SourceRecord, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, name, origin, discovered_via, adapter, endpoint_url,
		       selector_cache, refresh_interval_s, etag, last_modified, last_polled_at,
		       health_score, failure_count, status, created_at, updated_at
		FROM sources
		WHERE user_id = $1 AND ($2 = '' OR status = $2)
		ORDER BY health_score DESC, id ASC
	`, userID, status)
	if err != nil {
		return nil, domain.NewError(domain.ErrKindTransport, "store.ListSources", "query sources", err)
	}
	defer rows.Close()

	out := make([]ports.SourceRecord, 0)
	for rows.Next() {
		var src ports.SourceRecord
		var selRaw []byte
		if err := rows.Scan(
			&src.ID, &src.Name, &src.Origin, &src.DiscoveredVia, &src.Adapter, &src.EndpointURL,
			&selRaw, &src.RefreshIntervalS, &src.ETag, &src.LastModified, &src.LastPolledAt,
			&src.HealthScore, &src.FailureCount, &src.Status, &src.CreatedAt, &src.UpdatedAt,
		); err != nil {
			return nil, domain.NewError(domain.ErrKindTransport, "store.ListSources", "scan source", err)
		}
		if len(selRaw) > 0 {
			src.SelectorCache = json.RawMessage(append([]byte(nil), selRaw...))
		}
		out = append(out, src)
	}
	if err := rows.Err(); err != nil {
		return nil, domain.NewError(domain.ErrKindTransport, "store.ListSources", "iterate sources", err)
	}
	return out, nil
}

func (s *PostgresStore) DeleteSource(ctx context.Context, userID int64, id string) error {
	if _, err := s.pool.Exec(ctx, `DELETE FROM sources WHERE user_id = $1 AND id = $2`, userID, id); err != nil {
		return domain.NewError(domain.ErrKindTransport, "store.DeleteSource", "delete source", err)
	}
	return nil
}

func (s *PostgresStore) ListJobsBySimHashBands(ctx context.Context, userID int64, bands [4]uint16, companySlug string) ([]domain.NormalizedJob, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT canonical_id, simhash_64, source_refs, title, normalized_title,
		       company, company_slug, company_domain, apply_url, ats_type,
		       location_raw, work_mode, timezone_bounds, compensation_parsed,
		       required_skills, optional_skills, raw_description, description_sections,
		       posted_at, first_seen_at, last_seen_at, repost_count, assessment_signals
		FROM jobs
		WHERE user_id = $1
		  AND ($6 = '' OR company_slug = $6)
		  AND (band0 = $2 OR band1 = $3 OR band2 = $4 OR band3 = $5)
	`, userID, int(bands[0]), int(bands[1]), int(bands[2]), int(bands[3]), companySlug)
	if err != nil {
		return nil, domain.NewError(domain.ErrKindTransport, "store.ListJobsBySimHashBands", "query LSH candidates", err)
	}
	defer rows.Close()
	return scanJobs(rows)
}

func (s *PostgresStore) CountJobs(ctx context.Context, userID int64) (int, error) {
	var n int
	if err := s.pool.QueryRow(ctx, `SELECT COUNT(*)::int FROM jobs WHERE user_id = $1`, userID).Scan(&n); err != nil {
		return 0, domain.NewError(domain.ErrKindTransport, "store.CountJobs", "count jobs", err)
	}
	return n, nil
}

func (s *PostgresStore) ListJobs(ctx context.Context, userID int64, limit int) ([]domain.NormalizedJob, error) {
	if limit <= 0 {
		limit = 200
	}
	rows, err := s.pool.Query(ctx, `
		SELECT canonical_id, simhash_64, source_refs, title, normalized_title,
		       company, company_slug, company_domain, apply_url, ats_type,
		       location_raw, work_mode, timezone_bounds, compensation_parsed,
		       required_skills, optional_skills, raw_description, description_sections,
		       posted_at, first_seen_at, last_seen_at, repost_count, assessment_signals
		FROM jobs
		WHERE user_id = $1
		ORDER BY last_seen_at DESC, canonical_id ASC
		LIMIT $2
	`, userID, limit)
	if err != nil {
		return nil, domain.NewError(domain.ErrKindTransport, "store.ListJobs", "query jobs", err)
	}
	defer rows.Close()
	return scanJobs(rows)
}

func scanJobs(rows pgx.Rows) ([]domain.NormalizedJob, error) {
	out := make([]domain.NormalizedJob, 0)
	for rows.Next() {
		var job domain.NormalizedJob
		var simhash int64
		var repost int
		var refsRaw, compRaw, reqRaw, optRaw, secRaw, sigRaw []byte
		if err := rows.Scan(
			&job.CanonicalID, &simhash, &refsRaw, &job.Title, &job.NormalizedTitle,
			&job.Company, &job.CompanySlug, &job.CompanyDomain, &job.ApplyURL, &job.ATSType,
			&job.LocationRaw, &job.WorkMode, &job.TimezoneBounds, &compRaw,
			&reqRaw, &optRaw, &job.RawDescription, &secRaw,
			&job.PostedAt, &job.FirstSeenAt, &job.LastSeenAt, &repost, &sigRaw,
		); err != nil {
			return nil, domain.NewError(domain.ErrKindTransport, "store.scanJobs", "scan job row", err)
		}
		job.SimHash64 = uint64(simhash)
		if repost > 0 {
			job.RepostCount = uint32(repost)
		}
		if err := unmarshalIfPresent(refsRaw, &job.SourceRefs); err != nil {
			return nil, fmt.Errorf("unmarshal source_refs: %w", err)
		}
		if len(compRaw) > 0 && string(compRaw) != "null" {
			var comp domain.CompensationRange
			if err := json.Unmarshal(compRaw, &comp); err != nil {
				return nil, fmt.Errorf("unmarshal compensation_parsed: %w", err)
			}
			job.CompensationParsed = &comp
		}
		if err := unmarshalIfPresent(reqRaw, &job.RequiredSkills); err != nil {
			return nil, fmt.Errorf("unmarshal required_skills: %w", err)
		}
		if err := unmarshalIfPresent(optRaw, &job.OptionalSkills); err != nil {
			return nil, fmt.Errorf("unmarshal optional_skills: %w", err)
		}
		if err := unmarshalIfPresent(secRaw, &job.DescriptionSections); err != nil {
			return nil, fmt.Errorf("unmarshal description_sections: %w", err)
		}
		if err := unmarshalIfPresent(sigRaw, &job.AssessmentSignals); err != nil {
			return nil, fmt.Errorf("unmarshal assessment_signals: %w", err)
		}
		out = append(out, job)
	}
	if err := rows.Err(); err != nil {
		return nil, domain.NewError(domain.ErrKindTransport, "store.scanJobs", "iterate jobs", err)
	}
	return out, nil
}

func (s *PostgresStore) UpsertRegistryPack(ctx context.Context, userID int64, pack ports.RegistryPackRecord) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO registry_packs (pack_id, user_id, version, checksum, source_url, applied_at)
		VALUES ($1, $2, $3, $4, $5, now())
		ON CONFLICT (user_id, pack_id) DO UPDATE SET
			version = EXCLUDED.version,
			checksum = EXCLUDED.checksum,
			source_url = EXCLUDED.source_url,
			applied_at = now()
	`, pack.PackID, userID, pack.Version, pack.Checksum, pack.SourceURL)
	if err != nil {
		return domain.NewError(domain.ErrKindTransport, "store.UpsertRegistryPack", "upsert registry pack", err)
	}
	return nil
}

func (s *PostgresStore) ListRegistryPacks(ctx context.Context, userID int64) ([]ports.RegistryPackRecord, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT pack_id, version, checksum, source_url, applied_at
		FROM registry_packs
		WHERE user_id = $1
		ORDER BY pack_id ASC
	`, userID)
	if err != nil {
		return nil, domain.NewError(domain.ErrKindTransport, "store.ListRegistryPacks", "query registry packs", err)
	}
	defer rows.Close()

	out := make([]ports.RegistryPackRecord, 0)
	for rows.Next() {
		var p ports.RegistryPackRecord
		if err := rows.Scan(&p.PackID, &p.Version, &p.Checksum, &p.SourceURL, &p.AppliedAt); err != nil {
			return nil, domain.NewError(domain.ErrKindTransport, "store.ListRegistryPacks", "scan registry pack", err)
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, domain.NewError(domain.ErrKindTransport, "store.ListRegistryPacks", "iterate registry packs", err)
	}
	return out, nil
}

var _ ports.SourceStore = (*PostgresStore)(nil)
