package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/ports"
)

func (s *PostgresStore) UpsertFormTemplate(ctx context.Context, userID int64, tpl ports.FormTemplate) error {
	if tpl.TemplateJSON == nil {
		tpl.TemplateJSON = map[string]any{}
	}
	raw, err := json.Marshal(tpl.TemplateJSON)
	if err != nil {
		return fmt.Errorf("marshal form template: %w", err)
	}
	updated := tpl.UpdatedAt
	if updated.IsZero() {
		updated = time.Now().UTC()
	}
	_, err = s.pool.Exec(ctx, `
		INSERT INTO form_templates (vendor_key, user_id, template_json, updated_at)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (user_id, vendor_key) DO UPDATE SET
			template_json = EXCLUDED.template_json,
			updated_at = EXCLUDED.updated_at
	`, tpl.VendorKey, userID, raw, updated)
	if err != nil {
		return domain.NewError(domain.ErrKindTransport, "store.UpsertFormTemplate", "upsert form template", err)
	}
	return nil
}

func (s *PostgresStore) GetFormTemplate(ctx context.Context, userID int64, vendorKey string) (ports.FormTemplate, bool, error) {
	var tpl ports.FormTemplate
	var raw []byte
	err := s.pool.QueryRow(ctx, `
		SELECT vendor_key, template_json, updated_at
		FROM form_templates
		WHERE user_id = $1 AND vendor_key = $2
	`, userID, vendorKey).Scan(&tpl.VendorKey, &raw, &tpl.UpdatedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ports.FormTemplate{}, false, nil
		}
		return ports.FormTemplate{}, false, domain.NewError(domain.ErrKindTransport, "store.GetFormTemplate", "query form template", err)
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &tpl.TemplateJSON); err != nil {
			return ports.FormTemplate{}, false, fmt.Errorf("unmarshal form template: %w", err)
		}
	}
	return tpl, true, nil
}

var _ ports.FormStore = (*PostgresStore)(nil)
