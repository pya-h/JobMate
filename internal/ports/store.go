package ports

import (
	"context"
	"time"
)

type UserRecord struct {
	ID        int64
	Slug      string
	CreatedAt time.Time
}

type LockLease struct {
	UserID     int64
	LockName   string
	HolderID   string
	AcquiredAt time.Time
	ExpiresAt  time.Time
}

type MemoryEntry struct {
	ID         string    `json:"id"`
	Kind       string    `json:"kind"`
	Title      string    `json:"title"`
	Body       string    `json:"body"`
	Tags       []string  `json:"tags,omitempty"`
	SourceRef  string    `json:"source_ref,omitempty"`
	Confidence float64   `json:"confidence"`
	UpdatedAt  time.Time `json:"updated_at"`
}

type PendingQuestion struct {
	ID          string     `json:"id"`
	QuestionKey string     `json:"question_key,omitempty"`
	Question    string     `json:"question"`
	Context     string     `json:"context,omitempty"`
	JobID       string     `json:"job_id,omitempty"`
	Options     []string   `json:"options,omitempty"`
	Answer      string     `json:"answer,omitempty"`
	Status      string     `json:"status"`
	PersistToKB bool       `json:"persist_to_kb"`
	CreatedAt   time.Time  `json:"created_at"`
	AnsweredAt  *time.Time `json:"answered_at,omitempty"`
}

type Store interface {
	Ping(ctx context.Context) error
	Migrate(ctx context.Context) (int, error)
	EnsureUser(ctx context.Context, slug string) (UserRecord, error)
	FindUser(ctx context.Context, slug string) (UserRecord, bool, error)
	AcquireLock(ctx context.Context, userID int64, lockName, holderID string, ttl time.Duration) (LockLease, bool, error)
	ReleaseLock(ctx context.Context, userID int64, lockName, holderID string) error
	SchemaVersion(ctx context.Context) (int, error)
	UpsertMemoryEntry(ctx context.Context, userID int64, entry MemoryEntry) error
	SearchMemory(ctx context.Context, userID int64, kind, query string, limit int) ([]MemoryEntry, error)
	DeleteMemoryBySourcePrefix(ctx context.Context, userID int64, kind, prefix string) error
	UpsertPendingQuestion(ctx context.Context, userID int64, q PendingQuestion) error
	ListPendingQuestions(ctx context.Context, userID int64, onlyOpen bool) ([]PendingQuestion, error)
	AnswerPendingQuestion(ctx context.Context, userID int64, id, answer string) (PendingQuestion, bool, error)
	Close()
}
