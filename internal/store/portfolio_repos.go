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

func (s *PostgresStore) UpsertProudProject(ctx context.Context, userID int64, p domain.ProudProject, sourceETag string) error {
	stackJSON, err := marshalStringSlice(p.Stack)
	if err != nil {
		return fmt.Errorf("marshal project stack: %w", err)
	}
	archJSON, err := marshalStringSlice(p.ArchitectureHighlights)
	if err != nil {
		return fmt.Errorf("marshal project architecture: %w", err)
	}
	impactJSON, err := marshalStringSlice(p.ImpactMetrics)
	if err != nil {
		return fmt.Errorf("marshal project impact: %w", err)
	}
	provJSON, err := json.Marshal(p.Provenance)
	if err != nil {
		return fmt.Errorf("marshal project provenance: %w", err)
	}
	status := string(p.Status)
	if status == "" {
		status = string(domain.ItemConfirmed)
	}
	_, err = s.pool.Exec(ctx, `
		INSERT INTO proud_projects (
			id, user_id, title, repo_url, live_url, summary,
			stack, architecture_highlights, impact_metrics,
			status, source_etag, provenance, updated_at
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,now())
		ON CONFLICT (user_id, id) DO UPDATE SET
			title = EXCLUDED.title,
			repo_url = EXCLUDED.repo_url,
			live_url = EXCLUDED.live_url,
			summary = EXCLUDED.summary,
			stack = EXCLUDED.stack,
			architecture_highlights = EXCLUDED.architecture_highlights,
			impact_metrics = EXCLUDED.impact_metrics,
			status = EXCLUDED.status,
			source_etag = CASE WHEN EXCLUDED.source_etag <> '' THEN EXCLUDED.source_etag ELSE proud_projects.source_etag END,
			provenance = EXCLUDED.provenance,
			updated_at = now()
	`, p.ID, userID, p.Title, p.RepoURL, p.LiveURL, p.Summary, stackJSON, archJSON, impactJSON, status, sourceETag, provJSON)
	if err != nil {
		return domain.NewError(domain.ErrKindTransport, "store.UpsertProudProject", "upsert proud_projects", err)
	}
	return nil
}

func (s *PostgresStore) ListProudProjects(ctx context.Context, userID int64) ([]domain.ProudProject, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, title, repo_url, live_url, summary, stack, architecture_highlights, impact_metrics, status, provenance
		FROM proud_projects
		WHERE user_id = $1
		ORDER BY updated_at DESC, id ASC
	`, userID)
	if err != nil {
		return nil, domain.NewError(domain.ErrKindTransport, "store.ListProudProjects", "query proud_projects", err)
	}
	defer rows.Close()

	out := make([]domain.ProudProject, 0)
	for rows.Next() {
		p, err := scanProudProject(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, domain.NewError(domain.ErrKindTransport, "store.ListProudProjects", "iterate proud_projects", err)
	}
	return out, nil
}

func (s *PostgresStore) GetProudProject(ctx context.Context, userID int64, id string) (domain.ProudProject, bool, error) {
	row := s.pool.QueryRow(ctx, `
		SELECT id, title, repo_url, live_url, summary, stack, architecture_highlights, impact_metrics, status, provenance
		FROM proud_projects
		WHERE user_id = $1 AND id = $2
	`, userID, id)
	p, err := scanProudProject(row)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.ProudProject{}, false, nil
		}
		return domain.ProudProject{}, false, err
	}
	return p, true, nil
}

func (s *PostgresStore) DeleteProudProject(ctx context.Context, userID int64, id string) (bool, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM proud_projects WHERE user_id = $1 AND id = $2`, userID, id)
	if err != nil {
		return false, domain.NewError(domain.ErrKindTransport, "store.DeleteProudProject", "delete proud_projects", err)
	}
	return tag.RowsAffected() > 0, nil
}

func (s *PostgresStore) DeleteProudProjectsNotIn(ctx context.Context, userID int64, keepIDs []string) error {
	if len(keepIDs) == 0 {
		_, err := s.pool.Exec(ctx, `DELETE FROM proud_projects WHERE user_id = $1`, userID)
		if err != nil {
			return domain.NewError(domain.ErrKindTransport, "store.DeleteProudProjectsNotIn", "clear proud_projects", err)
		}
		return nil
	}
	_, err := s.pool.Exec(ctx, `DELETE FROM proud_projects WHERE user_id = $1 AND NOT (id = ANY($2))`, userID, keepIDs)
	if err != nil {
		return domain.NewError(domain.ErrKindTransport, "store.DeleteProudProjectsNotIn", "prune proud_projects", err)
	}
	return nil
}

func (s *PostgresStore) UpsertSolvedProblem(ctx context.Context, userID int64, p domain.SolvedProblem) error {
	tagsJSON, err := marshalStringSlice(p.Tags)
	if err != nil {
		return fmt.Errorf("marshal problem tags: %w", err)
	}
	provJSON, err := json.Marshal(p.Provenance)
	if err != nil {
		return fmt.Errorf("marshal problem provenance: %w", err)
	}
	status := string(p.Status)
	if status == "" {
		status = string(domain.ItemConfirmed)
	}
	_, err = s.pool.Exec(ctx, `
		INSERT INTO solved_problems (
			id, user_id, title, project_ref, commit_sha, commit_url,
			symptom, root_cause, solution_and_tradeoffs, impact,
			tags, status, provenance, updated_at
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,now())
		ON CONFLICT (user_id, id) DO UPDATE SET
			title = EXCLUDED.title,
			project_ref = EXCLUDED.project_ref,
			commit_sha = EXCLUDED.commit_sha,
			commit_url = EXCLUDED.commit_url,
			symptom = EXCLUDED.symptom,
			root_cause = EXCLUDED.root_cause,
			solution_and_tradeoffs = EXCLUDED.solution_and_tradeoffs,
			impact = EXCLUDED.impact,
			tags = EXCLUDED.tags,
			status = EXCLUDED.status,
			provenance = EXCLUDED.provenance,
			updated_at = now()
	`, p.ID, userID, p.Title, p.ProjectRef, p.CommitSHA, p.CommitURL, p.Symptom, p.RootCause, p.SolutionAndTradeoffs, p.Impact, tagsJSON, status, provJSON)
	if err != nil {
		return domain.NewError(domain.ErrKindTransport, "store.UpsertSolvedProblem", "upsert solved_problems", err)
	}
	return nil
}

func (s *PostgresStore) ListSolvedProblems(ctx context.Context, userID int64) ([]domain.SolvedProblem, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, title, project_ref, commit_sha, commit_url, symptom, root_cause, solution_and_tradeoffs, impact, tags, status, provenance
		FROM solved_problems
		WHERE user_id = $1
		ORDER BY updated_at DESC, id ASC
	`, userID)
	if err != nil {
		return nil, domain.NewError(domain.ErrKindTransport, "store.ListSolvedProblems", "query solved_problems", err)
	}
	defer rows.Close()

	out := make([]domain.SolvedProblem, 0)
	for rows.Next() {
		p, err := scanSolvedProblem(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, domain.NewError(domain.ErrKindTransport, "store.ListSolvedProblems", "iterate solved_problems", err)
	}
	return out, nil
}

func (s *PostgresStore) GetSolvedProblem(ctx context.Context, userID int64, id string) (domain.SolvedProblem, bool, error) {
	row := s.pool.QueryRow(ctx, `
		SELECT id, title, project_ref, commit_sha, commit_url, symptom, root_cause, solution_and_tradeoffs, impact, tags, status, provenance
		FROM solved_problems
		WHERE user_id = $1 AND id = $2
	`, userID, id)
	p, err := scanSolvedProblem(row)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.SolvedProblem{}, false, nil
		}
		return domain.SolvedProblem{}, false, err
	}
	return p, true, nil
}

func (s *PostgresStore) DeleteSolvedProblem(ctx context.Context, userID int64, id string) (bool, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM solved_problems WHERE user_id = $1 AND id = $2`, userID, id)
	if err != nil {
		return false, domain.NewError(domain.ErrKindTransport, "store.DeleteSolvedProblem", "delete solved_problems", err)
	}
	return tag.RowsAffected() > 0, nil
}

func (s *PostgresStore) DeleteSolvedProblemsNotIn(ctx context.Context, userID int64, keepIDs []string) error {
	if len(keepIDs) == 0 {
		_, err := s.pool.Exec(ctx, `DELETE FROM solved_problems WHERE user_id = $1`, userID)
		if err != nil {
			return domain.NewError(domain.ErrKindTransport, "store.DeleteSolvedProblemsNotIn", "clear solved_problems", err)
		}
		return nil
	}
	_, err := s.pool.Exec(ctx, `DELETE FROM solved_problems WHERE user_id = $1 AND NOT (id = ANY($2))`, userID, keepIDs)
	if err != nil {
		return domain.NewError(domain.ErrKindTransport, "store.DeleteSolvedProblemsNotIn", "prune solved_problems", err)
	}
	return nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanProudProject(row rowScanner) (domain.ProudProject, error) {
	var p domain.ProudProject
	var stackRaw, archRaw, impactRaw, provRaw []byte
	var status string
	if err := row.Scan(&p.ID, &p.Title, &p.RepoURL, &p.LiveURL, &p.Summary, &stackRaw, &archRaw, &impactRaw, &status, &provRaw); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.ProudProject{}, fmt.Errorf("proud project not found: %w", err)
		}
		return domain.ProudProject{}, domain.NewError(domain.ErrKindTransport, "store.scanProudProject", "scan proud_projects", err)
	}
	p.Status = domain.ItemStatus(status)
	var err error
	if p.Stack, err = unmarshalStringSlice(stackRaw); err != nil {
		return domain.ProudProject{}, fmt.Errorf("unmarshal stack: %w", err)
	}
	if p.ArchitectureHighlights, err = unmarshalStringSlice(archRaw); err != nil {
		return domain.ProudProject{}, fmt.Errorf("unmarshal architecture: %w", err)
	}
	if p.ImpactMetrics, err = unmarshalStringSlice(impactRaw); err != nil {
		return domain.ProudProject{}, fmt.Errorf("unmarshal impact: %w", err)
	}
	if len(provRaw) > 0 {
		if err := json.Unmarshal(provRaw, &p.Provenance); err != nil {
			return domain.ProudProject{}, fmt.Errorf("unmarshal provenance: %w", err)
		}
	}
	return p, nil
}

func scanSolvedProblem(row rowScanner) (domain.SolvedProblem, error) {
	var p domain.SolvedProblem
	var tagsRaw, provRaw []byte
	var status string
	if err := row.Scan(&p.ID, &p.Title, &p.ProjectRef, &p.CommitSHA, &p.CommitURL, &p.Symptom, &p.RootCause, &p.SolutionAndTradeoffs, &p.Impact, &tagsRaw, &status, &provRaw); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.SolvedProblem{}, fmt.Errorf("solved problem not found: %w", err)
		}
		return domain.SolvedProblem{}, domain.NewError(domain.ErrKindTransport, "store.scanSolvedProblem", "scan solved_problems", err)
	}
	p.Status = domain.ItemStatus(status)
	var err error
	if p.Tags, err = unmarshalStringSlice(tagsRaw); err != nil {
		return domain.SolvedProblem{}, fmt.Errorf("unmarshal tags: %w", err)
	}
	if len(provRaw) > 0 {
		if err := json.Unmarshal(provRaw, &p.Provenance); err != nil {
			return domain.SolvedProblem{}, fmt.Errorf("unmarshal provenance: %w", err)
		}
	}
	return p, nil
}

func marshalStringSlice(items []string) ([]byte, error) {
	if items == nil {
		return []byte("[]"), nil
	}
	b, err := json.Marshal(items)
	if err != nil {
		return nil, fmt.Errorf("json marshal string slice: %w", err)
	}
	return b, nil
}

func unmarshalStringSlice(raw []byte) ([]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var out []string
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("json unmarshal string slice: %w", err)
	}
	return out, nil
}

var _ ports.PortfolioStore = (*PostgresStore)(nil)
