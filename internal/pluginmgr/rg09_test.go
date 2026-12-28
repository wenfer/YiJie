package pluginmgr

import (
	"errors"
	"strings"
	"testing"

	"yijie/internal/kernel"
	"yijie/sdk/pluginv2"
)

func TestCanonicalKeysFromExternalIDDoesNotGuessCrossSiteIDs(t *testing.T) {
	keys := canonicalKeysFromExternalID("opaque-id-12345")
	if keys.TMDB != "" || keys.Douban != "" || keys.Bangumi != "" || keys.IMDB != "" {
		t.Fatalf("opaque external id must not populate cross-site keys: %+v", keys)
	}
	if keys.Extra["external_id"] != "opaque-id-12345" {
		t.Fatalf("raw external_id must be kept in Extra, got %+v", keys.Extra)
	}
	for _, tc := range []struct {
		in, tmdb, douban, bangumi, imdb string
	}{
		{"tmdb:123", "123", "", "", ""},
		{"douban:456", "", "456", "", ""},
		{"bangumi:789", "", "", "789", ""},
		{"imdb:tt0133093", "", "", "", "tt0133093"},
		{"tt0133093", "", "", "", "tt0133093"},
	} {
		k := canonicalKeysFromExternalID(tc.in)
		if k.TMDB != tc.tmdb || k.Douban != tc.douban || k.Bangumi != tc.bangumi || k.IMDB != tc.imdb {
			t.Errorf("%s -> %+v", tc.in, k)
		}
	}
}

func TestMapTransferStateUnknownIsDiagnosticFailure(t *testing.T) {
	if st, ok := mapTransferState(pluginv2.TransferStateRunning); !ok || st != kernel.AcqStateRunning {
		t.Fatalf("running mapping broken: %v %v", st, ok)
	}
	if st, ok := mapTransferState("paused-by-upstream"); ok || st != kernel.AcqStateFailed {
		t.Fatalf("unknown state must map to failed with ok=false, got %v %v", st, ok)
	}
}

func TestSanitizeRPCErrorPreservesRateLimitedAndRedacts(t *testing.T) {
	err := errors.New("429 too many requests https://cdn.example.com/file?token=TOPSECRET")
	wrapped := sanitizeRPCError(err)
	if !errors.Is(wrapped, kernel.ErrRateLimited) {
		t.Fatalf("expected ErrRateLimited preserved, got %v", wrapped)
	}
	if strings.Contains(wrapped.Error(), "TOPSECRET") {
		t.Fatalf("sensitive query token leaked: %v", wrapped)
	}
	plain := sanitizeRPCError(errors.New("bad request"))
	if errors.Is(plain, kernel.ErrRateLimited) {
		t.Fatalf("plain error must not be classified rate limited: %v", plain)
	}
}
