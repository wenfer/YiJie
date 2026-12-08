package adminapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"yijie/internal/discover"
)

var reDiscoverDigits = regexp.MustCompile(`^\d+$`)

func discoverScopeFromRequest(r *http.Request) discover.UserScope {
	sess := currentAdminSession(r)
	if sess == nil {
		return discover.UserScope{}
	}
	return discover.UserScope{
		UserID:            sess.User.ID,
		AllowAllLibraries: sess.User.IsAdmin() || sess.User.AllowAllLibraries,
		AllowedLibraryIDs: sess.User.AllowedLibraryIDs,
	}
}

func (s *Server) handleDiscoverStatus(w http.ResponseWriter, r *http.Request) {
	if s.discover == nil {
		writeErr(w, http.StatusNotImplemented, "发现服务未启用")
		return
	}
	writeJSON(w, http.StatusOK, s.discover.Status())
}

func (s *Server) handleDiscoverHome(w http.ResponseWriter, r *http.Request) {
	if s.discover == nil {
		writeErr(w, http.StatusNotImplemented, "发现服务未启用")
		return
	}
	q := r.URL.Query()
	mediaType := q.Get("media_type")
	hideInLibrary := q.Get("hide_in_library") == "1" || strings.EqualFold(q.Get("hide_in_library"), "true")

	res, err := s.discover.Home(r.Context(), discoverScopeFromRequest(r), mediaType, hideInLibrary)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleDiscoverRefreshSection(w http.ResponseWriter, r *http.Request) {
	if s.discover == nil {
		writeErr(w, http.StatusNotImplemented, "发现服务未启用")
		return
	}
	sectionID := strings.TrimSpace(r.PathValue("sectionId"))
	if sectionID == "" {
		writeErr(w, http.StatusBadRequest, "缺少栏目 ID")
		return
	}
	var req discover.RefreshSectionRequest
	if r.Body != nil {
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10)).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, "请求格式错误")
			return
		}
	}
	res, err := s.discover.RefreshSection(r.Context(), discoverScopeFromRequest(r), sectionID, req)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleDiscoverSearch(w http.ResponseWriter, r *http.Request) {
	if s.discover == nil {
		writeErr(w, http.StatusNotImplemented, "发现服务未启用")
		return
	}
	q := r.URL.Query()
	parseIntParam := func(name string) int {
		v, _ := strconv.Atoi(strings.TrimSpace(q.Get(name)))
		return v
	}
	sq := discover.SearchQuery{
		Q:             q.Get("q"),
		MediaType:     q.Get("media_type"),
		Genre:         q.Get("genre"),
		YearFrom:      parseIntParam("year_from"),
		YearTo:        parseIntParam("year_to"),
		Sort:          strings.ToLower(strings.TrimSpace(q.Get("sort"))),
		HideInLibrary: q.Get("hide_in_library") == "1" || strings.EqualFold(q.Get("hide_in_library"), "true"),
		Page:          parseIntParam("page"),
		PageSize:      parseIntParam("page_size"),
	}
	switch sq.Sort {
	case "", "recommended", "rating", "newest", "trending":
	default:
		sq.Sort = "recommended"
	}

	res, err := s.discover.Search(r.Context(), discoverScopeFromRequest(r), sq)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleDiscoverDetail(w http.ResponseWriter, r *http.Request) {
	if s.discover == nil {
		writeErr(w, http.StatusNotImplemented, "发现服务未启用")
		return
	}
	provider := strings.ToLower(strings.TrimSpace(r.PathValue("provider")))
	mediaType := strings.ToLower(strings.TrimSpace(r.PathValue("mediaType")))
	id := strings.TrimSpace(r.PathValue("id"))

	isPluginProvider := strings.HasPrefix(provider, "plugin:") && len(provider) > len("plugin:")
	if provider != "tmdb" && provider != "douban" && !isPluginProvider {
		writeErr(w, http.StatusBadRequest, "不支持的数据源")
		return
	}
	if mediaType != "movie" && mediaType != "tv" {
		writeErr(w, http.StatusBadRequest, "不支持的媒体类型")
		return
	}
	if isPluginProvider {
		if id == "" || len(id) > 128 || strings.ContainsAny(id, " \t\r\n/\\") {
			writeErr(w, http.StatusBadRequest, "无效的条目编号")
			return
		}
	} else if !reDiscoverDigits.MatchString(id) {
		writeErr(w, http.StatusBadRequest, "无效的条目编号")
		return
	}

	detail, err := s.discover.Detail(r.Context(), discoverScopeFromRequest(r), provider, mediaType, id)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, detail)
}

func (s *Server) handleDiscoverSubmitFeedback(w http.ResponseWriter, r *http.Request) {
	if s.discover == nil {
		writeErr(w, http.StatusNotImplemented, "发现服务未启用")
		return
	}
	sess := currentAdminSession(r)
	if sess == nil {
		writeErr(w, http.StatusUnauthorized, "未登录")
		return
	}
	var req discover.FeedbackRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	if err := s.discover.SubmitFeedback(r.Context(), sess.User.ID, req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleDiscoverDeleteFeedback(w http.ResponseWriter, r *http.Request) {
	if s.discover == nil {
		writeErr(w, http.StatusNotImplemented, "发现服务未启用")
		return
	}
	sess := currentAdminSession(r)
	if sess == nil {
		writeErr(w, http.StatusUnauthorized, "未登录")
		return
	}
	key := strings.TrimSpace(r.URL.Query().Get("canonical_key"))
	if key == "" {
		writeErr(w, http.StatusBadRequest, "缺少 canonical_key 参数")
		return
	}
	if err := s.discover.DeleteFeedback(r.Context(), sess.User.ID, key); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleDiscoverListFavorites(w http.ResponseWriter, r *http.Request) {
	if s.discover == nil {
		writeErr(w, http.StatusNotImplemented, "发现服务未启用")
		return
	}
	q := r.URL.Query()
	parseIntParam := func(name string) int {
		v, _ := strconv.Atoi(strings.TrimSpace(q.Get(name)))
		return v
	}
	fq := discover.FavoritesQuery{
		MediaType:        q.Get("media_type"),
		Q:                q.Get("q"),
		IncludeInLibrary: q.Get("include_in_library") == "1" || strings.EqualFold(q.Get("include_in_library"), "true"),
		Page:             parseIntParam("page"),
		PageSize:         parseIntParam("page_size"),
	}
	res, err := s.discover.ListFavorites(r.Context(), discoverScopeFromRequest(r), fq)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleDiscoverAddFavorite(w http.ResponseWriter, r *http.Request) {
	if s.discover == nil {
		writeErr(w, http.StatusNotImplemented, "发现服务未启用")
		return
	}
	sess := currentAdminSession(r)
	if sess == nil {
		writeErr(w, http.StatusUnauthorized, "未登录")
		return
	}
	var req discover.FavoriteRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	if err := s.discover.AddFavorite(r.Context(), sess.User.ID, req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleDiscoverRemoveFavorite(w http.ResponseWriter, r *http.Request) {
	if s.discover == nil {
		writeErr(w, http.StatusNotImplemented, "发现服务未启用")
		return
	}
	sess := currentAdminSession(r)
	if sess == nil {
		writeErr(w, http.StatusUnauthorized, "未登录")
		return
	}
	key := strings.TrimSpace(r.URL.Query().Get("canonical_key"))
	if key == "" {
		writeErr(w, http.StatusBadRequest, "缺少 canonical_key 参数")
		return
	}
	if err := s.discover.RemoveFavorite(r.Context(), sess.User.ID, key); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleDiscoverImage(w http.ResponseWriter, r *http.Request) {
	if s.discover == nil || s.discover.ImageProxy() == nil {
		writeErr(w, http.StatusNotImplemented, "图片代理未启用")
		return
	}
	q := r.URL.Query()
	res, err := s.discover.ImageProxy().Fetch(
		r.Context(),
		q.Get("provider"),
		q.Get("size"),
		q.Get("path"),
		q.Get("url"),
	)
	if err != nil {
		var pErr *discover.ImageProxyError
		if errors.As(err, &pErr) {
			writeErr(w, pErr.Status, pErr.Message)
			return
		}
		writeErr(w, http.StatusBadGateway, "图片加载失败")
		return
	}
	w.Header().Set("Content-Type", res.ContentType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'")
	w.Header().Set("Cache-Control", "private, max-age=604800, immutable")
	w.Header().Set("Content-Length", strconv.Itoa(len(res.Data)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(res.Data)
}
