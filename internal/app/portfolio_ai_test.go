package app

import (
	"context"
	"strings"
	"testing"

	"github.com/pya-h/JobMate/internal/ai/provider"
	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/kb/miner"
)

type portfolioGenerateStub struct {
	requests  []provider.GenerateRequest
	responses []string
}

func (s *portfolioGenerateStub) Generate(_ context.Context, req provider.GenerateRequest) (provider.GenerateResponse, error) {
	s.requests = append(s.requests, req)
	response := s.responses[len(s.requests)-1]
	return provider.GenerateResponse{Text: response}, nil
}

func TestPortfolioAnalyzerUsesGroundedProjectAndProblemPrompts(t *testing.T) {
	const commitSHA = "abcdef0123456789"
	generator := &portfolioGenerateStub{responses: []string{
		`{"projects":[{"project_id":"pp-12345678","summary":"A queue service with bounded worker scheduling.","architecture_highlights":["Workers share a bounded queue."]}]}`,
		`{"problems":[{"project_ref":"alice/worker","commit_shas":["abcdef0123456789"],"title":"Prevent worker starvation","symptom":"Workers stopped while queued work remained.","root_cause":"The wakeup was lost during the wait transition.","solution_and_tradeoffs":"Synchronized the wakeup with the worker state change."}]}`,
	}}
	analyzer := portfolioAnalyzer{router: generator}

	projects, err := analyzer.FinalizeProjects(context.Background(), []miner.ProjectCandidate{{
		Project:    domain.ProudProject{ID: "pp-12345678", Title: "worker"},
		SourceETag: `"private-cache-token"`,
		Evidence:   "README excerpt: bounded worker queue and shutdown behavior",
	}})
	if err != nil {
		t.Fatalf("FinalizeProjects: %v", err)
	}
	if len(projects) != 1 || projects[0].ProjectID != "pp-12345678" {
		t.Fatalf("unexpected project analysis: %+v", projects)
	}
	if !strings.Contains(generator.requests[0].Prompt, "bounded worker queue") ||
		strings.Contains(generator.requests[0].Prompt, "private-cache-token") || generator.requests[0].Tier != domain.TierStandard {
		t.Fatalf("project request omitted evidence or used wrong tier: %+v", generator.requests[0])
	}

	problems, err := analyzer.FinalizeProblems(context.Background(), []miner.ProblemCandidate{{
		ProjectRef: "alice/worker",
		Commits: []miner.CommitEvidence{{
			SHA:            commitSHA,
			Message:        "fix: prevent worker starvation",
			SignalTags:     []string{"fix", "timeout"},
			MeasuredImpact: "reduced p99 wait time",
			Files:          []miner.ChangedFile{{Path: "internal/worker.go", Patch: "wake under lock"}},
		}},
	}})
	if err != nil {
		t.Fatalf("FinalizeProblems: %v", err)
	}
	if len(problems) != 1 || problems[0].CommitSHAs[0] != commitSHA {
		t.Fatalf("unexpected problem analysis: %+v", problems)
	}
	problemRequest := generator.requests[1]
	if problemRequest.Tier != domain.TierDeep || !strings.Contains(problemRequest.Prompt, "wake under lock") ||
		!strings.Contains(problemRequest.Prompt, "reduced p99 wait time") || !strings.Contains(problemRequest.Prompt, `"signal_tags":["fix","timeout"]`) ||
		!strings.Contains(problemRequest.System, "Group commits") {
		t.Fatalf("problem request omitted diff evidence or grouping instructions: %+v", problemRequest)
	}
}
