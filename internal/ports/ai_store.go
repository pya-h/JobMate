package ports

import (
	"context"
	"time"
)

type PromptCacheEntry struct {
	PromptHash string
	Provider   string
	Model      string
	Response   string
	TokensIn   int
	TokensOut  int
	ExpiresAt  *time.Time
}

type AICallRecord struct {
	ID         string
	RunID      string
	PromptHash string
	Tier       string
	Provider   string
	Model      string
	IsLocal    bool
	TokensIn   int
	TokensOut  int
	LatencyMs  int
	Outcome    string
	ErrorKind  string
	CreatedAt  time.Time
}

type QuotaLedgerEntry struct {
	Provider       string
	Model          string
	RPDUsedToday   int
	RPDLimit       int
	TokensUsedDay  int64
	RPMRemaining   *int
	CooldownUntil  *time.Time
	DisabledReason string
	ResetAt        *time.Time
}

type AICallSummary struct {
	Calls       int
	CloudTokens int64
	LocalTokens int64
}

type AIStore interface {
	PromptCacheGet(ctx context.Context, userID int64, promptHash string) (PromptCacheEntry, bool, error)
	PromptCachePut(ctx context.Context, userID int64, entry PromptCacheEntry) error
	RecordAICall(ctx context.Context, userID int64, rec AICallRecord) error
	SummarizeAICallsSince(ctx context.Context, userID int64, since time.Time) (AICallSummary, error)
	UpsertQuotaLedger(ctx context.Context, userID int64, entry QuotaLedgerEntry) error
	ListQuotaLedger(ctx context.Context, userID int64) ([]QuotaLedgerEntry, error)
}
