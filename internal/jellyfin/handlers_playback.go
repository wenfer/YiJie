package jellyfin

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"yijie/internal/auth"
	"yijie/internal/crypto"
	"yijie/internal/probe"
	"yijie/internal/telemetry"
	"yijie/internal/transcode"
)

type mediaSourceRow struct {
	id           string
	itemID       string
	filePath     string
	kind         string
	strmTarget   string
	pluginID     string
	pluginFileID string
	container    string
	videoCodec   string
	audioCodec   string
	width        int
	height       int
	bitrate      int64
	sizeBytes    int64
	runtimeTicks int64
	missing      bool
}

func (s *Server) loadMediaSources(ctx context.Context, itemID, mediaSourceID string) []MediaSourceInfo {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, item_id, file_path, kind, strm_target, plugin_id, plugin_file_id, container, video_codec, audio_codec, width, height, bitrate, size_bytes, runtime_ticks, missing
		FROM media_sources
		WHERE item_id = ? AND missing = 0
		ORDER BY created_at ASC
	`, itemID)
	if err != nil {
		return nil
	}
	defer rows.Close()

	var out []MediaSourceInfo
	for rows.Next() {
		var r mediaSourceRow
		var miss int
		if err := rows.Scan(&r.id, &r.itemID, &r.filePath, &r.kind, &r.strmTarget, &r.pluginID, &r.pluginFileID, &r.container, &r.videoCodec, &r.audioCodec, &r.width, &r.height, &r.bitrate, &r.sizeBytes, &r.runtimeTicks, &miss); err != nil {
			continue
		}
		if mediaSourceID != "" && r.id != mediaSourceID {
			continue
		}
		container := r.container
		if container == "" || container == "strm" {
			container = "mp4"
		}
		streams := make([]MediaStream, 0, 4)
		if r.videoCodec != "" {
			streams = append(streams, MediaStream{
				Codec:     r.videoCodec,
				Type:      "Video",
				Index:     0,
				IsDefault: true,
				Width:     r.width,
				Height:    r.height,
				BitRate:   r.bitrate,
			})
		}
		if r.audioCodec != "" {
			streams = append(streams, MediaStream{
				Codec:     r.audioCodec,
				Type:      "Audio",
				Index:     1,
				IsDefault: true,
			})
		}
		// Append external SRT/VTT subtitles (DEC-02 / FR-24).
		subs := s.loadExternalSubtitles(ctx, r.id)
		for _, sub := range subs {
			streams = append(streams, MediaStream{
				Codec:                  sub.codec,
				Language:               sub.language,
				DisplayTitle:           sub.title,
				Title:                  sub.title,
				Type:                   "Subtitle",
				Index:                  sub.index,
				IsExternal:             true,
				IsDefault:              sub.isDefault,
				DeliveryMethod:         "External",
				DeliveryUrl:            fmt.Sprintf("/Videos/%s/%s/Subtitles/%d/Stream.%s", itemID, r.id, sub.index, sub.codec),
				SupportsExternalStream: true,
			})
		}

		proto := "File"
		path := r.filePath
		isRemote := false
		if r.kind != "local" {
			proto = "Http"
			path = fmt.Sprintf("/Videos/%s/stream?MediaSourceId=%s&Static=true", itemID, r.id)
			isRemote = true
		}

		out = append(out, MediaSourceInfo{
			Protocol:             proto,
			Id:                   r.id,
			Path:                 path,
			Type:                 "Default",
			Container:            container,
			Size:                 r.sizeBytes,
			Name:                 filepath.Base(r.filePath),
			IsRemote:             isRemote,
			RunTimeTicks:         r.runtimeTicks,
			SupportsTranscoding:  s.transcode != nil && s.cfg.Get().EnableTranscoding,
			SupportsDirectStream: true,
			SupportsDirectPlay:   true,
			MediaStreams:         streams,
			DirectStreamUrl:      fmt.Sprintf("/Videos/%s/stream?MediaSourceId=%s&Static=true", itemID, r.id),
			Bitrate:              r.bitrate,
			ETag:                 r.id,
		})
	}
	return out
}

type subRow struct {
	index     int
	filePath  string
	language  string
	title     string
	codec     string
	isDefault bool
}

func (s *Server) loadExternalSubtitles(ctx context.Context, sourceID string) []subRow {
	rows, err := s.db.QueryContext(ctx, `SELECT stream_index, file_path, language, title, codec, is_default FROM external_subtitles WHERE source_id = ? ORDER BY stream_index ASC`, sourceID)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []subRow
	for rows.Next() {
		var sr subRow
		var def int
		if err := rows.Scan(&sr.index, &sr.filePath, &sr.language, &sr.title, &sr.codec, &def); err == nil {
			sr.isDefault = def != 0
			out = append(out, sr)
		}
	}
	return out
}

type playbackInfoReq struct {
	MediaSourceId       string `json:"MediaSourceId"`
	MaxStreamingBitrate int64  `json:"MaxStreamingBitrate"`
	EnableDirectPlay    *bool  `json:"EnableDirectPlay"`
	EnableDirectStream  *bool  `json:"EnableDirectStream"`
	EnableTranscoding   *bool  `json:"EnableTranscoding"`
	SubtitleStreamIndex *int   `json:"SubtitleStreamIndex"`
	StartTimeTicks      int64  `json:"StartTimeTicks"`
	SegmentContainer    string `json:"SegmentContainer"`
}

func (s *Server) handlePlaybackInfo(w http.ResponseWriter, r *http.Request, params map[string]string) {
	itemID := params["itemId"]
	var req playbackInfoReq
	if r.Method == http.MethodPost && r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&req)
	}
	q := r.URL.Query()
	if req.MediaSourceId == "" {
		req.MediaSourceId = q.Get("MediaSourceId")
	}
	if req.MaxStreamingBitrate == 0 && q.Get("MaxStreamingBitrate") != "" {
		v, err := strconv.ParseInt(q.Get("MaxStreamingBitrate"), 10, 64)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, PlaybackInfoResponse{
				MediaSources: []MediaSourceInfo{},
				ErrorCode:    "NoCompatibleStream",
			})
			return
		}
		req.MaxStreamingBitrate = v
	}
	if req.MaxStreamingBitrate < 0 {
		// FR-50: reject invalid negative bitrate.
		writeJSON(w, http.StatusBadRequest, PlaybackInfoResponse{
			MediaSources: []MediaSourceInfo{},
			ErrorCode:    "NoCompatibleStream",
		})
		return
	}
	if req.EnableDirectPlay == nil && q.Get("EnableDirectPlay") != "" {
		b := strings.EqualFold(q.Get("EnableDirectPlay"), "true")
		req.EnableDirectPlay = &b
	}
	if req.EnableDirectStream == nil && q.Get("EnableDirectStream") != "" {
		b := strings.EqualFold(q.Get("EnableDirectStream"), "true")
		req.EnableDirectStream = &b
	}
	if req.EnableTranscoding == nil && q.Get("EnableTranscoding") != "" {
		b := strings.EqualFold(q.Get("EnableTranscoding"), "true")
		req.EnableTranscoding = &b
	}
	if req.SubtitleStreamIndex == nil && q.Get("SubtitleStreamIndex") != "" {
		if idx, err := strconv.Atoi(q.Get("SubtitleStreamIndex")); err == nil {
			req.SubtitleStreamIndex = &idx
		}
	}
	if req.StartTimeTicks == 0 && q.Get("StartTimeTicks") != "" {
		req.StartTimeTicks, _ = strconv.ParseInt(q.Get("StartTimeTicks"), 10, 64)
	}
	if req.SegmentContainer == "" {
		req.SegmentContainer = q.Get("SegmentContainer")
	}

	sources := s.loadMediaSources(r.Context(), itemID, req.MediaSourceId)
	if len(sources) == 0 {
		http.NotFound(w, r)
		return
	}

	playSessionID := crypto.RandomGUID()
	c := s.cfg.Get()
	transcodingAllowed := s.transcode != nil && c.EnableTranscoding && (req.EnableTranscoding == nil || *req.EnableTranscoding)

	directDisabled := (req.EnableDirectPlay != nil && !*req.EnableDirectPlay) || (req.EnableDirectStream != nil && !*req.EnableDirectStream)
	bitrateTooLow := req.MaxStreamingBitrate > 0 && sources[0].Bitrate > 0 && req.MaxStreamingBitrate < sources[0].Bitrate
	subBurnIn := strings.EqualFold(q.Get("SubtitleMethod"), "Encode") && req.SubtitleStreamIndex != nil && *req.SubtitleStreamIndex >= 0
	needTranscode := directDisabled || bitrateTooLow || subBurnIn

	if needTranscode {
		if !transcodingAllowed {
			writeJSON(w, http.StatusBadRequest, PlaybackInfoResponse{
				MediaSources: []MediaSourceInfo{},
				ErrorCode:    "NoCompatibleStream",
			})
			return
		}
		fmtOut := c.TranscodeFormat
		if strings.EqualFold(req.SegmentContainer, "fmp4") || strings.EqualFold(req.SegmentContainer, "mp4") || strings.EqualFold(req.SegmentContainer, "m4s") {
			fmtOut = "fmp4"
		} else if strings.EqualFold(req.SegmentContainer, "ts") {
			fmtOut = "ts"
		}
		if fmtOut == "" {
			fmtOut = "ts"
		}

		for i := range sources {
			if sources[i].IsRemote && s.strm == nil {
				writeJSON(w, http.StatusBadRequest, PlaybackInfoResponse{
					MediaSources: []MediaSourceInfo{},
					ErrorCode:    "NoCompatibleStream",
				})
				return
			}
			uParams := url.Values{}
			uParams.Set("MediaSourceId", sources[i].Id)
			uParams.Set("PlaySessionId", playSessionID)
			uParams.Set("Container", fmtOut)
			if req.MaxStreamingBitrate > 0 {
				uParams.Set("MaxStreamingBitrate", strconv.FormatInt(req.MaxStreamingBitrate, 10))
			}
			if req.StartTimeTicks > 0 {
				uParams.Set("StartTimeTicks", strconv.FormatInt(req.StartTimeTicks, 10))
			}
			if subBurnIn {
				uParams.Set("SubtitleStreamIndex", strconv.Itoa(*req.SubtitleStreamIndex))
				uParams.Set("SubtitleMethod", "Encode")
			}
			sources[i].SupportsDirectPlay = false
			sources[i].SupportsDirectStream = false
			sources[i].SupportsTranscoding = true
			sources[i].DirectStreamUrl = ""
			sources[i].TranscodingUrl = fmt.Sprintf("/Videos/%s/main.m3u8?%s", itemID, uParams.Encode())
			sources[i].TranscodingSubProtocol = "hls"
			sources[i].TranscodingContainer = fmtOut
		}
	}

	writeJSON(w, http.StatusOK, PlaybackInfoResponse{
		MediaSources:  sources,
		PlaySessionId: playSessionID,
	})
}

func (s *Server) handleHLSPlaylist(w http.ResponseWriter, r *http.Request, params map[string]string) {
	if s.transcode == nil {
		http.Error(w, "transcoding unavailable", http.StatusNotImplemented)
		return
	}
	sess := sessionFromReq(r)
	itemID := params["itemId"]
	q := r.URL.Query()
	sourceID := strings.TrimSpace(q.Get("MediaSourceId"))
	src, err := s.pickSource(r.Context(), itemID, sourceID)
	if err != nil {
		http.NotFound(w, r)
		return
	}

	inputPath := src.filePath
	switch src.kind {
	case "local":
		if src.strmTarget != "" {
			inputPath = src.strmTarget
		}
	case "http_strm", "virtual_strm":
		if s.strm == nil {
			http.Error(w, "strm resolver unavailable for transcoding", http.StatusBadRequest)
			return
		}
		type transcodeInputResolver interface {
			ResolveTranscodeInput(ctx context.Context, kind, strmTarget, pluginID, fileID, clientName string) (string, error)
		}
		res, ok := s.strm.(transcodeInputResolver)
		if !ok {
			http.Error(w, "remote strm transcoding unsupported", http.StatusBadRequest)
			return
		}
		resolved, rErr := res.ResolveTranscodeInput(r.Context(), src.kind, src.strmTarget, src.pluginID, src.pluginFileID, sess.Client.ClientName)
		if rErr != nil {
			http.Error(w, "remote strm source not transcodable", http.StatusBadRequest)
			return
		}
		inputPath = resolved
	default:
		http.Error(w, "unsupported media source kind", http.StatusBadRequest)
		return
	}

	maxBitrate, _ := strconv.ParseInt(q.Get("MaxStreamingBitrate"), 10, 64)
	if maxBitrate < 0 {
		http.Error(w, "invalid MaxStreamingBitrate", http.StatusBadRequest)
		return
	}
	startTicks, _ := strconv.ParseInt(q.Get("StartTimeTicks"), 10, 64)
	subIdx := -1
	subFile := ""
	subCodec := ""
	subMethod := strings.TrimSpace(q.Get("SubtitleMethod"))
	if q.Get("SubtitleStreamIndex") != "" {
		if idx, convErr := strconv.Atoi(q.Get("SubtitleStreamIndex")); convErr == nil {
			subIdx = idx
		}
	}
	if subMethod == "Encode" && subIdx >= 100 {
		var fp, cd string
		if qErr := s.db.QueryRowContext(r.Context(), `SELECT file_path, codec FROM external_subtitles WHERE item_id = ? AND source_id = ? AND stream_index = ?`,
			itemID, src.id, subIdx).Scan(&fp, &cd); qErr == nil {
			subFile = fp
			subCodec = cd
		}
	} else if subMethod == "Encode" && subIdx >= 0 {
		subCodec = probe.ProbeSubtitleCodec(r.Context(), s.cfg.Get().FFprobePath, inputPath, subIdx)
	}

	info, err := s.transcode.StartOrReuse(r.Context(), transcode.SessionRequest{
		PlaySessionID:       q.Get("PlaySessionId"),
		UserID:              sess.User.ID,
		DeviceID:            sess.Client.DeviceID,
		ItemID:              itemID,
		MediaSourceID:       src.id,
		InputPath:           inputPath,
		Format:              q.Get("Container"),
		MaxBitrate:          maxBitrate,
		StartTicks:          startTicks,
		SubtitleFile:        subFile,
		SubtitleStreamIndex: subIdx,
		SubtitleCodec:       subCodec,
		SubtitleMethod:      subMethod,
	})
	if err != nil {
		switch {
		case errors.Is(err, transcode.ErrConcurrencyLimit):
			http.Error(w, "maximum transcoding sessions reached", http.StatusTooManyRequests)
		case errors.Is(err, transcode.ErrLowDiskSpace):
			http.Error(w, "insufficient transcoding scratch space", http.StatusInsufficientStorage)
		case errors.Is(err, transcode.ErrTranscodeDisabled):
			http.Error(w, "transcoding disabled", http.StatusBadRequest)
		default:
			if s.logger != nil {
				s.logger.Warn("hls transcode failed", "item_id", itemID, "err", telemetry.RedactURLsInText(err.Error()))
			}
			http.Error(w, "transcoding failed", http.StatusInternalServerError)
		}
		return
	}

	playlistBytes, err := os.ReadFile(filepath.Join(info.TempDir, "stream.m3u8"))
	if err != nil {
		http.Error(w, "playlist unavailable", http.StatusInternalServerError)
		return
	}

	tokQuery := ""
	if tok := auth.ExtractJellyfinToken(r); tok != "" && q.Get("api_key") != "" {
		tokQuery = "?api_key=" + url.QueryEscape(tok)
	}
	baseSegURL := fmt.Sprintf("/Videos/%s/hls/%s/", itemID, info.ID)
	lines := strings.Split(string(playlistBytes), "\n")
	for i, line := range lines {
		trim := strings.TrimSpace(line)
		if trim == "" {
			continue
		}
		if strings.HasPrefix(trim, "#EXT-X-MAP:URI=\"") {
			lines[i] = strings.Replace(trim, "URI=\"init.mp4\"", fmt.Sprintf("URI=\"%sinit.mp4%s\"", baseSegURL, tokQuery), 1)
			continue
		}
		if !strings.HasPrefix(trim, "#") && !strings.HasPrefix(trim, "/") && !strings.HasPrefix(trim, "http") {
			lines[i] = baseSegURL + trim + tokQuery
		}
	}

	w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte(strings.Join(lines, "\n")))
}

func (s *Server) handleHLSSegment(w http.ResponseWriter, r *http.Request, params map[string]string) {
	if s.transcode == nil {
		http.NotFound(w, r)
		return
	}
	segPath, err := s.transcode.ResolveSegmentPath(params["transcodeId"], params["file"])
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		http.NotFound(w, r)
		return
	}
	ext := strings.ToLower(filepath.Ext(segPath))
	switch ext {
	case ".ts":
		w.Header().Set("Content-Type", "video/mp2t")
	case ".m4s":
		w.Header().Set("Content-Type", "video/iso.segment")
	case ".mp4":
		w.Header().Set("Content-Type", "video/mp4")
	case ".m3u8":
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
	}
	http.ServeFile(w, r, segPath)
}

func (s *Server) handleDeleteActiveEncodings(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	if s.transcode != nil {
		q := r.URL.Query()
		s.transcode.StopByPlaySessionOrDevice(strings.TrimSpace(q.Get("PlaySessionId")), strings.TrimSpace(q.Get("DeviceId")))
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleVideoStreamWithExt(w http.ResponseWriter, r *http.Request, params map[string]string) {
	sf := strings.ToLower(params["streamFile"])
	if sf == "stream" || strings.HasPrefix(sf, "stream.") {
		s.handleVideoStream(w, r, params)
		return
	}
	http.NotFound(w, r)
}

func (s *Server) handleVideoStream(w http.ResponseWriter, r *http.Request, params map[string]string) {
	sess := sessionFromReq(r)
	itemID := params["itemId"]
	sourceID := strings.TrimSpace(r.URL.Query().Get("MediaSourceId"))

	src, err := s.pickSource(r.Context(), itemID, sourceID)
	if err != nil {
		http.NotFound(w, r)
		return
	}

	startTime := time.Now()
	statusCode := http.StatusOK

	if s.events != nil {
		s.events.RecordEvent(r.Context(), "playback_started", map[string]any{
			"item_id":     itemID,
			"source_kind": src.kind,
			"client_name": sess.Client.ClientName,
			"user_id":     sess.User.ID,
		})
	}

	switch src.kind {
	case "local":
		localPath := src.filePath
		if src.strmTarget != "" {
			localPath = src.strmTarget
		}
		f, err := os.Open(localPath)
		if err != nil {
			// FR-09 / EX-07: target missing -> 404
			http.NotFound(w, r)
			return
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil || info.IsDir() {
			http.NotFound(w, r)
			return
		}
		if ct := contentTypeForContainer(src.container); ct != "" {
			w.Header().Set("Content-Type", ct)
		}
		// Wrap ResponseWriter to capture actual status code for NFR-02 telemetry.
		sw := &statusCaptureWriter{ResponseWriter: w, status: http.StatusOK}
		http.ServeContent(sw, r, filepath.Base(localPath), info.ModTime(), f)
		statusCode = sw.status

	case "http_strm":
		if s.strm != nil {
			if err := s.strm.DeliverHTTPStrm(r.Context(), w, r, itemID, src.strmTarget); err != nil {
				if s.logger != nil {
					s.logger.Warn("http strm delivery failed", "item_id", itemID, "err", telemetry.RedactURLsInText(err.Error()))
				}
				http.Error(w, "upstream stream delivery failed", http.StatusBadGateway)
				statusCode = http.StatusBadGateway
			} else {
				statusCode = http.StatusFound
			}
		} else {
			http.Redirect(w, r, src.strmTarget, http.StatusFound)
			statusCode = http.StatusFound
		}

	case "virtual_strm":
		if s.strm == nil {
			http.Error(w, "strm deliverer unavailable", http.StatusBadGateway)
			statusCode = http.StatusBadGateway
		} else {
			sw := &statusCaptureWriter{ResponseWriter: w, status: http.StatusOK}
			if err := s.strm.DeliverVirtualStrm(r.Context(), sw, r, itemID, src.id, src.pluginID, src.pluginFileID, sess.Client.ClientName); err != nil {
				if s.logger != nil {
					s.logger.Warn("virtual strm delivery failed", "item_id", itemID, "plugin_id", src.pluginID, "err", telemetry.RedactURLsInText(err.Error()))
				}
				statusCode = http.StatusBadGateway
				if errors.Is(err, os.ErrNotExist) {
					statusCode = http.StatusNotFound
				}
				http.Error(w, fmt.Sprintf("plugin %s stream delivery failed", src.pluginID), statusCode)
			} else {
				statusCode = sw.status
			}
		}
	default:
		http.NotFound(w, r)
		return
	}

	if s.events != nil {
		s.events.RecordEvent(r.Context(), "stream_first_byte", map[string]any{
			"item_id":     itemID,
			"duration_ms": time.Since(startTime).Milliseconds(),
			"status_code": statusCode,
		})
	}
}

func (s *Server) handleSubtitleStream(w http.ResponseWriter, r *http.Request, params map[string]string) {
	itemID := params["itemId"]
	sourceID := params["mediaSourceId"]
	idx, err := strconv.Atoi(params["index"])
	if err != nil {
		http.NotFound(w, r)
		return
	}
	var filePath, codec string
	err = s.db.QueryRowContext(r.Context(),
		`SELECT file_path, codec FROM external_subtitles WHERE item_id = ? AND source_id = ? AND stream_index = ?`,
		itemID, sourceID, idx,
	).Scan(&filePath, &codec)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	targetExt := strings.TrimPrefix(strings.ToLower(filepath.Ext(params["streamFile"])), ".")
	if targetExt == "" {
		targetExt = codec
	}
	body, ct, convErr := transcode.ConvertSubtitleFile(filePath, codec, targetExt)
	if convErr != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", ct)
	_, _ = w.Write(body)
}

func (s *Server) handleDownload(w http.ResponseWriter, r *http.Request, params map[string]string) {
	itemID := params["itemId"]
	src, err := s.pickSource(r.Context(), itemID, r.URL.Query().Get("MediaSourceId"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if src.kind == "local" {
		localPath := src.filePath
		if src.strmTarget != "" {
			localPath = src.strmTarget
		}
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filepath.Base(localPath)))
		http.ServeFile(w, r, localPath)
		return
	}
	if src.kind == "http_strm" {
		http.Redirect(w, r, src.strmTarget, http.StatusFound)
		return
	}
	if s.strm != nil {
		_ = s.strm.DeliverVirtualStrm(r.Context(), w, r, itemID, src.id, src.pluginID, src.pluginFileID, "download")
		return
	}
	http.Error(w, "download unavailable for strm source", http.StatusBadGateway)
}

func (s *Server) pickSource(ctx context.Context, itemID, sourceID string) (*mediaSourceRow, error) {
	query := `SELECT id, item_id, file_path, kind, strm_target, plugin_id, plugin_file_id, container, video_codec, audio_codec, width, height, bitrate, size_bytes, runtime_ticks, missing
	          FROM media_sources WHERE item_id = ? AND missing = 0`
	args := []any{itemID}
	if sourceID != "" {
		query += ` AND id = ?`
		args = append(args, sourceID)
	}
	query += ` ORDER BY created_at ASC LIMIT 1`
	var r mediaSourceRow
	var miss int
	err := s.db.QueryRowContext(ctx, query, args...).Scan(
		&r.id, &r.itemID, &r.filePath, &r.kind, &r.strmTarget, &r.pluginID, &r.pluginFileID,
		&r.container, &r.videoCodec, &r.audioCodec, &r.width, &r.height, &r.bitrate, &r.sizeBytes, &r.runtimeTicks, &miss,
	)
	if err != nil {
		return nil, err
	}
	return &r, nil
}

type playbackProgressReq struct {
	ItemId        string `json:"ItemId"`
	MediaSourceId string `json:"MediaSourceId"`
	PlaySessionId string `json:"PlaySessionId"`
	PositionTicks int64  `json:"PositionTicks"`
	IsPaused      bool   `json:"IsPaused"`
	PlayMethod    string `json:"PlayMethod"`
}

func (s *Server) handleSessionPlaying(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	sess := sessionFromReq(r)
	var req playbackProgressReq
	_ = json.NewDecoder(r.Body).Decode(&req)
	if req.ItemId == "" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	psID := req.PlaySessionId
	if psID == "" {
		psID = crypto.RandomGUID()
	}
	if req.PlayMethod == "" {
		req.PlayMethod = "DirectPlay"
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)

	s.playMu.Lock()
	defer s.playMu.Unlock()

	_, _ = s.db.ExecContext(r.Context(), `
		INSERT INTO playback_sessions(play_session_id, user_id, item_id, media_source_id, client_name, device_name, device_id, remote_ip, play_method, position_ticks, is_paused, state, seq_no, started_at, last_activity_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'playing', 1, ?, ?)
		ON CONFLICT(play_session_id) DO UPDATE SET
			user_id = excluded.user_id,
			item_id = excluded.item_id,
			position_ticks = excluded.position_ticks,
			is_paused = excluded.is_paused,
			state = 'playing',
			last_activity_at = excluded.last_activity_at
		WHERE playback_sessions.user_id = excluded.user_id
	`, psID, sess.User.ID, req.ItemId, req.MediaSourceId, sess.Client.ClientName, sess.Client.DeviceName, sess.Client.DeviceID, sess.Client.RemoteIP, req.PlayMethod, req.PositionTicks, boolToInt(req.IsPaused), now, now)

	s.updateUserProgressLocked(r.Context(), sess.User.ID, req.ItemId, req.PositionTicks, false)
	w.WriteHeader(http.StatusNoContent)
	go func(uid, iid string) {
		s.NotifySessions(uid)
		s.NotifyUserDataChanged(uid, iid)
	}(sess.User.ID, req.ItemId)
}

func (s *Server) handleSessionProgress(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	sess := sessionFromReq(r)
	var req playbackProgressReq
	_ = json.NewDecoder(r.Body).Decode(&req)
	if req.ItemId == "" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)

	s.playMu.Lock()
	defer s.playMu.Unlock()

	if req.PlaySessionId != "" {
		// Prevent stale/stopped session or cross-user session from overwriting newer progress (FR-21).
		var ownerID, state string
		err := s.db.QueryRowContext(r.Context(), `SELECT user_id, state FROM playback_sessions WHERE play_session_id = ?`, req.PlaySessionId).Scan(&ownerID, &state)
		if err == nil {
			if ownerID != sess.User.ID {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			if state == "stopped" {
				// Ignore late progress after explicit stop.
				w.WriteHeader(http.StatusNoContent)
				return
			}
			_, _ = s.db.ExecContext(r.Context(),
				`UPDATE playback_sessions SET position_ticks = ?, is_paused = ?, seq_no = seq_no + 1, last_activity_at = ? WHERE play_session_id = ?`,
				req.PositionTicks, boolToInt(req.IsPaused), now, req.PlaySessionId)
		} else if errors.Is(err, sql.ErrNoRows) {
			_, _ = s.db.ExecContext(r.Context(), `
				INSERT INTO playback_sessions(play_session_id, user_id, item_id, media_source_id, client_name, device_name, device_id, remote_ip, play_method, position_ticks, is_paused, state, seq_no, started_at, last_activity_at)
				VALUES(?, ?, ?, ?, ?, ?, ?, ?, 'DirectPlay', ?, ?, 'playing', 1, ?, ?)
			`, req.PlaySessionId, sess.User.ID, req.ItemId, req.MediaSourceId, sess.Client.ClientName, sess.Client.DeviceName, sess.Client.DeviceID, sess.Client.RemoteIP, req.PositionTicks, boolToInt(req.IsPaused), now, now)
		}
	}

	s.updateUserProgressLocked(r.Context(), sess.User.ID, req.ItemId, req.PositionTicks, false)
	w.WriteHeader(http.StatusNoContent)
	go func(uid, iid string) {
		s.NotifySessions(uid)
		s.NotifyUserDataChanged(uid, iid)
	}(sess.User.ID, req.ItemId)
}

func (s *Server) handleSessionStopped(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	sess := sessionFromReq(r)
	var req playbackProgressReq
	_ = json.NewDecoder(r.Body).Decode(&req)
	now := time.Now().UTC().Format(time.RFC3339Nano)

	s.playMu.Lock()
	defer s.playMu.Unlock()

	if req.PlaySessionId != "" {
		var ownerID, state string
		err := s.db.QueryRowContext(r.Context(), `SELECT user_id, state FROM playback_sessions WHERE play_session_id = ?`, req.PlaySessionId).Scan(&ownerID, &state)
		if err == nil {
			if ownerID != sess.User.ID {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			if state == "stopped" {
				// Idempotent repeated stop (FR-21).
				w.WriteHeader(http.StatusNoContent)
				return
			}
			_, _ = s.db.ExecContext(r.Context(),
				`UPDATE playback_sessions SET position_ticks = ?, state = 'stopped', stopped_at = ?, last_activity_at = ? WHERE play_session_id = ?`,
				req.PositionTicks, now, now, req.PlaySessionId)
		}
	}
	if req.ItemId != "" {
		s.updateUserProgressLocked(r.Context(), sess.User.ID, req.ItemId, req.PositionTicks, true)
	}
	w.WriteHeader(http.StatusNoContent)
	go func(uid, iid string) {
		s.NotifySessions(uid)
		if iid != "" {
			s.NotifyUserDataChanged(uid, iid)
		}
	}(sess.User.ID, req.ItemId)
}

func (s *Server) handleSessionPing(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	psID := r.URL.Query().Get("playSessionId")
	if psID != "" {
		_, _ = s.db.ExecContext(r.Context(), `UPDATE playback_sessions SET last_activity_at = ? WHERE play_session_id = ?`, time.Now().UTC().Format(time.RFC3339Nano), psID)
	}
	w.WriteHeader(http.StatusNoContent)
}

// DefaultPlaybackSessionIdleTimeout marks abandoned playing sessions (e.g. client force-kill without /Stopped) as stopped (FR-44).
const DefaultPlaybackSessionIdleTimeout = 3 * time.Minute

func (s *Server) reapStalePlaybackSessions(ctx context.Context, maxIdle time.Duration) int64 {
	if s.db == nil {
		return 0
	}
	if maxIdle <= 0 {
		maxIdle = DefaultPlaybackSessionIdleTimeout
	}
	now := time.Now().UTC()
	cutoff := now.Add(-maxIdle).Format(time.RFC3339Nano)
	nowStr := now.Format(time.RFC3339Nano)
	res, err := s.db.ExecContext(ctx, `
		UPDATE playback_sessions
		SET state = 'stopped', stopped_at = ?
		WHERE state = 'playing' AND julianday(last_activity_at) < julianday(?)
	`, nowStr, cutoff)
	if err != nil {
		return 0
	}
	n, _ := res.RowsAffected()
	return n
}

// ReapStalePlaybackSessions transitions timed-out active playback sessions to 'stopped' without losing saved progress or inflating PlayCount (FR-44).
func (s *Server) ReapStalePlaybackSessions(ctx context.Context, maxIdle time.Duration) int64 {
	n := s.reapStalePlaybackSessions(ctx, maxIdle)
	if n > 0 {
		go s.NotifySessions("")
	}
	return n
}

func (s *Server) handleLegacyPlayingStart(w http.ResponseWriter, r *http.Request, params map[string]string) {
	sess := sessionFromReq(r)
	itemID := params["itemId"]
	pos := parseInt64Default(r.URL.Query().Get("positionTicks"), 0)
	s.playMu.Lock()
	defer s.playMu.Unlock()
	s.updateUserProgressLocked(r.Context(), sess.User.ID, itemID, pos, false)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleLegacyPlayingProgress(w http.ResponseWriter, r *http.Request, params map[string]string) {
	sess := sessionFromReq(r)
	itemID := params["itemId"]
	pos := parseInt64Default(r.URL.Query().Get("positionTicks"), 0)
	s.playMu.Lock()
	defer s.playMu.Unlock()
	s.updateUserProgressLocked(r.Context(), sess.User.ID, itemID, pos, false)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleLegacyPlayingStop(w http.ResponseWriter, r *http.Request, params map[string]string) {
	sess := sessionFromReq(r)
	itemID := params["itemId"]
	pos := parseInt64Default(r.URL.Query().Get("positionTicks"), 0)
	s.playMu.Lock()
	defer s.playMu.Unlock()
	s.updateUserProgressLocked(r.Context(), sess.User.ID, itemID, pos, true)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) updateUserProgressLocked(ctx context.Context, userID, itemID string, positionTicks int64, isStop bool) {
	var runtimeTicks int64
	_ = s.db.QueryRowContext(ctx, `SELECT runtime_ticks FROM media_items WHERE id = ?`, itemID).Scan(&runtimeTicks)

	c := s.cfg.Get()
	playedPct := c.PlayedThresholdPct
	if playedPct <= 0 {
		playedPct = 90
	}
	resumeMinPct := c.ResumeMinPct
	if resumeMinPct <= 0 {
		resumeMinPct = 5
	}
	resumeMinRemTicks := int64(c.ResumeMinRemMinutes * 60 * 10_000_000)
	if resumeMinRemTicks <= 0 {
		resumeMinRemTicks = 5 * 60 * 10_000_000
	}

	var curPlayed, curPlayCount int
	var curFav int
	_ = s.db.QueryRowContext(ctx, `SELECT played, play_count, is_favorite FROM user_item_data WHERE user_id = ? AND item_id = ?`, userID, itemID).
		Scan(&curPlayed, &curPlayCount, &curFav)

	savedPos := positionTicks
	played := curPlayed
	playCount := curPlayCount

	if runtimeTicks > 0 && positionTicks > 0 {
		pct := float64(positionTicks) / float64(runtimeTicks) * 100
		remTicks := runtimeTicks - positionTicks
		if pct >= playedPct {
			played = 1
			if isStop {
				savedPos = 0
				playCount++
			}
		} else if isStop && pct <= resumeMinPct && remTicks > resumeMinRemTicks {
			// FR-44: <=5% and remaining >5min -> do not store resume point.
			savedPos = 0
		}
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, _ = s.db.ExecContext(ctx, `
		INSERT INTO user_item_data(user_id, item_id, position_ticks, played, play_count, is_favorite, last_played_at, updated_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(user_id, item_id) DO UPDATE SET
			position_ticks = excluded.position_ticks,
			played = excluded.played,
			play_count = excluded.play_count,
			last_played_at = excluded.last_played_at,
			updated_at = excluded.updated_at
	`, userID, itemID, savedPos, played, playCount, curFav, now, now)
}

func (s *Server) handleSessionsList(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	sess := sessionFromReq(r)
	tokens, err := s.auth.ListActiveTokens(r.Context())
	if err != nil {
		writeJSON(w, http.StatusOK, []SessionDto{})
		return
	}
	out := make([]SessionDto, 0)
	for _, t := range tokens {
		if sess.User.Role != "admin" && t.UserID != sess.User.ID {
			continue
		}
		out = append(out, SessionDto{
			PlayState:           PlayerStateInfo{CanSeek: true, RepeatMode: "RepeatNone", PlaybackOrder: "Default"},
			AdditionalUsers:     []any{},
			RemoteEndPoint:      t.RemoteIP,
			Id:                  t.ID,
			UserId:              t.UserID,
			UserName:            t.Username,
			Client:              t.ClientName,
			LastActivityDate:    t.LastActiveAt,
			LastPlaybackCheckIn: t.LastActiveAt,
			DeviceName:          t.DeviceName,
			DeviceId:            t.DeviceID,
			ApplicationVersion:  t.ClientVersion,
			IsActive:            true,
		})
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleMarkPlayed(w http.ResponseWriter, r *http.Request, params map[string]string) {
	s.setPlayedFlag(w, r, params["itemId"], true)
}

func (s *Server) handleUnmarkPlayed(w http.ResponseWriter, r *http.Request, params map[string]string) {
	s.setPlayedFlag(w, r, params["itemId"], false)
}

func (s *Server) setPlayedFlag(w http.ResponseWriter, r *http.Request, itemID string, played bool) {
	sess := sessionFromReq(r)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	p := boolToInt(played)
	_, err := s.db.ExecContext(r.Context(), `
		INSERT INTO user_item_data(user_id, item_id, position_ticks, played, play_count, is_favorite, last_played_at, updated_at)
		VALUES(?, ?, 0, ?, ?, 0, ?, ?)
		ON CONFLICT(user_id, item_id) DO UPDATE SET
			played = excluded.played,
			position_ticks = CASE WHEN excluded.played = 1 THEN 0 ELSE user_item_data.position_ticks END,
			play_count = CASE WHEN excluded.played = 1 THEN user_item_data.play_count + 1 ELSE user_item_data.play_count END,
			last_played_at = excluded.last_played_at,
			updated_at = excluded.updated_at
	`, sess.User.ID, itemID, p, p, now, now)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, s.getUserItemDataDTO(r.Context(), sess.User.ID, itemID))
	go s.NotifyUserDataChanged(sess.User.ID, itemID)
}

func (s *Server) handleMarkFavorite(w http.ResponseWriter, r *http.Request, params map[string]string) {
	s.setFavoriteFlag(w, r, params["itemId"], true)
}

func (s *Server) handleUnmarkFavorite(w http.ResponseWriter, r *http.Request, params map[string]string) {
	s.setFavoriteFlag(w, r, params["itemId"], false)
}

func (s *Server) setFavoriteFlag(w http.ResponseWriter, r *http.Request, itemID string, fav bool) {
	sess := sessionFromReq(r)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	f := boolToInt(fav)
	_, err := s.db.ExecContext(r.Context(), `
		INSERT INTO user_item_data(user_id, item_id, position_ticks, played, play_count, is_favorite, updated_at)
		VALUES(?, ?, 0, 0, 0, ?, ?)
		ON CONFLICT(user_id, item_id) DO UPDATE SET
			is_favorite = excluded.is_favorite,
			updated_at = excluded.updated_at
	`, sess.User.ID, itemID, f, now)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, s.getUserItemDataDTO(r.Context(), sess.User.ID, itemID))
	go s.NotifyUserDataChanged(sess.User.ID, itemID)
}

func (s *Server) getUserItemDataDTO(ctx context.Context, userID, itemID string) UserItemDataDto {
	var pos int64
	var played, playCount, fav int
	var lastPlayed sql.NullString
	_ = s.db.QueryRowContext(ctx,
		`SELECT position_ticks, played, play_count, is_favorite, last_played_at FROM user_item_data WHERE user_id = ? AND item_id = ?`,
		userID, itemID,
	).Scan(&pos, &played, &playCount, &fav, &lastPlayed)
	return UserItemDataDto{
		PlaybackPositionTicks: pos,
		PlayCount:             playCount,
		IsFavorite:            fav != 0,
		Played:                played != 0,
		Key:                   itemID,
		LastPlayedDate:        lastPlayed.String,
	}
}

func contentTypeForContainer(c string) string {
	switch strings.ToLower(c) {
	case "mp4", "m4v":
		return "video/mp4"
	case "mkv":
		return "video/x-matroska"
	case "webm":
		return "video/webm"
	case "ts", "m2ts":
		return "video/mp2t"
	case "mov":
		return "video/quicktime"
	case "avi":
		return "video/x-msvideo"
	default:
		return "application/octet-stream"
	}
}

func parseInt64Default(s string, def int64) int64 {
	v, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if err != nil {
		return def
	}
	return v
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

type statusCaptureWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusCaptureWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

func (s *Server) handleItemThumbnails(w http.ResponseWriter, r *http.Request, params map[string]string) {
	if s.thumbs == nil {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	list, err := s.thumbs.ListThumbnails(r.Context(), params["itemId"], r.URL.Query().Get("kind"))
	if err != nil {
		http.Error(w, "failed to load thumbnails", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleItemThumbnailImage(w http.ResponseWriter, r *http.Request, params map[string]string) {
	if s.thumbs == nil {
		http.NotFound(w, r)
		return
	}
	idx, err := strconv.Atoi(params["index"])
	if err != nil {
		http.NotFound(w, r)
		return
	}
	p, err := s.thumbs.GetThumbnailPath(r.Context(), params["itemId"], r.URL.Query().Get("kind"), idx)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	http.ServeFile(w, r, p)
}
