package cfgpkg

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"yijie/internal/config"
	"yijie/internal/db"
)

func b1NewCfgPkgSvc(t *testing.T, dir, serverName, tmdbKey string) (*config.Manager, *db.DB, *Service, string) {
	t.Helper()
	cfg, err := config.NewManager(filepath.Join(dir, "cfg"), filepath.Join(dir, "data"))
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Update(func(c *config.Config) error {
		c.ServerName = serverName
		c.TMDBAPIKey = tmdbKey
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	d, err := db.Open(cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	svc := NewService(d.DB, cfg, nil, nil)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := d.ExecContext(context.Background(), `INSERT INTO libraries(id, name, type, paths_json, created_at, updated_at) VALUES(?, ?, 'movie', '[]', ?, ?)`,
		"lib_"+serverName, serverName+"Lib", now, now); err != nil {
		t.Fatal(err)
	}
	return cfg, d, svc, serverName + "Lib"
}

// R-M19a: 超过 256MiB（压缩后和解压后均超 256MiB）的真实 SQLite 快照可通过流式预检与恢复暂存。
func TestB1UnifiedLargeArchiveOver256MBPreflightAndRestore(t *testing.T) {
	ctx := context.Background()
	srcCfg, srcDB, srcSvc, srcLibName := b1NewCfgPkgSvc(t, t.TempDir(), "BigSrc", "k")
	_ = srcCfg

	// Insert 18 x 16MiB incompressible random blobs => ~288MiB DB (> 256MiB compressed & uncompressed).
	if _, err := srcDB.Exec(`CREATE TABLE b1_large_payloads(id INTEGER PRIMARY KEY, data BLOB)`); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 18; i++ {
		if _, err := srcDB.Exec(`INSERT INTO b1_large_payloads(data) VALUES (randomblob(16777216))`); err != nil {
			t.Fatal(err)
		}
	}

	var archiveBytes []byte
	{
		// Use streaming export to a file to avoid RAM blowup, then also keep compatibility check.
		f, err := os.CreateTemp(t.TempDir(), "big-unified-*.tar.gz")
		if err != nil {
			t.Fatal(err)
		}
		man, wErr := srcSvc.WriteUnifiedBackup(ctx, f)
		_ = f.Close()
		if wErr != nil {
			t.Fatalf("streaming export failed: %v", wErr)
		}
		if man.DBSizeBytes < 256*1024*1024 {
			t.Fatalf("test fixture DB too small: %d", man.DBSizeBytes)
		}
		archiveBytes, _ = os.ReadFile(f.Name())
	}
	if int64(len(archiveBytes)) <= 256*1024*1024 {
		t.Fatalf("test archive compressed size should exceed 256MiB, got %d", len(archiveBytes))
	}

	// Legacy bytes preflight must also NOT reject >256MB archives.
	if pre, _ := srcSvc.PreflightUnifiedBackup(ctx, archiveBytes, false); !pre.Valid {
		t.Fatalf("PreflightUnifiedBackup rejected >256MB archive: %v", pre.Errors)
	}

	// File-based streaming preflight + token restore flow with integrity_check count <= 2.
	uploadPath := filepath.Join(t.TempDir(), "uploaded.tar.gz")
	if err := os.WriteFile(uploadPath, archiveBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	_, _, dstSvc, _ := b1NewCfgPkgSvc(t, t.TempDir(), "BigDst", "dst-key")

	beforeIC := db.IntegrityCheckCount()
	pre, token, err := dstSvc.PreflightUnifiedBackupFile(ctx, uploadPath, "", false)
	if err != nil || !pre.Valid || token == "" {
		t.Fatalf("PreflightUnifiedBackupFile failed: pre=%+v token=%q err=%v", pre, token, err)
	}
	rep, err := dstSvc.RestoreUnifiedBackupFromStaged(ctx, token, ImportOptions{})
	if err != nil || rep.StagedDBPath == "" {
		t.Fatalf("RestoreUnifiedBackupFromStaged failed: rep=%+v err=%v", rep, err)
	}
	if got := db.IntegrityCheckCount() - beforeIC; got > 2 {
		t.Fatalf("expected <=2 integrity_check runs across preflight+restore, got %d", got)
	}
	// Restart apply swaps DB atomically without further integrity_check beyond budget.
	if _, err := db.ApplyPendingRestore(dstSvc.cfg.DBPath(), dstSvc.cfg.BackupsDir()); err != nil {
		t.Fatalf("ApplyPendingRestore failed: %v", err)
	}
	if got := db.IntegrityCheckCount() - beforeIC; got > 2 {
		t.Fatalf("expected total integrity_check <=2 including startup swap, got %d", got)
	}

	// Reopen swapped DB directly and verify the big source library and payload table exist.
	rawDB, err := db.Open(dstSvc.cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer rawDB.Close()
	var cnt int
	if err := rawDB.QueryRow(`SELECT COUNT(1) FROM libraries WHERE name = ?`, srcLibName).Scan(&cnt); err != nil || cnt != 1 {
		t.Fatalf("expected source library in restored DB, cnt=%d err=%v", cnt, err)
	}
	var rows int
	if err := rawDB.QueryRow(`SELECT COUNT(1) FROM b1_large_payloads`).Scan(&rows); err != nil || rows != 18 {
		t.Fatalf("expected 18 large payload rows preserved, got %d err=%v", rows, err)
	}
}

// R-M19b: 恢复不再在线执行 s.Import（不提前改配置/写库、不显示实时生效），重启替换后再应用延后配置与 refills。
func TestB1UnifiedRestoreDefersImportUntilRestart(t *testing.T) {
	ctx := context.Background()
	_, _, srcSvc, srcLibName := b1NewCfgPkgSvc(t, t.TempDir(), "SrcBox", "src-tmdb")
	archive, _, err := srcSvc.ExportUnifiedBackup(ctx)
	if err != nil {
		t.Fatal(err)
	}

	dstCfg, dstDB, dstSvc, _ := b1NewCfgPkgSvc(t, t.TempDir(), "DstBox", "ORIGINAL_DST_KEY")
	// Add a window library that exists in live DB AFTER export.
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := dstDB.ExecContext(ctx, `INSERT INTO libraries(id, name, type, paths_json, created_at, updated_at) VALUES('lib_window', 'WindowAddedLib', 'movie', '[]', ?, ?)`, now, now); err != nil {
		t.Fatal(err)
	}

	rep, err := dstSvc.RestoreUnifiedBackup(ctx, archive, ImportOptions{
		Refills: map[string]string{"system:tmdb_api_key": "REFILLED_AFTER_RESTART_KEY"},
	})
	if err != nil {
		t.Fatalf("RestoreUnifiedBackup failed: %v", err)
	}
	if strings.Contains(rep.Message, "实时生效") || !strings.Contains(rep.Message, "重启") {
		t.Fatalf("expected restart-only message without 实时生效, got %q", rep.Message)
	}
	if got := dstCfg.Get().TMDBAPIKey; got != "ORIGINAL_DST_KEY" {
		t.Fatalf("R-M19 regression: online Import applied refill before restart, TMDBAPIKey=%q", got)
	}
	var onlineSrcLib int
	_ = dstDB.QueryRow(`SELECT COUNT(1) FROM libraries WHERE name = ?`, srcLibName).Scan(&onlineSrcLib)
	if onlineSrcLib != 0 {
		t.Fatalf("R-M19 regression: online Import merged snapshot libraries into live DB before restart (%d)", onlineSrcLib)
	}
	var onlineWin int
	_ = dstDB.QueryRow(`SELECT COUNT(1) FROM libraries WHERE name = ?`, "WindowAddedLib").Scan(&onlineWin)
	if onlineWin != 1 {
		t.Fatalf("expected window library still live before restart, got %d", onlineWin)
	}

	// Simulate restart: close live DB, open via OpenWithBackupDir (atomic swap at startup).
	_ = dstDB.Close()
	reopened, err := db.OpenWithBackupDir(dstCfg.DBPath(), dstCfg.BackupsDir())
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	svcAfterRestart := NewService(reopened.DB, dstCfg, nil, nil)
	repPost, err := svcAfterRestart.ApplyPendingPostRestore(ctx)
	if err != nil {
		t.Fatalf("ApplyPendingPostRestore failed: %v", err)
	}
	if repPost == nil {
		t.Fatal("expected pending post-restore config/refill report after restart")
	}
	if got := dstCfg.Get().TMDBAPIKey; got != "REFILLED_AFTER_RESTART_KEY" {
		t.Fatalf("expected refill applied after restart swap, got %q", got)
	}
	var finalWin, finalSrc int
	_ = reopened.QueryRow(`SELECT COUNT(1) FROM libraries WHERE name = 'WindowAddedLib'`).Scan(&finalWin)
	_ = reopened.QueryRow(`SELECT COUNT(1) FROM libraries WHERE name = ?`, srcLibName).Scan(&finalSrc)
	if finalWin != 0 || finalSrc != 1 {
		t.Fatalf("expected post-swap snapshot DB (win=%d, src=%d), want (0, 1)", finalWin, finalSrc)
	}
	// Second call is a no-op (single application, not repeated).
	again, err := svcAfterRestart.ApplyPendingPostRestore(ctx)
	if err != nil || again != nil {
		t.Fatalf("expected second post-restore apply to be a no-op, got %+v err=%v", again, err)
	}
}

// R-M19c: .tar.gz 纳入 ListBackups 列表且有保留清理；预检暂存 token 绑定 SHA-256 防篡改。
func TestB1UnifiedTarGZListedAndRetentionAndTokenBinding(t *testing.T) {
	ctx := context.Background()
	_, _, srcSvc, _ := b1NewCfgPkgSvc(t, t.TempDir(), "ListBox", "k")

	// Seed 15 fake unified tar.gz files with distinct mtimes plus 1 db backup; ListBackups must include .tar.gz.
	bDir := srcSvc.cfg.BackupsDir()
	if err := os.MkdirAll(bDir, 0o750); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 15; i++ {
		p := filepath.Join(bDir, fmt.Sprintf("yijie-unified-20260101-%06d.tar.gz", i))
		if err := os.WriteFile(p, []byte("gz-payload"), 0o600); err != nil {
			t.Fatal(err)
		}
		mt := time.Now().Add(time.Duration(i-15) * time.Minute)
		_ = os.Chtimes(p, mt, mt)
	}

	// Real streaming export written to a chosen file.
	archPath := filepath.Join(bDir, "yijie-unified-real.tar.gz")
	outF, err := os.Create(archPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srcSvc.WriteUnifiedBackup(ctx, outF); err != nil {
		_ = outF.Close()
		t.Fatal(err)
	}
	_ = outF.Close()
	// Total unified tar.gz now: 15 fake + 1 real = 16.
	if listPre, _ := db.ListBackups(ctx, bDir, false); len(listPre) != 16 {
		t.Fatalf("expected 16 unified tar.gz in list before prune, got %d", len(listPre))
	}
	sha := testFileSHA256(t, archPath)

	list, err := db.ListBackups(ctx, bDir, false)
	if err != nil {
		t.Fatal(err)
	}
	foundTarGZ := false
	for _, it := range list {
		if strings.HasSuffix(it.Name, ".tar.gz") {
			foundTarGZ = true
		}
	}
	if !foundTarGZ {
		t.Fatalf("R-M19 regression: ListBackups did not include .tar.gz files (%d items)", len(list))
	}

	// Retention prune keeps newest N unified archives.
	removed, err := db.PruneUnifiedBackups(bDir, 5)
	if err != nil {
		t.Fatalf("PruneUnifiedBackups failed: %v", err)
	}
	if removed != 11 {
		t.Fatalf("expected 11 oldest unified archives pruned out of 16, got %d", removed)
	}
	if _, err := os.Stat(archPath); err != nil {
		t.Fatalf("newest real unified archive should survive prune: %v", err)
	}

	// Token binding: tamper staged DB after preflight -> restore refuses.
	pre, token, err := srcSvc.PreflightUnifiedBackupFile(ctx, archPath, sha, false)
	if err != nil || !pre.Valid {
		t.Fatalf("expected valid preflight, got %+v err=%v", pre, err)
	}
	stagedDB := filepath.Join(bDir, ".unified-staging", token, "yijie.db")
	f, err := os.OpenFile(stagedDB, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.Write([]byte("tamper-bytes"))
	_ = f.Close()

	if _, err := srcSvc.RestoreUnifiedBackupFromStaged(ctx, token, ImportOptions{}); err == nil {
		t.Fatal("expected tampered staged DB rejected by SHA-256 binding despite prior preflight token")
	}
}

func testFileSHA256(t *testing.T, path string) string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(h.Sum(nil))
}
