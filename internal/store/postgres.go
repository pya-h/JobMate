package store

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/ports"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

type PostgresStore struct {
	pool *pgxpool.Pool
}

func OpenPostgres(ctx context.Context, databaseURL string, maxConns int32) (*PostgresStore, error) {
	if strings.TrimSpace(databaseURL) == "" {
		return nil, domain.NewError(domain.ErrKindValidationFailed, "store.OpenPostgres", "empty database URL", domain.ErrValidationFailed)
	}
	cfg, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		// Never include the raw DSN in the error string because it may contain a password.
		return nil, domain.NewError(domain.ErrKindValidationFailed, "store.OpenPostgres", "invalid PostgreSQL connection URL", domain.ErrValidationFailed)
	}
	if maxConns > 0 {
		cfg.MaxConns = maxConns
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, domain.NewError(domain.ErrKindTransport, "store.OpenPostgres", "create pool failed", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, domain.NewError(domain.ErrKindTransport, "store.OpenPostgres", "database ping failed", err)
	}
	return &PostgresStore{pool: pool}, nil
}

func (s *PostgresStore) Close() {
	if s != nil && s.pool != nil {
		s.pool.Close()
	}
}

func (s *PostgresStore) Ping(ctx context.Context) error {
	if err := s.pool.Ping(ctx); err != nil {
		return domain.NewError(domain.ErrKindTransport, "store.Ping", "database unreachable", err)
	}
	return nil
}

type migration struct {
	version int
	name    string
	sql     string
}

func loadMigrations() ([]migration, error) {
	entries, err := fs.ReadDir(migrationsFS, "migrations")
	if err != nil {
		return nil, fmt.Errorf("read embedded migrations: %w", err)
	}
	out := make([]migration, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".sql") {
			continue
		}
		prefix, _, ok := strings.Cut(entry.Name(), "_")
		if !ok {
			return nil, fmt.Errorf("invalid migration filename %q: expected NNNN_name.sql", entry.Name())
		}
		ver, err := strconv.Atoi(prefix)
		if err != nil || ver <= 0 {
			return nil, fmt.Errorf("invalid migration version in %q", entry.Name())
		}
		body, err := migrationsFS.ReadFile("migrations/" + entry.Name())
		if err != nil {
			return nil, fmt.Errorf("read migration %s: %w", entry.Name(), err)
		}
		out = append(out, migration{
			version: ver,
			name:    entry.Name(),
			sql:     string(body),
		})
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].version < out[j].version
	})
	for i := 1; i < len(out); i++ {
		if out[i].version == out[i-1].version {
			return nil, fmt.Errorf("duplicate migration version %d (%s, %s)", out[i].version, out[i-1].name, out[i].name)
		}
	}
	return out, nil
}

func (s *PostgresStore) Migrate(ctx context.Context) (ver int, retErr error) {
	migs, err := loadMigrations()
	if err != nil {
		return 0, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, domain.NewError(domain.ErrKindTransport, "store.Migrate", "begin transaction", err)
	}
	defer func() {
		if rbErr := tx.Rollback(ctx); rbErr != nil && !errors.Is(rbErr, pgx.ErrTxClosed) && retErr == nil {
			retErr = domain.NewError(domain.ErrKindTransport, "store.Migrate", "rollback transaction", rbErr)
		}
	}()

	// Advisory lock prevents concurrent CLI and server startups from racing migrations.
	const migrationAdvisoryKey int64 = 7420_0001
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", migrationAdvisoryKey); err != nil {
		return 0, domain.NewError(domain.ErrKindTransport, "store.Migrate", "acquire migration lock", err)
	}
	if _, err := tx.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS schema_migrations (
			version    INTEGER PRIMARY KEY,
			name       TEXT NOT NULL,
			applied_at TIMESTAMPTZ NOT NULL DEFAULT now()
		)
	`); err != nil {
		return 0, domain.NewError(domain.ErrKindTransport, "store.Migrate", "ensure schema_migrations", err)
	}

	var current int
	if err := tx.QueryRow(ctx, "SELECT COALESCE(MAX(version), 0) FROM schema_migrations").Scan(&current); err != nil {
		return 0, domain.NewError(domain.ErrKindTransport, "store.Migrate", "read current version", err)
	}
	for _, mig := range migs {
		if mig.version <= current {
			continue
		}
		if _, err := tx.Exec(ctx, mig.sql); err != nil {
			return 0, domain.NewError(domain.ErrKindTransport, "store.Migrate", fmt.Sprintf("apply %s", mig.name), err)
		}
		if _, err := tx.Exec(ctx, "INSERT INTO schema_migrations (version, name) VALUES ($1, $2)", mig.version, mig.name); err != nil {
			return 0, domain.NewError(domain.ErrKindTransport, "store.Migrate", fmt.Sprintf("record %s", mig.name), err)
		}
		current = mig.version
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, domain.NewError(domain.ErrKindTransport, "store.Migrate", "commit migrations", err)
	}
	return current, nil
}

func (s *PostgresStore) SchemaVersion(ctx context.Context) (int, error) {
	var exists bool
	if err := s.pool.QueryRow(ctx, "SELECT to_regclass('public.schema_migrations') IS NOT NULL").Scan(&exists); err != nil {
		return 0, domain.NewError(domain.ErrKindTransport, "store.SchemaVersion", "check schema_migrations", err)
	}
	if !exists {
		return 0, nil
	}
	var current int
	if err := s.pool.QueryRow(ctx, "SELECT COALESCE(MAX(version), 0) FROM schema_migrations").Scan(&current); err != nil {
		return 0, domain.NewError(domain.ErrKindTransport, "store.SchemaVersion", "read schema version", err)
	}
	return current, nil
}

func (s *PostgresStore) EnsureUser(ctx context.Context, slug string) (ports.UserRecord, error) {
	var rec ports.UserRecord
	err := s.pool.QueryRow(ctx, `
		INSERT INTO users (slug) VALUES ($1)
		ON CONFLICT (slug) DO UPDATE SET slug = EXCLUDED.slug
		RETURNING id, slug, created_at
	`, slug).Scan(&rec.ID, &rec.Slug, &rec.CreatedAt)
	if err != nil {
		return ports.UserRecord{}, domain.NewError(domain.ErrKindTransport, "store.EnsureUser", "upsert user", err)
	}
	return rec, nil
}

func (s *PostgresStore) FindUser(ctx context.Context, slug string) (ports.UserRecord, bool, error) {
	var rec ports.UserRecord
	err := s.pool.QueryRow(ctx, `
		SELECT id, slug, created_at FROM users WHERE slug = $1
	`, slug).Scan(&rec.ID, &rec.Slug, &rec.CreatedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ports.UserRecord{}, false, nil
		}
		return ports.UserRecord{}, false, domain.NewError(domain.ErrKindTransport, "store.FindUser", "query user", err)
	}
	return rec, true, nil
}

func (s *PostgresStore) AcquireLock(ctx context.Context, userID int64, lockName, holderID string, ttl time.Duration) (ports.LockLease, bool, error) {
	if ttl <= 0 {
		return ports.LockLease{}, false, domain.NewError(domain.ErrKindValidationFailed, "store.AcquireLock", "ttl must be positive", domain.ErrValidationFailed)
	}
	var lease ports.LockLease
	ttlMicros := ttl.Microseconds()
	if ttlMicros <= 0 {
		ttlMicros = 1
	}
	err := s.pool.QueryRow(ctx, `
		INSERT INTO workspace_locks (user_id, lock_name, holder_id, acquired_at, expires_at)
		VALUES ($1, $2, $3, now(), now() + ($4::bigint * interval '1 microsecond'))
		ON CONFLICT (user_id, lock_name) DO UPDATE
			SET holder_id = EXCLUDED.holder_id,
			    acquired_at = now(),
			    expires_at = EXCLUDED.expires_at
			WHERE workspace_locks.expires_at <= now()
			   OR workspace_locks.holder_id = EXCLUDED.holder_id
		RETURNING user_id, lock_name, holder_id, acquired_at, expires_at
	`, userID, lockName, holderID, ttlMicros).Scan(
		&lease.UserID, &lease.LockName, &lease.HolderID, &lease.AcquiredAt, &lease.ExpiresAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ports.LockLease{}, false, nil
		}
		return ports.LockLease{}, false, domain.NewError(domain.ErrKindTransport, "store.AcquireLock", "acquire lease", err)
	}
	return lease, true, nil
}

func (s *PostgresStore) ReleaseLock(ctx context.Context, userID int64, lockName, holderID string) error {
	_, err := s.pool.Exec(ctx, `
		DELETE FROM workspace_locks
		WHERE user_id = $1 AND lock_name = $2 AND holder_id = $3
	`, userID, lockName, holderID)
	if err != nil {
		return domain.NewError(domain.ErrKindTransport, "store.ReleaseLock", "release lease", err)
	}
	return nil
}

var _ ports.Store = (*PostgresStore)(nil)
