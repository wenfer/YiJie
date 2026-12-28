package config

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"yijie/internal/crypto"
)

const (
	AppName     = "yijie"
	JellyfinVer = "12.4.0"
	DefaultPort = 8096

	LocalTransferIntakeHardlink      = "hardlink"
	LocalTransferIntakeReadonlyMount = "readonly_mount"
	LocalTransferIntakeCopy          = "copy"
	LocalTransferIntakeMove          = "move"

	DefaultPluginRegistryURL = "https://github.com/wenfer/YiJie-plugins/releases/latest/download/registry.json"
)

// NormalizeLocalTransferIntakeMode normalizes and validates local downloader intake mode.
func NormalizeLocalTransferIntakeMode(raw string) (string, bool) {
	v := strings.ToLower(strings.TrimSpace(raw))
	if v == "" {
		return LocalTransferIntakeHardlink, true
	}
	switch v {
	case LocalTransferIntakeHardlink, LocalTransferIntakeReadonlyMount, LocalTransferIntakeCopy, LocalTransferIntakeMove:
		return v, true
	default:
		return "", false
	}
}

// Build metadata injected at link time via -ldflags -X.
var (
	AppVersion = "dev"
	GitCommit  = "dev"
	BuildTime  = "unknown"
)

type Config struct {
	ServerID                       string          `json:"server_id"`
	ServerName                     string          `json:"server_name"`
	Language                       string          `json:"language"`
	SetupCompleted                 bool            `json:"setup_completed"`
	ListenAddr                     string          `json:"listen_addr"`
	EnableUDPDiscovery             bool            `json:"enable_udp_discovery"`
	EnableQuickConnect             bool            `json:"enable_quick_connect"`
	UDPPort                        int             `json:"udp_port"`
	MediaDirs                      []string        `json:"media_dirs,omitempty"`
	ScrapePrimaryProvider          string          `json:"scrape_primary_provider"`
	ScrapeFallbackEnabled          bool            `json:"scrape_fallback_enabled"`
	ScrapeProxyURL                 string          `json:"scrape_proxy_url,omitempty"`
	EnableTMDB                     bool            `json:"enable_tmdb"`
	TMDBAPIKey                     string          `json:"tmdb_api_key,omitempty"`
	TMDBBaseURL                    string          `json:"tmdb_base_url,omitempty"`
	TMDBImageBaseURL               string          `json:"tmdb_image_base_url,omitempty"`
	EnableDouban                   bool            `json:"enable_douban"`
	DoubanCookie                   string          `json:"douban_cookie,omitempty"`
	DoubanBaseURL                  string          `json:"douban_base_url,omitempty"`
	MetadataLanguages              []string        `json:"metadata_languages"`
	MinFreeSpaceMB                 int64           `json:"min_free_space_mb"`
	LocalTransferIntakeMode        string          `json:"local_transfer_intake_mode"`
	DefaultTransferPluginID        string          `json:"default_transfer_plugin_id,omitempty"`
	WatchStableSeconds             int             `json:"watch_stable_seconds"`
	WatchMinSizeMB                 int64           `json:"watch_min_size_mb"`
	OrganizePollIntervalSec        int             `json:"organize_poll_interval_sec"`
	BackupIntervalHours            int             `json:"backup_interval_hours"`
	BackupRetentionCount           int             `json:"backup_retention_count"`
	BackupTimeoutSec               int             `json:"backup_timeout_sec"`
	BackupExportDir                string          `json:"backup_export_dir,omitempty"`
	DirectLinkMaxTTLSec            int             `json:"direct_link_max_ttl_sec"`
	PluginTimeoutSec               int             `json:"plugin_timeout_sec"`
	PluginMaxMemoryMB              int             `json:"plugin_max_memory_mb,omitempty"`
	PluginRegistryURL              string          `json:"plugin_registry_url,omitempty"`
	PluginMirrorPrefix             string          `json:"plugin_mirror_prefix,omitempty"`
	PluginUpdateCheckIntervalHours int             `json:"plugin_update_check_interval_hours"`
	LoginMaxFailures               int             `json:"login_max_failures"`
	LoginLockMinutes               int             `json:"login_lock_minutes"`
	AdminSessionDays               int             `json:"admin_session_days"`
	PlayedThresholdPct             float64         `json:"played_threshold_pct"`
	ResumeMinPct                   float64         `json:"resume_min_pct"`
	ResumeMinRemMinutes            float64         `json:"resume_min_rem_minutes"`
	TrustedProxies                 []string        `json:"trusted_proxies,omitempty"`
	AllowedLANHosts                []string        `json:"allowed_lan_hosts,omitempty"`
	LogLevel                       string          `json:"log_level"`
	TelemetryRetention             int             `json:"telemetry_retention_days"`
	FFmpegPath                     string          `json:"ffmpeg_path,omitempty"`
	FFprobePath                    string          `json:"ffprobe_path,omitempty"`
	EnableTranscoding              bool            `json:"enable_transcoding"`
	EnableAdaptiveTranscoding      bool            `json:"enable_adaptive_transcoding"`
	EnableExperimentalHWBackends   bool            `json:"enable_experimental_hw_backends"`
	TranscodeBackend               string          `json:"transcode_backend"`
	TranscodeDevice                string          `json:"transcode_device,omitempty"`
	TranscodeHWProfile             json.RawMessage `json:"transcode_hw_profile,omitempty"`
	TranscodeFormat                string          `json:"transcode_format"`
	TranscodePreset                string          `json:"transcode_preset"`
	TranscodeMaxConcurrent         int             `json:"transcode_max_concurrent"`
	TranscodeThrottleSecs          int             `json:"transcode_throttle_secs"`
	TranscodeMinFreeMB             int64           `json:"transcode_min_free_mb"`
	EnablePreviewThumbnails        bool            `json:"enable_preview_thumbnails"`
}

func DefaultConfig() Config {
	return Config{
		ServerName:                     AppName,
		Language:                       "zh-CN",
		ListenAddr:                     fmt.Sprintf(":%d", DefaultPort),
		EnableUDPDiscovery:             true,
		EnableQuickConnect:             true,
		UDPPort:                        7359,
		MediaDirs:                      []string{},
		ScrapePrimaryProvider:          "tmdb",
		ScrapeFallbackEnabled:          true,
		EnableTMDB:                     true,
		EnableDouban:                   true,
		MetadataLanguages:              []string{"zh-CN", "en-US"},
		MinFreeSpaceMB:                 500,
		LocalTransferIntakeMode:        LocalTransferIntakeHardlink,
		WatchStableSeconds:             15,
		WatchMinSizeMB:                 50,
		OrganizePollIntervalSec:        30,
		BackupIntervalHours:            24,
		BackupRetentionCount:           7,
		BackupTimeoutSec:               600,
		DirectLinkMaxTTLSec:            3600,
		PluginTimeoutSec:               10,
		PluginUpdateCheckIntervalHours: 24,
		LoginMaxFailures:               5,
		LoginLockMinutes:               5,
		AdminSessionDays:               7,
		PlayedThresholdPct:             90,
		ResumeMinPct:                   5,
		ResumeMinRemMinutes:            5,
		TrustedProxies:                 []string{},
		AllowedLANHosts:                []string{},
		LogLevel:                       "info",
		TelemetryRetention:             30,
		FFmpegPath:                     "ffmpeg",
		FFprobePath:                    "ffprobe",
		EnableTranscoding:              false,
		EnableAdaptiveTranscoding:      true,
		TranscodeBackend:               "software",
		TranscodeFormat:                "ts",
		TranscodePreset:                "veryfast",
		TranscodeMaxConcurrent:         2,
		TranscodeThrottleSecs:          30,
		TranscodeMinFreeMB:             1024,
		EnablePreviewThumbnails:        true,
	}
}

func (c Config) clone() Config {
	out := c
	if c.MediaDirs != nil {
		out.MediaDirs = append([]string(nil), c.MediaDirs...)
	}
	if c.MetadataLanguages != nil {
		out.MetadataLanguages = append([]string(nil), c.MetadataLanguages...)
	}
	if c.TrustedProxies != nil {
		out.TrustedProxies = append([]string(nil), c.TrustedProxies...)
	}
	if c.AllowedLANHosts != nil {
		out.AllowedLANHosts = append([]string(nil), c.AllowedLANHosts...)
	}
	if len(c.TranscodeHWProfile) > 0 {
		out.TranscodeHWProfile = append(json.RawMessage(nil), c.TranscodeHWProfile...)
	}
	return out
}

type Manager struct {
	mu        sync.RWMutex
	configDir string
	dataDir   string
	masterKey []byte
	cfg       Config
}

func NewManager(configDir, dataDir string) (*Manager, error) {
	if configDir == "" {
		configDir = "./config"
	}
	if dataDir == "" {
		dataDir = "./data"
	}
	absCfg, err := filepath.Abs(configDir)
	if err != nil {
		return nil, err
	}
	absData, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, err
	}

	m := &Manager{
		configDir: absCfg,
		dataDir:   absData,
	}
	for _, dir := range []string{
		m.configDir,
		m.dataDir,
		m.LogsDir(),
		m.BackupsDir(),
		m.PluginsDir(),
		m.TranscodeDir(),
		m.ThumbnailsDir(),
		m.StrmDir(),
		m.MetadataCacheDir(),
	} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return nil, fmt.Errorf("create dir %s: %w", dir, err)
		}
	}

	cfgPath := filepath.Join(m.configDir, "config.json")
	cfg := DefaultConfig()
	needSave := false
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("read config.json: %w", err)
		}
		needSave = true
	} else if len(raw) > 0 {
		if err := json.Unmarshal(raw, &cfg); err != nil {
			return nil, fmt.Errorf("parse config.json: %w", err)
		}
	}

	masterKey, err := loadOrCreateMasterKey(filepath.Join(m.configDir, ".master.key"), !cfg.SetupCompleted)
	if err != nil {
		return nil, err
	}
	m.masterKey = masterKey
	if strings.HasPrefix(cfg.TMDBAPIKey, "enc:v1:") {
		pt, dErr := crypto.DecryptAESGCM(m.masterKey, cfg.TMDBAPIKey)
		if dErr != nil {
			return nil, fmt.Errorf("decrypt tmdb_api_key: %w", dErr)
		}
		cfg.TMDBAPIKey = string(pt)
	} else if cfg.TMDBAPIKey != "" {
		needSave = true
	}
	if strings.HasPrefix(cfg.DoubanCookie, "enc:v1:") {
		pt, dErr := crypto.DecryptAESGCM(m.masterKey, cfg.DoubanCookie)
		if dErr != nil {
			return nil, fmt.Errorf("decrypt douban_cookie: %w", dErr)
		}
		cfg.DoubanCookie = string(pt)
	} else if cfg.DoubanCookie != "" {
		needSave = true
	}
	if cfg.ServerID == "" {
		cfg.ServerID = crypto.RandomGUID()
		needSave = true
	}
	if cfg.ServerName == "" {
		cfg.ServerName = AppName
	}
	if cfg.ListenAddr == "" {
		cfg.ListenAddr = fmt.Sprintf(":%d", DefaultPort)
	}
	if cfg.FFmpegPath == "" {
		cfg.FFmpegPath = "ffmpeg"
	}
	if cfg.FFprobePath == "" {
		cfg.FFprobePath = "ffprobe"
	}
	if mode, ok := NormalizeLocalTransferIntakeMode(cfg.LocalTransferIntakeMode); ok {
		cfg.LocalTransferIntakeMode = mode
	} else {
		cfg.LocalTransferIntakeMode = LocalTransferIntakeHardlink
	}
	if cfg.PluginUpdateCheckIntervalHours < 0 {
		cfg.PluginUpdateCheckIntervalHours = 0
	} else if cfg.PluginUpdateCheckIntervalHours > 168 {
		cfg.PluginUpdateCheckIntervalHours = 168
	}
	normalizeBackupConfig(&cfg)
	m.cfg = cfg.clone()
	if needSave {
		if err := writeFileAtomic(cfgPath, m.cfg, m.masterKey); err != nil {
			return nil, err
		}
	}
	return m, nil
}

// normalizeBackupConfig clamps scheduled backup settings (R-G15).
func normalizeBackupConfig(c *Config) {
	if c.BackupIntervalHours < 0 {
		c.BackupIntervalHours = 0 // 0 disables scheduled backups
	} else if c.BackupIntervalHours > 720 {
		c.BackupIntervalHours = 720
	}
	if c.BackupRetentionCount <= 0 {
		c.BackupRetentionCount = 7
	} else if c.BackupRetentionCount > 100 {
		c.BackupRetentionCount = 100
	}
	if c.BackupTimeoutSec < 10 {
		c.BackupTimeoutSec = 600
	} else if c.BackupTimeoutSec > 7200 {
		c.BackupTimeoutSec = 7200
	}
	c.BackupExportDir = strings.TrimSpace(c.BackupExportDir)
}

func (m *Manager) Get() Config {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.cfg.clone()
}

func (m *Manager) Update(fn func(*Config) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	next := m.cfg.clone()
	if err := fn(&next); err != nil {
		return err
	}
	next.DefaultTransferPluginID = strings.TrimSpace(next.DefaultTransferPluginID)
	if mode, ok := NormalizeLocalTransferIntakeMode(next.LocalTransferIntakeMode); ok {
		next.LocalTransferIntakeMode = mode
	} else {
		return fmt.Errorf("不支持的本地下载入库方式: %q", next.LocalTransferIntakeMode)
	}
	if next.ServerID == "" {
		next.ServerID = m.cfg.ServerID
		if next.ServerID == "" {
			next.ServerID = crypto.RandomGUID()
		}
	}
	if next.PluginUpdateCheckIntervalHours < 0 {
		next.PluginUpdateCheckIntervalHours = 0
	} else if next.PluginUpdateCheckIntervalHours > 168 {
		next.PluginUpdateCheckIntervalHours = 168
	}
	normalizeBackupConfig(&next)
	if err := writeFileAtomic(filepath.Join(m.configDir, "config.json"), next, m.masterKey); err != nil {
		return err
	}
	m.cfg = next.clone()
	return nil
}

func (m *Manager) ConfigDir() string         { return m.configDir }
func (m *Manager) DataDir() string           { return m.dataDir }
func (m *Manager) DBPath() string            { return filepath.Join(m.dataDir, "yijie.db") }
func (m *Manager) LogsDir() string           { return filepath.Join(m.dataDir, "logs") }
func (m *Manager) BackupsDir() string        { return filepath.Join(m.dataDir, "backups") }
func (m *Manager) PluginsDir() string        { return filepath.Join(m.dataDir, "plugins") }
func (m *Manager) TranscodeDir() string      { return filepath.Join(m.dataDir, "transcode") }
func (m *Manager) ThumbnailsDir() string     { return filepath.Join(m.dataDir, "thumbnails") }
func (m *Manager) LibraryCoversDir() string  { return filepath.Join(m.dataDir, "library-covers") }
func (m *Manager) DiscoverImagesDir() string { return filepath.Join(m.dataDir, "discover-images") }
func (m *Manager) StrmDir() string           { return filepath.Join(m.dataDir, "strm") }
func (m *Manager) MetadataCacheDir() string  { return filepath.Join(m.dataDir, "metadata") }

func (m *Manager) MasterKey() []byte {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]byte, len(m.masterKey))
	copy(out, m.masterKey)
	return out
}

func loadOrCreateMasterKey(path string, allowCreate bool) ([]byte, error) {
	if raw, err := os.ReadFile(path); err == nil {
		if len(raw) != 32 {
			return nil, fmt.Errorf("invalid master key length %d (expected 32)", len(raw))
		}
		_ = os.Chmod(path, 0o600)
		return raw, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("read master key: %w", err)
	}
	if !allowCreate {
		return nil, fmt.Errorf("master key missing at %s after setup completed (fail-closed per SEC-01)", path)
	}

	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, fmt.Errorf("generate master key: %w", err)
	}
	tmpPath := path + ".tmp"
	if err := os.WriteFile(tmpPath, key, 0o600); err != nil {
		return nil, fmt.Errorf("write master key: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return nil, fmt.Errorf("commit master key: %w", err)
	}
	return key, nil
}

func writeFileAtomic(path string, cfg Config, masterKey []byte) error {
	diskCfg := cfg.clone()
	if len(masterKey) == 32 {
		if diskCfg.TMDBAPIKey != "" && !strings.HasPrefix(diskCfg.TMDBAPIKey, "enc:v1:") {
			enc, err := crypto.EncryptAESGCM(masterKey, []byte(diskCfg.TMDBAPIKey))
			if err != nil {
				return fmt.Errorf("encrypt tmdb_api_key: %w", err)
			}
			diskCfg.TMDBAPIKey = enc
		}
		if diskCfg.DoubanCookie != "" && !strings.HasPrefix(diskCfg.DoubanCookie, "enc:v1:") {
			enc, err := crypto.EncryptAESGCM(masterKey, []byte(diskCfg.DoubanCookie))
			if err != nil {
				return fmt.Errorf("encrypt douban_cookie: %w", err)
			}
			diskCfg.DoubanCookie = enc
		}
	}
	data, err := json.MarshalIndent(diskCfg, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal config.json: %w", err)
	}
	data = append(data, '\n')
	tmpPath := path + ".tmp"
	if err := os.WriteFile(tmpPath, data, 0o600); err != nil {
		return fmt.Errorf("write config.json: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("commit config.json: %w", err)
	}
	return nil
}

func isASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// ValidateTranscodeDevice restricts hardware transcode device paths to known Linux render/video/GPU nodes.
func ValidateTranscodeDevice(dev string) error {
	d := strings.TrimSpace(dev)
	switch d {
	case "", "/dev/mpp_service", "/dev/mpp-service", "/dev/vpu_service", "/dev/vpu-service", "/dev/hevc_service", "/dev/hevc-service", "/dev/rkvdec", "/dev/rga", "/dev/hi_vdec", "/dev/hi_venc":
		return nil
	}
	if strings.HasPrefix(d, "/dev/dri/renderD") && isASCIIDigits(strings.TrimPrefix(d, "/dev/dri/renderD")) {
		return nil
	}
	if strings.HasPrefix(d, "/dev/nvidia") && isASCIIDigits(strings.TrimPrefix(d, "/dev/nvidia")) {
		return nil
	}
	if strings.HasPrefix(d, "/dev/video") && isASCIIDigits(strings.TrimPrefix(d, "/dev/video")) {
		return nil
	}
	return fmt.Errorf("不支持的转码设备节点路径: %q", dev)
}

// ValidateTranscodePreset restricts FFmpeg encoding presets to the standard allowlist.
func ValidateTranscodePreset(preset string) error {
	p := strings.ToLower(strings.TrimSpace(preset))
	switch p {
	case "", "ultrafast", "superfast", "veryfast", "faster", "fast", "medium", "slow", "slower", "veryslow":
		return nil
	default:
		return fmt.Errorf("不支持的编码预设: %q", preset)
	}
}
