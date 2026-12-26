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
	"yijie/sdk/pluginv2"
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
	manifest := pluginv2.Manifest{
		ID:              "demo-adapter",
		Name:            "Demo Adapter",
		Version:         "2.0.0",
		ContractVersion: pluginv2.ContractVersion,
		Entrypoint:      "dummy-plugin",
		Capabilities:    []string{pluginv2.CapabilityStorage},
		ConfigSchema: []pluginv2.ConfigField{
			{Key: "base_url", Label: "Base URL", Type: "string"},
			{Key: "cookie", Label: "Cookie", Type: "secret", Required: true},
		},
		Permissions: pluginv2.Permissions{NetworkDomains: []string{"127.0.0.1"}},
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
	// Exported bundle MUST redact secrets and emit PendingCredentials prompts.
	if strings.Contains(rawStr, secretTMDB) || strings.Contains(rawStr, secretCookie) {
		t.Fatalf("expected exported config bundle to redact secrets, got: %s", rawStr)
	}
	if len(bundle.PendingCredentials) != 2 {
		t.Fatalf("expected 2 pending credential prompts when exporting redacted bundle, got %+v", bundle.PendingCredentials)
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

	// 4. Unified Backup Bundle (DB snapshot + sanitized config + manifest)
	archive, uMan, err := svcSrc.ExportUnifiedBackup(ctx)
	if err != nil {
		t.Fatalf("ExportUnifiedBackup failed: %v", err)
	}
	if uMan.Format != UnifiedFormatName || uMan.SchemaVersion == 0 || uMan.DBSHA256 == "" || uMan.ConfigSHA256 == "" {
		t.Fatalf("unexpected unified manifest: %+v", uMan)
	}
	pre, err := svcDst.PreflightUnifiedBackup(ctx, archive, true)
	if err != nil || !pre.Valid || !pre.DBIntegrityOK || len(pre.PendingCredentials) != 2 {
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
	if dstCfg.Get().TMDBAPIKey == "UNIFIED_TMDB_OK" {
		t.Fatalf("R-M19: unified refill must be deferred until restart swap, not applied online (got %q)", dstCfg.Get().TMDBAPIKey)
	}
	if strings.Contains(resRep.Message, "实时生效") || !strings.Contains(resRep.Message, "重启") {
		t.Fatalf("expected restart-only semantics in message, got %q", resRep.Message)
	}
}

func TestConfigBundleV2PortabilityZeroSecretLeakAndV1BackwardCompat(t *testing.T) {
	ctx := context.Background()
	srcTmp := t.TempDir()
	srcCfg, err := config.NewManager(filepath.Join(srcTmp, "cfg"), filepath.Join(srcTmp, "data"))
	if err != nil {
		t.Fatal(err)
	}
	srcDB, err := db.Open(srcCfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer srcDB.Close()

	mediaDir := filepath.Join(srcTmp, "cloud_movies")
	_ = os.MkdirAll(mediaDir, 0o755)
	if err := srcCfg.Update(func(c *config.Config) error {
		c.EnableQuickConnect = false
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	libSvc := library.NewService(srcDB.DB, srcCfg, nil)
	lib, err := libSvc.CreateLibrary(ctx, "云端电影", library.TypeMovie, []string{mediaDir})
	if err != nil {
		t.Fatal(err)
	}
	if err := libSvc.SetScanInterval(ctx, lib.ID, 45); err != nil {
		t.Fatal(err)
	}

	// Seed custom quality profile, virtual mount, and encrypted notification channel.
	now := "2026-12-08T00:00:00Z"
	if _, err := srcDB.ExecContext(ctx, `
		INSERT INTO quality_profiles(id, name, description, rules_json, is_default, created_at, updated_at)
		VALUES('anime_4k', 'Anime 4K HDR', 'Prefer 2160p HDR HEVC', '{"preferred_resolutions":["2160p"],"min_confidence":0.85,"min_score":60}', 0, ?, ?)
	`, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := srcDB.ExecContext(ctx, `
		INSERT INTO virtual_mounts(id, name, plugin_id, remote_path, target_library_id, enabled, sync_cursor, last_status, last_error, mounted_count, created_at, updated_at)
		VALUES('vm-1', '115电影挂载', 'example-v2', '/movies', ?, 1, 'cur-1', 'completed', '', 42, ?, ?)
	`, lib.ID, now, now); err != nil {
		t.Fatal(err)
	}
	secretEndpointPlain := "https://hooks.example.com/services/SUPER_SECRET_WEBHOOK_TOKEN"
	secretSignPlain := "SUPER_SECRET_HMAC_KEY_999"
	endpointEnc := "ENC_ENDPOINT_CIPHERTEXT_DO_NOT_EXPORT"
	secretEnc := "ENC_SECRET_CIPHERTEXT_DO_NOT_EXPORT"
	if _, err := srcDB.ExecContext(ctx, `
		INSERT INTO notification_channels(id, name, kind, endpoint_enc, secret_enc, events_json, enabled, last_error, created_at, updated_at)
		VALUES('nc-1', '家庭播报群', 'webhook', ?, ?, '["intent.fulfilled","intent.awaiting_confirm"]', 1, '', ?, ?)
	`, endpointEnc, secretEnc, now, now); err != nil {
		t.Fatal(err)
	}
	botCredEnc := "ENC_BOT_SECRET_DO_NOT_EXPORT"
	if _, err := srcDB.ExecContext(ctx, `
		INSERT INTO im_bots(id, name, platform, transport, credentials_enc, settings_json, enabled, status, last_error, created_at, updated_at)
		VALUES('bot-1', '家庭追剧机器人', 'telegram', 'long_poll', ?, '{"default_autonomy_mode":"auto"}', 1, 'stopped', '', ?, ?)
	`, botCredEnc, now, now); err != nil {
		t.Fatal(err)
	}

	svcSrc := NewService(srcDB.DB, srcCfg, nil, nil)
	bundle, err := svcSrc.Export(ctx)
	if err != nil {
		t.Fatalf("v2 Export failed: %v", err)
	}
	if bundle.SchemaVersion != "2.0" {
		t.Fatalf("expected schema_version 2.0, got %q", bundle.SchemaVersion)
	}
	if len(bundle.QualityProfiles) < 4 || len(bundle.VirtualMounts) != 1 || len(bundle.NotificationChannels) != 1 || len(bundle.IMBots) != 1 {
		t.Fatalf("unexpected v2 bundle sections: profiles=%d mounts=%d channels=%d bots=%d",
			len(bundle.QualityProfiles), len(bundle.VirtualMounts), len(bundle.NotificationChannels), len(bundle.IMBots))
	}
	if !bundle.NotificationChannels[0].RequiresSecretReentry || !bundle.IMBots[0].RequiresSecretReentry {
		t.Fatalf("expected RequiresSecretReentry=true on exported notification channel and im bot")
	}

	rawJSON, _ := json.Marshal(bundle)
	rawStr := string(rawJSON)
	for _, forbidden := range []string{secretEndpointPlain, secretSignPlain, endpointEnc, secretEnc, botCredEnc} {
		if strings.Contains(rawStr, forbidden) {
			t.Fatalf("v2 export leaked sensitive notification material %q", forbidden)
		}
	}

	// Import v2.0 bundle into a clean destination instance.
	dstTmp := t.TempDir()
	dstCfg, _ := config.NewManager(filepath.Join(dstTmp, "cfg"), filepath.Join(dstTmp, "data"))
	dstDB, _ := db.Open(dstCfg.DBPath())
	defer dstDB.Close()

	svcDst := NewService(dstDB.DB, dstCfg, nil, nil)
	rep, err := svcDst.Import(ctx, *bundle, ImportOptions{ValidateDirs: true})
	if err != nil || !rep.Applied {
		t.Fatalf("v2 Import failed: rep=%+v err=%v", rep, err)
	}
	if rep.QualityProfilesApplied < 4 || rep.VirtualMountsApplied != 1 {
		t.Fatalf("expected quality profiles & virtual mount restored, got %+v", rep)
	}
	if len(rep.Preflight.Warnings) == 0 || !strings.Contains(strings.Join(rep.Preflight.Warnings, "\n"), "家庭播报群") || !strings.Contains(strings.Join(rep.Preflight.Warnings, "\n"), "家庭追剧机器人") {
		t.Fatalf("expected warnings instructing re-entry for notification channel and im bot, got %+v", rep.Preflight.Warnings)
	}
	if rep.Preflight.IMBotsCount != 1 {
		t.Fatalf("expected IMBotsCount=1, got %d", rep.Preflight.IMBotsCount)
	}

	// Verify EnableQuickConnect and library scan_interval_mins survive v2.0 round-trip.
	if dstCfg.Get().EnableQuickConnect {
		t.Fatalf("expected EnableQuickConnect=false preserved on import, got true")
	}
	var importedScanMins int
	if err := dstDB.QueryRowContext(ctx, `SELECT scan_interval_mins FROM libraries WHERE name = '云端电影'`).Scan(&importedScanMins); err != nil || importedScanMins != 45 {
		t.Fatalf("expected library scan_interval_mins=45 preserved on import, got %d err=%v", importedScanMins, err)
	}

	// Verify restored custom quality profile and virtual mount mapped to destination library_id.
	var qpName string
	if err := dstDB.QueryRowContext(ctx, `SELECT name FROM quality_profiles WHERE id = 'anime_4k'`).Scan(&qpName); err != nil || qpName != "Anime 4K HDR" {
		t.Fatalf("restored custom quality profile mismatch: name=%q err=%v", qpName, err)
	}
	var vmLibID, vmRemote string
	if err := dstDB.QueryRowContext(ctx, `SELECT target_library_id, remote_path FROM virtual_mounts WHERE plugin_id = 'example-v2'`).Scan(&vmLibID, &vmRemote); err != nil || vmLibID == "" || vmRemote != "/movies" {
		t.Fatalf("restored virtual mount mismatch: lib=%q remote=%q err=%v", vmLibID, vmRemote, err)
	}
	// Notification channels are NOT auto-inserted without secrets (zero-trust).
	var ncCount int
	_ = dstDB.QueryRowContext(ctx, `SELECT COUNT(1) FROM notification_channels`).Scan(&ncCount)
	if ncCount != 0 {
		t.Fatalf("expected 0 broken notification_channels rows inserted without credentials, got %d", ncCount)
	}
	var botCount int
	_ = dstDB.QueryRowContext(ctx, `SELECT COUNT(1) FROM im_bots`).Scan(&botCount)
	if botCount != 0 {
		t.Fatalf("expected 0 broken im_bots rows inserted without credentials, got %d", botCount)
	}

	// Backward compatibility: importing a valid legacy schema_version "1.0" bundle MUST still succeed!
	v1Bundle := ConfigBundle{
		Schema:        BundleSchemaName,
		SchemaVersion: LegacySchemaVersion1_0,
		AppName:       config.AppName,
		AppVersion:    "0.3.0",
		ExportedAtUTC: now,
		Settings: ExportSettings{
			ServerName: "legacy-v1-box",
			Language:   "zh-CN",
		},
		Libraries:          []ExportLibrary{},
		WatchDirs:          []ExportWatchDir{},
		StrmTasks:          []ExportStrmTask{},
		Plugins:            []ExportPlugin{},
		PendingCredentials: []CredentialPrompt{},
	}
	v1Sum, err := computeBundleChecksum(v1Bundle)
	if err != nil {
		t.Fatal(err)
	}
	v1Bundle.ChecksumSHA256 = v1Sum

	v1Rep, err := svcDst.Import(ctx, v1Bundle, ImportOptions{ValidateDirs: false})
	if err != nil || !v1Rep.Applied {
		t.Fatalf("expected legacy v1.0 bundle import to succeed, got rep=%+v err=%v", v1Rep, err)
	}
	if dstCfg.Get().ServerName != "legacy-v1-box" {
		t.Fatalf("expected legacy v1.0 settings applied, got %q", dstCfg.Get().ServerName)
	}

	// Verify legacy strm_tasks entries migrate cleanly into virtual_mounts(sync_mode='strm').
	legacyStrmBundle := ConfigBundle{
		Schema:        BundleSchemaName,
		SchemaVersion: LegacySchemaVersion1_0,
		AppName:       config.AppName,
		AppVersion:    "0.3.0",
		ExportedAtUTC: now,
		Settings: ExportSettings{
			ServerName: "legacy-strm-box",
			Language:   "zh-CN",
		},
		Libraries: []ExportLibrary{},
		WatchDirs: []ExportWatchDir{},
		StrmTasks: []ExportStrmTask{
			{
				Name:              "旧版云盘任务",
				PluginID:          "legacy-cloud",
				RemotePath:        "/legacy-movies",
				TargetLibraryName: "云端电影",
				TargetDir:         "",
				CronExpr:          "*/30 * * * *",
				Enabled:           true,
			},
		},
		Plugins:            []ExportPlugin{},
		PendingCredentials: []CredentialPrompt{},
	}
	lsSum, err := computeBundleChecksum(legacyStrmBundle)
	if err != nil {
		t.Fatal(err)
	}
	legacyStrmBundle.ChecksumSHA256 = lsSum
	lsRep, err := svcDst.Import(ctx, legacyStrmBundle, ImportOptions{ValidateDirs: false})
	if err != nil || !lsRep.Applied {
		t.Fatalf("expected legacy strm_tasks import to succeed, got rep=%+v err=%v", lsRep, err)
	}
	var migMode, migDir string
	if err := dstDB.QueryRowContext(ctx, `SELECT sync_mode, local_strm_dir FROM virtual_mounts WHERE plugin_id = 'legacy-cloud' AND remote_path = '/legacy-movies'`).Scan(&migMode, &migDir); err != nil {
		t.Fatalf("expected legacy strm_task migrated to virtual_mounts: %v", err)
	}
	if migMode != "strm" || migDir == "" {
		t.Fatalf("expected sync_mode=strm and non-empty default local_strm_dir, got mode=%q dir=%q", migMode, migDir)
	}
}
