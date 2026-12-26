package store

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/pya-h/JobMate/internal/testkit"
)

func TestMain(m *testing.M) {
	testkit.VerifyNoLeaks(m)
}

func TestLoadMigrationsParsesAndOrders(t *testing.T) {
	migs, err := loadMigrations()
	if err != nil {
		t.Fatalf("loadMigrations: %v", err)
	}
	if len(migs) == 0 {
		t.Fatalf("expected at least one embedded migration")
	}
	if migs[0].version != 1 {
		t.Fatalf("first migration version = %d, want 1", migs[0].version)
	}
}

func TestPostgresLifecycleAndLocks(t *testing.T) {
	dsn := os.Getenv("JOBMATE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("JOBMATE_TEST_DATABASE_URL not set; skipping live Postgres integration test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	st, err := OpenPostgres(ctx, dsn, 4)
	if err != nil {
		t.Fatalf("OpenPostgres: %v", err)
	}
	defer st.Close()

	ver, err := st.Migrate(ctx)
	if err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if ver < 1 {
		t.Fatalf("got schema version %d, want >= 1", ver)
	}

	// Idempotent second run.
	ver2, err := st.Migrate(ctx)
	if err != nil {
		t.Fatalf("Migrate idempotent: %v", err)
	}
	if ver2 != ver {
		t.Fatalf("idempotent version = %d, want %d", ver2, ver)
	}

	_, found, err := st.FindUser(ctx, "nonexistent-user-xyz")
	if err != nil {
		t.Fatalf("FindUser missing err: %v", err)
	}
	if found {
		t.Fatalf("expected nonexistent user not to be found")
	}

	user, err := st.EnsureUser(ctx, "smoke-test-user")
	if err != nil {
		t.Fatalf("EnsureUser: %v", err)
	}

	_, ok, err := st.AcquireLock(ctx, user.ID, "pipeline", "holder-a", 30*time.Second)
	if err != nil || !ok {
		t.Fatalf("AcquireLock holder-a: ok=%v err=%v", ok, err)
	}
	_, ok, err = st.AcquireLock(ctx, user.ID, "pipeline", "holder-b", 30*time.Second)
	if err != nil || ok {
		t.Fatalf("AcquireLock holder-b should be blocked: ok=%v err=%v", ok, err)
	}
	if err := st.ReleaseLock(ctx, user.ID, "pipeline", "holder-b"); err != nil {
		t.Fatalf("ReleaseLock holder-b: %v", err)
	}
	_, ok, err = st.AcquireLock(ctx, user.ID, "pipeline", "holder-b", 30*time.Second)
	if err != nil || ok {
		t.Fatalf("holder-b must not steal holder-a lock: ok=%v err=%v", ok, err)
	}
	if err := st.ReleaseLock(ctx, user.ID, "pipeline", "holder-a"); err != nil {
		t.Fatalf("ReleaseLock holder-a: %v", err)
	}
	_, ok, err = st.AcquireLock(ctx, user.ID, "pipeline", "holder-b", 30*time.Second)
	if err != nil || !ok {
		t.Fatalf("AcquireLock holder-b after release: ok=%v err=%v", ok, err)
	}
	if err := st.ReleaseLock(ctx, user.ID, "pipeline", "holder-b"); err != nil {
		t.Fatalf("ReleaseLock cleanup: %v", err)
	}
}
