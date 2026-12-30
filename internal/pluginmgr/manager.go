package pluginmgr

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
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
	"sync/atomic"
	"syscall"
	"time"

	"yijie/internal/config"
	"yijie/internal/crypto"
	"yijie/internal/kernel"
	"yijie/internal/sandbox"
	"yijie/internal/telemetry"
	"yijie/sdk/pluginv2"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	maxArchiveBytes = 128 * 1024 * 1024 // 128MB decompression bomb protection (D17)
	maxRestartIn10m = 3                 // FR-32: max 3 restarts in 10 minutes
	restartWindow   = 10 * time.Minute
	maxLogLines     = 200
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
	Configured      bool                   `json:"configured"`
	RiskConfirmed   bool                   `json:"risk_confirmed"`
	AutoUpdate      bool                   `json:"auto_update"`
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
	marketInstallTaskID    map[string]string
	lastAutoUpdateCheck    time.Time
	autoUpdating           bool
	enableTaskID           map[string]string
	enableCancel           map[string]context.CancelFunc
	installTasks           map[string]*installTask
	installTaskOrder       []string
	installTaskSeq         atomic.Uint64
	marketHTTPClient       *http.Client
	marketPublicKey        ed25519.PublicKey // test-only pin override; production always uses the built-in key
	upgradeConfirmations   map[string]upgradeConfirmation
	marketPlatform         string
	marketReadStallTimeout time.Duration
	rateBudget             *kernel.RateBudget // per-plugin request pacing for storage/resolver RPCs (R-M14)
}

func NewManager(db *sql.DB, cfg *config.Manager, events *telemetry.EventStore, logger *slog.Logger) *Manager {
	m := &Manager{
		db:                   db,
		cfg:                  cfg,
		events:               events,
		logger:               logger,
		procs:                make(map[string]*runningProc),
		degradedApproved:     make(map[string]bool),
		marketInstalling:     make(map[string]bool),
		marketInstallTaskID:  make(map[string]string),
		enableTaskID:         make(map[string]string),
		enableCancel:         make(map[string]context.CancelFunc),
		installTasks:         make(map[string]*installTask),
		upgradeConfirmations: make(map[string]upgradeConfirmation),
		now:                  func() time.Time { return time.Now().UTC() },
		sandboxHost:          sandbox.ProbeHost(),
	}
	// 从持久化存储恢复管理员已确认的降级许可（仅管理员确认来源，manifest 声明不入此表）。
	if db != nil {
		if rows, err := db.Query(`SELECT plugin_id FROM plugin_sandbox_degraded_grants`); err == nil {
			defer rows.Close()
			for rows.Next() {
				var id string
				if rows.Scan(&id) == nil && strings.TrimSpace(id) != "" {
					m.degradedApproved[id] = true
				}
			}
		}
	}
	return m
}

func (m *Manager) WithClock(fn func() time.Time) { m.now = fn }

// DefaultTransferPluginID returns the configured global default transfer plugin ID, if any.
func (m *Manager) DefaultTransferPluginID() string {
	if m == nil || m.cfg == nil {
		return ""
	}
	return strings.TrimSpace(m.cfg.Get().DefaultTransferPluginID)
}
func (m *Manager) WithSandboxHost(rep sandbox.HostReport) { m.sandboxHost = rep }
func (m *Manager) WithSandboxHelperBin(binPath string)    { m.sandboxHelperBin = binPath }
func (m *Manager) SandboxReport() sandbox.HostReport      { return m.sandboxHost }

// InstallFromBinary installs a manifest + executable directly (useful for local/SDK development & tests).
func (m *Manager) InstallFromBinary(ctx context.Context, manifest pluginv2.Manifest, srcBinPath string) (*PluginRecord, error) {
	return m.installFromBinaryWithTask(ctx, manifest, srcBinPath, nil)
}

func (m *Manager) installFromBinaryWithTask(ctx context.Context, manifest pluginv2.Manifest, srcBinPath string, task *installTask) (*PluginRecord, error) {
	if err := pluginv2.ValidateManifest(manifest); err != nil {
		return nil, err
	}
	var exists int
	if err := m.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM plugins WHERE id = ? AND status != 'uninstalled'`, manifest.ID).Scan(&exists); err == nil && exists > 0 {
		return nil, fmt.Errorf("插件 ID %q 已安装，请使用升级接口", manifest.ID)
	}

	task.setStage("installing", "部署插件文件与注册信息", task.stageProgress(90, 75))
	destDir := filepath.Join(m.cfg.PluginsDir(), manifest.ID)
	if err := os.MkdirAll(destDir, 0o750); err != nil {
		return nil, err
	}
	destBin := filepath.Join(destDir, filepath.Base(manifest.Entrypoint))
	task.log("info", "复制插件可执行文件到 %s", destDir)
	if err := copyExecutable(srcBinPath, destBin); err != nil {
		return nil, err
	}
	if err := writeManifestFile(filepath.Join(destDir, "manifest.json"), manifest); err != nil {
		return nil, err
	}

	task.setStage("installing", "写入插件注册表", task.stageProgress(95, 92))
	task.log("info", "正在写入数据库插件记录…")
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
	return m.installFromArchiveWithExpectedIDAndTask(ctx, archivePath, expectedID, nil)
}

func (m *Manager) installFromArchiveWithExpectedIDAndTask(ctx context.Context, archivePath, expectedID string, task *installTask) (*PluginRecord, error) {
	if err := os.MkdirAll(m.cfg.PluginsDir(), 0o750); err != nil {
		return nil, err
	}
	stageDir, err := os.MkdirTemp(m.cfg.PluginsDir(), ".stage_*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(stageDir)

	task.setStage("extracting", "解压安装包", task.stageProgress(82, 20))
	task.log("info", "正在安全解压插件安装包…")
	if err := extractArchiveSafe(archivePath, stageDir, maxArchiveBytes); err != nil {
		return nil, err
	}
	task.setStage("extracting", "校验插件清单 (manifest.json)", task.stageProgress(86, 48))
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
	task.setMeta(manifest.ID, manifest.Name, manifest.Version, "install")
	task.log("info", "清单校验通过: %s (%s) v%s · 协议 %s", manifest.Name, manifest.ID, manifest.Version, manifest.ContractVersion)

	entrySrc := filepath.Join(stageDir, manifest.Entrypoint)
	if _, err := os.Stat(entrySrc); err != nil {
		return nil, fmt.Errorf("插件入口文件不存在 %q: %w", manifest.Entrypoint, err)
	}
	task.log("info", "已定位插件入口文件: %s", manifest.Entrypoint)
	return m.installFromBinaryWithTask(ctx, manifest, entrySrc, task)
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

type enablePrepared struct {
	plugin   *PluginRecord
	degraded bool
}

func (m *Manager) prepareEnable(ctx context.Context, pluginID string, riskConfirmed bool, degradedConfirmed ...bool) (*enablePrepared, error) {
	p, err := m.GetPlugin(ctx, pluginID)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(p.ContractVersion) != pluginv2.ContractVersion {
		return nil, fmt.Errorf("契约版本 %s 不受支持（仅支持 yijie.plugin.v2 契约 %s）", p.ContractVersion, pluginv2.ContractVersion)
	}
	if !riskConfirmed && !p.RiskConfirmed {
		return nil, errors.New("启用第三方插件前必须先确认权限与风险声明")
	}

	// R-M01：包内 sandbox.allow_degraded 不参与授权判定，降级运行必须由管理员显式确认并持久化。
	degraded := len(degradedConfirmed) > 0 && degradedConfirmed[0]

	if m.sandboxHost.Level != sandbox.LevelStrict {
		if !degraded {
			return nil, fmt.Errorf("当前宿主机沙箱等级为 %q（缺失：%s），默认拒绝启用；请管理员显式确认降级运行",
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

	now := m.now().UTC().Format(time.RFC3339Nano)
	if degraded {
		if _, err := m.db.ExecContext(ctx, `INSERT INTO plugin_sandbox_degraded_grants(plugin_id, approved_at) VALUES(?, ?)
			ON CONFLICT(plugin_id) DO UPDATE SET approved_at = excluded.approved_at`, pluginID, now); err != nil {
			return nil, fmt.Errorf("持久化插件降级运行许可失败: %w", err)
		}
	} else {
		if _, err := m.db.ExecContext(ctx, `DELETE FROM plugin_sandbox_degraded_grants WHERE plugin_id = ?`, pluginID); err != nil {
			return nil, fmt.Errorf("清除插件降级运行许可失败: %w", err)
		}
	}

	m.mu.Lock()
	if degraded {
		m.degradedApproved[pluginID] = true
	} else {
		delete(m.degradedApproved, pluginID)
	}
	m.mu.Unlock()

	return &enablePrepared{plugin: p, degraded: degraded}, nil
}

// Enable starts the plugin process and enforces sandbox level policy (requires riskConfirmed=true per SEC-07,
// and degradedConfirmed=true on partial/none hosts per DEC-12).
func (m *Manager) Enable(ctx context.Context, pluginID string, riskConfirmed bool, degradedConfirmed ...bool) error {
	if _, err := m.prepareEnable(ctx, pluginID, riskConfirmed, degradedConfirmed...); err != nil {
		return err
	}
	if err := m.startProcessWithTask(ctx, pluginID, nil); err != nil {
		return err
	}
	now := m.now().UTC().Format(time.RFC3339Nano)
	_, err := m.db.ExecContext(ctx, `UPDATE plugins SET enabled = 1, risk_confirmed = 1, status = 'running', last_error = '', updated_at = ? WHERE id = ?`, now, pluginID)
	return err
}

func (m *Manager) runningEnableTaskLocked(pluginID string) (MarketplaceInstallState, bool) {
	if curTaskID := m.enableTaskID[pluginID]; curTaskID != "" {
		if curTask := m.installTasks[curTaskID]; curTask != nil {
			cur := curTask.snapshot()
			if cur.Status == "running" {
				return cur, true
			}
		}
	}
	return MarketplaceInstallState{}, false
}

func (m *Manager) cancelPendingEnable(pluginID string) {
	m.marketMu.Lock()
	cancelFn := m.enableCancel[pluginID]
	delete(m.enableCancel, pluginID)
	m.marketMu.Unlock()
	if cancelFn != nil {
		cancelFn()
	}
}

// StartEnableAsync validates enable policy and launches plugin startup asynchronously with live stage & log tracking.
// If an enable task is already running for pluginID, it returns that running task state idempotently.
func (m *Manager) StartEnableAsync(pluginID string, riskConfirmed bool, degradedConfirmed ...bool) (MarketplaceInstallState, error) {
	targetID := strings.TrimSpace(pluginID)
	if targetID == "" {
		return MarketplaceInstallState{}, errors.New("缺少插件 ID")
	}

	m.marketMu.Lock()
	if cur, ok := m.runningEnableTaskLocked(targetID); ok {
		m.marketMu.Unlock()
		return cur, nil
	}
	m.marketMu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	prep, err := m.prepareEnable(ctx, targetID, riskConfirmed, degradedConfirmed...)
	if err != nil {
		return MarketplaceInstallState{}, err
	}

	m.marketMu.Lock()
	if cur, ok := m.runningEnableTaskLocked(targetID); ok {
		m.marketMu.Unlock()
		return cur, nil
	}
	task := m.newInstallTaskLocked(targetID, prep.plugin.Name, "enable", "enable")
	m.enableTaskID[targetID] = task.state.TaskID
	bgCtx, bgCancel := context.WithTimeout(context.Background(), 30*time.Second)
	if m.enableCancel == nil {
		m.enableCancel = make(map[string]context.CancelFunc)
	}
	m.enableCancel[targetID] = bgCancel
	m.marketMu.Unlock()

	task.setMeta(targetID, prep.plugin.Name, prep.plugin.Version, "enable")
	task.setStage("preparing", "校验沙箱策略与资源上限", 10)
	task.log("info", "准备启用插件 %s (%s) v%s", prep.plugin.Name, targetID, prep.plugin.Version)

	go func() {
		defer func() {
			bgCancel()
			m.marketMu.Lock()
			delete(m.enableCancel, targetID)
			m.marketMu.Unlock()
		}()
		if err := m.startProcessWithTask(bgCtx, targetID, task); err != nil {
			task.fail(err)
			return
		}
		if bgCtx.Err() != nil {
			m.stopProcess(targetID)
			task.fail(errors.New("启用已取消"))
			return
		}
		now := m.now().UTC().Format(time.RFC3339Nano)
		res, execErr := m.db.ExecContext(bgCtx, `UPDATE plugins SET enabled = 1, risk_confirmed = 1, status = 'running', last_error = '', updated_at = ? WHERE id = ? AND status != 'uninstalled'`, now, targetID)
		if execErr == nil {
			if rows, rErr := res.RowsAffected(); rErr == nil && rows == 0 {
				m.stopProcess(targetID)
				task.fail(errors.New("插件已卸载"))
				return
			}
		}
		rec, getErr := m.GetPlugin(bgCtx, targetID)
		if getErr != nil {
			rec = prep.plugin
		}
		task.complete(rec)
	}()

	return task.snapshot(), nil
}

func (m *Manager) Disable(ctx context.Context, pluginID string) error {
	m.cancelPendingEnable(pluginID)
	m.stopProcess(pluginID)
	m.mu.Lock()
	delete(m.degradedApproved, pluginID)
	m.mu.Unlock()
	now := m.now().UTC().Format(time.RFC3339Nano)
	_, _ = m.db.ExecContext(ctx, `DELETE FROM plugin_sandbox_degraded_grants WHERE plugin_id = ?`, pluginID)
	_, err := m.db.ExecContext(ctx, `UPDATE plugins SET enabled = 0, status = 'stopped', updated_at = ? WHERE id = ?`, now, pluginID)
	return err
}

type upgradeOptions struct {
	blockPermissionEscalation     bool
	restoreOldOnRollback          bool
	requirePermissionConfirmation bool   // manual marketplace upgrades must present an explicit token
	expectedAssetSHA              string // signed marketplace asset digest bound to confirmation token
	confirmToken                  string // single-use admin confirmation token for permission expansion
}

func diffStringSet(prefix string, oldVals, newVals []string, norm func(string) string) []string {
	oldSet := make(map[string]bool, len(oldVals))
	for _, v := range oldVals {
		if n := norm(v); n != "" {
			oldSet[n] = true
		}
	}
	var added []string
	for _, v := range newVals {
		if n := norm(v); n != "" && !oldSet[n] {
			added = append(added, prefix+n)
		}
	}
	return added
}

func expandedPluginPermissions(oldPerms, newPerms pluginv2.Permissions, oldCaps, newCaps []string) []string {
	normLower := func(s string) string { return strings.ToLower(strings.TrimSpace(s)) }
	normPath := func(s string) string {
		if t := strings.TrimSpace(s); t != "" {
			return filepath.Clean(t)
		}
		return ""
	}
	var added []string
	added = append(added, diffStringSet("network_domain:", oldPerms.NetworkDomains, newPerms.NetworkDomains, normLower)...)
	added = append(added, diffStringSet("read_path:", oldPerms.ReadPaths, newPerms.ReadPaths, normPath)...)
	added = append(added, diffStringSet("write_path:", oldPerms.WritePaths, newPerms.WritePaths, normPath)...)
	added = append(added, diffStringSet("capability:", oldCaps, newCaps, normLower)...)
	return added
}

// UpgradeFromArchive extracts an archive safely and upgrades the installed plugin (FR-34 / DEC-05).
func (m *Manager) UpgradeFromArchive(ctx context.Context, pluginID, archivePath string) error {
	return m.upgradeFromArchiveWithTask(ctx, pluginID, archivePath, nil, upgradeOptions{})
}

func (m *Manager) upgradeFromArchiveWithTask(ctx context.Context, pluginID, archivePath string, task *installTask, opts upgradeOptions) error {
	if err := os.MkdirAll(m.cfg.PluginsDir(), 0o750); err != nil {
		return err
	}
	stageDir, err := os.MkdirTemp(m.cfg.PluginsDir(), ".upgrade_stage_*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stageDir)

	task.setStage("extracting", "解压升级包", task.stageProgress(82, 20))
	task.log("info", "正在安全解压插件升级包…")
	if err := extractArchiveSafe(archivePath, stageDir, maxArchiveBytes); err != nil {
		return err
	}
	task.setStage("extracting", "校验升级包清单 (manifest.json)", task.stageProgress(85, 42))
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
	return m.upgradeWithTask(ctx, pluginID, manifest, entrySrc, task, opts)
}

// Upgrade replaces binary/manifest and rolls back to previous binary, manifest & config and disables on failure (FR-34 / DEC-05 / V0.1-FUNC-02).
func (m *Manager) Upgrade(ctx context.Context, pluginID string, newManifest pluginv2.Manifest, newBinPath string) error {
	return m.upgradeWithTask(ctx, pluginID, newManifest, newBinPath, nil, upgradeOptions{})
}

func (m *Manager) upgradeWithTask(ctx context.Context, pluginID string, newManifest pluginv2.Manifest, newBinPath string, task *installTask, opts upgradeOptions) error {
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
	if added := expandedPluginPermissions(oldRec.Permissions, newManifest.Permissions, oldRec.Capabilities, newManifest.Capabilities); len(added) > 0 {
		if opts.blockPermissionEscalation {
			msg := fmt.Sprintf("插件 %s 新版本 v%s 请求了额外权限 (%s)，已阻止自动更新，请管理员核验后手动升级", pluginID, newManifest.Version, strings.Join(added, ", "))
			if m.events != nil {
				m.events.RecordAlert(ctx, "warn", "plugin", "PLUGIN_PERMISSION_ESCALATION", msg)
			}
			return errors.New(msg)
		}
		if opts.requirePermissionConfirmation {
			if !m.consumeUpgradeConfirmation(pluginID, opts.expectedAssetSHA, added, opts.confirmToken) {
				msg := fmt.Sprintf("插件 %s 新版本 v%s 请求额外权限 (%s)，已阻止升级；请先核验权限差异并获取管理员确认令牌后重试", pluginID, newManifest.Version, strings.Join(added, ", "))
				if m.events != nil {
					m.events.RecordAlert(ctx, "warn", "plugin", "PLUGIN_PERMISSION_ESCALATION", msg)
				}
				return errors.New(msg)
			}
		}
		if m.events != nil {
			m.events.RecordEvent(ctx, "plugin_permission_expanded", map[string]any{
				"plugin_id": pluginID,
				"from":      oldRec.Version,
				"to":        newManifest.Version,
				"added":     added,
			})
		}
	}
	task.setMeta(newManifest.ID, newManifest.Name, newManifest.Version, "upgrade")
	task.log("info", "准备从 v%s 升级至 v%s", oldRec.Version, newManifest.Version)

	wasRunning := oldRec.Status == "running" || oldRec.Enabled
	if wasRunning {
		task.setStage("upgrading", "停止旧版插件进程", task.stageProgress(88, 55))
		task.log("info", "正在停止运行中的旧版插件进程…")
	}
	m.stopProcess(pluginID)

	task.setStage("upgrading", "备份旧版并写入新版插件", task.stageProgress(90, 65))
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
	task.log("info", "已替换新版二进制与 manifest.json")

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
		task.setStage("restarting", "重启插件并验证握手", task.stageProgress(95, 88))
		task.log("info", "正在启动新版插件并执行 gRPC 握手验证…")
		if err := m.startProcess(ctx, pluginID); err != nil {
			task.log("warn", "新版启动失败，正在自动回滚到 v%s…", oldRec.Version)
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
			_, _ = m.db.ExecContext(ctx, `
				UPDATE plugins SET name=?, version=?, contract_version=?, capabilities_json=?, permissions_json=?, config_schema_json=?,
				                   binary_path=?, encrypted_config=?, status='stopped', enabled=1, updated_at=?
				WHERE id=?
			`, oldRec.Name, oldRec.Version, oldRec.ContractVersion, string(oldCaps), string(oldPerms), string(oldSchema), oldRec.BinaryPath, oldEncCfg, m.now().UTC().Format(time.RFC3339Nano), pluginID)

			if opts.restoreOldOnRollback {
				if recErr := m.startProcess(ctx, pluginID); recErr == nil {
					msg := fmt.Sprintf("插件 %s 升级到 %s 启动失败，已自动回滚并恢复旧版 %s 运行: %v", pluginID, newManifest.Version, oldRec.Version, err)
					_, _ = m.db.ExecContext(ctx, `
						UPDATE plugins SET status='running', enabled=1, last_error=?, updated_at=? WHERE id=?
					`, telemetry.RedactURLsInText(msg), m.now().UTC().Format(time.RFC3339Nano), pluginID)
					if m.events != nil {
						m.events.RecordAlert(ctx, "warn", "plugin", "PLUGIN_UPGRADE_ROLLBACK", msg)
					}
					return fmt.Errorf("升级失败已回退并恢复旧版运行: %w", err)
				}
			}

			msg := fmt.Sprintf("插件 %s 升级到 %s 启动失败，已自动恢复旧版 %s 并禁用，请管理员确认后重启: %v", pluginID, newManifest.Version, oldRec.Version, err)
			_, _ = m.db.ExecContext(ctx, `
				UPDATE plugins SET status='disabled', enabled=0, last_error=?, updated_at=?
				WHERE id=?
			`, telemetry.RedactURLsInText(msg), m.now().UTC().Format(time.RFC3339Nano), pluginID)
			if m.events != nil {
				m.events.RecordAlert(ctx, "error", "plugin", "PLUGIN_UPGRADE_ROLLBACK", msg)
			}
			return fmt.Errorf("升级失败已回退旧版并禁用: %w", err)
		}
		task.log("info", "新版插件已成功启动并完成握手")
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
	m.cancelPendingEnable(pluginID)
	m.stopProcess(pluginID)
	_, _ = m.db.ExecContext(ctx, `DELETE FROM plugin_sandbox_degraded_grants WHERE plugin_id = ?`, pluginID)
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
	for i, line := range p.logs {
		out[i] = telemetry.RedactURLsInText(line)
	}
	return out
}

type resolvedPluginLimits struct {
	maxOpenFiles uint64
	maxMemMB     uint64
	maxMemBytes  uint64
	maxCPUMilli  uint32
	maxPids      int
	goMemLimitMB uint64
}

func resolvePluginResourceLimits(rl *pluginv2.ResourceLimits, globalCapMB int) resolvedPluginLimits {
	maxOpenFiles := uint64(512)
	maxMemMB := uint64(256)
	maxCPUMilli := uint32(1000)
	maxPids := 64

	if rl != nil {
		if rl.MaxOpenFiles > 0 {
			maxOpenFiles = max(uint64(16), min(rl.MaxOpenFiles, 4096))
		}
		if rl.MaxMemoryMB > 0 {
			maxMemMB = max(uint64(32), min(rl.MaxMemoryMB, 2048))
		}
		if rl.MaxCPUMilli > 0 {
			maxCPUMilli = max(uint32(100), min(rl.MaxCPUMilli, 4000))
		}
		if rl.MaxPids > 0 {
			maxPids = max(16, min(rl.MaxPids, 256))
		}
	}
	if globalCapMB >= 64 {
		capped := uint64(min(globalCapMB, 2048))
		if capped < maxMemMB {
			maxMemMB = capped
		}
	}
	goMemLimitMB := max(uint64(32), (maxMemMB*75)/100)
	return resolvedPluginLimits{
		maxOpenFiles: maxOpenFiles,
		maxMemMB:     maxMemMB,
		maxMemBytes:  maxMemMB * 1024 * 1024,
		maxCPUMilli:  maxCPUMilli,
		maxPids:      maxPids,
		goMemLimitMB: goMemLimitMB,
	}
}

func (m *Manager) startProcess(ctx context.Context, pluginID string) error {
	return m.startProcessWithTask(ctx, pluginID, nil)
}

func (m *Manager) startProcessWithTask(ctx context.Context, pluginID string, task *installTask) error {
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
	requireOutboundProxy := sandboxMeta == nil || sandboxMeta.RequireOutboundProxy

	m.mu.Lock()
	degradedOK := m.degradedApproved[pluginID]
	m.mu.Unlock()

	helperBin := m.resolveSandboxHelper()
	if err := m.validateSandboxLaunchPolicyFor(helperBin, degradedOK, isGoTestBinary()); err != nil {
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

	task.setStage("starting_proxy", "启动出站白名单代理", 25)
	task.log("info", "沙箱等级: %s，启动 UDS 出站代理（允许域名: %s）",
		m.sandboxHost.Level, strings.Join(p.Permissions.NetworkDomains, ", "))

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

	globalCapMB := 0
	if m.cfg != nil {
		globalCapMB = m.cfg.Get().PluginMaxMemoryMB
	}
	limits := resolvePluginResourceLimits(p.Permissions.ResourceLimits, globalCapMB)
	task.log("info", "资源上限: 内存 %d MB (GOMEMLIMIT=%dMiB) · CPU %dm · 进程 %d",
		limits.maxMemMB, limits.goMemLimitMB, limits.maxCPUMilli, limits.maxPids)

	cleanEnv := []string{
		"PATH=/usr/local/bin:/usr/bin:/bin",
		"YIJIE_PLUGIN_SOCKET=unix://" + sockPath,
		pluginv2.EnvOutboundProxySock + "=" + proxySock,
		fmt.Sprintf("GOMEMLIMIT=%dMiB", limits.goMemLimitMB),
	}

	task.setStage("spawning", "启动插件进程", 45)
	var cmd *exec.Cmd
	if helperBin != "" {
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
			MaxOpenFiles:   limits.maxOpenFiles,
			MaxMemBytes:    limits.maxMemBytes,
			MaxCPUMilli:    limits.maxCPUMilli,
			MaxPids:        limits.maxPids,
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
		task.log("info", "通过 sandbox-exec 启动沙箱进程（NetNS=%v, Landlock=%v, Seccomp=%v）",
			pol.EnableNetNS, pol.EnableLandlock, pol.EnableSeccomp)
	} else {
		if prlimitBin, pErr := exec.LookPath("prlimit"); pErr == nil {
			cmd = exec.Command(prlimitBin, "--nofile=1024", "--fsize=268435456", "--", p.BinaryPath, "--socket", "unix://"+sockPath)
		} else {
			cmd = exec.Command(p.BinaryPath, "--socket", "unix://"+sockPath)
		}
		cmd.Env = cleanEnv
		cmd.Dir = pluginDir
		cmd.SysProcAttr = pluginSysProcAttr()
		task.log("warn", "测试二进制环境未提供沙箱辅助入口，仅在测试进程内直接拉起插件二进制")
	}

	rp := &runningProc{
		proxy:   proxy,
		socket:  sockPath,
		sockDir: sockDir,
	}
	logWriter := newPluginLogWriter(rp, task)
	defer logWriter.detachTask()
	cmd.Stdout = logWriter
	cmd.Stderr = logWriter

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
	rp.cmd = cmd
	rp.waitCh = waitCh
	rp.cancelMon = cancelMon

	// Wait for unix socket and gRPC Handshake, aborting immediately if process exits early or Handshake rejects config.
	task.setStage("waiting_socket", "等待插件就绪", 60)
	task.log("info", "插件进程已启动 (PID %d)，等待 UDS 监听就绪…", cmd.Process.Pid)

	var client *pluginv2.Client
	earlyExit := false
	handshakeLogged := false
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case exitErr := <-waitCh:
			earlyExit = true
			time.Sleep(30 * time.Millisecond)
			summary := summarizeStartupErrorLog(rp)
			if summary != "" {
				err = fmt.Errorf("插件进程启动后立即退出 (%v): %s", exitErr, summary)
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
			if !handshakeLogged {
				handshakeLogged = true
				task.setStage("handshaking", "执行 gRPC 握手与能力校验", 80)
				task.log("info", "UDS 已就绪，正在执行 gRPC 握手…")
			}
			c, dErr := pluginv2.Dial("unix://" + sockPath)
			if dErr == nil {
				rem := time.Until(deadline)
				if rem > 5*time.Second {
					rem = 5 * time.Second
				}
				if rem < 500*time.Millisecond {
					rem = 500 * time.Millisecond
				}
				hCtx, hCancel := context.WithTimeout(ctx, rem)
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
					task.log("info", "握手成功：插件 %s v%s（能力: %s）", hsResp.PluginID, hsResp.PluginVersion, strings.Join(hsResp.Capabilities, ", "))
					client = c
					break
				}
				_ = c.Close()
				err = hErr
				// Short-circuit immediately when plugin process responded with an application/config error instead of retrying transport.
				if st, ok := status.FromError(hErr); ok && st.Code() != codes.Unavailable && st.Code() != codes.DeadlineExceeded {
					err = fmt.Errorf("插件握手失败: %s", st.Message())
					break
				}
			}
		}
		time.Sleep(80 * time.Millisecond)
	}

	if client == nil {
		cancelMon()
		if !earlyExit && cmd.Process != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			_ = cmd.Process.Kill()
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
			if summary := summarizeStartupErrorLog(rp); summary != "" {
				err = fmt.Errorf("插件握手超时: %s", summary)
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

func summarizeStartupErrorLog(rp *runningProc) string {
	if rp == nil {
		return ""
	}
	rp.logMu.Lock()
	defer rp.logMu.Unlock()
	keywords := []string{
		"sandbox-exec error:",
		"fatal error:",
		"panic:",
		"pthread_create",
		"exec format error",
		"no such file",
		"permission denied",
		"error",
		"failed",
	}
	for _, kw := range keywords {
		for _, raw := range rp.logs {
			line := strings.TrimSpace(telemetry.RedactURLsInText(raw))
			if line == "" {
				continue
			}
			if strings.Contains(strings.ToLower(line), kw) {
				return line
			}
		}
	}
	for i := len(rp.logs) - 1; i >= 0; i-- {
		line := strings.TrimSpace(telemetry.RedactURLsInText(rp.logs[i]))
		if line == "" || strings.HasPrefix(line, "gs ") || strings.HasPrefix(line, "fs ") || strings.HasPrefix(line, "cs ") {
			continue
		}
		return line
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
		string(newRaw), telemetry.RedactURLsInText(reason), now.Format(time.RFC3339Nano), pluginID)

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
		telemetry.RedactURLsInText(reason), m.now().UTC().Format(time.RFC3339Nano), pluginID)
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

// validateSandboxLaunchPolicy enforces production fail-closed sandbox guarantees before spawning any plugin binary.
func (m *Manager) validateSandboxLaunchPolicy(helperBin string, degradedOK bool) error {
	return m.validateSandboxLaunchPolicyFor(helperBin, degradedOK, false)
}

// validateSandboxLaunchPolicyFor 中 degradedOK 只豁免缺失的内核沙箱层（如 Landlock/NetNS），
// 绝不豁免空 helperBin 的裸 exec.Command 启动；仅单元测试进程允许 allowTestUnsandboxed=true 直启测试插件二进制。
func (m *Manager) validateSandboxLaunchPolicyFor(helperBin string, degradedOK, allowTestUnsandboxed bool) error {
	if m.sandboxHost.Level != sandbox.LevelStrict && !degradedOK {
		return fmt.Errorf("宿主机沙箱处于降级状态（%s）且插件未获准降级运行，拒绝启动", m.sandboxHost.Level)
	}
	if strings.TrimSpace(helperBin) == "" && !allowTestUnsandboxed {
		return errors.New("沙箱辅助执行入口 sandbox-exec 不可用，拒绝绕过 5 层沙箱裸启动插件进程")
	}
	return nil
}

func loadPluginManifest(pluginDir string) (*pluginv2.Manifest, error) {
	raw, err := os.ReadFile(filepath.Join(pluginDir, "manifest.json"))
	if err != nil {
		return nil, err
	}
	var m pluginv2.Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	return &m, nil
}

func loadPluginSandboxMeta(pluginDir string) *pluginv2.SandboxMeta {
	m, err := loadPluginManifest(pluginDir)
	if err != nil {
		return nil
	}
	return m.Sandbox
}

func loadPluginTransferSchemes(pluginDir string) []string {
	m, err := loadPluginManifest(pluginDir)
	if err != nil || len(m.TransferSchemes) == 0 {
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

func (m *Manager) isPluginConfigured(schema []pluginv2.ConfigField, encCfg string) bool {
	if len(schema) == 0 {
		return true
	}
	var cfgMap map[string]string
	if strings.TrimSpace(encCfg) != "" && m.cfg != nil {
		if plain, err := crypto.DecryptAESGCM(m.cfg.MasterKey(), encCfg); err == nil {
			_ = json.Unmarshal(plain, &cfgMap)
		}
	}
	hasRequired := false
	hasAuthMethod := false
	for _, f := range schema {
		if f.Required {
			hasRequired = true
		}
		if strings.TrimSpace(f.AuthMethod) != "" {
			hasAuthMethod = true
		}
	}
	if hasRequired {
		for _, f := range schema {
			if !f.Required {
				continue
			}
			val := strings.TrimSpace(cfgMap[f.Key])
			if val == "" {
				val = strings.TrimSpace(f.Default)
			}
			if val == "" {
				return false
			}
		}
		return true
	}
	if hasAuthMethod {
		for _, v := range cfgMap {
			if strings.TrimSpace(v) != "" {
				return true
			}
		}
		return false
	}
	return true
}

func (m *Manager) scanPluginRecord(scanner interface{ Scan(dest ...any) error }) (PluginRecord, error) {
	var (
		p                                    PluginRecord
		capsRaw, permsRaw, schemaRaw, encCfg string
		enabled, riskConfirmed, autoUpdate   int
	)
	if err := scanner.Scan(&p.ID, &p.Name, &p.Version, &p.ContractVersion, &capsRaw, &permsRaw, &schemaRaw, &encCfg, &p.BinaryPath, &p.Status, &enabled, &riskConfirmed, &autoUpdate, &p.LastError, &p.InstalledAt, &p.UpdatedAt); err != nil {
		return PluginRecord{}, err
	}
	_ = json.Unmarshal([]byte(capsRaw), &p.Capabilities)
	_ = json.Unmarshal([]byte(permsRaw), &p.Permissions)
	_ = json.Unmarshal([]byte(schemaRaw), &p.ConfigSchema)
	p.Enabled = enabled != 0
	p.Configured = m.isPluginConfigured(p.ConfigSchema, encCfg)
	p.RiskConfirmed = riskConfirmed != 0
	p.AutoUpdate = autoUpdate != 0
	p.TransferSchemes = loadPluginTransferSchemes(filepath.Dir(p.BinaryPath))
	return p, nil
}

func (m *Manager) GetPlugin(ctx context.Context, id string) (*PluginRecord, error) {
	row := m.db.QueryRowContext(ctx, `
		SELECT id, name, version, contract_version, capabilities_json, permissions_json, config_schema_json, encrypted_config, binary_path, status, enabled, risk_confirmed, auto_update, last_error, installed_at, updated_at
		FROM plugins WHERE id = ?
	`, id)
	p, err := m.scanPluginRecord(row)
	if err != nil {
		return nil, err
	}
	return &p, nil
}

func (m *Manager) ListPlugins(ctx context.Context) ([]PluginRecord, error) {
	rows, err := m.db.QueryContext(ctx, `
		SELECT id, name, version, contract_version, capabilities_json, permissions_json, config_schema_json, encrypted_config, binary_path, status, enabled, risk_confirmed, auto_update, last_error, installed_at, updated_at
		FROM plugins WHERE status != 'uninstalled' ORDER BY installed_at ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PluginRecord
	for rows.Next() {
		if p, err := m.scanPluginRecord(rows); err == nil {
			out = append(out, p)
		}
	}
	return out, rows.Err()
}

// SetAutoUpdate updates the independent auto-update preference for one installed plugin.
func (m *Manager) SetAutoUpdate(ctx context.Context, pluginID string, enabled bool) error {
	targetID := strings.TrimSpace(pluginID)
	if targetID == "" {
		return errors.New("缺少插件 ID")
	}
	val := 0
	if enabled {
		val = 1
	}
	now := m.now().UTC().Format(time.RFC3339Nano)
	res, err := m.db.ExecContext(ctx, `
		UPDATE plugins SET auto_update = ?, updated_at = ?
		WHERE id = ? AND status != 'uninstalled'
	`, val, now, targetID)
	if err != nil {
		return err
	}
	if n, rErr := res.RowsAffected(); rErr == nil && n == 0 {
		return fmt.Errorf("插件 %q 不存在", targetID)
	}
	return nil
}

type pluginLogWriter struct {
	rp   *runningProc
	mu   sync.Mutex
	buf  []byte
	task *installTask
}

func newPluginLogWriter(rp *runningProc, task *installTask) *pluginLogWriter {
	return &pluginLogWriter{rp: rp, task: task}
}

func (w *pluginLogWriter) detachTask() {
	w.mu.Lock()
	var rem string
	if len(w.buf) > 0 {
		rem = strings.TrimRight(string(w.buf), "\r\n")
		w.buf = nil
	}
	task := w.task
	w.task = nil
	w.mu.Unlock()
	if rem != "" {
		w.recordLine(rem, task)
	}
}

func (w *pluginLogWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	w.mu.Lock()
	w.buf = append(w.buf, p...)
	var lines []string
	for {
		idx := bytes.IndexByte(w.buf, '\n')
		if idx < 0 {
			break
		}
		line := strings.TrimRight(string(w.buf[:idx]), "\r")
		w.buf = w.buf[idx+1:]
		lines = append(lines, line)
	}
	if len(w.buf) > 4096 {
		lines = append(lines, string(w.buf))
		w.buf = nil
	}
	task := w.task
	w.mu.Unlock()

	for _, line := range lines {
		w.recordLine(line, task)
	}
	return len(p), nil
}

func (w *pluginLogWriter) recordLine(line string, task *installTask) {
	// 凭据红线：插件 stdout/stderr 在进入内存缓冲、安装任务日志前统一脱敏。
	line = telemetry.RedactURLsInText(line)
	if w.rp != nil {
		w.rp.logMu.Lock()
		w.rp.logs = append(w.rp.logs, line)
		if len(w.rp.logs) > maxLogLines {
			w.rp.logs = w.rp.logs[len(w.rp.logs)-maxLogLines:]
		}
		w.rp.logMu.Unlock()
	}
	if task != nil && strings.TrimSpace(line) != "" {
		task.log("info", "[插件] %s", line)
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
		return nil, sanitizeRPCError(err)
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
		return nil, sanitizeRPCError(err)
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
		return nil, sanitizeRPCError(err)
	}
	return resp, nil
}

// --- Storage Slot (yijie.plugin.v2.StoragePlugin) ---

// SetRateBudget attaches the shared per-provider RateBudget so every storage
// and resolver RPC entry point is paced against cloud risk-control (R-M14).
func (m *Manager) SetRateBudget(rb *kernel.RateBudget) {
	m.mu.Lock()
	m.rateBudget = rb
	m.mu.Unlock()
}

func (m *Manager) getRateBudget() *kernel.RateBudget {
	m.mu.Lock()
	rb := m.rateBudget
	m.mu.Unlock()
	return rb
}

// marketplaceWaitCap bounds blocking budget waits for interactive RPC entries.
const marketplaceWaitCap = 10 * time.Second

// waitRateBudget blocks (bounded) until a request token for pluginID is
// available. Storage RPCs go through here so sync, playback resolution and
// manual browsing all share one pacing choke point (R-M14).
// sanitizeRPCError strips credentials/URLs from plugin RPC errors while preserving
// the structured kernel.ErrRateLimited sentinel for risk-control/rate-limit errors (R-G05/R-G09).
func sanitizeRPCError(err error) error {
	if err == nil {
		return nil
	}
	msg := telemetry.RedactURLsInText(err.Error())
	if isRateLimitError(err) {
		return fmt.Errorf("%w: %s", kernel.ErrRateLimited, msg)
	}
	return errors.New(msg)
}

// ErrRateBudgetWaitTimeout indicates that a local per-plugin pacing queue wait
// exceeded its deadline without contacting upstream. It is intentionally distinct
// from kernel.ErrRateLimited so callers do not escalate local queueing into a
// global 15m~24h upstream risk-control circuit breaker.
var ErrRateBudgetWaitTimeout = errors.New("pluginmgr: local pacing queue wait timed out")

func (m *Manager) waitRateBudget(ctx context.Context, pluginID string) error {
	rb := m.getRateBudget()
	if rb == nil || strings.TrimSpace(pluginID) == "" {
		return nil
	}
	wctx := ctx
	var cancel context.CancelFunc
	if _, ok := ctx.Deadline(); !ok {
		wctx, cancel = context.WithTimeout(ctx, marketplaceWaitCap)
		defer cancel()
	}
	if err := rb.Wait(wctx, pluginID); err != nil {
		// Preserve caller cancellation as a plain context error so manual aborts
		// are never misclassified as upstream risk-control / rate limiting.
		if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return err
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return fmt.Errorf("%w: plugin %s (%w)", ErrRateBudgetWaitTimeout, pluginID, context.DeadlineExceeded)
		}
		return err
	}
	return nil
}

// allowRateBudget consumes one token without blocking; returns a
// kernel.ErrRateLimited error when the provider is paced or cooling down.
func (m *Manager) allowRateBudget(pluginID string) error {
	rb := m.getRateBudget()
	if rb == nil || strings.TrimSpace(pluginID) == "" {
		return nil
	}
	if ok, retryAfter := rb.Allow(pluginID); !ok {
		return fmt.Errorf("%w: plugin %s rate limited, retry after %s", kernel.ErrRateLimited, pluginID, retryAfter)
	}
	return nil
}

// recordRateBudgetSuccess clears accumulated rate-limit backoff/failures for pluginID
// after a successful upstream RPC.
func (m *Manager) recordRateBudgetSuccess(pluginID string) {
	rb := m.getRateBudget()
	if rb == nil || strings.TrimSpace(pluginID) == "" {
		return
	}
	rb.RecordSuccess(pluginID)
}

func (m *Manager) ListDir(ctx context.Context, pluginID string, req pluginv2.ListDirRequest) (*pluginv2.ListDirResponse, error) {
	cli, err := m.requireRunningCapability(ctx, pluginID, pluginv2.CapabilityStorage)
	if err != nil {
		return nil, err
	}
	if err := m.waitRateBudget(ctx, pluginID); err != nil {
		return nil, err
	}
	start := time.Now()
	resp, err := cli.ListDir(ctx, req)
	m.RecordPluginCall(ctx, pluginID, pluginv2.CapabilityStorage, "ListDir", err == nil, time.Since(start))
	if err != nil {
		return nil, sanitizeRPCError(err)
	}
	return resp, nil
}

func (m *Manager) WatchChanges(ctx context.Context, pluginID string, req pluginv2.WatchChangesRequest) (*pluginv2.WatchChangesResponse, error) {
	cli, err := m.requireRunningCapability(ctx, pluginID, pluginv2.CapabilityStorage)
	if err != nil {
		return nil, err
	}
	if err := m.waitRateBudget(ctx, pluginID); err != nil {
		return nil, err
	}
	start := time.Now()
	resp, err := cli.WatchChanges(ctx, req)
	m.RecordPluginCall(ctx, pluginID, pluginv2.CapabilityStorage, "WatchChanges", err == nil, time.Since(start))
	if err != nil {
		return nil, sanitizeRPCError(err)
	}
	return resp, nil
}

func (m *Manager) ResolveStream(ctx context.Context, pluginID string, req pluginv2.ResolveStreamRequest) (*pluginv2.ResolveStreamResponse, error) {
	cli, err := m.requireRunningCapability(ctx, pluginID, pluginv2.CapabilityStorage)
	if err != nil {
		return nil, err
	}
	if err := m.waitRateBudget(ctx, pluginID); err != nil {
		return nil, err
	}
	start := time.Now()
	resp, err := cli.ResolveStream(ctx, req)
	m.RecordPluginCall(ctx, pluginID, pluginv2.CapabilityStorage, "ResolveStream", err == nil, time.Since(start))
	if err != nil {
		return nil, sanitizeRPCError(err)
	}
	return resp, nil
}

// --- Resolver Slot (yijie.plugin.v2.ResolverPlugin) ---

func (m *Manager) ResolveCandidates(ctx context.Context, pluginID string, req pluginv2.ResolveCandidatesRequest) (*pluginv2.ResolveCandidatesResponse, error) {
	cli, err := m.requireRunningCapability(ctx, pluginID, pluginv2.CapabilityResolver)
	if err != nil {
		return nil, err
	}
	// R-M14: resolver fan-out previously bypassed the RateBudget entirely.
	// Non-blocking admission keeps search interactive while stormy
	// subscription re-resolves get paced and surfaced as ErrRateLimited.
	if err := m.allowRateBudget(pluginID); err != nil {
		return nil, err
	}
	start := time.Now()
	resp, err := cli.ResolveCandidates(ctx, req)
	m.RecordPluginCall(ctx, pluginID, pluginv2.CapabilityResolver, "ResolveCandidates", err == nil, time.Since(start))
	if err != nil {
		return nil, sanitizeRPCError(err)
	}
	// A successful resolver call must clear cumulative failure counter so
	// ConsecutiveFailures does not grow forever across intermittent 429s.
	m.recordRateBudgetSuccess(pluginID)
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
		return nil, sanitizeRPCError(err)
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
		return nil, sanitizeRPCError(err)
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
		return nil, sanitizeRPCError(err)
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
		return nil, sanitizeRPCError(err)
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
		return nil, sanitizeRPCError(err)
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
