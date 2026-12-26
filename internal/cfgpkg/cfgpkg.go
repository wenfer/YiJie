package cfgpkg

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"yijie/internal/config"
	"yijie/internal/crypto"
	"yijie/internal/kernel"
	"yijie/internal/library"
	"yijie/internal/pluginmgr"
	"yijie/internal/telemetry"
)

const (
	BundleSchemaName       = "yijie.config.bundle"
	BundleSchemaVersion    = "2.0"
	LegacySchemaVersion1_0 = "1.0"
)

func isSupportedBundleVersion(v string) bool {
	return v == BundleSchemaVersion || v == LegacySchemaVersion1_0
}

type ExportSettings struct {
	ServerName              string   `json:"server_name"`
	Language                string   `json:"language"`
	MediaDirs               []string `json:"media_dirs,omitempty"`
	ScrapePrimaryProvider   string   `json:"scrape_primary_provider,omitempty"`
	ScrapeFallbackEnabled   bool     `json:"scrape_fallback_enabled"`
	ScrapeProxyURL          string   `json:"scrape_proxy_url,omitempty"`
	EnableTMDB              bool     `json:"enable_tmdb"`
	TMDBAPIKey              string   `json:"tmdb_api_key,omitempty"`
	TMDBBaseURL             string   `json:"tmdb_base_url,omitempty"`
	TMDBImageBaseURL        string   `json:"tmdb_image_base_url,omitempty"`
	EnableDouban            bool     `json:"enable_douban"`
	DoubanCookie            string   `json:"douban_cookie,omitempty"`
	DoubanBaseURL           string   `json:"douban_base_url,omitempty"`
	MetadataLanguages       []string `json:"metadata_languages"`
	MinFreeSpaceMB          int64    `json:"min_free_space_mb"`
	LocalTransferIntakeMode string   `json:"local_transfer_intake_mode,omitempty"`
	DefaultTransferPluginID string   `json:"default_transfer_plugin_id,omitempty"`
	WatchStableSeconds      int      `json:"watch_stable_seconds"`
	WatchMinSizeMB          int64    `json:"watch_min_size_mb"`
	DirectLinkMaxTTLSec     int      `json:"direct_link_max_ttl_sec"`
	PluginTimeoutSec        int      `json:"plugin_timeout_sec"`
	PluginMaxMemoryMB       int      `json:"plugin_max_memory_mb,omitempty"`
	PluginRegistryURL              string   `json:"plugin_registry_url,omitempty"`
	PluginMirrorPrefix             string   `json:"plugin_mirror_prefix,omitempty"`
	PluginUpdateCheckIntervalHours *int     `json:"plugin_update_check_interval_hours,omitempty"`
	LoginMaxFailures        int      `json:"login_max_failures"`
	LoginLockMinutes        int      `json:"login_lock_minutes"`
	AdminSessionDays        int      `json:"admin_session_days"`
	PlayedThresholdPct      float64  `json:"played_threshold_pct"`
	ResumeMinPct            float64  `json:"resume_min_pct"`
	ResumeMinRemMinutes     float64  `json:"resume_min_rem_minutes"`
	TrustedProxies          []string `json:"trusted_proxies,omitempty"`
	AllowedLANHosts         []string `json:"allowed_lan_hosts,omitempty"`
	LogLevel                string   `json:"log_level"`
	TelemetryRetention      int      `json:"telemetry_retention_days"`
	EnableTranscoding            bool     `json:"enable_transcoding"`
	EnableAdaptiveTranscoding    bool     `json:"enable_adaptive_transcoding"`
	EnableExperimentalHWBackends bool     `json:"enable_experimental_hw_backends"`
	TranscodeBackend             string   `json:"transcode_backend"`
	TranscodeDevice         string   `json:"transcode_device,omitempty"`
	TranscodeFormat         string   `json:"transcode_format"`
	TranscodePreset         string   `json:"transcode_preset"`
	TranscodeMaxConcurrent  int      `json:"transcode_max_concurrent"`
	TranscodeThrottleSecs   int      `json:"transcode_throttle_secs"`
	TranscodeMinFreeMB      int64    `json:"transcode_min_free_mb"`
	EnablePreviewThumbnails bool     `json:"enable_preview_thumbnails"`
	EnableQuickConnect      bool     `json:"enable_quick_connect"`
}

type ExportLibrary struct {
	Name             string   `json:"name"`
	Type             string   `json:"type"`
	Paths            []string `json:"paths"`
	ScanIntervalMins int      `json:"scan_interval_mins,omitempty"`
}

type ExportWatchDir struct {
	Name              string `json:"name"`
	SourcePath        string `json:"source_path"`
	TargetLibraryName string `json:"target_library_name"`
	TargetRootPath    string `json:"target_root_path"`
	Mode              string `json:"mode"`
	NamingTemplate    string `json:"naming_template,omitempty"`
	MinSizeMB         int64  `json:"min_size_mb"`
	StableSeconds     int    `json:"stable_seconds"`
	AutoExecute       bool   `json:"auto_execute"`
	Enabled           bool   `json:"enabled"`
}

type ExportStrmTask struct {
	Name              string `json:"name"`
	PluginID          string `json:"plugin_id"`
	RemotePath        string `json:"remote_path"`
	TargetLibraryName string `json:"target_library_name"`
	TargetDir         string `json:"target_dir"`
	CronExpr          string `json:"cron_expr,omitempty"`
	Enabled           bool   `json:"enabled"`
}

type ExportPlugin struct {
	ID              string            `json:"id"`
	Name            string            `json:"name"`
	Version         string            `json:"version"`
	ContractVersion string            `json:"contract_version"`
	Enabled         bool              `json:"enabled"`
	AutoUpdate      bool              `json:"auto_update,omitempty"`
	SafeConfig      map[string]string `json:"safe_config,omitempty"`
}

type ExportLiveSource struct {
	Name                string `json:"name"`
	SourceType          string `json:"source_type"`
	URL                 string `json:"url,omitempty"`
	Content             string `json:"content,omitempty"`
	EPGURL              string `json:"epg_url,omitempty"`
	UserAgent           string `json:"user_agent,omitempty"`
	RefreshIntervalMins int    `json:"refresh_interval_mins"`
	ProxyMode           string `json:"proxy_mode"`
	Enabled             bool   `json:"enabled"`
}

type ExportQualityProfile struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	RulesJSON   string `json:"rules_json"`
	IsDefault   bool   `json:"is_default"`
}

type ExportVirtualMount struct {
	Name              string `json:"name"`
	PluginID          string `json:"plugin_id"`
	RemotePath        string `json:"remote_path"`
	TargetLibraryName string `json:"target_library_name,omitempty"`
	SyncMode          string `json:"sync_mode,omitempty"`
	LocalStrmDir      string `json:"local_strm_dir,omitempty"`
	SyncIntervalMins  int    `json:"sync_interval_mins,omitempty"`
	Enabled           bool   `json:"enabled"`
}

// ExportNotificationChannel carries non-sensitive notification metadata only;
// endpoints and signing secrets are NEVER exported (zero-trust).
type ExportNotificationChannel struct {
	Name                  string   `json:"name"`
	Kind                  string   `json:"kind"`
	Events                []string `json:"events,omitempty"`
	Enabled               bool     `json:"enabled"`
	RequiresSecretReentry bool     `json:"requires_secret_reentry"`
}

// ExportIMBot carries non-sensitive bot metadata only;
// encrypted credentials (BotToken/AppSecret/AESKey) are NEVER exported (zero-trust).
type ExportIMBot struct {
	Name                  string `json:"name"`
	Platform              string `json:"platform"`
	Transport             string `json:"transport"`
	SettingsJSON          string `json:"settings_json,omitempty"`
	Enabled               bool   `json:"enabled"`
	RequiresSecretReentry bool   `json:"requires_secret_reentry"`
}

// CredentialPrompt instructs an administrator which redacted credentials must be re-entered after import.
type CredentialPrompt struct {
	Key      string `json:"key"`      // e.g. "system:tmdb_api_key", "plugin:<id>:<field>", or "notification:<kind>:<name>"
	Scope    string `json:"scope"`    // "system", "plugin", or "notification"
	TargetID string `json:"target_id"`
	FieldKey string `json:"field_key"`
	Label    string `json:"label"`
	Required bool   `json:"required"`
	Reason   string `json:"reason"`
}

// ConfigBundle is the portable configuration migration package (v2.0 with v1.0 import compatibility).
// Sensitive credentials (TMDB API key, Douban cookie, plugin secret fields, notification endpoints/secrets)
// are redacted/omitted on export and tracked in PendingCredentials for refill/re-entry on import.
type ConfigBundle struct {
	Schema               string                      `json:"schema"`
	SchemaVersion        string                      `json:"schema_version"`
	AppName              string                      `json:"app_name"`
	AppVersion           string                      `json:"app_version"`
	ExportedAtUTC        string                      `json:"exported_at_utc"`
	ChecksumSHA256       string                      `json:"checksum_sha256"`
	Settings             ExportSettings              `json:"settings"`
	Libraries            []ExportLibrary             `json:"libraries"`
	WatchDirs            []ExportWatchDir            `json:"watch_dirs"`
	StrmTasks            []ExportStrmTask            `json:"strm_tasks,omitempty"`
	Plugins              []ExportPlugin              `json:"plugins"`
	LiveSources          []ExportLiveSource          `json:"live_sources,omitempty"`
	QualityProfiles      []ExportQualityProfile      `json:"quality_profiles,omitempty"`
	VirtualMounts        []ExportVirtualMount        `json:"virtual_mounts,omitempty"`
	NotificationChannels []ExportNotificationChannel `json:"notification_channels,omitempty"`
	IMBots               []ExportIMBot               `json:"im_bots,omitempty"`
	PendingCredentials   []CredentialPrompt          `json:"pending_credentials"`
}

type PreflightReport struct {
	Valid                     bool               `json:"valid"`
	SchemaVersion             string             `json:"schema_version"`
	Errors                    []string           `json:"errors"`
	Warnings                  []string           `json:"warnings"`
	LibrariesCount            int                `json:"libraries_count"`
	WatchDirsCount            int                `json:"watch_dirs_count"`
	StrmTasksCount            int                `json:"strm_tasks_count"`
	PluginsCount              int                `json:"plugins_count"`
	LiveSourcesCount          int                `json:"live_sources_count"`
	QualityProfilesCount      int                `json:"quality_profiles_count"`
	VirtualMountsCount        int                `json:"virtual_mounts_count"`
	NotificationChannelsCount int                `json:"notification_channels_count"`
	IMBotsCount               int                `json:"im_bots_count"`
	RequiredCredentials       []CredentialPrompt `json:"required_credentials"`
}

type ImportOptions struct {
	ValidateDirs   bool              `json:"validate_dirs"`
	Refills        map[string]string `json:"refills,omitempty"`
	ArchiveSHA256  string            `json:"archive_sha256,omitempty"`
}

type ImportReport struct {
	Applied                bool               `json:"applied"`
	Preflight              PreflightReport    `json:"preflight"`
	LibrariesApplied       int                `json:"libraries_applied"`
	WatchDirsApplied       int                `json:"watch_dirs_applied"`
	StrmTasksApplied       int                `json:"strm_tasks_applied"`
	LiveSourcesApplied     int                `json:"live_sources_applied"`
	QualityProfilesApplied int                `json:"quality_profiles_applied"`
	VirtualMountsApplied   int                `json:"virtual_mounts_applied"`
	PluginsConfigured      int                `json:"plugins_configured"`
	RemainingPrompts       []CredentialPrompt `json:"remaining_prompts"`
	RefilledCount          int                `json:"refilled_count"`
}

type Service struct {
	db      *sql.DB
	cfg     *config.Manager
	plugins *pluginmgr.Manager
	events  *telemetry.EventStore
}

func NewService(db *sql.DB, cfg *config.Manager, plugins *pluginmgr.Manager, events *telemetry.EventStore) *Service {
	return &Service{db: db, cfg: cfg, plugins: plugins, events: events}
}

// Export generates a portable configuration bundle with SHA-256 checksum.
// Sensitive credentials are redacted and listed in PendingCredentials so backups never leak plaintext secrets.
func (s *Service) Export(ctx context.Context) (*ConfigBundle, error) {
	c := s.cfg.Get()
	updateCheckHours := c.PluginUpdateCheckIntervalHours
	b := &ConfigBundle{
		Schema:        BundleSchemaName,
		SchemaVersion: BundleSchemaVersion,
		AppName:       config.AppName,
		AppVersion:    config.AppVersion,
		ExportedAtUTC: time.Now().UTC().Format(time.RFC3339),
		Settings: ExportSettings{
			ServerName:              c.ServerName,
			Language:                c.Language,
			MediaDirs:               append([]string(nil), c.MediaDirs...),
			ScrapePrimaryProvider:   c.ScrapePrimaryProvider,
			ScrapeFallbackEnabled:   c.ScrapeFallbackEnabled,
			ScrapeProxyURL:          c.ScrapeProxyURL,
			EnableTMDB:              c.EnableTMDB,
			TMDBBaseURL:             c.TMDBBaseURL,
			TMDBImageBaseURL:        c.TMDBImageBaseURL,
			EnableDouban:            c.EnableDouban,
			DoubanBaseURL:           c.DoubanBaseURL,
			MetadataLanguages:       append([]string(nil), c.MetadataLanguages...),
			MinFreeSpaceMB:          c.MinFreeSpaceMB,
			LocalTransferIntakeMode: c.LocalTransferIntakeMode,
			DefaultTransferPluginID: c.DefaultTransferPluginID,
			WatchStableSeconds:      c.WatchStableSeconds,
			WatchMinSizeMB:          c.WatchMinSizeMB,
			DirectLinkMaxTTLSec:     c.DirectLinkMaxTTLSec,
			PluginTimeoutSec:        c.PluginTimeoutSec,
			PluginMaxMemoryMB:       c.PluginMaxMemoryMB,
			PluginRegistryURL:              c.PluginRegistryURL,
			PluginMirrorPrefix:             c.PluginMirrorPrefix,
			PluginUpdateCheckIntervalHours: &updateCheckHours,
			LoginMaxFailures:        c.LoginMaxFailures,
			LoginLockMinutes:        c.LoginLockMinutes,
			AdminSessionDays:        c.AdminSessionDays,
			PlayedThresholdPct:      c.PlayedThresholdPct,
			ResumeMinPct:            c.ResumeMinPct,
			ResumeMinRemMinutes:     c.ResumeMinRemMinutes,
			TrustedProxies:          append([]string(nil), c.TrustedProxies...),
			AllowedLANHosts:         append([]string(nil), c.AllowedLANHosts...),
			LogLevel:                c.LogLevel,
			TelemetryRetention:           c.TelemetryRetention,
			EnableTranscoding:            c.EnableTranscoding,
			EnableAdaptiveTranscoding:    c.EnableAdaptiveTranscoding,
			EnableExperimentalHWBackends: c.EnableExperimentalHWBackends,
			TranscodeBackend:             c.TranscodeBackend,
			TranscodeDevice:         c.TranscodeDevice,
			TranscodeFormat:         c.TranscodeFormat,
			TranscodePreset:         c.TranscodePreset,
			TranscodeMaxConcurrent:  c.TranscodeMaxConcurrent,
			TranscodeThrottleSecs:   c.TranscodeThrottleSecs,
			TranscodeMinFreeMB:      c.TranscodeMinFreeMB,
			EnablePreviewThumbnails: c.EnablePreviewThumbnails,
			EnableQuickConnect:      c.EnableQuickConnect,
		},
		Libraries:          []ExportLibrary{},
		WatchDirs:          []ExportWatchDir{},
		StrmTasks:          []ExportStrmTask{},
		Plugins:            []ExportPlugin{},
		PendingCredentials: []CredentialPrompt{},
	}
	if strings.TrimSpace(c.TMDBAPIKey) != "" {
		b.PendingCredentials = append(b.PendingCredentials, CredentialPrompt{
			Key:      "system:tmdb_api_key",
			Scope:    "system",
			TargetID: "system",
			FieldKey: "tmdb_api_key",
			Label:    "TMDB API Key",
			Required: c.EnableTMDB,
			Reason:   "敏感凭据已在导出时脱敏，导入后请重新填写",
		})
	}
	if strings.TrimSpace(c.DoubanCookie) != "" {
		b.PendingCredentials = append(b.PendingCredentials, CredentialPrompt{
			Key:      "system:douban_cookie",
			Scope:    "system",
			TargetID: "system",
			FieldKey: "douban_cookie",
			Label:    "豆瓣 Cookie",
			Required: false,
			Reason:   "敏感凭据已在导出时脱敏，导入后请重新填写",
		})
	}

	libNameByID := make(map[string]string)
	lRows, err := s.db.QueryContext(ctx, `SELECT id, name, type, paths_json, COALESCE(scan_interval_mins, 0) FROM libraries ORDER BY created_at ASC`)
	if err != nil {
		return nil, err
	}
	for lRows.Next() {
		var id, name, typ, pRaw string
		var scanIntervalMins int
		if lRows.Scan(&id, &name, &typ, &pRaw, &scanIntervalMins) == nil {
			var paths []string
			_ = json.Unmarshal([]byte(pRaw), &paths)
			libNameByID[id] = name
			b.Libraries = append(b.Libraries, ExportLibrary{
				Name:             name,
				Type:             typ,
				Paths:            paths,
				ScanIntervalMins: scanIntervalMins,
			})
		}
	}
	_ = lRows.Close()

	wRows, err := s.db.QueryContext(ctx, `
		SELECT name, source_path, target_library_id, target_root_path, mode, naming_template, min_size_mb, stable_seconds, auto_execute, enabled
		FROM watch_dirs ORDER BY created_at ASC
	`)
	if err == nil {
		for wRows.Next() {
			var w ExportWatchDir
			var lid string
			var autoEx, en int
			if wRows.Scan(&w.Name, &w.SourcePath, &lid, &w.TargetRootPath, &w.Mode, &w.NamingTemplate, &w.MinSizeMB, &w.StableSeconds, &autoEx, &en) == nil {
				w.TargetLibraryName = libNameByID[lid]
				w.AutoExecute = autoEx != 0
				w.Enabled = en != 0
				b.WatchDirs = append(b.WatchDirs, w)
			}
		}
		_ = wRows.Close()
	}

	// Legacy strm_tasks export removed; cloud sync is unified on virtual_mounts.

	if s.plugins != nil {
		plist, pErr := s.plugins.ListPlugins(ctx)
		if pErr == nil {
			for _, p := range plist {
				fullCfg, _ := s.plugins.GetDecryptedConfig(ctx, p.ID)
				typeByKey := make(map[string]string, len(p.ConfigSchema))
				labelByKey := make(map[string]string, len(p.ConfigSchema))
				reqByKey := make(map[string]bool, len(p.ConfigSchema))
				for _, f := range p.ConfigSchema {
					typeByKey[f.Key] = f.Type
					labelByKey[f.Key] = f.Label
					reqByKey[f.Key] = f.Required
				}
				exportCfg := make(map[string]string, len(fullCfg))
				for k, v := range fullCfg {
					if isSensitivePluginField(k, typeByKey[k]) {
						if strings.TrimSpace(v) != "" {
							lbl := labelByKey[k]
							if lbl == "" {
								lbl = k
							}
							b.PendingCredentials = append(b.PendingCredentials, CredentialPrompt{
								Key:      "plugin:" + p.ID + ":" + k,
								Scope:    "plugin",
								TargetID: p.ID,
								FieldKey: k,
								Label:    p.Name + " / " + lbl,
								Required: reqByKey[k],
								Reason:   "插件敏感凭据已在导出时脱敏，导入后请重新填写",
							})
						}
						continue
					}
					exportCfg[k] = v
				}
				b.Plugins = append(b.Plugins, ExportPlugin{
					ID:              p.ID,
					Name:            p.Name,
					Version:         p.Version,
					ContractVersion: p.ContractVersion,
					Enabled:         p.Enabled,
					AutoUpdate:      p.AutoUpdate,
					SafeConfig:      exportCfg,
				})
			}
		}
	}

	lsRows, lsErr := s.db.QueryContext(ctx, `
		SELECT name, source_type, url, content, epg_url, user_agent, refresh_interval_mins, proxy_mode, enabled
		FROM live_sources ORDER BY created_at ASC
	`)
	if lsErr == nil {
		for lsRows.Next() {
			var ls ExportLiveSource
			var en int
			if lsRows.Scan(&ls.Name, &ls.SourceType, &ls.URL, &ls.Content, &ls.EPGURL, &ls.UserAgent, &ls.RefreshIntervalMins, &ls.ProxyMode, &en) == nil {
				ls.Enabled = en != 0
				b.LiveSources = append(b.LiveSources, ls)
			}
		}
		_ = lsRows.Close()
	}

	qpRows, qpErr := s.db.QueryContext(ctx, `
		SELECT id, name, description, rules_json, is_default
		FROM quality_profiles ORDER BY is_default DESC, created_at ASC
	`)
	if qpErr == nil {
		for qpRows.Next() {
			var qp ExportQualityProfile
			var isDef int
			if qpRows.Scan(&qp.ID, &qp.Name, &qp.Description, &qp.RulesJSON, &isDef) == nil {
				qp.IsDefault = isDef != 0
				b.QualityProfiles = append(b.QualityProfiles, qp)
			}
		}
		_ = qpRows.Close()
	}

	vmRows, vmErr := s.db.QueryContext(ctx, `
		SELECT name, plugin_id, remote_path, COALESCE(target_library_id, ''),
		       COALESCE(sync_mode, 'virtual'), COALESCE(local_strm_dir, ''), COALESCE(sync_interval_mins, 0), enabled
		FROM virtual_mounts ORDER BY created_at ASC
	`)
	if vmErr == nil {
		for vmRows.Next() {
			var vm ExportVirtualMount
			var lid string
			var en int
			if vmRows.Scan(&vm.Name, &vm.PluginID, &vm.RemotePath, &lid, &vm.SyncMode, &vm.LocalStrmDir, &vm.SyncIntervalMins, &en) == nil {
				vm.TargetLibraryName = libNameByID[lid]
				vm.Enabled = en != 0
				b.VirtualMounts = append(b.VirtualMounts, vm)
			}
		}
		_ = vmRows.Close()
	}

	// Zero-trust export: never query or serialize notification endpoint_enc / secret_enc.
	ncRows, ncErr := s.db.QueryContext(ctx, `
		SELECT name, kind, events_json, enabled
		FROM notification_channels ORDER BY created_at ASC
	`)
	if ncErr == nil {
		for ncRows.Next() {
			var nc ExportNotificationChannel
			var evRaw string
			var en int
			if ncRows.Scan(&nc.Name, &nc.Kind, &evRaw, &en) == nil {
				_ = json.Unmarshal([]byte(evRaw), &nc.Events)
				nc.Enabled = en != 0
				nc.RequiresSecretReentry = true
				b.NotificationChannels = append(b.NotificationChannels, nc)
				b.PendingCredentials = append(b.PendingCredentials, CredentialPrompt{
					Key:      "notification:" + nc.Kind + ":" + nc.Name,
					Scope:    "notification",
					TargetID: nc.Name,
					FieldKey: "endpoint",
					Label:    fmt.Sprintf("通知渠道 %s (%s)", nc.Name, nc.Kind),
					Required: false,
					Reason:   "通知渠道推送地址与密钥未随配置包导出，导入后请在运维台重新填写",
				})
			}
		}
		_ = ncRows.Close()
	}

	// Zero-trust export: never query or serialize im_bots.credentials_enc.
	botRows, botErr := s.db.QueryContext(ctx, `
		SELECT name, platform, transport, settings_json, enabled
		FROM im_bots ORDER BY created_at ASC
	`)
	if botErr == nil {
		for botRows.Next() {
			var bm ExportIMBot
			var en int
			if botRows.Scan(&bm.Name, &bm.Platform, &bm.Transport, &bm.SettingsJSON, &en) == nil {
				bm.Enabled = en != 0
				bm.RequiresSecretReentry = true
				b.IMBots = append(b.IMBots, bm)
				b.PendingCredentials = append(b.PendingCredentials, CredentialPrompt{
					Key:      "im_bot:" + bm.Platform + ":" + bm.Name,
					Scope:    "im_bot",
					TargetID: bm.Name,
					FieldKey: "credentials",
					Label:    fmt.Sprintf("消息机器人 %s (%s)", bm.Name, bm.Platform),
					Required: false,
					Reason:   "消息机器人凭据未随配置包导出，导入后请在运维台重新填写",
				})
			}
		}
		_ = botRows.Close()
	}

	sum, err := computeBundleChecksum(*b)
	if err != nil {
		return nil, err
	}
	b.ChecksumSHA256 = sum
	return b, nil
}

// Preflight verifies schema version, SHA-256 checksum, path validity, and target directory accessibility.
func (s *Service) Preflight(ctx context.Context, bundle ConfigBundle, validateDirs bool) PreflightReport {
	rep := PreflightReport{
		Valid:                     true,
		SchemaVersion:             bundle.SchemaVersion,
		Errors:                    []string{},
		Warnings:                  []string{},
		LibrariesCount:            len(bundle.Libraries),
		WatchDirsCount:            len(bundle.WatchDirs),
		StrmTasksCount:            len(bundle.StrmTasks),
		PluginsCount:              len(bundle.Plugins),
		LiveSourcesCount:          len(bundle.LiveSources),
		QualityProfilesCount:      len(bundle.QualityProfiles),
		VirtualMountsCount:        len(bundle.VirtualMounts),
		NotificationChannelsCount: len(bundle.NotificationChannels),
		IMBotsCount:               len(bundle.IMBots),
		RequiredCredentials:       append([]CredentialPrompt(nil), bundle.PendingCredentials...),
	}
	if rep.RequiredCredentials == nil {
		rep.RequiredCredentials = []CredentialPrompt{}
	}

	if bundle.Schema != BundleSchemaName {
		rep.Errors = append(rep.Errors, fmt.Sprintf("不支持的配置包 schema: %q", bundle.Schema))
	}
	if !isSupportedBundleVersion(bundle.SchemaVersion) {
		rep.Errors = append(rep.Errors, fmt.Sprintf("不兼容的配置包版本: %q（当前支持 %s / %s）", bundle.SchemaVersion, LegacySchemaVersion1_0, BundleSchemaVersion))
	}
	expectedSum, err := computeBundleChecksum(bundle)
	if err != nil || bundle.ChecksumSHA256 == "" || !strings.EqualFold(bundle.ChecksumSHA256, expectedSum) {
		rep.Errors = append(rep.Errors, "配置包完整性校验失败（checksum_sha256 不匹配）")
	}

	checkDir := func(role, p string) {
		clean := strings.TrimSpace(p)
		if clean == "" {
			rep.Errors = append(rep.Errors, fmt.Sprintf("%s 路径不能为空", role))
			return
		}
		if !filepath.IsAbs(clean) || strings.Contains(clean, "..") {
			rep.Errors = append(rep.Errors, fmt.Sprintf("%s 必须为无穿越绝对路径: %s", role, clean))
			return
		}
		if validateDirs {
			info, stErr := os.Stat(clean)
			if stErr != nil || !info.IsDir() {
				rep.Errors = append(rep.Errors, fmt.Sprintf("%s 目录不存在或不可访问: %s", role, clean))
			}
		}
	}

	for _, d := range bundle.Settings.MediaDirs {
		checkDir("绑定媒体目录", d)
	}
	for _, lib := range bundle.Libraries {
		if strings.TrimSpace(lib.Name) == "" {
			rep.Errors = append(rep.Errors, "媒体库名称不能为空")
		}
		switch library.LibraryType(lib.Type) {
		case library.TypeMovie, library.TypeSeries, library.TypeOther:
		default:
			rep.Errors = append(rep.Errors, fmt.Sprintf("无效媒体库类型 %q (%s)", lib.Type, lib.Name))
		}
		for _, p := range lib.Paths {
			checkDir("媒体库 "+lib.Name, p)
		}
	}

	for _, w := range bundle.WatchDirs {
		checkDir("监控源目录 "+w.Name, w.SourcePath)
		checkDir("整理目标目录 "+w.Name, w.TargetRootPath)
	}
	for _, st := range bundle.StrmTasks {
		if strings.TrimSpace(st.TargetDir) != "" {
			checkDir("strm 目标目录 "+st.Name, st.TargetDir)
		}
		rep.Warnings = append(rep.Warnings, fmt.Sprintf("历史 strm 任务 %s 将自动迁移为云端挂载（本地 STRM 模式）", st.Name))
	}

	if s.plugins != nil {
		for _, ep := range bundle.Plugins {
			if _, pErr := s.plugins.GetPlugin(ctx, ep.ID); pErr != nil {
				rep.Warnings = append(rep.Warnings, fmt.Sprintf("目标实例尚未安装插件 %s (%s)，需另行安装并重填凭据", ep.Name, ep.ID))
			}
		}
	}

	for _, qp := range bundle.QualityProfiles {
		var rules kernel.QualityRules
		if strings.TrimSpace(qp.RulesJSON) != "" {
			if uErr := json.Unmarshal([]byte(qp.RulesJSON), &rules); uErr != nil {
				rep.Errors = append(rep.Errors, fmt.Sprintf("画质策略 %s 规则 JSON 无效: %v", qp.Name, uErr))
				continue
			}
		}
		if vErr := kernel.ValidateQualityProfile(kernel.QualityProfile{
			ID:          qp.ID,
			Name:        qp.Name,
			Description: qp.Description,
			Rules:       rules,
			IsDefault:   qp.IsDefault,
		}); vErr != nil {
			rep.Errors = append(rep.Errors, fmt.Sprintf("画质策略 %s 校验失败: %v", qp.Name, vErr))
		}
	}

	for _, vm := range bundle.VirtualMounts {
		if strings.TrimSpace(vm.Name) == "" || strings.TrimSpace(vm.PluginID) == "" {
			rep.Errors = append(rep.Errors, fmt.Sprintf("虚拟挂载 %q 缺少名称或 plugin_id", vm.Name))
		}
		if strings.Contains(vm.RemotePath, "..") {
			rep.Errors = append(rep.Errors, fmt.Sprintf("虚拟挂载 %s 远程路径包含非法穿越: %s", vm.Name, vm.RemotePath))
		}
		if s.plugins != nil && strings.TrimSpace(vm.PluginID) != "" {
			if _, pErr := s.plugins.GetPlugin(ctx, vm.PluginID); pErr != nil {
				rep.Warnings = append(rep.Warnings, fmt.Sprintf("虚拟挂载 %s 依赖插件 %s 尚未安装", vm.Name, vm.PluginID))
			}
		}
	}

	for _, nc := range bundle.NotificationChannels {
		rep.Warnings = append(rep.Warnings, fmt.Sprintf("通知渠道 %s (%s) 需在导入后重新配置推送地址与密钥（导出包不包含任何明文/密文凭据）", nc.Name, nc.Kind))
	}
	for _, bm := range bundle.IMBots {
		rep.Warnings = append(rep.Warnings, fmt.Sprintf("消息机器人 %s (%s) 需在导入后重新配置凭据（导出包不包含任何明文/密文凭据）", bm.Name, bm.Platform))
	}

	if len(rep.Errors) > 0 {
		rep.Valid = false
	}
	return rep
}

// Import validates preflight checks strictly BEFORE modifying any config or DB rows so failure never corrupts current config.
func (s *Service) Import(ctx context.Context, bundle ConfigBundle, opts ImportOptions) (*ImportReport, error) {
	pre := s.Preflight(ctx, bundle, opts.ValidateDirs)
	rep := &ImportReport{
		Preflight:        pre,
		RemainingPrompts: []CredentialPrompt{},
	}
	if !pre.Valid {
		return rep, fmt.Errorf("配置包预检未通过: %s", strings.Join(pre.Errors, "; "))
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return rep, err
	}
	defer func() {
		if tx != nil {
			_ = tx.Rollback()
		}
	}()

	libIDByName := make(map[string]string)
	rows, _ := tx.QueryContext(ctx, `SELECT id, name FROM libraries`)
	if rows != nil {
		for rows.Next() {
			var id, name string
			if rows.Scan(&id, &name) == nil {
				libIDByName[name] = id
			}
		}
		_ = rows.Close()
	}

	for _, l := range bundle.Libraries {
		lid := libIDByName[l.Name]
		if lid == "" {
			lid = crypto.StableGUID("lib", l.Name)
		}
		pJSON, _ := json.Marshal(l.Paths)
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO libraries(id, name, type, paths_json, scan_status, scan_interval_mins, created_at, updated_at)
			VALUES(?, ?, ?, ?, 'idle', ?, ?, ?)
			ON CONFLICT(id) DO UPDATE SET
				type = excluded.type,
				paths_json = excluded.paths_json,
				scan_interval_mins = excluded.scan_interval_mins,
				updated_at = excluded.updated_at
		`, lid, l.Name, l.Type, string(pJSON), l.ScanIntervalMins, now, now); err != nil {
			return rep, fmt.Errorf("导入媒体库 %s 失败: %w", l.Name, err)
		}
		libIDByName[l.Name] = lid
		rep.LibrariesApplied++
	}

	for _, w := range bundle.WatchDirs {
		targetLibID := ""
		if strings.TrimSpace(w.TargetLibraryName) != "" {
			targetLibID = libIDByName[w.TargetLibraryName]
			if targetLibID == "" {
				return rep, fmt.Errorf("监控目录 %s 关联的目标媒体库 %q 不存在", w.Name, w.TargetLibraryName)
			}
		}
		wid := crypto.StableGUID("watch", w.SourcePath)
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO watch_dirs(id, name, source_path, target_library_id, target_root_path, mode, naming_template, min_size_mb, stable_seconds, auto_execute, enabled, status, created_at, updated_at)
			VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'active', ?, ?)
			ON CONFLICT(source_path) DO UPDATE SET
				name = excluded.name,
				target_library_id = excluded.target_library_id,
				target_root_path = excluded.target_root_path,
				mode = excluded.mode,
				naming_template = excluded.naming_template,
				min_size_mb = excluded.min_size_mb,
				stable_seconds = excluded.stable_seconds,
				auto_execute = excluded.auto_execute,
				enabled = excluded.enabled,
				updated_at = excluded.updated_at
		`, wid, w.Name, w.SourcePath, targetLibID, w.TargetRootPath, w.Mode, w.NamingTemplate, w.MinSizeMB, w.StableSeconds, boolInt(w.AutoExecute), boolInt(w.Enabled), now, now); err != nil {
			return rep, fmt.Errorf("导入监控目录 %s 失败: %w", w.Name, err)
		}
		rep.WatchDirsApplied++
	}

	for _, st := range bundle.StrmTasks {
		var targetLibArg any
		libSeg := "unassigned"
		if strings.TrimSpace(st.TargetLibraryName) != "" {
			targetLibID := libIDByName[st.TargetLibraryName]
			if targetLibID == "" {
				return rep, fmt.Errorf("strm 任务 %s 关联的媒体库 %q 不存在", st.Name, st.TargetLibraryName)
			}
			targetLibArg = targetLibID
			libSeg = targetLibID
		}
		remotePath := strings.TrimSpace(st.RemotePath)
		if remotePath == "" {
			remotePath = "/"
		}
		vmID := crypto.StableGUID("vmount", strings.TrimSpace(st.PluginID)+":"+remotePath)
		localStrmDir := strings.TrimSpace(st.TargetDir)
		if localStrmDir == "" && s.cfg != nil {
			localStrmDir = filepath.Join(s.cfg.StrmDir(), libSeg, vmID)
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO virtual_mounts(
				id, name, plugin_id, remote_path, target_library_id, enabled,
				sync_mode, local_strm_dir, sync_interval_mins,
				sync_cursor, last_status, last_error, mounted_count, created_at, updated_at
			)
			VALUES(?, ?, ?, ?, ?, ?, 'strm', ?, 0, '', 'idle', '', 0, ?, ?)
			ON CONFLICT(plugin_id, remote_path) DO UPDATE SET
				name = excluded.name,
				target_library_id = excluded.target_library_id,
				enabled = excluded.enabled,
				sync_mode = 'strm',
				local_strm_dir = excluded.local_strm_dir,
				sync_interval_mins = 0,
				updated_at = excluded.updated_at
		`, vmID, strings.TrimSpace(st.Name), strings.TrimSpace(st.PluginID), remotePath, targetLibArg, boolInt(st.Enabled), localStrmDir, now, now); err != nil {
			return rep, fmt.Errorf("迁移历史 strm 任务 %s 失败: %w", st.Name, err)
		}
		rep.StrmTasksApplied++
		rep.VirtualMountsApplied++
	}

	for _, ls := range bundle.LiveSources {
		lsID := crypto.StableGUID("livesrc", ls.Name+":"+ls.SourceType+":"+ls.URL)
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO live_sources(id, name, source_type, url, content, epg_url, user_agent, refresh_interval_mins, proxy_mode, enabled, channel_count, last_sync_at, last_status, last_error, created_at, updated_at)
			VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, '', 'idle', '', ?, ?)
			ON CONFLICT(id) DO UPDATE SET
				url = excluded.url,
				content = excluded.content,
				epg_url = excluded.epg_url,
				user_agent = excluded.user_agent,
				refresh_interval_mins = excluded.refresh_interval_mins,
				proxy_mode = excluded.proxy_mode,
				enabled = excluded.enabled,
				updated_at = excluded.updated_at
		`, lsID, ls.Name, ls.SourceType, ls.URL, ls.Content, ls.EPGURL, ls.UserAgent, ls.RefreshIntervalMins, ls.ProxyMode, boolInt(ls.Enabled), now, now); err != nil {
			return rep, fmt.Errorf("导入直播源 %s 失败: %w", ls.Name, err)
		}
		rep.LiveSourcesApplied++
	}

	hasDefaultProfile := false
	for _, qp := range bundle.QualityProfiles {
		if qp.IsDefault {
			hasDefaultProfile = true
			break
		}
	}
	if hasDefaultProfile {
		_, _ = tx.ExecContext(ctx, `UPDATE quality_profiles SET is_default = 0`)
	}
	for _, qp := range bundle.QualityProfiles {
		var rules kernel.QualityRules
		if strings.TrimSpace(qp.RulesJSON) != "" {
			if err := json.Unmarshal([]byte(qp.RulesJSON), &rules); err != nil {
				return rep, fmt.Errorf("解析画质策略 %s 规则失败: %w", qp.Name, err)
			}
		}
		rulesCanon, _ := json.Marshal(rules)
		qpID := strings.TrimSpace(qp.ID)
		qpName := strings.TrimSpace(qp.Name)
		if qpID == "" {
			qpID = crypto.StableGUID("qprof", qpName)
		}
		var existingQPID string
		if tx.QueryRowContext(ctx, `SELECT id FROM quality_profiles WHERE id = ? OR name = ? LIMIT 1`, qpID, qpName).Scan(&existingQPID) == nil && existingQPID != "" {
			qpID = existingQPID
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO quality_profiles(id, name, description, rules_json, is_default, created_at, updated_at)
			VALUES(?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(id) DO UPDATE SET
				name = excluded.name,
				description = excluded.description,
				rules_json = excluded.rules_json,
				is_default = excluded.is_default,
				updated_at = excluded.updated_at
		`, qpID, qpName, strings.TrimSpace(qp.Description), string(rulesCanon), boolInt(qp.IsDefault), now, now); err != nil {
			return rep, fmt.Errorf("导入画质策略 %s 失败: %w", qp.Name, err)
		}
		rep.QualityProfilesApplied++
	}

	for _, vm := range bundle.VirtualMounts {
		var targetLibArg any
		if strings.TrimSpace(vm.TargetLibraryName) != "" {
			lid := libIDByName[vm.TargetLibraryName]
			if lid == "" {
				return rep, fmt.Errorf("虚拟挂载 %s 关联的媒体库 %q 不存在", vm.Name, vm.TargetLibraryName)
			}
			targetLibArg = lid
		}
		remotePath := strings.TrimSpace(vm.RemotePath)
		if remotePath == "" {
			remotePath = "/"
		}
		syncMode := strings.ToLower(strings.TrimSpace(vm.SyncMode))
		if syncMode != "strm" && syncMode != "virtual" {
			syncMode = "virtual"
		}
		syncInterval := vm.SyncIntervalMins
		if syncInterval < 0 {
			syncInterval = 0
		}
		vmID := crypto.StableGUID("vmount", strings.TrimSpace(vm.PluginID)+":"+remotePath)
		localStrmDir := strings.TrimSpace(vm.LocalStrmDir)
		if syncMode == "strm" && localStrmDir == "" && s.cfg != nil {
			libSeg := "unassigned"
			if lid, ok := targetLibArg.(string); ok && lid != "" {
				libSeg = lid
			}
			localStrmDir = filepath.Join(s.cfg.StrmDir(), libSeg, vmID)
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO virtual_mounts(
				id, name, plugin_id, remote_path, target_library_id, enabled,
				sync_mode, local_strm_dir, sync_interval_mins,
				sync_cursor, last_status, last_error, mounted_count, created_at, updated_at
			)
			VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, '', 'idle', '', 0, ?, ?)
			ON CONFLICT(plugin_id, remote_path) DO UPDATE SET
				name = excluded.name,
				target_library_id = excluded.target_library_id,
				enabled = excluded.enabled,
				sync_mode = excluded.sync_mode,
				local_strm_dir = excluded.local_strm_dir,
				sync_interval_mins = excluded.sync_interval_mins,
				updated_at = excluded.updated_at
		`, vmID, strings.TrimSpace(vm.Name), strings.TrimSpace(vm.PluginID), remotePath, targetLibArg, boolInt(vm.Enabled),
			syncMode, localStrmDir, syncInterval, now, now); err != nil {
			return rep, fmt.Errorf("导入虚拟挂载 %s 失败: %w", vm.Name, err)
		}
		rep.VirtualMountsApplied++
	}

	if err := tx.Commit(); err != nil {
		return rep, err
	}
	tx = nil

	// Apply safe runtime settings + optional TMDB API key refill (preserve existing secrets if refill omitted).
	if err := s.cfg.Update(func(c *config.Config) error {
		es := bundle.Settings
		if strings.TrimSpace(es.ServerName) != "" {
			c.ServerName = strings.TrimSpace(es.ServerName)
		}
		if es.Language != "" {
			c.Language = es.Language
		}
		if len(es.MediaDirs) > 0 {
			c.MediaDirs = append([]string(nil), es.MediaDirs...)
		}
		if len(es.MetadataLanguages) > 0 {
			c.MetadataLanguages = append([]string(nil), es.MetadataLanguages...)
		}
		if es.ScrapePrimaryProvider != "" {
			c.ScrapePrimaryProvider = es.ScrapePrimaryProvider
			c.ScrapeFallbackEnabled = es.ScrapeFallbackEnabled
			c.ScrapeProxyURL = strings.TrimSpace(es.ScrapeProxyURL)
			c.EnableTMDB = es.EnableTMDB
			c.TMDBBaseURL = es.TMDBBaseURL
			c.TMDBImageBaseURL = es.TMDBImageBaseURL
			c.EnableDouban = es.EnableDouban
			c.DoubanBaseURL = es.DoubanBaseURL
		} else if strings.TrimSpace(es.ScrapeProxyURL) != "" {
			c.ScrapeProxyURL = strings.TrimSpace(es.ScrapeProxyURL)
		}
		if strings.TrimSpace(es.TMDBAPIKey) != "" {
			c.TMDBAPIKey = strings.TrimSpace(es.TMDBAPIKey)
		}
		if strings.TrimSpace(es.DoubanCookie) != "" {
			c.DoubanCookie = strings.TrimSpace(es.DoubanCookie)
		}
		if es.MinFreeSpaceMB > 0 {
			c.MinFreeSpaceMB = es.MinFreeSpaceMB
		}
		if es.WatchStableSeconds > 0 {
			c.WatchStableSeconds = es.WatchStableSeconds
		}
		if es.WatchMinSizeMB >= 0 {
			c.WatchMinSizeMB = es.WatchMinSizeMB
		}
		if mode, ok := config.NormalizeLocalTransferIntakeMode(es.LocalTransferIntakeMode); ok {
			c.LocalTransferIntakeMode = mode
		}
		c.DefaultTransferPluginID = strings.TrimSpace(es.DefaultTransferPluginID)
		if es.DirectLinkMaxTTLSec > 0 {
			c.DirectLinkMaxTTLSec = es.DirectLinkMaxTTLSec
		}
		if es.PluginTimeoutSec > 0 {
			c.PluginTimeoutSec = es.PluginTimeoutSec
		}
		if es.PluginMaxMemoryMB == 0 || (es.PluginMaxMemoryMB >= 64 && es.PluginMaxMemoryMB <= 2048) {
			c.PluginMaxMemoryMB = es.PluginMaxMemoryMB
		}
		if strings.TrimSpace(es.PluginRegistryURL) != "" {
			c.PluginRegistryURL = strings.TrimSpace(es.PluginRegistryURL)
		}
		if strings.TrimSpace(es.PluginMirrorPrefix) != "" {
			c.PluginMirrorPrefix = strings.TrimSpace(es.PluginMirrorPrefix)
		}
		if es.PluginUpdateCheckIntervalHours != nil && *es.PluginUpdateCheckIntervalHours >= 0 && *es.PluginUpdateCheckIntervalHours <= 168 {
			c.PluginUpdateCheckIntervalHours = *es.PluginUpdateCheckIntervalHours
		}
		if es.LoginMaxFailures > 0 {
			c.LoginMaxFailures = es.LoginMaxFailures
		}
		if es.LoginLockMinutes > 0 {
			c.LoginLockMinutes = es.LoginLockMinutes
		}
		if es.AdminSessionDays > 0 {
			c.AdminSessionDays = es.AdminSessionDays
		}
		if es.PlayedThresholdPct > 0 {
			c.PlayedThresholdPct = es.PlayedThresholdPct
		}
		if es.ResumeMinPct >= 0 {
			c.ResumeMinPct = es.ResumeMinPct
		}
		if es.ResumeMinRemMinutes >= 0 {
			c.ResumeMinRemMinutes = es.ResumeMinRemMinutes
		}
		c.TrustedProxies = append([]string(nil), es.TrustedProxies...)
		c.AllowedLANHosts = append([]string(nil), es.AllowedLANHosts...)
		if es.LogLevel != "" {
			c.LogLevel = es.LogLevel
		}
		if es.TelemetryRetention > 0 {
			c.TelemetryRetention = es.TelemetryRetention
		}
		c.EnableTranscoding = es.EnableTranscoding
		c.EnableAdaptiveTranscoding = es.EnableAdaptiveTranscoding
		c.EnableExperimentalHWBackends = es.EnableExperimentalHWBackends
		if es.TranscodeBackend != "" {
			c.TranscodeBackend = es.TranscodeBackend
		}
		c.TranscodeDevice = es.TranscodeDevice
		if es.TranscodeFormat != "" {
			c.TranscodeFormat = es.TranscodeFormat
		}
		if es.TranscodePreset != "" {
			c.TranscodePreset = es.TranscodePreset
		}
		if es.TranscodeMaxConcurrent > 0 {
			c.TranscodeMaxConcurrent = es.TranscodeMaxConcurrent
		}
		if es.TranscodeThrottleSecs > 0 {
			c.TranscodeThrottleSecs = es.TranscodeThrottleSecs
		}
		if es.TranscodeMinFreeMB > 0 {
			c.TranscodeMinFreeMB = es.TranscodeMinFreeMB
		}
		c.EnablePreviewThumbnails = es.EnablePreviewThumbnails
		c.EnableQuickConnect = es.EnableQuickConnect

		if v := strings.TrimSpace(opts.Refills["system:tmdb_api_key"]); v != "" {
			c.TMDBAPIKey = v
			rep.RefilledCount++
		}
		if v := strings.TrimSpace(opts.Refills["system:douban_cookie"]); v != "" {
			c.DoubanCookie = v
			rep.RefilledCount++
		}
		return nil
	}); err != nil {
		return rep, err
	}

	if s.plugins != nil {
		for _, ep := range bundle.Plugins {
			if _, pErr := s.plugins.GetPlugin(ctx, ep.ID); pErr != nil {
				continue
			}
			_ = s.plugins.SetAutoUpdate(ctx, ep.ID, ep.AutoUpdate)
			merged := make(map[string]string, len(ep.SafeConfig))
			for k, v := range ep.SafeConfig {
				merged[k] = v
			}
			prefix := "plugin:" + ep.ID + ":"
			for rk, rv := range opts.Refills {
				if strings.HasPrefix(rk, prefix) && strings.TrimSpace(rv) != "" {
					merged[strings.TrimPrefix(rk, prefix)] = strings.TrimSpace(rv)
					rep.RefilledCount++
				}
			}
			if len(merged) > 0 {
				_ = s.plugins.SetConfig(ctx, ep.ID, merged)
				rep.PluginsConfigured++
			}
		}
	}

	for _, pr := range bundle.PendingCredentials {
		if strings.TrimSpace(opts.Refills[pr.Key]) == "" {
			rep.RemainingPrompts = append(rep.RemainingPrompts, pr)
		}
	}
	rep.Applied = true

	if s.events != nil {
		s.events.RecordEvent(ctx, "config_imported", map[string]any{
			"libraries":         rep.LibrariesApplied,
			"watch_dirs":        rep.WatchDirsApplied,
			"strm_tasks":        rep.StrmTasksApplied,
			"quality_profiles":  rep.QualityProfilesApplied,
			"virtual_mounts":    rep.VirtualMountsApplied,
			"remaining_prompts": len(rep.RemainingPrompts),
		})
	}
	return rep, nil
}

func computeBundleChecksum(b ConfigBundle) (string, error) {
	b.ChecksumSHA256 = ""
	raw, err := json.Marshal(b)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func isSensitivePluginField(key, fieldType string) bool {
	if strings.EqualFold(strings.TrimSpace(fieldType), "secret") {
		return true
	}
	lk := strings.ToLower(strings.TrimSpace(key))
	return strings.Contains(lk, "secret") ||
		strings.Contains(lk, "token") ||
		strings.Contains(lk, "cookie") ||
		strings.Contains(lk, "password") ||
		strings.Contains(lk, "passwd") ||
		strings.Contains(lk, "api_key")
}

var ErrInvalidBundle = errors.New("invalid config bundle")
