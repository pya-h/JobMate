package domain_test

import (
	"errors"
	"testing"

	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/testkit"
)

func TestMain(m *testing.M) {
	testkit.VerifyNoLeaks(m)
}

func TestErrorTaxonomyDistinguishesKinds(t *testing.T) {
	notFound := domain.NewError(domain.ErrKindNotFound, "store.FindUser", "missing user", domain.ErrNotFound)
	transport := domain.NewError(domain.ErrKindTransport, "store.FindUser", "dial failed", errors.New("connection refused"))

	if !errors.Is(notFound, domain.ErrNotFound) {
		t.Fatalf("expected notFound to match ErrNotFound")
	}
	if errors.Is(transport, domain.ErrNotFound) {
		t.Fatalf("transport error must not match ErrNotFound")
	}
	if !domain.IsKind(transport, domain.ErrKindTransport) {
		t.Fatalf("expected IsKind(ErrKindTransport) to be true")
	}
	if domain.IsKind(notFound, domain.ErrKindRateLimited) {
		t.Fatalf("notFound must not match ErrKindRateLimited")
	}
}
