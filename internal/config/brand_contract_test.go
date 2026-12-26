package config

import "testing"

// ADR-011 / ADR-012: 对外 Jellyfin 基线为 12.4.0，产品品牌唯一小写 yijie。
func TestBrandAndJellyfinBaselineContract(t *testing.T) {
	if AppName != "yijie" {
		t.Fatalf("AppName must be lowercase yijie per ADR-012, got %q", AppName)
	}
	if JellyfinVer != "12.4.0" {
		t.Fatalf("JellyfinVer baseline is 12.4.0 per ADR-011, got %q", JellyfinVer)
	}
	cfg := DefaultConfig()
	if cfg.ServerName != AppName {
		t.Fatalf("default ServerName must follow AppName, got %q want %q", cfg.ServerName, AppName)
	}
}
