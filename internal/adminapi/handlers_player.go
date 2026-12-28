package adminapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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

type cachedDetailedProbe struct {
	info      *probe.DetailedMediaInfo
	expiresAt time.Time
}

type cachedEmbeddedSubVTT struct {
	body      []byte
	expiresAt time.Time
}

// vttCacheBudget bounds the embedded-subtitle VTT cache by total bytes (R-M16).
// Previously 32 entries × up to 10 MiB each could reach 320 MiB; a shared
// 32 MiB budget keeps resident memory predictable on 1-2 GB NAS hosts.
const (
	vttCacheMaxBytes   = 32 << 20 // 32 MiB
	vttCacheMaxEntries = 32
)

type playerMediaSourceRow struct {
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
	priority        int
	healthState     string
	techProfileJSON string
}

func parseSourceTechSummary(techJSON string, height int) (string, bool) {
	var tp kernel.TechProfile
	if strings.TrimSpace(techJSON) != "" && strings.TrimSpace(techJSON) != "{}" {
		_ = json.Unmarshal([]byte(techJSON), &tp)
	}
	res := strings.TrimSpace(tp.Resolution)
	if res == "" {
		h := height
		if h <= 0 {
			h = tp.Height
		}
		switch {
		case h >= 2160:
			res = "2160p"
		case h >= 1440:
			res = "1440p"
		case h >= 1080:
			res = "1080p"
		case h >= 720:
			res = "720p"
		case h > 0:
			res = fmt.Sprintf("%dp", h)
		}
	}
	hdrLow := strings.ToLower(strings.TrimSpace(tp.HDR))
	isHDR := hdrLow != "" && hdrLow != "sdr" && hdrLow != "none" && hdrLow != "false"
	return res, isHDR
}

type headerTrackWriter struct {
	http.ResponseWriter
	wroteHeader bool
}

func (w *headerTrackWriter) WriteHeader(code int) {
	w.wroteHeader = true
	w.ResponseWriter.WriteHeader(code)
}

func (w *headerTrackWriter) Write(p []byte) (int, error) {
	w.wroteHeader = true
	return w.ResponseWriter.Write(p)
}

func (w *headerTrackWriter) Flush() {
	if fl, ok := w.ResponseWriter.(http.Flusher); ok {
		fl.Flush()
	}
}

func (w *headerTrackWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

type playerAudioTrack struct {
	Index         int    `json:"index"`
	RelativeIndex int    `json:"relative_index"`
	Codec         string `json:"codec"`
	Channels      int    `json:"channels"`
	ChannelLayout string `json:"channel_layout,omitempty"`
	Language      string `json:"language,omitempty"`
	Title         string `json:"title,omitempty"`
	Label         string `json:"label"`
	IsDefault     bool   `json:"is_default"`
}

type playerSubtitleTrack struct {
	ID            string `json:"id"`
	SourceID      string `json:"source_id"`
	Index         int    `json:"index"`
	RelativeIndex int    `json:"relative_index"`
	Codec         string `json:"codec"`
	Language      string `json:"language,omitempty"`
	Title         string `json:"title,omitempty"`
	Label         string `json:"label"`
	IsExternal    bool   `json:"is_external"`
	IsDefault     bool   `json:"is_default"`
	IsBitmap      bool   `json:"is_bitmap"`
	IsASS         bool   `json:"is_ass"`
	CanBurnIn     bool   `json:"can_burn_in"`
	VTTURL        string `json:"vtt_url,omitempty"`
}

type playerChapter struct {
	Title    string  `json:"title,omitempty"`
	StartSec float64 `json:"start_sec"`
	EndSec   float64 `json:"end_sec"`
	IsIntro  bool    `json:"is_intro"`
}

type playerQualityPreset struct {
	ID         string `json:"id"`
	Label      string `json:"label"`
	Width      int    `json:"width,omitempty"`
	Height     int    `json:"height,omitempty"`
	MaxBitrate int64  `json:"max_bitrate,omitempty"`
}

type playerEpisodeNav struct {
	ID            string  `json:"id"`
	Title         string  `json:"title"`
	SeasonNumber  int     `json:"season_number"`
	EpisodeNumber int     `json:"episode_number"`
	RuntimeSec    float64 `json:"runtime_sec"`
	PositionSec   float64 `json:"position_sec"`
	Played        bool    `json:"played"`
	HasPoster     bool    `json:"has_poster"`
}

type playerSeasonNav struct {
	SeasonNumber int                `json:"season_number"`
	Episodes     []playerEpisodeNav `json:"episodes"`
}

type playerThumbnail struct {
	Index       int    `json:"index"`
	TimestampMs int64  `json:"timestamp_ms"`
	URL         string `json:"url"`
}

func (s *Server) getCachedDetailedProbe(ctx context.Context, sourceID, inputPath string) *probe.DetailedMediaInfo {
	if strings.TrimSpace(inputPath) == "" {
		return nil
	}
	key := sourceID + "|" + inputPath
	now := time.Now()
	s.playerCacheMu.Lock()
	if ent, ok := s.probeDetailedCache[key]; ok && now.Before(ent.expiresAt) {
		s.playerCacheMu.Unlock()
		return ent.info
	}
	s.playerCacheMu.Unlock()

	ffp := s.cfg.Get().FFprobePath
	info, err := probe.ProbeDetailed(ctx, ffp, inputPath)
	if err != nil || info == nil {
		return nil
	}
	s.playerCacheMu.Lock()
	if len(s.probeDetailedCache) >= 64 {
		for k, v := range s.probeDetailedCache {
			if now.After(v.expiresAt) {
				delete(s.probeDetailedCache, k)
			}
		}
		if len(s.probeDetailedCache) >= 64 {
			for k := range s.probeDetailedCache {
				delete(s.probeDetailedCache, k)
				break
			}
		}
	}
	s.probeDetailedCache[key] = cachedDetailedProbe{info: info, expiresAt: now.Add(5 * time.Minute)}
	s.playerCacheMu.Unlock()
	return info
}

func (s *Server) getCachedEmbeddedSubVTT(ctx context.Context, sourceID, inputPath string, streamIdx int) ([]byte, error) {
	key := fmt.Sprintf("%s|%d", sourceID, streamIdx)
	now := time.Now()
	s.playerCacheMu.Lock()
	if ent, ok := s.embeddedSubVTTCache[key]; ok && now.Before(ent.expiresAt) {
		s.playerCacheMu.Unlock()
		return ent.body, nil
	}
	s.playerCacheMu.Unlock()

	ffBin := s.cfg.Get().FFmpegPath
	data, err := transcode.ExtractEmbeddedSubtitleVTT(ctx, ffBin, inputPath, streamIdx)
	if err != nil {
		return nil, err
	}
	s.playerCacheMu.Lock()
	// R-M16: bound the VTT cache by total bytes AND entry count, evicting
	// expired entries first and then the oldest ones.
	totalBytes := 0
	for _, v := range s.embeddedSubVTTCache {
		totalBytes += len(v.body)
	}
	totalBytes += len(data)
	for (totalBytes > vttCacheMaxBytes || len(s.embeddedSubVTTCache)+1 > vttCacheMaxEntries) && len(s.embeddedSubVTTCache) > 0 {
		var oldestKey string
		var oldestExp time.Time
		first := true
		for k, v := range s.embeddedSubVTTCache {
			if now.After(v.expiresAt) || first || v.expiresAt.Before(oldestExp) {
				oldestKey = k
				oldestExp = v.expiresAt
				first = false
			}
		}
		if oldestKey == "" {
			break
		}
		totalBytes -= len(s.embeddedSubVTTCache[oldestKey].body)
		delete(s.embeddedSubVTTCache, oldestKey)
	}
	if len(data) <= vttCacheMaxBytes {
		s.embeddedSubVTTCache[key] = cachedEmbeddedSubVTT{body: data, expiresAt: now.Add(10 * time.Minute)}
	}
	s.playerCacheMu.Unlock()
	return data, nil
}

func (s *Server) resolvePlayableItem(ctx context.Context, rawItemID, userID string) (itemID, libraryID, itemType, title, seriesID, seriesTitle string, seasonNum, epNum int, runtimeTicks int64, hasPoster, hasBackdrop bool, err error) {
	var poster, backdrop string
	var miss int
	err = s.db.QueryRowContext(ctx, `
		SELECT library_id, type, COALESCE(series_id,''), title, COALESCE(season_number,0), COALESCE(episode_number,0), runtime_ticks, poster_path, COALESCE(backdrop_path,''), missing
		FROM media_items WHERE id = ?
	`, rawItemID).Scan(&libraryID, &itemType, &seriesID, &title, &seasonNum, &epNum, &runtimeTicks, &poster, &backdrop, &miss)
	if err != nil {
		return "", "", "", "", "", "", 0, 0, 0, false, false, sql.ErrNoRows
	}
	if miss != 0 {
		return "", "", "", "", "", "", 0, 0, 0, false, false, errors.New("媒体文件缺失")
	}
	if itemType == "Series" {
		_, resumeEp := s.loadSeriesSeasonsForDetail(ctx, rawItemID, userID)
		if resumeEp == nil {
			return "", "", "", "", "", "", 0, 0, 0, false, false, errors.New("该剧集暂无可播放的分集")
		}
		epID, _ := resumeEp["id"].(string)
		if epID == "" {
			return "", "", "", "", "", "", 0, 0, 0, false, false, errors.New("该剧集暂无可播放的分集")
		}
		return s.resolvePlayableItem(ctx, epID, userID)
	}
	if itemType == "Episode" && seriesID != "" {
		_ = s.db.QueryRowContext(ctx, `SELECT title FROM media_items WHERE id = ?`, seriesID).Scan(&seriesTitle)
	}
	return rawItemID, libraryID, itemType, title, seriesID, seriesTitle, seasonNum, epNum, runtimeTicks, poster != "", backdrop != "", nil
}

func (s *Server) loadPlayerSources(ctx context.Context, itemID string) ([]playerMediaSourceRow, error) {
	var itemLibID, workID string
	_ = s.db.QueryRowContext(ctx, `SELECT COALESCE(library_id,''), COALESCE(work_id,'') FROM media_items WHERE id = ?`, itemID).Scan(&itemLibID, &workID)

	var (
		rows *sql.Rows
		err  error
	)
	if workID != "" {
		rows, err = s.db.QueryContext(ctx, `
			SELECT id, COALESCE(item_id,''), COALESCE(library_id,''), COALESCE(work_id,''), COALESCE(provider_id,''), COALESCE(source_kind,'local'), COALESCE(remote_ref,''),
			       file_path, kind, COALESCE(strm_target,''), COALESCE(plugin_id,''), COALESCE(plugin_file_id,''),
			       COALESCE(container,''), COALESCE(video_codec,''), COALESCE(audio_codec,''), COALESCE(width,0), COALESCE(height,0),
			       COALESCE(bitrate,0), COALESCE(size_bytes,0), COALESCE(runtime_ticks,0), COALESCE(priority,0), COALESCE(health_state,'healthy'), COALESCE(tech_profile_json,'{}')
			FROM media_sources
			WHERE (item_id = ? OR work_id = ?) AND missing = 0 AND COALESCE(health_state, 'healthy') != 'unavailable'
			ORDER BY CASE health_state WHEN 'healthy' THEN 0 WHEN 'degraded' THEN 1 ELSE 2 END ASC, priority DESC, created_at ASC
		`, itemID, workID)
	} else {
		rows, err = s.db.QueryContext(ctx, `
			SELECT id, COALESCE(item_id,''), COALESCE(library_id,''), COALESCE(work_id,''), COALESCE(provider_id,''), COALESCE(source_kind,'local'), COALESCE(remote_ref,''),
			       file_path, kind, COALESCE(strm_target,''), COALESCE(plugin_id,''), COALESCE(plugin_file_id,''),
			       COALESCE(container,''), COALESCE(video_codec,''), COALESCE(audio_codec,''), COALESCE(width,0), COALESCE(height,0),
			       COALESCE(bitrate,0), COALESCE(size_bytes,0), COALESCE(runtime_ticks,0), COALESCE(priority,0), COALESCE(health_state,'healthy'), COALESCE(tech_profile_json,'{}')
			FROM media_sources
			WHERE item_id = ? AND missing = 0 AND COALESCE(health_state, 'healthy') != 'unavailable'
			ORDER BY CASE health_state WHEN 'healthy' THEN 0 WHEN 'degraded' THEN 1 ELSE 2 END ASC, priority DESC, created_at ASC
		`, itemID)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []playerMediaSourceRow
	for rows.Next() {
		var r playerMediaSourceRow
		if rows.Scan(&r.id, &r.itemID, &r.libraryID, &r.workID, &r.providerID, &r.sourceKind, &r.remoteRef,
			&r.filePath, &r.kind, &r.strmTarget, &r.pluginID, &r.pluginFileID,
			&r.container, &r.videoCodec, &r.audioCodec, &r.width, &r.height, &r.bitrate, &r.sizeBytes, &r.runtimeTicks,
			&r.priority, &r.healthState, &r.techProfileJSON) == nil {
			if r.libraryID == "" {
				r.libraryID = itemLibID
			}
			out = append(out, r)
		}
	}
	return out, nil
}

func pickPlayerSource(sources []playerMediaSourceRow, sourceID string) (*playerMediaSourceRow, bool) {
	for i := range sources {
		if sourceID != "" && sources[i].id == sourceID {
			return &sources[i], true
		}
	}
	if len(sources) > 0 && sourceID == "" {
		return &sources[0], true
	}
	return nil, false
}

func isCloudMediaSource(src *playerMediaSourceRow) bool {
	if src == nil {
		return false
	}
	if src.sourceKind == "virtual" {
		return true
	}
	switch src.kind {
	case "virtual", "virtual_strm", "http_strm":
		return true
	}
	return false
}

func (s *Server) resolveSourceMediaInput(ctx context.Context, src *playerMediaSourceRow, userAgent string) (string, error) {
	if s.delivery != nil {
		providerID := src.providerID
		if providerID == "" {
			providerID = src.pluginID
		}
		remoteRef := src.remoteRef
		if remoteRef == "" {
			remoteRef = src.pluginFileID
		}
		req := delivery.DeliveryRequest{
			WorkID:     src.workID,
			SourceID:   src.id,
			ProviderID: providerID,
			RemoteRef:  remoteRef,
			ClientName: "yijie Web",
			UserAgent:  strings.TrimSpace(userAgent),
			Container:  src.container,
			IsLive:     src.sourceKind == "live" || src.kind == "live",
		}
		switch {
		case src.kind == "local":
			if src.strmTarget != "" {
				return src.strmTarget, nil
			}
			return src.filePath, nil
		case src.kind == "http_strm" || src.kind == "live" || src.sourceKind == "live":
			target := src.strmTarget
			if target == "" {
				target = remoteRef
			}
			return s.delivery.ResolveProxyTranscodeInput(ctx, req, target)
		case src.kind == "virtual_strm" || src.kind == "virtual" || src.sourceKind == "virtual":
			if providerID != "" && providerID != "http" && providerID != "https" {
				return s.delivery.ResolveProxyTranscodeInput(ctx, req, "")
			}
			target := src.strmTarget
			if target == "" {
				target = remoteRef
			}
			return s.delivery.ResolveProxyTranscodeInput(ctx, req, target)
		}
	}

	switch src.kind {
	case "local":
		if src.strmTarget != "" {
			return src.strmTarget, nil
		}
		return src.filePath, nil
	case "http_strm", "virtual_strm":
		if s.strm == nil {
			return "", errors.New("strm 服务未启用")
		}
		return s.strm.ResolveTranscodeInput(ctx, src.kind, src.strmTarget, src.pluginID, src.pluginFileID, "yijie Web")
	default:
		return "", fmt.Errorf("不支持的媒体来源类型: %s", src.kind)
	}
}

func formatAudioTrackLabel(lang, title, codec string, channels int) string {
	parts := make([]string, 0, 3)
	if lang != "" {
		parts = append(parts, formatLangLabel(lang))
	}
	if title != "" && !strings.EqualFold(title, lang) {
		parts = append(parts, title)
	}
	codecPart := strings.ToUpper(strings.TrimSpace(codec))
	if channels > 0 {
		chDesc := fmt.Sprintf("%dch", channels)
		switch channels {
		case 1:
			chDesc = "单声道"
		case 2:
			chDesc = "2.0"
		case 6:
			chDesc = "5.1"
		case 8:
			chDesc = "7.1"
		}
		if codecPart != "" {
			codecPart += " " + chDesc
		} else {
			codecPart = chDesc
		}
	}
	if codecPart != "" {
		parts = append(parts, codecPart)
	}
	if len(parts) == 0 {
		return "默认音轨"
	}
	return strings.Join(parts, " · ")
}

func formatSubtitleLabel(lang, title, codec string) string {
	parts := make([]string, 0, 2)
	if title != "" {
		parts = append(parts, title)
	} else if lang != "" {
		parts = append(parts, formatLangLabel(lang))
	} else {
		parts = append(parts, "未知语言")
	}
	if lang != "" && title != "" && !strings.Contains(strings.ToLower(title), strings.ToLower(lang)) {
		parts[0] = formatLangLabel(lang) + " · " + title
	}
	if c := strings.ToUpper(strings.TrimSpace(codec)); c != "" {
		parts = append(parts, "("+c+")")
	}
	return strings.Join(parts, " ")
}

func formatLangLabel(code string) string {
	switch strings.ToLower(strings.TrimSpace(code)) {
	case "chi", "zho", "zh", "zh-cn", "chs", "sc":
		return "中文"
	case "cht", "zh-tw", "zh-hk", "tc":
		return "繁体中文"
	case "eng", "en", "en-us", "en-gb":
		return "英语"
	case "jpn", "ja":
		return "日语"
	case "kor", "ko":
		return "韩语"
	case "fre", "fra", "fr":
		return "法语"
	case "ger", "deu", "de":
		return "德语"
	case "spa", "es":
		return "西班牙语"
	case "rus", "ru":
		return "俄语"
	case "und", "":
		return "未知"
	default:
		return strings.ToUpper(strings.TrimSpace(code))
	}
}

func isIntroChapterTitle(title string, durSec float64) bool {
	if durSec < 15 || durSec > 240 {
		return false
	}
	low := strings.ToLower(strings.TrimSpace(title))
	if low == "" {
		return false
	}
	for _, kw := range []string{"intro", "opening", "片头", "op "} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return low == "op"
}

func buildQualityPresets(srcW, srcH int, srcBitrate int64) []playerQualityPreset {
	presets := []playerQualityPreset{
		{ID: "auto", Label: "自动"},
		{ID: "original", Label: "原画", Width: srcW, Height: srcH, MaxBitrate: srcBitrate},
	}
	ladder := transcode.BuildAdaptiveLadder(srcW, srcH, srcBitrate, 0, 0, 0)
	unknownDims := srcW == 0 && srcH == 0
	seen := make(map[string]bool)
	for _, rung := range ladder {
		var pid, label string
		switch {
		case (rung.Width >= 3600 || rung.Height >= 1800) && !seen["2160p"] && (unknownDims || srcW >= 3600 || srcH >= 1800):
			pid, label = "2160p", "4K"
		case (rung.Width >= 1800 || rung.Height >= 900) && rung.Width < 3600 && rung.Height < 1800 && !seen["1080p"] && (unknownDims || srcW >= 1800 || srcH >= 900):
			pid, label = "1080p", "1080p"
		case (rung.Width >= 1200 || rung.Height >= 600) && rung.Width < 1800 && rung.Height < 900 && !seen["720p"] && (unknownDims || srcW >= 1200 || srcH >= 600):
			pid, label = "720p", "720p"
		case (rung.Width >= 720 || rung.Height >= 400) && rung.Width < 1200 && rung.Height < 600 && !seen["480p"] && (unknownDims || srcW >= 720 || srcH >= 400):
			pid, label = "480p", "480p"
		default:
			continue
		}
		seen[pid] = true
		presets = append(presets, playerQualityPreset{
			ID:         pid,
			Label:      label,
			Width:      rung.Width,
			Height:     rung.Height,
			MaxBitrate: rung.TotalBandwidth,
		})
	}
	if len(presets) == 2 {
		presets = append(presets,
			playerQualityPreset{ID: "1080p", Label: "1080p", Width: 1920, Height: 1080, MaxBitrate: 4_628_000},
			playerQualityPreset{ID: "720p", Label: "720p", Width: 1280, Height: 720, MaxBitrate: 2_628_000},
			playerQualityPreset{ID: "480p", Label: "480p", Width: 854, Height: 480, MaxBitrate: 1_296_000},
		)
	}
	return presets
}

func (s *Server) handlePlayerSession(w http.ResponseWriter, r *http.Request) {
	sess := currentAdminSession(r)
	if sess == nil || !sess.User.AllowsPlay() {
		writeErr(w, http.StatusForbidden, "当前账号未开启播放权限")
		return
	}
	rawID := r.PathValue("id")
	var req struct {
		SourceID string `json:"source_id"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&req)
	}
	if req.SourceID == "" {
		req.SourceID = strings.TrimSpace(r.URL.Query().Get("source_id"))
	}

	itemID, libID, ityp, title, seriesID, seriesTitle, seaNum, epNum, runtimeTicks, hasPoster, hasBackdrop, err := s.resolvePlayableItem(r.Context(), rawID, sess.User.ID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeErr(w, http.StatusNotFound, "媒体条目不存在")
			return
		}
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if !sess.User.CanAccessLibrary(libID) {
		writeErr(w, http.StatusForbidden, "当前账号无权访问该媒体库")
		return
	}

	rawSources, err := s.loadPlayerSources(r.Context(), itemID)
	if err != nil {
		writeErr(w, http.StatusNotFound, "暂无可用媒体文件来源")
		return
	}
	sources := make([]playerMediaSourceRow, 0, len(rawSources))
	for _, src := range rawSources {
		if src.libraryID == "" || sess.User.CanAccessLibrary(src.libraryID) {
			sources = append(sources, src)
		}
	}
	if len(sources) == 0 {
		writeErr(w, http.StatusNotFound, "暂无可用媒体文件来源")
		return
	}
	activeSrc, ok := pickPlayerSource(sources, req.SourceID)
	if !ok {
		activeSrc = &sources[0]
	}

	var detailed *probe.DetailedMediaInfo
	if !isCloudMediaSource(activeSrc) {
		if inputPath, rErr := s.resolveSourceMediaInput(r.Context(), activeSrc, r.Header.Get("User-Agent")); rErr == nil && inputPath != "" {
			detailed = s.getCachedDetailedProbe(r.Context(), activeSrc.id, inputPath)
		}
	}

	effWidth := activeSrc.width
	effHeight := activeSrc.height
	effBitrate := activeSrc.bitrate
	effVideoCodec := activeSrc.videoCodec
	effAudioCodec := activeSrc.audioCodec
	effContainer := activeSrc.container
	effRuntimeTicks := runtimeTicks
	if activeSrc.runtimeTicks > 0 {
		effRuntimeTicks = activeSrc.runtimeTicks
	}
	dynRange := ""
	if detailed != nil {
		if detailed.Width > 0 {
			effWidth = detailed.Width
		}
		if detailed.Height > 0 {
			effHeight = detailed.Height
		}
		if detailed.Bitrate > 0 {
			effBitrate = detailed.Bitrate
		}
		if detailed.VideoCodec != "" {
			effVideoCodec = detailed.VideoCodec
		}
		if detailed.AudioCodec != "" {
			effAudioCodec = detailed.AudioCodec
		}
		if detailed.Container != "" {
			effContainer = detailed.Container
		}
		if detailed.RuntimeTicks > 0 {
			effRuntimeTicks = detailed.RuntimeTicks
		}
		dynRange = detailed.DynamicRange
	}
	if effContainer == "" || effContainer == "strm" {
		effContainer = "mp4"
	}

	runtimeSec := float64(effRuntimeTicks) / 10_000_000.0
	var posTicks int64
	workID := activeSrc.workID
	if workID == "" {
		_ = s.db.QueryRowContext(r.Context(), `SELECT COALESCE(work_id,'') FROM media_items WHERE id = ?`, itemID).Scan(&workID)
	}
	if workID != "" && s.workGraph != nil {
		_ = s.db.QueryRowContext(r.Context(), `SELECT COALESCE(position_ticks,0) FROM user_work_state WHERE user_id = ? AND work_id = ?`, sess.User.ID, workID).Scan(&posTicks)
	} else {
		_ = s.db.QueryRowContext(r.Context(), `SELECT COALESCE(position_ticks,0) FROM user_item_data WHERE user_id = ? AND item_id = ?`, sess.User.ID, itemID).Scan(&posTicks)
	}
	resumeSec := float64(posTicks) / 10_000_000.0
	if resumeSec < 5 || (runtimeSec > 0 && resumeSec/runtimeSec >= 0.90) {
		resumeSec = 0
	}

	audioTracks := make([]playerAudioTrack, 0, 4)
	if detailed != nil && len(detailed.AudioStreams) > 0 {
		for _, a := range detailed.AudioStreams {
			audioTracks = append(audioTracks, playerAudioTrack{
				Index:         a.Index,
				RelativeIndex: a.RelativeIndex,
				Codec:         a.Codec,
				Channels:      a.Channels,
				ChannelLayout: a.ChannelLayout,
				Language:      a.Language,
				Title:         a.Title,
				Label:         formatAudioTrackLabel(a.Language, a.Title, a.Codec, a.Channels),
				IsDefault:     a.IsDefault,
			})
		}
	} else if effAudioCodec != "" {
		audioTracks = append(audioTracks, playerAudioTrack{
			Index:         -1,
			RelativeIndex: 0,
			Codec:         effAudioCodec,
			Channels:      2,
			Label:         formatAudioTrackLabel("", "", effAudioCodec, 2),
			IsDefault:     true,
		})
	}

	subtitleTracks := make([]playerSubtitleTrack, 0, 6)
	extRows, _ := s.db.QueryContext(r.Context(),
		`SELECT id, stream_index, file_path, COALESCE(language,''), COALESCE(title,''), COALESCE(codec,''), COALESCE(is_default,0)
		 FROM external_subtitles WHERE item_id = ? AND source_id = ? ORDER BY stream_index ASC`,
		itemID, activeSrc.id,
	)
	if extRows != nil {
		for extRows.Next() {
			var sid, sfp, slang, stitle, scodec string
			var sidx, isDef int
			if extRows.Scan(&sid, &sidx, &sfp, &slang, &stitle, &scodec, &isDef) != nil {
				continue
			}
			lowCodec := strings.ToLower(strings.TrimSpace(scodec))
			if stitle == "" {
				stitle = strings.TrimSuffix(filepath.Base(sfp), filepath.Ext(sfp))
			}
			subtitleTracks = append(subtitleTracks, playerSubtitleTrack{
				ID:            sid,
				SourceID:      activeSrc.id,
				Index:         sidx,
				RelativeIndex: -1,
				Codec:         lowCodec,
				Language:      slang,
				Title:         stitle,
				Label:         formatSubtitleLabel(slang, stitle, lowCodec),
				IsExternal:    true,
				IsDefault:     isDef != 0,
				IsBitmap:      false,
				IsASS:         lowCodec == "ass" || lowCodec == "ssa",
				CanBurnIn:     true,
				VTTURL:        fmt.Sprintf("/api/v1/player/items/%s/subtitles/%s/%d.vtt", url.PathEscape(itemID), url.PathEscape(activeSrc.id), sidx),
			})
		}
		_ = extRows.Close()
	}

	if detailed != nil {
		for _, sub := range detailed.SubtitleStreams {
			lowCodec := strings.ToLower(strings.TrimSpace(sub.Codec))
			tr := playerSubtitleTrack{
				ID:            fmt.Sprintf("emb-%d", sub.Index),
				SourceID:      activeSrc.id,
				Index:         sub.Index,
				RelativeIndex: sub.RelativeIndex,
				Codec:         lowCodec,
				Language:      sub.Language,
				Title:         sub.Title,
				Label:         formatSubtitleLabel(sub.Language, sub.Title, lowCodec),
				IsExternal:    false,
				IsDefault:     sub.IsDefault,
				IsBitmap:      sub.IsBitmap,
				IsASS:         lowCodec == "ass" || lowCodec == "ssa",
				CanBurnIn:     true,
			}
			if !sub.IsBitmap {
				tr.VTTURL = fmt.Sprintf("/api/v1/player/items/%s/subtitles/%s/%d.vtt", url.PathEscape(itemID), url.PathEscape(activeSrc.id), sub.Index)
			}
			subtitleTracks = append(subtitleTracks, tr)
		}
	}

	chapters := make([]playerChapter, 0)
	if detailed != nil {
		for _, ch := range detailed.Chapters {
			chapters = append(chapters, playerChapter{
				Title:    ch.Title,
				StartSec: ch.StartSec,
				EndSec:   ch.EndSec,
				IsIntro:  isIntroChapterTitle(ch.Title, ch.EndSec-ch.StartSec),
			})
		}
	}

	thumbnailsOut := make([]playerThumbnail, 0)
	if s.thumbs != nil {
		if rawThumbs, tErr := s.thumbs.ListThumbnails(r.Context(), itemID, "preview"); tErr == nil {
			for _, t := range rawThumbs {
				thumbnailsOut = append(thumbnailsOut, playerThumbnail{
					Index:       t.IndexNum,
					TimestampMs: t.TimestampMs,
					URL:         fmt.Sprintf("/api/v1/player/items/%s/thumbnails/%d", url.PathEscape(itemID), t.IndexNum),
				})
			}
		}
	}

	var seasonsNav []playerSeasonNav
	prevEpID := ""
	nextEpID := ""
	if ityp == "Episode" && seriesID != "" {
		rawSeasons, _ := s.loadSeriesSeasonsForDetail(r.Context(), seriesID, sess.User.ID)
		var flatIDs []string
		for _, sn := range rawSeasons {
			seasonNumInt, _ := sn["season_number"].(int)
			epsAny, _ := sn["episodes"].([]map[string]any)
			eps := make([]playerEpisodeNav, 0, len(epsAny))
			for _, epMap := range epsAny {
				eid, _ := epMap["id"].(string)
				etitle, _ := epMap["title"].(string)
				es, _ := epMap["season_number"].(int)
				ee, _ := epMap["episode_number"].(int)
				eticks, _ := epMap["runtime_ticks"].(int64)
				epos, _ := epMap["position_sec"].(float64)
				eplayed, _ := epMap["played"].(bool)
				ehp, _ := epMap["has_poster"].(bool)
				eps = append(eps, playerEpisodeNav{
					ID:            eid,
					Title:         etitle,
					SeasonNumber:  es,
					EpisodeNumber: ee,
					RuntimeSec:    float64(eticks) / 10_000_000.0,
					PositionSec:   epos,
					Played:        eplayed,
					HasPoster:     ehp,
				})
				flatIDs = append(flatIDs, eid)
			}
			seasonsNav = append(seasonsNav, playerSeasonNav{SeasonNumber: seasonNumInt, Episodes: eps})
		}
		for i, fid := range flatIDs {
			if fid == itemID {
				if i > 0 {
					prevEpID = flatIDs[i-1]
				}
				if i+1 < len(flatIDs) {
					nextEpID = flatIDs[i+1]
				}
				break
			}
		}
	}

	sourcesOut := make([]map[string]any, 0, len(sources))
	for _, src := range sources {
		sc := src.container
		if sc == "" || sc == "strm" {
			sc = "mp4"
		}
		resLabel, isHDR := parseSourceTechSummary(src.techProfileJSON, src.height)
		sk := src.sourceKind
		if sk == "" {
			if src.kind == "local" {
				sk = "local"
			} else if src.kind == "live" {
				sk = "live"
			} else {
				sk = "virtual"
			}
		}
		provID := src.providerID
		if provID == "" {
			provID = src.pluginID
		}
		label := filepath.Base(src.filePath)
		if resLabel != "" {
			label = fmt.Sprintf("%s · %s", resLabel, strings.ToUpper(sc))
		} else if src.height > 0 {
			label = fmt.Sprintf("%dp · %s", src.height, strings.ToUpper(sc))
		}
		sourcesOut = append(sourcesOut, map[string]any{
			"id":           src.id,
			"label":        label,
			"kind":         src.kind,
			"source_kind":  sk,
			"provider_id":  provID,
			"resolution":   resLabel,
			"hdr":          isHDR,
			"health_state": src.healthState,
			"priority":     src.priority,
			"container":    sc,
			"video_codec":  src.videoCodec,
			"audio_codec":  src.audioCodec,
			"width":        src.width,
			"height":       src.height,
			"bitrate":      src.bitrate,
			"size_bytes":   src.sizeBytes,
			"runtime_sec":  float64(src.runtimeTicks) / 10_000_000.0,
			"is_strm_live": src.kind != "local",
		})
	}

	transcodeAllowed := s.transcode != nil && s.cfg.Get().EnableTranscoding && sess.User.AllowsTranscode() && !isCloudMediaSource(activeSrc)
	qualityPresets := []playerQualityPreset{
		{ID: "original", Label: "原画", Width: effWidth, Height: effHeight, MaxBitrate: effBitrate},
	}
	if transcodeAllowed {
		qualityPresets = buildQualityPresets(effWidth, effHeight, effBitrate)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"play_session_id":    crypto.RandomGUID(),
		"item_id":            itemID,
		"library_id":         libID,
		"type":               ityp,
		"title":              title,
		"series_id":          seriesID,
		"series_title":       seriesTitle,
		"season_number":      seaNum,
		"episode_number":     epNum,
		"runtime_sec":        runtimeSec,
		"resume_sec":         resumeSec,
		"has_poster":         hasPoster,
		"has_backdrop":       hasBackdrop,
		"active_source_id":   activeSrc.id,
		"active_container":   effContainer,
		"active_video_codec": effVideoCodec,
		"active_audio_codec": effAudioCodec,
		"active_width":       effWidth,
		"active_height":      effHeight,
		"active_bitrate":     effBitrate,
		"dynamic_range":      dynRange,
		"transcode_allowed":  transcodeAllowed,
		"sources":            sourcesOut,
		"audio_tracks":       audioTracks,
		"subtitle_tracks":    subtitleTracks,
		"chapters":           chapters,
		"thumbnails":         thumbnailsOut,
		"quality_presets":    qualityPresets,
		"seasons":            seasonsNav,
		"prev_episode_id":    prevEpID,
		"next_episode_id":    nextEpID,
		"stream_url":         fmt.Sprintf("/api/v1/player/items/%s/stream?source_id=%s", url.PathEscape(itemID), url.QueryEscape(activeSrc.id)),
	})
}

func (s *Server) handlePlayerStream(w http.ResponseWriter, r *http.Request) {
	sess := currentAdminSession(r)
	if sess == nil || !sess.User.AllowsPlay() {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	itemID := r.PathValue("id")
	sourceID := strings.TrimSpace(r.URL.Query().Get("source_id"))
	sources, err := s.loadPlayerSources(r.Context(), itemID)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	src, ok := pickPlayerSource(sources, sourceID)
	if !ok {
		http.NotFound(w, r)
		return
	}
	if !sess.User.CanAccessLibrary(src.libraryID) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}

	if s.delivery != nil {
		hw := &headerTrackWriter{ResponseWriter: w}
		providerID := src.providerID
		if providerID == "" {
			providerID = src.pluginID
		}
		remoteRef := src.remoteRef
		if remoteRef == "" {
			remoteRef = src.pluginFileID
		}
		dReq := delivery.DeliveryRequest{
			WorkID:     src.workID,
			SourceID:   src.id,
			ProviderID: providerID,
			RemoteRef:  remoteRef,
			ClientName: "yijie Web",
			ClientIP:   auth.ExtractRemoteIP(r, s.cfg.Get().TrustedProxies),
			UserAgent:  strings.TrimSpace(r.Header.Get("User-Agent")),
			Container:  src.container,
			// R-G06: honor provider-declared redirect mode by default (302
			// direct link); ?force_proxy=1 re-enters the server-side proxy
			// after an upstream direct-link failure (e.g. 403).
			ForceProxy: strings.TrimSpace(r.URL.Query().Get("force_proxy")) == "1",
			IsLive:     src.sourceKind == "live" || src.kind == "live",
		}
		remoteMode := delivery.ModeAuto
		if strings.TrimSpace(r.URL.Query().Get("force_proxy")) == "1" {
			remoteMode = delivery.ModeProxy
		}
		switch {
		case src.kind == "local":
			localPath := src.filePath
			if src.strmTarget != "" {
				localPath = src.strmTarget
			}
			if dErr := s.delivery.DeliverLocal(r.Context(), hw, r, dReq, localPath); dErr != nil && !hw.wroteHeader {
				if errors.Is(dErr, os.ErrNotExist) {
					http.NotFound(w, r)
				} else {
					http.Error(w, "stream failed", http.StatusInternalServerError)
				}
			}
			return
		case src.kind == "http_strm" || src.kind == "live" || src.sourceKind == "live":
			target := src.strmTarget
			if target == "" {
				target = remoteRef
			}
			if dErr := s.delivery.DeliverRemoteStream(r.Context(), hw, r, dReq, target, nil, remoteMode); dErr != nil && !hw.wroteHeader {
				http.Error(w, telemetry.RedactURLsInText(dErr.Error()), http.StatusBadGateway)
			}
			return
		case src.kind == "virtual_strm" || src.kind == "virtual" || src.sourceKind == "virtual":
			if providerID != "" && providerID != "http" && providerID != "https" {
				if dErr := s.delivery.DeliverVirtual(r.Context(), hw, r, dReq); dErr != nil && !hw.wroteHeader {
					http.Error(w, telemetry.RedactURLsInText(dErr.Error()), http.StatusBadGateway)
				}
				return
			}
			target := src.strmTarget
			if target == "" {
				target = remoteRef
			}
			if dErr := s.delivery.DeliverRemoteStream(r.Context(), hw, r, dReq, target, nil, remoteMode); dErr != nil && !hw.wroteHeader {
				http.Error(w, telemetry.RedactURLsInText(dErr.Error()), http.StatusBadGateway)
			}
			return
		default:
			http.NotFound(w, r)
			return
		}
	}

	switch src.kind {
	case "local":
		localPath := src.filePath
		if src.strmTarget != "" {
			localPath = src.strmTarget
		}
		f, oErr := os.Open(localPath)
		if oErr != nil {
			http.NotFound(w, r)
			return
		}
		defer f.Close()
		info, stErr := f.Stat()
		if stErr != nil || info.IsDir() {
			http.NotFound(w, r)
			return
		}
		if ct := delivery.ContentTypeForContainer(src.container); ct != "" {
			w.Header().Set("Content-Type", ct)
		}
		http.ServeContent(w, r, filepath.Base(localPath), info.ModTime(), f)
	case "http_strm":
		if s.strm == nil {
			http.Error(w, "strm unavailable", http.StatusBadGateway)
			return
		}
		hw := &headerTrackWriter{ResponseWriter: w}
		if dErr := s.strm.DeliverHTTPStrmProxy(r.Context(), hw, r, itemID, src.strmTarget); dErr != nil && !hw.wroteHeader {
			http.Error(w, telemetry.RedactURLsInText(dErr.Error()), http.StatusBadGateway)
		}
	case "virtual_strm":
		if s.strm == nil {
			http.Error(w, "strm unavailable", http.StatusBadGateway)
			return
		}
		hw := &headerTrackWriter{ResponseWriter: w}
		if dErr := s.strm.DeliverVirtualStrmProxy(r.Context(), hw, r, itemID, src.id, src.pluginID, src.pluginFileID, "yijie Web"); dErr != nil && !hw.wroteHeader {
			http.Error(w, telemetry.RedactURLsInText(dErr.Error()), http.StatusBadGateway)
		}
	default:
		http.NotFound(w, r)
	}
}

func (s *Server) handlePlayerHLSMaster(w http.ResponseWriter, r *http.Request) {
	sess := currentAdminSession(r)
	if sess == nil || !sess.User.AllowsPlay() || !sess.User.AllowsTranscode() {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	c := s.cfg.Get()
	if s.transcode == nil || !c.EnableTranscoding {
		http.Error(w, "transcoding unavailable", http.StatusNotImplemented)
		return
	}
	if !c.EnableAdaptiveTranscoding {
		s.handlePlayerHLSMain(w, r)
		return
	}
	itemID := r.PathValue("id")
	q := r.URL.Query()
	sources, err := s.loadPlayerSources(r.Context(), itemID)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	src, ok := pickPlayerSource(sources, strings.TrimSpace(q.Get("source_id")))
	if !ok {
		http.NotFound(w, r)
		return
	}
	if !sess.User.CanAccessLibrary(src.libraryID) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if isCloudMediaSource(src) {
		http.Error(w, "cloud/virtual media sources do not support transcoding", http.StatusBadRequest)
		return
	}

	maxBitrate, _ := strconv.ParseInt(q.Get("max_bitrate"), 10, 64)
	maxWidth, _ := strconv.Atoi(q.Get("max_width"))
	maxHeight, _ := strconv.Atoi(q.Get("max_height"))
	variants := transcode.BuildAdaptiveLadder(src.width, src.height, src.bitrate, maxBitrate, maxWidth, maxHeight)
	if len(variants) == 0 {
		s.handlePlayerHLSMain(w, r)
		return
	}

	fmtOut := strings.ToLower(strings.TrimSpace(q.Get("format")))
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
	playSessionID := strings.TrimSpace(q.Get("play_session_id"))
	if playSessionID == "" {
		playSessionID = crypto.RandomGUID()
	}

	var b strings.Builder
	b.WriteString("#EXTM3U\n")
	fmt.Fprintf(&b, "#EXT-X-VERSION:%d\n", hlsVersion)
	for _, v := range variants {
		vp := url.Values{}
		vp.Set("source_id", src.id)
		vp.Set("play_session_id", playSessionID)
		vp.Set("format", fmtOut)
		vp.Set("max_bitrate", strconv.FormatInt(v.TotalBandwidth, 10))
		vp.Set("max_width", strconv.Itoa(v.Width))
		vp.Set("max_height", strconv.Itoa(v.Height))
		for _, copyKey := range []string{"start_ticks", "audio_index", "sub_index", "sub_method"} {
			if val := strings.TrimSpace(q.Get(copyKey)); val != "" {
				vp.Set(copyKey, val)
			}
		}
		fmt.Fprintf(&b, "#EXT-X-STREAM-INF:BANDWIDTH=%d,AVERAGE-BANDWIDTH=%d,RESOLUTION=%dx%d,CODECS=\"avc1.640028,mp4a.40.2\"\n",
			v.TotalBandwidth, v.TotalBandwidth, v.Width, v.Height)
		fmt.Fprintf(&b, "/api/v1/player/items/%s/main.m3u8?%s\n", url.PathEscape(itemID), vp.Encode())
	}

	w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte(b.String()))
}

func (s *Server) handlePlayerHLSMain(w http.ResponseWriter, r *http.Request) {
	sess := currentAdminSession(r)
	if sess == nil || !sess.User.AllowsPlay() || !sess.User.AllowsTranscode() {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if s.transcode == nil {
		http.Error(w, "transcoding unavailable", http.StatusNotImplemented)
		return
	}
	c := s.cfg.Get()
	itemID := r.PathValue("id")
	q := r.URL.Query()
	sources, err := s.loadPlayerSources(r.Context(), itemID)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	src, ok := pickPlayerSource(sources, strings.TrimSpace(q.Get("source_id")))
	if !ok {
		http.NotFound(w, r)
		return
	}
	if !sess.User.CanAccessLibrary(src.libraryID) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if isCloudMediaSource(src) {
		http.Error(w, "cloud/virtual media sources do not support transcoding", http.StatusBadRequest)
		return
	}

	inputPath, rErr := s.resolveSourceMediaInput(r.Context(), src, r.Header.Get("User-Agent"))
	if rErr != nil {
		http.Error(w, telemetry.RedactURLsInText(rErr.Error()), http.StatusBadRequest)
		return
	}

	maxBitrate, _ := strconv.ParseInt(q.Get("max_bitrate"), 10, 64)
	maxWidth, _ := strconv.Atoi(q.Get("max_width"))
	maxHeight, _ := strconv.Atoi(q.Get("max_height"))
	startTicks, _ := strconv.ParseInt(q.Get("start_ticks"), 10, 64)
	fmtOut := strings.ToLower(strings.TrimSpace(q.Get("format")))
	if fmtOut != "fmp4" && fmtOut != "ts" {
		fmtOut = c.TranscodeFormat
		if fmtOut != "fmp4" {
			fmtOut = "ts"
		}
	}

	var audioIdxPtr *int
	if rawAI := strings.TrimSpace(q.Get("audio_index")); rawAI != "" {
		if ai, convErr := strconv.Atoi(rawAI); convErr == nil && ai >= 0 {
			audioIdxPtr = &ai
		}
	}

	subIdx := -1
	subRelIdx := -1
	subFile := ""
	subCodec := ""
	subMethod := strings.TrimSpace(q.Get("sub_method"))
	if rawSI := strings.TrimSpace(q.Get("sub_index")); rawSI != "" {
		if idx, convErr := strconv.Atoi(rawSI); convErr == nil {
			subIdx = idx
		}
	}
	if strings.EqualFold(subMethod, "Encode") && subIdx >= 100 {
		subMethod = "Encode"
		_ = s.db.QueryRowContext(r.Context(),
			`SELECT file_path, codec FROM external_subtitles WHERE item_id = ? AND source_id = ? AND stream_index = ?`,
			itemID, src.id, subIdx,
		).Scan(&subFile, &subCodec)
	} else if strings.EqualFold(subMethod, "Encode") && subIdx >= 0 {
		subMethod = "Encode"
		subCodec, subRelIdx = probe.ProbeEmbeddedSubtitle(r.Context(), c.FFprobePath, inputPath, subIdx)
	} else {
		subMethod = ""
		subIdx = -1
	}

	dynRange := ""
	if detailed := s.getCachedDetailedProbe(r.Context(), src.id, inputPath); detailed != nil {
		dynRange = detailed.DynamicRange
	}

	playSessionID := strings.TrimSpace(q.Get("play_session_id"))
	if playSessionID == "" {
		playSessionID = crypto.RandomGUID()
	}

	startAt := time.Now()
	info, err := s.transcode.StartOrReuse(r.Context(), transcode.SessionRequest{
		PlaySessionID:         playSessionID,
		UserID:                sess.User.ID,
		DeviceID:              "web-" + sess.User.ID,
		ItemID:                itemID,
		MediaSourceID:         src.id,
		InputPath:             inputPath,
		Format:                fmtOut,
		MaxBitrate:            maxBitrate,
		SourceWidth:           src.width,
		SourceHeight:          src.height,
		SourceBitrate:         src.bitrate,
		SourceVideoCodec:      src.videoCodec,
		MaxWidth:              maxWidth,
		MaxHeight:             maxHeight,
		StartTicks:            startTicks,
		AudioStreamIndex:      audioIdxPtr,
		SubtitleFile:          subFile,
		SubtitleStreamIndex:   subIdx,
		SubtitleRelativeIndex: subRelIdx,
		SubtitleCodec:         subCodec,
		SubtitleMethod:        subMethod,
		DynamicRange:          dynRange,
	})
	if err != nil {
		if r.Context().Err() != nil || errors.Is(err, context.Canceled) {
			return
		}
		statusCode := http.StatusInternalServerError
		switch {
		case errors.Is(err, transcode.ErrConcurrencyLimit):
			statusCode = http.StatusTooManyRequests
		case errors.Is(err, transcode.ErrLowDiskSpace):
			statusCode = http.StatusInsufficientStorage
		case errors.Is(err, transcode.ErrTranscodeDisabled):
			statusCode = http.StatusBadRequest
		}
		if s.delivery != nil {
			dev := strings.TrimSpace(c.TranscodeDevice)
			if dev == "" {
				dev = strings.TrimSpace(c.TranscodeBackend)
			}
			traceCtx, cancelTrace := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
			s.delivery.RecordTrace(traceCtx, delivery.DeliveryTrace{
				WorkID:         src.workID,
				SourceID:       src.id,
				ClientName:     "yijie Web",
				Decision:       delivery.DecisionTranscode,
				Device:         dev,
				Codec:          transcode.FormatCodecDisplay(src.videoCodec),
				FallbackReason: delivery.RedactText(err.Error()),
				UpstreamStatus: statusCode,
				LatencyMs:      time.Since(startAt).Milliseconds(),
			})
			cancelTrace()
		}
		switch {
		case errors.Is(err, transcode.ErrConcurrencyLimit):
			http.Error(w, err.Error(), http.StatusTooManyRequests)
		case errors.Is(err, transcode.ErrLowDiskSpace):
			http.Error(w, err.Error(), http.StatusInsufficientStorage)
		case errors.Is(err, transcode.ErrTranscodeDisabled):
			http.Error(w, err.Error(), http.StatusBadRequest)
		default:
			http.Error(w, "transcoding failed", http.StatusInternalServerError)
		}
		return
	}
	if s.delivery != nil {
		traceDevice, traceCodec := transcode.FormatTraceDeviceAndCodec(info)
		s.delivery.RecordTrace(r.Context(), delivery.DeliveryTrace{
			WorkID:         src.workID,
			SourceID:       src.id,
			ClientName:     "yijie Web",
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

	baseSegURL := fmt.Sprintf("/api/v1/player/items/%s/hls/%s/", url.PathEscape(itemID), url.PathEscape(info.ID))
	lines := strings.Split(string(playlistBytes), "\n")
	for i, line := range lines {
		trim := strings.TrimSpace(line)
		if trim == "" {
			continue
		}
		if strings.HasPrefix(trim, "#EXT-X-MAP:URI=\"") {
			lines[i] = strings.Replace(trim, "URI=\"init.mp4\"", fmt.Sprintf("URI=\"%sinit.mp4\"", baseSegURL), 1)
			continue
		}
		if !strings.HasPrefix(trim, "#") && !strings.HasPrefix(trim, "/") && !strings.HasPrefix(trim, "http") {
			lines[i] = baseSegURL + trim
		}
	}

	w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-YiJie-Transcode-Id", info.ID)
	w.Header().Set("X-YiJie-Transcode-Backend", info.ActualBackend)
	_, _ = w.Write([]byte(strings.Join(lines, "\n")))
}

func (s *Server) handlePlayerHLSSegment(w http.ResponseWriter, r *http.Request) {
	sess := currentAdminSession(r)
	if sess == nil || !sess.User.AllowsPlay() || !sess.User.AllowsTranscode() {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if s.transcode == nil {
		http.NotFound(w, r)
		return
	}
	itemID := r.PathValue("id")
	transcodeID := r.PathValue("transcodeId")
	file := r.PathValue("file")

	tSess, ok := s.transcode.GetSession(transcodeID)
	if !ok {
		http.NotFound(w, r)
		return
	}
	if tSess.ItemID != "" && tSess.ItemID != itemID {
		http.NotFound(w, r)
		return
	}
	if !sess.User.IsAdmin() && tSess.UserID != "" && tSess.UserID != sess.User.ID {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	segPath, err := s.transcode.ResolveSegmentPath(transcodeID, file)
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		http.NotFound(w, r)
		return
	}
	switch strings.ToLower(filepath.Ext(segPath)) {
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

func (s *Server) handlePlayerSubtitle(w http.ResponseWriter, r *http.Request) {
	sess := currentAdminSession(r)
	if sess == nil || !sess.User.AllowsPlay() {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	itemID := r.PathValue("id")
	sourceID := r.PathValue("sourceId")
	rawIdx := strings.TrimSuffix(strings.TrimSuffix(r.PathValue("index"), ".vtt"), ".VTT")
	idx, err := strconv.Atoi(rawIdx)
	if err != nil || idx < 0 {
		http.NotFound(w, r)
		return
	}

	sources, sErr := s.loadPlayerSources(r.Context(), itemID)
	if sErr != nil {
		http.NotFound(w, r)
		return
	}
	src, ok := pickPlayerSource(sources, sourceID)
	if !ok {
		http.NotFound(w, r)
		return
	}
	if !sess.User.CanAccessLibrary(src.libraryID) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}

	if idx >= 100 {
		var fp, codec string
		err := s.db.QueryRowContext(r.Context(),
			`SELECT file_path, codec FROM external_subtitles WHERE item_id = ? AND source_id = ? AND stream_index = ?`,
			itemID, sourceID, idx,
		).Scan(&fp, &codec)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		body, ct, convErr := transcode.ConvertSubtitleFile(fp, codec, "vtt")
		if convErr != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", ct)
		w.Header().Set("Cache-Control", "private, max-age=3600")
		_, _ = w.Write(body)
		return
	}

	if isCloudMediaSource(src) {
		http.Error(w, "网盘资源不支持提取内封字幕", http.StatusBadRequest)
		return
	}
	inputPath, rErr := s.resolveSourceMediaInput(r.Context(), src, r.Header.Get("User-Agent"))
	if rErr != nil {
		http.Error(w, telemetry.RedactURLsInText(rErr.Error()), http.StatusBadRequest)
		return
	}
	body, extErr := s.getCachedEmbeddedSubVTT(r.Context(), src.id, inputPath, idx)
	if extErr != nil {
		http.Error(w, "提取内封字幕失败", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "text/vtt; charset=utf-8")
	w.Header().Set("Cache-Control", "private, max-age=3600")
	_, _ = w.Write(body)
}

func (s *Server) handlePlayerThumbnail(w http.ResponseWriter, r *http.Request) {
	sess := currentAdminSession(r)
	if sess == nil || !sess.User.AllowsPlay() {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if s.thumbs == nil {
		http.NotFound(w, r)
		return
	}
	itemID := r.PathValue("id")
	var libID string
	if err := s.db.QueryRowContext(r.Context(), `SELECT library_id FROM media_items WHERE id = ?`, itemID).Scan(&libID); err != nil {
		http.NotFound(w, r)
		return
	}
	if !sess.User.CanAccessLibrary(libID) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	idx, err := strconv.Atoi(r.PathValue("index"))
	if err != nil || idx < 0 {
		http.NotFound(w, r)
		return
	}
	imgPath, err := s.thumbs.GetThumbnailPath(r.Context(), itemID, "preview", idx)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "private, max-age=86400")
	http.ServeFile(w, r, imgPath)
}

func (s *Server) handlePlayerTranscodeStatus(w http.ResponseWriter, r *http.Request) {
	sess := currentAdminSession(r)
	if sess == nil {
		writeErr(w, http.StatusUnauthorized, "未登录或会话已失效")
		return
	}
	psID := strings.TrimSpace(r.PathValue("playSessionId"))
	if psID != "" {
		var ownerID string
		err := s.db.QueryRowContext(r.Context(), `SELECT user_id FROM playback_sessions WHERE play_session_id = ?`, psID).Scan(&ownerID)
		if err == nil && ownerID != sess.User.ID {
			writeErr(w, http.StatusForbidden, "播放会话属于其他用户")
			return
		}
	}
	if s.transcode == nil {
		writeJSON(w, http.StatusOK, map[string]any{"active": false})
		return
	}
	for _, ts := range s.transcode.ListActive() {
		if ts.PlaySessionID == psID {
			if ts.UserID != "" && ts.UserID != sess.User.ID {
				writeErr(w, http.StatusForbidden, "转码会话属于其他用户")
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"active":             true,
				"id":                 ts.ID,
				"actual_backend":     ts.ActualBackend,
				"requested_backend":  ts.RequestedBackend,
				"bitrate":            ts.Bitrate,
				"video_bitrate":      ts.VideoBitrate,
				"target_width":       ts.TargetWidth,
				"target_height":      ts.TargetHeight,
				"buffered_ahead_sec": ts.BufferedAheadSec,
				"throttled":          ts.Throttled,
				"status":             ts.Status,
			})
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"active": false})
}

type playerReportReq struct {
	ItemID        string  `json:"item_id"`
	MediaSourceID string  `json:"media_source_id"`
	PlaySessionID string  `json:"play_session_id"`
	PositionSec   float64 `json:"position_sec"`
	IsPaused      bool    `json:"is_paused"`
	PlayMethod    string  `json:"play_method"`
}

func decodePlayerReportBody(r *http.Request, out *playerReportReq) error {
	raw, err := io.ReadAll(io.LimitReader(r.Body, 16*1024))
	if err != nil {
		return err
	}
	if len(raw) == 0 {
		return errors.New("empty body")
	}
	return json.Unmarshal(raw, out)
}

// checkWebPlayerWriteAccess 校验 Web 播放进度/停止写入的库可见性、会话属主与条目一致性（R-G04）。
// 返回 code=0 表示允许写入；code=204 表示已停止会话按幂等空操作处理；其余为 HTTP 错误码。
func (s *Server) checkWebPlayerWriteAccess(ctx context.Context, sess *auth.AuthSession, itemID, playSessionID string) (int, string) {
	if sess == nil {
		return http.StatusUnauthorized, "未登录或会话已失效"
	}
	if !sess.User.AllowsPlay() {
		return http.StatusForbidden, "当前账号未开启播放权限"
	}
	if itemID != "" {
		var libID string
		err := s.db.QueryRowContext(ctx, `SELECT COALESCE(library_id, '') FROM media_items WHERE id = ?`, itemID).Scan(&libID)
		if errors.Is(err, sql.ErrNoRows) {
			return http.StatusNotFound, "媒体条目不存在"
		}
		if err != nil {
			return http.StatusInternalServerError, "查询媒体条目失败"
		}
		if libID != "" && !sess.User.CanAccessLibrary(libID) {
			return http.StatusForbidden, "当前账号无权访问该媒体库"
		}
	}
	if playSessionID != "" {
		var ownerID, sessItemID, state string
		err := s.db.QueryRowContext(ctx, `SELECT user_id, COALESCE(item_id, ''), state FROM playback_sessions WHERE play_session_id = ?`, playSessionID).Scan(&ownerID, &sessItemID, &state)
		if err == nil {
			if ownerID != sess.User.ID {
				return http.StatusForbidden, "播放会话属于其他用户"
			}
			if itemID != "" && sessItemID != "" && sessItemID != itemID {
				return http.StatusForbidden, "上报条目与播放会话条目不一致"
			}
			if state == "stopped" {
				return http.StatusNoContent, ""
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return http.StatusInternalServerError, "查询播放会话失败"
		}
	}
	return 0, ""
}

func (s *Server) handlePlayerProgress(w http.ResponseWriter, r *http.Request) {
	sess := currentAdminSession(r)
	if sess == nil || !sess.User.AllowsPlay() {
		writeErr(w, http.StatusForbidden, "当前账号未开启播放权限")
		return
	}
	var req playerReportReq
	if err := decodePlayerReportBody(r, &req); err != nil || req.ItemID == "" {
		writeErr(w, http.StatusBadRequest, "参数错误")
		return
	}
	if req.PositionSec < 0 {
		req.PositionSec = 0
	}
	posTicks := int64(req.PositionSec * 10_000_000.0)
	if req.PlayMethod == "" {
		req.PlayMethod = "DirectPlay"
	}
	ip := auth.ExtractRemoteIP(r, s.cfg.Get().TrustedProxies)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	devID := "web-" + sess.User.ID

	s.playMu.Lock()
	defer s.playMu.Unlock()

	if code, msg := s.checkWebPlayerWriteAccess(r.Context(), sess, req.ItemID, req.PlaySessionID); code != 0 {
		if code == http.StatusNoContent {
			w.WriteHeader(http.StatusNoContent)
		} else {
			writeErr(w, code, msg)
		}
		return
	}

	if req.PlaySessionID != "" {
		var ownerID, state string
		err := s.db.QueryRowContext(r.Context(), `SELECT user_id, state FROM playback_sessions WHERE play_session_id = ?`, req.PlaySessionID).Scan(&ownerID, &state)
		if errors.Is(err, sql.ErrNoRows) {
			_, _ = s.db.ExecContext(r.Context(), `
				INSERT INTO playback_sessions(play_session_id, user_id, item_id, media_source_id, client_name, device_name, device_id, remote_ip, play_method, position_ticks, is_paused, state, seq_no, started_at, last_activity_at)
				VALUES(?, ?, ?, ?, 'yijie Web', 'Web Browser', ?, ?, ?, ?, ?, 'playing', 1, ?, ?)
			`, req.PlaySessionID, sess.User.ID, req.ItemID, req.MediaSourceID, devID, ip, req.PlayMethod, posTicks, boolToInt(req.IsPaused), now, now)
		} else if err == nil && ownerID == sess.User.ID && state != "stopped" {
			_, _ = s.db.ExecContext(r.Context(), `
				UPDATE playback_sessions SET position_ticks = ?, is_paused = ?, play_method = ?, seq_no = seq_no + 1, last_activity_at = ?
				WHERE play_session_id = ?
			`, posTicks, boolToInt(req.IsPaused), req.PlayMethod, now, req.PlaySessionID)
		}
	}

	s.updatePlayerUserProgressLocked(r.Context(), sess.User.ID, req.ItemID, posTicks, false)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handlePlayerStop(w http.ResponseWriter, r *http.Request) {
	sess := currentAdminSession(r)
	if sess == nil || !sess.User.AllowsPlay() {
		writeErr(w, http.StatusForbidden, "当前账号未开启播放权限")
		return
	}
	var req playerReportReq
	if err := decodePlayerReportBody(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "参数错误")
		return
	}
	if req.PositionSec < 0 {
		req.PositionSec = 0
	}
	posTicks := int64(req.PositionSec * 10_000_000.0)
	now := time.Now().UTC().Format(time.RFC3339Nano)

	s.playMu.Lock()
	if code, msg := s.checkWebPlayerWriteAccess(r.Context(), sess, req.ItemID, req.PlaySessionID); code != 0 {
		s.playMu.Unlock()
		if code == http.StatusNoContent {
			w.WriteHeader(http.StatusNoContent)
		} else {
			writeErr(w, code, msg)
		}
		return
	}
	if req.PlaySessionID != "" {
		var ownerID, state string
		err := s.db.QueryRowContext(r.Context(), `SELECT user_id, state FROM playback_sessions WHERE play_session_id = ?`, req.PlaySessionID).Scan(&ownerID, &state)
		if err == nil && ownerID == sess.User.ID && state != "stopped" {
			_, _ = s.db.ExecContext(r.Context(),
				`UPDATE playback_sessions SET position_ticks = ?, state = 'stopped', stopped_at = ?, last_activity_at = ? WHERE play_session_id = ?`,
				posTicks, now, now, req.PlaySessionID)
		}
	}
	if req.ItemID != "" {
		s.updatePlayerUserProgressLocked(r.Context(), sess.User.ID, req.ItemID, posTicks, true)
	}
	s.playMu.Unlock()

	if s.transcode != nil && req.PlaySessionID != "" {
		s.transcode.StopByPlaySessionOrDeviceForUser(sess.User.ID, sess.User.IsAdmin(), req.PlaySessionID, "")
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) updatePlayerUserProgressLocked(ctx context.Context, userID, itemID string, positionTicks int64, isStop bool) {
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

	var curPlayed, curPlayCount, curFav int
	if s.workGraph != nil && workID != "" {
		// Single authoritative source: user_work_state (R-M09); never merge with stale projection.
		if prevState, wErr := s.workGraph.GetUserWorkState(ctx, userID, workID); wErr == nil && prevState != nil {
			if prevState.Played {
				curPlayed = 1
			}
			curPlayCount = prevState.PlayCount
			if prevState.IsFavorite {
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
			savedPos = 0
		}
	} else if runtimeTicks == 0 && isStop && positionTicks > 0 && positionTicks < 30*10_000_000 {
		savedPos = 0
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	if s.workGraph != nil && workID != "" {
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

func boolToInt(v bool) int {
	if v {
		return 1
	}
	return 0
}
