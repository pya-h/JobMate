package ports

import "context"

// Value-only coarse batch interfaces so future Rust workers (IPC, Wasm, or
// C-ABI) can replace a single hot path without touching any caller package.

type RawHTML struct {
	ID   string
	URL  string
	Body []byte
}

type CleanedDoc struct {
	ID       string
	Title    string
	Text     []byte
	Sections map[string][]byte
}

type HTMLCleaner interface {
	CleanBatch(ctx context.Context, docs []RawHTML) ([]CleanedDoc, error)
}

type TextSlice struct {
	ID   string
	Body []byte
}

type LexiconMatch struct {
	Term   string
	Start  int
	End    int
	Kind   string
	Weight float64
}

type MatchSet struct {
	ID      string
	Matches []LexiconMatch
}

type LexiconMatcher interface {
	MatchBatch(ctx context.Context, inputs []TextSlice, lexiconID string) ([]MatchSet, error)
}

type NormDoc struct {
	ID            string
	CompanySlug   string
	NormalizedKey string
	Body          []byte
}

type DupCluster struct {
	CanonicalID string
	SimHash64   uint64
	Bands       [4]uint16
	MemberIDs   []string
}

type Deduplicator interface {
	DedupBatch(ctx context.Context, docs []NormDoc) ([]DupCluster, error)
}

type CandidateDoc struct {
	ID             string
	SourceID       string
	Title          []byte
	MustHave       []byte
	NiceToHave     []byte
	Body           []byte
	Skills         []string
	OptionalSkills []string
	SeniorityFit   float64
	TimezoneFit    float64
	CompFit        float64
	FreshnessHours float64
	RepostCount    uint32
}

type RankProfile struct {
	TargetTerms    []string
	SkillWeights   map[string]float64
	MinScore       float64
	FreshnessHalfL float64
	TotalSeen      int
	SourceCounts   map[string]int
}

type ScoreCard struct {
	ID          string
	Total       float64
	BM25F       float64
	SkillDAG    float64
	Freshness   float64
	GhostPen    float64
	UCBBonus    float64
	MatchedTags []string
}

type Ranker interface {
	ScoreBatch(ctx context.Context, docs []CandidateDoc, profile RankProfile) ([]ScoreCard, error)
}

type RawKBFile struct {
	RelPath string
	Content []byte
}

type KBChunk struct {
	ChunkID   string
	RelPath   string
	Heading   string
	HashHex   string
	LineStart int
	LineEnd   int
	Body      []byte
}

type KBChunkParser interface {
	ParseKBFiles(ctx context.Context, files []RawKBFile) ([]KBChunk, error)
}
