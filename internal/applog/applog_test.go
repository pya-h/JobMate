package applog

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
)

func TestParseLevelAndEnv(t *testing.T) {
	if got := ParseLevel(""); got != LevelInfo {
		t.Fatalf("empty level = %v, want info", got)
	}
	if got := ParseLevel("DEBUG"); got != LevelDebug {
		t.Fatalf("DEBUG = %v, want debug", got)
	}
	if got := ParseLevel("warning"); got != LevelWarn {
		t.Fatalf("warning = %v, want warn", got)
	}
	if got := ParseLevel("error"); got != LevelError {
		t.Fatalf("error = %v, want error", got)
	}
	if got := ParseLevel("nonsense"); got != LevelInfo {
		t.Fatalf("nonsense = %v, want info", got)
	}
	env := func(k string) string {
		if k == EnvLogLevel {
			return "debug"
		}
		return ""
	}
	if got := LevelFromEnv(env); got != LevelDebug {
		t.Fatalf("LevelFromEnv = %v, want debug", got)
	}
}

func TestRunLifecycleFilteringAndConcurrency(t *testing.T) {
	dir := t.TempDir()
	r, err := StartRun(dir, "alice", "discover", "Discovery run", LevelInfo)
	if err != nil {
		t.Fatalf("StartRun: %v", err)
	}
	ctx := WithRun(context.Background(), r)
	if FromContext(ctx) != r {
		t.Fatal("FromContext did not return attached run")
	}
	// Absent context returns safe no-op.
	FromContext(context.Background()).Info("noop", "safe", nil)

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			FromContext(ctx).Debug("poll", fmt.Sprintf("debug %d", idx), nil)
			FromContext(ctx).Info("poll", fmt.Sprintf("source-%d ok", idx), map[string]any{"idx": idx})
		}(i)
	}
	wg.Wait()
	r.Warn("poll", "slow host", map[string]any{"host": "example.com"})
	r.Error("poll", "source failed", errors.New("http 500"), nil)
	r.Finish(nil, "8 polled, 1 warn, 1 err")

	cats, err := ListCategories(dir)
	if err != nil {
		t.Fatalf("ListCategories: %v", err)
	}
	foundCat := false
	for _, c := range cats {
		if c.Category == "discover" {
			foundCat = true
			if c.RunCount != 1 || c.RecentErrors != 1 || c.RecentWarnings != 1 {
				t.Fatalf("unexpected category summary: %+v", c)
			}
		}
	}
	if !foundCat {
		t.Fatal("missing discover category")
	}

	runs, err := ListRuns(dir, "discover", "", 10)
	if err != nil {
		t.Fatalf("ListRuns: %v", err)
	}
	if len(runs) != 1 || runs[0].Status != "completed_with_warnings" {
		t.Fatalf("unexpected runs: %+v", runs)
	}
	if runs[0].DebugCount != 8 || runs[0].InfoCount != 8 {
		t.Fatalf("expected 8 debug and 8 info counts, got %+v", runs[0])
	}

	detail, err := ReadRun(dir, r.RunID(), "info", "", "", 100)
	if err != nil {
		t.Fatalf("ReadRun: %v", err)
	}
	// Debug entries were filtered out at write time because minLevel was info.
	if detail.TotalEntries != 10 {
		t.Fatalf("TotalEntries = %d, want 10 (8 info + 1 warn + 1 err)", detail.TotalEntries)
	}

	warnOnly, err := ReadRun(dir, r.RunID(), "warn", "poll", "slow", 100)
	if err != nil {
		t.Fatalf("ReadRun warn filter: %v", err)
	}
	if len(warnOnly.Entries) != 1 || warnOnly.Entries[0].Level != "warn" {
		t.Fatalf("unexpected filtered entries: %+v", warnOnly.Entries)
	}

	if _, err := ReadRun(dir, "../escape", "", "", "", 10); err == nil {
		t.Fatal("expected invalid run id error")
	}
	if _, err := ReadRun(dir, "missing-run", "", "", "", 10); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected ErrNotExist, got %v", err)
	}
}

func TestIndexRetentionPruning(t *testing.T) {
	dir := t.TempDir()
	for i := 0; i < maxRunsPerCat+5; i++ {
		r, err := StartRun(dir, "default", "evaluate", fmt.Sprintf("eval %d", i), LevelInfo)
		if err != nil {
			t.Fatalf("StartRun %d: %v", i, err)
		}
		r.Info("eval", "done", nil)
		r.Finish(nil, "ok")
	}
	runs, err := ListRuns(dir, "evaluate", "", 200)
	if err != nil {
		t.Fatalf("ListRuns: %v", err)
	}
	if len(runs) != maxRunsPerCat {
		t.Fatalf("got %d retained runs, want %d", len(runs), maxRunsPerCat)
	}
}
