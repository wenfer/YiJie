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
	"yijie/internal/delivery"
	"yijie/internal/kernel"
	"yijie/internal/probe"
	"yijie/internal/telemetry"
	"yijie/internal/transcode"
)

// strmProxyDeliverer is an optional extension of StrmDeliverer implemented by
// *strm.Service to honor ?force_proxy=1 when Server.delivery is nil (R-G06).
type strmProxyDeliverer interface {
	DeliverHTTPStrmProxy(ctx context.Context, w http.ResponseWriter, r *http.Request, itemID, targetURL string) error
	DeliverVirtualStrmProxy(ctx context.Context, w http.ResponseWriter, r *http.Request, itemID, sourceID, pluginID, fileID, clientName string) error
}

type mediaSourceRow struct {
	id              string
	itemID          string
	libraryID       string
	workID          string
	providerID      string
	sourceKind      string
	remoteRef       string
	filePath        string
	kind            string
	strmTarget      string
	pluginID        string
	pluginFileID    string
	container       string
	videoCodec      string
	audioCodec      string
	width           int
	height          int
	bitrate         int64
	sizeBytes       int64
	runtimeTicks    int64
	techProfileJSON string
	priority        int
	healthState     string
	missing         bool
}

type sourceTechProfile struct {
	Container  string `json:"container"`
	VideoCodec string `json:"video_codec"`
	AudioCodec string `json:"audio_codec"`
	Width      int    `json:"width"`
	Height     int    `json:"height"`
	Resolution string `json:"resolution"`
	HDR        string `json:"hdr"`
	Bitrate    int64  `json:"bitrate"`
	SizeBytes  int64  `json:"size_bytes"`
}

func formatMediaSourceDisplayName(r mediaSourceRow, tp sourceTechProfile) string {
	kind := strings.ToLower(strings.TrimSpace(r.sourceKind))
	if kind == "" {
		switch strings.ToLower(strings.TrimSpace(r.kind)) {
		case "local":
			kind = "local"
		case "live":
			kind = "live"
		default:
			kind = "virtual"
		}
	}
	badge := "[云端]"
	switch kind {
	case "local":
		badge = "[本地]"
	case "live":
		badge = "[直播]"
	}

	res := strings.TrimSpace(tp.Resolution)
	if res == "" {
		h := r.height
		if h <= 0 {
			h = tp.Height
		}
		switch {
		case h >= 2000:
			res = "4K"
		case h >= 1000:
			res = "1080p"
		case h >= 700:
			res = "720p"
		case h > 0:
			res = fmt.Sprintf("%dp", h)
		}
	} else {
		switch strings.ToLower(res) {
		case "2160p", "4k", "uhd":
			res = "4K"
		case "1080p", "fhd":
			res = "1080p"
		case "720p", "hd":
			res = "720p"
		}
	}

	hdr := strings.TrimSpace(tp.HDR)
	if strings.EqualFold(hdr, "sdr") {
		hdr = ""
	} else if hdr != "" {
		hdr = strings.ToUpper(hdr)
	}

	codec := strings.TrimSpace(r.videoCodec)
	if codec == "" {
		codec = strings.TrimSpace(tp.VideoCodec)
	}
	switch strings.ToLower(codec) {
	case "hevc", "h265", "h.265", "x265":
		codec = "HEVC"
	case "h264", "h.264", "avc", "x264":
		codec = "H.264"
	case "av1":
		codec = "AV1"
	case "vp9":
		codec = "VP9"
	default:
		codec = strings.ToUpper(codec)
	}

	parts := make([]string, 0, 4)
	if res != "" {
		parts = append(parts, res)
	}
	if hdr != "" {
		parts = append(parts, hdr)
	}
	if codec != "" {
		parts = append(parts, codec)
	}
	if len(parts) > 0 {
		return badge + " " + strings.Join(parts, " ")
	}
	if kind != "local" {
		if p := strings.TrimSpace(r.effectiveProviderID()); p != "" && p != "local" {
			return badge + " " + p
		}
	}
	if base := strings.TrimSpace(filepath.Base(r.filePath)); base != "" && base != "." && base != "/" {
		return badge + " " + base
	}
	return badge
}

func (r mediaSourceRow) effectiveWorkID() string {
	if strings.TrimSpace(r.workID) != "" {
		return r.workID
	}
	return r.itemID
}

func (r mediaSourceRow) effectiveProviderID() string {
	if strings.TrimSpace(r.providerID) != "" {
		return r.providerID
	}
	return r.pluginID
}

func (r mediaSourceRow) effectiveRemoteRef() string {
	if strings.TrimSpace(r.remoteRef) != "" {
		return r.remoteRef
	}
	return r.pluginFileID
}

func (r mediaSourceRow) effectiveTargetURL() string {
	if strings.TrimSpace(r.strmTarget) != "" {
		return r.strmTarget
	}
	return r.remoteRef
}

func (r mediaSourceRow) isCloudSource() bool {
	if r.sourceKind == "virtual" {
		return true
	}
	switch r.kind {
	case "virtual", "virtual_strm", "http_strm":
		return true
	}
	return false
}

func (s *Server) loadMediaSources(ctx context.Context, itemID, mediaSourceID string) []MediaSourceInfo {
	sess, _ := ctx.Value(sessionContextKey).(*auth.AuthSession)
	allowTranscode := s.transcode != nil && s.cfg.Get().EnableTranscoding && (sess == nil || sess.User.AllowsTranscode())

	var itemWorkID string
	_ = s.db.QueryRowContext(ctx, `SELECT COALESCE(work_id, '') FROM media_items WHERE id = ?`, itemID).Scan(&itemWorkID)

	where := []string{"missing = 0", "health_state != 'unavailable'"}
	var args []any
	if strings.TrimSpace(itemWorkID) != "" {
		where = append(where, "(item_id = ? OR work_id = ?)")
		args = append(args, itemID, itemWorkID)
	} else {
		where = append(where, "item_id = ?")
		args = append(args, itemID)
	}
	if sess != nil {
		if libCond, libArgs := userLibraryFilterSQL(sess.User, "library_id"); libCond != "" {
			where = append(where, "(library_id IS NULL OR library_id = '' OR "+libCond+")")
			args = append(args, libArgs...)
		}
	}

	rows, err := s.db.QueryContext(ctx, `
		SELECT id, COALESCE(item_id,''), COALESCE(library_id,''), COALESCE(work_id,''), provider_id, source_kind, remote_ref,
		       file_path, kind, strm_target, plugin_id, plugin_file_id, container, video_codec, audio_codec,
		       width, height, bitrate, size_bytes, runtime_ticks, COALESCE(tech_profile_json,'{}'), priority, health_state, missing
		FROM media_sources
		WHERE `+strings.Join(where, " AND ")+`
		ORDER BY CASE health_state WHEN 'healthy' THEN 0 WHEN 'degraded' THEN 1 ELSE 2 END ASC, priority DESC, created_at ASC
	`, args...)
	if err != nil {
		return nil
	}
	defer rows.Close()

	var out []MediaSourceInfo
	for rows.Next() {
		var r mediaSourceRow
		var miss int
		if err := rows.Scan(
			&r.id, &r.itemID, &r.libraryID, &r.workID, &r.providerID, &r.sourceKind, &r.remoteRef,
			&r.filePath, &r.kind, &r.strmTarget, &r.pluginID, &r.pluginFileID, &r.container, &r.videoCodec, &r.audioCodec,
			&r.width, &r.height, &r.bitrate, &r.sizeBytes, &r.runtimeTicks, &r.techProfileJSON, &r.priority, &r.healthState, &miss,
		); err != nil {
			continue
		}
		if mediaSourceID != "" && r.id != mediaSourceID {
			continue
		}
		var tp sourceTechProfile
		if strings.TrimSpace(r.techProfileJSON) != "" {
			_ = json.Unmarshal([]byte(r.techProfileJSON), &tp)
		}

		container := r.container
		if container == "" {
			container = tp.Container
		}
		if container == "" || container == "strm" {
			container = "mp4"
		}
		videoCodec := r.videoCodec
		if videoCodec == "" {
			videoCodec = tp.VideoCodec
		}
		audioCodec := r.audioCodec
		if audioCodec == "" {
			audioCodec = tp.AudioCodec
		}
		width := r.width
		if width <= 0 {
			width = tp.Width
		}
		height := r.height
		if height <= 0 {
			height = tp.Height
		}
		bitrate := r.bitrate
		if bitrate <= 0 {
			bitrate = tp.Bitrate
		}
		sizeBytes := r.sizeBytes
		if sizeBytes <= 0 {
			sizeBytes = tp.SizeBytes
		}

		streams := make([]MediaStream, 0, 4)
		if videoCodec != "" {
			streams = append(streams, MediaStream{
				Codec:     videoCodec,
				Type:      "Video",
				Index:     0,
				IsDefault: true,
				Width:     width,
				Height:    height,
				BitRate:   bitrate,
			})
		}
		if audioCodec != "" {
			streams = append(streams, MediaStream{
				Codec:     audioCodec,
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
		isLive := r.kind == "live" || r.sourceKind == "live"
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
			Size:                 sizeBytes,
			Name:                 formatMediaSourceDisplayName(r, tp),
			IsRemote:             isRemote,
			IsInfiniteStream:     isLive,
			RunTimeTicks:         r.runtimeTicks,
			SupportsTranscoding:  allowTranscode && !r.isCloudSource(),
			SupportsDirectStream: true,
			SupportsDirectPlay:   true,
			MediaStreams:         streams,
			DirectStreamUrl:      fmt.Sprintf("/Videos/%s/stream?MediaSourceId=%s&Static=true", itemID, r.id),
			Bitrate:              bitrate,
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

type playbackDeviceProfile struct {
	MaxStreamingBitrate int64 `json:"MaxStreamingBitrate"`
}

type playbackInfoReq struct {
	MediaSourceId         string                 `json:"MediaSourceId"`
	MaxStreamingBitrate   int64                  `json:"MaxStreamingBitrate"`
	NetworkBandwidthBps   int64                  `json:"NetworkBandwidthBps"`
	EstimatedBandwidthBps int64                  `json:"EstimatedBandwidthBps"`
	MaxWidth              int                    `json:"MaxWidth"`
	MaxHeight             int                    `json:"MaxHeight"`
	EnableDirectPlay      *bool                  `json:"EnableDirectPlay"`
	EnableDirectStream    *bool                  `json:"EnableDirectStream"`
	EnableTranscoding     *bool                  `json:"EnableTranscoding"`
	EnableAdaptiveBitrate *bool                  `json:"EnableAdaptiveBitrate"`
	SubtitleStreamIndex   *int                   `json:"SubtitleStreamIndex"`
	StartTimeTicks        int64                  `json:"StartTimeTicks"`
	SegmentContainer      string                 `json:"SegmentContainer"`
	DeviceProfile         *playbackDeviceProfile `json:"DeviceProfile"`
}

func (s *Server) handlePlaybackInfo(w http.ResponseWriter, r *http.Request, params map[string]string) {
	itemID := params["itemId"]
	sess := sessionFromReq(r)
	if sess != nil && !sess.User.AllowsPlay() {
		writeJSON(w, http.StatusForbidden, PlaybackInfoResponse{
			MediaSources: []MediaSourceInfo{},
			ErrorCode:    "NotAllowed",
		})
		return
	}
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
	if req.MaxStreamingBitrate == 0 && req.DeviceProfile != nil && req.DeviceProfile.MaxStreamingBitrate > 0 {
		req.MaxStreamingBitrate = req.DeviceProfile.MaxStreamingBitrate
	}
	if req.MaxStreamingBitrate < 0 {
		// FR-50: reject invalid negative bitrate.
		writeJSON(w, http.StatusBadRequest, PlaybackInfoResponse{
			MediaSources: []MediaSourceInfo{},
			ErrorCode:    "NoCompatibleStream",
		})
		return
	}
	if req.MaxWidth == 0 && q.Get("MaxWidth") != "" {
		req.MaxWidth, _ = strconv.Atoi(q.Get("MaxWidth"))
	}
	if req.MaxHeight == 0 && q.Get("MaxHeight") != "" {
		req.MaxHeight, _ = strconv.Atoi(q.Get("MaxHeight"))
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
	if req.EnableAdaptiveBitrate == nil && q.Get("EnableAdaptiveBitrate") != "" {
		b := strings.EqualFold(q.Get("EnableAdaptiveBitrate"), "true")
		req.EnableAdaptiveBitrate = &b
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
		if s.livetv != nil {
			if ch, chErr := s.livetv.GetChannel(r.Context(), itemID); chErr == nil && ch.Enabled {
				if sess != nil && !sess.User.AllowsLiveTV() {
					writeJSON(w, http.StatusForbidden, PlaybackInfoResponse{
						MediaSources: []MediaSourceInfo{},
						ErrorCode:    "NotAllowed",
					})
					return
				}
				writeJSON(w, http.StatusOK, PlaybackInfoResponse{
					MediaSources:  []MediaSourceInfo{s.liveChannelMediaSource(*ch)},
					PlaySessionId: crypto.RandomGUID(),
				})
				return
			}
		}
		http.NotFound(w, r)
		return
	}
	if sess != nil {
		var libID string
		if qErr := s.db.QueryRowContext(r.Context(), `SELECT library_id FROM media_items WHERE id = ? AND missing = 0`, itemID).Scan(&libID); qErr == nil {
			if !sess.User.CanAccessLibrary(libID) {
				writeJSON(w, http.StatusForbidden, PlaybackInfoResponse{
					MediaSources: []MediaSourceInfo{},
					ErrorCode:    "NotAllowed",
				})
				return
			}
		}
	}

	playSessionID := crypto.RandomGUID()
	c := s.cfg.Get()
	transcodingAllowed := s.transcode != nil && c.EnableTranscoding && (sess == nil || sess.User.AllowsTranscode()) && (req.EnableTranscoding == nil || *req.EnableTranscoding)

	remoteIP := auth.ExtractRemoteIP(r, c.TrustedProxies)
	explicitNetSpeed := req.NetworkBandwidthBps
	if explicitNetSpeed <= 0 {
		explicitNetSpeed = req.EstimatedBandwidthBps
	}
	if explicitNetSpeed <= 0 {
		explicitNetSpeed = extractRequestNetworkSpeedBps(r)
	}
	if explicitNetSpeed > 0 {
		s.bw.SetExplicit(sess.Client.DeviceID, remoteIP, explicitNetSpeed)
	}

	measuredSpeed := explicitNetSpeed
	if measuredSpeed <= 0 && c.EnableAdaptiveTranscoding {
		measuredSpeed = s.bw.Estimate(sess.Client.DeviceID, remoteIP)
	}
	safeNetBudget := safeBitrateBudget(measuredSpeed)

	adaptiveRequested := (req.EnableAdaptiveBitrate != nil && *req.EnableAdaptiveBitrate) ||
		strings.EqualFold(q.Get("Adaptive"), "true") ||
		strings.EqualFold(q.Get("TranscodeMode"), "abr")

	effectiveBitrate := req.MaxStreamingBitrate
	if c.EnableAdaptiveTranscoding {
		if effectiveBitrate == 0 && safeNetBudget > 0 {
			if explicitNetSpeed > 0 || adaptiveRequested || (!sources[0].IsRemote && (req.EnableDirectPlay == nil || !*req.EnableDirectPlay)) {
				effectiveBitrate = safeNetBudget
			}
		} else if effectiveBitrate > 0 && explicitNetSpeed > 0 && safeNetBudget > 0 && safeNetBudget < effectiveBitrate {
			effectiveBitrate = safeNetBudget
		}
	}

	directDisabled := (req.EnableDirectPlay != nil && !*req.EnableDirectPlay) || (req.EnableDirectStream != nil && !*req.EnableDirectStream)
	bitrateTooLow := effectiveBitrate > 0 && sources[0].Bitrate > 0 && effectiveBitrate < sources[0].Bitrate
	resTooHigh := (req.MaxWidth > 0 || req.MaxHeight > 0) && exceedsDimensionCap(sources[0].MediaStreams, req.MaxWidth, req.MaxHeight)
	subBurnIn := strings.EqualFold(q.Get("SubtitleMethod"), "Encode") && req.SubtitleStreamIndex != nil && *req.SubtitleStreamIndex >= 0
	needTranscode := directDisabled || bitrateTooLow || resTooHigh || subBurnIn || (c.EnableAdaptiveTranscoding && adaptiveRequested)

	if needTranscode {
		fmtOut := c.TranscodeFormat
		if strings.EqualFold(req.SegmentContainer, "fmp4") || strings.EqualFold(req.SegmentContainer, "mp4") || strings.EqualFold(req.SegmentContainer, "m4s") {
			fmtOut = "fmp4"
		} else if strings.EqualFold(req.SegmentContainer, "ts") {
			fmtOut = "ts"
		}
		if fmtOut == "" {
			fmtOut = "ts"
		}

		playlistPath := "main.m3u8"
		if c.EnableAdaptiveTranscoding && adaptiveRequested {
			playlistPath = "master.m3u8"
		}

		compatible := make([]MediaSourceInfo, 0, len(sources))
		for i := range sources {
			if sources[i].IsRemote {
				// R-G08: cloud sources cannot transcode (ADR-010), so when the
				// client disables direct play we still keep the source
				// advertised as direct-play-only and let the client decide —
				// ejecting it produced a blanket 400 NoCompatibleStream for
				// pure-cloud libraries.
				sources[i].SupportsTranscoding = false
				sources[i].TranscodingUrl = ""
				sources[i].SupportsDirectPlay = true
				sources[i].SupportsDirectStream = true
				compatible = append(compatible, sources[i])
				continue
			}
			if !transcodingAllowed {
				continue
			}
			uParams := url.Values{}
			uParams.Set("MediaSourceId", sources[i].Id)
			uParams.Set("PlaySessionId", playSessionID)
			uParams.Set("Container", fmtOut)
			if effectiveBitrate > 0 {
				uParams.Set("MaxStreamingBitrate", strconv.FormatInt(effectiveBitrate, 10))
			}
			if req.MaxWidth > 0 {
				uParams.Set("MaxWidth", strconv.Itoa(req.MaxWidth))
			}
			if req.MaxHeight > 0 {
				uParams.Set("MaxHeight", strconv.Itoa(req.MaxHeight))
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
			sources[i].TranscodingUrl = fmt.Sprintf("/Videos/%s/%s?%s", itemID, playlistPath, uParams.Encode())
			sources[i].TranscodingSubProtocol = "hls"
			sources[i].TranscodingContainer = fmtOut
			compatible = append(compatible, sources[i])
		}
		if len(compatible) == 0 {
			writeJSON(w, http.StatusBadRequest, PlaybackInfoResponse{
				MediaSources: []MediaSourceInfo{},
				ErrorCode:    "NoCompatibleStream",
			})
			return
		}
		sources = compatible
	}

	writeJSON(w, http.StatusOK, PlaybackInfoResponse{
		MediaSources:  sources,
		PlaySessionId: playSessionID,
	})
}

func exceedsDimensionCap(streams []MediaStream, maxW, maxH int) bool {
	for _, st := range streams {
		if st.Type != "Video" {
			continue
		}
		if maxW > 0 && st.Width > maxW {
			return true
		}
		if maxH > 0 && st.Height > maxH {
			return true
		}
	}
	return false
}

// handleSpeedTest streams deterministic zero-overhead bytes so clients can measure real downlink throughput.
func (s *Server) handleSpeedTest(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	size := int64(512 * 1024)
	if raw := strings.TrimSpace(r.URL.Query().Get("bytes")); raw != "" {
		if v, err := strconv.ParseInt(raw, 10, 64); err == nil {
			size = v
		}
	}
	if size < 64*1024 {
		size = 64 * 1024
	}
	if size > 4*1024*1024 {
		size = 4 * 1024 * 1024
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	var chunk [32 * 1024]byte
	rem := size
	for rem > 0 {
		n := int64(len(chunk))
		if rem < n {
			n = rem
		}
		if _, err := w.Write(chunk[:n]); err != nil {
			return
		}
		rem -= n
	}
}

// handleHLSMasterPlaylist serves a multi-variant HLS ABR master playlist (#EXT-X-STREAM-INF)
// ordered by the client's observed network speed so players can switch resolution/bitrate dynamically.
func (s *Server) handleHLSMasterPlaylist(w http.ResponseWriter, r *http.Request, params map[string]string) {
	if s.transcode == nil {
		http.Error(w, "transcoding unavailable", http.StatusNotImplemented)
		return
	}
	c := s.cfg.Get()
	if !c.EnableTranscoding {
		http.Error(w, "transcoding disabled", http.StatusBadRequest)
		return
	}
	if !c.EnableAdaptiveTranscoding {
		s.handleHLSPlaylist(w, r, params)
		return
	}

	sess := sessionFromReq(r)
	if sess != nil && !sess.User.AllowsPlay() {
		http.Error(w, "forbidden: media playback is disabled for this user", http.StatusForbidden)
		return
	}
	itemID := params["itemId"]
	q := r.URL.Query()
	sourceID := strings.TrimSpace(q.Get("MediaSourceId"))
	src, err := s.pickSource(r.Context(), itemID, sourceID)
	if err != nil {
		if s.livetv != nil {
			if ch, chErr := s.livetv.GetChannel(r.Context(), itemID); chErr == nil && ch.Enabled {
				if sess != nil && !sess.User.AllowsLiveTV() {
					http.Error(w, "forbidden: live tv access denied", http.StatusForbidden)
					return
				}
				if sErr := s.livetv.StreamChannel(r.Context(), w, r, ch.ID); sErr != nil {
					http.Error(w, "live channel stream delivery failed", http.StatusBadGateway)
				}
				return
			}
		}
		http.NotFound(w, r)
		return
	}
	if sess != nil {
		if !sess.User.AllowsTranscode() {
			http.Error(w, "forbidden: transcoding is disabled for this user", http.StatusForbidden)
			return
		}
		if !sess.User.CanAccessLibrary(src.libraryID) {
			http.Error(w, "forbidden: library access denied", http.StatusForbidden)
			return
		}
	}
	if src.isCloudSource() {
		http.Error(w, "cloud/virtual media sources do not support transcoding", http.StatusBadRequest)
		return
	}

	maxBitrate, err := strconv.ParseInt(q.Get("MaxStreamingBitrate"), 10, 64)
	if q.Get("MaxStreamingBitrate") != "" && (err != nil || maxBitrate < 0) {
		http.Error(w, "invalid MaxStreamingBitrate", http.StatusBadRequest)
		return
	}
	maxWidth, _ := strconv.Atoi(q.Get("MaxWidth"))
	maxHeight, _ := strconv.Atoi(q.Get("MaxHeight"))

	deviceID := ""
	if sess != nil {
		deviceID = sess.Client.DeviceID
	}
	remoteIP := auth.ExtractRemoteIP(r, c.TrustedProxies)
	netSpeed := extractRequestNetworkSpeedBps(r)
	if netSpeed > 0 {
		s.bw.SetExplicit(deviceID, remoteIP, netSpeed)
	} else {
		netSpeed = s.bw.Estimate(deviceID, remoteIP)
	}
	safeBudget := safeBitrateBudget(netSpeed)

	variants := transcode.BuildAdaptiveLadder(src.width, src.height, src.bitrate, maxBitrate, maxWidth, maxHeight)
	if safeBudget > 0 && len(variants) > 1 {
		// Move the best-matching variant for current network speed to index 0 so ABR starts buffer-free.
		bestIdx := len(variants) - 1
		for i, v := range variants {
			if v.TotalBandwidth <= safeBudget {
				bestIdx = i
				break
			}
		}
		if bestIdx > 0 {
			best := variants[bestIdx]
			copy(variants[1:bestIdx+1], variants[0:bestIdx])
			variants[0] = best
		}
	}

	fmtOut := strings.ToLower(strings.TrimSpace(q.Get("Container")))
	if fmtOut != "fmp4" && fmtOut != "ts" {
		fmtOut = c.TranscodeFormat
		if fmtOut != "fmp4" {
			fmtOut = "ts"
		}
	}
	hlsVersion := 3
	if fmtOut == "fmp4" {
		hlsVersion = 6
	}

	playSessionID := strings.TrimSpace(q.Get("PlaySessionId"))
	if playSessionID == "" {
		playSessionID = crypto.RandomGUID()
	}

	var b strings.Builder
	b.WriteString("#EXTM3U\n")
	fmt.Fprintf(&b, "#EXT-X-VERSION:%d\n", hlsVersion)
	for _, v := range variants {
		vp := url.Values{}
		vp.Set("MediaSourceId", src.id)
		vp.Set("PlaySessionId", playSessionID)
		vp.Set("Container", fmtOut)
		vp.Set("MaxStreamingBitrate", strconv.FormatInt(v.TotalBandwidth, 10))
		vp.Set("MaxWidth", strconv.Itoa(v.Width))
		vp.Set("MaxHeight", strconv.Itoa(v.Height))
		if st := strings.TrimSpace(q.Get("StartTimeTicks")); st != "" {
			vp.Set("StartTimeTicks", st)
		}
		if si := strings.TrimSpace(q.Get("SubtitleStreamIndex")); si != "" {
			vp.Set("SubtitleStreamIndex", si)
		}
		if sm := strings.TrimSpace(q.Get("SubtitleMethod")); sm != "" {
			vp.Set("SubtitleMethod", sm)
		}
		if tok := auth.ExtractJellyfinToken(r); tok != "" && (q.Get("api_key") != "" || q.Get("ApiKey") != "") {
			vp.Set("api_key", tok)
		}
		fmt.Fprintf(&b, "#EXT-X-STREAM-INF:BANDWIDTH=%d,AVERAGE-BANDWIDTH=%d,RESOLUTION=%dx%d,CODECS=\"avc1.640028,mp4a.40.2\"\n",
			v.TotalBandwidth, v.TotalBandwidth, v.Width, v.Height)
		fmt.Fprintf(&b, "/Videos/%s/main.m3u8?%s\n", itemID, vp.Encode())
	}

	w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte(b.String()))
}

func (s *Server) handleHLSPlaylist(w http.ResponseWriter, r *http.Request, params map[string]string) {
	if s.transcode == nil {
		http.Error(w, "transcoding unavailable", http.StatusNotImplemented)
		return
	}
	sess := sessionFromReq(r)
	if sess != nil && !sess.User.AllowsPlay() {
		http.Error(w, "forbidden: media playback is disabled for this user", http.StatusForbidden)
		return
	}
	itemID := params["itemId"]
	q := r.URL.Query()
	sourceID := strings.TrimSpace(q.Get("MediaSourceId"))
	src, err := s.pickSource(r.Context(), itemID, sourceID)
	if err != nil {
		if s.livetv != nil {
			if ch, chErr := s.livetv.GetChannel(r.Context(), itemID); chErr == nil && ch.Enabled {
				if sess != nil && !sess.User.AllowsLiveTV() {
					http.Error(w, "forbidden: live tv access denied", http.StatusForbidden)
					return
				}
				if sErr := s.livetv.StreamChannel(r.Context(), w, r, ch.ID); sErr != nil {
					http.Error(w, "live channel stream delivery failed", http.StatusBadGateway)
				}
				return
			}
		}
		http.NotFound(w, r)
		return
	}
	if sess != nil {
		if !sess.User.AllowsTranscode() {
			http.Error(w, "forbidden: transcoding is disabled for this user", http.StatusForbidden)
			return
		}
		if !sess.User.CanAccessLibrary(src.libraryID) {
			http.Error(w, "forbidden: library access denied", http.StatusForbidden)
			return
		}
	}
	if src.isCloudSource() {
		http.Error(w, "cloud/virtual media sources do not support transcoding", http.StatusBadRequest)
		return
	}

	inputPath := src.filePath
	switch src.kind {
	case "local":
		if src.strmTarget != "" {
			inputPath = src.strmTarget
		}
	default:
		http.Error(w, "unsupported media source kind", http.StatusBadRequest)
		return
	}

	maxBitrate, _ := strconv.ParseInt(q.Get("MaxStreamingBitrate"), 10, 64)
	if maxBitrate < 0 {
		http.Error(w, "invalid MaxStreamingBitrate", http.StatusBadRequest)
		return
	}
	maxWidth, _ := strconv.Atoi(q.Get("MaxWidth"))
	maxHeight, _ := strconv.Atoi(q.Get("MaxHeight"))
	c := s.cfg.Get()
	deviceID := ""
	if sess != nil {
		deviceID = sess.Client.DeviceID
	}
	remoteIP := auth.ExtractRemoteIP(r, c.TrustedProxies)
	if netSpeed := extractRequestNetworkSpeedBps(r); netSpeed > 0 {
		s.bw.SetExplicit(deviceID, remoteIP, netSpeed)
		if maxBitrate == 0 && c.EnableAdaptiveTranscoding {
			maxBitrate = safeBitrateBudget(netSpeed)
		}
	} else if maxBitrate == 0 && c.EnableAdaptiveTranscoding {
		if est := s.bw.Estimate(deviceID, remoteIP); est > 0 {
			maxBitrate = safeBitrateBudget(est)
		}
	}
	startTicks, _ := strconv.ParseInt(q.Get("StartTimeTicks"), 10, 64)
	subIdx := -1
	subRelIdx := -1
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
		subCodec, subRelIdx = probe.ProbeEmbeddedSubtitle(r.Context(), c.FFprobePath, inputPath, subIdx)
	}

	startAt := time.Now()
	info, err := s.transcode.StartOrReuse(r.Context(), transcode.SessionRequest{
		PlaySessionID:         q.Get("PlaySessionId"),
		UserID:                sess.User.ID,
		DeviceID:              sess.Client.DeviceID,
		ItemID:                itemID,
		MediaSourceID:         src.id,
		InputPath:             inputPath,
		Format:                q.Get("Container"),
		MaxBitrate:            maxBitrate,
		SourceWidth:           src.width,
		SourceHeight:          src.height,
		SourceBitrate:         src.bitrate,
		SourceVideoCodec:      src.videoCodec,
		MaxWidth:              maxWidth,
		MaxHeight:             maxHeight,
		StartTicks:            startTicks,
		SubtitleFile:          subFile,
		SubtitleStreamIndex:   subIdx,
		SubtitleRelativeIndex: subRelIdx,
		SubtitleCodec:         subCodec,
		SubtitleMethod:        subMethod,
	})
	if err != nil {
		if r.Context().Err() != nil || errors.Is(err, context.Canceled) {
			return
		}
		clientName := ""
		if sess != nil {
			clientName = sess.Client.ClientName
		}
		dev := strings.TrimSpace(c.TranscodeDevice)
		if dev == "" {
			dev = strings.TrimSpace(c.TranscodeBackend)
		}
		traceCtx, cancelTrace := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
		_ = s.deliveryEngine().RecordTrace(traceCtx, delivery.DeliveryTrace{
			WorkID:         src.effectiveWorkID(),
			SourceID:       src.id,
			ClientName:     clientName,
			Decision:       delivery.DecisionTranscode,
			Device:         dev,
			Codec:          transcode.FormatCodecDisplay(src.videoCodec),
			FallbackReason: delivery.RedactText(err.Error()),
			UpstreamStatus: http.StatusInternalServerError,
			LatencyMs:      time.Since(startAt).Milliseconds(),
		})
		cancelTrace()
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
	{
		clientName := ""
		if sess != nil {
			clientName = sess.Client.ClientName
		}
		traceDevice, traceCodec := transcode.FormatTraceDeviceAndCodec(info)
		_ = s.deliveryEngine().RecordTrace(r.Context(), delivery.DeliveryTrace{
			WorkID:         src.effectiveWorkID(),
			SourceID:       src.id,
			ClientName:     clientName,
			Decision:       delivery.DecisionTranscode,
			Device:         traceDevice,
			Codec:          traceCodec,
			FallbackReason: info.FallbackReason,
			UpstreamStatus: http.StatusOK,
			LatencyMs:      time.Since(startAt).Milliseconds(),
		})
	}

	playlistBytes, err := os.ReadFile(filepath.Join(info.TempDir, "stream.m3u8"))
	if err != nil {
		http.Error(w, "playlist unavailable", http.StatusInternalServerError)
		return
	}

	tokQuery := ""
	if tok := auth.ExtractJellyfinToken(r); tok != "" && (q.Get("api_key") != "" || q.Get("ApiKey") != "") {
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

func (s *Server) itemLibraryID(ctx context.Context, itemID string) (string, bool) {
	if s.db == nil || itemID == "" {
		return "", false
	}
	var libID string
	if err := s.db.QueryRowContext(ctx, `SELECT library_id FROM media_items WHERE id = ?`, itemID).Scan(&libID); err != nil {
		return "", false
	}
	return libID, true
}

func (s *Server) handleHLSSegment(w http.ResponseWriter, r *http.Request, params map[string]string) {
	if s.transcode == nil {
		http.NotFound(w, r)
		return
	}
	sess := sessionFromReq(r)
	if sess != nil && (!sess.User.AllowsPlay() || !sess.User.AllowsTranscode()) {
		http.Error(w, "forbidden: media transcoding is disabled for this user", http.StatusForbidden)
		return
	}
	tSess, ok := s.transcode.GetSession(params["transcodeId"])
	if !ok {
		http.NotFound(w, r)
		return
	}
	if sess != nil && !sess.User.IsAdmin() {
		if tSess.UserID != "" && tSess.UserID != sess.User.ID {
			http.Error(w, "forbidden: session owned by another user", http.StatusForbidden)
			return
		}
		if tSess.ItemID != "" {
			if libID, found := s.itemLibraryID(r.Context(), tSess.ItemID); found && !sess.User.CanAccessLibrary(libID) {
				http.Error(w, "forbidden: library access denied", http.StatusForbidden)
				return
			}
		}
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
	remoteIP := auth.ExtractRemoteIP(r, s.cfg.Get().TrustedProxies)
	sw := &statusCaptureWriter{ResponseWriter: w, status: http.StatusOK}
	startAt := time.Now()
	http.ServeFile(sw, r, segPath)
	if sw.status >= 200 && sw.status < 300 && sess != nil {
		s.bw.RecordTransfer(sess.Client.DeviceID, remoteIP, sw.bytes, time.Since(startAt))
	}
}

func (s *Server) handleDeleteActiveEncodings(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	sess := sessionFromReq(r)
	if sess == nil {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if s.transcode != nil {
		q := r.URL.Query()
		s.transcode.StopByPlaySessionOrDeviceForUser(sess.User.ID, sess.User.IsAdmin(), strings.TrimSpace(q.Get("PlaySessionId")), strings.TrimSpace(q.Get("DeviceId")))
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
	if sess != nil && !sess.User.AllowsPlay() {
		http.Error(w, "forbidden: media playback is disabled for this user", http.StatusForbidden)
		return
	}
	itemID := params["itemId"]
	sourceID := strings.TrimSpace(r.URL.Query().Get("MediaSourceId"))

	src, err := s.pickSource(r.Context(), itemID, sourceID)
	if err != nil {
		if s.livetv != nil {
			if ch, chErr := s.livetv.GetChannel(r.Context(), itemID); chErr == nil && ch.Enabled {
				if sess != nil && !sess.User.AllowsLiveTV() {
					http.Error(w, "forbidden: live tv access denied", http.StatusForbidden)
					return
				}
				if sErr := s.livetv.StreamChannel(r.Context(), w, r, ch.ID); sErr != nil {
					http.Error(w, "live channel stream delivery failed", http.StatusBadGateway)
				}
				return
			}
		}
		http.NotFound(w, r)
		return
	}
	if sess != nil && !sess.User.CanAccessLibrary(src.libraryID) {
		http.Error(w, "forbidden: library access denied", http.StatusForbidden)
		return
	}

	startTime := time.Now()
	statusCode := http.StatusOK
	clientName := ""
	remoteIP := ""
	if sess != nil {
		clientName = sess.Client.ClientName
		remoteIP = auth.ExtractRemoteIP(r, s.cfg.Get().TrustedProxies)
	}

	if s.events != nil && sess != nil {
		s.events.RecordEvent(r.Context(), "playback_started", map[string]any{
			"item_id":     itemID,
			"source_kind": src.kind,
			"client_name": clientName,
			"user_id":     sess.User.ID,
		})
	}

	dreq := delivery.DeliveryRequest{
		WorkID:     src.effectiveWorkID(),
		SourceID:   src.id,
		ProviderID: src.effectiveProviderID(),
		RemoteRef:  src.effectiveRemoteRef(),
		ClientName: clientName,
		ClientIP:   remoteIP,
		UserAgent:  strings.TrimSpace(r.Header.Get("User-Agent")),
		Container:  src.container,
		// R-G06: when a 302 direct link fails upstream (e.g. expired link
		// returning 403), clients re-enter this endpoint with force_proxy=1
		// and the server proxies the stream instead of redirecting again.
		ForceProxy: strings.TrimSpace(r.URL.Query().Get("force_proxy")) == "1",
	}

	switch src.kind {
	case "local":
		localPath := src.filePath
		if src.strmTarget != "" {
			localPath = src.strmTarget
		}
		sw := &statusCaptureWriter{ResponseWriter: w, status: http.StatusOK}
		if err := s.deliveryEngine().DeliverLocal(r.Context(), sw, r, dreq, localPath); err != nil {
			if !sw.wroteHeader {
				http.NotFound(w, r)
			}
			return
		}
		statusCode = sw.status
		if sw.status >= 200 && sw.status < 300 && sess != nil {
			s.bw.RecordTransfer(sess.Client.DeviceID, remoteIP, sw.bytes, time.Since(startTime))
		}

	case "http_strm":
		targetURL := src.effectiveTargetURL()
		if s.delivery == nil && s.strm != nil {
			sw := &statusCaptureWriter{ResponseWriter: w, status: http.StatusOK}
			var dErr error
			if dreq.ForceProxy {
				if pd, ok := s.strm.(strmProxyDeliverer); ok {
					dErr = pd.DeliverHTTPStrmProxy(r.Context(), sw, r, itemID, targetURL)
				} else {
					dErr = s.deliveryEngine().DeliverRemoteStream(r.Context(), sw, r, dreq, targetURL, nil, delivery.ModeProxy)
				}
			} else {
				dErr = s.strm.DeliverHTTPStrm(r.Context(), sw, r, itemID, targetURL)
			}
			if dErr != nil {
				if s.logger != nil {
					s.logger.Warn("http strm delivery failed", "item_id", itemID, "err", telemetry.RedactURLsInText(dErr.Error()))
				}
				if !sw.wroteHeader {
					http.Error(w, "upstream stream delivery failed", http.StatusBadGateway)
				}
				statusCode = http.StatusBadGateway
			} else {
				statusCode = sw.status
			}
		} else {
			sw := &statusCaptureWriter{ResponseWriter: w, status: http.StatusOK}
			if err := s.deliveryEngine().DeliverRemoteStream(r.Context(), sw, r, dreq, targetURL, nil, delivery.ModeRedirect); err != nil {
				if s.logger != nil {
					s.logger.Warn("http strm delivery failed", "item_id", itemID, "err", telemetry.RedactURLsInText(err.Error()))
				}
				if !sw.wroteHeader {
					http.Error(w, "upstream stream delivery failed", http.StatusBadGateway)
				}
				statusCode = http.StatusBadGateway
			} else {
				statusCode = sw.status
			}
		}

	case "virtual_strm", "virtual":
		if s.delivery != nil {
			sw := &statusCaptureWriter{ResponseWriter: w, status: http.StatusOK}
			if err := s.delivery.DeliverVirtual(r.Context(), sw, r, dreq); err != nil {
				if s.logger != nil {
					s.logger.Warn("virtual stream delivery failed", "item_id", itemID, "provider_id", dreq.ProviderID, "err", telemetry.RedactURLsInText(err.Error()))
				}
				statusCode = http.StatusBadGateway
				if errors.Is(err, os.ErrNotExist) {
					statusCode = http.StatusNotFound
				}
				if !sw.wroteHeader {
					http.Error(w, fmt.Sprintf("plugin %s stream delivery failed", dreq.ProviderID), statusCode)
				}
			} else {
				statusCode = sw.status
			}
		} else if s.strm == nil {
			http.Error(w, "strm deliverer unavailable", http.StatusBadGateway)
			statusCode = http.StatusBadGateway
		} else {
			sw := &statusCaptureWriter{ResponseWriter: w, status: http.StatusOK}
			var dErr error
			if dreq.ForceProxy {
				if pd, ok := s.strm.(strmProxyDeliverer); ok {
					dErr = pd.DeliverVirtualStrmProxy(r.Context(), sw, r, itemID, src.id, dreq.ProviderID, dreq.RemoteRef, clientName)
				} else {
					dErr = errors.New("strm deliverer does not support force_proxy")
				}
			} else {
				dErr = s.strm.DeliverVirtualStrm(r.Context(), sw, r, itemID, src.id, dreq.ProviderID, dreq.RemoteRef, clientName)
			}
			if dErr != nil {
				if s.logger != nil {
					s.logger.Warn("virtual strm delivery failed", "item_id", itemID, "plugin_id", dreq.ProviderID, "err", telemetry.RedactURLsInText(dErr.Error()))
				}
				statusCode = http.StatusBadGateway
				if errors.Is(dErr, os.ErrNotExist) {
					statusCode = http.StatusNotFound
				}
				if !sw.wroteHeader {
					http.Error(w, fmt.Sprintf("plugin %s stream delivery failed", dreq.ProviderID), statusCode)
				}
			} else {
				statusCode = sw.status
			}
		}

	case "live":
		targetURL := src.effectiveTargetURL()
		dreq.IsLive = true
		sw := &statusCaptureWriter{ResponseWriter: w, status: http.StatusOK}
		if err := s.deliveryEngine().DeliverRemoteStream(r.Context(), sw, r, dreq, targetURL, nil, delivery.ModeProxy); err != nil {
			if s.logger != nil {
				s.logger.Warn("live source delivery failed", "item_id", itemID, "err", telemetry.RedactURLsInText(err.Error()))
			}
			if !sw.wroteHeader {
				http.Error(w, "live stream delivery failed", http.StatusBadGateway)
			}
			statusCode = http.StatusBadGateway
		} else {
			statusCode = sw.status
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
	sess := sessionFromReq(r)
	if sess != nil {
		if !sess.User.AllowsPlay() {
			http.Error(w, "forbidden: media playback is disabled for this user", http.StatusForbidden)
			return
		}
		if libID, found := s.itemLibraryID(r.Context(), itemID); found && !sess.User.CanAccessLibrary(libID) {
			http.Error(w, "forbidden: library access denied", http.StatusForbidden)
			return
		}
	}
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
	sess := sessionFromReq(r)
	if sess != nil && !sess.User.AllowsDownload() {
		http.Error(w, "forbidden: content downloading is disabled for this user", http.StatusForbidden)
		return
	}
	itemID := params["itemId"]
	src, err := s.pickSource(r.Context(), itemID, r.URL.Query().Get("MediaSourceId"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if sess != nil && !sess.User.CanAccessLibrary(src.libraryID) {
		http.Error(w, "forbidden: library access denied", http.StatusForbidden)
		return
	}
	dreq := delivery.DeliveryRequest{
		WorkID:     src.effectiveWorkID(),
		SourceID:   src.id,
		ProviderID: src.effectiveProviderID(),
		RemoteRef:  src.effectiveRemoteRef(),
		ClientName: "download",
		ClientIP:   auth.ExtractRemoteIP(r, s.cfg.Get().TrustedProxies),
		UserAgent:  strings.TrimSpace(r.Header.Get("User-Agent")),
		Container:  src.container,
		ForceProxy: strings.TrimSpace(r.URL.Query().Get("force_proxy")) == "1",
	}
	switch src.kind {
	case "local":
		localPath := src.filePath
		if src.strmTarget != "" {
			localPath = src.strmTarget
		}
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filepath.Base(localPath)))
		sw := &statusCaptureWriter{ResponseWriter: w, status: http.StatusOK}
		if err := s.deliveryEngine().DeliverLocal(r.Context(), sw, r, dreq, localPath); err != nil && !sw.wroteHeader {
			http.NotFound(w, r)
		}
		return
	case "http_strm":
		targetURL := src.effectiveTargetURL()
		sw := &statusCaptureWriter{ResponseWriter: w, status: http.StatusOK}
		if err := s.deliveryEngine().DeliverRemoteStream(r.Context(), sw, r, dreq, targetURL, nil, delivery.ModeRedirect); err != nil && !sw.wroteHeader {
			http.Error(w, "download delivery failed", http.StatusBadGateway)
		}
		return
	case "virtual_strm", "virtual":
		if s.delivery != nil {
			sw := &statusCaptureWriter{ResponseWriter: w, status: http.StatusOK}
			if err := s.delivery.DeliverVirtual(r.Context(), sw, r, dreq); err != nil && !sw.wroteHeader {
				http.Error(w, "download unavailable for virtual source", http.StatusBadGateway)
			}
			return
		}
		if s.strm != nil {
			sw := &statusCaptureWriter{ResponseWriter: w, status: http.StatusOK}
			var dErr error
			if dreq.ForceProxy {
				if pd, ok := s.strm.(strmProxyDeliverer); ok {
					dErr = pd.DeliverVirtualStrmProxy(r.Context(), sw, r, itemID, src.id, dreq.ProviderID, dreq.RemoteRef, "download")
				} else {
					dErr = errors.New("strm deliverer does not support force_proxy")
				}
			} else {
				dErr = s.strm.DeliverVirtualStrm(r.Context(), sw, r, itemID, src.id, dreq.ProviderID, dreq.RemoteRef, "download")
			}
			if dErr != nil && !sw.wroteHeader {
				http.Error(w, "download unavailable for strm source", http.StatusBadGateway)
			}
			return
		}
		http.Error(w, "download unavailable for strm source", http.StatusBadGateway)
		return
	case "live":
		targetURL := src.effectiveTargetURL()
		dreq.IsLive = true
		sw := &statusCaptureWriter{ResponseWriter: w, status: http.StatusOK}
		if err := s.deliveryEngine().DeliverRemoteStream(r.Context(), sw, r, dreq, targetURL, nil, delivery.ModeRedirect); err != nil && !sw.wroteHeader {
			http.Error(w, "download unavailable for live source", http.StatusBadGateway)
		}
		return
	default:
		http.Error(w, "download unavailable for media source", http.StatusBadGateway)
	}
}

func (s *Server) pickSource(ctx context.Context, itemID, sourceID string) (*mediaSourceRow, error) {
	var itemWorkID, itemLibID string
	_ = s.db.QueryRowContext(ctx, `SELECT COALESCE(work_id, ''), COALESCE(library_id, '') FROM media_items WHERE id = ?`, itemID).Scan(&itemWorkID, &itemLibID)

	where := []string{"missing = 0", "health_state != 'unavailable'"}
	var args []any
	if strings.TrimSpace(itemWorkID) != "" {
		where = append(where, "(item_id = ? OR work_id = ?)")
		args = append(args, itemID, itemWorkID)
	} else {
		where = append(where, "item_id = ?")
		args = append(args, itemID)
	}
	if sourceID != "" {
		where = append(where, "id = ?")
		args = append(args, sourceID)
	}
	query := `SELECT id, COALESCE(item_id,''), COALESCE(library_id,''), COALESCE(work_id,''), provider_id, source_kind, remote_ref,
	                 file_path, kind, strm_target, plugin_id, plugin_file_id, container, video_codec, audio_codec,
	                 width, height, bitrate, size_bytes, runtime_ticks, COALESCE(tech_profile_json,'{}'), priority, health_state, missing
	          FROM media_sources WHERE ` + strings.Join(where, " AND ") + `
	          ORDER BY CASE health_state WHEN 'healthy' THEN 0 WHEN 'degraded' THEN 1 ELSE 2 END ASC, priority DESC, created_at ASC LIMIT 1`
	var r mediaSourceRow
	var miss int
	err := s.db.QueryRowContext(ctx, query, args...).Scan(
		&r.id, &r.itemID, &r.libraryID, &r.workID, &r.providerID, &r.sourceKind, &r.remoteRef,
		&r.filePath, &r.kind, &r.strmTarget, &r.pluginID, &r.pluginFileID,
		&r.container, &r.videoCodec, &r.audioCodec, &r.width, &r.height, &r.bitrate, &r.sizeBytes, &r.runtimeTicks,
		&r.techProfileJSON, &r.priority, &r.healthState, &miss,
	)
	if err != nil {
		return nil, err
	}
	if r.libraryID == "" {
		r.libraryID = itemLibID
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

// checkPlaybackWriteAccess 统一校验进度/已播/收藏写入前的库可见性、会话属主与条目一致性（R-G04）。
// 返回 code=0 表示允许写入；code=204 表示会话已停止按幂等空操作返回 204；其余为对应 HTTP 错误码。
func (s *Server) checkPlaybackWriteAccess(ctx context.Context, sess *auth.AuthSession, itemID, playSessionID string) (int, string) {
	if sess == nil {
		return http.StatusUnauthorized, "authentication required"
	}
	if itemID != "" {
		libID, found := s.itemLibraryID(ctx, itemID)
		if !found {
			return http.StatusNotFound, "item not found"
		}
		if libID != "" && !sess.User.CanAccessLibrary(libID) {
			return http.StatusForbidden, "forbidden: library access denied"
		}
	}
	if playSessionID != "" {
		var ownerID, sessItemID, state string
		err := s.db.QueryRowContext(ctx, `SELECT user_id, COALESCE(item_id, ''), state FROM playback_sessions WHERE play_session_id = ?`, playSessionID).Scan(&ownerID, &sessItemID, &state)
		if err == nil {
			if ownerID != sess.User.ID {
				return http.StatusForbidden, "forbidden: playback session belongs to another user"
			}
			if itemID != "" && sessItemID != "" && sessItemID != itemID {
				return http.StatusForbidden, "forbidden: itemId does not match playback session item"
			}
			if state == "stopped" {
				return http.StatusNoContent, ""
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return http.StatusInternalServerError, "failed to query playback session"
		}
	}
	return 0, ""
}

func writePlaybackCheckFailure(w http.ResponseWriter, code int, msg string) {
	if code == http.StatusNoContent {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	http.Error(w, msg, code)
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
	if code, msg := s.checkPlaybackWriteAccess(r.Context(), sess, req.ItemId, req.PlaySessionId); code != 0 {
		s.playMu.Unlock()
		writePlaybackCheckFailure(w, code, msg)
		return
	}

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
	s.playMu.Unlock()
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
	if code, msg := s.checkPlaybackWriteAccess(r.Context(), sess, req.ItemId, req.PlaySessionId); code != 0 {
		s.playMu.Unlock()
		writePlaybackCheckFailure(w, code, msg)
		return
	}

	if req.PlaySessionId != "" {
		// Prevent stale/stopped session or cross-user session from overwriting newer progress (FR-21).
		var ownerID, state string
		err := s.db.QueryRowContext(r.Context(), `SELECT user_id, state FROM playback_sessions WHERE play_session_id = ?`, req.PlaySessionId).Scan(&ownerID, &state)
		if err == nil {
			if ownerID != sess.User.ID {
				s.playMu.Unlock()
				w.WriteHeader(http.StatusForbidden)
				return
			}
			if state == "stopped" {
				// Ignore late progress after explicit stop.
				s.playMu.Unlock()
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
	s.playMu.Unlock()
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
	if code, msg := s.checkPlaybackWriteAccess(r.Context(), sess, req.ItemId, req.PlaySessionId); code != 0 {
		s.playMu.Unlock()
		writePlaybackCheckFailure(w, code, msg)
		return
	}

	if req.PlaySessionId != "" {
		var ownerID, state string
		err := s.db.QueryRowContext(r.Context(), `SELECT user_id, state FROM playback_sessions WHERE play_session_id = ?`, req.PlaySessionId).Scan(&ownerID, &state)
		if err == nil {
			if ownerID != sess.User.ID {
				s.playMu.Unlock()
				w.WriteHeader(http.StatusForbidden)
				return
			}
			if state == "stopped" {
				// Idempotent repeated stop (FR-21).
				s.playMu.Unlock()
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
	s.playMu.Unlock()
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
		now := time.Now().UTC().Format(time.RFC3339Nano)
		sess := sessionFromReq(r)
		if sess != nil && !sess.User.IsAdmin() {
			_, _ = s.db.ExecContext(r.Context(), `UPDATE playback_sessions SET last_activity_at = ? WHERE play_session_id = ? AND user_id = ?`, now, psID, sess.User.ID)
		} else {
			_, _ = s.db.ExecContext(r.Context(), `UPDATE playback_sessions SET last_activity_at = ? WHERE play_session_id = ?`, now, psID)
		}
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
	s.playMu.Lock()
	defer s.playMu.Unlock()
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
	if code, msg := s.checkPlaybackWriteAccess(r.Context(), sess, itemID, r.URL.Query().Get("playSessionId")); code != 0 {
		s.playMu.Unlock()
		writePlaybackCheckFailure(w, code, msg)
		return
	}
	s.updateUserProgressLocked(r.Context(), sess.User.ID, itemID, pos, false)
	s.playMu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleLegacyPlayingProgress(w http.ResponseWriter, r *http.Request, params map[string]string) {
	sess := sessionFromReq(r)
	itemID := params["itemId"]
	pos := parseInt64Default(r.URL.Query().Get("positionTicks"), 0)
	s.playMu.Lock()
	if code, msg := s.checkPlaybackWriteAccess(r.Context(), sess, itemID, r.URL.Query().Get("playSessionId")); code != 0 {
		s.playMu.Unlock()
		writePlaybackCheckFailure(w, code, msg)
		return
	}
	s.updateUserProgressLocked(r.Context(), sess.User.ID, itemID, pos, false)
	s.playMu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleLegacyPlayingStop(w http.ResponseWriter, r *http.Request, params map[string]string) {
	sess := sessionFromReq(r)
	itemID := params["itemId"]
	pos := parseInt64Default(r.URL.Query().Get("positionTicks"), 0)
	s.playMu.Lock()
	if code, msg := s.checkPlaybackWriteAccess(r.Context(), sess, itemID, r.URL.Query().Get("playSessionId")); code != 0 {
		s.playMu.Unlock()
		writePlaybackCheckFailure(w, code, msg)
		return
	}
	s.updateUserProgressLocked(r.Context(), sess.User.ID, itemID, pos, true)
	s.playMu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) updateUserProgressLocked(ctx context.Context, userID, itemID string, positionTicks int64, isStop bool) {
	var runtimeTicks int64
	var workID string
	_ = s.db.QueryRowContext(ctx, `SELECT runtime_ticks, COALESCE(work_id, '') FROM media_items WHERE id = ?`, itemID).Scan(&runtimeTicks, &workID)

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
	if workID != "" && s.workGraph != nil {
		// Single authoritative source: user_work_state (R-M09).
		if st, wErr := s.workGraph.GetUserWorkState(ctx, userID, workID); wErr == nil && st != nil {
			if st.Played {
				curPlayed = 1
			}
			curPlayCount = st.PlayCount
			if st.IsFavorite {
				curFav = 1
			}
		}
	} else {
		_ = s.db.QueryRowContext(ctx, `SELECT played, play_count, is_favorite FROM user_item_data WHERE user_id = ? AND item_id = ?`, userID, itemID).
			Scan(&curPlayed, &curPlayCount, &curFav)
	}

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
	} else if runtimeTicks == 0 && isStop && positionTicks > 0 && positionTicks < 30*10_000_000 {
		// Ignore fleeting accidental opens on unprobed STRM items (<30s).
		savedPos = 0
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	if workID != "" && s.workGraph != nil {
		playedBool := played != 0
		_, _ = s.workGraph.PatchUserWorkState(ctx, kernel.UserWorkStatePatch{
			UserID: userID, WorkID: workID,
			PositionTicks: &savedPos,
			Played:        &playedBool,
			PlayCount:     &playCount,
			LastPlayedAt:  &now,
		})
		return
	}
	_, _ = s.db.ExecContext(ctx, `
		INSERT INTO user_item_data(user_id, item_id, position_ticks, played, play_count, is_favorite, last_played_at, updated_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(user_id, item_id) DO UPDATE SET
			position_ticks = excluded.position_ticks,
			played = excluded.played,
			play_count = excluded.play_count,
			is_favorite = excluded.is_favorite,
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
		if !sess.User.IsAdmin() && t.UserID != sess.User.ID {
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
	s.playMu.Lock()
	if code, msg := s.checkPlaybackWriteAccess(r.Context(), sess, itemID, ""); code != 0 {
		s.playMu.Unlock()
		writePlaybackCheckFailure(w, code, msg)
		return
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	p := boolToInt(played)
	var workID string
	_ = s.db.QueryRowContext(r.Context(), `SELECT COALESCE(work_id, '') FROM media_items WHERE id = ?`, itemID).Scan(&workID)
	if workID != "" && s.workGraph != nil {
		patch := kernel.UserWorkStatePatch{
			UserID: sess.User.ID, WorkID: workID,
			Played: &played, LastPlayedAt: &now,
		}
		if played {
			zero := int64(0)
			patch.PositionTicks = &zero
			patch.IncrementPlayCount = 1
		}
		if _, err := s.workGraph.PatchUserWorkState(r.Context(), patch); err != nil {
			s.playMu.Unlock()
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
	} else {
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
			s.playMu.Unlock()
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
	}
	dto := s.getUserItemDataDTO(r.Context(), sess.User.ID, itemID)
	s.playMu.Unlock()
	writeJSON(w, http.StatusOK, dto)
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
	s.playMu.Lock()
	if code, msg := s.checkPlaybackWriteAccess(r.Context(), sess, itemID, ""); code != 0 {
		s.playMu.Unlock()
		writePlaybackCheckFailure(w, code, msg)
		return
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	f := boolToInt(fav)
	var workID string
	_ = s.db.QueryRowContext(r.Context(), `SELECT COALESCE(work_id, '') FROM media_items WHERE id = ?`, itemID).Scan(&workID)
	if workID != "" && s.workGraph != nil {
		if _, err := s.workGraph.PatchUserWorkState(r.Context(), kernel.UserWorkStatePatch{
			UserID: sess.User.ID, WorkID: workID,
			IsFavorite: &fav, UpdatedAt: &now,
		}); err != nil {
			s.playMu.Unlock()
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
	} else {
		_, err := s.db.ExecContext(r.Context(), `
			INSERT INTO user_item_data(user_id, item_id, position_ticks, played, play_count, is_favorite, updated_at)
			VALUES(?, ?, 0, 0, 0, ?, ?)
			ON CONFLICT(user_id, item_id) DO UPDATE SET
				is_favorite = excluded.is_favorite,
				updated_at = excluded.updated_at
		`, sess.User.ID, itemID, f, now)
		if err != nil {
			s.playMu.Unlock()
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
	}
	dto := s.getUserItemDataDTO(r.Context(), sess.User.ID, itemID)
	s.playMu.Unlock()
	writeJSON(w, http.StatusOK, dto)
	go s.NotifyUserDataChanged(sess.User.ID, itemID)
}

func (s *Server) getUserItemDataDTO(ctx context.Context, userID, itemID string) UserItemDataDto {
	var pos int64
	var played, playCount, fav int
	var lastPlayed sql.NullString
	var workID string
	_ = s.db.QueryRowContext(ctx, `SELECT COALESCE(work_id, '') FROM media_items WHERE id = ?`, itemID).Scan(&workID)
	if workID != "" && s.workGraph != nil {
		if st, err := s.workGraph.GetUserWorkState(ctx, userID, workID); err == nil && st != nil {
			pos = st.PositionTicks
			if st.Played {
				played = 1
			}
			playCount = st.PlayCount
			if st.IsFavorite {
				fav = 1
			}
			lastPlayed = sql.NullString{String: st.LastPlayedAt, Valid: st.LastPlayedAt != ""}
			return UserItemDataDto{
				PlaybackPositionTicks: pos,
				PlayCount:             playCount,
				IsFavorite:            fav != 0,
				Played:                played != 0,
				Key:                   itemID,
				LastPlayedDate:        lastPlayed.String,
			}
		}
	}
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
	status      int
	bytes       int64
	wroteHeader bool
}

func (w *statusCaptureWriter) WriteHeader(code int) {
	if w.wroteHeader {
		return
	}
	w.wroteHeader = true
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusCaptureWriter) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		w.wroteHeader = true
	}
	n, err := w.ResponseWriter.Write(p)
	w.bytes += int64(n)
	return n, err
}

func (w *statusCaptureWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *statusCaptureWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func (s *Server) handleItemThumbnails(w http.ResponseWriter, r *http.Request, params map[string]string) {
	sess := sessionFromReq(r)
	if sess != nil {
		if libID, found := s.itemLibraryID(r.Context(), params["itemId"]); found && !sess.User.CanAccessLibrary(libID) {
			http.Error(w, "forbidden: library access denied", http.StatusForbidden)
			return
		}
	}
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
	sess := sessionFromReq(r)
	if sess != nil {
		if libID, found := s.itemLibraryID(r.Context(), params["itemId"]); found && !sess.User.CanAccessLibrary(libID) {
			http.Error(w, "forbidden: library access denied", http.StatusForbidden)
			return
		}
	}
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
