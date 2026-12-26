package compute

import (
	"context"
	"testing"
	"time"

	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/ports"
)

func TestSimHashBandsAndDeduplicator(t *testing.T) {
	descA := "Build distributed Go services with PostgreSQL, gRPC, Kubernetes, and observability tooling for high throughput workloads worldwide."
	descB := "Build distributed Go services with PostgreSQL, gRPC, Kubernetes, and observability tooling for high throughput workloads remotely."
	descC := "Design mobile iOS Swift UI components with CoreData, Metal shaders, and App Store release automation pipelines."

	hA := SimHash64(descA)
	hB := SimHash64(descB)
	hC := SimHash64(descC)
	if hA == 0 || hB == 0 || hC == 0 {
		t.Fatal("expected non-zero simhash values")
	}
	if d := HammingDistance(hA, hC); d <= DefaultSimHashThreshold {
		t.Fatalf("unrelated descriptions unexpectedly close: distance=%d", d)
	}

	bandsA := SimHashBands(hA)
	bandsHigh := SimHashBands(0xFEDCBA9876543210)
	if bandsHigh != [4]uint16{0x3210, 0x7654, 0xBA98, 0xFEDC} {
		t.Fatalf("unexpected bands: %#v", bandsHigh)
	}
	if bandsA[0] != uint16(hA&0xffff) {
		t.Fatalf("band0 mismatch")
	}

	d := NewDeduplicator()
	clusters, err := d.DedupBatch(context.Background(), []ports.NormDoc{
		{ID: "job-1", CompanySlug: "Acme Corp.", NormalizedKey: "Senior Go Engineer (Remote)", Body: []byte(descA)},
		{ID: "job-2", CompanySlug: "acme", NormalizedKey: "Senior Go Engineer - Remote", Body: []byte(descB)},
		{ID: "job-3", CompanySlug: "other", NormalizedKey: "iOS Engineer", Body: []byte(descC)},
	})
	if err != nil {
		t.Fatalf("DedupBatch: %v", err)
	}
	if len(clusters) != 2 {
		t.Fatalf("expected 2 clusters, got %d: %#v", len(clusters), clusters)
	}
	if len(clusters[0].MemberIDs) != 2 {
		t.Fatalf("expected cluster 0 to collapse 2 members, got %#v", clusters[0].MemberIDs)
	}
}

func TestMergeJobsPrefersDirectATSAndTracksReposts(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	tLater := t0.Add(14 * 24 * time.Hour)

	agg := domain.NormalizedJob{
		CanonicalID:    "agg-1",
		Company:        "Acme",
		CompanySlug:    "acme",
		Title:          "Backend Engineer",
		ATSType:        "remotive",
		ApplyURL:       "https://remotive.com/remote-jobs/acme-backend",
		RawDescription: "Short desc",
		SourceRefs:     []domain.SourceRef{{SourceID: "seed:remotive:all", URL: "https://remotive.com/remote-jobs/acme-backend", SeenAt: t0}},
		FirstSeenAt:    t0,
		LastSeenAt:     t0,
	}
	direct := domain.NormalizedJob{
		CanonicalID:    "gh-1",
		Company:        "Acme",
		CompanySlug:    "acme",
		Title:          "Backend Engineer",
		ATSType:        "greenhouse",
		ApplyURL:       "https://boards.greenhouse.io/acme/jobs/123",
		RawDescription: "Much richer Greenhouse description with requirements and compensation details.",
		SourceRefs:     []domain.SourceRef{{SourceID: "snowball:greenhouse:acme", URL: "https://boards.greenhouse.io/acme/jobs/123", SeenAt: tLater}},
		FirstSeenAt:    tLater,
		LastSeenAt:     tLater,
		RequiredSkills: []string{"Go", "PostgreSQL"},
	}

	merged := MergeJobs(agg, direct, tLater)
	if merged.ATSType != "greenhouse" {
		t.Fatalf("expected direct ATS to win, got %q", merged.ATSType)
	}
	if len(merged.SourceRefs) != 2 {
		t.Fatalf("expected 2 source refs preserved, got %d", len(merged.SourceRefs))
	}
	if merged.RepostCount != 1 {
		t.Fatalf("expected repost_count=1 after 14d gap, got %d", merged.RepostCount)
	}
	if len(merged.RequiredSkills) != 2 {
		t.Fatalf("expected merged required skills, got %#v", merged.RequiredSkills)
	}
}
