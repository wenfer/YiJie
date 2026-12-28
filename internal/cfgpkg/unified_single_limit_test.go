package cfgpkg

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUnifiedNonDBEntryPerEntryLiveLimit(t *testing.T) {
	origJSON := maxUnifiedJSONEntryBytes
	maxUnifiedJSONEntryBytes = 1024
	t.Cleanup(func() { maxUnifiedJSONEntryBytes = origJSON })
	origTotal := maxUnifiedExtractedBytes
	maxUnifiedExtractedBytes = 1024 * 1024
	t.Cleanup(func() { maxUnifiedExtractedBytes = origTotal })

	build := func(name string, size int) []byte {
		var buf bytes.Buffer
		gw := gzip.NewWriter(&buf)
		tw := tar.NewWriter(gw)
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(size)}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(bytes.Repeat([]byte("x"), size)); err != nil {
			t.Fatal(err)
		}
		_ = tw.Close()
		_ = gw.Close()
		return buf.Bytes()
	}

	// Non-.db entry over the per-entry limit is rejected and its temp file removed.
	dest := t.TempDir()
	if _, err := extractUnifiedArchiveToDir(bytes.NewReader(build("manifest.json", 2048)), dest); err == nil || !strings.Contains(err.Error(), "单条大小上限") {
		t.Fatalf("expected per-entry size limit error, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(dest, "manifest.json")); !os.IsNotExist(err) {
		t.Fatalf("rejected entry must not remain on disk, stat err=%v", err)
	}

	// .db entry is only bounded by the total limit, not the JSON per-entry cap.
	destDB := t.TempDir()
	if _, err := extractUnifiedArchiveToDir(bytes.NewReader(build("data.db", 4096)), destDB); err != nil {
		t.Fatalf(".db entry should bypass JSON per-entry limit, got %v", err)
	}
	if info, err := os.Stat(filepath.Join(destDB, "data.db")); err != nil || info.Size() != 4096 {
		t.Fatalf("expected 4096-byte .db extracted, info=%v err=%v", info, err)
	}
}
