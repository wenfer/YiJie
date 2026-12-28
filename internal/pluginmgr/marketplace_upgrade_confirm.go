package pluginmgr

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"yijie/sdk/pluginv2"
)

const (
	upgradeConfirmationTTL         = 15 * time.Minute
	maxPendingUpgradeConfirmations = 128
)

// MarketplaceUpgradePreview reports the exact sandbox permission delta before a manual
// marketplace upgrade and carries a short-lived, single-use confirmation token (R-M02).
type MarketplaceUpgradePreview struct {
	PluginID             string   `json:"plugin_id"`
	FromVersion          string   `json:"from_version"`
	ToVersion            string   `json:"to_version"`
	AssetSHA256          string   `json:"asset_sha256"`
	AddedPermissions     []string `json:"added_permissions,omitempty"`
	RequiresConfirmation bool     `json:"requires_confirmation"`
	ConfirmToken         string   `json:"confirm_token,omitempty"`
	ExpiresAt            string   `json:"expires_at,omitempty"`
}

type upgradeConfirmation struct {
	PluginID         string
	AssetSHA256      string
	AddedPermissions string
	ExpiresAt        time.Time
}

func upgradeDiffKey(pluginID, assetSHA string, added []string) string {
	return pluginID + "|" + strings.ToLower(strings.TrimSpace(assetSHA)) + "|" + strings.Join(added, ",")
}

func (m *Manager) pruneUpgradeConfirmationsLocked(now time.Time) {
	for tok, c := range m.upgradeConfirmations {
		if !now.Before(c.ExpiresAt) {
			delete(m.upgradeConfirmations, tok)
		}
	}
}

func (m *Manager) issueUpgradeConfirmation(pluginID, assetSHA string, added []string, now time.Time) (string, time.Time) {
	var raw [32]byte
	_, _ = rand.Read(raw[:])
	token := hex.EncodeToString(raw[:])
	expires := now.Add(upgradeConfirmationTTL)
	m.marketMu.Lock()
	if m.upgradeConfirmations == nil {
		m.upgradeConfirmations = make(map[string]upgradeConfirmation)
	}
	m.pruneUpgradeConfirmationsLocked(now)
	for len(m.upgradeConfirmations) >= maxPendingUpgradeConfirmations {
		var oldestTok string
		var oldestExp time.Time
		first := true
		for tok, c := range m.upgradeConfirmations {
			if first || c.ExpiresAt.Before(oldestExp) {
				oldestTok = tok
				oldestExp = c.ExpiresAt
				first = false
			}
		}
		if oldestTok == "" {
			break
		}
		delete(m.upgradeConfirmations, oldestTok)
	}
	m.upgradeConfirmations[token] = upgradeConfirmation{
		PluginID:         pluginID,
		AssetSHA256:      strings.ToLower(strings.TrimSpace(assetSHA)),
		AddedPermissions: strings.Join(added, ","),
		ExpiresAt:        expires,
	}
	m.marketMu.Unlock()
	return token, expires
}

// consumeUpgradeConfirmation validates and atomically consumes a single-use token bound to
// the exact plugin, asset digest, and permission delta.
func (m *Manager) consumeUpgradeConfirmation(pluginID, assetSHA string, added []string, token string) bool {
	token = strings.TrimSpace(token)
	if token == "" {
		return false
	}
	now := m.now()
	m.marketMu.Lock()
	defer m.marketMu.Unlock()
	m.pruneUpgradeConfirmationsLocked(now)
	confirm, ok := m.upgradeConfirmations[token]
	delete(m.upgradeConfirmations, token)
	if !ok {
		return false
	}
	if confirm.PluginID != pluginID ||
		confirm.AssetSHA256 != strings.ToLower(strings.TrimSpace(assetSHA)) ||
		confirm.AddedPermissions != strings.Join(added, ",") ||
		!now.Before(confirm.ExpiresAt) {
		return false
	}
	return true
}

// PreviewMarketplaceUpgrade verifies the signed marketplace package and returns its exact
// permission delta plus an explicit confirmation token when escalation is present.
func (m *Manager) PreviewMarketplaceUpgrade(ctx context.Context, pluginID string) (*MarketplaceUpgradePreview, error) {
	targetID := strings.TrimSpace(pluginID)
	if targetID == "" {
		return nil, errors.New("缺少插件 ID")
	}
	oldRec, err := m.GetPlugin(ctx, targetID)
	if err != nil {
		return nil, err
	}
	if _, err := m.ListMarketplace(ctx, false); err != nil {
		return nil, err
	}
	regURL, _, mirror := m.effectiveMarketplaceConfig()
	targetPlugin, found := m.findCachedPlugin(targetID, regURL, mirror)
	if !found {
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
	asset, compatible, downloadURL := resolveCompatibleAsset(guard, m.marketplacePublicKey(), targetPlugin, regURL, mirror, m.currentPlatform())
	if !compatible {
		return nil, fmt.Errorf("插件 %q 当前平台无有效签名资产", targetID)
	}
	ext := archiveExtFromURL(downloadURL)
	tmpPath, err := m.downloadAndVerifyAsset(ctx, guard, downloadURL, mirror, ext, asset.SHA256, asset.Signature)
	if err != nil {
		return nil, err
	}
	defer os.Remove(tmpPath)

	stageDir, err := os.MkdirTemp(m.cfg.PluginsDir(), ".preview_stage_*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(stageDir)
	if err := extractArchiveSafe(tmpPath, stageDir, maxArchiveBytes); err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(filepath.Join(stageDir, "manifest.json"))
	if err != nil {
		return nil, fmt.Errorf("升级包缺少 manifest.json: %w", err)
	}
	var manifest pluginv2.Manifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return nil, fmt.Errorf("解析升级包 manifest.json 失败: %w", err)
	}
	if manifest.ID != targetID {
		return nil, errors.New("升级包插件 ID 与目标不匹配")
	}
	if err := pluginv2.ValidateManifest(manifest); err != nil {
		return nil, err
	}
	added := expandedPluginPermissions(oldRec.Permissions, manifest.Permissions, oldRec.Capabilities, manifest.Capabilities)
	preview := &MarketplaceUpgradePreview{
		PluginID:         targetID,
		FromVersion:      oldRec.Version,
		ToVersion:        manifest.Version,
		AssetSHA256:      asset.SHA256,
		AddedPermissions: added,
	}
	if len(added) > 0 {
		token, expires := m.issueUpgradeConfirmation(targetID, asset.SHA256, added, m.now())
		preview.RequiresConfirmation = true
		preview.ConfirmToken = token
		preview.ExpiresAt = expires.UTC().Format(time.RFC3339)
	}
	return preview, nil
}
