package jellyfin

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"yijie/internal/auth"
	"yijie/internal/config"
	"yijie/internal/db"
	"yijie/internal/library"
	"yijie/internal/telemetry"
)

func dialTestWS(t *testing.T, addr, pathWithQuery string) (net.Conn, *bufio.Reader) {
	t.Helper()
	conn, err := net.DialTimeout("tcp", addr, 3*time.Second)
	if err != nil {
		t.Fatalf("dial ws %s: %v", addr, err)
	}
	key := base64.StdEncoding.EncodeToString([]byte("0123456789abcdef"))
	req := "GET " + pathWithQuery + " HTTP/1.1\r\n" +
		"Host: " + addr + "\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Key: " + key + "\r\n" +
		"Sec-WebSocket-Version: 13\r\n\r\n"
	if _, err := conn.Write([]byte(req)); err != nil {
		_ = conn.Close()
		t.Fatalf("write upgrade req: %v", err)
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, &http.Request{Method: "GET"})
	if err != nil {
		_ = conn.Close()
		t.Fatalf("read ws handshake resp: %v", err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		_ = conn.Close()
		t.Fatalf("expected 101 Switching Protocols, got %d", resp.StatusCode)
	}
	sum := sha1.Sum([]byte(key + wsGUID))
	wantAccept := base64.StdEncoding.EncodeToString(sum[:])
	if resp.Header.Get("Sec-WebSocket-Accept") != wantAccept {
		_ = conn.Close()
		t.Fatalf("bad Sec-WebSocket-Accept %q != %q", resp.Header.Get("Sec-WebSocket-Accept"), wantAccept)
	}
	return conn, br
}

func writeMaskedClientWSFrame(conn net.Conn, opcode byte, payload []byte) error {
	var hdr [6]byte
	hdr[0] = 0x80 | (opcode & 0x0f)
	if len(payload) >= 126 {
		panic("test helper only supports <126 bytes")
	}
	hdr[1] = 0x80 | byte(len(payload))
	mask := [4]byte{0x12, 0x34, 0x56, 0x78}
	copy(hdr[2:6], mask[:])
	if _, err := conn.Write(hdr[:]); err != nil {
		return err
	}
	masked := make([]byte, len(payload))
	for i := range payload {
		masked[i] = payload[i] ^ mask[i%4]
	}
	_, err := conn.Write(masked)
	return err
}

func readServerWSJSON(t *testing.T, conn net.Conn, br *bufio.Reader) map[string]any {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	op, payload, err := readWSFrame(br)
	if err != nil {
		t.Fatalf("readWSFrame: %v", err)
	}
	if op != 0x1 {
		t.Fatalf("expected text frame 0x1, got 0x%x", op)
	}
	var out map[string]any
	if err := json.Unmarshal(payload, &out); err != nil {
		t.Fatalf("unmarshal ws json %q: %v", string(payload), err)
	}
	return out
}

func TestJellyfinWebSocketD35(t *testing.T) {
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
	defer d.Close()

	events := telemetry.NewEventStore(d.DB, nil)
	authSvc := auth.NewService(d.DB, cfg)
	user, err := authSvc.CreateUser(ctx, "wsuser", "Pass1234!", auth.RoleUser)
	if err != nil {
		t.Fatal(err)
	}
	_, token, err := authSvc.Authenticate(ctx, "wsuser", "Pass1234!", "jellyfin", auth.ClientInfo{
		ClientName: "Infuse", DeviceName: "AppleTV", DeviceID: "tv-ws-1",
	})
	if err != nil {
		t.Fatal(err)
	}

	mediaDir := filepath.Join(tmp, "movies")
	if err := os.MkdirAll(mediaDir, 0o755); err != nil {
		t.Fatal(err)
	}
	libSvc := library.NewService(d.DB, cfg, events)
	lib, err := libSvc.CreateLibrary(ctx, "Movies", library.TypeMovie, []string{mediaDir})
	if err != nil {
		t.Fatal(err)
	}

	jf := NewServer(d.DB, cfg, authSvc, events, nil)
	jf.SetWebSocketKeepAlive(2 * time.Second)
	ts := httptest.NewServer(jf)
	defer ts.Close()
	addr := strings.TrimPrefix(ts.URL, "http://")

	// Unauthenticated upgrade MUST fail with 401.
	badResp, err := http.Get(ts.URL + "/socket")
	if err != nil {
		t.Fatal(err)
	}
	_ = badResp.Body.Close()
	if badResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated /socket, got %d", badResp.StatusCode)
	}

	// Test both /socket and /embywebsocket routes.
	for _, wsPath := range []string{"/socket", "/embywebsocket"} {
		conn, br := dialTestWS(t, addr, wsPath+"?api_key="+token+"&deviceId=tv-ws-1")

		// 1. Initial ForceKeepAlive frame.
		m1 := readServerWSJSON(t, conn, br)
		if m1["MessageType"] != "ForceKeepAlive" {
			t.Fatalf("%s expected ForceKeepAlive, got %#v", wsPath, m1)
		}

		// 2. Send client KeepAlive and expect KeepAlive response.
		if err := writeMaskedClientWSFrame(conn, 0x1, []byte(`{"MessageType":"KeepAlive"}`)); err != nil {
			t.Fatal(err)
		}
		m2 := readServerWSJSON(t, conn, br)
		if m2["MessageType"] != "KeepAlive" {
			t.Fatalf("%s expected KeepAlive reply, got %#v", wsPath, m2)
		}

		// 3. Send remote control command -> ignored (read-only channel), verify connection remains healthy.
		if err := writeMaskedClientWSFrame(conn, 0x1, []byte(`{"MessageType":"GeneralCommand","Data":{"Name":"MoveUp"}}`)); err != nil {
			t.Fatal(err)
		}

		if wsPath == "/socket" {
			// 4. Server pushes Sessions, UserDataChanged, LibraryChanged.
			jf.NotifySessions(user.ID)
			m3 := readServerWSJSON(t, conn, br)
			if m3["MessageType"] != "Sessions" {
				t.Fatalf("expected Sessions push, got %#v", m3)
			}

			jf.NotifyUserDataChanged(user.ID, "item-xyz")
			m4 := readServerWSJSON(t, conn, br)
			if m4["MessageType"] != "UserDataChanged" {
				t.Fatalf("expected UserDataChanged push, got %#v", m4)
			}
			dataMap, _ := m4["Data"].(map[string]any)
			if dataMap["UserId"] != user.ID {
				t.Fatalf("unexpected UserDataChanged user: %#v", m4)
			}

			jf.NotifyLibraryChanged(lib.ID, "item-new-1")
			m5 := readServerWSJSON(t, conn, br)
			if m5["MessageType"] != "LibraryChanged" {
				t.Fatalf("expected LibraryChanged push, got %#v", m5)
			}
		}

		// Ensure binary ping also returns pong cleanly.
		var pingFrame [8]byte
		pingFrame[0] = 0x89
		pingFrame[1] = 0x82
		copy(pingFrame[2:6], []byte{1, 2, 3, 4})
		pingFrame[6] = 'h' ^ 1
		pingFrame[7] = 'i' ^ 2
		_, _ = conn.Write(pingFrame[:])
		_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		for {
			op, pl, err := readWSFrame(br)
			if err != nil {
				t.Fatalf("reading pong frame: %v", err)
			}
			if op == 0xA {
				if string(pl) != "hi" {
					t.Fatalf("unexpected pong payload %q", string(pl))
				}
				break
			}
		}

		_ = writeMaskedClientWSFrame(conn, 0x8, nil)
		_ = conn.Close()
		// Keep unused imports clean if needed.
		_ = bytes.MinRead
		_ = binary.BigEndian
		_ = io.EOF
	}
}
