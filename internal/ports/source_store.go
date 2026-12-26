package ports

import (
	"context"
	"encoding/json"
	"time"

	"github.com/pya-h/JobMate/internal/domain"
)

// SourceRecord maps to the sources PostgreSQL table.
type SourceRecord struct {
	ID               string          `json:"id"`
	Name             string          `json:"name"`
	Origin           string          `json:"origin"`
	DiscoveredVia    string          `json:"discovered_via,omitempty"`
	Adapter          string          `json:"adapter"`
	EndpointURL      string          `json:"endpoint_url"`
	SelectorCache    json.RawMessage `json:"selector_cache,omitempty"`
	RefreshIntervalS int             `json:"refresh_interval_s"`
	ETag             string          `json:"etag,omitempty"`
	LastModified     string          `json:"last_modified,omitempty"`
	LastPolledAt     *time.Time      `json:"last_polled_at,omitempty"`
	HealthScore      float64         `json:"health_score"`
	FailureCount     int             `json:"failure_count"`
	Status           string          `json:"status"`
	CreatedAt        time.Time       `json:"created_at"`
	UpdatedAt        time.Time       `json:"updated_at"`
}

// RegistryPackRecord maps to the registry_packs PostgreSQL table.
type RegistryPackRecord struct {
	PackID    string    `json:"pack_id"`
	Version   string    `json:"version"`
	Checksum  string    `json:"checksum"`
	SourceURL string    `json:"source_url,omitempty"`
	AppliedAt time.Time `json:"applied_at"`
}

// SourceStore persists discovery sources, LSH candidate lookups, and applied
// data-only registry packs.
type SourceStore interface {
	UpsertSource(ctx context.Context, userID int64, src SourceRecord) error
	GetSource(ctx context.Context, userID int64, id string) (SourceRecord, bool, error)
	ListSources(ctx context.Context, userID int64, status string) ([]SourceRecord, error)
	DeleteSource(ctx context.Context, userID int64, id string) error
	ListJobsBySimHashBands(ctx context.Context, userID int64, bands [4]uint16, companySlug string) ([]domain.NormalizedJob, error)
	ListJobs(ctx context.Context, userID int64, limit int) ([]domain.NormalizedJob, error)
	UpsertRegistryPack(ctx context.Context, userID int64, pack RegistryPackRecord) error
	ListRegistryPacks(ctx context.Context, userID int64) ([]RegistryPackRecord, error)
}
