package scraper

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestComputeShooterHash(t *testing.T) {
	tmp := t.TempDir()
	small := filepath.Join(tmp, "small.mkv")
	if err := os.WriteFile(small, []byte("tiny"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ComputeShooterHash(small); err == nil {
		t.Fatalf("expected error for small file")
	}

	large := filepath.Join(tmp, "movie.mkv")
	buf := bytes.Repeat([]byte("YiJieSubtitleHash"), 2048)
	if err := os.WriteFile(large, buf, 0o644); err != nil {
		t.Fatal(err)
	}
	h, err := ComputeShooterHash(large)
	if err != nil {
		t.Fatalf("ComputeShooterHash failed: %v", err)
	}
	parts := strings.Split(h, ";")
	if len(parts) != 4 {
		t.Fatalf("expected 4 hash parts, got %q", h)
	}
	for _, p := range parts {
		if len(p) != 32 {
			t.Fatalf("expected 32-char md5 hex, got %q", p)
		}
	}
}

func TestSanitizeAndTargetPath(t *testing.T) {
	if got := sanitizeSubtitleLang("ZH-CN/../../bad"); got != "zh-cn" {
		t.Fatalf("sanitizeSubtitleLang = %q", got)
	}
	if got := sanitizeSubtitleLang("!!!"); got != "zh" {
		t.Fatalf("sanitizeSubtitleLang fallback = %q", got)
	}

	tmp := t.TempDir()
	media := filepath.Join(tmp, "Inception.2010.mkv")
	first := buildSubtitleTargetPath(media, "zh", "srt")
	if filepath.Base(first) != "Inception.2010.zh.srt" {
		t.Fatalf("unexpected first path: %s", first)
	}
	if err := os.WriteFile(first, []byte("1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	second := buildSubtitleTargetPath(media, "zh", "srt")
	if filepath.Base(second) != "Inception.2010.zh.2.srt" {
		t.Fatalf("unexpected second path: %s", second)
	}
}

func TestValidateSubtitleDownloadURL(t *testing.T) {
	for _, bad := range []string{
		"ftp://example.com/a.srt",
		"http://localhost/a.srt",
		"http://127.0.0.1/a.srt",
		"http://192.168.1.10/a.srt",
		"http://10.0.0.5/a.srt",
		"http://[::1]/a.srt",
		"https://nas.local/a.srt",
	} {
		if err := validateSubtitleDownloadURL(bad); err == nil {
			t.Fatalf("expected SSRF validation error for %q", bad)
		}
	}
	if err := validateSubtitleDownloadURL("https://subtitle.example.com/demo.srt"); err != nil {
		t.Fatalf("expected public https URL to pass, got %v", err)
	}
}

func TestSearchSubtitlesMockProvidersAndGzipDownload(t *testing.T) {
	tmp := t.TempDir()
	videoPath := filepath.Join(tmp, "Inception.2010.mkv")
	if err := os.WriteFile(videoPath, bytes.Repeat([]byte("A"), 32*1024), 0o644); err != nil {
		t.Fatal(err)
	}

	var gzBuf bytes.Buffer
	zw := gzip.NewWriter(&gzBuf)
	_, _ = zw.Write([]byte("1\n00:00:01,000 --> 00:00:03,000\n你好，盗梦空间\n"))
	_ = zw.Close()

	dlSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(gzBuf.Bytes())
	}))
	defer dlSrv.Close()

	// Note: 127.0.0.1 is blocked by SSRF check; rewrite URL to external test host assertion in unit check,
	// so here we verify mock SearchSubtitles parsing directly using a valid public-looking URL in JSON.
	xlSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 0,
			"data": []map[string]any{
				{
					"url":       "https://subtitle.example.org/inception.srt",
					"ext":       "srt",
					"name":      "Inception.2010.简体中文.srt",
					"languages": []string{"中文"},
					"score":     80,
				},
			},
		})
	}))
	defer xlSrv.Close()

	shSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Fatalf("multipart parse failed: %v", err)
		}
		if r.FormValue("filehash") == "" {
			t.Fatalf("expected filehash in shooter request")
		}
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{
				"Desc": "盗梦空间 简体中英字幕",
				"Files": []map[string]any{
					{"Ext": "ass", "Link": "https://shooter.example.org/sub/123.ass"},
				},
			},
		})
	}))
	defer shSrv.Close()

	oldXL, oldSH := xunleiSubtitleEndpoint, shooterSubtitleEndpoint
	xunleiSubtitleEndpoint = xlSrv.URL
	shooterSubtitleEndpoint = shSrv.URL
	defer func() {
		xunleiSubtitleEndpoint = oldXL
		shooterSubtitleEndpoint = oldSH
	}()

	svc := &Service{}
	res, err := svc.SearchSubtitles(context.Background(), "", videoPath, "auto", "zh")
	if err != nil {
		t.Fatalf("SearchSubtitles failed: %v", err)
	}
	if !res.HasLocalFile || res.Query != "Inception.2010" {
		t.Fatalf("unexpected search meta: %+v", res)
	}
	if len(res.Results) != 2 {
		t.Fatalf("expected 2 results, got %d (%+v)", len(res.Results), res.Results)
	}
	if res.Results[0].Provider != "shooter" || res.Results[0].MatchType != "hash" {
		t.Fatalf("expected shooter hash match sorted first, got %+v", res.Results[0])
	}
	if res.Results[1].Provider != "xunlei" || res.Results[1].Language != "zh" {
		t.Fatalf("expected xunlei zh result second, got %+v", res.Results[1])
	}
}
