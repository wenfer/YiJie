package telemetry

import (
	"strings"
	"testing"
)

func TestB1RedactKeySignParamsAndMalformedURLQuery(t *testing.T) {
	out := RedactURLsInText(`download key=PLAIN_KEY_SECRET_123 sign=PLAIN_SIGN_SECRET_456 ok`)
	if strings.Contains(out, "PLAIN_KEY_SECRET_123") || strings.Contains(out, "PLAIN_SIGN_SECRET_456") {
		t.Fatalf("key=/sign= secrets leaked in RedactSensitive output: %q", out)
	}

	// url.Parse 解析失败时必须直接丢弃 '?' 后内容，不能原样返回含查询串的文本。
	malformed := `http://[::1/play.mkv?sign=MALFORMED_QUERY_SECRET_789&x=1`
	gotURL := RedactURL(malformed)
	if strings.Contains(gotURL, "MALFORMED_QUERY_SECRET_789") || strings.Contains(gotURL, "?") {
		t.Fatalf("malformed URL retained query string: %q", gotURL)
	}
}
