//go:build unix

package organize

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"yijie/internal/config"
	"yijie/internal/db"
	"yijie/internal/kernel"
	"yijie/internal/library"
	"yijie/internal/telemetry"
)

func setupIntakeB1Service(t *testing.T) (context.Context, *config.Manager, *db.DB, *library.Service, *Service) {
	t.Helper()
	ctx := context.Background()
	tmp := t.TempDir()
	cfg, err := config.NewManager(filepath.Join(tmp, "cfg"), filepath.Join(tmp, "data"))
	if err != nil {
		t.Fatal(err)
	}
	d, err := db.Open(cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	events := telemetry.NewEventStore(d.DB, nil)
	libSvc := library.NewService(d.DB, cfg, events)
	orgSvc := NewService(d.DB, cfg, libSvc, events)
	return ctx, cfg, d, libSvc, orgSvc
}

func TestB1IntakeLocalFileAuthorizesWatchDirsRoot(t *testing.T) {
	ctx, cfg, _, libSvc, orgSvc := setupIntakeB1Service(t)
	tmp := t.TempDir()
	watchDir := filepath.Join(tmp, "downloads-only")
	libDir := filepath.Join(tmp, "movies-lib")
	_ = os.MkdirAll(watchDir, 0o755)
	_ = os.MkdirAll(libDir, 0o755)

	lib, err := libSvc.CreateLibrary(ctx, "电影", library.TypeMovie, []string{libDir})
	if err != nil {
		t.Fatal(err)
	}
	// watchDir 故意不放进 cfg.MediaDirs，仅登记在 watch_dirs 中（ADR-007 §2 授权根）。
	if err := cfg.Update(func(c *config.Config) error {
		c.MediaDirs = []string{filepath.Join(tmp, "unrelated-media")}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := orgSvc.CreateWatchDir(ctx, WatchDir{
		Name:            "仅监控目录授权",
		SourcePath:      watchDir,
		TargetLibraryID: lib.ID,
		TargetRootPath:  libDir,
		Mode:            ModeHardlink,
	}); err != nil {
		t.Fatal(err)
	}

	src := filepath.Join(watchDir, "WatchRoot.2025.1080p.mkv")
	if err := os.WriteFile(src, []byte("WATCH_DIR_CONTENT"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := orgSvc.IntakeLocalFile(ctx, kernel.LocalIntakeRequest{
		SourcePath:      src,
		TargetLibraryID: lib.ID,
	})
	if err != nil {
		t.Fatalf("IntakeLocalFile from watch_dirs root must succeed without extra MediaDirs entry, got err=%v", err)
	}
	if res.FinalPath == "" {
		t.Fatal("expected non-empty FinalPath")
	}

	// SQL 查询失败必须显式返回错误而非静默吞掉后报「不在白名单」。
	if _, err := orgSvc.db.ExecContext(ctx, `ALTER TABLE watch_dirs RENAME TO watch_dirs_b1_hidden`); err != nil {
		t.Fatal(err)
	}
	if _, err := orgSvc.IntakeLocalFile(ctx, kernel.LocalIntakeRequest{SourcePath: src, TargetLibraryID: lib.ID}); err == nil {
		t.Fatal("expected IntakeLocalFile to surface watch_dirs SQL error instead of silently swallowing")
	}
}

func TestB1IntakeLocalFileNeverOverwritesCollidingTargets(t *testing.T) {
	ctx, cfg, _, libSvc, orgSvc := setupIntakeB1Service(t)
	tmp := t.TempDir()
	watchDir := filepath.Join(tmp, "dl")
	libDir := filepath.Join(tmp, "lib")
	_ = os.MkdirAll(watchDir, 0o755)
	_ = os.MkdirAll(libDir, 0o755)

	lib, err := libSvc.CreateLibrary(ctx, "电影", library.TypeMovie, []string{libDir})
	if err != nil {
		t.Fatal(err)
	}
	// 本用例专注验证落盘防覆盖：显式把下载目录放进 MediaDirs 授权根。
	if err := cfg.Update(func(c *config.Config) error {
		c.MediaDirs = []string{watchDir}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	for _, mode := range []string{config.LocalTransferIntakeCopy, config.LocalTransferIntakeMove} {
		t.Run(mode, func(t *testing.T) {
			if err := cfg.Update(func(c *config.Config) error {
				c.LocalTransferIntakeMode = mode
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			src := filepath.Join(watchDir, "Clash.2024.1080p.mkv")
			payload := []byte("NEW_SOURCE_MEDIA_BYTES")
			if err := os.WriteFile(src, payload, 0o644); err != nil {
				t.Fatal(err)
			}
			parsed := buildIntakeParsedMedia(src, kernel.LocalIntakeRequest{TargetLibraryID: lib.ID})
			targetPath, err := BuildTargetPath(libDir, "", src, parsed)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Dir(targetPath), 0o755); err != nil {
				t.Fatal(err)
			}
			sum := sha256.Sum256([]byte(src))
			tag := hex.EncodeToString(sum[:])[:8]
			ext := filepath.Ext(targetPath)
			stem := targetPath[:len(targetPath)-len(ext)]
			altPath := fmt.Sprintf("%s [%s]%s", stem, tag, ext)

			origTarget := []byte("PREEXISTING_USER_FILE_1")
			origAlt := []byte("PREEXISTING_USER_FILE_2")
			if err := os.WriteFile(targetPath, origTarget, 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(altPath, origAlt, 0o644); err != nil {
				t.Fatal(err)
			}

			res, err := orgSvc.IntakeLocalFile(ctx, kernel.LocalIntakeRequest{
				SourcePath:      src,
				TargetLibraryID: lib.ID,
			})
			if err != nil {
				t.Fatalf("expected collision to pick fresh candidate and succeed, got err=%v", err)
			}
			if res.FinalPath == targetPath || res.FinalPath == altPath {
				t.Fatalf("expected a fresh non-colliding path distinct from occupied target and alt, got %s", res.FinalPath)
			}
			gotTarget, _ := os.ReadFile(targetPath)
			gotAlt, _ := os.ReadFile(altPath)
			if string(gotTarget) != string(origTarget) {
				t.Fatalf("existing target file was overwritten! got %q", gotTarget)
			}
			if string(gotAlt) != string(origAlt) {
				t.Fatalf("existing altPath file was overwritten! got %q", gotAlt)
			}
			gotFinal, err := os.ReadFile(res.FinalPath)
			if err != nil || string(gotFinal) != string(payload) {
				t.Fatalf("new file content mismatch: %q err=%v", gotFinal, err)
			}
			if mode == config.LocalTransferIntakeMove {
				if _, err := os.Stat(src); !os.IsNotExist(err) {
					t.Fatalf("move mode should remove source after successful move, stat err=%v", err)
				}
			}
		})
	}
}
