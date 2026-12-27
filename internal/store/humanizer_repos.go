package store

import (
	"context"
	"fmt"

	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/ports"
)

func (s *PostgresStore) UpsertLearnedAITell(ctx context.Context, userID int64, tell ports.LearnedAITell) error {
	kind := tell.Kind
	if kind == "" {
		kind = "phrase"
	}
	hitInc := tell.HitCount
	if hitInc <= 0 {
		hitInc = 1
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO learned_ai_tells (id, user_id, pattern, kind, source_model, hit_count, active, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, now())
		ON CONFLICT (user_id, id) DO UPDATE SET
			pattern = EXCLUDED.pattern,
			kind = EXCLUDED.kind,
			source_model = CASE WHEN EXCLUDED.source_model <> '' THEN EXCLUDED.source_model ELSE learned_ai_tells.source_model END,
			hit_count = learned_ai_tells.hit_count + EXCLUDED.hit_count,
			active = learned_ai_tells.active OR EXCLUDED.active OR (learned_ai_tells.hit_count + EXCLUDED.hit_count >= 2),
			updated_at = now()
	`, tell.ID, userID, tell.Pattern, kind, tell.SourceModel, hitInc, tell.Active)
	if err != nil {
		return domain.NewError(domain.ErrKindTransport, "store.UpsertLearnedAITell", "upsert learned_ai_tells", err)
	}
	return nil
}

func (s *PostgresStore) ListActiveLearnedAITells(ctx context.Context, userID int64) ([]ports.LearnedAITell, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, pattern, kind, source_model, hit_count, active, updated_at
		FROM learned_ai_tells
		WHERE user_id = $1 AND active = true
		ORDER BY hit_count DESC, updated_at DESC, id ASC
	`, userID)
	if err != nil {
		return nil, domain.NewError(domain.ErrKindTransport, "store.ListActiveLearnedAITells", "query learned_ai_tells", err)
	}
	defer rows.Close()

	out := make([]ports.LearnedAITell, 0)
	for rows.Next() {
		var t ports.LearnedAITell
		if err := rows.Scan(&t.ID, &t.Pattern, &t.Kind, &t.SourceModel, &t.HitCount, &t.Active, &t.UpdatedAt); err != nil {
			return nil, domain.NewError(domain.ErrKindTransport, "store.ListActiveLearnedAITells", "scan learned_ai_tells", err)
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, domain.NewError(domain.ErrKindTransport, "store.ListActiveLearnedAITells", "iterate learned_ai_tells", err)
	}
	return out, nil
}

func (s *PostgresStore) InsertHumanizerEvent(ctx context.Context, userID int64, ev ports.HumanizerEvent) error {
	rulesJSON, err := marshalSliceOrDefault(ev.RulesHit, "[]")
	if err != nil {
		return fmt.Errorf("marshal rules_hit: %w", err)
	}
	_, err = s.pool.Exec(ctx, `
		INSERT INTO humanizer_events (id, user_id, doc_kind, model, before_text, after_text, rules_hit)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (user_id, id) DO NOTHING
	`, ev.ID, userID, ev.DocKind, ev.Model, ev.BeforeText, ev.AfterText, rulesJSON)
	if err != nil {
		return domain.NewError(domain.ErrKindTransport, "store.InsertHumanizerEvent", "insert humanizer_events", err)
	}
	return nil
}

func (s *PostgresStore) TopRulesByModel(ctx context.Context, userID int64, model string, limit int) ([]ports.RuleCount, error) {
	if limit <= 0 {
		limit = 10
	}
	rows, err := s.pool.Query(ctx, `
		SELECT rule, count(*)::int AS cnt
		FROM humanizer_events, jsonb_array_elements_text(rules_hit) AS rule
		WHERE user_id = $1 AND ($2 = '' OR model = $2)
		GROUP BY rule
		ORDER BY cnt DESC, rule ASC
		LIMIT $3
	`, userID, model, limit)
	if err != nil {
		return nil, domain.NewError(domain.ErrKindTransport, "store.TopRulesByModel", "aggregate humanizer_events", err)
	}
	defer rows.Close()

	out := make([]ports.RuleCount, 0)
	for rows.Next() {
		var rc ports.RuleCount
		if err := rows.Scan(&rc.Rule, &rc.Count); err != nil {
			return nil, domain.NewError(domain.ErrKindTransport, "store.TopRulesByModel", "scan rule count", err)
		}
		out = append(out, rc)
	}
	if err := rows.Err(); err != nil {
		return nil, domain.NewError(domain.ErrKindTransport, "store.TopRulesByModel", "iterate rule counts", err)
	}
	return out, nil
}

var _ ports.HumanizerStore = (*PostgresStore)(nil)
