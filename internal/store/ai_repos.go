package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/ports"
)

func (s *PostgresStore) PromptCacheGet(ctx context.Context, userID int64, promptHash string) (ports.PromptCacheEntry, bool, error) {
	var e ports.PromptCacheEntry
	err := s.pool.QueryRow(ctx, `
		SELECT prompt_hash, provider, model, response, tokens_in, tokens_out, expires_at
		FROM prompt_cache
		WHERE user_id = $1 AND prompt_hash = $2
		  AND (expires_at IS NULL OR expires_at > now())
	`, userID, promptHash).Scan(&e.PromptHash, &e.Provider, &e.Model, &e.Response, &e.TokensIn, &e.TokensOut, &e.ExpiresAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ports.PromptCacheEntry{}, false, nil
		}
		return ports.PromptCacheEntry{}, false, domain.NewError(domain.ErrKindTransport, "store.PromptCacheGet", "query prompt_cache", err)
	}
	return e, true, nil
}

func (s *PostgresStore) PromptCachePut(ctx context.Context, userID int64, entry ports.PromptCacheEntry) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO prompt_cache (prompt_hash, user_id, provider, model, response, tokens_in, tokens_out, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		ON CONFLICT (user_id, prompt_hash) DO UPDATE SET
			provider = EXCLUDED.provider,
			model = EXCLUDED.model,
			response = EXCLUDED.response,
			tokens_in = EXCLUDED.tokens_in,
			tokens_out = EXCLUDED.tokens_out,
			expires_at = EXCLUDED.expires_at,
			created_at = now()
	`, entry.PromptHash, userID, entry.Provider, entry.Model, entry.Response, entry.TokensIn, entry.TokensOut, entry.ExpiresAt)
	if err != nil {
		return domain.NewError(domain.ErrKindTransport, "store.PromptCachePut", "upsert prompt_cache", err)
	}
	return nil
}

func (s *PostgresStore) RecordAICall(ctx context.Context, userID int64, rec ports.AICallRecord) error {
	createdAt := rec.CreatedAt
	if createdAt.IsZero() {
		createdAt = time.Now().UTC()
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO ai_calls (id, user_id, run_id, prompt_hash, tier, provider, model, is_local, tokens_in, tokens_out, latency_ms, outcome, error_kind, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
	`, rec.ID, userID, rec.RunID, rec.PromptHash, rec.Tier, rec.Provider, rec.Model, rec.IsLocal, rec.TokensIn, rec.TokensOut, rec.LatencyMs, rec.Outcome, rec.ErrorKind, createdAt)
	if err != nil {
		return domain.NewError(domain.ErrKindTransport, "store.RecordAICall", "insert ai_calls", err)
	}
	return nil
}

func (s *PostgresStore) SummarizeAICallsSince(ctx context.Context, userID int64, since time.Time) (ports.AICallSummary, error) {
	var sum ports.AICallSummary
	err := s.pool.QueryRow(ctx, `
		SELECT
			COUNT(*)::int,
			COALESCE(SUM(CASE WHEN is_local THEN 0 ELSE (tokens_in + tokens_out) END), 0)::bigint,
			COALESCE(SUM(CASE WHEN is_local THEN (tokens_in + tokens_out) ELSE 0 END), 0)::bigint
		FROM ai_calls
		WHERE user_id = $1 AND created_at >= $2
	`, userID, since).Scan(&sum.Calls, &sum.CloudTokens, &sum.LocalTokens)
	if err != nil {
		return ports.AICallSummary{}, domain.NewError(domain.ErrKindTransport, "store.SummarizeAICallsSince", "summarize ai_calls", err)
	}
	return sum, nil
}

func (s *PostgresStore) UpsertQuotaLedger(ctx context.Context, userID int64, entry ports.QuotaLedgerEntry) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO quota_ledger (provider, model, user_id, rpd_used_today, rpd_limit, tokens_used_day, rpm_remaining, cooldown_until, disabled_reason, reset_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, now())
		ON CONFLICT (user_id, provider, model) DO UPDATE SET
			rpd_used_today = EXCLUDED.rpd_used_today,
			rpd_limit = EXCLUDED.rpd_limit,
			tokens_used_day = EXCLUDED.tokens_used_day,
			rpm_remaining = EXCLUDED.rpm_remaining,
			cooldown_until = EXCLUDED.cooldown_until,
			disabled_reason = EXCLUDED.disabled_reason,
			reset_at = EXCLUDED.reset_at,
			updated_at = now()
	`, entry.Provider, entry.Model, userID, entry.RPDUsedToday, entry.RPDLimit, entry.TokensUsedDay, entry.RPMRemaining, entry.CooldownUntil, entry.DisabledReason, entry.ResetAt)
	if err != nil {
		return domain.NewError(domain.ErrKindTransport, "store.UpsertQuotaLedger", "upsert quota_ledger", err)
	}
	return nil
}

func (s *PostgresStore) ListQuotaLedger(ctx context.Context, userID int64) ([]ports.QuotaLedgerEntry, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT provider, model, rpd_used_today, rpd_limit, tokens_used_day, rpm_remaining, cooldown_until, disabled_reason, reset_at
		FROM quota_ledger
		WHERE user_id = $1
		ORDER BY provider ASC, model ASC
	`, userID)
	if err != nil {
		return nil, domain.NewError(domain.ErrKindTransport, "store.ListQuotaLedger", "query quota_ledger", err)
	}
	defer rows.Close()

	out := make([]ports.QuotaLedgerEntry, 0)
	for rows.Next() {
		var e ports.QuotaLedgerEntry
		if err := rows.Scan(&e.Provider, &e.Model, &e.RPDUsedToday, &e.RPDLimit, &e.TokensUsedDay, &e.RPMRemaining, &e.CooldownUntil, &e.DisabledReason, &e.ResetAt); err != nil {
			return nil, domain.NewError(domain.ErrKindTransport, "store.ListQuotaLedger", "scan quota_ledger", err)
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, domain.NewError(domain.ErrKindTransport, "store.ListQuotaLedger", "iterate quota_ledger", err)
	}
	return out, nil
}

func (s *PostgresStore) ClearQuotaLedger(ctx context.Context, userID int64, provider string) error {
	var err error
	if provider == "" {
		_, err = s.pool.Exec(ctx, `DELETE FROM quota_ledger WHERE user_id = $1`, userID)
	} else {
		_, err = s.pool.Exec(ctx, `DELETE FROM quota_ledger WHERE user_id = $1 AND lower(provider) = lower($2)`, userID, provider)
	}
	if err != nil {
		return domain.NewError(domain.ErrKindTransport, "store.ClearQuotaLedger", "delete quota_ledger", err)
	}
	return nil
}

var _ ports.AIStore = (*PostgresStore)(nil)
