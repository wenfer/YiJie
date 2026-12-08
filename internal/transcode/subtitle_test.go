package transcode

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSRTAndASSToVTTConversion(t *testing.T) {
	srt := "\uFEFF1\r\n00:00:01,250 --> 00:00:03,500\r\n你好，世界\r\n"
	vtt := SRTToVTT(srt)
	if !strings.HasPrefix(vtt, "WEBVTT\n") {
		t.Fatalf("expected WEBVTT header, got %q", vtt)
	}
	if !strings.Contains(vtt, "00:00:01.250 --> 00:00:03.500") || !strings.Contains(vtt, "你好，世界") {
		t.Fatalf("unexpected converted SRT->VTT: %q", vtt)
	}

	ass := "\uFEFF[Script Info]\nTitle: Test\n\n[Events]\nFormat: Layer, Start, End, Style, Name, MarginL, MarginR, MarginV, Effect, Text\nDialogue: 0,0:00:05.12,0:00:08.50,Default,,0,0,0,,{\\pos(100,200)\\an8}你好，世界！\\NSecond line, with comma\\hhere\nDialogue: 0,0:00:01.00,0:00:02.00,Default,,0,0,0,,{\\fade(100,100)}先出现\n"
	assVTT := ASSToVTT(ass)
	if !strings.HasPrefix(assVTT, "WEBVTT\n") {
		t.Fatalf("expected WEBVTT header, got %q", assVTT)
	}
	idxEarly := strings.Index(assVTT, "00:00:01.000 --> 00:00:02.000\n先出现")
	idxLate := strings.Index(assVTT, "00:00:05.120 --> 00:00:08.500\n你好，世界！\nSecond line, with comma here")
	if idxEarly < 0 || idxLate < 0 || idxEarly >= idxLate {
		t.Fatalf("expected sorted cues with stripped ASS tags and preserved commas, got:\n%s", assVTT)
	}

	tmp := t.TempDir()
	assPath := filepath.Join(tmp, "test.ass")
	if err := os.WriteFile(assPath, []byte(ass), 0o644); err != nil {
		t.Fatal(err)
	}
	outBytes, ct, err := ConvertSubtitleFile(assPath, "ass", "vtt")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(ct, "text/vtt") || !strings.Contains(string(outBytes), "Second line, with comma here") {
		t.Fatalf("ConvertSubtitleFile ass->vtt failed: ct=%q body=%q", ct, string(outBytes))
	}
}
