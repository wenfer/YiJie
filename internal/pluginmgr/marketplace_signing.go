package pluginmgr

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"yijie/internal/delivery"
)

// defaultMarketplacePublicKeyHex is the pinned Ed25519 release signing key shipped with the
// kernel. It is independent of the distribution channel (mirror prefixes never affect trust).
// The corresponding private key is held by the release pipeline and is NEVER embedded here.
const defaultMarketplacePublicKeyHex = "7d72e34eda6c7188a495283804890ebe156bf68bbe1eedfc88d9937f60b35e53"

const (
	marketplaceIndexSignatureDomain = "yijie-marketplace-index-v1\n"
	marketplaceAssetSignatureDomain = "yijie-marketplace-asset-v1\n"
	maxMarketplaceSignatureBytes    = 512
)

var (
	errMarketplaceSignatureMissing = errors.New("插件市场签名缺失")
	errMarketplaceSignatureInvalid = errors.New("插件市场签名校验失败")
)

func defaultMarketplacePublicKey() ed25519.PublicKey {
	pub, err := hex.DecodeString(defaultMarketplacePublicKeyHex)
	if err != nil || len(pub) != ed25519.PublicKeySize {
		panic("invalid built-in marketplace signing public key")
	}
	return ed25519.PublicKey(pub)
}

func (m *Manager) marketplacePublicKey() ed25519.PublicKey {
	// Test-only injection point; production NewManager never sets this field and always
	// verifies against the pinned built-in key (fail-closed).
	if m != nil && len(m.marketPublicKey) == ed25519.PublicKeySize {
		return ed25519.PublicKey(m.marketPublicKey)
	}
	return defaultMarketplacePublicKey()
}

func marketplaceIndexSignatureURL(indexURL string) string {
	return strings.TrimRight(strings.TrimSpace(indexURL), "/") + ".sig"
}

func decodeEd25519Signature(encoded string) ([]byte, error) {
	sig, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encoded))
	if err != nil || len(sig) != ed25519.SignatureSize {
		return nil, fmt.Errorf("%w: 期望 %d 字节 Ed25519 签名", errMarketplaceSignatureInvalid, ed25519.SignatureSize)
	}
	return sig, nil
}

func signMarketplaceIndex(priv ed25519.PrivateKey, raw []byte) string {
	msg := append([]byte(marketplaceIndexSignatureDomain), raw...)
	return base64.StdEncoding.EncodeToString(ed25519.Sign(priv, msg))
}

func verifyMarketplaceIndex(pub ed25519.PublicKey, raw []byte, encoded string) error {
	sig, err := decodeEd25519Signature(encoded)
	if err != nil {
		return err
	}
	msg := append([]byte(marketplaceIndexSignatureDomain), raw...)
	if !ed25519.Verify(pub, msg, sig) {
		return fmt.Errorf("%w: 索引 detached 签名与内置发布公钥不匹配", errMarketplaceSignatureInvalid)
	}
	return nil
}

func marketplaceAssetSignatureMessage(sha256Hex string) []byte {
	return []byte(marketplaceAssetSignatureDomain + strings.ToLower(strings.TrimSpace(sha256Hex)))
}

func signMarketplaceAsset(priv ed25519.PrivateKey, sha256Hex string) string {
	return base64.StdEncoding.EncodeToString(ed25519.Sign(priv, marketplaceAssetSignatureMessage(sha256Hex)))
}

func verifyMarketplaceAsset(pub ed25519.PublicKey, sha256Hex, encoded string) error {
	if strings.TrimSpace(encoded) == "" {
		return fmt.Errorf("%w: 资产 %s 缺少独立签名", errMarketplaceSignatureMissing, sha256Hex)
	}
	sig, err := decodeEd25519Signature(encoded)
	if err != nil {
		return err
	}
	if !ed25519.Verify(pub, marketplaceAssetSignatureMessage(sha256Hex), sig) {
		return fmt.Errorf("%w: 资产 %s 签名与内置发布公钥不匹配", errMarketplaceSignatureInvalid, sha256Hex)
	}
	return nil
}

// validateMarketHTTPSURL enforces HTTPS on every marketplace index, signature, mirror, and asset
// URL in addition to the canonical SSRF guard checks.
func validateMarketHTTPSURL(guard *delivery.Guard, rawURL string) error {
	if err := guard.ValidateHTTPURL(rawURL); err != nil {
		return err
	}
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return fmt.Errorf("无效的市场地址: %w", err)
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return fmt.Errorf("插件市场仅允许 https:// 地址，拒绝 %q 协议", u.Scheme)
	}
	return nil
}
