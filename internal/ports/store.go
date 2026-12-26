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

type Store interface {
	Ping(ctx context.Context) error
	Migrate(ctx context.Context) (int, error)
	EnsureUser(ctx context.Context, slug string) (UserRecord, error)
	FindUser(ctx context.Context, slug string) (UserRecord, bool, error)
	AcquireLock(ctx context.Context, userID int64, lockName, holderID string, ttl time.Duration) (LockLease, bool, error)
	ReleaseLock(ctx context.Context, userID int64, lockName, holderID string) error
	SchemaVersion(ctx context.Context) (int, error)
	Close()
}
