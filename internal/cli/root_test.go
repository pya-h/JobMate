package cli_test

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/pya-h/JobMate/internal/app"
	"github.com/pya-h/JobMate/internal/cli"
	"github.com/pya-h/JobMate/internal/testkit"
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
