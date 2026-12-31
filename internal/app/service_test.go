package app_test

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/pya-h/JobMate/internal/app"
	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/ports"
	"github.com/pya-h/JobMate/internal/testkit"
)

func TestMain(m *testing.M) {
	testkit.VerifyNoLeaks(m)
}

type fakeStore struct {
	pingErr       error
	schemaVersion int
	users         map[string]ports.UserRecord
}

func (f *fakeStore) Ping(context.Context) error { return f.pingErr }
func (f *fakeStore) Migrate(context.Context) (int, error) {
	f.schemaVersion = 1
	return 1, nil
}
func (f *fakeStore) EnsureUser(_ context.Context, slug string) (ports.UserRecord, error) {
	if f.users == nil {
		f.users = make(map[string]ports.UserRecord)
	}
	rec := ports.UserRecord{ID: int64(len(f.users) + 1), Slug: slug, CreatedAt: testkit.FixedUTC}
	f.users[slug] = rec
	return rec, nil
}
func (f *fakeStore) FindUser(_ context.Context, slug string) (ports.UserRecord, bool, error) {
	rec, ok := f.users[slug]
	return rec, ok, nil
}
func (f *fakeStore) AcquireLock(_ context.Context, userID int64, name, holder string, ttl time.Duration) (ports.LockLease, bool, error) {
	return ports.LockLease{UserID: userID, LockName: name, HolderID: holder, AcquiredAt: testkit.FixedUTC, ExpiresAt: testkit.FixedUTC.Add(ttl)}, true, nil
}
func (f *fakeStore) ReleaseLock(context.Context, int64, string, string) error { return nil }
func (f *fakeStore) SchemaVersion(context.Context) (int, error)               { return f.schemaVersion, nil }
func (f *fakeStore) UpsertMemoryEntry(context.Context, int64, ports.MemoryEntry) error {
	return nil
}
func (f *fakeStore) SearchMemory(context.Context, int64, string, string, int) ([]ports.MemoryEntry, error) {
	return []ports.MemoryEntry{}, nil
}
func (f *fakeStore) DeleteMemoryBySourcePrefix(context.Context, int64, string, string) error {
	return nil
}
func (f *fakeStore) UpsertPendingQuestion(context.Context, int64, ports.PendingQuestion) error {
	return nil
}
func (f *fakeStore) ListPendingQuestions(context.Context, int64, bool) ([]ports.PendingQuestion, error) {
	return []ports.PendingQuestion{}, nil
}
func (f *fakeStore) AnswerPendingQuestion(context.Context, int64, string, string) (ports.PendingQuestion, bool, error) {
	return ports.PendingQuestion{}, false, nil
}
func (f *fakeStore) Close() {}

func TestStatusDistinguishesEmptyWorkspaceAndDBFailure(t *testing.T) {
	root := t.TempDir()
	ctx := context.Background()

	svcNoDB := app.NewService(app.Options{
		WorkspacesRoot:     root,
		Getenv:             func(string) string { return "" },
		DisableAIProviders: true,
		DisableWebSearch:   true,
	})
	defer svcNoDB.Close()
	stEmpty, err := svcNoDB.GetStatus(ctx, "default")
	if err != nil {
		t.Fatalf("GetStatus empty: %v", err)
	}
	if stEmpty.WorkspaceExists {
		t.Fatalf("expected WorkspaceExists=false before init")
	}
	if stEmpty.DBState != app.DBHealthUnconfigured {
		t.Fatalf("got DBState=%q, want unconfigured", stEmpty.DBState)
	}

	svcBadDB := app.NewService(app.Options{
		WorkspacesRoot:     root,
		Store:              &fakeStore{pingErr: domain.NewError(domain.ErrKindTransport, "ping", "refused", errors.New("connection refused"))},
		Getenv:             func(string) string { return "" },
		DisableAIProviders: true,
		DisableWebSearch:   true,
	})
	defer svcBadDB.Close()
	stBad, err := svcBadDB.GetStatus(ctx, "default")
	if err != nil {
		t.Fatalf("GetStatus bad DB: %v", err)
	}
	if stBad.WorkspaceExists {
		t.Fatalf("expected WorkspaceExists=false")
	}
	if stBad.DBState != app.DBHealthUnreachable {
		t.Fatalf("got DBState=%q, want unreachable", stBad.DBState)
	}

	goodStore := &fakeStore{}
	svcOK := app.NewService(app.Options{
		WorkspacesRoot:     root,
		Store:              goodStore,
		Getenv:             func(string) string { return "" },
		DisableAIProviders: true,
		DisableWebSearch:   true,
	})
	defer svcOK.Close()
	initRes, err := svcOK.InitWorkspace(ctx, "alice")
	if err != nil {
		t.Fatalf("InitWorkspace: %v", err)
	}
	if !initRes.ConfigCreated || !initRes.DBMigrated || initRes.SchemaVersion != 1 {
		t.Fatalf("unexpected initRes: %+v", initRes)
	}
	if _, err := os.Stat(initRes.ConfigFile); err != nil {
		t.Fatalf("starter config missing: %v", err)
	}

	stOK, err := svcOK.GetStatus(ctx, "alice")
	if err != nil {
		t.Fatalf("GetStatus ok: %v", err)
	}
	if !stOK.WorkspaceExists || !stOK.ConfigExists || stOK.DBState != app.DBHealthOK || !stOK.UserRegistered {
		t.Fatalf("unexpected stOK: %+v", stOK)
	}
}
