package ports

import (
	"context"

	"github.com/pya-h/JobMate/internal/domain"
)

type PortfolioStore interface {
	UpsertProudProject(ctx context.Context, userID int64, p domain.ProudProject, sourceETag string) error
	ListProudProjects(ctx context.Context, userID int64) ([]domain.ProudProject, error)
	GetProudProject(ctx context.Context, userID int64, id string) (domain.ProudProject, bool, error)
	DeleteProudProject(ctx context.Context, userID int64, id string) (bool, error)
	DeleteProudProjectsNotIn(ctx context.Context, userID int64, keepIDs []string) error

	UpsertSolvedProblem(ctx context.Context, userID int64, p domain.SolvedProblem) error
	ListSolvedProblems(ctx context.Context, userID int64) ([]domain.SolvedProblem, error)
	GetSolvedProblem(ctx context.Context, userID int64, id string) (domain.SolvedProblem, bool, error)
	DeleteSolvedProblem(ctx context.Context, userID int64, id string) (bool, error)
	DeleteSolvedProblemsNotIn(ctx context.Context, userID int64, keepIDs []string) error
}
