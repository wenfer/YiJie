package organize

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"yijie/internal/config"
	"yijie/internal/db"
	"yijie/internal/kernel"
	"yijie/internal/library"
	"yijie/internal/telemetry"
)

func setupIntakeTestEnv(t *testing.T) (context.Context, *config.Manager, *Service, string, string, string) {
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

	dlDir := filepath.Join(tmp, "downloads")
	libDir := filepath.Join(tmp, "movies")
	_ = os.MkdirAll(dlDir, 0o755)
	_ = os.MkdirAll(libDir, 0o755)

	if err := cfg.Update(func(c *config.Config) error {
		c.MediaDirs = []string{dlDir, libDir}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	lib, err := libSvc.CreateLibrary(ctx, "电影", library.TypeMovie, []string{libDir})
	if err != nil {
		t.Fatal(err)
	}
	return ctx, cfg, orgSvc, dlDir, libDir, lib.ID
}

func TestIntakeLocalFileModesAndEXDEVFallback(t *testing.T) {
	ctx, cfg, orgSvc, dlDir, _, libID := setupIntakeTestEnv(t)

	// 1. Default hardlink keeps seeding source untouched with shared inode.
	srcHardlink := filepath.Join(dlDir, "Dune.Part.Two.2024.2160p.mkv")
	if err := os.WriteFile(srcHardlink, []byte("dune-hardlink"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := orgSvc.IntakeLocalFile(ctx, kernel.LocalIntakeRequest{
		SourcePath:      srcHardlink,
		TargetLibraryID: libID,
		Work: &kernel.Work{
			ID:    "w1",
			Kind:  kernel.WorkKindMovie,
			Title: "Dune Part Two",
			Year:  2024,
		},
	})
	if err != nil {
		t.Fatalf("hardlink intake failed: %v", err)
	}
	if res.ModeUsed != config.LocalTransferIntakeHardlink {
		t.Fatalf("expected hardlink mode, got %q", res.ModeUsed)
	}
	if !strings.Contains(res.FinalPath, "Dune Part Two (2024)") {
		t.Fatalf("expected standardized library path, got %q", res.FinalPath)
	}
	sInfo, _ := os.Stat(srcHardlink)
	dInfo, _ := os.Stat(res.FinalPath)
	if !os.SameFile(sInfo, dInfo) {
		t.Fatalf("expected same inode for hardlink source & target")
	}

	// 2. EXDEV fallback degrades hardlink to readonly_mount without duplicating disk usage.
	srcExdev := filepath.Join(dlDir, "Arrival.2016.mkv")
	if err := os.WriteFile(srcExdev, []byte("arrival-exdev"), 0o644); err != nil {
		t.Fatal(err)
	}
	orgSvc.WithLinkFn(func(_, _ string) error {
		return &os.LinkError{Op: "link", Err: syscall.EXDEV}
	})
	resExdev, err := orgSvc.IntakeLocalFile(ctx, kernel.LocalIntakeRequest{
		SourcePath:      srcExdev,
		TargetLibraryID: libID,
		Work:            &kernel.Work{ID: "w2", Kind: kernel.WorkKindMovie, Title: "Arrival", Year: 2016},
	})
	if err != nil {
		t.Fatalf("EXDEV fallback failed: %v", err)
	}
	if resExdev.ModeUsed != config.LocalTransferIntakeReadonlyMount || resExdev.FinalPath != srcExdev {
		t.Fatalf("expected EXDEV fallback to readonly_mount in-place, got %+v", resExdev)
	}
	orgSvc.WithLinkFn(os.Link)

	// 3. Explicit readonly_mount mounts in place.
	_ = cfg.Update(func(c *config.Config) error {
		c.LocalTransferIntakeMode = config.LocalTransferIntakeReadonlyMount
		return nil
	})
	resRO, err := orgSvc.IntakeLocalFile(ctx, kernel.LocalIntakeRequest{
		SourcePath:      srcExdev,
		TargetLibraryID: libID,
		Work:            &kernel.Work{ID: "w2", Kind: kernel.WorkKindMovie, Title: "Arrival", Year: 2016},
	})
	if err != nil || resRO.ModeUsed != config.LocalTransferIntakeReadonlyMount || resRO.FinalPath != srcExdev {
		t.Fatalf("expected readonly_mount in-place, got %+v err=%v", resRO, err)
	}

	// 4. Copy mode duplicates file with distinct inode and keeps source intact.
	_ = cfg.Update(func(c *config.Config) error {
		c.LocalTransferIntakeMode = config.LocalTransferIntakeCopy
		return nil
	})
	srcCopy := filepath.Join(dlDir, "Blade.Runner.2049.mkv")
	if err := os.WriteFile(srcCopy, []byte("br2049-copy"), 0o644); err != nil {
		t.Fatal(err)
	}
	resCopy, err := orgSvc.IntakeLocalFile(ctx, kernel.LocalIntakeRequest{
		SourcePath:      srcCopy,
		TargetLibraryID: libID,
		Work:            &kernel.Work{ID: "w3", Kind: kernel.WorkKindMovie, Title: "Blade Runner 2049", Year: 2017},
	})
	if err != nil {
		t.Fatalf("copy intake failed: %v", err)
	}
	if resCopy.ModeUsed != config.LocalTransferIntakeCopy || resCopy.FinalPath == srcCopy {
		t.Fatalf("expected copy mode at target path, got %+v", resCopy)
	}
	cSrcInfo, _ := os.Stat(srcCopy)
	cDstInfo, _ := os.Stat(resCopy.FinalPath)
	if cSrcInfo == nil || cDstInfo == nil || os.SameFile(cSrcInfo, cDstInfo) {
		t.Fatalf("expected copy mode to keep source and create distinct inode")
	}

	// 5. Move mode moves file into library and removes source.
	_ = cfg.Update(func(c *config.Config) error {
		c.LocalTransferIntakeMode = config.LocalTransferIntakeMove
		return nil
	})
	srcMove := filepath.Join(dlDir, "Interstellar.2014.mkv")
	if err := os.WriteFile(srcMove, []byte("interstellar-move"), 0o644); err != nil {
		t.Fatal(err)
	}
	resMove, err := orgSvc.IntakeLocalFile(ctx, kernel.LocalIntakeRequest{
		SourcePath:      srcMove,
		TargetLibraryID: libID,
		Work:            &kernel.Work{ID: "w4", Kind: kernel.WorkKindMovie, Title: "Interstellar", Year: 2014},
	})
	if err != nil {
		t.Fatalf("move intake failed: %v", err)
	}
	if resMove.ModeUsed != config.LocalTransferIntakeMove {
		t.Fatalf("expected move mode, got %q", resMove.ModeUsed)
	}
	if _, statErr := os.Stat(srcMove); !os.IsNotExist(statErr) {
		t.Fatalf("expected move source removed, got err=%v", statErr)
	}
	if _, statErr := os.Stat(resMove.FinalPath); statErr != nil {
		t.Fatalf("expected moved target present: %v", statErr)
	}
}

func TestIntakeLocalFileRejectsUnauthorizedPathsAndSymlinkEscapes(t *testing.T) {
	ctx, _, orgSvc, dlDir, _, libID := setupIntakeTestEnv(t)

	// Path outside any MediaDirs or Library path must be rejected.
	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "secret.mkv")
	if err := os.WriteFile(outsideFile, []byte("outside"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := orgSvc.IntakeLocalFile(ctx, kernel.LocalIntakeRequest{
		SourcePath:      outsideFile,
		TargetLibraryID: libID,
	}); err == nil {
		t.Fatalf("expected unauthorized root path rejected")
	}

	// Relative path must be rejected.
	if _, err := orgSvc.IntakeLocalFile(ctx, kernel.LocalIntakeRequest{
		SourcePath:      "relative/movie.mkv",
		TargetLibraryID: libID,
	}); err == nil {
		t.Fatalf("expected relative path rejected")
	}

	// Symlink inside downloads pointing outside must be rejected.
	escapeLink := filepath.Join(dlDir, "escape.mkv")
	if err := os.Symlink(outsideFile, escapeLink); err != nil {
		t.Fatalf("symlink failed: %v", err)
	}
	if _, err := orgSvc.IntakeLocalFile(ctx, kernel.LocalIntakeRequest{
		SourcePath:      escapeLink,
		TargetLibraryID: libID,
	}); err == nil {
		t.Fatalf("expected symlink escape outside authorized root rejected")
	}
}
