package compute

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"unicode"

	"github.com/pya-h/JobMate/internal/ports"
)

const (
	bm25K1 = 1.2
	bm25B  = 0.75

	weightTitle      = 3.0
	weightMustHave   = 2.0
	weightNiceToHave = 0.8
	weightBody       = 0.4
)

// Ranker computes section-weighted BM25F + Skill-DAG + freshness decay +
// ghost-job penalty + seniority penalty + UCB exploration bonus in pure Go.
type Ranker struct {
	DAG          *SkillDAG
	TotalSeen    int
	SourceCounts map[string]int
	UCBCoeff     float64
}

// NewRanker constructs a Ranker with the default SkillDAG.
func NewRanker(dag *SkillDAG) *Ranker {
	if dag == nil {
		dag = NewSkillDAG()
	}
	return &Ranker{
		DAG:          dag,
		UCBCoeff:     0.25,
		SourceCounts: make(map[string]int),
	}
}

// ScoreBatch implements ports.Ranker.
func (r *Ranker) ScoreBatch(ctx context.Context, docs []ports.CandidateDoc, profile ports.RankProfile) ([]ports.ScoreCard, error) {
	if len(docs) == 0 {
		return nil, nil
	}
	halfLife := profile.FreshnessHalfL
	if halfLife <= 0 {
		halfLife = 168 // 7 days default
	}
	lambda := math.Ln2 / halfLife

	// Pre-tokenize query terms (lowered unique tokens).
	qTerms := make([]string, 0, len(profile.TargetTerms))
	qSeen := make(map[string]struct{}, len(profile.TargetTerms))
	for _, raw := range profile.TargetTerms {
		for _, tok := range tokenizeBM25(raw) {
			if _, ok := qSeen[tok]; ok {
				continue
			}
			qSeen[tok] = struct{}{}
			qTerms = append(qTerms, tok)
		}
	}

	type tokDoc struct {
		title map[string]int
		must  map[string]int
		nice  map[string]int
		body  map[string]int
		lenT  float64
		lenM  float64
		lenN  float64
		lenB  float64
	}
	tokenized := make([]tokDoc, len(docs))
	var sumT, sumM, sumN, sumB float64
	df := make(map[string]int, len(qTerms))

	for i, d := range docs {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("ranker tokenize context: %w", err)
		}
		td := tokDoc{
			title: termFreq(string(d.Title)),
			must:  termFreq(string(d.MustHave)),
			nice:  termFreq(string(d.NiceToHave)),
			body:  termFreq(string(d.Body)),
		}
		td.lenT = totalTF(td.title)
		td.lenM = totalTF(td.must)
		td.lenN = totalTF(td.nice)
		td.lenB = totalTF(td.body)
		sumT += td.lenT
		sumM += td.lenM
		sumN += td.lenN
		sumB += td.lenB
		tokenized[i] = td

		for _, qt := range qTerms {
			if td.title[qt] > 0 || td.must[qt] > 0 || td.nice[qt] > 0 || td.body[qt] > 0 {
				df[qt]++
			}
		}
	}

	nDocs := float64(len(docs))
	avgT := maxF(sumT/nDocs, 1.0)
	avgM := maxF(sumM/nDocs, 1.0)
	avgN := maxF(sumN/nDocs, 1.0)
	avgB := maxF(sumB/nDocs, 1.0)

	dag := r.DAG
	if dag == nil {
		dag = NewSkillDAG()
	}
	totalN := max(profile.TotalSeen, r.TotalSeen, len(docs))
	sourceCounts := profile.SourceCounts
	if len(sourceCounts) == 0 {
		sourceCounts = r.SourceCounts
	}
	ucbC := r.UCBCoeff
	if ucbC <= 0 {
		ucbC = 0.25
	}

	cards := make([]ports.ScoreCard, 0, len(docs))
	for i, d := range docs {
		td := tokenized[i]
		var bm25Raw float64
		for _, qt := range qTerms {
			idf := math.Log(1.0 + (nDocs-float64(df[qt])+0.5)/(float64(df[qt])+0.5))
			tfWeighted :=
				weightTitle*normTF(float64(td.title[qt]), td.lenT, avgT) +
					weightMustHave*normTF(float64(td.must[qt]), td.lenM, avgM) +
					weightNiceToHave*normTF(float64(td.nice[qt]), td.lenN, avgN) +
					weightBody*normTF(float64(td.body[qt]), td.lenB, avgB)
			if tfWeighted > 0 {
				bm25Raw += idf * (tfWeighted * (bm25K1 + 1)) / (tfWeighted + bm25K1)
			}
		}
		bm25Norm := bm25Raw / (bm25Raw + 4.0)

		cov := dag.ScoreCoverage(profile.SkillWeights, d.Skills, d.OptionalSkills)
		matched := make([]string, 0, len(cov.Matched))
		for k := range cov.Matched {
			matched = append(matched, k)
		}
		sort.Strings(matched)

		tzFit := clamp01F(d.TimezoneFit)
		compFit := clamp01F(d.CompFit)
		fresh := math.Exp(-lambda * maxF(d.FreshnessHours, 0))

		// Ghost-job penalty: stale postings (>30d) and frequent reposts.
		var ghostPen float64
		if d.FreshnessHours > 30*24 {
			ghostPen += 0.10
		}
		if d.RepostCount > 0 {
			ghostPen += math.Min(0.15, float64(d.RepostCount)*0.05)
		}

		// Seniority distance penalty (SeniorityFit in [0,1]; <1 penalizes mismatch).
		senPen := (1.0 - clamp01F(d.SeniorityFit)) * 0.18

		// UCB exploration bonus over under-sampled sources/archetypes.
		srcKey := d.SourceID
		if srcKey == "" {
			srcKey = d.ID
		}
		srcN := sourceCounts[srcKey]
		ucbBonus := math.Min(1.0, ucbC*math.Sqrt(math.Log(float64(totalN)+1.0)/float64(srcN+1)))

		rawTotal := 0.35*bm25Norm +
			0.30*cov.Score +
			0.12*tzFit +
			0.08*compFit +
			0.10*fresh +
			0.05*ucbBonus -
			senPen -
			ghostPen

		cards = append(cards, ports.ScoreCard{
			ID:          d.ID,
			Total:       100.0 * clamp01F(rawTotal),
			BM25F:       bm25Norm,
			SkillDAG:    cov.Score,
			Freshness:   fresh,
			GhostPen:    ghostPen,
			UCBBonus:    ucbBonus,
			MatchedTags: matched,
		})
	}
	return cards, nil
}

func normTF(tf, docLen, avgLen float64) float64 {
	if tf <= 0 {
		return 0
	}
	return tf / (1.0 - bm25B + bm25B*(docLen/avgLen))
}

func termFreq(text string) map[string]int {
	if text == "" {
		return nil
	}
	m := make(map[string]int)
	for _, tok := range tokenizeBM25(text) {
		m[tok]++
	}
	return m
}

func totalTF(m map[string]int) float64 {
	var sum int
	for _, v := range m {
		sum += v
	}
	return float64(sum)
}

func tokenizeBM25(s string) []string {
	var out []string
	var b strings.Builder
	flush := func() {
		if b.Len() > 0 {
			out = append(out, b.String())
			b.Reset()
		}
	}
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '+' || r == '#' {
			b.WriteRune(r)
		} else {
			flush()
		}
	}
	flush()
	return out
}

func clamp01F(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func maxF(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}

var _ ports.Ranker = (*Ranker)(nil)
