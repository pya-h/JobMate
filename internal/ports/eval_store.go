package ports

import (
	"context"

	"github.com/pya-h/JobMate/internal/domain"
)

// EvaluationStore persists deterministic triage/ranking results and cached
// company intelligence briefs (never silent on rejection reasons).
type EvaluationStore interface {
	UpsertEvaluation(ctx context.Context, userID int64, eval domain.EvaluationResult) error
	GetEvaluation(ctx context.Context, userID int64, jobID string) (domain.EvaluationResult, bool, error)
	ListEvaluations(ctx context.Context, userID int64, limit int) ([]domain.EvaluationResult, error)
	UpsertCompanyBrief(ctx context.Context, userID int64, brief domain.CompanyIntelBrief) error
	GetCompanyBrief(ctx context.Context, userID int64, companySlug string) (domain.CompanyIntelBrief, bool, error)
	FindJobByIDOrURL(ctx context.Context, userID int64, idOrURL string) (domain.NormalizedJob, bool, error)
}
