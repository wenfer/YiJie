package web

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"
)

func gzBytes(t *testing.T, s string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write([]byte(s)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestSPAHandlerServesPrecompressedAndLegacyFallback(t *testing.T) {
	js := "console.log('hello yijie')\n"
	sub := fstest.MapFS{
		"index.html":       {Data: []byte("<html>index</html>")},
		"assets/app.js.gz": {Data: gzBytes(t, js)},
		"assets/logo.png":  {Data: []byte("PNGDATA")},
	}
	h := newSPAHandler(sub)

	// gzip client gets precompressed asset directly.
	req := httptest.NewRequest(http.MethodGet, "/assets/app.js", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("gzip client: code=%d enc=%q", rec.Code, rec.Header().Get("Content-Encoding"))
	}
	zr, err := gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatalf("response not gzip: %v", err)
	}
	plain, _ := io.ReadAll(zr)
	if string(plain) != js {
		t.Fatalf("gzip payload mismatch: %q", string(plain))
	}

	// Non-gzip client gets on-the-fly decompression when only .gz is embedded.
	req = httptest.NewRequest(http.MethodGet, "/assets/app.js", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Encoding") != "" {
		t.Fatalf("legacy client: code=%d enc=%q", rec.Code, rec.Header().Get("Content-Encoding"))
	}
	if rec.Body.String() != js {
		t.Fatalf("legacy payload mismatch: %q", rec.Body.String())
	}

	// Non-compressible raw asset still served as-is.
	req = httptest.NewRequest(http.MethodGet, "/assets/logo.png", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "PNGDATA" {
		t.Fatalf("raw asset: code=%d body=%q", rec.Code, rec.Body.String())
	}

	// SPA route falls back to raw index.html.
	req = httptest.NewRequest(http.MethodGet, "/library/123", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "<html>index</html>" {
		t.Fatalf("spa fallback: code=%d body=%q", rec.Code, rec.Body.String())
	}

	// Missing hashed asset must 404, not index.html.
	req = httptest.NewRequest(http.MethodGet, "/assets/stale-abc.js", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing asset: code=%d want 404", rec.Code)
	}
}
