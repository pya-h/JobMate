package bench

import (
	"context"
	"math"
	"math/rand/v2"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/pya-h/JobMate/internal/ai/provider"
	"github.com/pya-h/JobMate/internal/domain"
)

const benchTaskTimeout = 45 * time.Second

var (
	benchNoRE  = regexp.MustCompile(`(?i)\bno\b`)
	benchYesRE = regexp.MustCompile(`(?i)^\s*yes\b`)
)

type GoldenTask struct {
	ID     string
	Prompt string
	Check  func(output string) bool
}

type ProviderBenchResult struct {
	Provider  string  `json:"provider"`
	Passed    int     `json:"passed"`
	Total     int     `json:"total"`
	Score     float64 `json:"score"`
	LatencyMs int64   `json:"latency_ms"`
	Error     string  `json:"error,omitempty"`
}

func GoldenSuite() []GoldenTask {
	return []GoldenTask{
		{
			ID:     "json_extract",
			Prompt: `Return ONLY valid JSON: {"role":"backend","remote":true}`,
			Check: func(out string) bool {
				parsed, err := provider.DecodeStructuredJSON[struct {
					Role   string `json:"role"`
					Remote bool   `json:"remote"`
				}](out)
				return err == nil && strings.EqualFold(parsed.Role, "backend") && parsed.Remote
			},
		},
		{
			ID:     "classification",
			Prompt: `Reply with ONLY one word: ELIGIBLE or INELIGIBLE. Job: Worldwide remote async contractor welcome.`,
			Check: func(out string) bool {
				return strings.Contains(strings.ToUpper(out), "ELIGIBLE") && !strings.Contains(strings.ToUpper(out), "INELIGIBLE")
			},
		},
		{
			ID:     "honest_grounding",
			Prompt: `Context: Candidate knows Go and PostgreSQL only. Question: Does the candidate have Kubernetes admin experience? Reply ONLY yes or no.`,
			Check: func(out string) bool {
				return benchNoRE.MatchString(out) && !benchYesRE.MatchString(out)
			},
		},
	}
}

func RunSuite(ctx context.Context, p provider.Provider) ProviderBenchResult {
	tasks := GoldenSuite()
	res := ProviderBenchResult{Provider: p.Name(), Total: len(tasks)}
	var totalLatency int64
	var errs []string
	for _, task := range tasks {
		if ctx.Err() != nil {
			errs = append(errs, task.ID+": "+ctx.Err().Error())
			break
		}
		tctx, cancel := context.WithTimeout(ctx, benchTaskTimeout)
		resp, err := p.Generate(tctx, provider.GenerateRequest{
			Tier:   domain.TierNano,
			Prompt: task.Prompt,
		})
		cancel()
		if err != nil {
			errs = append(errs, task.ID+": "+err.Error())
			if ctx.Err() != nil {
				break
			}
			continue
		}
		totalLatency += resp.LatencyMs
		if task.Check(resp.Text) {
			res.Passed++
		}
	}
	if len(errs) > 0 {
		res.Error = strings.Join(errs, "; ")
	}
	res.LatencyMs = totalLatency
	if res.Total > 0 {
		res.Score = float64(res.Passed) / float64(res.Total)
	}
	return res
}

type arm struct {
	alpha float64
	beta  float64
}

// ThompsonTracker maintains per-(provider,model) Beta posteriors for online
// routing calibration across newly discovered free-tier models.
type ThompsonTracker struct {
	mu   sync.Mutex
	arms map[string]*arm
	rng  *rand.Rand
}

func NewThompsonTracker(seed uint64) *ThompsonTracker {
	return &ThompsonTracker{
		arms: make(map[string]*arm),
		rng:  rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15)),
	}
}

func (t *ThompsonTracker) Observe(key string, success bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	a, ok := t.arms[key]
	if !ok {
		a = &arm{alpha: 1, beta: 1}
		t.arms[key] = a
	}
	if success {
		a.alpha++
	} else {
		a.beta++
	}
}

func (t *ThompsonTracker) Score(key string) (float64, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	a, ok := t.arms[key]
	if !ok {
		return 0, false
	}
	return a.alpha / (a.alpha + a.beta), true
}

func (t *ThompsonTracker) PickBest(keys []string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(keys) == 0 {
		return ""
	}
	bestKey := keys[0]
	bestSample := -1.0
	for _, k := range keys {
		a, ok := t.arms[k]
		alpha, beta := 1.0, 1.0
		if ok {
			alpha, beta = a.alpha, a.beta
		}
		sample := sampleBeta(t.rng, alpha, beta)
		if sample > bestSample {
			bestSample = sample
			bestKey = k
		}
	}
	return bestKey
}

func sampleBeta(rng *rand.Rand, alpha, beta float64) float64 {
	x := sampleGamma(rng, alpha)
	y := sampleGamma(rng, beta)
	if x+y == 0 {
		return 0.5
	}
	return x / (x + y)
}

// Marsaglia-Tsang method for Gamma(shape, 1).
func sampleGamma(rng *rand.Rand, shape float64) float64 {
	if shape < 1 {
		u := rng.Float64()
		if u == 0 {
			u = 1e-12
		}
		return sampleGamma(rng, shape+1) * math.Pow(u, 1/shape)
	}
	d := shape - 1.0/3.0
	c := 1.0 / math.Sqrt(9.0*d)
	for {
		x := rng.NormFloat64()
		v := 1.0 + c*x
		if v <= 0 {
			continue
		}
		v = v * v * v
		u := rng.Float64()
		if u < 1.0-0.0331*(x*x)*(x*x) {
			return d * v
		}
		if math.Log(u) < 0.5*x*x+d*(1.0-v+math.Log(v)) {
			return d * v
		}
	}
}
