package council

import (
	"context"
	"fmt"
	"math/rand/v2"
	"strings"
	"sync"

	"github.com/pya-h/JobMate/internal/ai/provider"
	"github.com/pya-h/JobMate/internal/domain"
)

type Proposal struct {
	Provider string   `json:"provider"`
	Model    string   `json:"model"`
	Verdict  string   `json:"verdict"`
	Evidence []string `json:"evidence,omitempty"`
	Text     string   `json:"text"`
	Valid    bool     `json:"valid"`
	Error    string   `json:"error,omitempty"`
}

type Result struct {
	Proposals    []Proposal `json:"proposals"`
	FinalText    string     `json:"final_text"`
	FinalVerdict string     `json:"final_verdict,omitempty"`
	JudgeSkipped bool       `json:"judge_skipped"`
	JudgeModel   string     `json:"judge_model,omitempty"`
}

type Spec struct {
	Proposers []provider.Provider
	Judge     provider.Provider
	Verify    func(p *Proposal) bool
	Parse     func(raw string) (verdict string, evidence []string)
	Seed      uint64
}

// Run dispatches identical prompts concurrently to proposers, runs
// deterministic claim checks, early-exits when verdicts and evidence agree,
// and otherwise anonymizes/shuffles drafts before calling the Judge.
func Run(ctx context.Context, spec Spec, req provider.GenerateRequest) (Result, error) {
	if len(spec.Proposers) == 0 {
		return Result{}, domain.NewError(domain.ErrKindValidationFailed, "council.Run", "at least one proposer required", domain.ErrValidationFailed)
	}

	proposerReq := req
	proposerReq.OnStream = nil

	proposals := make([]Proposal, len(spec.Proposers))
	var wg sync.WaitGroup
	for i, p := range spec.Proposers {
		wg.Add(1)
		go func(idx int, prov provider.Provider) {
			defer wg.Done()
			resp, err := prov.Generate(ctx, proposerReq)
			if err != nil {
				proposals[idx] = Proposal{Provider: prov.Name(), Error: err.Error(), Valid: false}
				return
			}
			prop := Proposal{
				Provider: prov.Name(),
				Model:    resp.Model,
				Text:     resp.Text,
				Valid:    true,
			}
			if spec.Parse != nil {
				prop.Verdict, prop.Evidence = spec.Parse(resp.Text)
			}
			if spec.Verify != nil && !spec.Verify(&prop) {
				prop.Valid = false
			}
			proposals[idx] = prop
		}(i, p)
	}
	wg.Wait()

	if err := ctx.Err(); err != nil {
		return Result{Proposals: proposals}, fmt.Errorf("council canceled: %w", err)
	}

	valid := make([]Proposal, 0, len(proposals))
	for _, p := range proposals {
		if p.Valid {
			valid = append(valid, p)
		}
	}
	if len(valid) == 0 {
		return Result{Proposals: proposals}, domain.NewError(domain.ErrKindTransport, "council.Run", "all proposers failed or failed claim verification", domain.ErrTransport)
	}

	if agreed, verdict := unanimousWithOverlap(valid); agreed {
		return Result{
			Proposals:    proposals,
			FinalText:    valid[0].Text,
			FinalVerdict: verdict,
			JudgeSkipped: true,
		}, nil
	}

	if spec.Judge == nil {
		return Result{
			Proposals:    proposals,
			FinalText:    valid[0].Text,
			FinalVerdict: valid[0].Verdict,
			JudgeSkipped: true,
		}, nil
	}

	shuffled := make([]Proposal, len(valid))
	copy(shuffled, valid)
	rng := rand.New(rand.NewPCG(spec.Seed+1, spec.Seed^0xa5a5a5a5))
	rng.Shuffle(len(shuffled), func(i, j int) {
		shuffled[i], shuffled[j] = shuffled[j], shuffled[i]
	})

	var sb strings.Builder
	sb.WriteString("Synthesize the most accurate, grounded answer from these anonymized proposals.\n")
	sb.WriteString("Original question:\n")
	sb.WriteString(req.Prompt)
	sb.WriteString("\n\n")
	for i, p := range shuffled {
		label := fmt.Sprintf("Proposal %c", 'A'+rune(i))
		fmt.Fprintf(&sb, "--- %s ---\n%s\n\n", label, p.Text)
	}

	judgeResp, err := spec.Judge.Generate(ctx, provider.GenerateRequest{
		Tier:        domain.TierDeep,
		System:      req.System,
		Prompt:      sb.String(),
		JSONSchema:  req.JSONSchema,
		MaxTokens:   req.MaxTokens,
		Temperature: req.Temperature,
		OnStream:    req.OnStream,
	})
	if err != nil {
		return Result{Proposals: proposals}, fmt.Errorf("council judge failed: %w", err)
	}
	finalVerdict := ""
	if spec.Parse != nil {
		finalVerdict, _ = spec.Parse(judgeResp.Text)
	}
	return Result{
		Proposals:    proposals,
		FinalText:    judgeResp.Text,
		FinalVerdict: finalVerdict,
		JudgeSkipped: false,
		JudgeModel:   judgeResp.Model,
	}, nil
}

func unanimousWithOverlap(valid []Proposal) (bool, string) {
	if len(valid) < 2 {
		return false, ""
	}
	firstVerdict := strings.ToUpper(strings.TrimSpace(valid[0].Verdict))
	if firstVerdict == "" {
		return false, ""
	}
	evSet := make(map[string]bool, len(valid[0].Evidence))
	for _, ev := range valid[0].Evidence {
		norm := strings.ToLower(strings.TrimSpace(ev))
		if norm != "" {
			evSet[norm] = true
		}
	}
	// Require at least one non-empty shared citation before skipping the Judge.
	if len(evSet) == 0 {
		return false, ""
	}
	for _, p := range valid[1:] {
		if strings.ToUpper(strings.TrimSpace(p.Verdict)) != firstVerdict {
			return false, ""
		}
		overlap := false
		for _, ev := range p.Evidence {
			norm := strings.ToLower(strings.TrimSpace(ev))
			if norm != "" && evSet[norm] {
				overlap = true
				break
			}
		}
		if !overlap {
			return false, ""
		}
	}
	return true, firstVerdict
}
