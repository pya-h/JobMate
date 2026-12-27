package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/ports"
)

func (s *PostgresStore) Pool() *pgxpool.Pool {
	return s.pool
}

func (s *PostgresStore) UpsertMemoryEntry(ctx context.Context, userID int64, entry ports.MemoryEntry) error {
	tagsJSON, err := json.Marshal(entry.Tags)
	if err != nil {
		return fmt.Errorf("marshal memory tags: %w", err)
	}
	if entry.Tags == nil {
		tagsJSON = []byte("[]")
	}
	_, err = s.pool.Exec(ctx, `
		INSERT INTO memory_entries (id, user_id, kind, title, body, tags, source_ref, confidence, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, now())
		ON CONFLICT (user_id, id) DO UPDATE SET
			kind = EXCLUDED.kind,
			title = EXCLUDED.title,
			body = EXCLUDED.body,
			tags = EXCLUDED.tags,
			source_ref = EXCLUDED.source_ref,
			confidence = EXCLUDED.confidence,
			updated_at = now()
	`, entry.ID, userID, entry.Kind, entry.Title, entry.Body, tagsJSON, entry.SourceRef, entry.Confidence)
	if err != nil {
		return domain.NewError(domain.ErrKindTransport, "store.UpsertMemoryEntry", "upsert memory entry", err)
	}
	return nil
}

func (s *PostgresStore) SearchMemory(ctx context.Context, userID int64, kind, query string, limit int) ([]ports.MemoryEntry, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id, kind, title, body, tags, source_ref, confidence, updated_at
		FROM memory_entries
		WHERE user_id = $1
		  AND ($2 = '' OR kind = $2)
		  AND ($3 = '' OR search_vec @@ plainto_tsquery('english', $3))
		ORDER BY
			CASE WHEN $3 = '' THEN 0 ELSE ts_rank(search_vec, plainto_tsquery('english', $3)) END DESC,
			updated_at DESC
		LIMIT $4
	`, userID, kind, query, limit)
	if err != nil {
		return nil, domain.NewError(domain.ErrKindTransport, "store.SearchMemory", "query memory entries", err)
	}
	defer rows.Close()

	out := make([]ports.MemoryEntry, 0)
	for rows.Next() {
		var e ports.MemoryEntry
		var tagsRaw []byte
		if err := rows.Scan(&e.ID, &e.Kind, &e.Title, &e.Body, &tagsRaw, &e.SourceRef, &e.Confidence, &e.UpdatedAt); err != nil {
			return nil, domain.NewError(domain.ErrKindTransport, "store.SearchMemory", "scan memory entry", err)
		}
		if len(tagsRaw) > 0 {
			if err := json.Unmarshal(tagsRaw, &e.Tags); err != nil {
				return nil, fmt.Errorf("unmarshal memory tags: %w", err)
			}
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, domain.NewError(domain.ErrKindTransport, "store.SearchMemory", "iterate memory entries", err)
	}
	return out, nil
}

func (s *PostgresStore) DeleteMemoryBySourcePrefix(ctx context.Context, userID int64, kind, prefix string) error {
	_, err := s.pool.Exec(ctx, `
		DELETE FROM memory_entries
		WHERE user_id = $1 AND kind = $2 AND starts_with(source_ref, $3)
	`, userID, kind, prefix)
	if err != nil {
		return domain.NewError(domain.ErrKindTransport, "store.DeleteMemoryBySourcePrefix", "delete stale memory entries", err)
	}
	return nil
}

func (s *PostgresStore) UpsertPendingQuestion(ctx context.Context, userID int64, q ports.PendingQuestion) error {
	optsJSON, err := json.Marshal(q.Options)
	if err != nil {
		return fmt.Errorf("marshal question options: %w", err)
	}
	if q.Options == nil {
		optsJSON = []byte("[]")
	}
	status := q.Status
	if status == "" {
		status = "pending"
	}
	createdAt := q.CreatedAt
	if createdAt.IsZero() {
		createdAt = time.Now().UTC()
	}
	_, err = s.pool.Exec(ctx, `
		INSERT INTO pending_questions (id, user_id, question_key, question, context, job_id, options, answer, status, persist_to_kb, created_at, answered_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
		ON CONFLICT (user_id, id) DO UPDATE SET
			question_key = EXCLUDED.question_key,
			question = EXCLUDED.question,
			context = EXCLUDED.context,
			job_id = EXCLUDED.job_id,
			options = EXCLUDED.options,
			status = CASE WHEN pending_questions.status = 'answered' THEN pending_questions.status ELSE EXCLUDED.status END,
			persist_to_kb = EXCLUDED.persist_to_kb,
			answered_at = COALESCE(pending_questions.answered_at, EXCLUDED.answered_at)
	`, q.ID, userID, q.QuestionKey, q.Question, q.Context, q.JobID, optsJSON, q.Answer, status, q.PersistToKB, createdAt, q.AnsweredAt)
	if err != nil {
		return domain.NewError(domain.ErrKindTransport, "store.UpsertPendingQuestion", "upsert pending question", err)
	}
	return nil
}

func (s *PostgresStore) ListPendingQuestions(ctx context.Context, userID int64, onlyOpen bool) ([]ports.PendingQuestion, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, question_key, question, context, job_id, options, answer, status, persist_to_kb, created_at, answered_at
		FROM pending_questions
		WHERE user_id = $1
		  AND ($2 = false OR status = 'pending')
		ORDER BY created_at ASC, id ASC
	`, userID, onlyOpen)
	if err != nil {
		return nil, domain.NewError(domain.ErrKindTransport, "store.ListPendingQuestions", "query pending questions", err)
	}
	defer rows.Close()

	out := make([]ports.PendingQuestion, 0)
	for rows.Next() {
		var q ports.PendingQuestion
		var optsRaw []byte
		if err := rows.Scan(&q.ID, &q.QuestionKey, &q.Question, &q.Context, &q.JobID, &optsRaw, &q.Answer, &q.Status, &q.PersistToKB, &q.CreatedAt, &q.AnsweredAt); err != nil {
			return nil, domain.NewError(domain.ErrKindTransport, "store.ListPendingQuestions", "scan pending question", err)
		}
		if len(optsRaw) > 0 {
			if err := json.Unmarshal(optsRaw, &q.Options); err != nil {
				return nil, fmt.Errorf("unmarshal question options: %w", err)
			}
		}
		out = append(out, q)
	}
	if err := rows.Err(); err != nil {
		return nil, domain.NewError(domain.ErrKindTransport, "store.ListPendingQuestions", "iterate pending questions", err)
	}
	return out, nil
}

func (s *PostgresStore) AnswerPendingQuestion(ctx context.Context, userID int64, id, answer string) (ports.PendingQuestion, bool, error) {
	var q ports.PendingQuestion
	var optsRaw []byte
	now := time.Now().UTC()
	err := s.pool.QueryRow(ctx, `
		UPDATE pending_questions
		SET answer = $3, status = 'answered', answered_at = $4
		WHERE user_id = $1 AND id = $2
		RETURNING id, question_key, question, context, job_id, options, answer, status, persist_to_kb, created_at, answered_at
	`, userID, id, answer, now).Scan(
		&q.ID, &q.QuestionKey, &q.Question, &q.Context, &q.JobID, &optsRaw, &q.Answer, &q.Status, &q.PersistToKB, &q.CreatedAt, &q.AnsweredAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ports.PendingQuestion{}, false, nil
		}
		return ports.PendingQuestion{}, false, domain.NewError(domain.ErrKindTransport, "store.AnswerPendingQuestion", "update pending question", err)
	}
	if len(optsRaw) > 0 {
		if err := json.Unmarshal(optsRaw, &q.Options); err != nil {
			return ports.PendingQuestion{}, false, fmt.Errorf("unmarshal question options: %w", err)
		}
	}
	return q, true, nil
}
