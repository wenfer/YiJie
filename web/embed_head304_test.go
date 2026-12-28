package web

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"testing/fstest"
)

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

func gzipLen(t *testing.T, s string) int {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	_, _ = zw.Write([]byte(s))
	_ = zw.Close()
	return buf.Len()
}
