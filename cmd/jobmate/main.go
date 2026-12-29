package main

import (
	"context"
	"fmt"
	"os"

	"github.com/pya-h/JobMate/internal/app"
	"github.com/pya-h/JobMate/internal/cli"
	"github.com/pya-h/JobMate/internal/compute"
	"github.com/pya-h/JobMate/internal/config"
	"github.com/pya-h/JobMate/internal/ports"
	"github.com/pya-h/JobMate/internal/store"
)

func main() {
	if err := config.LoadDotEnv(".env"); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}

	svc := app.NewService(app.Options{
		WorkspacesRoot: config.DefaultWorkspacesRoot,
		StoreFactory: func(ctx context.Context, databaseURL string, maxConns int32) (ports.Store, error) {
			return store.OpenPostgres(ctx, databaseURL, maxConns)
		},
		Seams: app.ComputeSeams{
			HTMLCleaner:    compute.NewHTMLCleaner(),
			LexiconMatcher: compute.DefaultLexiconBundle(),
			Deduplicator:   compute.NewDeduplicator(),
			Ranker:         compute.NewRanker(compute.NewSkillDAG()),
			KBChunkParser:  compute.NewKBChunkParser(),
		},
	})

	cmd := cli.NewRootCmd(svc, os.Stdout, os.Stderr)
	execErr := cmd.Execute()
	svc.Close()
	if execErr != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", execErr)
		os.Exit(1)
	}
}
