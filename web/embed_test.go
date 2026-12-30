package web

import (
	"bytes"
	"compress/gzip"
	"io"
	"encoding/binary"
	"net/http"
	"net/http/httptest"
	"strconv"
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

func TestSPAHandlerSecurityHeadersCachingAndAcceptEncodingQZero(t *testing.T) {
	js := "console.log('cache-test')\n"
	html := "<html><body>yijie</body></html>"
	sub := fstest.MapFS{
		"index.html":          {Data: []byte(html)},
		"index.html.gz":       {Data: gzBytes(t, html)},
		"assets/app.js.gz":    {Data: gzBytes(t, js)},
		"assets/sub/chunk.js": {Data: []byte("export default 1")},
		"assets/logo.png":     {Data: []byte("PNGDATA")},
	}
	h := newSPAHandler(sub)

	// 1. Directory paths under /assets must never expose directory listings (always 404).
	for _, p := range []string{"/assets", "/assets/", "/assets/sub", "/assets/sub/"} {
		req := httptest.NewRequest(http.MethodGet, p, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("directory path %q: code=%d want 404 (body=%q)", p, rec.Code, rec.Body.String())
		}
	}

	// 2. Accept-Encoding with gzip;q=0 must NOT send gzip.
	for _, ae := range []string{
		"gzip;q=0",
		"gzip;q=0.0",
		"gzip;q=0.000",
		"br, gzip;q=0",
		"gzip;q=0, *;q=1",
		"*;q=0",
		"br, deflate",
	} {
		req := httptest.NewRequest(http.MethodGet, "/assets/app.js", nil)
		req.Header.Set("Accept-Encoding", ae)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("Accept-Encoding=%q: code=%d want 200", ae, rec.Code)
		}
		if rec.Header().Get("Content-Encoding") != "" {
			t.Fatalf("Accept-Encoding=%q unexpectedly received Content-Encoding=%q", ae, rec.Header().Get("Content-Encoding"))
		}
		if rec.Body.String() != js {
			t.Fatalf("Accept-Encoding=%q body mismatch: %q", ae, rec.Body.String())
		}
		if rec.Header().Get("Vary") != "Accept-Encoding" {
			t.Fatalf("Accept-Encoding=%q missing Vary: Accept-Encoding (got %q)", ae, rec.Header().Get("Vary"))
		}
	}

	// 3. Non-gzip variant of raw files (index.html, logo.png) must include Vary: Accept-Encoding.
	for _, p := range []string{"/", "/index.html", "/assets/logo.png"} {
		req := httptest.NewRequest(http.MethodGet, p, nil)
		req.Header.Set("Accept-Encoding", "gzip;q=0")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("non-gzip raw %q: code=%d want 200", p, rec.Code)
		}
		if rec.Header().Get("Content-Encoding") != "" {
			t.Fatalf("non-gzip raw %q unexpectedly gzip-encoded", p)
		}
		if rec.Header().Get("Vary") != "Accept-Encoding" {
			t.Fatalf("non-gzip raw %q missing Vary: Accept-Encoding", p)
		}
		if rec.Header().Get("ETag") == "" {
			t.Fatalf("non-gzip raw %q missing ETag", p)
		}
	}

	// 4. ETag & 304 Not Modified for both gzip and non-gzip variants, with distinct ETags.
	reqGz := httptest.NewRequest(http.MethodGet, "/assets/app.js", nil)
	reqGz.Header.Set("Accept-Encoding", "GZIP;q=0.8")
	recGz := httptest.NewRecorder()
	h.ServeHTTP(recGz, reqGz)
	etagGz := recGz.Header().Get("ETag")
	if recGz.Code != http.StatusOK || recGz.Header().Get("Content-Encoding") != "gzip" || etagGz == "" {
		t.Fatalf("gzip request failed: code=%d enc=%q etag=%q", recGz.Code, recGz.Header().Get("Content-Encoding"), etagGz)
	}

	reqPlain := httptest.NewRequest(http.MethodGet, "/assets/app.js", nil)
	recPlain := httptest.NewRecorder()
	h.ServeHTTP(recPlain, reqPlain)
	etagPlain := recPlain.Header().Get("ETag")
	if recPlain.Code != http.StatusOK || etagPlain == "" || etagPlain == etagGz {
		t.Fatalf("plain ETag must be non-empty and distinct from gzip ETag: plain=%q gz=%q", etagPlain, etagGz)
	}

	// Conditional GET with matching gzip ETag -> 304 Not Modified.
	req304Gz := httptest.NewRequest(http.MethodGet, "/assets/app.js", nil)
	req304Gz.Header.Set("Accept-Encoding", "gzip")
	req304Gz.Header.Set("If-None-Match", etagGz)
	rec304Gz := httptest.NewRecorder()
	h.ServeHTTP(rec304Gz, req304Gz)
	if rec304Gz.Code != http.StatusNotModified || rec304Gz.Body.Len() != 0 {
		t.Fatalf("expected 304 Not Modified for gzip ETag, got code=%d len=%d", rec304Gz.Code, rec304Gz.Body.Len())
	}
	if rec304Gz.Header().Get("ETag") != etagGz || rec304Gz.Header().Get("Vary") != "Accept-Encoding" {
		t.Fatalf("304 response missing ETag/Vary: etag=%q vary=%q", rec304Gz.Header().Get("ETag"), rec304Gz.Header().Get("Vary"))
	}

	// Conditional GET with matching plain ETag -> 304 Not Modified.
	req304Plain := httptest.NewRequest(http.MethodGet, "/assets/app.js", nil)
	req304Plain.Header.Set("If-None-Match", etagPlain)
	rec304Plain := httptest.NewRecorder()
	h.ServeHTTP(rec304Plain, req304Plain)
	if rec304Plain.Code != http.StatusNotModified || rec304Plain.Body.Len() != 0 {
		t.Fatalf("expected 304 Not Modified for plain ETag, got code=%d len=%d", rec304Plain.Code, rec304Plain.Body.Len())
	}
}

func TestSPAHandlerDecompressedHeadAnd304NoInflate(t *testing.T) {
	js := "console.log('head-304-test')\n"
	gz := gzBytes(t, js)
	sub := fstest.MapFS{
		"assets/app.js.gz": {Data: gz},
	}
	h := newSPAHandler(sub)

	// HEAD answers with metadata Content-Length and empty body without inflating.
	req := httptest.NewRequest(http.MethodHead, "/assets/app.js", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.Len() != 0 {
		t.Fatalf("HEAD code=%d len=%d want 200 empty", rec.Code, rec.Body.Len())
	}
	if got := rec.Header().Get("Content-Length"); got != strconv.Itoa(len(js)) {
		t.Fatalf("HEAD Content-Length=%q want %d", got, len(js))
	}
	etag := rec.Header().Get("ETag")
	if etag == "" {
		t.Fatal("HEAD missing ETag")
	}

	// Corrupt the deflate payload while keeping the gzip header/trailer (ISIZE).
	corrupt := append([]byte(nil), gz...)
	for i := 10; i < len(corrupt)-8; i++ {
		corrupt[i] ^= 0xff
	}
	// Sanity: trailer ISIZE still equals original length.
	if got := int(binary.LittleEndian.Uint32(corrupt[len(corrupt)-4:])); got != len(js) {
		t.Fatalf("test fixture trailer corrupted: %d", got)
	}
	sub2 := fstest.MapFS{"assets/app.js.gz": {Data: corrupt}}
	h2 := newSPAHandler(sub2)

	// HEAD must still succeed with zero decompression even for invalid deflate bytes.
	req = httptest.NewRequest(http.MethodHead, "/assets/app.js", nil)
	rec = httptest.NewRecorder()
	h2.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.Len() != 0 {
		t.Fatalf("corrupt-gz HEAD code=%d len=%d want 200 empty", rec.Code, rec.Body.Len())
	}
	if got := rec.Header().Get("Content-Length"); got != strconv.Itoa(len(js)) {
		t.Fatalf("corrupt-gz HEAD Content-Length=%q want %d", got, len(js))
	}
	etag2 := rec.Header().Get("ETag")
	req = httptest.NewRequest(http.MethodGet, "/assets/app.js", nil)
	rec = httptest.NewRecorder()
	req.Header.Set("If-None-Match", etag2)
	h2.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotModified || rec.Body.Len() != 0 {
		t.Fatalf("conditional GET code=%d len=%d want 304 empty", rec.Code, rec.Body.Len())
	}
	// Conditional HEAD also returns 304 without inflating.
	req = httptest.NewRequest(http.MethodHead, "/assets/app.js", nil)
	rec = httptest.NewRecorder()
	req.Header.Set("If-None-Match", etag2)
	h2.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotModified || rec.Body.Len() != 0 {
		t.Fatalf("conditional HEAD code=%d len=%d want 304 empty", rec.Code, rec.Body.Len())
	}
}
