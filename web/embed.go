package web

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"embed"
	"encoding/binary"
	"encoding/hex"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed all:dist
var distFS embed.FS

// Handler serves the embedded yijie Web Admin SPA with index.html fallback.
//
// 打包方案（配合 web/scripts/gzip.mjs）：
//   - 构建时为文本资源生成同路径 .gz 预压缩副本，并删除可压缩资源的原始副本，
//     避免二进制同时内嵌原始文件与 .gz 造成约 1.2–1.6MB 冗余（R-O2）；
//   - 客户端 Accept-Encoding 允许 gzip（遵守 q 权重，gzip;q=0 不发 gzip）且存在 .gz 时
//     直接回源预压缩产物（Content-Encoding: gzip），NAS 低功耗设备无需实时压缩；
//   - 不支持 gzip 的客户端：若原始文件仍在（index.html / 二进制资源）直接回源，
//     否则对预压缩 .gz 做极轻量实时解压兜底，兼容极老客户端；
//   - 所有静态响应统一输出 Vary: Accept-Encoding 与强 ETag（支持 If-None-Match 304），
//     并禁止目录清单暴露（如 /assets/ 返回 404）；
//   - 未知非资源路径回退 index.html（SPA）。
func Handler() http.Handler {
	sub, err := fs.Sub(distFS, "dist")
	if err != nil {
		return http.NotFoundHandler()
	}
	return newSPAHandler(sub)
}

type decompressedMeta struct {
	etag string
	size int64
}

func newSPAHandler(sub fs.FS) http.Handler {
	var etagCache sync.Map    // key: variantKey -> string ETag
	var decMetaCache sync.Map // key: "dec:"+path -> decompressedMeta

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rawPath := r.URL.Path
		clean := strings.TrimPrefix(path.Clean("/"+rawPath), "/")
		isDirReq := strings.HasSuffix(rawPath, "/") && rawPath != "/"
		if clean == "" {
			clean = "index.html"
		}

		// Never expose directory listings (e.g. /assets or /assets/).
		if clean == "assets" || strings.HasPrefix(clean, "assets/") {
			if isDirReq || !distFileExists(sub, clean) {
				http.NotFound(w, r)
				return
			}
		} else if isDirReq || !distFileExists(sub, clean) {
			// Missing static files with an explicit extension must return 404, not index.html.
			if !isDirReq && path.Ext(clean) != "" {
				http.NotFound(w, r)
				return
			}
			// Fallback to index.html for SPA routes.
			clean = "index.html"
		}

		if clean == "index.html" {
			w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
		}
		serveDistFile(w, r, sub, clean, &etagCache, &decMetaCache)
	})
}

func distFileExists(sub fs.FS, p string) bool {
	if p == "" || p == "." {
		return false
	}
	if info, err := fs.Stat(sub, p); err == nil && !info.IsDir() {
		return true
	}
	if info, err := fs.Stat(sub, p+".gz"); err == nil && !info.IsDir() {
		return true
	}
	return false
}

func serveDistFile(w http.ResponseWriter, r *http.Request, sub fs.FS, p string, etags, decMeta *sync.Map) {
	// Always advertise Vary: Accept-Encoding on both gzip and non-gzip variants
	// so intermediate/browser caches never serve the wrong representation.
	w.Header().Set("Vary", "Accept-Encoding")

	// 预压缩直出：Accept-Encoding 允许 gzip 且存在同名 .gz
	if acceptsGzip(r) && servePrecompressed(w, r, sub, p, etags) {
		return
	}
	if serveRawFile(w, r, sub, p, etags) {
		return
	}
	// 仅内嵌 .gz 的可压缩资源：为不支持 gzip 的客户端实时解压兜底。
	if serveDecompressed(w, r, sub, p, etags, decMeta) {
		return
	}
	http.NotFound(w, r)
}

func serveRawFile(w http.ResponseWriter, r *http.Request, sub fs.FS, p string, etags *sync.Map) bool {
	info, err := fs.Stat(sub, p)
	if err != nil || info.IsDir() {
		return false
	}
	f, err := sub.Open(p)
	if err != nil {
		return false
	}
	defer f.Close()
	data, err := io.ReadAll(f)
	if err != nil {
		return false
	}
	w.Header().Set("Content-Type", contentTypeFor(p))
	w.Header().Set("ETag", cachedETag(etags, "raw:"+p, data, ""))
	http.ServeContent(w, r, path.Base(p), time.Time{}, bytes.NewReader(data))
	return true
}

func servePrecompressed(w http.ResponseWriter, r *http.Request, sub fs.FS, p string, etags *sync.Map) bool {
	info, err := fs.Stat(sub, p+".gz")
	if err != nil || info.IsDir() {
		return false
	}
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
	w.Header().Set("ETag", cachedETag(etags, "gz:"+p, data, "gzip"))
	http.ServeContent(w, r, path.Base(p), time.Time{}, bytes.NewReader(data))
	return true
}

func serveDecompressed(w http.ResponseWriter, r *http.Request, sub fs.FS, p string, etags, decMeta *sync.Map) bool {
	info, err := fs.Stat(sub, p+".gz")
	if err != nil || info.IsDir() {
		return false
	}
	gz, gzErr := sub.Open(p + ".gz")
	if gzErr != nil {
		return false
	}
	gzData, readErr := io.ReadAll(gz)
	_ = gz.Close()
	if readErr != nil {
		return false
	}
	metaKey := "dec:" + p
	var meta decompressedMeta
	if decMeta != nil {
		if v, ok := decMeta.Load(metaKey); ok {
			meta = v.(decompressedMeta)
		}
	}
	if meta.etag == "" {
		// The gzip trailer stores the uncompressed ISIZE; enough for HEAD
		// Content-Length without inflating the stream. Omit the gzip variant
		// suffix so the decompressed ETag stays distinct from the gzip one.
		meta.etag = cachedETag(etags, metaKey, gzData, "")
		if len(gzData) >= 4 {
			meta.size = int64(binary.LittleEndian.Uint32(gzData[len(gzData)-4:]))
		}
		if decMeta != nil {
			decMeta.Store(metaKey, meta)
		}
	}

	w.Header().Set("Content-Type", contentTypeFor(p))
	w.Header().Set("ETag", meta.etag)

	// Conditional 304 and HEAD never need the decompressed body; answer them
	// directly from metadata so low-power NAS devices do not inflate assets.
	if etagMatches(r.Header.Get("If-None-Match"), meta.etag) {
		w.WriteHeader(http.StatusNotModified)
		return true
	}
	if r.Method == http.MethodHead {
		w.Header().Set("Content-Length", strconv.FormatInt(meta.size, 10))
		w.WriteHeader(http.StatusOK)
		return true
	}

	zr, zErr := gzip.NewReader(bytes.NewReader(gzData))
	if zErr != nil {
		return false
	}
	defer zr.Close()
	data, readErr := io.ReadAll(zr)
	if readErr != nil {
		return false
	}
	http.ServeContent(w, r, path.Base(p), time.Time{}, bytes.NewReader(data))
	return true
}

// etagMatches implements the weak comparison used by If-None-Match.
func etagMatches(header, etag string) bool {
	if header == "" {
		return false
	}
	for _, candidate := range strings.Split(header, ",") {
		candidate = strings.TrimSpace(candidate)
		if candidate == "*" {
			return true
		}
		candidate = strings.TrimPrefix(candidate, "W/")
		target := strings.TrimPrefix(etag, "W/")
		if candidate == target {
			return true
		}
	}
	return false
}

func cachedETag(cache *sync.Map, key string, data []byte, encoding string) string {
	if cache != nil {
		if v, ok := cache.Load(key); ok {
			return v.(string)
		}
	}
	sum := sha256.Sum256(data)
	tag := hex.EncodeToString(sum[:16])
	if encoding != "" {
		tag = `"` + tag + `-` + encoding + `"`
	} else {
		tag = `"` + tag + `"`
	}
	if cache != nil {
		cache.Store(key, tag)
	}
	return tag
}

func contentTypeFor(p string) string {
	ct := mime.TypeByExtension(path.Ext(p))
	if ct == "" {
		ct = "application/octet-stream"
	}
	return ct
}

// acceptsGzip evaluates Accept-Encoding per RFC 9110 §12.5.3 quality values:
// explicit gzip;q=0 rejects gzip even if * is present; malformed q values are treated as 0.
func acceptsGzip(r *http.Request) bool {
	var (
		hasGzip bool
		gzipQ   float64
		hasStar bool
		starQ   float64
	)
	for _, hdr := range r.Header.Values("Accept-Encoding") {
		for _, part := range strings.Split(hdr, ",") {
			segs := strings.Split(part, ";")
			coding := strings.ToLower(strings.TrimSpace(segs[0]))
			if coding != "gzip" && coding != "*" {
				continue
			}
			q := 1.0
			for _, param := range segs[1:] {
				kv := strings.SplitN(strings.TrimSpace(param), "=", 2)
				if len(kv) != 2 || !strings.EqualFold(strings.TrimSpace(kv[0]), "q") {
					continue
				}
				v, err := strconv.ParseFloat(strings.TrimSpace(kv[1]), 64)
				if err != nil || v < 0 || v > 1 {
					q = 0
				} else {
					q = v
				}
				break
			}
			if coding == "gzip" {
				hasGzip = true
				gzipQ = q
			} else {
				hasStar = true
				starQ = q
			}
		}
	}
	if hasGzip {
		return gzipQ > 0
	}
	if hasStar {
		return starQ > 0
	}
	return false
}
