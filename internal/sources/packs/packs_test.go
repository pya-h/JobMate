package packs

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"go.uber.org/goleak"

	"github.com/pya-h/JobMate/internal/domain"
)

func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m)
}

func TestVerifyAndParseChecksumsAndStrictSchema(t *testing.T) {
	payload := []byte(`{"ats_slugs":{"greenhouse":["acme"],"ashby":["beta"]},"ai_tell_patterns":["delve into"]}`)
	shaHex, err := ComputeChecksum("sha256", payload)
	if err != nil {
		t.Fatalf("ComputeChecksum sha256: %v", err)
	}
	envBytes, _ := json.Marshal(PackEnvelope{
		PackID:    "core-seeds",
		Version:   "2026.05.01",
		Kind:      "catalog",
		Algorithm: "sha256",
		Checksum:  shaHex,
		Payload:   payload,
	})
	loaded, err := VerifyAndParse(envBytes, "https://example.com/pack.json", time.Now())
	if err != nil {
		t.Fatalf("VerifyAndParse sha256 failed: %v", err)
	}
	if len(loaded.Sources) != 2 || len(loaded.Payload.AITellPatterns) != 1 {
		t.Fatalf("unexpected loaded pack: %#v", loaded)
	}

	// BLAKE3 support.
	b3Hex, _ := ComputeChecksum("blake3", payload)
	b3Bytes, _ := json.Marshal(PackEnvelope{
		PackID:    "core-seeds-b3",
		Version:   "1.0.0",
		Kind:      "catalog",
		Algorithm: "blake3",
		Checksum:  b3Hex,
		Payload:   payload,
	})
	if _, err := VerifyAndParse(b3Bytes, "local", time.Now()); err != nil {
		t.Fatalf("VerifyAndParse blake3 failed: %v", err)
	}

	// Tampered checksum rejected.
	badBytes, _ := json.Marshal(PackEnvelope{
		PackID:    "core-seeds",
		Version:   "1.0.0",
		Algorithm: "sha256",
		Checksum:  strings.Repeat("0", 64),
		Payload:   payload,
	})
	if _, err := VerifyAndParse(badBytes, "local", time.Now()); !domain.IsKind(err, domain.ErrKindValidationFailed) {
		t.Fatalf("expected checksum mismatch validation error, got %v", err)
	}

	// Unknown/executable field rejected.
	execPayload := []byte(`{"script":"rm -rf /"}`)
	execSum, _ := ComputeChecksum("sha256", execPayload)
	execBytes, _ := json.Marshal(PackEnvelope{
		PackID:    "evil-pack",
		Version:   "1.0.0",
		Algorithm: "sha256",
		Checksum:  execSum,
		Payload:   execPayload,
	})
	if _, err := VerifyAndParse(execBytes, "local", time.Now()); !domain.IsKind(err, domain.ErrKindValidationFailed) {
		t.Fatalf("expected executable field rejection, got %v", err)
	}
}
