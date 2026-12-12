package pluginmgr

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"yijie/internal/config"
	"yijie/internal/crypto"
	"yijie/internal/sandbox"
	"yijie/internal/telemetry"
	"yijie/sdk/pluginv2"
)

const (
	maxArchiveBytes  = 128 * 1024 * 1024 // 128MB decompression bomb protection (D17)
	maxRestartIn10m  = 3                 // FR-32: max 3 restarts in 10 minutes
	restartWindow    = 10 * time.Minute
	maxLogLines      = 200
)

var ErrCapabilityUnsupported = errors.New("插件未声明所需能力槽位")

type PluginRecord struct {
	ID              string                 `json:"id"`
	Name            string                 `json:"name"`
	Version         string                 `json:"version"`
	ContractVersion string                 `json:"contract_version"`
	Capabilities    []string               `json:"capabilities"`
	TransferSchemes []string               `json:"transfer_schemes,omitempty"`
	Permissions     pluginv2.Permissions   `json:"permissions"`
	ConfigSchema    []pluginv2.ConfigField `json:"config_schema"`
	BinaryPath      string                 `json:"binary_path"`
	Status          string                 `json:"status"` // installed, running, stopped, error, disabled, uninstalled
	Enabled         bool                   `json:"enabled"`
	RiskConfirmed   bool                   `json:"risk_confirmed"`
	LastError       string                 `json:"last_error,omitempty"`
	InstalledAt     string                 `json:"installed_at"`
	UpdatedAt       string                 `json:"updated_at"`
}

type runningProc struct {
	cmd       *exec.Cmd
	client    *pluginv2.Client
	proxy     *sandbox.OutboundProxy
	socket    string
	sockDir   string
	waitCh    chan error
	cancelMon context.CancelFunc
	logs      []string
	logMu     sync.Mutex
}

// Manager manages independent plugin processes, Linux 5-layer OS sandbox, gRPC health checks, encrypted secrets, and upgrade rollback (D10/D46).
type Manager struct {
	db                     *sql.DB
	cfg                    *config.Manager
	events                 *telemetry.EventStore
	logger                 *slog.Logger
	mu                     sync.Mutex
	procs                  map[string]*runningProc
	degradedApproved       map[string]bool
	now                    func() time.Time
	sandboxHost            sandbox.HostReport
	sandboxHelperBin       string
	marketMu               sync.Mutex
	marketCache            *marketplaceCacheEntry
	marketInstalling       map[string]bool
	marketInstallStatus    map[string]MarketplaceInstallState
	marketHTTPClient       *http.Client
	marketPlatform         string
	marketReadStallTimeout time.Duration
}

func NewManager(db *sql.DB, cfg *config.Manager, events *telemetry.EventStore, logger *slog.Logger) *Manager {
	return &Manager{
		db:                  db,
		cfg:                 cfg,
		events:              events,
		logger:              logger,
		procs:               make(map[string]*runningProc),
		degradedApproved:    make(map[string]bool),
		marketInstalling:    make(map[string]bool),
		marketInstallStatus: make(map[string]MarketplaceInstallState),
		now:                 func() time.Time { return time.Now().UTC() },
		sandboxHost:         sandbox.ProbeHost(),
	}
}

func (m *Manager) WithClock(fn func() time.Time) { m.now = fn }

// DefaultTransferPluginID returns the configured global default transfer plugin ID, if any.
func (m *Manager) DefaultTransferPluginID() string {
	if m == nil || m.cfg == nil {
		return ""
	}
	return strings.TrimSpace(m.cfg.Get().DefaultTransferPluginID)
}
func (m *Manager) WithSandboxHost(rep sandbox.HostReport)      { m.sandboxHost = rep }
func (m *Manager) WithSandboxHelperBin(binPath string)         { m.sandboxHelperBin = binPath }
func (m *Manager) SandboxReport() sandbox.HostReport           { return m.sandboxHost }

// InstallFromBinary installs a manifest + executable directly (useful for local/SDK development & tests).
func (m *Manager) InstallFromBinary(ctx context.Context, manifest pluginv2.Manifest, srcBinPath string) (*PluginRecord, error) {
	if err := pluginv2.ValidateManifest(manifest); err != nil {
		return nil, err
	}
	var exists int
	if err := m.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM plugins WHERE id = ? AND status != 'uninstalled'`, manifest.ID).Scan(&exists); err == nil && exists > 0 {
		return nil, fmt.Errorf("插件 ID %q 已安装，请使用升级接口", manifest.ID)
	}

	destDir := filepath.Join(m.cfg.PluginsDir(), manifest.ID)
	if err := os.MkdirAll(destDir, 0o750); err != nil {
		return nil, err
	}
	destBin := filepath.Join(destDir, filepath.Base(manifest.Entrypoint))
	if err := copyExecutable(srcBinPath, destBin); err != nil {
		return nil, err
	}
	if err := writeManifestFile(filepath.Join(destDir, "manifest.json"), manifest); err != nil {
		return nil, err
	}

	rec, err := m.savePluginRow(ctx, manifest, destBin, "installed")
	if err == nil && m.events != nil {
		m.events.RecordEvent(ctx, "plugin_installed", map[string]any{
			"plugin_id": manifest.ID,
			"version":   manifest.Version,
			"contract":  manifest.ContractVersion,
		})
	}
	return rec, err
}

// InstallFromArchive extracts a .zip or .tar.gz plugin package safely (zip-slip & size limit, FR-34/D17).
func (m *Manager) InstallFromArchive(ctx context.Context, archivePath string) (*PluginRecord, error) {
	return m.installFromArchiveWithExpectedID(ctx, archivePath, "")
}

func (m *Manager) installFromArchiveWithExpectedID(ctx context.Context, archivePath, expectedID string) (*PluginRecord, error) {
	if err := os.MkdirAll(m.cfg.PluginsDir(), 0o750); err != nil {
		return nil, err
	}
	stageDir, err := os.MkdirTemp(m.cfg.PluginsDir(), ".stage_*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(stageDir)

	if err := extractArchiveSafe(archivePath, stageDir, maxArchiveBytes); err != nil {
		return nil, err
	}
	manifestPath := filepath.Join(stageDir, "manifest.json")
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		return nil, fmt.Errorf("安装包缺少 manifest.json: %w", err)
	}
	var manifest pluginv2.Manifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return nil, fmt.Errorf("解析 manifest.json 失败: %w", err)
	}
	if err := pluginv2.ValidateManifest(manifest); err != nil {
		return nil, err
	}
	if expectedID != "" && manifest.ID != expectedID {
		return nil, fmt.Errorf("安装包插件 ID %q 与市场目标 %q 不匹配", manifest.ID, expectedID)
	}

	entrySrc := filepath.Join(stageDir, manifest.Entrypoint)
	if _, err := os.Stat(entrySrc); err != nil {
		return nil, fmt.Errorf("插件入口文件不存在 %q: %w", manifest.Entrypoint, err)
	}
	return m.InstallFromBinary(ctx, manifest, entrySrc)
}

func (m *Manager) savePluginRow(ctx context.Context, manifest pluginv2.Manifest, binPath, status string) (*PluginRecord, error) {
	capsJSON, _ := json.Marshal(manifest.Capabilities)
	permsJSON, _ := json.Marshal(manifest.Permissions)
	schemaJSON, _ := json.Marshal(manifest.ConfigSchema)
	now := m.now().UTC().Format(time.RFC3339Nano)

	_, err := m.db.ExecContext(ctx, `
		INSERT INTO plugins(id, name, version, contract_version, capabilities_json, permissions_json, config_schema_json, binary_path, status, enabled, risk_confirmed, installed_at, updated_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, 0, 0, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			name = excluded.name,
			version = excluded.version,
			contract_version = excluded.contract_version,
			capabilities_json = excluded.capabilities_json,
			permissions_json = excluded.permissions_json,
			config_schema_json = excluded.config_schema_json,
			binary_path = excluded.binary_path,
			status = excluded.status,
			last_error = '',
			updated_at = excluded.updated_at
	`, manifest.ID, manifest.Name, manifest.Version, manifest.ContractVersion, string(capsJSON), string(permsJSON), string(schemaJSON), binPath, status, now, now)
	if err != nil {
		return nil, err
	}
	return m.GetPlugin(ctx, manifest.ID)
}

// SetConfig encrypts and stores plugin configuration using AES-256-GCM (FR-35 / SEC-01).
func (m *Manager) SetConfig(ctx context.Context, pluginID string, cfgMap map[string]string) error {
	existing, _ := m.decryptConfig(ctx, pluginID)
	merged := make(map[string]string, len(cfgMap))
	for k, v := range cfgMap {
		if v == "********" {
			if prev, ok := existing[k]; ok && prev != "" {
				merged[k] = prev
				continue
			}
		}
		merged[k] = v
	}

	raw, err := json.Marshal(merged)
	if err != nil {
		return err
	}
	enc, err := crypto.EncryptAESGCM(m.cfg.MasterKey(), raw)
	if err != nil {
		return err
	}
	now := m.now().UTC().Format(time.RFC3339Nano)
	_, err = m.db.ExecContext(ctx, `UPDATE plugins SET encrypted_config = ?, updated_at = ? WHERE id = ?`, enc, now, pluginID)
	if err != nil {
		return err
	}
	// If running, re-handshake to apply updated config.
	if c, ok := m.getClient(pluginID); ok {
		_, _ = c.Handshake(ctx, pluginv2.HandshakeRequest{
			CoreVersion:     config.AppVersion,
			ContractVersion: pluginv2.ContractVersion,
			Config:          merged,
		})
	}
	return nil
}

// GetMaskedConfig returns plugin config with secret fields redacted (SEC-02).
func (m *Manager) GetMaskedConfig(ctx context.Context, pluginID string) (map[string]string, error) {
	p, err := m.GetPlugin(ctx, pluginID)
	if err != nil {
		return nil, err
	}
	cfgMap, err := m.decryptConfig(ctx, pluginID)
	if err != nil {
		return nil, err
	}
	secretKeys := map[string]bool{}
	for _, f := range p.ConfigSchema {
		if f.Type == "secret" {
			secretKeys[f.Key] = true
		}
	}
	out := make(map[string]string, len(cfgMap))
	for k, v := range cfgMap {
		if secretKeys[k] || strings.Contains(strings.ToLower(k), "cookie") || strings.Contains(strings.ToLower(k), "token") || strings.Contains(strings.ToLower(k), "secret") || strings.Contains(strings.ToLower(k), "password") {
			if v != "" {
				out[k] = "********"
			}
		} else {
			out[k] = v
		}
	}
	return out, nil
}

func (m *Manager) GetDecryptedConfig(ctx context.Context, pluginID string) (map[string]string, error) {
	if _, err := m.GetPlugin(ctx, pluginID); err != nil {
		return nil, err
	}
	return m.decryptConfig(ctx, pluginID)
}

func (m *Manager) decryptConfig(ctx context.Context, pluginID string) (map[string]string, error) {
	var enc string
	if err := m.db.QueryRowContext(ctx, `SELECT encrypted_config FROM plugins WHERE id = ?`, pluginID).Scan(&enc); err != nil {
		return nil, err
	}
	if enc == "" {
		return map[string]string{}, nil
	}
	plain, err := crypto.DecryptAESGCM(m.cfg.MasterKey(), enc)
	if err != nil {
		return nil, err
	}
	var out map[string]string
	if err := json.Unmarshal(plain, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// Enable starts the plugin process and enforces sandbox level policy (requires riskConfirmed=true per SEC-07,
// and degradedConfirmed=true on partial/none hosts per DEC-12).
func (m *Manager) Enable(ctx context.Context, pluginID string, riskConfirmed bool, degradedConfirmed ...bool) error {
	p, err := m.GetPlugin(ctx, pluginID)
	if err != nil {
		return err
	}
	if strings.TrimSpace(p.ContractVersion) != pluginv2.ContractVersion {
		return fmt.Errorf("契约版本 %s 不受支持（仅支持 yijie.plugin.v2 契约 %s）", p.ContractVersion, pluginv2.ContractVersion)
	}
	if !riskConfirmed && !p.RiskConfirmed {
		return errors.New("启用第三方插件前必须先确认权限与风险声明（SEC-07）")
	}

	sandboxMeta := loadPluginSandboxMeta(filepath.Dir(p.BinaryPath))
	allowDegraded := sandboxMeta != nil && sandboxMeta.AllowDegraded
	degraded := len(degradedConfirmed) > 0 && degradedConfirmed[0]

	if m.sandboxHost.Level != sandbox.LevelStrict {
		if !degraded && !allowDegraded {
			return fmt.Errorf("当前宿主机沙箱等级为 %q（缺失：%s），默认拒绝启用；请管理员显式确认降级运行",
				m.sandboxHost.Level, strings.Join(m.sandboxHost.MissingLayers, "、"))
		}
		if m.events != nil {
			m.events.RecordEvent(ctx, "sandbox_degraded_enable", map[string]any{
				"plugin_id":      pluginID,
				"level":          m.sandboxHost.Level,
				"missing_layers": m.sandboxHost.MissingLayers,
			})
			m.events.RecordAlert(ctx, "warning", "sandbox", "PLUGIN_SANDBOX_DEGRADED",
				fmt.Sprintf("管理员已确认插件 %s 在降级沙箱(%s)下运行，缺失隔离层：%s",
					pluginID, m.sandboxHost.Level, strings.Join(m.sandboxHost.MissingLayers, "、")))
		}
		if m.logger != nil {
			m.logger.Warn("sandbox degraded plugin enable confirmed", "plugin_id", pluginID, "level", m.sandboxHost.Level, "missing", m.sandboxHost.MissingLayers)
		}
	}

	m.mu.Lock()
	if degraded {
		m.degradedApproved[pluginID] = true
	} else {
		delete(m.degradedApproved, pluginID)
	}
	m.mu.Unlock()

	now := m.now().UTC().Format(time.RFC3339Nano)
	_, _ = m.db.ExecContext(ctx, `UPDATE plugins SET enabled = 1, risk_confirmed = 1, updated_at = ? WHERE id = ?`, now, pluginID)
	return m.startProcess(ctx, pluginID)
}

func (m *Manager) Disable(ctx context.Context, pluginID string) error {
	m.stopProcess(pluginID)
	m.mu.Lock()
	delete(m.degradedApproved, pluginID)
	m.mu.Unlock()
	now := m.now().UTC().Format(time.RFC3339Nano)
	_, err := m.db.ExecContext(ctx, `UPDATE plugins SET enabled = 0, status = 'stopped', updated_at = ? WHERE id = ?`, now, pluginID)
	return err
}

// UpgradeFromArchive extracts an archive safely and upgrades the installed plugin (FR-34 / DEC-05).
func (m *Manager) UpgradeFromArchive(ctx context.Context, pluginID, archivePath string) error {
	if err := os.MkdirAll(m.cfg.PluginsDir(), 0o750); err != nil {
		return err
	}
	stageDir, err := os.MkdirTemp(m.cfg.PluginsDir(), ".upgrade_stage_*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stageDir)

	if err := extractArchiveSafe(archivePath, stageDir, maxArchiveBytes); err != nil {
		return err
	}
	raw, err := os.ReadFile(filepath.Join(stageDir, "manifest.json"))
	if err != nil {
		return fmt.Errorf("升级包缺少 manifest.json: %w", err)
	}
	var manifest pluginv2.Manifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return fmt.Errorf("解析升级包 manifest.json 失败: %w", err)
	}
	entrySrc := filepath.Join(stageDir, manifest.Entrypoint)
	if _, err := os.Stat(entrySrc); err != nil {
		return fmt.Errorf("升级包入口文件不存在 %q: %w", manifest.Entrypoint, err)
	}
	return m.Upgrade(ctx, pluginID, manifest, entrySrc)
}

// Upgrade replaces binary/manifest and rolls back to previous binary, manifest & config and disables on failure (FR-34 / DEC-05 / V0.1-FUNC-02).
func (m *Manager) Upgrade(ctx context.Context, pluginID string, newManifest pluginv2.Manifest, newBinPath string) error {
	if newManifest.ID != pluginID {
		return errors.New("升级包插件 ID 与目标不匹配")
	}
	if err := pluginv2.ValidateManifest(newManifest); err != nil {
		return err
	}
	oldRec, err := m.GetPlugin(ctx, pluginID)
	if err != nil {
		return err
	}

	wasRunning := oldRec.Status == "running" || oldRec.Enabled
	m.stopProcess(pluginID)

	pluginDir := filepath.Dir(oldRec.BinaryPath)
	manifestFile := filepath.Join(pluginDir, "manifest.json")
	backupManifest := manifestFile + ".bak"
	if rawOldManifest, mErr := os.ReadFile(manifestFile); mErr == nil {
		_ = os.WriteFile(backupManifest, rawOldManifest, 0o640)
	}

	backupBin := oldRec.BinaryPath + ".bak"
	if err := copyExecutable(oldRec.BinaryPath, backupBin); err != nil {
		return fmt.Errorf("备份旧版二进制失败: %w", err)
	}
	var oldEncCfg string
	_ = m.db.QueryRowContext(ctx, `SELECT encrypted_config FROM plugins WHERE id = ?`, pluginID).Scan(&oldEncCfg)

	newTargetBin := filepath.Join(pluginDir, filepath.Base(newManifest.Entrypoint))
	if err := copyExecutable(newBinPath, newTargetBin); err != nil {
		return fmt.Errorf("写入新版二进制失败: %w", err)
	}
	if err := writeManifestFile(manifestFile, newManifest); err != nil {
		_ = copyExecutable(backupBin, oldRec.BinaryPath)
		return fmt.Errorf("写入新版 manifest 失败: %w", err)
	}

	capsJSON, _ := json.Marshal(newManifest.Capabilities)
	permsJSON, _ := json.Marshal(newManifest.Permissions)
	schemaJSON, _ := json.Marshal(newManifest.ConfigSchema)
	now := m.now().UTC().Format(time.RFC3339Nano)
	_, _ = m.db.ExecContext(ctx, `
		UPDATE plugins SET name=?, version=?, contract_version=?, capabilities_json=?, permissions_json=?, config_schema_json=?,
		                   binary_path=?, backup_binary_path=?, backup_encrypted_config=?, updated_at=?
		WHERE id=?
	`, newManifest.Name, newManifest.Version, newManifest.ContractVersion, string(capsJSON), string(permsJSON), string(schemaJSON), newTargetBin, backupBin, oldEncCfg, now, pluginID)

	if wasRunning {
		if err := m.startProcess(ctx, pluginID); err != nil {
			// DEC-05 / FR-34: automatic rollback to previous binary + manifest + config + set status disabled + alert!
			if newTargetBin != oldRec.BinaryPath {
				_ = os.Remove(newTargetBin)
			}
			_ = copyExecutable(backupBin, oldRec.BinaryPath)
			if rawBak, bErr := os.ReadFile(backupManifest); bErr == nil {
				_ = os.WriteFile(manifestFile, rawBak, 0o640)
			}
			oldCaps, _ := json.Marshal(oldRec.Capabilities)
			oldPerms, _ := json.Marshal(oldRec.Permissions)
			oldSchema, _ := json.Marshal(oldRec.ConfigSchema)
			msg := fmt.Sprintf("插件 %s 升级到 %s 启动失败，已自动恢复旧版 %s 并禁用，请管理员确认后重启: %v", pluginID, newManifest.Version, oldRec.Version, err)
			_, _ = m.db.ExecContext(ctx, `
				UPDATE plugins SET name=?, version=?, contract_version=?, capabilities_json=?, permissions_json=?, config_schema_json=?,
				                   binary_path=?, encrypted_config=?, status='disabled', enabled=0, last_error=?, updated_at=?
				WHERE id=?
			`, oldRec.Name, oldRec.Version, oldRec.ContractVersion, string(oldCaps), string(oldPerms), string(oldSchema), oldRec.BinaryPath, oldEncCfg, telemetry.RedactURLsInText(msg), m.now().UTC().Format(time.RFC3339Nano), pluginID)
			if m.events != nil {
				m.events.RecordAlert(ctx, "error", "plugin", "PLUGIN_UPGRADE_ROLLBACK", msg)
			}
			return fmt.Errorf("升级失败已回退旧版并禁用: %w", err)
		}
		if newTargetBin != oldRec.BinaryPath {
			_ = os.Remove(oldRec.BinaryPath)
		}
	}
	if m.events != nil {
		m.events.RecordEvent(ctx, "plugin_upgraded", map[string]any{
			"plugin_id": pluginID,
			"from":      oldRec.Version,
			"to":        newManifest.Version,
		})
	}
	return nil
}

func (m *Manager) Uninstall(ctx context.Context, pluginID string, purgeConfig bool) error {
	m.stopProcess(pluginID)
	if purgeConfig {
		_ = os.RemoveAll(filepath.Join(m.cfg.PluginsDir(), pluginID))
		_, err := m.db.ExecContext(ctx, `DELETE FROM plugins WHERE id = ?`, pluginID)
		return err
	}
	// FR-34: keep config by default on uninstall.
	_, err := m.db.ExecContext(ctx, `UPDATE plugins SET status = 'uninstalled', enabled = 0, updated_at = ? WHERE id = ?`, m.now().UTC().Format(time.RFC3339Nano), pluginID)
	return err
}

func (m *Manager) StartEnabledPlugins(ctx context.Context) {
	if m.sandboxHost.Level == sandbox.LevelNone && m.events != nil {
		m.events.RecordAlert(ctx, "warning", "sandbox", "PLUGIN_SANDBOX_NONE",
			"宿主机无内核隔离层（仅进程与资源限额），启用第三方插件存在高风险，请核查内核或容器参数")
	}
	list, err := m.ListPlugins(ctx)
	if err != nil {
		return
	}
	for _, p := range list {
		if p.Enabled && p.Status != "uninstalled" && p.Status != "disabled" {
			if err := m.startProcess(ctx, p.ID); err != nil && m.logger != nil {
				m.logger.Warn("failed to autostart plugin", "plugin_id", p.ID, "err", err.Error())
			}
		}
	}
}

func (m *Manager) ShutdownAll() {
	m.mu.Lock()
	ids := make([]string, 0, len(m.procs))
	for id := range m.procs {
		ids = append(ids, id)
	}
	m.mu.Unlock()
	for _, id := range ids {
		m.stopProcess(id)
	}
}

func (m *Manager) GetClient(pluginID string) (*pluginv2.Client, error) {
	c, ok := m.getClient(pluginID)
	if !ok {
		return nil, fmt.Errorf("插件 %s 未运行或未安装", pluginID)
	}
	return c, nil
}

func (m *Manager) getClient(pluginID string) (*pluginv2.Client, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.procs[pluginID]
	if !ok || p.client == nil {
		return nil, false
	}
	return p.client, true
}

func (m *Manager) GetLogs(pluginID string) []string {
	m.mu.Lock()
	p, ok := m.procs[pluginID]
	m.mu.Unlock()
	if !ok {
		return nil
	}
	p.logMu.Lock()
	defer p.logMu.Unlock()
	out := make([]string, len(p.logs))
	copy(out, p.logs)
	return out
}

func (m *Manager) startProcess(ctx context.Context, pluginID string) error {
	m.stopProcess(pluginID)

	p, err := m.GetPlugin(ctx, pluginID)
	if err != nil {
		return err
	}
	cfgMap, err := m.decryptConfig(ctx, pluginID)
	if err != nil {
		return err
	}

	pluginDir := filepath.Dir(p.BinaryPath)
	sandboxMeta := loadPluginSandboxMeta(pluginDir)
	allowDegraded := sandboxMeta != nil && sandboxMeta.AllowDegraded
	requireOutboundProxy := sandboxMeta == nil || sandboxMeta.RequireOutboundProxy

	m.mu.Lock()
	degradedOK := allowDegraded || m.degradedApproved[pluginID]
	m.mu.Unlock()

	helperBin := m.resolveSandboxHelper()
	if err := m.validateSandboxLaunchPolicy(helperBin, degradedOK); err != nil {
		m.markPluginError(ctx, pluginID, err.Error())
		return err
	}

	// Use short /tmp runtime socket directory so unix domain socket paths stay strictly under Unix sun_path limit (104 bytes on Darwin, 108 on Linux).
	sockDir, sErr := os.MkdirTemp("/tmp", "yj-p-*")
	if sErr != nil {
		sockDir, sErr = os.MkdirTemp("", "yj-p-*")
	}
	if sErr != nil {
		return sErr
	}
	_ = os.Chmod(sockDir, 0o700)
	sockPath := filepath.Join(sockDir, "p.sock")
	proxySock := filepath.Join(sockDir, "out.sock")

	var proxy *sandbox.OutboundProxy
	allowedLANFn := func() []string {
		if m.cfg == nil {
			return nil
		}
		return m.cfg.Get().AllowedLANHosts
	}
	proxy, pErr := sandbox.StartOutboundProxyDynamic(proxySock, p.Permissions.NetworkDomains, allowedLANFn, func(target, reason string) {
		if m.logger != nil {
			m.logger.Warn("plugin sandbox egress blocked", "plugin_id", pluginID, "target", telemetry.RedactURLsInText(target), "reason", reason)
		}
		if m.events != nil {
			m.events.RecordEvent(context.Background(), "sandbox_egress_blocked", map[string]any{
				"plugin_id": pluginID,
				"reason":    reason,
			})
		}
	})
	if pErr != nil || (requireOutboundProxy && proxy == nil) {
		if pErr == nil {
			pErr = errors.New("插件要求强制出站代理，但代理实例未就绪")
		}
		_ = os.RemoveAll(sockDir)
		m.markPluginError(ctx, pluginID, pErr.Error())
		return pErr
	}

	cleanEnv := []string{
		"PATH=/usr/local/bin:/usr/bin:/bin",
		"YIJIE_PLUGIN_SOCKET=unix://" + sockPath,
		pluginv2.EnvOutboundProxySock + "=" + proxySock,
		"GOMEMLIMIT=256MiB",
	}

	var cmd *exec.Cmd
	if helperBin != "" {
		maxOpenFiles := uint64(512)
		maxMemBytes := uint64(512 * 1024 * 1024)
		maxCPUMilli := uint32(1000)
		maxPids := 64
		if rl := p.Permissions.ResourceLimits; rl != nil {
			if rl.MaxOpenFiles > 0 {
				maxOpenFiles = min(rl.MaxOpenFiles, 4096)
			}
			if rl.MaxMemoryMB > 0 {
				maxMemBytes = min(rl.MaxMemoryMB, 2048) * 1024 * 1024
			}
			if rl.MaxCPUMilli > 0 {
				maxCPUMilli = min(rl.MaxCPUMilli, 4000)
			}
			if rl.MaxPids > 0 {
				maxPids = min(rl.MaxPids, 256)
			}
		}
		pol := sandbox.Policy{
			PluginID:       pluginID,
			WorkDir:        pluginDir,
			DataDir:        pluginDir,
			SockDir:        sockDir,
			ReadDirs:       p.Permissions.ReadPaths,
			WriteDirs:      p.Permissions.WritePaths,
			EnableNetNS:    m.sandboxHost.NetworkNS.Available,
			EnableLandlock: m.sandboxHost.Landlock.Available,
			EnableSeccomp:  m.sandboxHost.Seccomp.Available,
			MaxOpenFiles:   maxOpenFiles,
			MaxMemBytes:    maxMemBytes,
			MaxCPUMilli:    maxCPUMilli,
			MaxPids:        maxPids,
			Env:            cleanEnv,
		}
		polPath := filepath.Join(sockDir, "sandbox-policy.json")
		cmd, err = sandbox.BuildSandboxedCmd(helperBin, polPath, p.BinaryPath, []string{"--socket", "unix://" + sockPath}, pol)
		if err != nil {
			_ = proxy.Close()
			_ = os.RemoveAll(sockDir)
			m.markPluginError(ctx, pluginID, err.Error())
			return err
		}
	} else {
		if prlimitBin, pErr := exec.LookPath("prlimit"); pErr == nil {
			cmd = exec.Command(prlimitBin, "--nofile=1024", "--fsize=268435456", "--", p.BinaryPath, "--socket", "unix://"+sockPath)
		} else {
			cmd = exec.Command(p.BinaryPath, "--socket", "unix://"+sockPath)
		}
		cmd.Env = cleanEnv
		cmd.Dir = pluginDir
		cmd.SysProcAttr = pluginSysProcAttr()
	}

	stdout, _ := cmd.StdoutPipe()
	stderr, _ := cmd.StderrPipe()

	if err := cmd.Start(); err != nil {
		_ = proxy.Close()
		_ = os.RemoveAll(sockDir)
		m.markPluginError(ctx, pluginID, err.Error())
		return err
	}

	monCtx, cancelMon := context.WithCancel(context.Background())
	waitCh := make(chan error, 1)
	go func() {
		waitCh <- cmd.Wait()
	}()
	rp := &runningProc{
		cmd:       cmd,
		proxy:     proxy,
		socket:    sockPath,
		sockDir:   sockDir,
		waitCh:    waitCh,
		cancelMon: cancelMon,
	}
	go captureLogs(rp, stdout)
	go captureLogs(rp, stderr)

	// Wait for unix socket and gRPC Handshake, aborting immediately if process exits early.
	var client *pluginv2.Client
	earlyExit := false
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case exitErr := <-waitCh:
			earlyExit = true
			time.Sleep(30 * time.Millisecond)
			lastLog := lastNonEmptyLog(rp)
			if lastLog != "" {
				err = fmt.Errorf("插件进程启动后立即退出 (%v): %s", exitErr, lastLog)
			} else {
				err = fmt.Errorf("插件进程启动后立即退出: %v", exitErr)
			}
		case <-ctx.Done():
			err = ctx.Err()
		default:
		}
		if earlyExit || ctx.Err() != nil {
			break
		}
		if _, stErr := os.Stat(sockPath); stErr == nil {
			c, dErr := pluginv2.Dial("unix://" + sockPath)
			if dErr == nil {
				hCtx, hCancel := context.WithTimeout(ctx, 3*time.Second)
				hsResp, hErr := c.Handshake(hCtx, pluginv2.HandshakeRequest{
					CoreVersion:     config.AppVersion,
					ContractVersion: pluginv2.ContractVersion,
					Config:          cfgMap,
				})
				hCancel()
				if hErr == nil {
					if vErr := validateHandshakeResponse(p, hsResp); vErr != nil {
						_ = c.Close()
						err = vErr
						break
					}
					client = c
					break
				}
				_ = c.Close()
				err = hErr
			}
		}
		time.Sleep(80 * time.Millisecond)
	}

	if client == nil {
		cancelMon()
		if !earlyExit && cmd.Process != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			select {
			case <-waitCh:
			case <-time.After(2 * time.Second):
			}
		}
		if rp.proxy != nil {
			_ = rp.proxy.Close()
		}
		_ = os.RemoveAll(sockDir)
		if err == nil {
			if lastLog := lastNonEmptyLog(rp); lastLog != "" {
				err = fmt.Errorf("插件握手超时: %s", lastLog)
			} else {
				err = errors.New("插件握手超时")
			}
		}
		m.markPluginError(ctx, pluginID, err.Error())
		return err
	}

	rp.client = client
	m.mu.Lock()
	m.procs[pluginID] = rp
	m.mu.Unlock()

	now := m.now().UTC().Format(time.RFC3339Nano)
	_, _ = m.db.ExecContext(ctx, `UPDATE plugins SET status = 'running', last_error = '', updated_at = ? WHERE id = ?`, now, pluginID)

	go m.monitorLoop(monCtx, pluginID, rp)
	return nil
}

func lastNonEmptyLog(rp *runningProc) string {
	if rp == nil {
		return ""
	}
	rp.logMu.Lock()
	defer rp.logMu.Unlock()
	for i := len(rp.logs) - 1; i >= 0; i-- {
		if line := strings.TrimSpace(rp.logs[i]); line != "" {
			return line
		}
	}
	return ""
}

func (m *Manager) monitorLoop(ctx context.Context, pluginID string, rp *runningProc) {
	waitCh := rp.waitCh
	if waitCh == nil {
		waitCh = make(chan error, 1)
		go func() {
			waitCh <- rp.cmd.Wait()
		}()
	}

	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case exitErr := <-waitCh:
			if ctx.Err() != nil {
				return
			}
			m.handleCrash(pluginID, fmt.Sprintf("进程退出: %v", exitErr))
			return
		case <-ticker.C:
			hCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
			resp, err := rp.client.Health(hCtx)
			cancel()
			if err != nil || !resp.Healthy {
				msg := "健康检查失败"
				if err != nil {
					msg = err.Error()
				} else if resp.Message != "" {
					msg = resp.Message
				}
				m.handleCrash(pluginID, msg)
				return
			}
		}
	}
}

func (m *Manager) handleCrash(pluginID, reason string) {
	m.stopProcess(pluginID)
	ctx := context.Background()

	var enabled int
	var restartsRaw string
	if err := m.db.QueryRowContext(ctx, `SELECT enabled, restart_timestamps_json FROM plugins WHERE id = ?`, pluginID).Scan(&enabled, &restartsRaw); err != nil {
		return
	}
	if enabled == 0 {
		return
	}

	now := m.now().UTC()
	var stamps []int64
	_ = json.Unmarshal([]byte(restartsRaw), &stamps)
	cutoff := now.Add(-restartWindow).Unix()
	var recent []int64
	for _, ts := range stamps {
		if ts >= cutoff {
			recent = append(recent, ts)
		}
	}

	// FR-32: max 3 restarts in 10 minutes.
	if len(recent) >= maxRestartIn10m {
		msg := fmt.Sprintf("插件 %s 10 分钟内重启超过 %d 次，已标记异常并停止拉起: %s", pluginID, maxRestartIn10m, reason)
		m.markPluginError(ctx, pluginID, msg)
		if m.events != nil {
			m.events.RecordAlert(ctx, "error", "plugin", "PLUGIN_RESTART_EXCEEDED", msg)
		}
		return
	}

	recent = append(recent, now.Unix())
	newRaw, _ := json.Marshal(recent)
	_, _ = m.db.ExecContext(ctx, `UPDATE plugins SET restart_timestamps_json = ?, last_error = ?, updated_at = ? WHERE id = ?`,
		string(newRaw), telemetry.RedactSensitive(reason), now.Format(time.RFC3339Nano), pluginID)

	if m.events != nil {
		m.events.RecordAlert(ctx, "warning", "plugin", "PLUGIN_CRASHED_RESTARTING", fmt.Sprintf("插件 %s 异常退出，正在第 %d 次自动拉起", pluginID, len(recent)))
	}
	_ = m.startProcess(ctx, pluginID)
}

func (m *Manager) stopProcess(pluginID string) {
	m.mu.Lock()
	rp, ok := m.procs[pluginID]
	if ok {
		delete(m.procs, pluginID)
	}
	m.mu.Unlock()
	if !ok {
		return
	}
	rp.cancelMon()
	if rp.client != nil {
		_ = rp.client.Close()
	}
	if rp.proxy != nil {
		_ = rp.proxy.Close()
	}
	if rp.cmd != nil && rp.cmd.Process != nil {
		// Kill entire process group so no orphan subprocess remains (FR-32).
		_ = syscall.Kill(-rp.cmd.Process.Pid, syscall.SIGTERM)
		var done <-chan error
		if rp.waitCh != nil {
			done = rp.waitCh
		} else {
			ch := make(chan error, 1)
			go func() {
				_, wErr := rp.cmd.Process.Wait()
				ch <- wErr
			}()
			done = ch
		}
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			_ = syscall.Kill(-rp.cmd.Process.Pid, syscall.SIGKILL)
		}
	}
	if rp.socket != "" {
		_ = os.Remove(rp.socket)
	}
	if rp.sockDir != "" {
		_ = os.RemoveAll(rp.sockDir)
	}
}

func (m *Manager) markPluginError(ctx context.Context, pluginID, reason string) {
	_, _ = m.db.ExecContext(ctx, `UPDATE plugins SET status = 'error', last_error = ?, updated_at = ? WHERE id = ?`,
		telemetry.RedactSensitive(reason), m.now().UTC().Format(time.RFC3339Nano), pluginID)
}

func (m *Manager) resolveSandboxHelper() string {
	if runtime.GOOS != "linux" {
		return ""
	}
	if m.sandboxHelperBin != "" {
		return m.sandboxHelperBin
	}
	if v := strings.TrimSpace(os.Getenv("YIJIE_SANDBOX_BIN")); v != "" {
		return v
	}
	if exe, err := os.Executable(); err == nil && !strings.HasSuffix(exe, ".test") {
		return exe
	}
	return ""
}

func isGoTestBinary() bool {
	exe, err := os.Executable()
	return err == nil && strings.HasSuffix(exe, ".test")
}

// validateSandboxLaunchPolicy enforces fail-closed sandbox guarantees before spawning any plugin binary.
func (m *Manager) validateSandboxLaunchPolicy(helperBin string, degradedOK bool) error {
	if m.sandboxHost.Level != sandbox.LevelStrict && !degradedOK {
		return fmt.Errorf("宿主机沙箱处于降级状态（%s）且插件未获准降级运行，拒绝启动", m.sandboxHost.Level)
	}
	if strings.TrimSpace(helperBin) == "" && !degradedOK && !isGoTestBinary() {
		return errors.New("沙箱辅助执行入口不可用且插件未获准降级运行，拒绝无沙箱启动")
	}
	return nil
}

func loadPluginSandboxMeta(pluginDir string) *pluginv2.SandboxMeta {
	raw, err := os.ReadFile(filepath.Join(pluginDir, "manifest.json"))
	if err != nil {
		return nil
	}
	var m pluginv2.Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil
	}
	return m.Sandbox
}

func loadPluginTransferSchemes(pluginDir string) []string {
	raw, err := os.ReadFile(filepath.Join(pluginDir, "manifest.json"))
	if err != nil {
		return nil
	}
	var m pluginv2.Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil
	}
	if len(m.TransferSchemes) == 0 {
		return nil
	}
	return append([]string(nil), m.TransferSchemes...)
}

func validateHandshakeResponse(rec *PluginRecord, resp *pluginv2.HandshakeResponse) error {
	if rec == nil || resp == nil {
		return errors.New("插件握手响应为空")
	}
	if gotID := strings.TrimSpace(resp.PluginID); gotID != rec.ID {
		return fmt.Errorf("插件握手 ID 不匹配（manifest=%q, handshake=%q）", rec.ID, gotID)
	}
	if gotVer := strings.TrimSpace(resp.ContractVersion); gotVer != "" && gotVer != pluginv2.ContractVersion {
		return fmt.Errorf("插件握手契约版本不匹配（期望=%q, 实际=%q）", pluginv2.ContractVersion, gotVer)
	}
	if len(resp.Capabilities) == 0 {
		return errors.New("插件握手未声明任何能力槽位")
	}
	declared := make(map[string]bool, len(rec.Capabilities))
	for _, c := range rec.Capabilities {
		declared[strings.ToLower(strings.TrimSpace(c))] = true
	}
	for _, rawCap := range resp.Capabilities {
		c := strings.ToLower(strings.TrimSpace(rawCap))
		if c == "" || !declared[c] {
			return fmt.Errorf("插件握手声明了未授权的能力槽位 %q（已安装声明：%v）", rawCap, rec.Capabilities)
		}
	}
	return nil
}

func (m *Manager) GetPlugin(ctx context.Context, id string) (*PluginRecord, error) {
	var (
		p                                      PluginRecord
		capsRaw, permsRaw, schemaRaw           string
		enabled, riskConfirmed                 int
	)
	err := m.db.QueryRowContext(ctx, `
		SELECT id, name, version, contract_version, capabilities_json, permissions_json, config_schema_json, binary_path, status, enabled, risk_confirmed, last_error, installed_at, updated_at
		FROM plugins WHERE id = ?
	`, id).Scan(&p.ID, &p.Name, &p.Version, &p.ContractVersion, &capsRaw, &permsRaw, &schemaRaw, &p.BinaryPath, &p.Status, &enabled, &riskConfirmed, &p.LastError, &p.InstalledAt, &p.UpdatedAt)
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(capsRaw), &p.Capabilities)
	_ = json.Unmarshal([]byte(permsRaw), &p.Permissions)
	_ = json.Unmarshal([]byte(schemaRaw), &p.ConfigSchema)
	p.Enabled = enabled != 0
	p.RiskConfirmed = riskConfirmed != 0
	p.TransferSchemes = loadPluginTransferSchemes(filepath.Dir(p.BinaryPath))
	return &p, nil
}

func (m *Manager) ListPlugins(ctx context.Context) ([]PluginRecord, error) {
	rows, err := m.db.QueryContext(ctx, `
		SELECT id, name, version, contract_version, capabilities_json, permissions_json, config_schema_json, binary_path, status, enabled, risk_confirmed, last_error, installed_at, updated_at
		FROM plugins WHERE status != 'uninstalled' ORDER BY installed_at ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PluginRecord
	for rows.Next() {
		var (
			p                            PluginRecord
			capsRaw, permsRaw, schemaRaw string
			enabled, riskConfirmed       int
		)
		if err := rows.Scan(&p.ID, &p.Name, &p.Version, &p.ContractVersion, &capsRaw, &permsRaw, &schemaRaw, &p.BinaryPath, &p.Status, &enabled, &riskConfirmed, &p.LastError, &p.InstalledAt, &p.UpdatedAt); err == nil {
			_ = json.Unmarshal([]byte(capsRaw), &p.Capabilities)
			_ = json.Unmarshal([]byte(permsRaw), &p.Permissions)
			_ = json.Unmarshal([]byte(schemaRaw), &p.ConfigSchema)
			p.Enabled = enabled != 0
			p.RiskConfirmed = riskConfirmed != 0
			p.TransferSchemes = loadPluginTransferSchemes(filepath.Dir(p.BinaryPath))
			out = append(out, p)
		}
	}
	return out, rows.Err()
}

func captureLogs(rp *runningProc, r io.Reader) {
	if r == nil {
		return
	}
	sc := bufio.NewScanner(io.LimitReader(r, 4*1024*1024))
	for sc.Scan() {
		line := sc.Text()
		rp.logMu.Lock()
		rp.logs = append(rp.logs, line)
		if len(rp.logs) > maxLogLines {
			rp.logs = rp.logs[len(rp.logs)-maxLogLines:]
		}
		rp.logMu.Unlock()
	}
}

func copyExecutable(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".tmp"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o750)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, dst)
}

func writeManifestFile(path string, m pluginv2.Manifest) error {
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o640)
}

func extractArchiveSafe(archivePath, destDir string, maxBytes int64) error {
	lower := strings.ToLower(archivePath)
	if strings.HasSuffix(lower, ".zip") {
		zr, err := zip.OpenReader(archivePath)
		if err != nil {
			return err
		}
		defer zr.Close()
		var total int64
		for _, f := range zr.File {
			if f.Mode()&os.ModeSymlink != 0 {
				continue
			}
			target := filepath.Clean(filepath.Join(destDir, f.Name))
			rel, rErr := filepath.Rel(destDir, target)
			if rErr != nil || strings.HasPrefix(rel, "..") {
				return fmt.Errorf("检测到压缩包路径穿越: %s", f.Name)
			}
			if f.FileInfo().IsDir() {
				_ = os.MkdirAll(target, 0o750)
				continue
			}
			_ = os.MkdirAll(filepath.Dir(target), 0o750)
			rc, err := f.Open()
			if err != nil {
				return err
			}
			out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o750)
			if err != nil {
				_ = rc.Close()
				return err
			}
			n, copyErr := io.Copy(out, io.LimitReader(rc, maxBytes-total+1))
			_ = out.Close()
			_ = rc.Close()
			total += n
			if total > maxBytes {
				return errors.New("插件包解压体积超出安全上限")
			}
			if copyErr != nil {
				return copyErr
			}
		}
		return nil
	}
	if strings.HasSuffix(lower, ".tar.gz") || strings.HasSuffix(lower, ".tgz") {
		f, err := os.Open(archivePath)
		if err != nil {
			return err
		}
		defer f.Close()
		gz, err := gzip.NewReader(f)
		if err != nil {
			return err
		}
		defer gz.Close()
		tr := tar.NewReader(gz)
		var total int64
		for {
			hdr, err := tr.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				return err
			}
			target := filepath.Clean(filepath.Join(destDir, hdr.Name))
			rel, rErr := filepath.Rel(destDir, target)
			if rErr != nil || strings.HasPrefix(rel, "..") {
				return fmt.Errorf("检测到压缩包路径穿越: %s", hdr.Name)
			}
			if hdr.Typeflag == tar.TypeDir {
				_ = os.MkdirAll(target, 0o750)
				continue
			}
			if hdr.Typeflag != tar.TypeReg {
				continue
			}
			_ = os.MkdirAll(filepath.Dir(target), 0o750)
			out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o750)
			if err != nil {
				return err
			}
			n, copyErr := io.Copy(out, io.LimitReader(tr, maxBytes-total+1))
			_ = out.Close()
			total += n
			if total > maxBytes {
				return errors.New("插件包解压体积超出安全上限")
			}
			if copyErr != nil {
				return copyErr
			}
		}
		return nil
	}
	return errors.New("仅支持 .zip 或 .tar.gz / .tgz 插件安装包")
}

// RecordPluginCall logs a sanitized local plugin invocation metric for V0.3 plugin statistics (Section 7.4).
func (m *Manager) RecordPluginCall(ctx context.Context, pluginID, tier, method string, ok bool, dur time.Duration) {
	if m.events == nil || pluginID == "" {
		return
	}
	m.events.RecordEvent(ctx, "plugin_call", map[string]any{
		"plugin_id":   pluginID,
		"tier":        tier,
		"method":      method,
		"success":     ok,
		"duration_ms": dur.Milliseconds(),
	})
}

func (m *Manager) requireRunningCapability(ctx context.Context, pluginID, capability string) (*pluginv2.Client, error) {
	rec, err := m.GetPlugin(ctx, pluginID)
	if err != nil {
		return nil, err
	}
	if !pluginv2.HasCapability(rec.Capabilities, capability) {
		return nil, fmt.Errorf("%w: %s (%s)", ErrCapabilityUnsupported, capability, pluginID)
	}
	return m.GetClient(pluginID)
}

// ListRunningByCapability returns installed plugins currently running and declaring the requested v2 slot.
func (m *Manager) ListRunningByCapability(ctx context.Context, capability string) ([]PluginRecord, error) {
	all, err := m.ListPlugins(ctx)
	if err != nil {
		return nil, err
	}
	var out []PluginRecord
	for _, p := range all {
		if !pluginv2.HasCapability(p.Capabilities, capability) {
			continue
		}
		if _, ok := m.getClient(p.ID); ok {
			out = append(out, p)
		}
	}
	return out, nil
}

// --- Catalog Slot (yijie.plugin.v2.CatalogPlugin) ---

func (m *Manager) SearchCatalog(ctx context.Context, pluginID string, req pluginv2.SearchCatalogRequest) (*pluginv2.SearchCatalogResponse, error) {
	cli, err := m.requireRunningCapability(ctx, pluginID, pluginv2.CapabilityCatalog)
	if err != nil {
		return nil, err
	}
	start := time.Now()
	resp, err := cli.SearchCatalog(ctx, req)
	m.RecordPluginCall(ctx, pluginID, pluginv2.CapabilityCatalog, "SearchCatalog", err == nil, time.Since(start))
	if err != nil {
		return nil, errors.New(telemetry.RedactURLsInText(err.Error()))
	}
	return resp, nil
}

func (m *Manager) GetWorkDetail(ctx context.Context, pluginID string, req pluginv2.GetWorkDetailRequest) (*pluginv2.GetWorkDetailResponse, error) {
	cli, err := m.requireRunningCapability(ctx, pluginID, pluginv2.CapabilityCatalog)
	if err != nil {
		return nil, err
	}
	start := time.Now()
	resp, err := cli.GetWorkDetail(ctx, req)
	m.RecordPluginCall(ctx, pluginID, pluginv2.CapabilityCatalog, "GetWorkDetail", err == nil, time.Since(start))
	if err != nil {
		return nil, errors.New(telemetry.RedactURLsInText(err.Error()))
	}
	return resp, nil
}

func (m *Manager) ListFeed(ctx context.Context, pluginID string, req pluginv2.ListFeedRequest) (*pluginv2.ListFeedResponse, error) {
	cli, err := m.requireRunningCapability(ctx, pluginID, pluginv2.CapabilityCatalog)
	if err != nil {
		return nil, err
	}
	start := time.Now()
	resp, err := cli.ListFeed(ctx, req)
	m.RecordPluginCall(ctx, pluginID, pluginv2.CapabilityCatalog, "ListFeed", err == nil, time.Since(start))
	if err != nil {
		return nil, errors.New(telemetry.RedactURLsInText(err.Error()))
	}
	return resp, nil
}

// --- Storage Slot (yijie.plugin.v2.StoragePlugin) ---

func (m *Manager) ListDir(ctx context.Context, pluginID string, req pluginv2.ListDirRequest) (*pluginv2.ListDirResponse, error) {
	cli, err := m.requireRunningCapability(ctx, pluginID, pluginv2.CapabilityStorage)
	if err != nil {
		return nil, err
	}
	start := time.Now()
	resp, err := cli.ListDir(ctx, req)
	m.RecordPluginCall(ctx, pluginID, pluginv2.CapabilityStorage, "ListDir", err == nil, time.Since(start))
	if err != nil {
		return nil, errors.New(telemetry.RedactURLsInText(err.Error()))
	}
	return resp, nil
}

func (m *Manager) WatchChanges(ctx context.Context, pluginID string, req pluginv2.WatchChangesRequest) (*pluginv2.WatchChangesResponse, error) {
	cli, err := m.requireRunningCapability(ctx, pluginID, pluginv2.CapabilityStorage)
	if err != nil {
		return nil, err
	}
	start := time.Now()
	resp, err := cli.WatchChanges(ctx, req)
	m.RecordPluginCall(ctx, pluginID, pluginv2.CapabilityStorage, "WatchChanges", err == nil, time.Since(start))
	if err != nil {
		return nil, errors.New(telemetry.RedactURLsInText(err.Error()))
	}
	return resp, nil
}

func (m *Manager) ResolveStream(ctx context.Context, pluginID string, req pluginv2.ResolveStreamRequest) (*pluginv2.ResolveStreamResponse, error) {
	cli, err := m.requireRunningCapability(ctx, pluginID, pluginv2.CapabilityStorage)
	if err != nil {
		return nil, err
	}
	start := time.Now()
	resp, err := cli.ResolveStream(ctx, req)
	m.RecordPluginCall(ctx, pluginID, pluginv2.CapabilityStorage, "ResolveStream", err == nil, time.Since(start))
	if err != nil {
		return nil, errors.New(telemetry.RedactURLsInText(err.Error()))
	}
	return resp, nil
}

// --- Resolver Slot (yijie.plugin.v2.ResolverPlugin) ---

func (m *Manager) ResolveCandidates(ctx context.Context, pluginID string, req pluginv2.ResolveCandidatesRequest) (*pluginv2.ResolveCandidatesResponse, error) {
	cli, err := m.requireRunningCapability(ctx, pluginID, pluginv2.CapabilityResolver)
	if err != nil {
		return nil, err
	}
	start := time.Now()
	resp, err := cli.ResolveCandidates(ctx, req)
	m.RecordPluginCall(ctx, pluginID, pluginv2.CapabilityResolver, "ResolveCandidates", err == nil, time.Since(start))
	if err != nil {
		return nil, errors.New(telemetry.RedactURLsInText(err.Error()))
	}
	return resp, nil
}

// --- Transfer Slot (yijie.plugin.v2.TransferPlugin) ---

func (m *Manager) SubmitTransfer(ctx context.Context, pluginID string, req pluginv2.SubmitTransferRequest) (*pluginv2.SubmitTransferResponse, error) {
	cli, err := m.requireRunningCapability(ctx, pluginID, pluginv2.CapabilityTransfer)
	if err != nil {
		return nil, err
	}
	start := time.Now()
	resp, err := cli.SubmitTransfer(ctx, req)
	m.RecordPluginCall(ctx, pluginID, pluginv2.CapabilityTransfer, "SubmitTransfer", err == nil, time.Since(start))
	if err != nil {
		return nil, errors.New(telemetry.RedactURLsInText(err.Error()))
	}
	return resp, nil
}

func (m *Manager) GetTransferStatus(ctx context.Context, pluginID string, req pluginv2.GetTransferStatusRequest) (*pluginv2.GetTransferStatusResponse, error) {
	cli, err := m.requireRunningCapability(ctx, pluginID, pluginv2.CapabilityTransfer)
	if err != nil {
		return nil, err
	}
	start := time.Now()
	resp, err := cli.GetTransferStatus(ctx, req)
	m.RecordPluginCall(ctx, pluginID, pluginv2.CapabilityTransfer, "GetTransferStatus", err == nil, time.Since(start))
	if err != nil {
		return nil, errors.New(telemetry.RedactURLsInText(err.Error()))
	}
	return resp, nil
}

func (m *Manager) CancelTransfer(ctx context.Context, pluginID string, req pluginv2.CancelTransferRequest) (*pluginv2.CancelTransferResponse, error) {
	cli, err := m.requireRunningCapability(ctx, pluginID, pluginv2.CapabilityTransfer)
	if err != nil {
		return nil, err
	}
	start := time.Now()
	resp, err := cli.CancelTransfer(ctx, req)
	m.RecordPluginCall(ctx, pluginID, pluginv2.CapabilityTransfer, "CancelTransfer", err == nil, time.Since(start))
	if err != nil {
		return nil, errors.New(telemetry.RedactURLsInText(err.Error()))
	}
	return resp, nil
}

// --- Optional QRAuth (auth.qrcode) ---

func (m *Manager) StartQRAuth(ctx context.Context, pluginID, app string) (*pluginv2.QRAuthStartResponse, error) {
	cli, err := m.requireRunningCapability(ctx, pluginID, pluginv2.CapabilityQRAuth)
	if err != nil {
		return nil, err
	}
	start := time.Now()
	resp, err := cli.QRAuthStart(ctx, pluginv2.QRAuthStartRequest{App: app})
	m.RecordPluginCall(ctx, pluginID, pluginv2.CapabilityQRAuth, "QRAuthStart", err == nil, time.Since(start))
	if err != nil {
		return nil, errors.New(telemetry.RedactURLsInText(err.Error()))
	}
	return resp, nil
}

type QRAuthPollResult struct {
	State       string   `json:"state"`
	Message     string   `json:"message,omitempty"`
	UpdatedKeys []string `json:"updated_keys,omitempty"`
}

func (m *Manager) PollQRAuth(ctx context.Context, pluginID, sessionID string) (*QRAuthPollResult, error) {
	cli, err := m.requireRunningCapability(ctx, pluginID, pluginv2.CapabilityQRAuth)
	if err != nil {
		return nil, err
	}
	start := time.Now()
	resp, err := cli.QRAuthPoll(ctx, pluginv2.QRAuthPollRequest{SessionID: sessionID})
	m.RecordPluginCall(ctx, pluginID, pluginv2.CapabilityQRAuth, "QRAuthPoll", err == nil, time.Since(start))
	if err != nil {
		return nil, errors.New(telemetry.RedactURLsInText(err.Error()))
	}

	out := &QRAuthPollResult{
		State:   resp.State,
		Message: resp.Message,
	}
	if resp.State == pluginv2.QRAuthStateConfirmed && len(resp.ConfigUpdates) > 0 {
		existing, decErr := m.decryptConfig(ctx, pluginID)
		if decErr != nil {
			existing = map[string]string{}
		}
		for k, v := range resp.ConfigUpdates {
			existing[k] = v
			out.UpdatedKeys = append(out.UpdatedKeys, k)
		}
		if err := m.SetConfig(ctx, pluginID, existing); err != nil {
			return nil, fmt.Errorf("扫码成功但保存插件配置失败: %w", err)
		}
	}
	return out, nil
}
