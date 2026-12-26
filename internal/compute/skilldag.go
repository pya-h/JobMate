package compute

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/pya-h/JobMate/internal/domain"
)

// SkillEdge defines a directed ontology edge from From -> To with propagation
// decay Weight in (0, 1].
type SkillEdge struct {
	From   string  `json:"from"`
	To     string  `json:"to"`
	Weight float64 `json:"weight"`
}

// SkillDAG propagates verified user skill maturity along strict implication
// (1.0) and transferable adjacency (0.4-0.75) edges using max-decay traversal.
type SkillDAG struct {
	edges map[string][]SkillEdge
}

// NewSkillDAG constructs a SkillDAG seeded with built-in engineering edges plus
// any optional external edges (e.g., from ESCO, O*NET, or Lightcast packs).
func NewSkillDAG(extra ...SkillEdge) *SkillDAG {
	d := &SkillDAG{edges: make(map[string][]SkillEdge)}
	for _, e := range defaultSkillEdges() {
		d.AddEdge(e.From, e.To, e.Weight)
	}
	for _, e := range extra {
		d.AddEdge(e.From, e.To, e.Weight)
	}
	return d
}

// AddEdge registers a normalized directed edge.
func (d *SkillDAG) AddEdge(from, to string, weight float64) {
	fk := normSkillKey(from)
	tk := normSkillKey(to)
	if fk == "" || tk == "" || fk == tk || weight <= 0 {
		return
	}
	if weight > 1 {
		weight = 1
	}
	d.edges[fk] = append(d.edges[fk], SkillEdge{From: fk, To: tk, Weight: weight})
}

// LoadEdgesJSON parses ESCO/O*NET/Lightcast-derived edge lists into the DAG.
func (d *SkillDAG) LoadEdgesJSON(data []byte) error {
	var list []SkillEdge
	if err := json.Unmarshal(data, &list); err != nil {
		return fmt.Errorf("decode skill edges: %w", err)
	}
	for _, e := range list {
		d.AddEdge(e.From, e.To, e.Weight)
	}
	return nil
}

// CoverageResult summarizes DAG-propagated coverage and missing required gaps.
type CoverageResult struct {
	Score      float64            `json:"score"`
	Matched    map[string]float64 `json:"matched,omitempty"`
	Propagated []string           `json:"propagated,omitempty"`
	GapFlags   []string           `json:"gap_flags,omitempty"`
}

// PropagateUserSkills computes max-decay implied maturity for every reachable
// skill from the user's verified skills.
func (d *SkillDAG) PropagateUserSkills(userSkills map[string]float64) map[string]float64 {
	implied := make(map[string]float64, len(userSkills)*2)
	type node struct {
		skill string
		score float64
	}
	queue := make([]node, 0, len(userSkills))
	for k, w := range userSkills {
		nk := normSkillKey(k)
		if nk == "" || w <= 0 {
			continue
		}
		if w > 1 {
			w = 1
		}
		if w > implied[nk] {
			implied[nk] = w
			queue = append(queue, node{skill: nk, score: w})
		}
	}
	for head := 0; head < len(queue); head++ {
		cur := queue[head]
		for _, e := range d.edges[cur.skill] {
			nextScore := cur.score * e.Weight
			if nextScore < 0.25 {
				continue
			}
			if nextScore > implied[e.To] {
				implied[e.To] = nextScore
				queue = append(queue, node{skill: e.To, score: nextScore})
			}
		}
	}
	return implied
}

// ScoreCoverage evaluates required and optional JD skills against propagated
// user skill maturities.
func (d *SkillDAG) ScoreCoverage(userDirect map[string]float64, required, optional []string) CoverageResult {
	directNorm := make(map[string]float64, len(userDirect))
	for k, w := range userDirect {
		nk := normSkillKey(k)
		if nk != "" && w > directNorm[nk] {
			directNorm[nk] = w
		}
	}
	implied := d.PropagateUserSkills(directNorm)
	res := CoverageResult{Matched: make(map[string]float64)}
	if len(required) == 0 && len(optional) == 0 {
		res.Score = 0.5
		return res
	}
	var reqSum, optSum float64
	for _, s := range required {
		k := normSkillKey(s)
		if k == "" {
			continue
		}
		val := implied[k]
		reqSum += val
		if val > 0 {
			res.Matched[s] = val
			if directNorm[k] == 0 {
				res.Propagated = append(res.Propagated, s)
			}
		} else {
			res.GapFlags = append(res.GapFlags, s)
		}
	}
	for _, s := range optional {
		k := normSkillKey(s)
		if k == "" {
			continue
		}
		val := implied[k]
		optSum += val
		if val > 0 {
			if _, ok := res.Matched[s]; !ok {
				res.Matched[s] = val
			}
		}
	}
	switch {
	case len(required) > 0 && len(optional) > 0:
		res.Score = 0.8*(reqSum/float64(len(required))) + 0.2*(optSum/float64(len(optional)))
	case len(required) > 0:
		res.Score = reqSum / float64(len(required))
	default:
		res.Score = optSum / float64(len(optional))
	}
	return res
}

// MaturityWeight maps KB SkillMaturity tiers to numeric weights.
func MaturityWeight(m domain.SkillMaturity) float64 {
	switch m {
	case domain.SkillProduction:
		return 1.0
	case domain.SkillProject:
		return 0.7
	case domain.SkillExposure:
		return 0.35
	case domain.SkillAbsent:
		return 0.0
	default:
		return 0.0
	}
}

func normSkillKey(s string) string {
	return strings.ToLower(strings.TrimSpace(s))
}

func defaultSkillEdges() []SkillEdge {
	return []SkillEdge{
		// Strict implication edges (1.0)
		{"tokio", "async rust", 1.0},
		{"async rust", "rust", 1.0},
		{"axum", "rust", 1.0},
		{"tonic", "rust", 1.0},
		{"tonic", "grpc", 1.0},
		{"actix", "rust", 1.0},
		{"fastapi", "python", 1.0},
		{"django", "python", 1.0},
		{"flask", "python", 1.0},
		{"next.js", "react", 1.0},
		{"react", "typescript", 0.7},
		{"react", "javascript", 1.0},
		{"typescript", "javascript", 1.0},
		{"postgresql", "sql", 1.0},
		{"mysql", "sql", 1.0},
		{"sqlite", "sql", 1.0},
		{"clickhouse", "sql", 0.8},
		{"node.js", "javascript", 1.0},
		{"opentelemetry", "prometheus", 0.55},
		{"kubernetes", "docker", 0.85},
		{"terraform", "ci/cd", 0.5},
		// Adjacency / transferable edges (0.4-0.75)
		{"postgresql", "mysql", 0.7},
		{"mysql", "postgresql", 0.7},
		{"docker", "kubernetes", 0.45},
		{"graphql", "rest", 0.65},
		{"rest", "graphql", 0.55},
		{"grpc", "rest", 0.55},
		{"go", "rust", 0.45},
		{"rust", "go", 0.45},
		{"go", "distributed systems", 0.6},
		{"rust", "distributed systems", 0.6},
		{"kafka", "distributed systems", 0.65},
		{"kafka", "rabbitmq", 0.6},
		{"rabbitmq", "kafka", 0.6},
		{"nats", "distributed systems", 0.55},
		{"aws", "gcp", 0.55},
		{"gcp", "aws", 0.55},
		{"aws", "azure", 0.5},
		{"redis", "postgresql", 0.35},
		{"elasticsearch", "postgresql", 0.3},
		{"prometheus", "grafana", 0.75},
		{"grafana", "prometheus", 0.65},
	}
}
