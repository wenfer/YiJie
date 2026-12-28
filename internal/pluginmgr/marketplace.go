package pluginmgr

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"yijie/internal/config"
	"yijie/internal/delivery"
	"yijie/sdk/pluginv2"
)

const (
	marketplaceCacheTTL        = 5 * time.Minute
	maxMarketplaceIndexBytes   = 4 << 20
	maxMarketplaceArchiveBytes = 256 << 20
	defaultMarketReadStallTime = 25 * time.Second
	defaultMarketAsyncTimeout  = 3 * time.Minute
)

type Registry struct {
	SchemaVersion int              `json:"schema_version"`
	GeneratedAt   string           `json:"generated_at"`
	Release       string           `json:"release"`
	Plugins       []RegistryPlugin `json:"plugins"`
}

type RegistryPlugin struct {
	ID              string                   `json:"id"`
	Name            string                   `json:"name"`
	Version         string                   `json:"version"`
	ContractVersion string                   `json:"contract_version"`
	Description     string                   `json:"description,omitempty"`
	Category        string                   `json:"category,omitempty"`
	Capabilities    []string                 `json:"capabilities"`
	TransferSchemes []string                 `json:"transfer_schemes,omitempty"`
	Homepage        string                   `json:"homepage,omitempty"`
	Assets          map[string]RegistryAsset `json:"assets"`
}

type RegistryAsset struct {
	URL       string `json:"url"`
	SHA256    string `json:"sha256"`
	Size      int64  `json:"size"`
	Signature string `json:"signature,omitempty"` // Ed25519 release signature over the asset SHA256
}

type MarketplaceSource struct {
	RegistryURL        string `json:"registry_url"`
	CustomRegistryURL  string `json:"custom_registry_url"`
	DefaultRegistryURL string `json:"default_registry_url"`
	MirrorPrefix       string `json:"mirror_prefix"`
}

type MarketplaceItem struct {
	ID               string   `json:"id"`
	Name             string   `json:"name"`
	Version          string   `json:"version"`
	ContractVersion  string   `json:"contract_version"`
	Description      string   `json:"description,omitempty"`
	Category         string   `json:"category,omitempty"`
	Capabilities     []string `json:"capabilities"`
	TransferSchemes  []string `json:"transfer_schemes,omitempty"`
	Homepage         string   `json:"homepage,omitempty"`
	Platform         string   `json:"platform"`
	Compatible       bool     `json:"compatible"`
	AssetSize        int64    `json:"asset_size,omitempty"`
	InstalledVersion string   `json:"installed_version,omitempty"`
	State            string   `json:"state"` // not_installed | update_available | installed
}

type MarketplaceResponse struct {
	Source      MarketplaceSource `json:"source"`
	Platform    string            `json:"platform"`
	Release     string            `json:"release,omitempty"`
	GeneratedAt string            `json:"generated_at,omitempty"`
	FetchedAt   string            `json:"fetched_at"`
	Items       []MarketplaceItem `json:"items"`
}

type marketplaceCacheEntry struct {
	registryURL  string
	mirrorPrefix string
	fetchedAt    time.Time
	registry     Registry
}

var githubMirrorHosts = map[string]bool{
	"github.com":                           true,
	"raw.githubusercontent.com":            true,
	"objects.githubusercontent.com":        true,
	"release-assets.githubusercontent.com": true,
	"codeload.github.com":                  true,
}

func (m *Manager) currentPlatform() string {
	if p := strings.TrimSpace(m.marketPlatform); p != "" {
		return p
	}
	return runtime.GOOS + "/" + runtime.GOARCH
}

func (m *Manager) newMarketplaceGuard() *delivery.Guard {
	return delivery.NewGuard(delivery.GuardOptions{
		AllowedLANHosts: func() []string {
			if m.cfg == nil {
				return nil
			}
			return m.cfg.Get().AllowedLANHosts
		},
		ProxyURL: func() string {
			if m.cfg == nil {
				return ""
			}
			return m.cfg.Get().ScrapeProxyURL
		},
		DialTimeout:           10 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 20 * time.Second,
		MaxRedirects:          8,
	})
}

func (m *Manager) marketplaceHTTPClient(guard *delivery.Guard, timeout time.Duration) *http.Client {
	var cli *http.Client
	if m.marketHTTPClient != nil {
		cp := *m.marketHTTPClient
		cli = &cp
	} else {
		cli = guard.HTTPClient(timeout)
	}
	baseCheck := cli.CheckRedirect
	cli.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if baseCheck != nil {
			if err := baseCheck(req, via); err != nil {
				return err
			}
		} else if len(via) >= 8 {
			return errors.New("重定向次数过多")
		}
		if err := validateMarketHTTPSURL(guard, req.URL.String()); err != nil {
			return err
		}
		if len(via) > 0 {
			origHost := via[0].URL.Host
			prevHost := via[len(via)-1].URL.Host
			if !strings.EqualFold(req.URL.Host, origHost) || !strings.EqualFold(req.URL.Host, prevHost) {
				delivery.StripSensitiveHeaders(req.Header)
			}
		}
		return nil
	}
	return cli
}

func (m *Manager) marketplaceDownloadClient(guard *delivery.Guard, mirrorPrefix string, timeout time.Duration) *http.Client {
	if m.marketHTTPClient != nil {
		return m.marketHTTPClient
	}
	cli := guard.HTTPClient(timeout)
	baseCheck := cli.CheckRedirect
	trimmedMirror := strings.TrimSpace(mirrorPrefix)
	cli.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if baseCheck != nil {
			if err := baseCheck(req, via); err != nil {
				return err
			}
		} else if len(via) >= 8 {
			return errors.New("重定向次数过多")
		}
		if err := validateMarketHTTPSURL(guard, req.URL.String()); err != nil {
			return err
		}
		if len(via) > 0 {
			origHost := via[0].URL.Host
			prevHost := via[len(via)-1].URL.Host
			if !strings.EqualFold(req.URL.Host, origHost) || !strings.EqualFold(req.URL.Host, prevHost) {
				delivery.StripSensitiveHeaders(req.Header)
			}
		}
		if trimmedMirror != "" {
			rewritten := applyMirrorPrefix(req.URL.String(), trimmedMirror)
			if rewritten != req.URL.String() {
				u, err := url.Parse(rewritten)
				if err != nil {
					return err
				}
				if err := validateMarketHTTPSURL(guard, u.String()); err != nil {
					return err
				}
				req.URL = u
				req.Host = u.Host
			}
		}
		return nil
	}
	return cli
}

func (m *Manager) effectiveMarketplaceConfig() (registryURL, customURL, mirrorPrefix string) {
	if m.cfg != nil {
		snap := m.cfg.Get()
		customURL = strings.TrimSpace(snap.PluginRegistryURL)
		mirrorPrefix = strings.TrimSpace(snap.PluginMirrorPrefix)
	}
	registryURL = customURL
	if registryURL == "" {
		registryURL = config.DefaultPluginRegistryURL
	}
	return registryURL, customURL, mirrorPrefix
}

// GetMarketplaceSource returns the effective and custom marketplace source configuration.
func (m *Manager) GetMarketplaceSource() MarketplaceSource {
	regURL, customURL, mirror := m.effectiveMarketplaceConfig()
	return MarketplaceSource{
		RegistryURL:        regURL,
		CustomRegistryURL:  customURL,
		DefaultRegistryURL: config.DefaultPluginRegistryURL,
		MirrorPrefix:       mirror,
	}
}

// InvalidateMarketplaceCache clears the in-memory marketplace registry cache.
func (m *Manager) InvalidateMarketplaceCache() {
	m.marketMu.Lock()
	m.marketCache = nil
	m.marketMu.Unlock()
}

// UpdateMarketplaceSource validates and saves the custom marketplace index URL and mirror prefix.
func (m *Manager) UpdateMarketplaceSource(registryURL, mirrorPrefix string) error {
	if m.cfg == nil {
		return errors.New("配置管理器未初始化")
	}
	reg := strings.TrimSpace(registryURL)
	mirror := strings.TrimSpace(mirrorPrefix)
	guard := m.newMarketplaceGuard()
	if reg != "" {
		if err := validateMarketHTTPSURL(guard, reg); err != nil {
			return fmt.Errorf("无效的市场索引地址: %w", err)
		}
	}
	if mirror != "" {
		if err := validateMarketHTTPSURL(guard, mirror); err != nil {
			return fmt.Errorf("无效的下载加速前缀: %w", err)
		}
	}
	if err := m.cfg.Update(func(c *config.Config) error {
		c.PluginRegistryURL = reg
		c.PluginMirrorPrefix = mirror
		return nil
	}); err != nil {
		return err
	}
	m.InvalidateMarketplaceCache()
	return nil
}

// ListMarketplace returns marketplace plugins merged with local installation state.
func (m *Manager) ListMarketplace(ctx context.Context, forceRefresh bool) (*MarketplaceResponse, error) {
	regURL, customURL, mirror := m.effectiveMarketplaceConfig()
	guard := m.newMarketplaceGuard()

	var (
		reg       Registry
		fetchedAt time.Time
		hit       bool
	)
	if !forceRefresh {
		m.marketMu.Lock()
		if m.marketCache != nil &&
			m.marketCache.registryURL == regURL &&
			m.marketCache.mirrorPrefix == mirror &&
			m.now().Sub(m.marketCache.fetchedAt) < marketplaceCacheTTL {
			reg = m.marketCache.registry
			fetchedAt = m.marketCache.fetchedAt
			hit = true
		}
		m.marketMu.Unlock()
	}

	if !hit {
		fetched, err := m.fetchRegistry(ctx, guard, regURL, mirror)
		if err != nil {
			return nil, err
		}
		reg = fetched
		fetchedAt = m.now().UTC()
		curURL, _, curMirror := m.effectiveMarketplaceConfig()
		if curURL == regURL && curMirror == mirror {
			m.marketMu.Lock()
			m.marketCache = &marketplaceCacheEntry{
				registryURL:  regURL,
				mirrorPrefix: mirror,
				fetchedAt:    fetchedAt,
				registry:     reg,
			}
			m.marketMu.Unlock()
		}
	}

	installedList, err := m.ListPlugins(ctx)
	if err != nil {
		return nil, err
	}
	installedByID := make(map[string]PluginRecord, len(installedList))
	for _, rec := range installedList {
		installedByID[rec.ID] = rec
	}

	platform := m.currentPlatform()
	items := make([]MarketplaceItem, 0, len(reg.Plugins))
	for _, p := range reg.Plugins {
		if strings.TrimSpace(p.ContractVersion) != pluginv2.ContractVersion {
			continue
		}
		if strings.TrimSpace(p.ID) == "" || strings.TrimSpace(p.Name) == "" {
			continue
		}

		asset, compatible, _ := resolveCompatibleAsset(guard, m.marketplacePublicKey(), p, regURL, mirror, platform)
		state := "not_installed"
		installedVer := ""
		if rec, ok := installedByID[p.ID]; ok {
			installedVer = rec.Version
			if compareVersion(p.Version, rec.Version) > 0 {
				state = "update_available"
			} else {
				state = "installed"
			}
		}

		var assetSize int64
		if compatible {
			assetSize = asset.Size
		}

		items = append(items, MarketplaceItem{
			ID:               p.ID,
			Name:             p.Name,
			Version:          p.Version,
			ContractVersion:  p.ContractVersion,
			Description:      p.Description,
			Category:         resolvePluginCategory(p.Category, p.Capabilities),
			Capabilities:     append([]string(nil), p.Capabilities...),
			TransferSchemes:  append([]string(nil), p.TransferSchemes...),
			Homepage:         p.Homepage,
			Platform:         platform,
			Compatible:       compatible,
			AssetSize:        assetSize,
			InstalledVersion: installedVer,
			State:            state,
		})
	}

	return &MarketplaceResponse{
		Source: MarketplaceSource{
			RegistryURL:        regURL,
			CustomRegistryURL:  customURL,
			DefaultRegistryURL: config.DefaultPluginRegistryURL,
			MirrorPrefix:       mirror,
		},
		Platform:    platform,
		Release:     reg.Release,
		GeneratedAt: reg.GeneratedAt,
		FetchedAt:   fetchedAt.UTC().Format(time.RFC3339),
		Items:       items,
	}, nil
}

// InstallFromMarketplace downloads, verifies SHA256 and Ed25519 release signature, and installs
// or upgrades a plugin from the marketplace. Permission escalation requires explicit confirmation.
func (m *Manager) InstallFromMarketplace(ctx context.Context, pluginID string) (*PluginRecord, error) {
	return m.installFromMarketplaceWithTask(ctx, pluginID, nil, false, "")
}

// InstallFromMarketplaceWithConfirmation upgrades a plugin with a single-use confirmation token
// obtained from PreviewMarketplaceUpgrade when the new version expands sandbox permissions.
func (m *Manager) InstallFromMarketplaceWithConfirmation(ctx context.Context, pluginID, confirmToken string) (*PluginRecord, error) {
	return m.installFromMarketplaceWithTask(ctx, pluginID, nil, false, confirmToken)
}

func (m *Manager) installFromMarketplaceWithTask(ctx context.Context, pluginID string, task *installTask, autoUpdate bool, confirmToken string) (*PluginRecord, error) {
	targetID := strings.TrimSpace(pluginID)
	if targetID == "" {
		return nil, errors.New("缺少插件 ID")
	}

	m.marketMu.Lock()
	if m.marketInstalling[targetID] {
		m.marketMu.Unlock()
		return nil, fmt.Errorf("插件 %q 正在安装或升级中，请勿重复操作", targetID)
	}
	m.marketInstalling[targetID] = true
	m.marketMu.Unlock()
	defer func() {
		m.marketMu.Lock()
		delete(m.marketInstalling, targetID)
		m.marketMu.Unlock()
	}()

	platform := m.currentPlatform()
	task.setStage("fetching_index", "获取插件市场索引", 6)
	task.log("info", "目标平台: %s，正在查询插件市场索引…", platform)
	if _, err := m.ListMarketplace(ctx, false); err != nil {
		return nil, err
	}

	regURL, _, mirror := m.effectiveMarketplaceConfig()
	targetPlugin, found := m.findCachedPlugin(targetID, regURL, mirror)
	if !found {
		task.log("info", "本地索引缓存未命中，正在强制刷新插件市场索引…")
		if _, err := m.ListMarketplace(ctx, true); err != nil {
			return nil, err
		}
		regURL, _, mirror = m.effectiveMarketplaceConfig()
		targetPlugin, found = m.findCachedPlugin(targetID, regURL, mirror)
		if !found {
			return nil, fmt.Errorf("插件市场中未找到插件 %q", targetID)
		}
	}

	guard := m.newMarketplaceGuard()
	asset, compatible, downloadURL := resolveCompatibleAsset(guard, m.marketplacePublicKey(), targetPlugin, regURL, mirror, platform)
	if !compatible {
		return nil, fmt.Errorf("插件 %q 暂不支持当前平台 %s 或安装包元数据/独立签名无效", targetID, platform)
	}
	ext := archiveExtFromURL(downloadURL)
	if ext == "" {
		return nil, fmt.Errorf("不支持的插件包格式: %s", downloadURL)
	}

	existing, getErr := m.GetPlugin(ctx, targetID)
	isUpgrade := getErr == nil && existing != nil && existing.Status != "uninstalled"
	action := "install"
	if isUpgrade {
		action = "upgrade"
	}
	task.setMeta(targetID, targetPlugin.Name, targetPlugin.Version, action)
	if asset.Size > 0 {
		task.updateTransfer(0, asset.Size, 0, 8)
		task.log("info", "已定位插件 %s (%s) v%s，包大小 %s", targetPlugin.Name, targetID, targetPlugin.Version, formatByteSize(asset.Size))
	} else {
		task.log("info", "已定位插件 %s (%s) v%s", targetPlugin.Name, targetID, targetPlugin.Version)
	}
	if strings.TrimSpace(mirror) != "" {
		task.log("info", "已启用下载加速前缀")
	}
	task.log("info", "开始下载安装包: %s", downloadURL)

	tmpPath, err := m.downloadAndVerifyAssetWithTask(ctx, guard, downloadURL, mirror, ext, asset.SHA256, asset.Signature, asset.Size, task)
	if err != nil {
		return nil, err
	}
	defer os.Remove(tmpPath)

	if isUpgrade {
		if err := m.upgradeFromArchiveWithTask(ctx, targetID, tmpPath, task, upgradeOptions{
			blockPermissionEscalation:     autoUpdate,
			restoreOldOnRollback:          autoUpdate,
			requirePermissionConfirmation: !autoUpdate,
			expectedAssetSHA:              asset.SHA256,
			confirmToken:                  confirmToken,
		}); err != nil {
			return nil, err
		}
		return m.GetPlugin(ctx, targetID)
	}
	return m.installFromArchiveWithExpectedIDAndTask(ctx, tmpPath, targetID, task)
}

// StartInstallFromMarketplaceAsync launches an asynchronous marketplace plugin install/upgrade
// insulated from client/reverse-proxy request timeouts and tracks its progress and logs in memory.
func (m *Manager) StartInstallFromMarketplaceAsync(pluginID string) (MarketplaceInstallState, error) {
	return m.StartInstallFromMarketplaceAsyncWithConfirmation(pluginID, "")
}

// StartInstallFromMarketplaceAsyncWithConfirmation additionally accepts the single-use
// permission escalation confirmation token from PreviewMarketplaceUpgrade.
func (m *Manager) StartInstallFromMarketplaceAsyncWithConfirmation(pluginID, confirmToken string) (MarketplaceInstallState, error) {
	targetID := strings.TrimSpace(pluginID)
	if targetID == "" {
		return MarketplaceInstallState{}, errors.New("缺少插件 ID")
	}

	m.marketMu.Lock()
	if curTaskID := m.marketInstallTaskID[targetID]; curTaskID != "" {
		if curTask := m.installTasks[curTaskID]; curTask != nil {
			cur := curTask.snapshot()
			if cur.Status == "running" {
				m.marketMu.Unlock()
				return cur, fmt.Errorf("插件 %q 正在安装或升级中，请勿重复操作", targetID)
			}
		}
	}
	if m.marketInstalling[targetID] {
		m.marketMu.Unlock()
		return MarketplaceInstallState{PluginID: targetID, Status: "running", UpdatedAt: m.now().UTC().Format(time.RFC3339Nano)}, fmt.Errorf("插件 %q 正在安装或升级中，请勿重复操作", targetID)
	}

	pluginName := targetID
	pluginVer := ""
	if m.marketCache != nil {
		for _, p := range m.marketCache.registry.Plugins {
			if p.ID == targetID {
				if strings.TrimSpace(p.Name) != "" {
					pluginName = p.Name
				}
				pluginVer = p.Version
				break
			}
		}
	}

	task := m.newInstallTaskLocked(targetID, pluginName, "marketplace", "install")
	m.marketInstallTaskID[targetID] = task.state.TaskID
	m.marketMu.Unlock()

	if pluginVer != "" {
		task.setMeta(targetID, pluginName, pluginVer, "install")
	}
	task.log("info", "已创建安装任务，准备从插件市场安装 %s", pluginName)

	go func() {
		bgCtx, cancel := context.WithTimeout(context.Background(), defaultMarketAsyncTimeout)
		defer cancel()
		rec, err := m.installFromMarketplaceWithTask(bgCtx, targetID, task, false, confirmToken)
		if err != nil {
			task.fail(err)
			return
		}
		task.complete(rec)
	}()

	return task.snapshot(), nil
}

// GetMarketplaceInstallState returns the latest async marketplace installation state for pluginID.
func (m *Manager) GetMarketplaceInstallState(pluginID string) (MarketplaceInstallState, bool) {
	targetID := strings.TrimSpace(pluginID)
	m.marketMu.Lock()
	taskID := m.marketInstallTaskID[targetID]
	var task *installTask
	if taskID != "" {
		task = m.installTasks[taskID]
	}
	m.marketMu.Unlock()
	if task == nil {
		return MarketplaceInstallState{}, false
	}
	return task.snapshot(), true
}

// AutoUpdateSummary reports the outcome of a plugin auto-update check cycle.
type AutoUpdateSummary struct {
	Checked int               `json:"checked"`
	Updated []string          `json:"updated,omitempty"`
	Skipped []string          `json:"skipped,omitempty"`
	Failed  map[string]string `json:"failed,omitempty"`
}

// CheckAndAutoUpdate checks the marketplace on a unified schedule and upgrades only installed plugins with auto_update enabled.
func (m *Manager) CheckAndAutoUpdate(ctx context.Context, force bool) (AutoUpdateSummary, error) {
	var summary AutoUpdateSummary
	if m == nil || m.cfg == nil {
		return summary, nil
	}
	snap := m.cfg.Get()
	intervalHours := snap.PluginUpdateCheckIntervalHours
	if !force && intervalHours <= 0 {
		return summary, nil
	}
	if intervalHours <= 0 {
		intervalHours = 24
	}
	interval := time.Duration(intervalHours) * time.Hour

	m.marketMu.Lock()
	if m.autoUpdating {
		m.marketMu.Unlock()
		return summary, nil
	}
	if !force && !m.lastAutoUpdateCheck.IsZero() && m.now().Sub(m.lastAutoUpdateCheck) < interval {
		m.marketMu.Unlock()
		return summary, nil
	}
	m.autoUpdating = true
	m.marketMu.Unlock()
	defer func() {
		m.marketMu.Lock()
		m.autoUpdating = false
		m.marketMu.Unlock()
	}()

	resp, err := m.ListMarketplace(ctx, true)
	if err != nil {
		return summary, err
	}

	m.marketMu.Lock()
	m.lastAutoUpdateCheck = m.now()
	m.marketMu.Unlock()

	installed, err := m.ListPlugins(ctx)
	if err != nil {
		return summary, err
	}
	autoUpdateByID := make(map[string]bool, len(installed))
	for _, p := range installed {
		autoUpdateByID[p.ID] = p.AutoUpdate
	}

	for _, item := range resp.Items {
		if item.State != "update_available" || !item.Compatible {
			continue
		}
		summary.Checked++
		if !autoUpdateByID[item.ID] {
			summary.Skipped = append(summary.Skipped, item.ID)
			continue
		}

		m.marketMu.Lock()
		busy := m.marketInstalling[item.ID]
		m.marketMu.Unlock()
		if busy {
			summary.Skipped = append(summary.Skipped, item.ID)
			continue
		}
		if ctx.Err() != nil {
			break
		}

		if _, err := m.installFromMarketplaceWithTask(ctx, item.ID, nil, true, ""); err != nil {
			if summary.Failed == nil {
				summary.Failed = make(map[string]string)
			}
			summary.Failed[item.ID] = err.Error()
			if m.logger != nil {
				m.logger.Warn("plugin auto-update failed", "plugin_id", item.ID, "target_version", item.Version, "err", err.Error())
			}
			continue
		}
		summary.Updated = append(summary.Updated, item.ID)
	}

	if m.events != nil && (len(summary.Updated) > 0 || len(summary.Failed) > 0) {
		m.events.RecordEvent(ctx, "plugin_auto_update", map[string]any{
			"checked": summary.Checked,
			"updated": summary.Updated,
			"skipped": summary.Skipped,
			"failed":  summary.Failed,
		})
	}
	if len(summary.Failed) > 0 {
		return summary, fmt.Errorf("部分插件自动更新失败: %d/%d", len(summary.Failed), summary.Checked)
	}
	return summary, nil
}

func (m *Manager) findCachedPlugin(pluginID, regURL, mirror string) (RegistryPlugin, bool) {
	m.marketMu.Lock()
	defer m.marketMu.Unlock()
	if m.marketCache == nil || m.marketCache.registryURL != regURL || m.marketCache.mirrorPrefix != mirror {
		return RegistryPlugin{}, false
	}
	for _, p := range m.marketCache.registry.Plugins {
		if p.ID == pluginID && strings.TrimSpace(p.ContractVersion) == pluginv2.ContractVersion {
			return p, true
		}
	}
	return RegistryPlugin{}, false
}

func (m *Manager) fetchRegistry(ctx context.Context, guard *delivery.Guard, regURL, mirrorPrefix string) (Registry, error) {
	// R-M02: the index and its detached signature ALWAYS come from the trusted origin URL;
	// mirrorPrefix is strictly limited to final release asset downloads.
	_ = mirrorPrefix
	fetchURL := strings.TrimSpace(regURL)
	if err := validateMarketHTTPSURL(guard, fetchURL); err != nil {
		return Registry{}, fmt.Errorf("无效的市场索引地址: %w", err)
	}
	sigURL := marketplaceIndexSignatureURL(fetchURL)
	if err := validateMarketHTTPSURL(guard, sigURL); err != nil {
		return Registry{}, fmt.Errorf("无效的市场索引签名地址: %w", err)
	}

	client := m.marketplaceHTTPClient(guard, 30*time.Second)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fetchURL, nil)
	if err != nil {
		return Registry{}, fmt.Errorf("构造市场索引请求失败: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "YiJie/"+config.AppVersion)
	resp, err := client.Do(req)
	if err != nil {
		return Registry{}, fmt.Errorf("拉取插件市场索引失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Registry{}, fmt.Errorf("拉取插件市场索引失败（HTTP %d）", resp.StatusCode)
	}
	if resp.Request != nil && resp.Request.URL != nil {
		if err := validateMarketHTTPSURL(guard, resp.Request.URL.String()); err != nil {
			return Registry{}, fmt.Errorf("市场索引重定向目标不安全: %w", err)
		}
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxMarketplaceIndexBytes+1))
	if err != nil {
		return Registry{}, fmt.Errorf("读取插件市场索引失败: %w", err)
	}
	if len(raw) > maxMarketplaceIndexBytes {
		return Registry{}, errors.New("插件市场索引超过 4 MB 大小限制")
	}

	sigText, err := m.fetchRegistrySignature(ctx, client, guard, sigURL)
	if err != nil {
		return Registry{}, err
	}
	if err := verifyMarketplaceIndex(m.marketplacePublicKey(), raw, sigText); err != nil {
		return Registry{}, fmt.Errorf("插件市场索引验签失败（拒绝未签名或被篡改的索引）: %w", err)
	}

	var reg Registry
	if err := json.Unmarshal(raw, &reg); err != nil {
		return Registry{}, fmt.Errorf("解析插件市场索引 JSON 失败: %w", err)
	}
	if reg.SchemaVersion != 1 {
		return Registry{}, fmt.Errorf("不支持的市场索引 schema_version: %d", reg.SchemaVersion)
	}
	return reg, nil
}

func (m *Manager) fetchRegistrySignature(ctx context.Context, client *http.Client, guard *delivery.Guard, sigURL string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, sigURL, nil)
	if err != nil {
		return "", fmt.Errorf("构造市场索引签名请求失败: %w", err)
	}
	req.Header.Set("Accept", "text/plain")
	req.Header.Set("User-Agent", "YiJie/"+config.AppVersion)
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("拉取插件市场索引签名失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%w: HTTP %d", errMarketplaceSignatureMissing, resp.StatusCode)
	}
	if resp.Request != nil && resp.Request.URL != nil {
		if err := validateMarketHTTPSURL(guard, resp.Request.URL.String()); err != nil {
			return "", fmt.Errorf("市场索引签名重定向目标不安全: %w", err)
		}
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxMarketplaceSignatureBytes+1))
	if err != nil {
		return "", fmt.Errorf("读取插件市场索引签名失败: %w", err)
	}
	if len(raw) == 0 || len(raw) > maxMarketplaceSignatureBytes {
		return "", fmt.Errorf("%w: 签名长度异常", errMarketplaceSignatureInvalid)
	}
	return strings.TrimSpace(string(raw)), nil
}

func (m *Manager) downloadAndVerifyAsset(ctx context.Context, guard *delivery.Guard, downloadURL, mirrorPrefix, ext, expectedSHA256, expectedSignature string) (string, error) {
	return m.downloadAndVerifyAssetWithTask(ctx, guard, downloadURL, mirrorPrefix, ext, expectedSHA256, expectedSignature, 0, nil)
}

func (m *Manager) downloadAndVerifyAssetWithTask(ctx context.Context, guard *delivery.Guard, downloadURL, mirrorPrefix, ext, expectedSHA256, expectedSignature string, expectedSize int64, task *installTask) (string, error) {
	if err := validateMarketHTTPSURL(guard, downloadURL); err != nil {
		return "", fmt.Errorf("插件下载地址不安全: %w", err)
	}
	if err := verifyMarketplaceAsset(m.marketplacePublicKey(), expectedSHA256, expectedSignature); err != nil {
		return "", err
	}

	stallTimeout := m.marketReadStallTimeout
	if stallTimeout <= 0 {
		stallTimeout = defaultMarketReadStallTime
	}

	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		if ctx.Err() != nil {
			return "", fmt.Errorf("下载插件安装包已取消或超时: %w", ctx.Err())
		}
		if attempt > 0 {
			task.resetTransferForRetry("重试下载安装包", 10)
			task.log("warn", "正在进行第 %d 次下载重试…", attempt+1)
		}
		tmpPath, retryable, err := m.downloadAndVerifyAttemptWithTask(ctx, guard, downloadURL, mirrorPrefix, ext, expectedSHA256, expectedSignature, expectedSize, stallTimeout, task)
		if err == nil {
			return tmpPath, nil
		}
		lastErr = err
		if !retryable || ctx.Err() != nil {
			return "", err
		}
		task.log("warn", "下载尝试失败: %v", err)
	}
	return "", lastErr
}

type idleTimeoutReader struct {
	r       io.Reader
	timeout time.Duration
	onStall func()
}

func (ir *idleTimeoutReader) Read(p []byte) (int, error) {
	timer := time.AfterFunc(ir.timeout, ir.onStall)
	n, err := ir.r.Read(p)
	timer.Stop()
	return n, err
}

type progressCountingWriter struct {
	task          *installTask
	totalBytes    int64
	startedAt     time.Time
	lastEmitAt    time.Time
	lastLogAt     time.Time
	lastMilestone int
	written       int64
}

func (pw *progressCountingWriter) Write(p []byte) (int, error) {
	n := len(p)
	if n == 0 || pw.task == nil {
		return n, nil
	}
	pw.written += int64(n)
	now := time.Now()
	if now.Sub(pw.lastEmitAt) < 200*time.Millisecond {
		return n, nil
	}
	pw.emit(now)
	return n, nil
}

func (pw *progressCountingWriter) emit(now time.Time) {
	if pw.task == nil {
		return
	}
	elapsed := now.Sub(pw.startedAt).Seconds()
	var speed int64
	if elapsed > 0.05 {
		speed = int64(float64(pw.written) / elapsed)
	}
	pct := 15
	if pw.totalBytes > 0 {
		ratio := float64(pw.written) / float64(pw.totalBytes)
		if ratio > 1 {
			ratio = 1
		}
		pct = 10 + int(ratio*65)
		milestone := int(ratio*100) / 25 * 25
		if milestone >= 25 && milestone < 100 && milestone > pw.lastMilestone {
			pw.lastMilestone = milestone
			pw.task.log("info", "下载进度 %d%% (%s / %s, %s/s)", milestone, formatByteSize(pw.written), formatByteSize(pw.totalBytes), formatByteSize(speed))
		}
	} else if now.Sub(pw.lastLogAt) >= 3*time.Second {
		pw.lastLogAt = now
		pw.task.log("info", "已下载 %s (%s/s)", formatByteSize(pw.written), formatByteSize(speed))
	}
	pw.lastEmitAt = now
	pw.task.updateTransfer(pw.written, pw.totalBytes, speed, pct)
}

func (m *Manager) downloadAndVerifyAttemptWithTask(ctx context.Context, guard *delivery.Guard, downloadURL, mirrorPrefix, ext, expectedSHA256, expectedSignature string, expectedSize int64, stallTimeout time.Duration, task *installTask) (string, bool, error) {
	attemptCtx, cancelAttempt := context.WithTimeout(ctx, defaultMarketAsyncTimeout)
	defer cancelAttempt()

	task.setStage("downloading", "下载插件安装包", 10)
	req, err := http.NewRequestWithContext(attemptCtx, http.MethodGet, downloadURL, nil)
	if err != nil {
		return "", false, fmt.Errorf("构造插件下载请求失败: %w", err)
	}
	req.Header.Set("User-Agent", "YiJie/"+config.AppVersion)

	client := m.marketplaceDownloadClient(guard, mirrorPrefix, defaultMarketAsyncTimeout)
	resp, err := client.Do(req)
	if err != nil {
		return "", ctx.Err() == nil, fmt.Errorf("下载插件安装包失败（请检查网络或配置下载加速镜像/代理）: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		retryable := resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusRequestTimeout
		return "", retryable, fmt.Errorf("下载插件安装包失败（HTTP %d）", resp.StatusCode)
	}
	if resp.Request != nil && resp.Request.URL != nil {
		if err := validateMarketHTTPSURL(guard, resp.Request.URL.String()); err != nil {
			return "", false, fmt.Errorf("插件下载重定向目标不安全: %w", err)
		}
	}

	totalBytes := expectedSize
	if resp.ContentLength > 0 {
		totalBytes = resp.ContentLength
	}
	if totalBytes > 0 {
		task.updateTransfer(0, totalBytes, 0, 10)
	}

	tmp, err := os.CreateTemp("", "yijie-market-*"+ext)
	if err != nil {
		return "", false, fmt.Errorf("创建临时下载文件失败: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpPath) }

	var stalled atomic.Bool
	watchBody := &idleTimeoutReader{
		r:       io.LimitReader(resp.Body, maxMarketplaceArchiveBytes+1),
		timeout: stallTimeout,
		onStall: func() {
			stalled.Store(true)
			cancelAttempt()
		},
	}

	now := time.Now()
	progWriter := &progressCountingWriter{
		task:       task,
		totalBytes: totalBytes,
		startedAt:  now,
		lastEmitAt: now,
		lastLogAt:  now,
	}
	h := sha256.New()
	written, copyErr := io.Copy(io.MultiWriter(tmp, h, progWriter), watchBody)
	closeErr := tmp.Close()
	if stalled.Load() {
		cleanup()
		return "", ctx.Err() == nil, fmt.Errorf("下载插件安装包卡住（超过 %s 无数据），请配置下载加速镜像或网络代理后重试", stallTimeout)
	}
	if copyErr != nil {
		cleanup()
		return "", ctx.Err() == nil, fmt.Errorf("保存插件安装包失败: %w", copyErr)
	}
	if closeErr != nil {
		cleanup()
		return "", false, fmt.Errorf("关闭临时文件失败: %w", closeErr)
	}
	if written == 0 {
		cleanup()
		return "", false, errors.New("下载的插件安装包为空")
	}
	if written > maxMarketplaceArchiveBytes {
		cleanup()
		return "", false, errors.New("下载的插件安装包超过 256 MB 大小限制")
	}

	elapsed := time.Since(now).Seconds()
	var avgSpeed int64
	if elapsed > 0.01 {
		avgSpeed = int64(float64(written) / elapsed)
	}
	task.updateTransfer(written, written, avgSpeed, 75)
	task.log("info", "安装包下载完成（%s，平均 %s/s）", formatByteSize(written), formatByteSize(avgSpeed))

	task.setStage("verifying", "校验 SHA256 与独立发布签名", 78)
	actualSHA := hex.EncodeToString(h.Sum(nil))
	wantSHA := strings.ToLower(strings.TrimSpace(expectedSHA256))
	if actualSHA != wantSHA {
		cleanup()
		return "", false, fmt.Errorf("插件安装包 SHA256 校验失败（期望 %s，实际 %s）", wantSHA, actualSHA)
	}
	if err := verifyMarketplaceAsset(m.marketplacePublicKey(), actualSHA, expectedSignature); err != nil {
		cleanup()
		return "", false, err
	}
	task.log("info", "SHA256 与 Ed25519 发布签名校验通过 (%s…)", actualSHA[:12])
	return tmpPath, false, nil
}

func resolveCompatibleAsset(guard *delivery.Guard, pub ed25519.PublicKey, p RegistryPlugin, regURL, mirrorPrefix, platform string) (RegistryAsset, bool, string) {
	if len(p.Assets) == 0 {
		return RegistryAsset{}, false, ""
	}
	asset, ok := p.Assets[platform]
	if !ok {
		return RegistryAsset{}, false, ""
	}
	if !isValidSHA256Hex(asset.SHA256) {
		return RegistryAsset{}, false, ""
	}
	if err := verifyMarketplaceAsset(pub, asset.SHA256, asset.Signature); err != nil {
		return RegistryAsset{}, false, ""
	}
	absURL, err := resolveAssetURL(asset.URL, regURL, mirrorPrefix)
	if err != nil {
		return RegistryAsset{}, false, ""
	}
	if archiveExtFromURL(absURL) == "" {
		return RegistryAsset{}, false, ""
	}
	if err := validateMarketHTTPSURL(guard, absURL); err != nil {
		return RegistryAsset{}, false, ""
	}
	return asset, true, absURL
}

func resolveAssetURL(assetURL, regURL, mirrorPrefix string) (string, error) {
	trimmed := strings.TrimSpace(assetURL)
	if trimmed == "" {
		return "", errors.New("empty asset url")
	}
	lower := strings.ToLower(trimmed)
	var absURL string
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		absURL = trimmed
	} else {
		base, err := url.Parse(strings.TrimSpace(regURL))
		if err != nil {
			return "", err
		}
		rel, err := url.Parse(trimmed)
		if err != nil {
			return "", err
		}
		absURL = base.ResolveReference(rel).String()
	}
	return applyMirrorPrefix(absURL, mirrorPrefix), nil
}

func applyMirrorPrefix(rawURL, mirrorPrefix string) string {
	trimmedURL := strings.TrimSpace(rawURL)
	trimmedMirror := strings.TrimSpace(mirrorPrefix)
	if trimmedURL == "" || trimmedMirror == "" {
		return trimmedURL
	}
	normMirror := strings.TrimRight(trimmedMirror, "/") + "/"
	if strings.HasPrefix(trimmedURL, normMirror) {
		return trimmedURL
	}
	u, err := url.Parse(trimmedURL)
	if err != nil {
		return trimmedURL
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if !githubMirrorHosts[host] {
		return trimmedURL
	}
	return normMirror + trimmedURL
}

func resolvePluginCategory(explicit string, capabilities []string) string {
	if c := strings.ToLower(strings.TrimSpace(explicit)); c != "" {
		return c
	}
	if pluginv2.HasCapability(capabilities, pluginv2.CapabilityStorage) ||
		pluginv2.HasCapability(capabilities, pluginv2.CapabilityCatalog) ||
		pluginv2.HasCapability(capabilities, pluginv2.CapabilityResolver) {
		return "datasource"
	}
	if pluginv2.HasCapability(capabilities, pluginv2.CapabilityTransfer) {
		return "downloader"
	}
	return ""
}

func archiveExtFromURL(rawURL string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return ""
	}
	lower := strings.ToLower(strings.TrimSpace(u.Path))
	switch {
	case strings.HasSuffix(lower, ".tar.gz"):
		return ".tar.gz"
	case strings.HasSuffix(lower, ".tgz"):
		return ".tgz"
	case strings.HasSuffix(lower, ".zip"):
		return ".zip"
	default:
		return ""
	}
}

func isValidSHA256Hex(s string) bool {
	trimmed := strings.TrimSpace(s)
	if len(trimmed) != 64 {
		return false
	}
	_, err := hex.DecodeString(trimmed)
	return err == nil
}

func compareVersion(a, b string) int {
	na := normalizeVersionToken(a)
	nb := normalizeVersionToken(b)
	if na == nb {
		return 0
	}
	if na == "" || na == "dev" {
		if nb == "" || nb == "dev" {
			return 0
		}
		return -1
	}
	if nb == "" || nb == "dev" {
		return 1
	}

	coreA, preA := splitVersionParts(na)
	coreB, preB := splitVersionParts(nb)

	maxLen := len(coreA)
	if len(coreB) > maxLen {
		maxLen = len(coreB)
	}
	for i := 0; i < maxLen; i++ {
		ta := "0"
		if i < len(coreA) {
			ta = coreA[i]
		}
		tb := "0"
		if i < len(coreB) {
			tb = coreB[i]
		}
		if cmp := compareVersionSegment(ta, tb); cmp != 0 {
			return cmp
		}
	}

	if preA == "" && preB == "" {
		return 0
	}
	if preA == "" {
		return 1
	}
	if preB == "" {
		return -1
	}

	partsA := strings.Split(preA, ".")
	partsB := strings.Split(preB, ".")
	minLen := len(partsA)
	if len(partsB) < minLen {
		minLen = len(partsB)
	}
	for i := 0; i < minLen; i++ {
		if cmp := compareVersionSegment(partsA[i], partsB[i]); cmp != 0 {
			return cmp
		}
	}
	if len(partsA) < len(partsB) {
		return -1
	}
	if len(partsA) > len(partsB) {
		return 1
	}
	return 0
}

func normalizeVersionToken(raw string) string {
	v := strings.TrimSpace(raw)
	v = strings.TrimPrefix(v, "v")
	v = strings.TrimPrefix(v, "V")
	return strings.TrimSpace(v)
}

func splitVersionParts(v string) ([]string, string) {
	if idx := strings.IndexByte(v, '+'); idx >= 0 {
		v = v[:idx]
	}
	pre := ""
	if idx := strings.IndexByte(v, '-'); idx >= 0 {
		pre = v[idx+1:]
		v = v[:idx]
	}
	parts := strings.Split(v, ".")
	return parts, pre
}

func compareVersionSegment(a, b string) int {
	na, errA := strconv.ParseInt(a, 10, 64)
	nb, errB := strconv.ParseInt(b, 10, 64)
	if errA == nil && errB == nil {
		if na < nb {
			return -1
		}
		if na > nb {
			return 1
		}
		return 0
	}
	if errA == nil {
		return -1
	}
	if errB == nil {
		return 1
	}
	return strings.Compare(a, b)
}
