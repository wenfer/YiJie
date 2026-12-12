package adminapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"yijie/internal/delivery"
	"yijie/internal/livetv"
	"yijie/internal/telemetry"
)

func (s *Server) handleListLiveSources(w http.ResponseWriter, r *http.Request) {
	if s.livetv == nil {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	list, err := s.livetv.ListSources(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleCreateLiveSource(w http.ResponseWriter, r *http.Request) {
	if s.livetv == nil {
		writeErr(w, http.StatusNotImplemented, "直播源服务未挂载")
		return
	}
	var req livetv.SourceInput
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	src, syncRes, syncErr := s.livetv.CreateSource(r.Context(), req)
	if src == nil && syncErr != nil {
		writeErr(w, http.StatusBadRequest, syncErr.Error())
		return
	}
	resp := map[string]any{
		"source": src,
		"sync":   syncRes,
	}
	if syncErr != nil {
		resp["sync_error"] = syncErr.Error()
	}
	writeJSON(w, http.StatusCreated, resp)
}

func (s *Server) handleUpdateLiveSource(w http.ResponseWriter, r *http.Request) {
	if s.livetv == nil {
		writeErr(w, http.StatusNotImplemented, "直播源服务未挂载")
		return
	}
	var req livetv.SourceInput
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	src, err := s.livetv.UpdateSource(r.Context(), r.PathValue("id"), req)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, src)
}

func (s *Server) handleDeleteLiveSource(w http.ResponseWriter, r *http.Request) {
	if s.livetv == nil {
		writeErr(w, http.StatusNotImplemented, "直播源服务未挂载")
		return
	}
	if err := s.livetv.DeleteSource(r.Context(), r.PathValue("id")); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleSyncLiveSource(w http.ResponseWriter, r *http.Request) {
	if s.livetv == nil {
		writeErr(w, http.StatusNotImplemented, "直播源服务未挂载")
		return
	}
	res, err := s.livetv.SyncSource(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleListLiveChannels(w http.ResponseWriter, r *http.Request) {
	if s.livetv == nil {
		writeJSON(w, http.StatusOK, map[string]any{"items": []any{}, "total": 0, "limit": 50, "offset": 0, "groups": []string{}})
		return
	}
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit <= 0 {
		limit = 50
	}
	offset, _ := strconv.Atoi(q.Get("offset"))
	if offset < 0 {
		offset = 0
	}
	f := livetv.ChannelFilter{
		SourceID:    q.Get("source_id"),
		GroupTitle:  q.Get("group"),
		Query:       q.Get("q"),
		CheckStatus: strings.TrimSpace(q.Get("status")),
		OnlyEnabled: q.Get("enabled") == "1" || q.Get("enabled") == "true",
		Limit:       limit,
		Offset:      offset,
	}
	items, total, err := s.livetv.ListChannels(r.Context(), f)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	groups, _ := s.livetv.ListGroups(r.Context(), f.SourceID)
	writeJSON(w, http.StatusOK, map[string]any{
		"items":  items,
		"total":  total,
		"limit":  limit,
		"offset": offset,
		"groups": groups,
	})
}

func (s *Server) handleUpdateLiveChannel(w http.ResponseWriter, r *http.Request) {
	if s.livetv == nil {
		writeErr(w, http.StatusNotImplemented, "直播源服务未挂载")
		return
	}
	var patch livetv.ChannelPatch
	if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	ch, err := s.livetv.UpdateChannel(r.Context(), r.PathValue("id"), patch)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, ch)
}

func (s *Server) handleDeleteLiveChannel(w http.ResponseWriter, r *http.Request) {
	if s.livetv == nil {
		writeErr(w, http.StatusNotImplemented, "直播源服务未挂载")
		return
	}
	if err := s.livetv.DeleteChannel(r.Context(), r.PathValue("id")); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleBatchEnableLiveChannels(w http.ResponseWriter, r *http.Request) {
	if s.livetv == nil {
		writeErr(w, http.StatusNotImplemented, "直播源服务未挂载")
		return
	}
	var req struct {
		IDs     []string `json:"ids"`
		Enabled bool     `json:"enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	n, err := s.livetv.BatchSetChannelsEnabled(r.Context(), req.IDs, req.Enabled)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]int64{"updated": n})
}

func (s *Server) handleCheckLiveChannels(w http.ResponseWriter, r *http.Request) {
	if s.livetv == nil {
		writeErr(w, http.StatusNotImplemented, "直播源服务未挂载")
		return
	}
	var req livetv.ChannelCheckRequest
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&req)
	}
	st, err := s.livetv.StartChannelCheck(r.Context(), req)
	if err != nil {
		writeErr(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleLiveChannelCheckStatus(w http.ResponseWriter, _ *http.Request) {
	if s.livetv == nil {
		writeJSON(w, http.StatusOK, livetv.ChannelCheckStatus{})
		return
	}
	writeJSON(w, http.StatusOK, s.livetv.GetChannelCheckStatus())
}

func (s *Server) handleCancelLiveChannelCheck(w http.ResponseWriter, _ *http.Request) {
	if s.livetv == nil {
		writeErr(w, http.StatusNotImplemented, "直播源服务未挂载")
		return
	}
	writeJSON(w, http.StatusOK, s.livetv.CancelChannelCheck())
}

func (s *Server) handleExportLiveM3U(w http.ResponseWriter, r *http.Request) {
	if s.livetv == nil {
		writeErr(w, http.StatusNotImplemented, "直播源服务未挂载")
		return
	}
	q := r.URL.Query()
	onlyEnabled := q.Get("all") != "1" && !strings.EqualFold(q.Get("all"), "true")
	m3u, err := s.livetv.ExportM3U(r.Context(), q.Get("source_id"), q.Get("group"), onlyEnabled)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.Header().Set("Content-Type", "audio/x-mpegurl; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="yijie-livetv.m3u"`)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(m3u))
}

func (s *Server) handleCinemaListLiveChannels(w http.ResponseWriter, r *http.Request) {
	if s.livetv == nil {
		writeJSON(w, http.StatusOK, map[string]any{"items": []any{}, "total": 0, "groups": []string{}})
		return
	}
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit <= 0 {
		limit = 200
	} else if limit > 500 {
		limit = 500
	}
	offset, _ := strconv.Atoi(q.Get("offset"))
	if offset < 0 {
		offset = 0
	}
	items, total, err := s.livetv.ListChannels(r.Context(), livetv.ChannelFilter{
		GroupTitle:      q.Get("group"),
		Query:           q.Get("q"),
		OnlyEnabled:     true,
		OnlyWebPlayable: true,
		Limit:           limit,
		Offset:          offset,
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	out := make([]map[string]any, 0, len(items))
	for _, ch := range items {
		streamFmt := strings.ToLower(strings.TrimSpace(ch.StreamFormat))
		switch streamFmt {
		case "hls", "mpegts", "flv":
		default:
			streamFmt = delivery.DetectStreamFormatFromURL(ch.StreamURL)
		}
		out = append(out, map[string]any{
			"id":             ch.ID,
			"name":           ch.Name,
			"group_title":    ch.GroupTitle,
			"channel_number": ch.ChannelNumber,
			"logo_url":       ch.LogoURL,
			"stream_format":  streamFmt,
			"stream_url":     fmt.Sprintf("/api/v1/cinema/livetv/channels/%s/stream", url.PathEscape(ch.ID)),
		})
	}

	groups := make([]string, 0)
	if s.db != nil {
		rows, gErr := s.db.QueryContext(r.Context(), `
			SELECT DISTINCT c.group_title
			FROM live_channels c
			JOIN live_sources s ON s.id = c.source_id
			WHERE c.enabled = 1 AND s.enabled = 1 AND c.group_title != ''
			  AND (LOWER(c.stream_url) LIKE 'http://%' OR LOWER(c.stream_url) LIKE 'https://%')
			ORDER BY c.group_title ASC
		`)
		if gErr == nil {
			for rows.Next() {
				var g string
				if rows.Scan(&g) == nil && g != "" {
					groups = append(groups, g)
				}
			}
			_ = rows.Close()
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"items":  out,
		"total":  total,
		"groups": groups,
	})
}

func (s *Server) handleCinemaStreamLiveChannel(w http.ResponseWriter, r *http.Request) {
	if s.livetv == nil {
		http.Error(w, "livetv unavailable", http.StatusServiceUnavailable)
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		http.NotFound(w, r)
		return
	}
	hw := &headerTrackWriter{ResponseWriter: w}
	segToken := r.URL.Query().Get("seg")
	if err := s.livetv.StreamChannelProxySegment(r.Context(), hw, r, id, "YiJie Web", segToken); err != nil && !hw.wroteHeader {
		msgLower := strings.ToLower(err.Error())
		switch {
		case errors.Is(err, sql.ErrNoRows):
			http.NotFound(w, r)
		case errors.Is(err, livetv.ErrInvalidSegmentToken):
			http.Error(w, "invalid segment token", http.StatusForbidden)
		case strings.Contains(err.Error(), "已停用"):
			http.Error(w, "channel disabled", http.StatusForbidden)
		case errors.Is(err, context.DeadlineExceeded) || strings.Contains(msgLower, "timed out") || strings.Contains(msgLower, "timeout") || strings.Contains(msgLower, "status=504"):
			http.Error(w, telemetry.RedactURLsInText(err.Error()), http.StatusGatewayTimeout)
		default:
			http.Error(w, telemetry.RedactURLsInText(err.Error()), http.StatusBadGateway)
		}
	}
}
