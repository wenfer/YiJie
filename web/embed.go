package web

import (
	"bytes"
	"embed"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strings"
	"time"
)

//go:embed all:dist
var distFS embed.FS

// Handler serves the embedded yijie Web Admin SPA with index.html fallback.
//
// 打包方案（配合 web/scripts/gzip.mjs）：
//   - 构建时为文本资源生成同路径 .gz 预压缩副本；
//   - 客户端 Accept-Encoding 含 gzip 且存在 .gz 时直接回源预压缩产物
//     （Content-Encoding: gzip），NAS 低功耗设备无需实时压缩；
//   - 无 .gz 或客户端不接受 gzip 时回退原始文件；未知路径回退 index.html（SPA）。
func Handler() http.Handler {
	sub, err := fs.Sub(distFS, "dist")
	if err != nil {
		return http.NotFoundHandler()
	}
	fileServer := http.FileServer(http.FS(sub))

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(r.URL.Path, "/")
		if p == "" {
			p = "index.html"
		}
		if _, statErr := fs.Stat(sub, p); statErr != nil {
			// Missing static assets (e.g. stale hashed JS chunks after upgrade) must return 404, not index.html.
			if strings.HasPrefix(p, "assets/") || path.Ext(p) != "" {
				http.NotFound(w, r)
				return
			}
			// Fallback to index.html for SPA routes.
			p = "index.html"
		}
		if p == "index.html" {
			w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
		}
		serveDistFile(w, r, sub, p, fileServer)
	})
}

func serveDistFile(w http.ResponseWriter, r *http.Request, sub fs.FS, p string, fileServer http.Handler) {
	// 预压缩直出：Accept-Encoding 含 gzip 且存在同名 .gz
	if acceptsGzip(r) {
		if gz, gzErr := sub.Open(p + ".gz"); gzErr == nil {
			data, readErr := io.ReadAll(gz)
			_ = gz.Close()
			if readErr == nil {
				ct := mime.TypeByExtension(path.Ext(p))
				if ct == "" {
					ct = "application/octet-stream"
				}
				w.Header().Set("Content-Type", ct)
				w.Header().Set("Content-Encoding", "gzip")
				w.Header().Set("Vary", "Accept-Encoding")
				http.ServeContent(w, r, path.Base(p), time.Time{}, bytes.NewReader(data))
				return
			}
		}
	}

	if p == "index.html" {
		r2 := r.Clone(r.Context())
		r2.URL.Path = "/"
		fileServer.ServeHTTP(w, r2)
		return
	}
	fileServer.ServeHTTP(w, r)
}

func acceptsGzip(r *http.Request) bool {
	for _, part := range strings.Split(r.Header.Get("Accept-Encoding"), ",") {
		if strings.TrimSpace(strings.SplitN(part, ";", 2)[0]) == "gzip" {
			return true
		}
	}
	return false
}
