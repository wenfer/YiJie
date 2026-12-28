package web

import (
	"bytes"
	"compress/gzip"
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
//   - 构建时为文本资源生成同路径 .gz 预压缩副本，并删除可压缩资源的原始副本，
//     避免二进制同时内嵌原始文件与 .gz 造成约 1.2–1.6MB 冗余（R-O2）；
//   - 客户端 Accept-Encoding 含 gzip 且存在 .gz 时直接回源预压缩产物
//     （Content-Encoding: gzip），NAS 低功耗设备无需实时压缩；
//   - 不支持 gzip 的客户端：若原始文件仍在（index.html / 二进制资源）直接回源，
//     否则对预压缩 .gz 做极轻量实时解压兜底，兼容极老客户端；
//   - 未知路径回退 index.html（SPA）。
func Handler() http.Handler {
	sub, err := fs.Sub(distFS, "dist")
	if err != nil {
		return http.NotFoundHandler()
	}
	return newSPAHandler(sub)
}

func newSPAHandler(sub fs.FS) http.Handler {
	fileServer := http.FileServer(http.FS(sub))

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(r.URL.Path, "/")
		if p == "" {
			p = "index.html"
		}
		if !distFileExists(sub, p) {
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

func distFileExists(sub fs.FS, p string) bool {
	if _, err := fs.Stat(sub, p); err == nil {
		return true
	}
	if _, err := fs.Stat(sub, p+".gz"); err == nil {
		return true
	}
	return false
}

func serveDistFile(w http.ResponseWriter, r *http.Request, sub fs.FS, p string, fileServer http.Handler) {
	_, rawErr := fs.Stat(sub, p)
	// 预压缩直出：Accept-Encoding 含 gzip 且存在同名 .gz
	if acceptsGzip(r) && servePrecompressed(w, r, sub, p) {
		return
	}
	if rawErr == nil {
		if p == "index.html" {
			r2 := r.Clone(r.Context())
			r2.URL.Path = "/"
			fileServer.ServeHTTP(w, r2)
			return
		}
		fileServer.ServeHTTP(w, r)
		return
	}
	// 仅内嵌 .gz 的可压缩资源：为不支持 gzip 的客户端实时解压兜底。
	if serveDecompressed(w, r, sub, p) {
		return
	}
	http.NotFound(w, r)
}

func servePrecompressed(w http.ResponseWriter, r *http.Request, sub fs.FS, p string) bool {
	gz, gzErr := sub.Open(p + ".gz")
	if gzErr != nil {
		return false
	}
	defer gz.Close()
	data, readErr := io.ReadAll(gz)
	if readErr != nil {
		return false
	}
	w.Header().Set("Content-Type", contentTypeFor(p))
	w.Header().Set("Content-Encoding", "gzip")
	w.Header().Set("Vary", "Accept-Encoding")
	http.ServeContent(w, r, path.Base(p), time.Time{}, bytes.NewReader(data))
	return true
}

func serveDecompressed(w http.ResponseWriter, r *http.Request, sub fs.FS, p string) bool {
	gz, gzErr := sub.Open(p + ".gz")
	if gzErr != nil {
		return false
	}
	defer gz.Close()
	zr, zErr := gzip.NewReader(gz)
	if zErr != nil {
		return false
	}
	defer zr.Close()
	data, readErr := io.ReadAll(zr)
	if readErr != nil {
		return false
	}
	w.Header().Set("Content-Type", contentTypeFor(p))
	w.Header().Set("Vary", "Accept-Encoding")
	http.ServeContent(w, r, path.Base(p), time.Time{}, bytes.NewReader(data))
	return true
}

func contentTypeFor(p string) string {
	ct := mime.TypeByExtension(path.Ext(p))
	if ct == "" {
		ct = "application/octet-stream"
	}
	return ct
}

func acceptsGzip(r *http.Request) bool {
	for _, part := range strings.Split(r.Header.Get("Accept-Encoding"), ",") {
		if strings.TrimSpace(strings.SplitN(part, ";", 2)[0]) == "gzip" {
			return true
		}
	}
	return false
}
