package scraper

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func rg10SubtitleBody(kind byte, n int) []byte {
	data := make([]byte, n)
	for j := range data {
		data[j] = byte('A' + (j+int(kind))%26)
	}
	return data
}

// TestRG10SubtitleDownloadRejectsNonLocalMediaPath: R-G10 — mediaPath must be
// an absolute local filesystem path. A plugin:// (or http(s)://) reference
// must be rejected up front instead of mkdir-ing a "plugin:" directory in the
// working directory (path confusion via URL-scheme paths).
func TestRG10SubtitleDownloadRejectsNonLocalMediaPath(t *testing.T) {
	cwd, _ := os.Getwd()
	for _, bad := range []string{
		"plugin://pan115/movies/x.mkv",
		"https://example.com/library/x.mkv",
		"http://example.com/library/x.mkv",
		"relative/path/x.mkv",
		"",
		"   ",
	} {
		err := validateSubtitleMediaPath(bad)
		if err == nil {
			t.Fatalf("mediaPath %q must be rejected", bad)
		}
	}
	// The defective implementation would have created "plugin:" (and
	// "relative:") directories under the CWD once a download succeeded.
	for _, dir := range []string{"plugin:", "relative:"} {
		if _, statErr := os.Stat(filepath.Join(cwd, dir)); statErr == nil {
			t.Fatalf("side-effect directory %q must not be created", dir)
		}
	}
	// Absolute local paths pass.
	if err := validateSubtitleMediaPath(filepath.Join(cwd, "movies", "x.mkv")); err != nil {
		t.Fatalf("absolute local mediaPath must be accepted: %v", err)
	}
}

// TestRG10SubtitleMediaPathValidatedBeforeNetwork: the media path check must
// run before any network I/O in DownloadSubtitleToMedia.
func TestRG10SubtitleMediaPathValidatedBeforeNetwork(t *testing.T) {
	svc := NewService(nil, nil, nil, nil)
	_, err := svc.DownloadSubtitleToMedia(context.Background(), "plugin://pan115/x.mkv", "", "srt", "zh")
	if err == nil {
		t.Fatal("plugin:// mediaPath must be rejected")
	}
	if !strings.Contains(err.Error(), "本地") {
		t.Fatalf("rejection must be the local-path validation error, got: %v", err)
	}
}

// TestRG10SubtitleConcurrentWritesUseUniqueTempFiles: R-G10 — the temp file
// must be unique per download (os.CreateTemp in the target directory) instead
// of a fixed "<target>.yijie.tmp" that concurrent downloads overwrite and
// rename mid-write, producing torn subtitle files (CWE-379).
func TestRG10SubtitleConcurrentWritesUseUniqueTempFiles(t *testing.T) {
	const n = 16
	payloads := make([][]byte, n)
	for i := range payloads {
		payloads[i] = rg10SubtitleBody(byte(i), 4096*(i+1))
	}
	tmpDir := t.TempDir()
	target := filepath.Join(tmpDir, "movie.zh.srt")

	var wg sync.WaitGroup
	errs := make([]error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			errs[idx] = writeSubtitleAtomic(target, payloads[idx])
		}(i)
	}
	wg.Wait()

	for i := 0; i < n; i++ {
		if errs[i] != nil {
			t.Fatalf("write #%d failed: %v", i, errs[i])
		}
	}
	got, readErr := os.ReadFile(target)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if !isKnownRg10Payload(payloads, got) {
		t.Fatalf("concurrent writes tore the file (%d bytes, no payload matches)", len(got))
	}
	// No temp leftovers.
	entries, _ := os.ReadDir(tmpDir)
	for _, e := range entries {
		if e.Name() != filepath.Base(target) {
			t.Fatalf("temp file leftover: %s", e.Name())
		}
	}
}

func TestWriteSubtitleAtomicPermissions(t *testing.T) {
	target := filepath.Join(t.TempDir(), "movie.zh.srt")
	for _, mode := range []os.FileMode{0o644, 0o640, 0o600} {
		if mode != 0o644 {
			if err := os.Chmod(target, mode); err != nil {
				t.Fatal(err)
			}
		}
		if err := writeSubtitleAtomic(target, []byte("subtitle")); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(target)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != mode {
			t.Errorf("subtitle mode = %04o, want %04o", got, mode)
		}
	}
}

func isKnownRg10Payload(payloads [][]byte, got []byte) bool {
	for _, p := range payloads {
		if len(p) == len(got) && string(p) == string(got) {
			return true
		}
	}
	return false
}
