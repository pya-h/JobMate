package compute

import (
	"context"
	"encoding/binary"
	"fmt"
	"math/bits"
	"regexp"
	"sort"
	"strings"
	"time"

	"lukechampine.com/blake3"

	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/ports"
)

const (
	// DefaultSimHashThreshold is the maximum Hamming distance for two postings
	// from the same normalized company to collapse into a single cluster.
	DefaultSimHashThreshold = 3
	repostGapThreshold      = 7 * 24 * time.Hour
)

var (
	titleParenNoiseRE = regexp.MustCompile(`\s*\((?:m/f/d|f/m/d|all genders|remote|hybrid|onsite|on-site|us|uk|eu|emea|apac|latam|worldwide|global|pst|est|cet|utc[^)]*)\)\s*`)
	titleDashNoiseRE  = regexp.MustCompile(`\s*[-–|]\s*(?:remote|worldwide|global|full[- ]?time|part[- ]?time|contract)\s*$`)
	nonAlnumSpaceRE   = regexp.MustCompile(`[^a-z0-9\s+#]+`)
	legalSuffixRE     = regexp.MustCompile(`\b(?:inc|incorporated|llc|ltd|limited|corp|corporation|gmbh|ag|bv|sas|sarl|plc|co|company|holdings|group|technologies|labs)\.?$`)
)

// SimHash64 computes a 64-bit weighted shingle SimHash over lowercased text.
func SimHash64(text string) uint64 {
	words := strings.Fields(strings.ToLower(text))
	if len(words) == 0 {
		return 0
	}
	var weights [64]int
	addShingle := func(s string) {
		sum := blake3.Sum256([]byte(s))
		h := binary.LittleEndian.Uint64(sum[:8])
		for bit := 0; bit < 64; bit++ {
			if (h>>bit)&1 == 1 {
				weights[bit]++
			} else {
				weights[bit]--
			}
		}
	}
	if len(words) < 3 {
		for _, w := range words {
			addShingle(w)
		}
	} else {
		for i := 0; i <= len(words)-3; i++ {
			addShingle(words[i] + " " + words[i+1] + " " + words[i+2])
		}
	}
	var out uint64
	for bit := 0; bit < 64; bit++ {
		if weights[bit] > 0 {
			out |= uint64(1) << bit
		}
	}
	return out
}

// SimHashBands splits a 64-bit SimHash into four unsigned 16-bit LSH bands.
// By the pigeonhole principle, any two hashes with Hamming distance <= 3
// share at least one identical band.
func SimHashBands(h uint64) [4]uint16 {
	return [4]uint16{
		uint16(h & 0xffff),
		uint16((h >> 16) & 0xffff),
		uint16((h >> 32) & 0xffff),
		uint16((h >> 48) & 0xffff),
	}
}

// HammingDistance returns the number of differing bits between two 64-bit hashes.
func HammingDistance(a, b uint64) int {
	return bits.OnesCount64(a ^ b)
}

// NormalizeJobTitle strips common location/gender/contract noise from titles so
// cross-board reposts match cleanly.
func NormalizeJobTitle(title string) string {
	s := strings.ToLower(strings.TrimSpace(title))
	s = titleParenNoiseRE.ReplaceAllString(s, " ")
	s = titleDashNoiseRE.ReplaceAllString(s, "")
	s = nonAlnumSpaceRE.ReplaceAllString(s, " ")
	return strings.Join(strings.Fields(s), " ")
}

// NormalizeCompanySlug removes common corporate legal suffixes and punctuation.
func NormalizeCompanySlug(company string) string {
	s := strings.ToLower(strings.TrimSpace(company))
	s = strings.Trim(nonAlnumSpaceRE.ReplaceAllString(s, " "), " ")
	for {
		trimmed := strings.TrimSpace(legalSuffixRE.ReplaceAllString(s, ""))
		if trimmed == s || trimmed == "" {
			break
		}
		s = trimmed
	}
	parts := strings.Fields(s)
	return strings.Join(parts, "-")
}

// Deduplicator collapses exact-key and near-duplicate (SimHash Hamming <= 3)
// job postings using four 16-bit LSH bands.
type Deduplicator struct {
	MaxHamming int
}

// NewDeduplicator constructs a Deduplicator with the default Hamming threshold.
func NewDeduplicator() *Deduplicator {
	return &Deduplicator{MaxHamming: DefaultSimHashThreshold}
}

func (d *Deduplicator) maxDist() int {
	if d == nil || d.MaxHamming <= 0 {
		return DefaultSimHashThreshold
	}
	return d.MaxHamming
}

// DedupBatch clusters normalized documents by exact (company, normalizedKey) or
// SimHash Hamming distance within the same company slug.
func (d *Deduplicator) DedupBatch(ctx context.Context, docs []ports.NormDoc) ([]ports.DupCluster, error) {
	if len(docs) == 0 {
		return nil, nil
	}
	maxDist := d.maxDist()

	type entry struct {
		doc        ports.NormDoc
		company    string
		normKey    string
		simhash    uint64
		bands      [4]uint16
		clusterIdx int
	}

	entries := make([]entry, len(docs))
	clusters := make([]ports.DupCluster, 0, len(docs))
	exactIdx := make(map[string]int, len(docs))
	var bandBuckets [4]map[uint16][]int
	for i := 0; i < 4; i++ {
		bandBuckets[i] = make(map[uint16][]int)
	}

	for i, doc := range docs {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("dedup context: %w", err)
		}
		comp := NormalizeCompanySlug(doc.CompanySlug)
		nkey := NormalizeJobTitle(doc.NormalizedKey)
		h := SimHash64(string(doc.Body))
		bands := SimHashBands(h)

		matched := -1
		if comp != "" && nkey != "" {
			if ci, ok := exactIdx[comp+"|"+nkey]; ok {
				matched = ci
			}
		}
		if matched < 0 && h != 0 {
			seen := make(map[int]struct{})
			for b := 0; b < 4; b++ {
				for _, prevIdx := range bandBuckets[b][bands[b]] {
					if _, checked := seen[prevIdx]; checked {
						continue
					}
					seen[prevIdx] = struct{}{}
					prev := entries[prevIdx]
					if comp != "" && prev.company != "" && comp != prev.company {
						continue
					}
					if prev.simhash != 0 && HammingDistance(h, prev.simhash) <= maxDist {
						matched = prev.clusterIdx
						break
					}
				}
				if matched >= 0 {
					break
				}
			}
		}

		if matched < 0 {
			matched = len(clusters)
			clusters = append(clusters, ports.DupCluster{
				CanonicalID: doc.ID,
				SimHash64:   h,
				Bands:       bands,
				MemberIDs:   []string{doc.ID},
			})
			if comp != "" && nkey != "" {
				exactIdx[comp+"|"+nkey] = matched
			}
		} else {
			clusters[matched].MemberIDs = append(clusters[matched].MemberIDs, doc.ID)
		}

		entries[i] = entry{
			doc:        doc,
			company:    comp,
			normKey:    nkey,
			simhash:    h,
			bands:      bands,
			clusterIdx: matched,
		}
		if h != 0 {
			for b := 0; b < 4; b++ {
				bandBuckets[b][bands[b]] = append(bandBuckets[b][bands[b]], i)
			}
		}
	}

	return clusters, nil
}

// IsNearDuplicate reports whether two jobs represent the same posting.
func IsNearDuplicate(a, b domain.NormalizedJob, maxHamming int) bool {
	if maxHamming <= 0 {
		maxHamming = DefaultSimHashThreshold
	}
	if a.CanonicalID != "" && a.CanonicalID == b.CanonicalID {
		return true
	}
	compA := NormalizeCompanySlug(firstNonEmptyString(a.CompanySlug, a.Company))
	compB := NormalizeCompanySlug(firstNonEmptyString(b.CompanySlug, b.Company))
	if compA != "" && compB != "" && compA != compB {
		return false
	}
	titleA := NormalizeJobTitle(firstNonEmptyString(a.NormalizedTitle, a.Title))
	titleB := NormalizeJobTitle(firstNonEmptyString(b.NormalizedTitle, b.Title))
	if compA != "" && titleA != "" && titleA == titleB {
		// Exact company + normalized title match when both descriptions are short
		// or near-identical.
		if a.SimHash64 == 0 || b.SimHash64 == 0 || HammingDistance(a.SimHash64, b.SimHash64) <= maxHamming*2 {
			return true
		}
	}
	if a.SimHash64 != 0 && b.SimHash64 != 0 && HammingDistance(a.SimHash64, b.SimHash64) <= maxHamming {
		return true
	}
	return false
}

// MergeJobs merges an incoming duplicate posting into an existing canonical job,
// preserving source_refs[], preferring direct ATS apply URLs over aggregator
// links, keeping richer metadata, and bumping repost_count when appropriate.
func MergeJobs(existing, incoming domain.NormalizedJob, now time.Time) domain.NormalizedJob {
	out := existing
	if out.FirstSeenAt.IsZero() || (!incoming.FirstSeenAt.IsZero() && incoming.FirstSeenAt.Before(out.FirstSeenAt)) {
		out.FirstSeenAt = incoming.FirstSeenAt
	}
	if incoming.LastSeenAt.After(out.LastSeenAt) {
		out.LastSeenAt = incoming.LastSeenAt
	}
	if now.After(out.LastSeenAt) {
		out.LastSeenAt = now
	}

	// Count reposts when the role reappears after an extended absence.
	if !existing.LastSeenAt.IsZero() && !incoming.FirstSeenAt.IsZero() {
		gap := incoming.FirstSeenAt.Sub(existing.LastSeenAt)
		if gap >= repostGapThreshold {
			out.RepostCount++
		}
	} else if incoming.PostedAt != nil && existing.PostedAt != nil && incoming.PostedAt.Sub(*existing.PostedAt) >= repostGapThreshold {
		out.RepostCount++
	}

	// Direct ATS links beat aggregator URLs.
	if atsFidelityRank(incoming.ATSType) > atsFidelityRank(out.ATSType) {
		out.ApplyURL = incoming.ApplyURL
		out.ATSType = incoming.ATSType
		if strings.TrimSpace(incoming.Title) != "" {
			out.Title = incoming.Title
			out.NormalizedTitle = incoming.NormalizedTitle
		}
		if incoming.CompanyDomain != "" {
			out.CompanyDomain = incoming.CompanyDomain
		}
	} else if out.ApplyURL == "" && incoming.ApplyURL != "" {
		out.ApplyURL = incoming.ApplyURL
	}

	// Prefer richer description and structured fields.
	if len(incoming.RawDescription) > len(out.RawDescription) {
		out.RawDescription = incoming.RawDescription
		if incoming.SimHash64 != 0 {
			out.SimHash64 = incoming.SimHash64
		}
	}
	if len(incoming.DescriptionSections.MustHave) > len(out.DescriptionSections.MustHave) {
		out.DescriptionSections.MustHave = incoming.DescriptionSections.MustHave
	}
	if len(incoming.DescriptionSections.NiceToHave) > len(out.DescriptionSections.NiceToHave) {
		out.DescriptionSections.NiceToHave = incoming.DescriptionSections.NiceToHave
	}
	if len(incoming.DescriptionSections.About) > len(out.DescriptionSections.About) {
		out.DescriptionSections.About = incoming.DescriptionSections.About
	}
	if len(incoming.DescriptionSections.Benefits) > len(out.DescriptionSections.Benefits) {
		out.DescriptionSections.Benefits = incoming.DescriptionSections.Benefits
	}
	if out.CompensationParsed == nil && incoming.CompensationParsed != nil {
		out.CompensationParsed = incoming.CompensationParsed
	}
	if out.LocationRaw == "" && incoming.LocationRaw != "" {
		out.LocationRaw = incoming.LocationRaw
	}
	if out.WorkMode == "" && incoming.WorkMode != "" {
		out.WorkMode = incoming.WorkMode
	}
	if out.TimezoneBounds == "" && incoming.TimezoneBounds != "" {
		out.TimezoneBounds = incoming.TimezoneBounds
	}
	if out.PostedAt == nil && incoming.PostedAt != nil {
		out.PostedAt = incoming.PostedAt
	}
	out.RequiredSkills = mergeUniqueStrings(out.RequiredSkills, incoming.RequiredSkills)
	out.OptionalSkills = mergeUniqueStrings(out.OptionalSkills, incoming.OptionalSkills)
	out.AssessmentSignals = mergeUniqueStrings(out.AssessmentSignals, incoming.AssessmentSignals)
	out.SourceRefs = mergeSourceRefs(out.SourceRefs, incoming.SourceRefs)
	return out
}

func atsFidelityRank(ats string) int {
	switch strings.ToLower(strings.TrimSpace(ats)) {
	case "greenhouse", "ashby", "lever", "smartrecruiters", "workable", "recruitee", "personio", "workday", "bamboohr", "breezy", "pinpoint":
		return 3
	case "jsonld", "next_data":
		return 2
	case "remotive", "remoteok", "himalayas", "jobicy", "arbeitnow", "weworkremotely", "hn_algolia", "rss", "generic":
		return 1
	default:
		return 0
	}
}

func mergeSourceRefs(a, b []domain.SourceRef) []domain.SourceRef {
	seen := make(map[string]int, len(a)+len(b))
	out := make([]domain.SourceRef, 0, len(a)+len(b))
	add := func(ref domain.SourceRef) {
		key := ref.SourceID + "|" + ref.ExternalID + "|" + ref.URL
		if idx, ok := seen[key]; ok {
			if ref.SeenAt.After(out[idx].SeenAt) {
				out[idx].SeenAt = ref.SeenAt
			}
			return
		}
		seen[key] = len(out)
		out = append(out, ref)
	}
	for _, r := range a {
		add(r)
	}
	for _, r := range b {
		add(r)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].SourceID != out[j].SourceID {
			return out[i].SourceID < out[j].SourceID
		}
		return out[i].URL < out[j].URL
	})
	return out
}

func mergeUniqueStrings(a, b []string) []string {
	if len(a) == 0 && len(b) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(a)+len(b))
	out := make([]string, 0, len(a)+len(b))
	for _, s := range append(append([]string(nil), a...), b...) {
		k := strings.ToLower(strings.TrimSpace(s))
		if k == "" {
			continue
		}
		if _, ok := seen[k]; ok {
			continue
		}
		seen[k] = struct{}{}
		out = append(out, strings.TrimSpace(s))
	}
	return out
}

func firstNonEmptyString(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

var _ ports.Deduplicator = (*Deduplicator)(nil)
