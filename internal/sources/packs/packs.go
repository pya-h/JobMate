// Package packs validates, verifies, and loads checksum-verified data-only
// Registry Packs (ATS slug lists, skill lexicons, EOR/agency lists, universal
// AI-tell patterns, and provider catalog metadata). Packs never contain
// executable code.
package packs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"lukechampine.com/blake3"

	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/netguard"
	"github.com/pya-h/JobMate/internal/ports"
	"github.com/pya-h/JobMate/internal/sources/registry"
)

const maxPackBytes = 4 * 1024 * 1024

var (
	validPackIDRE  = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{1,63}$`)
	validATSSlugRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,79}$`)
)

// PackEnvelope is the verified container format for a remote or local pack.
// Payload is hashed verbatim in canonical JSON or raw bytes when SHA256/BLAKE3
// is supplied.
type PackEnvelope struct {
	PackID    string          `json:"pack_id"`
	Version   string          `json:"version"`
	Kind      string          `json:"kind"`
	Algorithm string          `json:"algorithm"` // "sha256" or "blake3"
	Checksum  string          `json:"checksum"`
	Payload   json.RawMessage `json:"payload"`
}

// PackPayload holds strictly declarative data sections.
type PackPayload struct {
	ATSSlugs         map[string][]string `json:"ats_slugs,omitempty"`
	SkillLexicon     []string            `json:"skill_lexicon,omitempty"`
	EORProviders     []string            `json:"eor_providers,omitempty"`
	StaffingAgencies []string            `json:"staffing_agencies,omitempty"`
	Disqualifiers    []string            `json:"disqualifiers,omitempty"`
	AITellPatterns   []string            `json:"ai_tell_patterns,omitempty"`
	ProviderCatalog  map[string]string   `json:"provider_catalog,omitempty"`
}

// LoadedPack is a checksum-verified pack ready to apply.
type LoadedPack struct {
	Record  ports.RegistryPackRecord
	Kind    string
	Payload PackPayload
	Sources []registry.Source
}

// VerifyAndParse validates checksum, pack ID safety, and strict data-only
// schema (unknown fields such as executable scripts are rejected).
func VerifyAndParse(raw []byte, sourceURL string, now time.Time) (LoadedPack, error) {
	if len(raw) == 0 || len(raw) > maxPackBytes {
		return LoadedPack{}, domain.NewError(domain.ErrKindValidationFailed, "packs.VerifyAndParse", "pack size invalid", nil)
	}
	var env PackEnvelope
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&env); err != nil {
		return LoadedPack{}, domain.NewError(domain.ErrKindValidationFailed, "packs.VerifyAndParse", "invalid pack envelope", err)
	}
	env.PackID = strings.ToLower(strings.TrimSpace(env.PackID))
	if !validPackIDRE.MatchString(env.PackID) {
		return LoadedPack{}, domain.NewError(domain.ErrKindValidationFailed, "packs.VerifyAndParse", "invalid pack_id", nil)
	}
	env.Version = strings.TrimSpace(env.Version)
	if env.Version == "" {
		return LoadedPack{}, domain.NewError(domain.ErrKindValidationFailed, "packs.VerifyAndParse", "missing version", nil)
	}
	wantHex := strings.ToLower(strings.TrimSpace(env.Checksum))
	if wantHex == "" {
		return LoadedPack{}, domain.NewError(domain.ErrKindValidationFailed, "packs.VerifyAndParse", "missing checksum", nil)
	}
	if len(env.Payload) == 0 {
		return LoadedPack{}, domain.NewError(domain.ErrKindValidationFailed, "packs.VerifyAndParse", "empty payload", nil)
	}

	alg := strings.ToLower(strings.TrimSpace(env.Algorithm))
	if alg == "" {
		alg = "sha256"
	}
	var gotHex string
	switch alg {
	case "sha256":
		sum := sha256.Sum256(env.Payload)
		gotHex = hex.EncodeToString(sum[:])
	case "blake3":
		sum := blake3.Sum256(env.Payload)
		gotHex = hex.EncodeToString(sum[:])
	default:
		return LoadedPack{}, domain.NewError(domain.ErrKindValidationFailed, "packs.VerifyAndParse", "unsupported checksum algorithm: "+alg, nil)
	}
	if subtle.ConstantTimeCompare([]byte(gotHex), []byte(wantHex)) != 1 {
		return LoadedPack{}, domain.NewError(domain.ErrKindValidationFailed, "packs.VerifyAndParse", fmt.Sprintf("checksum mismatch for pack %s", env.PackID), nil)
	}

	var payload PackPayload
	pdec := json.NewDecoder(bytes.NewReader(env.Payload))
	pdec.DisallowUnknownFields()
	if err := pdec.Decode(&payload); err != nil {
		return LoadedPack{}, domain.NewError(domain.ErrKindValidationFailed, "packs.VerifyAndParse", "invalid data-only payload", err)
	}

	sources := ExpandATSSlugs(payload.ATSSlugs, "pack:"+env.PackID)
	return LoadedPack{
		Record: ports.RegistryPackRecord{
			PackID:    env.PackID,
			Version:   env.Version,
			Checksum:  alg + ":" + gotHex,
			SourceURL: sourceURL,
			AppliedAt: now.UTC(),
		},
		Kind:    env.Kind,
		Payload: payload,
		Sources: sources,
	}, nil
}

// ComputeChecksum computes the hex digest of raw payload bytes.
func ComputeChecksum(algorithm string, payload []byte) (string, error) {
	switch strings.ToLower(strings.TrimSpace(algorithm)) {
	case "", "sha256":
		sum := sha256.Sum256(payload)
		return hex.EncodeToString(sum[:]), nil
	case "blake3":
		sum := blake3.Sum256(payload)
		return hex.EncodeToString(sum[:]), nil
	default:
		return "", domain.NewError(domain.ErrKindValidationFailed, "packs.ComputeChecksum", "unsupported algorithm: "+algorithm, nil)
	}
}

// FetchFromURL downloads a pack JSON document over HTTP(S) and verifies it.
func FetchFromURL(ctx context.Context, client *http.Client, packURL string, now time.Time) (LoadedPack, error) {
	if client == nil {
		client = netguard.NewHTTPClient(20*time.Second, netguard.Options{})
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, packURL, nil)
	if err != nil {
		return LoadedPack{}, domain.NewError(domain.ErrKindValidationFailed, "packs.FetchFromURL", "invalid pack url", err)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return LoadedPack{}, domain.NewError(domain.ErrKindTransport, "packs.FetchFromURL", "fetch failed", err)
	}
	if resp == nil {
		return LoadedPack{}, domain.NewError(domain.ErrKindTransport, "packs.FetchFromURL", "nil response", nil)
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			return
		}
	}()
	if resp.StatusCode != http.StatusOK {
		return LoadedPack{}, domain.NewError(domain.ErrKindTransport, "packs.FetchFromURL", fmt.Sprintf("http %d", resp.StatusCode), nil)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxPackBytes+1))
	if err != nil {
		return LoadedPack{}, domain.NewError(domain.ErrKindTransport, "packs.FetchFromURL", "read body", err)
	}
	return VerifyAndParse(data, packURL, now)
}

// LoadFromFile reads and verifies a local pack JSON file.
func LoadFromFile(path string, now time.Time) (pack LoadedPack, retErr error) {
	f, err := os.Open(path)
	if err != nil {
		return LoadedPack{}, fmt.Errorf("open pack file: %w", err)
	}
	defer func() {
		if closeErr := f.Close(); closeErr != nil && retErr == nil {
			retErr = fmt.Errorf("close pack file: %w", closeErr)
		}
	}()
	data, err := io.ReadAll(io.LimitReader(f, maxPackBytes+1))
	if err != nil {
		return LoadedPack{}, fmt.Errorf("read pack file: %w", err)
	}
	if len(data) > maxPackBytes {
		return LoadedPack{}, domain.NewError(domain.ErrKindValidationFailed, "packs.LoadFromFile", "pack file exceeds size limit", domain.ErrValidationFailed)
	}
	return VerifyAndParse(data, "file://"+filepath.Clean(path), now)
}

// SaveLocalPayload writes verified pack payload JSON atomically inside stateDir/packs/.
func SaveLocalPayload(stateDir string, pack LoadedPack) (outPath string, retErr error) {
	dir := filepath.Join(stateDir, "packs")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("create packs dir: %w", err)
	}
	outPath = filepath.Join(dir, pack.Record.PackID+".json")
	data, err := json.MarshalIndent(pack.Payload, "", "  ")
	if err != nil {
		return "", fmt.Errorf("marshal pack payload: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".pack-*.tmp")
	if err != nil {
		return "", fmt.Errorf("create temp pack file: %w", err)
	}
	tmpName := tmp.Name()
	ok := false
	defer func() {
		if !ok {
			if rmErr := os.Remove(tmpName); rmErr != nil && !os.IsNotExist(rmErr) && retErr == nil {
				retErr = fmt.Errorf("cleanup temp pack file: %w", rmErr)
			}
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		if cErr := tmp.Close(); cErr != nil {
			return "", fmt.Errorf("write pack file: %w (close temp: %w)", err, cErr)
		}
		return "", fmt.Errorf("write pack file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		if cErr := tmp.Close(); cErr != nil {
			return "", fmt.Errorf("sync pack file: %w (close temp: %w)", err, cErr)
		}
		return "", fmt.Errorf("sync pack file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return "", fmt.Errorf("close pack file: %w", err)
	}
	if err := os.Rename(tmpName, outPath); err != nil {
		return "", fmt.Errorf("rename pack file: %w", err)
	}
	ok = true
	return outPath, nil
}

// ExpandATSSlugs converts validated pack slug lists into Type-A registry sources.
func ExpandATSSlugs(slugs map[string][]string, via string) []registry.Source {
	var out []registry.Source
	for adapter, list := range slugs {
		ad := strings.ToLower(strings.TrimSpace(adapter))
		for _, slug := range list {
			sl := strings.ToLower(strings.TrimSpace(slug))
			if sl == "" || !validATSSlugRE.MatchString(sl) {
				continue
			}
			esc := url.PathEscape(sl)
			var endpoint string
			switch ad {
			case "greenhouse":
				endpoint = "https://boards-api.greenhouse.io/v1/boards/" + esc + "/jobs?content=true"
			case "ashby":
				endpoint = "https://api.ashbyhq.com/posting-api/job-board/" + esc + "?includeCompensation=true"
			case "lever":
				endpoint = "https://api.lever.co/v0/postings/" + esc + "?mode=json"
			case "workable":
				endpoint = "https://apply.workable.com/api/v3/accounts/" + esc + "/jobs"
			case "smartrecruiters":
				endpoint = "https://api.smartrecruiters.com/v1/companies/" + esc + "/postings"
			case "recruitee":
				endpoint = "https://" + sl + ".recruitee.com/api/offers/"
			case "personio":
				endpoint = "https://" + sl + ".jobs.personio.de/xml"
			case "bamboohr":
				endpoint = "https://" + sl + ".bamboohr.com/careers/list"
			case "breezy":
				endpoint = "https://" + sl + ".breezy.hr/json"
			case "pinpoint":
				endpoint = "https://" + sl + ".pinpointhq.com/postings.json"
			default:
				continue
			}
			out = append(out, registry.Source{
				ID:               "pack:" + ad + ":" + sl,
				Name:             sl,
				Origin:           registry.OriginPack,
				DiscoveredVia:    via,
				Adapter:          ad,
				EndpointURL:      endpoint,
				RefreshIntervalS: registry.DefaultBaseIntervalS,
				HealthScore:      0.95,
				Status:           registry.StatusActive,
			})
		}
	}
	return out
}
