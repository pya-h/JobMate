package ports

import (
	"context"
	"time"
)

// FormTemplate caches ATS vendor field structures and selector hints across jobs.
type FormTemplate struct {
	VendorKey    string         `json:"vendor_key"`
	TemplateJSON map[string]any `json:"template_json"`
	UpdatedAt    time.Time      `json:"updated_at"`
}

// FormStore persists cached ATS vendor form templates in PostgreSQL.
type FormStore interface {
	UpsertFormTemplate(ctx context.Context, userID int64, tpl FormTemplate) error
	GetFormTemplate(ctx context.Context, userID int64, vendorKey string) (FormTemplate, bool, error)
}
