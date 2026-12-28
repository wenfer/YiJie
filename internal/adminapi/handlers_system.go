package adminapi

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"yijie/internal/auth"
	"yijie/internal/cfgpkg"
	"yijie/internal/config"
	"yijie/internal/db"
	"yijie/internal/library"
	"yijie/internal/probe"
	"yijie/internal/transcode"
)

func (s *Server) handleListUsers(w http.ResponseWriter, r *http.Request) {
	users, err := s.auth.ListUsers(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, users)
}

func (s *Server) handleCreateUser(w http.ResponseWriter, r *http.Request) {
	var req auth.CreateUserInput
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	u, err := s.auth.CreateUserWithOptions(r.Context(), req)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, u)
}

func (s *Server) handleUpdateUser(w http.ResponseWriter, r *http.Request) {
	targetID := r.PathValue("id")
	var req auth.UpdateUserAuthzInput
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	if cur := currentAdminSession(r); cur != nil && cur.User.ID == targetID {
		if req.RoleID != nil && strings.TrimSpace(*req.RoleID) != "" && *req.RoleID != cur.User.RoleID {
			writeErr(w, http.StatusBadRequest, "不能修改当前登录账号的角色")
			return
		}
	}
	u, err := s.auth.UpdateUserAuthz(r.Context(), targetID, req)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, u)
}

func (s *Server) handleSetUserDeletePermission(w http.ResponseWriter, r *http.Request) {
	var req struct {
		CanDelete bool `json:"can_delete"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	if err := s.auth.SetUserCanDelete(r.Context(), r.PathValue("id"), req.CanDelete); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true, "can_delete": req.CanDelete})
}

func (s *Server) handleChangeUserPassword(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	if err := s.auth.ChangePassword(r.Context(), r.PathValue("id"), req.Password); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleDisableUser(w http.ResponseWriter, r *http.Request) {
	targetID := r.PathValue("id")
	var req struct {
		Disabled bool `json:"disabled"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	if req.Disabled {
		if cur := currentAdminSession(r); cur != nil && cur.User.ID == targetID {
			writeErr(w, http.StatusBadRequest, "不能删除或禁用当前登录的管理员账号")
			return
		}
	}
	if err := s.auth.SetUserDisabled(r.Context(), targetID, req.Disabled); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleDeleteUser(w http.ResponseWriter, r *http.Request) {
	targetID := r.PathValue("id")
	if cur := currentAdminSession(r); cur != nil && cur.User.ID == targetID {
		writeErr(w, http.StatusBadRequest, "不能删除或禁用当前登录的管理员账号")
		return
	}
	if err := s.auth.DeleteUser(r.Context(), targetID); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleRevokeUserSessions(w http.ResponseWriter, r *http.Request) {
	targetID := r.PathValue("id")
	if err := s.auth.RevokeAllUserTokens(r.Context(), targetID); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleListDevices(w http.ResponseWriter, r *http.Request) {
	list, err := s.auth.ListActiveTokens(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleRevokeDevice(w http.ResponseWriter, r *http.Request) {
	if err := s.auth.RevokeTokenByID(r.Context(), r.PathValue("tokenId")); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleAuthorizeQuickConnect(w http.ResponseWriter, r *http.Request) {
	if s.onAuthorizeQuickConnect == nil {
		writeErr(w, http.StatusNotImplemented, "QuickConnect 未启用")
		return
	}
	var req struct {
		Code   string `json:"code"`
		UserID string `json:"user_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	uid := strings.TrimSpace(req.UserID)
	if uid == "" {
		if cur := currentAdminSession(r); cur != nil {
			uid = cur.User.ID
		}
	}
	if err := s.onAuthorizeQuickConnect(req.Code, uid); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// --- System Probe, Settings, Tasks, Logs, Backup, ContractTest ---

func (s *Server) handleGetProbe(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.probeData)
}

func (s *Server) handleRunProbe(w http.ResponseWriter, r *http.Request) {
	c := s.cfg.Get()
	s.probeData = probe.DetectSystem(r.Context(), c.FFprobePath, c.FFmpegPath)
	writeJSON(w, http.StatusOK, s.probeData)
}

func (s *Server) handleProbeHardwareTarget(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Backend    string `json:"backend"`
		DevicePath string `json:"device_path"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	if err := config.ValidateTranscodeDevice(req.DevicePath); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	c := s.cfg.Get()
	res := probe.ProbeHardwareTarget(r.Context(), c.FFmpegPath, req.Backend, req.DevicePath)
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleGetGPUMetrics(w http.ResponseWriter, r *http.Request) {
	if s.gpuMon == nil {
		writeJSON(w, http.StatusOK, probe.GPUSnapshot{GPUs: []probe.GPUMetric{}})
		return
	}
	var pids []int
	if s.transcode != nil {
		pids = s.transcode.ActiveFFmpegPIDs()
	}
	writeJSON(w, http.StatusOK, s.gpuMon.Snapshot(r.Context(), pids))
}

func (s *Server) handleTranscodeBenchmark(w http.ResponseWriter, r *http.Request) {
	c := s.cfg.Get()
	var req struct {
		Backend    string `json:"backend"`
		DevicePath string `json:"device_path"`
		Preset     string `json:"preset"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	if req.Backend == "" {
		req.Backend = c.TranscodeBackend
	}
	if req.DevicePath == "" {
		req.DevicePath = c.TranscodeDevice
	}
	if req.Preset == "" {
		req.Preset = c.TranscodePreset
	}
	res := probe.RunHardwareBenchmark(r.Context(), c.FFmpegPath, req.Backend, req.DevicePath, req.Preset)
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleListTranscodeSessions(w http.ResponseWriter, r *http.Request) {
	out := []transcode.SessionInfo{}
	if s.transcode != nil {
		out = s.transcode.ListActive()
	}
	// Append recent stopped/failed DB sessions not already in memory, capped to 5 total.
	seen := make(map[string]bool, len(out))
	for _, x := range out {
		seen[x.ID] = true
	}
	rows, err := s.db.QueryContext(r.Context(), `
		SELECT
			id, play_session_id, user_id, item_id, media_source_id, format,
			requested_backend, actual_backend, device_path,
			source_video_codec, target_video_codec, fallback_reason,
			bitrate, video_bitrate, audio_bitrate, target_width, target_height,
			start_ticks, subtitle_method, ffmpeg_command, status, exit_code, exit_error,
			stderr_tail, stage_history_json, temp_dir, started_at, COALESCE(stopped_at, '')
		FROM transcode_sessions
		ORDER BY started_at DESC
		LIMIT ?
	`, transcode.MaxRetainedSessions)
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var x transcode.SessionInfo
			var exitCode sql.NullInt64
			var historyJSON string
			if rows.Scan(
				&x.ID, &x.PlaySessionID, &x.UserID, &x.ItemID, &x.MediaSourceID, &x.Format,
				&x.RequestedBackend, &x.ActualBackend, &x.DevicePath,
				&x.SourceVideoCodec, &x.TargetVideoCodec, &x.FallbackReason,
				&x.Bitrate, &x.VideoBitrate, &x.AudioBitrate, &x.TargetWidth, &x.TargetHeight,
				&x.StartTicks, &x.SubtitleMethod, &x.FFmpegCommand, &x.Status, &exitCode, &x.ExitError,
				&x.StderrTail, &historyJSON, &x.TempDir, &x.StartedAt, &x.StoppedAt,
			) == nil {
				if exitCode.Valid {
					c := int(exitCode.Int64)
					x.ExitCode = &c
				}
				if strings.TrimSpace(historyJSON) != "" {
					var stages []transcode.StageAttempt
					if json.Unmarshal([]byte(historyJSON), &stages) == nil {
						x.StageHistory = stages
					}
				}
				if !seen[x.ID] {
					out = append(out, x)
					seen[x.ID] = true
				}
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].StartedAt > out[j].StartedAt
	})
	if len(out) > transcode.MaxRetainedSessions {
		running := make([]transcode.SessionInfo, 0, len(out))
		rest := make([]transcode.SessionInfo, 0, len(out))
		for _, item := range out {
			if item.Status == "running" {
				running = append(running, item)
			} else {
				rest = append(rest, item)
			}
		}
		if len(running) >= transcode.MaxRetainedSessions {
			out = running
		} else {
			need := transcode.MaxRetainedSessions - len(running)
			if need > len(rest) {
				need = len(rest)
			}
			out = append(running, rest[:need]...)
			sort.Slice(out, func(i, j int) bool {
				return out[i].StartedAt > out[j].StartedAt
			})
		}
	}
	for i := range out {
		if out[i].ItemTitle == "" && out[i].ItemID != "" && s.db != nil {
			var title string
			if s.db.QueryRowContext(r.Context(), `SELECT COALESCE(title, '') FROM media_items WHERE id = ?`, out[i].ItemID).Scan(&title) == nil && title != "" {
				out[i].ItemTitle = title
			}
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleStopTranscodeSession(w http.ResponseWriter, r *http.Request) {
	if s.transcode == nil {
		writeErr(w, http.StatusNotImplemented, "转码服务未启用")
		return
	}
	ok := s.transcode.StopSession(r.PathValue("id"))
	writeJSON(w, http.StatusOK, map[string]bool{"stopped": ok})
}

func maskedSecret(v string) string {
	if v != "" {
		return "********"
	}
	return ""
}

func scrapePrimaryOrDefault(v string) string {
	if strings.TrimSpace(v) == "" {
		return "tmdb"
	}
	return v
}

func (s *Server) handleGetMediaDirs(w http.ResponseWriter, _ *http.Request) {
	c := s.cfg.Get()
	writeJSON(w, http.StatusOK, map[string]any{
		"media_dirs": nonNilStrings(c.MediaDirs),
	})
}

func (s *Server) handleGetScrapeSettings(w http.ResponseWriter, _ *http.Request) {
	c := s.cfg.Get()
	writeJSON(w, http.StatusOK, map[string]any{
		"scrape_primary_provider": scrapePrimaryOrDefault(c.ScrapePrimaryProvider),
		"scrape_fallback_enabled": c.ScrapeFallbackEnabled,
		"scrape_proxy_url":        c.ScrapeProxyURL,
		"metadata_languages":      c.MetadataLanguages,
		"enable_tmdb":             c.EnableTMDB,
		"has_tmdb_api_key":        c.TMDBAPIKey != "",
		"tmdb_api_key_masked":     maskedSecret(c.TMDBAPIKey),
		"tmdb_base_url":           c.TMDBBaseURL,
		"tmdb_image_base_url":     c.TMDBImageBaseURL,
		"enable_douban":           c.EnableDouban,
		"has_douban_cookie":       c.DoubanCookie != "",
		"douban_cookie_masked":    maskedSecret(c.DoubanCookie),
		"douban_base_url":         c.DoubanBaseURL,
	})
}

func (s *Server) handleGetTranscodeSettings(w http.ResponseWriter, _ *http.Request) {
	c := s.cfg.Get()
	writeJSON(w, http.StatusOK, map[string]any{
		"enable_transcoding":              c.EnableTranscoding,
		"enable_adaptive_transcoding":     c.EnableAdaptiveTranscoding,
		"enable_experimental_hw_backends": c.EnableExperimentalHWBackends,
		"transcode_backend":               c.TranscodeBackend,
		"transcode_device":                c.TranscodeDevice,
		"transcode_hw_profile":            c.TranscodeHWProfile,
		"transcode_format":                c.TranscodeFormat,
		"transcode_preset":                c.TranscodePreset,
		"transcode_max_concurrent":        c.TranscodeMaxConcurrent,
		"transcode_throttle_secs":         c.TranscodeThrottleSecs,
		"transcode_min_free_mb":           c.TranscodeMinFreeMB,
		"direct_link_max_ttl_sec":         c.DirectLinkMaxTTLSec,
		"enable_preview_thumbnails":       c.EnablePreviewThumbnails,
		"played_threshold_pct":            c.PlayedThresholdPct,
		"resume_min_pct":                  c.ResumeMinPct,
	})
}

func (s *Server) handleGetPluginsSettings(w http.ResponseWriter, _ *http.Request) {
	c := s.cfg.Get()
	writeJSON(w, http.StatusOK, map[string]any{
		"plugin_registry_url":                c.PluginRegistryURL,
		"plugin_mirror_prefix":               c.PluginMirrorPrefix,
		"plugin_timeout_sec":                 c.PluginTimeoutSec,
		"plugin_max_memory_mb":               c.PluginMaxMemoryMB,
		"plugin_update_check_interval_hours": c.PluginUpdateCheckIntervalHours,
		"sandbox_status":                     s.plugins.SandboxReport(),
	})
}

func (s *Server) handleGetOrganizeSettings(w http.ResponseWriter, _ *http.Request) {
	c := s.cfg.Get()
	writeJSON(w, http.StatusOK, map[string]any{
		"local_transfer_intake_mode": c.LocalTransferIntakeMode,
		"default_transfer_plugin_id": c.DefaultTransferPluginID,
		"watch_stable_seconds":       c.WatchStableSeconds,
		"watch_min_size_mb":          c.WatchMinSizeMB,
	})
}

func (s *Server) handleGetSettings(w http.ResponseWriter, _ *http.Request) {
	c := s.cfg.Get()
	// SEC-02: mask TMDB API key & Douban cookie in GET response.
	maskedKey := maskedSecret(c.TMDBAPIKey)
	maskedDoubanCookie := maskedSecret(c.DoubanCookie)
	primaryProv := scrapePrimaryOrDefault(c.ScrapePrimaryProvider)
	writeJSON(w, http.StatusOK, map[string]any{
		"server_id":                          c.ServerID,
		"server_name":                        c.ServerName,
		"language":                           c.Language,
		"media_dirs":                         nonNilStrings(c.MediaDirs),
		"enable_udp_discovery":               c.EnableUDPDiscovery,
		"enable_quick_connect":               c.EnableQuickConnect,
		"scrape_primary_provider":            primaryProv,
		"scrape_fallback_enabled":            c.ScrapeFallbackEnabled,
		"scrape_proxy_url":                   c.ScrapeProxyURL,
		"enable_tmdb":                        c.EnableTMDB,
		"has_tmdb_api_key":                   c.TMDBAPIKey != "",
		"tmdb_api_key_masked":                maskedKey,
		"tmdb_base_url":                      c.TMDBBaseURL,
		"tmdb_image_base_url":                c.TMDBImageBaseURL,
		"enable_douban":                      c.EnableDouban,
		"has_douban_cookie":                  c.DoubanCookie != "",
		"douban_cookie_masked":               maskedDoubanCookie,
		"douban_base_url":                    c.DoubanBaseURL,
		"metadata_languages":                 c.MetadataLanguages,
		"min_free_space_mb":                  c.MinFreeSpaceMB,
		"local_transfer_intake_mode":         c.LocalTransferIntakeMode,
		"default_transfer_plugin_id":         c.DefaultTransferPluginID,
		"watch_stable_seconds":               c.WatchStableSeconds,
		"watch_min_size_mb":                  c.WatchMinSizeMB,
		"direct_link_max_ttl_sec":            c.DirectLinkMaxTTLSec,
		"plugin_timeout_sec":                 c.PluginTimeoutSec,
		"plugin_max_memory_mb":               c.PluginMaxMemoryMB,
		"plugin_registry_url":                c.PluginRegistryURL,
		"plugin_mirror_prefix":               c.PluginMirrorPrefix,
		"plugin_update_check_interval_hours": c.PluginUpdateCheckIntervalHours,
		"login_max_failures":                 c.LoginMaxFailures,
		"login_lock_minutes":                 c.LoginLockMinutes,
		"admin_session_days":                 c.AdminSessionDays,
		"played_threshold_pct":               c.PlayedThresholdPct,
		"resume_min_pct":                     c.ResumeMinPct,
		"resume_min_rem_minutes":             c.ResumeMinRemMinutes,
		"log_level":                          c.LogLevel,
		"telemetry_retention_days":           c.TelemetryRetention,
		"trusted_proxies":                    c.TrustedProxies,
		"allowed_lan_hosts":                  c.AllowedLANHosts,
		"enable_transcoding":                 c.EnableTranscoding,
		"enable_adaptive_transcoding":        c.EnableAdaptiveTranscoding,
		"enable_experimental_hw_backends":    c.EnableExperimentalHWBackends,
		"transcode_backend":                  c.TranscodeBackend,
		"transcode_device":                   c.TranscodeDevice,
		"transcode_hw_profile":               c.TranscodeHWProfile,
		"transcode_format":                   c.TranscodeFormat,
		"transcode_preset":                   c.TranscodePreset,
		"transcode_max_concurrent":           c.TranscodeMaxConcurrent,
		"transcode_throttle_secs":            c.TranscodeThrottleSecs,
		"transcode_min_free_mb":              c.TranscodeMinFreeMB,
		"enable_preview_thumbnails":          c.EnablePreviewThumbnails,
		"config_dir":                         s.cfg.ConfigDir(),
		"data_dir":                           s.cfg.DataDir(),
		"backups_dir":                        s.cfg.BackupsDir(),
		"backup_interval_hours":              c.BackupIntervalHours,
		"backup_retention_count":             c.BackupRetentionCount,
		"backup_timeout_sec":                 c.BackupTimeoutSec,
		"backup_export_dir":                  c.BackupExportDir,
		"transcode_dir":                      s.cfg.TranscodeDir(),
		"app_name":                           config.AppName,
		"app_version":                        config.AppVersion,
		"git_commit":                         config.GitCommit,
		"build_time":                         config.BuildTime,
		"jellyfin_version":                   config.JellyfinVer,
		"sandbox_status":                     s.plugins.SandboxReport(),
	})
}

type settingsUpdateRequest struct {
	ServerName                     *string          `json:"server_name"`
	Language                       *string          `json:"language"`
	MediaDirs                      *[]string        `json:"media_dirs"`
	EnableUDPDiscovery             *bool            `json:"enable_udp_discovery"`
	EnableQuickConnect             *bool            `json:"enable_quick_connect"`
	TrustedProxies                 *[]string        `json:"trusted_proxies"`
	AllowedLANHosts                *[]string        `json:"allowed_lan_hosts"`
	ScrapePrimaryProvider          *string          `json:"scrape_primary_provider"`
	ScrapeFallbackEnabled          *bool            `json:"scrape_fallback_enabled"`
	ScrapeProxyURL                 *string          `json:"scrape_proxy_url"`
	EnableTMDB                     *bool            `json:"enable_tmdb"`
	TMDBAPIKey                     *string          `json:"tmdb_api_key"`
	TMDBBaseURL                    *string          `json:"tmdb_base_url"`
	TMDBImageBaseURL               *string          `json:"tmdb_image_base_url"`
	EnableDouban                   *bool            `json:"enable_douban"`
	DoubanCookie                   *string          `json:"douban_cookie"`
	DoubanBaseURL                  *string          `json:"douban_base_url"`
	MetadataLanguages              []string         `json:"metadata_languages"`
	MinFreeSpaceMB                 *int64           `json:"min_free_space_mb"`
	LocalTransferIntakeMode        *string          `json:"local_transfer_intake_mode"`
	DefaultTransferPluginID        *string          `json:"default_transfer_plugin_id"`
	WatchStableSeconds             *int             `json:"watch_stable_seconds"`
	WatchMinSizeMB                 *int64           `json:"watch_min_size_mb"`
	DirectLinkMaxTTLSec            *int             `json:"direct_link_max_ttl_sec"`
	PluginTimeoutSec               *int             `json:"plugin_timeout_sec"`
	PluginMaxMemoryMB              *int             `json:"plugin_max_memory_mb"`
	PluginRegistryURL              *string          `json:"plugin_registry_url"`
	PluginMirrorPrefix             *string          `json:"plugin_mirror_prefix"`
	PluginUpdateCheckIntervalHours *int             `json:"plugin_update_check_interval_hours"`
	LogLevel                       *string          `json:"log_level"`
	PlayedThresholdPct             *float64         `json:"played_threshold_pct"`
	ResumeMinPct                   *float64         `json:"resume_min_pct"`
	EnableTranscoding              *bool            `json:"enable_transcoding"`
	EnableAdaptiveTranscoding      *bool            `json:"enable_adaptive_transcoding"`
	EnableExperimentalHWBackends   *bool            `json:"enable_experimental_hw_backends"`
	TranscodeBackend               *string          `json:"transcode_backend"`
	TranscodeDevice                *string          `json:"transcode_device"`
	TranscodeHWProfile             *json.RawMessage `json:"transcode_hw_profile"`
	TranscodeFormat                *string          `json:"transcode_format"`
	TranscodePreset                *string          `json:"transcode_preset"`
	TranscodeMaxConcurrent         *int             `json:"transcode_max_concurrent"`
	TranscodeThrottleSecs          *int             `json:"transcode_throttle_secs"`
	TranscodeMinFreeMB             *int64           `json:"transcode_min_free_mb"`
	EnablePreviewThumbnails        *bool            `json:"enable_preview_thumbnails"`
}

func (s *Server) applySettingsUpdate(w http.ResponseWriter, req settingsUpdateRequest) {
	err := s.cfg.Update(func(c *config.Config) error {
		if req.ServerName != nil && strings.TrimSpace(*req.ServerName) != "" {
			c.ServerName = strings.TrimSpace(*req.ServerName)
		}
		if req.Language != nil && *req.Language != "" {
			c.Language = *req.Language
		}
		if req.MediaDirs != nil {
			dirs := normalizeMediaDirs(*req.MediaDirs, "")
			for _, d := range dirs {
				if err := library.ValidateDirAccessible(d, false); err != nil {
					return err
				}
			}
			c.MediaDirs = dirs
		}
		if req.EnableUDPDiscovery != nil {
			c.EnableUDPDiscovery = *req.EnableUDPDiscovery
		}
		if req.EnableQuickConnect != nil {
			c.EnableQuickConnect = *req.EnableQuickConnect
		}
		if req.TrustedProxies != nil {
			c.TrustedProxies = normalizeStringSlice(*req.TrustedProxies)
		}
		if req.AllowedLANHosts != nil {
			c.AllowedLANHosts = normalizeStringSlice(*req.AllowedLANHosts)
		}
		if req.ScrapePrimaryProvider != nil && strings.TrimSpace(*req.ScrapePrimaryProvider) != "" {
			sp := strings.ToLower(strings.TrimSpace(*req.ScrapePrimaryProvider))
			if sp != "tmdb" && sp != "douban" {
				return fmt.Errorf("不支持的主刮削源: %s", sp)
			}
			c.ScrapePrimaryProvider = sp
		}
		if req.ScrapeFallbackEnabled != nil {
			c.ScrapeFallbackEnabled = *req.ScrapeFallbackEnabled
		}
		if req.ScrapeProxyURL != nil {
			c.ScrapeProxyURL = strings.TrimSpace(*req.ScrapeProxyURL)
		}
		if req.EnableTMDB != nil {
			c.EnableTMDB = *req.EnableTMDB
		}
		if req.TMDBAPIKey != nil && *req.TMDBAPIKey != "********" {
			c.TMDBAPIKey = strings.TrimSpace(*req.TMDBAPIKey)
			s.scr.ResumeAutoScrape()
		}
		if req.TMDBBaseURL != nil {
			c.TMDBBaseURL = strings.TrimSpace(*req.TMDBBaseURL)
		}
		if req.TMDBImageBaseURL != nil {
			c.TMDBImageBaseURL = strings.TrimSpace(*req.TMDBImageBaseURL)
		}
		if req.EnableDouban != nil {
			c.EnableDouban = *req.EnableDouban
		}
		if req.DoubanCookie != nil && *req.DoubanCookie != "********" {
			c.DoubanCookie = strings.TrimSpace(*req.DoubanCookie)
			s.scr.ResumeAutoScrape()
		}
		if req.DoubanBaseURL != nil {
			c.DoubanBaseURL = strings.TrimSpace(*req.DoubanBaseURL)
		}
		if len(req.MetadataLanguages) > 0 {
			c.MetadataLanguages = req.MetadataLanguages
		}
		if req.MinFreeSpaceMB != nil && *req.MinFreeSpaceMB > 0 {
			c.MinFreeSpaceMB = *req.MinFreeSpaceMB
		}
		if req.LocalTransferIntakeMode != nil {
			mode, ok := config.NormalizeLocalTransferIntakeMode(*req.LocalTransferIntakeMode)
			if !ok {
				return fmt.Errorf("不支持的本地下载入库方式: %q", *req.LocalTransferIntakeMode)
			}
			c.LocalTransferIntakeMode = mode
		}
		if req.DefaultTransferPluginID != nil {
			c.DefaultTransferPluginID = strings.TrimSpace(*req.DefaultTransferPluginID)
		}
		if req.WatchStableSeconds != nil && *req.WatchStableSeconds > 0 {
			c.WatchStableSeconds = *req.WatchStableSeconds
		}
		if req.WatchMinSizeMB != nil && *req.WatchMinSizeMB >= 0 {
			c.WatchMinSizeMB = *req.WatchMinSizeMB
		}
		if req.DirectLinkMaxTTLSec != nil && *req.DirectLinkMaxTTLSec > 0 {
			c.DirectLinkMaxTTLSec = *req.DirectLinkMaxTTLSec
		}
		if req.PluginTimeoutSec != nil && *req.PluginTimeoutSec > 0 {
			c.PluginTimeoutSec = *req.PluginTimeoutSec
		}
		if req.PluginMaxMemoryMB != nil {
			v := *req.PluginMaxMemoryMB
			if v != 0 && (v < 64 || v > 2048) {
				return fmt.Errorf("单插件内存上限需为 0（不限制）或 64–2048 MB")
			}
			c.PluginMaxMemoryMB = v
		}
		if req.PluginRegistryURL != nil {
			c.PluginRegistryURL = strings.TrimSpace(*req.PluginRegistryURL)
		}
		if req.PluginMirrorPrefix != nil {
			c.PluginMirrorPrefix = strings.TrimSpace(*req.PluginMirrorPrefix)
		}
		if req.PluginUpdateCheckIntervalHours != nil {
			v := *req.PluginUpdateCheckIntervalHours
			if v < 0 || v > 168 {
				return fmt.Errorf("插件更新检查周期需为 0（关闭）或 1–168 小时")
			}
			c.PluginUpdateCheckIntervalHours = v
		}
		if req.LogLevel != nil {
			c.LogLevel = *req.LogLevel
			if s.logger != nil {
				s.logger.SetLevel(*req.LogLevel)
			}
		}
		if req.PlayedThresholdPct != nil && *req.PlayedThresholdPct > 0 && *req.PlayedThresholdPct <= 100 {
			c.PlayedThresholdPct = *req.PlayedThresholdPct
		}
		if req.ResumeMinPct != nil && *req.ResumeMinPct >= 0 && *req.ResumeMinPct < 100 {
			c.ResumeMinPct = *req.ResumeMinPct
		}
		if req.EnableTranscoding != nil {
			c.EnableTranscoding = *req.EnableTranscoding
		}
		if req.EnableAdaptiveTranscoding != nil {
			c.EnableAdaptiveTranscoding = *req.EnableAdaptiveTranscoding
		}
		if req.EnableExperimentalHWBackends != nil {
			c.EnableExperimentalHWBackends = *req.EnableExperimentalHWBackends
		}
		if req.TranscodeBackend != nil && strings.TrimSpace(*req.TranscodeBackend) != "" {
			bk := strings.ToLower(strings.TrimSpace(*req.TranscodeBackend))
			switch bk {
			case "auto", "software", "vaapi", "qsv", "nvenc", "rkmpp":
			default:
				return fmt.Errorf("不支持的硬解后端（%s），仅支持 auto/software/vaapi/qsv/nvenc/rkmpp", bk)
			}
			if (bk == "qsv" || bk == "nvenc" || bk == "rkmpp") && !c.EnableExperimentalHWBackends {
				return fmt.Errorf("实验级硬解后端（%s）默认关闭，请先开启实验级后端选项", bk)
			}
			c.TranscodeBackend = bk
		}
		if req.TranscodeDevice != nil {
			dev := strings.TrimSpace(*req.TranscodeDevice)
			if err := config.ValidateTranscodeDevice(dev); err != nil {
				return err
			}
			c.TranscodeDevice = dev
		}
		if req.TranscodeHWProfile != nil {
			trimmed := strings.TrimSpace(string(*req.TranscodeHWProfile))
			if trimmed == "" || trimmed == "null" {
				c.TranscodeHWProfile = nil
			} else {
				c.TranscodeHWProfile = append(json.RawMessage(nil), *req.TranscodeHWProfile...)
			}
		}
		if req.TranscodeFormat != nil && (*req.TranscodeFormat == "ts" || *req.TranscodeFormat == "fmp4") {
			c.TranscodeFormat = *req.TranscodeFormat
		}
		if req.TranscodePreset != nil && strings.TrimSpace(*req.TranscodePreset) != "" {
			preset := strings.ToLower(strings.TrimSpace(*req.TranscodePreset))
			if err := config.ValidateTranscodePreset(preset); err != nil {
				return err
			}
			c.TranscodePreset = preset
		}
		if req.TranscodeMaxConcurrent != nil && *req.TranscodeMaxConcurrent > 0 && *req.TranscodeMaxConcurrent <= 16 {
			c.TranscodeMaxConcurrent = *req.TranscodeMaxConcurrent
		}
		if req.TranscodeThrottleSecs != nil && *req.TranscodeThrottleSecs > 0 {
			c.TranscodeThrottleSecs = *req.TranscodeThrottleSecs
		}
		if req.TranscodeMinFreeMB != nil && *req.TranscodeMinFreeMB >= 100 {
			c.TranscodeMinFreeMB = *req.TranscodeMinFreeMB
		}
		if req.EnablePreviewThumbnails != nil {
			c.EnablePreviewThumbnails = *req.EnablePreviewThumbnails
		}
		return nil
	})
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if (req.PluginRegistryURL != nil || req.PluginMirrorPrefix != nil) && s.plugins != nil {
		s.plugins.InvalidateMarketplaceCache()
	}
	if s.discover != nil {
		s.discover.ResetOnSettingsChanged()
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleUpdateSettings(w http.ResponseWriter, r *http.Request) {
	var req settingsUpdateRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	s.applySettingsUpdate(w, req)
}

func (s *Server) handleUpdateScrapeSettings(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ScrapePrimaryProvider *string  `json:"scrape_primary_provider"`
		ScrapeFallbackEnabled *bool    `json:"scrape_fallback_enabled"`
		ScrapeProxyURL        *string  `json:"scrape_proxy_url"`
		MetadataLanguages     []string `json:"metadata_languages"`
		EnableTMDB            *bool    `json:"enable_tmdb"`
		TMDBAPIKey            *string  `json:"tmdb_api_key"`
		TMDBBaseURL           *string  `json:"tmdb_base_url"`
		TMDBImageBaseURL      *string  `json:"tmdb_image_base_url"`
		EnableDouban          *bool    `json:"enable_douban"`
		DoubanCookie          *string  `json:"douban_cookie"`
		DoubanBaseURL         *string  `json:"douban_base_url"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	s.applySettingsUpdate(w, settingsUpdateRequest{
		ScrapePrimaryProvider: body.ScrapePrimaryProvider,
		ScrapeFallbackEnabled: body.ScrapeFallbackEnabled,
		ScrapeProxyURL:        body.ScrapeProxyURL,
		MetadataLanguages:     body.MetadataLanguages,
		EnableTMDB:            body.EnableTMDB,
		TMDBAPIKey:            body.TMDBAPIKey,
		TMDBBaseURL:           body.TMDBBaseURL,
		TMDBImageBaseURL:      body.TMDBImageBaseURL,
		EnableDouban:          body.EnableDouban,
		DoubanCookie:          body.DoubanCookie,
		DoubanBaseURL:         body.DoubanBaseURL,
	})
}

func (s *Server) handleUpdateTranscodeSettings(w http.ResponseWriter, r *http.Request) {
	var body struct {
		EnableTranscoding            *bool            `json:"enable_transcoding"`
		EnableAdaptiveTranscoding    *bool            `json:"enable_adaptive_transcoding"`
		EnableExperimentalHWBackends *bool            `json:"enable_experimental_hw_backends"`
		TranscodeBackend             *string          `json:"transcode_backend"`
		TranscodeDevice              *string          `json:"transcode_device"`
		TranscodeHWProfile           *json.RawMessage `json:"transcode_hw_profile"`
		TranscodeFormat              *string          `json:"transcode_format"`
		TranscodePreset              *string          `json:"transcode_preset"`
		TranscodeMaxConcurrent       *int             `json:"transcode_max_concurrent"`
		TranscodeThrottleSecs        *int             `json:"transcode_throttle_secs"`
		TranscodeMinFreeMB           *int64           `json:"transcode_min_free_mb"`
		DirectLinkMaxTTLSec          *int             `json:"direct_link_max_ttl_sec"`
		EnablePreviewThumbnails      *bool            `json:"enable_preview_thumbnails"`
		PlayedThresholdPct           *float64         `json:"played_threshold_pct"`
		ResumeMinPct                 *float64         `json:"resume_min_pct"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	s.applySettingsUpdate(w, settingsUpdateRequest{
		EnableTranscoding:            body.EnableTranscoding,
		EnableAdaptiveTranscoding:    body.EnableAdaptiveTranscoding,
		EnableExperimentalHWBackends: body.EnableExperimentalHWBackends,
		TranscodeBackend:             body.TranscodeBackend,
		TranscodeDevice:              body.TranscodeDevice,
		TranscodeHWProfile:           body.TranscodeHWProfile,
		TranscodeFormat:              body.TranscodeFormat,
		TranscodePreset:              body.TranscodePreset,
		TranscodeMaxConcurrent:       body.TranscodeMaxConcurrent,
		TranscodeThrottleSecs:        body.TranscodeThrottleSecs,
		TranscodeMinFreeMB:           body.TranscodeMinFreeMB,
		DirectLinkMaxTTLSec:          body.DirectLinkMaxTTLSec,
		EnablePreviewThumbnails:      body.EnablePreviewThumbnails,
		PlayedThresholdPct:           body.PlayedThresholdPct,
		ResumeMinPct:                 body.ResumeMinPct,
	})
}

func (s *Server) handleUpdatePluginsSettings(w http.ResponseWriter, r *http.Request) {
	var body struct {
		PluginRegistryURL              *string `json:"plugin_registry_url"`
		PluginMirrorPrefix             *string `json:"plugin_mirror_prefix"`
		PluginTimeoutSec               *int    `json:"plugin_timeout_sec"`
		PluginMaxMemoryMB              *int    `json:"plugin_max_memory_mb"`
		PluginUpdateCheckIntervalHours *int    `json:"plugin_update_check_interval_hours"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	s.applySettingsUpdate(w, settingsUpdateRequest{
		PluginRegistryURL:              body.PluginRegistryURL,
		PluginMirrorPrefix:             body.PluginMirrorPrefix,
		PluginTimeoutSec:               body.PluginTimeoutSec,
		PluginMaxMemoryMB:              body.PluginMaxMemoryMB,
		PluginUpdateCheckIntervalHours: body.PluginUpdateCheckIntervalHours,
	})
}

func (s *Server) handleUpdateOrganizeSettings(w http.ResponseWriter, r *http.Request) {
	var body struct {
		LocalTransferIntakeMode *string `json:"local_transfer_intake_mode"`
		DefaultTransferPluginID *string `json:"default_transfer_plugin_id"`
		WatchStableSeconds      *int    `json:"watch_stable_seconds"`
		WatchMinSizeMB          *int64  `json:"watch_min_size_mb"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	s.applySettingsUpdate(w, settingsUpdateRequest{
		LocalTransferIntakeMode: body.LocalTransferIntakeMode,
		DefaultTransferPluginID: body.DefaultTransferPluginID,
		WatchStableSeconds:      body.WatchStableSeconds,
		WatchMinSizeMB:          body.WatchMinSizeMB,
	})
}

func (s *Server) handleListBackgroundTasks(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.tasks.List())
}

func (s *Server) handleGetSystemLogs(w http.ResponseWriter, _ *http.Request) {
	logFile := filepath.Join(s.cfg.LogsDir(), "yijie.log")
	f, err := os.Open(logFile)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"lines": []string{}})
		return
	}
	defer f.Close()
	raw, _ := io.ReadAll(io.LimitReader(f, 256*1024))
	allLines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(allLines) > 150 {
		allLines = allLines[len(allLines)-150:]
	}
	writeJSON(w, http.StatusOK, map[string]any{"lines": allLines})
}

func (s *Server) handleListBackups(w http.ResponseWriter, r *http.Request) {
	// R-G15: listing backups must NOT run full PRAGMA integrity_check on every
	// DB by default (opening the backups page on a multi-GB NAS DB stalled IO).
	// Full verification is opt-in via ?verify=1 / ?verify=true.
	verify := false
	if v := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("verify"))); v == "1" || v == "true" {
		verify = true
	}
	list, err := db.ListBackups(r.Context(), s.cfg.BackupsDir(), verify)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleCreateBackup(w http.ResponseWriter, r *http.Request) {
	now := time.Now().UTC()
	bDir := s.cfg.BackupsDir()
	dest := filepath.Join(bDir, "yijie-backup-"+now.Format("20060102-150405")+".db")
	if _, err := os.Stat(dest); err == nil {
		dest = filepath.Join(bDir, fmt.Sprintf("yijie-backup-%s-%d.db", now.Format("20060102-150405"), now.Nanosecond()))
	}
	timeout := time.Duration(s.cfg.Get().BackupTimeoutSec) * time.Second
	if timeout <= 0 {
		timeout = db.DefaultBackupTimeout
	}
	if err := db.ConsistentBackupSQLDBVerified(r.Context(), s.db, dest, timeout); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"backup_path": dest})
}

func (s *Server) handleRestoreBackup(w http.ResponseWriter, r *http.Request) {
	var req struct {
		BackupName string `json:"backup_name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	name := filepath.Base(strings.TrimSpace(req.BackupName))
	if name == "" || name == "." || name == ".." || !strings.HasSuffix(name, ".db") {
		writeErr(w, http.StatusBadRequest, "无效的备份文件名")
		return
	}
	bakPath := filepath.Join(s.cfg.BackupsDir(), name)
	if err := db.SchedulePendingRestore(s.cfg.BackupsDir(), name); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"verified":    true,
		"scheduled":   true,
		"backup_path": bakPath,
		"target_db":   s.cfg.DBPath(),
		"message":     "备份完整性检查通过，已标记为待恢复数据库。下次重启 yijie 进程时将自动原子替换生效。",
	})
}

func normalizeStringSlice(in []string) []string {
	out := make([]string, 0, len(in))
	seen := make(map[string]bool)
	for _, raw := range in {
		s := strings.TrimSpace(raw)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

func (s *Server) handleRunContractTest(w http.ResponseWriter, r *http.Request) {
	if s.contract == nil {
		writeErr(w, http.StatusNotImplemented, "契约测试未启用")
		return
	}
	rep, err := s.contract.RunReport(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, rep)
}

const maxUnifiedHTTPBodyBytes int64 = 20 << 30 // 20 GiB HTTP 上传防护上限（取消原 256MiB 业务硬上限，防 NAS 磁盘打满）

func (s *Server) handleExportUnifiedBackup(w http.ResponseWriter, r *http.Request) {
	if s.cfgpkg == nil {
		writeErr(w, http.StatusNotImplemented, "统一备份服务未启用")
		return
	}
	if r.URL.Query().Get("format") == "json" {
		archive, man, err := s.cfgpkg.ExportUnifiedBackup(r.Context())
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"filename":       "yijie-unified-backup.tar.gz",
			"archive_base64": base64.StdEncoding.EncodeToString(archive),
			"manifest":       man,
		})
		return
	}

	// Stream directly to HTTP response and a hidden temp file simultaneously without RAM buffering,
	// then atomically rename to the final managed filename only after a clean completion.
	bDir := s.cfg.BackupsDir()
	_ = os.MkdirAll(bDir, 0o750)
	bf, fErr := os.CreateTemp(bDir, ".yijie-unified-*.tar.gz.tmp")
	if fErr != nil {
		writeErr(w, http.StatusInternalServerError, fErr.Error())
		return
	}
	tmpPath := bf.Name()
	_ = os.Chmod(tmpPath, 0o600)

	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Disposition", `attachment; filename="yijie-unified-backup.tar.gz"`)
	cw := &countingWriteCloser{w: io.MultiWriter(w, bf), closer: bf}
	_, err := s.cfgpkg.WriteUnifiedBackup(r.Context(), cw)
	closeErr := cw.Close()
	if err != nil || closeErr != nil {
		_ = os.Remove(tmpPath)
		if cw.n == 0 {
			msg := "导出统一备份失败"
			if err != nil {
				msg = err.Error()
			} else if closeErr != nil {
				msg = closeErr.Error()
			}
			writeErr(w, http.StatusInternalServerError, msg)
		}
		return
	}
	now := time.Now().UTC()
	finalPath := filepath.Join(bDir, fmt.Sprintf("yijie-unified-%s-%d.tar.gz", now.Format("20060102-150405"), now.UnixNano()%1000000))
	if rErr := os.Rename(tmpPath, finalPath); rErr != nil {
		_ = os.Remove(tmpPath)
	}
	_, _ = db.PruneUnifiedBackups(bDir, db.DefaultUnifiedBackupRetention)
}

type countingWriteCloser struct {
	w      io.Writer
	closer io.Closer
	n      int64
}

func (c *countingWriteCloser) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

func (c *countingWriteCloser) Close() error { return c.closer.Close() }

func (s *Server) handlePreflightUnifiedBackup(w http.ResponseWriter, r *http.Request) {
	if s.cfgpkg == nil {
		writeErr(w, http.StatusNotImplemented, "统一备份服务未启用")
		return
	}
	up, err := s.spoolUnifiedHTTPUpload(w, r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	defer os.Remove(up.path)

	rep, _, pErr := s.cfgpkg.PreflightUnifiedBackupFile(r.Context(), up.path, up.archiveSHA, up.validateDirs)
	if pErr != nil {
		writeErr(w, http.StatusBadRequest, pErr.Error())
		return
	}
	writeJSON(w, http.StatusOK, rep)
}

func (s *Server) handleRestoreUnifiedBackup(w http.ResponseWriter, r *http.Request) {
	if s.cfgpkg == nil {
		writeErr(w, http.StatusNotImplemented, "统一备份服务未启用")
		return
	}
	mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if mediaType == "application/json" || mediaType == "" {
		body := http.MaxBytesReader(w, r.Body, maxUnifiedHTTPBodyBytes)
		var req struct {
			PreflightToken string            `json:"preflight_token"`
			ArchiveSHA256  string            `json:"archive_sha256"`
			ArchiveBase64  string            `json:"archive_base64"`
			ValidateDirs   bool              `json:"validate_dirs"`
			Refills        map[string]string `json:"refills"`
		}
		if err := json.NewDecoder(body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, "请求格式错误")
			return
		}
		var rep *cfgpkg.UnifiedRestoreReport
		var err error
		if strings.TrimSpace(req.PreflightToken) != "" {
			rep, err = s.cfgpkg.RestoreUnifiedBackupFromStaged(r.Context(), strings.TrimSpace(req.PreflightToken), cfgpkg.ImportOptions{
				ValidateDirs:  req.ValidateDirs,
				Refills:       req.Refills,
				ArchiveSHA256: req.ArchiveSHA256,
			})
		} else if strings.TrimSpace(req.ArchiveBase64) != "" {
			upPath, sErr := s.spoolUnifiedReaderToTempFile(base64.NewDecoder(base64.StdEncoding, strings.NewReader(req.ArchiveBase64)))
			if sErr != nil {
				writeErr(w, http.StatusBadRequest, sErr.Error())
				return
			}
			defer os.Remove(upPath)
			rep, err = s.restoreUnifiedFromTempFile(r.Context(), upPath, req.ArchiveSHA256, req.ValidateDirs, req.Refills)
		} else {
			writeErr(w, http.StatusBadRequest, "缺少 preflight_token 或备份包内容")
			return
		}
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		if s.plugins != nil {
			s.plugins.InvalidateMarketplaceCache()
		}
		writeJSON(w, http.StatusOK, rep)
		return
	}

	// Non-JSON (multipart/form-data or raw gzip) restore: stream upload to disk then preflight+stage once.
	up, err := s.spoolUnifiedHTTPUpload(w, r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	defer os.Remove(up.path)

	rep, err := s.restoreUnifiedFromTempFile(r.Context(), up.path, up.archiveSHA, up.validateDirs, up.refills)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if s.plugins != nil {
		s.plugins.InvalidateMarketplaceCache()
	}
	writeJSON(w, http.StatusOK, rep)
}

func (s *Server) restoreUnifiedFromTempFile(ctx context.Context, upPath, archiveSHA string, validateDirs bool, refills map[string]string) (*cfgpkg.UnifiedRestoreReport, error) {
	pre, token, err := s.cfgpkg.PreflightUnifiedBackupFile(ctx, upPath, archiveSHA, validateDirs)
	if err != nil {
		return nil, err
	}
	if !pre.Valid || token == "" {
		return nil, fmt.Errorf("统一备份包预检未通过: %s", strings.Join(pre.Errors, "; "))
	}
	return s.cfgpkg.RestoreUnifiedBackupFromStaged(ctx, token, cfgpkg.ImportOptions{
		ValidateDirs:  validateDirs,
		Refills:       refills,
		ArchiveSHA256: archiveSHA,
	})
}

func (s *Server) spoolUnifiedReaderToTempFile(r io.Reader) (string, error) {
	bDir := s.cfg.BackupsDir()
	_ = os.MkdirAll(bDir, 0o750)
	f, err := os.CreateTemp(bDir, ".unified-upload-*.tar.gz.tmp")
	if err != nil {
		return "", err
	}
	path := f.Name()
	_, cpErr := io.Copy(f, r)
	cErr := f.Close()
	if cpErr != nil || cErr != nil {
		_ = os.Remove(path)
		if cpErr != nil {
			return "", cpErr
		}
		return "", cErr
	}
	return path, nil
}

type unifiedHTTPUpload struct {
	path         string
	validateDirs bool
	archiveSHA   string
	refills      map[string]string
}

// spoolUnifiedHTTPUpload applies http.MaxBytesReader and streams multipart file parts (via MultipartReader,
// avoiding net/http's temp-file copies and in-memory accumulation) or raw gzip body straight to a temp file.
func (s *Server) spoolUnifiedHTTPUpload(w http.ResponseWriter, r *http.Request) (*unifiedHTTPUpload, error) {
	r.Body = http.MaxBytesReader(w, r.Body, maxUnifiedHTTPBodyBytes)
	mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	up := &unifiedHTTPUpload{}

	if mediaType == "multipart/form-data" {
		mr, mErr := r.MultipartReader()
		if mErr != nil {
			return nil, errors.New("无效的 multipart 上传")
		}
		cleanupOnErr := func(err error) (*unifiedHTTPUpload, error) {
			if up.path != "" {
				_ = os.Remove(up.path)
			}
			return nil, err
		}
		for {
			part, pErr := mr.NextPart()
			if pErr == io.EOF {
				break
			}
			if pErr != nil {
				return cleanupOnErr(errors.New("读取 multipart 表单失败"))
			}
			switch part.FormName() {
			case "validate_dirs":
				b, _ := io.ReadAll(io.LimitReader(part, 64))
				up.validateDirs = strings.TrimSpace(string(b)) == "true"
				_ = part.Close()
			case "archive_sha256":
				b, _ := io.ReadAll(io.LimitReader(part, 128))
				up.archiveSHA = strings.TrimSpace(string(b))
				_ = part.Close()
			case "refills":
				b, _ := io.ReadAll(io.LimitReader(part, 1<<20))
				_ = json.Unmarshal(b, &up.refills)
				_ = part.Close()
			case "file", "archive":
				if up.path != "" {
					_ = part.Close()
					continue
				}
				p, sErr := s.spoolUnifiedReaderToTempFile(part)
				_ = part.Close()
				if sErr != nil {
					return cleanupOnErr(sErr)
				}
				up.path = p
			default:
				_ = part.Close()
			}
		}
		if up.path == "" {
			return nil, errors.New("multipart 上传缺少 file 文件字段")
		}
		return up, nil
	}

	// Raw gzip / octet-stream body upload.
	p, err := s.spoolUnifiedReaderToTempFile(r.Body)
	if err != nil {
		return nil, err
	}
	up.path = p
	if r.URL.Query().Get("validate_dirs") == "true" {
		up.validateDirs = true
	}
	return up, nil
}

func (s *Server) handleExportConfigBundle(w http.ResponseWriter, r *http.Request) {
	if s.cfgpkg == nil {
		writeErr(w, http.StatusNotImplemented, "配置导入导出服务未启用")
		return
	}
	bundle, err := s.cfgpkg.Export(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, bundle)
}

func (s *Server) handleSetupConfigPreflight(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Get().SetupCompleted {
		writeErr(w, http.StatusForbidden, "初始化已完成，请登录后在系统页面操作")
		return
	}
	s.handlePreflightConfigBundle(w, r)
}

func (s *Server) handleSetupConfigImport(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Get().SetupCompleted {
		writeErr(w, http.StatusForbidden, "初始化已完成，请登录后在系统页面操作")
		return
	}
	s.handleImportConfigBundle(w, r)
}

func (s *Server) handlePreflightConfigBundle(w http.ResponseWriter, r *http.Request) {
	if s.cfgpkg == nil {
		writeErr(w, http.StatusNotImplemented, "配置导入导出服务未启用")
		return
	}
	var req struct {
		Bundle       cfgpkg.ConfigBundle `json:"bundle"`
		ValidateDirs bool                `json:"validate_dirs"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "配置包 JSON 格式错误")
		return
	}
	rep := s.cfgpkg.Preflight(r.Context(), req.Bundle, req.ValidateDirs)
	writeJSON(w, http.StatusOK, rep)
}

func (s *Server) handleImportConfigBundle(w http.ResponseWriter, r *http.Request) {
	if s.cfgpkg == nil {
		writeErr(w, http.StatusNotImplemented, "配置导入导出服务未启用")
		return
	}
	var req struct {
		Bundle       cfgpkg.ConfigBundle `json:"bundle"`
		ValidateDirs bool                `json:"validate_dirs"`
		Refills      map[string]string   `json:"refills"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "配置包 JSON 格式错误")
		return
	}
	rep, err := s.cfgpkg.Import(r.Context(), req.Bundle, cfgpkg.ImportOptions{
		ValidateDirs: req.ValidateDirs,
		Refills:      req.Refills,
	})
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if s.plugins != nil {
		s.plugins.InvalidateMarketplaceCache()
	}
	writeJSON(w, http.StatusOK, rep)
}
