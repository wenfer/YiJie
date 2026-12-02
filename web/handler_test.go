package web

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// findAssetPath 在嵌入产物中找一个真实 JS 资源（带 hash 文件名），
// 用于验证预压缩直出路径。
func findAssetPath(t *testing.T) string {
	t.Helper()
	sub, err := fs.Sub(distFS, "dist")
	if err != nil {
		t.Fatal(err)
	}
	found := ""
	fs.WalkDir(sub, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if strings.HasSuffix(p, ".js") && strings.Contains(p, "assets/") {
			found = p
		}
		return nil
	})
	if found == "" {
		t.Skip("no js asset in dist")
	}
	return found
}

func TestHandlerGzipAndFallback(t *testing.T) {
	h := Handler()

	// 1) JS 资源带 Accept-Encoding：应返回 gzip 编码（存在预压缩副本）
	asset := findAssetPath(t)
	req := httptest.NewRequest(http.MethodGet, "/"+asset, nil)
	req.Header.Set("Accept-Encoding", "gzip, deflate, br")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("asset: status = %d", rec.Code)
	}
	if enc := rec.Header().Get("Content-Encoding"); enc != "gzip" {
		t.Errorf("asset %s: Content-Encoding = %q, want gzip", asset, enc)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "javascript") {
		t.Errorf("asset: Content-Type = %q", ct)
	}
	if vary := rec.Header().Get("Vary"); !strings.Contains(vary, "Accept-Encoding") {
		t.Errorf("asset: Vary = %q", vary)
	}

	// 2) 同一资源、不带 Accept-Encoding：应回退原始文件（非 gzip）
	req2 := httptest.NewRequest(http.MethodGet, "/"+asset, nil)
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("asset raw: status = %d", rec2.Code)
	}
	if enc := rec2.Header().Get("Content-Encoding"); enc == "gzip" {
		t.Errorf("asset raw: unexpected Content-Encoding gzip")
	}

	// 3) index.html：无论是否带 gzip 头都应 200 且为 HTML（体积小，不生成 .gz）
	req3 := httptest.NewRequest(http.MethodGet, "/", nil)
	req3.Header.Set("Accept-Encoding", "gzip")
	rec3 := httptest.NewRecorder()
	h.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusOK || !strings.Contains(rec3.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("index: status = %d, ct = %q", rec3.Code, rec3.Header().Get("Content-Type"))
	}

	// 4) SPA 未知路径：应回退 index.html
	req4 := httptest.NewRequest(http.MethodGet, "/some/spa/route", nil)
	rec4 := httptest.NewRecorder()
	h.ServeHTTP(rec4, req4)
	if rec4.Code != http.StatusOK || !strings.Contains(rec4.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("spa fallback: status = %d, ct = %q", rec4.Code, rec4.Header().Get("Content-Type"))
	}
}
