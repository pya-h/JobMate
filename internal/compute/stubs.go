package compute

import (
	"context"

	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/ports"
)

// Stubs satisfy ports interfaces during Phase 0 so wiring compiles without
// silently returning empty results that look like zero matches.

type StubHTMLCleaner struct{}

func (StubHTMLCleaner) CleanBatch(_ context.Context, _ []ports.RawHTML) ([]ports.CleanedDoc, error) {
	return nil, domain.NewError(domain.ErrKindNotImplemented, "compute.HTMLCleaner", "implemented in Phase 6", domain.ErrNotImplemented)
}

type StubLexiconMatcher struct{}

func (StubLexiconMatcher) MatchBatch(_ context.Context, _ []ports.TextSlice, _ string) ([]ports.MatchSet, error) {
	return nil, domain.NewError(domain.ErrKindNotImplemented, "compute.LexiconMatcher", "implemented in Phase 6", domain.ErrNotImplemented)
}

type StubDeduplicator struct{}

func (StubDeduplicator) DedupBatch(_ context.Context, _ []ports.NormDoc) ([]ports.DupCluster, error) {
	return nil, domain.NewError(domain.ErrKindNotImplemented, "compute.Deduplicator", "implemented in Phase 5", domain.ErrNotImplemented)
}

type StubRanker struct{}

func (StubRanker) ScoreBatch(_ context.Context, _ []ports.CandidateDoc, _ ports.RankProfile) ([]ports.ScoreCard, error) {
	return nil, domain.NewError(domain.ErrKindNotImplemented, "compute.Ranker", "implemented in Phase 6", domain.ErrNotImplemented)
}

type StubKBChunkParser struct{}

func (StubKBChunkParser) ParseKBFiles(_ context.Context, _ []ports.RawKBFile) ([]ports.KBChunk, error) {
	return nil, domain.NewError(domain.ErrKindNotImplemented, "compute.KBChunkParser", "implemented in Phase 1", domain.ErrNotImplemented)
}

var (
	_ ports.HTMLCleaner    = StubHTMLCleaner{}
	_ ports.LexiconMatcher = StubLexiconMatcher{}
	_ ports.Deduplicator   = StubDeduplicator{}
	_ ports.Ranker         = StubRanker{}
	_ ports.KBChunkParser  = StubKBChunkParser{}
)
