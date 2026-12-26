package cli_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pya-h/JobMate/internal/app"
	"github.com/pya-h/JobMate/internal/cli"
	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/testkit"
	"github.com/pya-h/JobMate/internal/workspace"
)

func TestMain(m *testing.M) {
	testkit.VerifyNoLeaks(m)
}

func TestCLIInitStatusAndCatalog(t *testing.T) {
	root := t.TempDir()
	svc := app.NewService(app.Options{
		WorkspacesRoot: root,
		Getenv:         func(string) string { return "" },
	})

	var out, errOut bytes.Buffer
	cmd := cli.NewRootCmd(svc, &out, &errOut)
	cat := svc.GetCommandCatalog()
	if len(cat.Commands) < 2 {
		t.Fatalf("expected catalog to export init and status, got %+v", cat.Commands)
	}

	cmd.SetArgs([]string{"--json", "--workspaces-root", root, "init"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("cli init failed: %v (stderr: %s)", err, errOut.String())
	}
	var initRes app.InitResult
	if err := json.Unmarshal(out.Bytes(), &initRes); err != nil {
		t.Fatalf("decode init json: %v (raw: %s)", err, out.String())
	}
	if !initRes.ConfigCreated {
		t.Fatalf("expected starter config created")
	}

	out.Reset()
	errOut.Reset()
	cmd2 := cli.NewRootCmd(svc, &out, &errOut)
	cmd2.SetArgs([]string{"--json", "--workspaces-root", root, "status"})
	if err := cmd2.Execute(); err != nil {
		t.Fatalf("cli status failed: %v", err)
	}
	var st app.StatusResult
	if err := json.Unmarshal(out.Bytes(), &st); err != nil {
		t.Fatalf("decode status json: %v (raw: %s)", err, out.String())
	}
	if !st.WorkspaceExists || !st.ConfigExists || st.DBState != app.DBHealthUnconfigured {
		t.Fatalf("unexpected status: %+v", st)
	}
}

func TestCLIDigestPrintsRejectionsAndFlags(t *testing.T) {
	root := t.TempDir()
	ws, err := workspace.Resolve(root, "default")
	if err != nil {
		t.Fatal(err)
	}
	if err := ws.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	jobsRaw, err := json.Marshal([]domain.NormalizedJob{
		{CanonicalID: "j1", Title: "Go Eng", Company: "Alpha", ApplyURL: "https://example.test/1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws.StateDir, "jobs.json"), jobsRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	evalsRaw, err := json.Marshal([]domain.EvaluationResult{
		{JobID: "j1", Track: domain.TrackPrimary, HardFilterPassed: true, EligibilityStatus: domain.EligibilityEligible, ScoreTotal: 80, AgencyFlag: true, ScamFlags: []string{"upfront_fee"}},
		{JobID: "j2", Track: domain.TrackRejected, HardFilterPassed: false, EligibilityStatus: domain.EligibilityIneligible, Disqualifiers: []string{"disqualifier:us_citizens_only"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws.StateDir, "evaluations.json"), evalsRaw, 0o600); err != nil {
		t.Fatal(err)
	}

	svc := app.NewService(app.Options{WorkspacesRoot: root, Getenv: func(string) string { return "" }})
	var out, errOut bytes.Buffer
	cmd := cli.NewRootCmd(svc, &out, &errOut)
	cmd.SetArgs([]string{"--workspaces-root", root, "digest"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("digest failed: %v", err)
	}
	txt := out.String()
	for _, want := range []string{"[SCAM,AGENCY]", "Flags: scam=1 agency=1", "Rejected Summary:", "disqualifier:us_citizens_only"} {
		if !strings.Contains(txt, want) {
			t.Fatalf("expected %q in digest output:\n%s", want, txt)
		}
	}
}
