package ports

import (
	"context"
	"time"
)

type LearnedAITell struct {
	ID          string    `json:"id"`
	Pattern     string    `json:"pattern"`
	Kind        string    `json:"kind"`
	SourceModel string    `json:"source_model,omitempty"`
	HitCount    int       `json:"hit_count"`
	Active      bool      `json:"active"`
	UpdatedAt   time.Time `json:"updated_at"`
}

type HumanizerEvent struct {
	ID         string    `json:"id"`
	DocKind    string    `json:"doc_kind"`
	Model      string    `json:"model,omitempty"`
	BeforeText string    `json:"before_text"`
	AfterText  string    `json:"after_text"`
	RulesHit   []string  `json:"rules_hit,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
}

type RuleCount struct {
	Rule  string
	Count int
}

type HumanizerStore interface {
	UpsertLearnedAITell(ctx context.Context, userID int64, tell LearnedAITell) error
	ListActiveLearnedAITells(ctx context.Context, userID int64) ([]LearnedAITell, error)
	InsertHumanizerEvent(ctx context.Context, userID int64, ev HumanizerEvent) error
	TopRulesByModel(ctx context.Context, userID int64, model string, limit int) ([]RuleCount, error)
}
