package addfact_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pya-h/JobMate/internal/ai/provider"
	"github.com/pya-h/JobMate/internal/kb"
	"github.com/pya-h/JobMate/internal/kb/addfact"
	"github.com/pya-h/JobMate/internal/testkit"
)

func TestMain(m *testing.M) {
	testkit.VerifyNoLeaks(m)
}

type stubClassifier struct {
	cat string
}

func (s stubClassifier) Generate(context.Context, provider.GenerateRequest) (provider.GenerateResponse, error) {
	return provider.GenerateResponse{Text: `{"category":"` + s.cat + `"}`}, nil
}

func TestClassifyAndApplyAllFiveRoutes(t *testing.T) {
	ctx := context.Background()
	kbDir := t.TempDir()

	cases := []struct {
		name     string
		input    string
		wantCat  addfact.Category
		wantFile string
		check    func(t *testing.T)
	}{
		{
			name:     "learned fact",
			input:    "I hold an AWS Solutions Architect certification obtained in 2025.",
			wantCat:  addfact.CategoryLearnedFact,
			wantFile: "learned-facts.md",
			check: func(t *testing.T) {
				b, err := os.ReadFile(filepath.Join(kbDir, "learned-facts.md"))
				if err != nil || !strings.Contains(string(b), "AWS Solutions Architect") {
					t.Fatalf("missing learned fact: err=%v body=%q", err, string(b))
				}
			},
		},
		{
			name:     "preference",
			input:    "I prefer fully remote backend roles with at least 4 hours CET overlap and no crypto.",
			wantCat:  addfact.CategoryPreference,
			wantFile: kb.PreferencesFile,
			check: func(t *testing.T) {
				b, err := os.ReadFile(filepath.Join(kbDir, kb.PreferencesFile))
				if err != nil || !strings.Contains(string(b), "fully remote backend") {
					t.Fatalf("missing preference: err=%v body=%q", err, string(b))
				}
			},
		},
		{
			name:     "answer bank",
			input:    "Q: What is your notice period? A: Two weeks from offer signing.",
			wantCat:  addfact.CategoryAnswerBank,
			wantFile: kb.AnswerBankFile,
			check: func(t *testing.T) {
				b, err := os.ReadFile(filepath.Join(kbDir, kb.AnswerBankFile))
				if err != nil || !strings.Contains(string(b), "Two weeks from offer signing.") {
					t.Fatalf("missing answer bank entry: err=%v body=%q", err, string(b))
				}
			},
		},
		{
			name:     "proud project",
			input:    "Built a distributed rate limiter in Go (https://github.com/example/limiter) that I am proud of.",
			wantCat:  addfact.CategoryProudProject,
			wantFile: kb.ProudProjectsFile,
			check: func(t *testing.T) {
				list, err := kb.ReadProudProjectsFile(kbDir)
				if err != nil || len(list) != 1 || list[0].RepoURL != "https://github.com/example/limiter" {
					t.Fatalf("unexpected proud projects: err=%v list=%+v", err, list)
				}
				if strings.Contains(list[0].Title, "https") {
					t.Fatalf("title must not split inside URL scheme: %q", list[0].Title)
				}
			},
		},
		{
			name:     "complex problem",
			input:    "Diagnosed and solved a production deadlock and race condition in the worker pool; fixed by removing nested locks.",
			wantCat:  addfact.CategoryComplexProblem,
			wantFile: kb.ComplexProblemsFile,
			check: func(t *testing.T) {
				list, err := kb.ReadSolvedProblemsFile(kbDir)
				if err != nil || len(list) != 1 || !strings.Contains(list[0].SolutionAndTradeoffs, "removing nested locks") {
					t.Fatalf("unexpected solved problems: err=%v list=%+v", err, list)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := addfact.Apply(ctx, kbDir, tc.input, true, testkit.FixedUTC, nil)
			if err != nil {
				t.Fatalf("Apply: %v", err)
			}
			if res.Category != tc.wantCat || res.TargetFile != tc.wantFile {
				t.Fatalf("got (%s, %s), want (%s, %s)", res.Category, res.TargetFile, tc.wantCat, tc.wantFile)
			}
			tc.check(t)
		})
	}

	// Verify T1 fallback runs only when rules are ambiguous.
	cat, _, usedAI := addfact.Classify(ctx, "Blue widget alpha bravo.", stubClassifier{cat: "preference"})
	if !usedAI || cat != addfact.CategoryPreference {
		t.Fatalf("expected AI fallback preference, got cat=%s usedAI=%v", cat, usedAI)
	}
}
