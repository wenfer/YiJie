package strm

import (
	"strings"
	"testing"

	"yijie/sdk/pluginv2"
)

// TestRG10StrmContentIsSingleLineURL: R-G10 — buildStrmContent must strip
// embedded CR/LF (and other ASCII control characters) from the pluginID and
// RemoteRef so the .strm file always contains exactly one URL line plus one
// meta line. An upstream filename/id containing a newline could otherwise
// inject arbitrary lines that the library parser treats as the play target
// (CWE-93).
func TestRG10StrmContentIsSingleLineURL(t *testing.T) {
	e := pluginv2.StorageEntry{
		Name:      "movie.mkv",
		RemoteRef: "movies/evil\r\n#INJECTED-LINE\nmore/x.mkv",
	}
	content := buildStrmContent("pan115", e)

	// URL line + meta line + trailing newline => exactly two newlines.
	if strings.Count(content, "\n") != 2 {
		t.Fatalf("strm content must be exactly one URL line + one meta line, got %q", content)
	}
	lines := strings.Split(strings.TrimSuffix(content, "\n"), "\n")
	if !strings.HasPrefix(lines[0], "plugin://pan115/") {
		t.Fatalf("first line must start with plugin://pan115/, got %q", lines[0])
	}
	if strings.Contains(content, "\r") {
		t.Fatalf("strm content must not contain CR, got %q", content)
	}
	// Note: a '#' INSIDE the URL line is legal (comment detection is
	// line-prefix based); only injected extra lines would be dangerous.
}

// TestRG10StrmContentSanitizesPluginID: a plugin id carrying control
// characters must not be able to break the single-line URL contract either.
func TestRG10StrmContentSanitizesPluginID(t *testing.T) {
	e := pluginv2.StorageEntry{Name: "movie.mkv", RemoteRef: "movies/x.mkv"}
	content := buildStrmContent("pan115\r\n#injected", e)

	if strings.Count(content, "\n") != 2 {
		t.Fatalf("strm content must stay two lines, got %q", content)
	}
	lines := strings.Split(strings.TrimSuffix(content, "\n"), "\n")
	if !strings.HasPrefix(lines[0], "plugin://pan115") {
		t.Fatalf("plugin id must be sanitized, got %q", lines[0])
	}
}
