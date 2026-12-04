package jellyfin

import (
	"net/http"
	"strconv"
	"strings"

	"yijie/internal/crypto"
	"yijie/internal/livetv"
)

func (s *Server) liveTVViewID() string {
	return crypto.StableGUID("livetv", s.cfg.Get().ServerID)
}

func (s *Server) channelToBaseItem(ch livetv.LiveChannel, serverID string) BaseItemDto {
	imgTags := map[string]string{}
	if ch.LogoURL != "" {
		imgTags["Primary"] = crypto.StableGUID("chlogo", ch.ID+":"+ch.LogoURL)
	}
	var idxNum *int
	if n, err := strconv.Atoi(strings.TrimSpace(ch.ChannelNumber)); err == nil && n > 0 {
		idxNum = &n
	}
	return BaseItemDto{
		Name:              ch.Name,
		SortName:          ch.Name,
		ServerId:          serverID,
		Id:                ch.ID,
		Etag:              ch.ID,
		DateCreated:       ch.CreatedAt,
		PlayAccess:        "Full",
		IsFolder:          false,
		Type:              "TvChannel",
		MediaType:         "Video",
		LocationType:      "Remote",
		ParentId:          s.liveTVViewID(),
		IndexNumber:       idxNum,
		Genres:            []string{ch.GroupTitle},
		ImageTags:         imgTags,
		BackdropImageTags: []string{},
		MediaSources:      []MediaSourceInfo{s.liveChannelMediaSource(ch)},
	}
}

func (s *Server) liveChannelMediaSource(ch livetv.LiveChannel) MediaSourceInfo {
	streamURL := "/Videos/" + ch.ID + "/stream?Static=true"
	return MediaSourceInfo{
		Protocol:             "Http",
		Id:                   ch.ID,
		Path:                 streamURL,
		Type:                 "Default",
		Container:            "ts",
		Name:                 ch.Name,
		IsRemote:             true,
		IsInfiniteStream:     true,
		SupportsTranscoding:  false,
		SupportsDirectStream: true,
		SupportsDirectPlay:   true,
		MediaStreams: []MediaStream{
			{Codec: "h264", Type: "Video", Index: 0, IsDefault: true},
			{Codec: "aac", Type: "Audio", Index: 1, IsDefault: true},
		},
		DirectStreamUrl: streamURL,
		ETag:            ch.ID,
	}
}

func (s *Server) handleLiveTvInfo(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	sess := sessionFromReq(r)
	enabled := s.livetv != nil && (sess == nil || sess.User.AllowsLiveTV()) && s.livetv.CountEnabledChannels(r.Context()) > 0
	writeJSON(w, http.StatusOK, map[string]any{
		"Services":  []any{},
		"IsEnabled": enabled,
	})
}

func (s *Server) handleLiveTvChannels(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	sess := sessionFromReq(r)
	if s.livetv == nil || (sess != nil && !sess.User.AllowsLiveTV()) {
		writeJSON(w, http.StatusOK, QueryResult{Items: []BaseItemDto{}, TotalRecordCount: 0})
		return
	}
	q := r.URL.Query()
	startIndex := parseIntDefault(q.Get("StartIndex"), 0)
	if startIndex < 0 {
		startIndex = 0
	}
	limit := parseIntDefault(q.Get("Limit"), 100)
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	channels, total, err := s.livetv.ListChannels(r.Context(), livetv.ChannelFilter{
		Query:       strings.TrimSpace(q.Get("SearchTerm")),
		GroupTitle:  strings.TrimSpace(q.Get("Genres")),
		OnlyEnabled: true,
		Limit:       limit,
		Offset:      startIndex,
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	serverID := s.cfg.Get().ServerID
	items := make([]BaseItemDto, 0, len(channels))
	for _, ch := range channels {
		items = append(items, s.channelToBaseItem(ch, serverID))
	}
	writeJSON(w, http.StatusOK, QueryResult{
		Items:            items,
		TotalRecordCount: total,
		StartIndex:       startIndex,
	})
}

func (s *Server) handleLiveTvChannelByID(w http.ResponseWriter, r *http.Request, params map[string]string) {
	sess := sessionFromReq(r)
	if sess != nil && !sess.User.AllowsLiveTV() {
		http.Error(w, "forbidden: live tv access denied", http.StatusForbidden)
		return
	}
	if s.livetv == nil {
		http.NotFound(w, r)
		return
	}
	ch, err := s.livetv.GetChannel(r.Context(), params["channelId"])
	if err != nil || !ch.Enabled {
		http.NotFound(w, r)
		return
	}
	writeJSON(w, http.StatusOK, s.channelToBaseItem(*ch, s.cfg.Get().ServerID))
}

func (s *Server) handleLiveTvProgramsEmpty(w http.ResponseWriter, _ *http.Request, _ map[string]string) {
	writeJSON(w, http.StatusOK, QueryResult{Items: []BaseItemDto{}, TotalRecordCount: 0})
}
