package ports

import (
	"context"

	"github.com/pya-h/JobMate/internal/domain"
)

type JobApplicationStore interface {
	UpsertJob(ctx context.Context, userID int64, job domain.NormalizedJob) error
	GetJob(ctx context.Context, userID int64, canonicalID string) (domain.NormalizedJob, bool, error)
	UpsertApplication(ctx context.Context, userID int64, rec domain.ApplicationRecord) error
	GetApplicationBySlug(ctx context.Context, userID int64, slug string) (domain.ApplicationRecord, bool, error)
	ListApplications(ctx context.Context, userID int64, state domain.ApplicationState) ([]domain.ApplicationRecord, error)
}
