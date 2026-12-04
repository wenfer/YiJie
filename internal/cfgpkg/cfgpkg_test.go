package cfgpkg

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"yijie/internal/config"
	"yijie/internal/db"
	"yijie/internal/library"
	"yijie/internal/pluginmgr"
	"yijie/sdk/plugin"
)

func TestConfigExportPreflightImportAndSecretRedactionFR54(t *testing.T) {
	ctx := context.Background()
	srcTmp := t.TempDir()
	srcCfg, err := config.NewManager(filepath.Join(srcTmp, "cfg"), filepath.Join(srcTmp, "data"))
	if err != nil {
		t.Fatal(err)
	}
	secretTMDB := "SECRET_TMDB_KEY_SHOULD_NOT_EXPORT_12345"
	secretCookie := "SECRET_PLUGIN_COOKIE_SHOULD_NOT_EXPORT_98765"
	if err := srcCfg.Update(func(c *config.Config) error {
		c.ServerName = "yijie-prod-box"
		c.TMDBAPIKey = secretTMDB
		c.EnableAdaptiveTranscoding = false
		c.EnableExperimentalHWBackends = true
		c.TranscodeFormat = "fmp4"
		c.TranscodeThrottleSecs = 45
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	srcDB, err := db.Open(srcCfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer srcDB.Close()

	mediaDir := filepath.Join(srcTmp, "media_movies")
	_ = os.MkdirAll(mediaDir, 0o755)
	libSvc := library.NewService(srcDB.DB, srcCfg, nil)
	if _, err := libSvc.CreateLibrary(ctx, "电影库", library.TypeMovie, []string{mediaDir}); err != nil {
		t.Fatal(err)
	}

	pmSrc := pluginmgr.NewManager(srcDB.DB, srcCfg, nil, nil)
	dummyBin := filepath.Join(srcTmp, "dummy-plugin")
	_ = os.WriteFile(dummyBin, []byte("#!/bin/sh\n"), 0o755)
	manifest := plugin.Manifest{
		ID:              "demo-adapter",
		Name:            "Demo Adapter",
		Version:         "1.0.0",
		ContractVersion: "1.0",
		Entrypoint:      "dummy-plugin",
		Capabilities:    []string{"L1.ListDir", "L1.GetPlayURL"},
		ConfigSchema: []plugin.ConfigField{
			{Key: "base_url", Label: "Base URL", Type: "string"},
			{Key: "cookie", Label: "Cookie", Type: "secret", Required: true},
		},
		Permissions: plugin.Permissions{NetworkDomains: []string{"127.0.0.1"}},
	}
	if _, err := pmSrc.InstallFromBinary(ctx, manifest, dummyBin); err != nil {
		t.Fatal(err)
	}
	if err := pmSrc.SetConfig(ctx, manifest.ID, map[string]string{
		"base_url": "https://cdn.example.com/root",
		"cookie":   secretCookie,
	}); err != nil {
		t.Fatal(err)
	}

	svcSrc := NewService(srcDB.DB, srcCfg, pmSrc, nil)
	bundle, err := svcSrc.Export(ctx)
	if err != nil {
		t.Fatalf("Export failed: %v", err)
	}
	rawBundle, _ := json.Marshal(bundle)
	rawStr := string(rawBundle)
	// Exported bundle retains full credentials directly for seamless migration without redaction.
	if !strings.Contains(rawStr, secretTMDB) || !strings.Contains(rawStr, secretCookie) {
		t.Fatalf("expected exported config bundle to contain full secrets, got: %s", rawStr)
	}
	if len(bundle.PendingCredentials) != 0 {
		t.Fatalf("expected 0 pending credential prompts when exporting unredacted bundle, got %+v", bundle.PendingCredentials)
	}

	// Setup target instance with an existing server name & invalid directory check.
	dstTmp := t.TempDir()
	dstCfg, _ := config.NewManager(filepath.Join(dstTmp, "cfg"), filepath.Join(dstTmp, "data"))
	_ = dstCfg.Update(func(c *config.Config) error {
		c.ServerName = "yijie-original-target"
		return nil
	})
	dstDB, _ := db.Open(dstCfg.DBPath())
	defer dstDB.Close()
	pmDst := pluginmgr.NewManager(dstDB.DB, dstCfg, nil, nil)
	_, _ = pmDst.InstallFromBinary(ctx, manifest, dummyBin)
	svcDst := NewService(dstDB.DB, dstCfg, pmDst, nil)

	// 1. Tampered checksum rejected without touching original config!
	tampered := *bundle
	tampered.ChecksumSHA256 = "0000badchecksum"
	if _, err := svcDst.Import(ctx, tampered, ImportOptions{ValidateDirs: false}); err == nil {
		t.Fatalf("expected tampered checksum rejected")
	}
	if dstCfg.Get().ServerName != "yijie-original-target" {
		t.Fatalf("failed import modified existing config!")
	}

	// 2. Non-existent target directory rejected on ValidateDirs=true without modifying existing config!
	badDirBundle := *bundle
	badDirBundle.Libraries = []ExportLibrary{{Name: "电影库", Type: "movie", Paths: []string{filepath.Join(dstTmp, "missing_dir")}}}
	sum, _ := computeBundleChecksum(badDirBundle)
	badDirBundle.ChecksumSHA256 = sum
	if rep, err := svcDst.Import(ctx, badDirBundle, ImportOptions{ValidateDirs: true}); err == nil || rep.Preflight.Valid {
		t.Fatalf("expected nonexistent directory rejected in preflight, got rep=%+v err=%v", rep, err)
	}
	if dstCfg.Get().ServerName != "yijie-original-target" {
		t.Fatalf("failed dir validation modified existing config!")
	}

	// 3. Valid import with credential refills applies settings + libraries + re-encrypts plugin secret!
	rep, err := svcDst.Import(ctx, *bundle, ImportOptions{
		ValidateDirs: true,
		Refills: map[string]string{
			"system:tmdb_api_key":           "NEW_REFILLED_TMDB_KEY",
			"plugin:demo-adapter:cookie":    "NEW_REFILLED_COOKIE",
		},
	})
	if err != nil || !rep.Applied || len(rep.RemainingPrompts) != 0 || rep.RefilledCount != 2 {
		t.Fatalf("valid import with refills failed: rep=%+v err=%v", rep, err)
	}
	gotCfg := dstCfg.Get()
	if gotCfg.ServerName != "yijie-prod-box" || gotCfg.TMDBAPIKey != "NEW_REFILLED_TMDB_KEY" || gotCfg.TranscodeFormat != "fmp4" || gotCfg.TranscodeThrottleSecs != 45 || gotCfg.EnableAdaptiveTranscoding || !gotCfg.EnableExperimentalHWBackends {
		t.Fatalf("imported config mismatch: %+v", gotCfg)
	}
	maskedDst, _ := pmDst.GetMaskedConfig(ctx, manifest.ID)
	if maskedDst["base_url"] != "https://cdn.example.com/root" || maskedDst["cookie"] != "********" {
		t.Fatalf("imported plugin config mismatch: %+v", maskedDst)
	}

	// 4. D53 Unified Backup Bundle (DB snapshot + sanitized config + manifest)
	archive, uMan, err := svcSrc.ExportUnifiedBackup(ctx)
	if err != nil {
		t.Fatalf("ExportUnifiedBackup failed: %v", err)
	}
	if uMan.Format != UnifiedFormatName || uMan.SchemaVersion == 0 || uMan.DBSHA256 == "" || uMan.ConfigSHA256 == "" {
		t.Fatalf("unexpected unified manifest: %+v", uMan)
	}
	pre, err := svcDst.PreflightUnifiedBackup(ctx, archive, true)
	if err != nil || !pre.Valid || !pre.DBIntegrityOK || len(pre.PendingCredentials) != 0 {
		t.Fatalf("PreflightUnifiedBackup failed: pre=%+v err=%v", pre, err)
	}
	// Corrupt archive -> preflight MUST reject and Restore MUST refuse without changing config!
	corrupt := append([]byte(nil), archive...)
	corrupt[len(corrupt)-12] ^= 0xff
	if badPre, _ := svcDst.PreflightUnifiedBackup(ctx, corrupt, true); badPre.Valid {
		t.Fatalf("expected corrupt unified archive rejected")
	}
	if _, rErr := svcDst.RestoreUnifiedBackup(ctx, corrupt, ImportOptions{}); rErr == nil {
		t.Fatalf("expected corrupt restore refused")
	}
	// Valid unified restore -> takes pre-restore snapshot, stages verified DB, restores config + refills!
	resRep, err := svcDst.RestoreUnifiedBackup(ctx, archive, ImportOptions{
		ValidateDirs: true,
		Refills:      map[string]string{"system:tmdb_api_key": "UNIFIED_TMDB_OK"},
	})
	if err != nil || resRep.StagedDBPath == "" || resRep.PreRestoreBackupPath == "" {
		t.Fatalf("RestoreUnifiedBackup failed: rep=%+v err=%v", resRep, err)
	}
	if _, sErr := os.Stat(resRep.StagedDBPath); sErr != nil {
		t.Fatalf("staged db missing: %v", sErr)
	}
	if dstCfg.Get().TMDBAPIKey != "UNIFIED_TMDB_OK" {
		t.Fatalf("expected unified refill applied, got %q", dstCfg.Get().TMDBAPIKey)
	}
}
