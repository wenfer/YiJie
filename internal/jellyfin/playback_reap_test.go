//go:build linux

package jellyfin

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"yijie/internal/auth"
	"yijie/internal/config"
	"yijie/internal/db"
	"yijie/internal/library"
	"yijie/internal/telemetry"
)

func TestFR44ThresholdSelfManagementAndStaleSessionReap(t *testing.T) {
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
	user, err := authSvc.CreateUser(ctx, "fr44user", "Pass1234!", auth.RoleUser)
	if err != nil {
		t.Fatal(err)
	}
	_, token, err := authSvc.Authenticate(ctx, "fr44user", "Pass1234!", "jellyfin", auth.ClientInfo{
		ClientName: "Jellyfin Web", DeviceName: "LinuxBrowser", DeviceID: "dev-fr44",
	})
	if err != nil {
		t.Fatal(err)
	}

	mediaDir := filepath.Join(tmp, "movies")
	if err := os.MkdirAll(mediaDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(mediaDir, "ThresholdDemo.2024.mp4"), []byte("MP4"), 0o644)
	libSvc := library.NewService(d.DB, cfg, events)
	lib, err := libSvc.CreateLibrary(ctx, "Movies", library.TypeMovie, []string{mediaDir})
	if err != nil {
		t.Fatal(err)
	}
	sum, err := libSvc.ScanLibrary(ctx, lib.ID, false)
	if err != nil || len(sum.NewItemIDs) == 0 {
		t.Fatalf("scan failed: sum=%+v err=%v", sum, err)
	}
	itemID := sum.NewItemIDs[0]

	// Set a 1-hour runtime (36,000,000,000 ticks) on media_items so FR-44 percentages are deterministic.
	const oneHourTicks int64 = 3600 * 10_000_000
	if _, err := d.DB.ExecContext(ctx, `UPDATE media_items SET runtime_ticks = ? WHERE id = ?`, oneHourTicks, itemID); err != nil {
		t.Fatal(err)
	}

	jf := NewServer(d.DB, cfg, authSvc, events, nil)
	postSession := func(path string, body map[string]any) int {
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
		req.Header.Set("X-Emby-Token", token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		jf.ServeHTTP(rec, req)
		return rec.Code
	}

	// 1. Start + Progress at 45% -> immediate progress persisted even before Stopped.
	const ticks45 = int64(float64(oneHourTicks) * 0.45)
	if code := postSession("/Sessions/Playing", map[string]any{
		"ItemId": itemID, "PlaySessionId": "ps-forcekill", "PositionTicks": 0,
	}); code != http.StatusNoContent {
		t.Fatalf("Playing status=%d", code)
	}
	if code := postSession("/Sessions/Playing/Progress", map[string]any{
		"ItemId": itemID, "PlaySessionId": "ps-forcekill", "PositionTicks": ticks45,
	}); code != http.StatusNoContent {
		t.Fatalf("Progress status=%d", code)
	}

	dto := jf.getUserItemDataDTO(ctx, user.ID, itemID)
	if dto.PlaybackPositionTicks != ticks45 || dto.Played {
		t.Fatalf("expected 45%% saved ticks=%d unplayed, got %+v", ticks45, dto)
	}

	// 2. Simulate force-kill (no /Stopped sent) -> stale reaper after idle window transitions state to 'stopped' without resetting saved ticks or inflating PlayCount.
	oldTS := time.Now().UTC().Add(-5 * time.Minute).Format(time.RFC3339Nano)
	if _, err := d.DB.ExecContext(ctx, `UPDATE playback_sessions SET last_activity_at = ? WHERE play_session_id = 'ps-forcekill'`, oldTS); err != nil {
		t.Fatal(err)
	}
	if reaped := jf.ReapStalePlaybackSessions(ctx, 3*time.Minute); reaped != 1 {
		t.Fatalf("expected 1 stale session reaped, got %d", reaped)
	}
	var sessState string
	_ = d.DB.QueryRowContext(ctx, `SELECT state FROM playback_sessions WHERE play_session_id = 'ps-forcekill'`).Scan(&sessState)
	if sessState != "stopped" {
		t.Fatalf("expected reaped state 'stopped', got %q", sessState)
	}
	dtoAfterReap := jf.getUserItemDataDTO(ctx, user.ID, itemID)
	if dtoAfterReap.PlaybackPositionTicks != ticks45 || dtoAfterReap.PlayCount != 0 || dtoAfterReap.Played {
		t.Fatalf("reaping must preserve saved resume ticks and avoid bogus PlayCount: %+v", dtoAfterReap)
	}

	// 3. FR-44 stop at <= 5% with > 5min remaining discards resume point.
	const ticks2 = int64(float64(oneHourTicks) * 0.02)
	_ = postSession("/Sessions/Playing", map[string]any{"ItemId": itemID, "PlaySessionId": "ps-short", "PositionTicks": ticks2})
	_ = postSession("/Sessions/Playing/Stopped", map[string]any{"ItemId": itemID, "PlaySessionId": "ps-short", "PositionTicks": ticks2})
	dtoShort := jf.getUserItemDataDTO(ctx, user.ID, itemID)
	if dtoShort.PlaybackPositionTicks != 0 || dtoShort.Played {
		t.Fatalf("expected <=5%% stop to clear resume ticks, got %+v", dtoShort)
	}

	// 4. FR-44 stop at >= 90% marks Played, clears resume ticks, and increments PlayCount.
	const ticks92 = int64(float64(oneHourTicks) * 0.92)
	_ = postSession("/Sessions/Playing", map[string]any{"ItemId": itemID, "PlaySessionId": "ps-done", "PositionTicks": ticks92})
	_ = postSession("/Sessions/Playing/Stopped", map[string]any{"ItemId": itemID, "PlaySessionId": "ps-done", "PositionTicks": ticks92})
	dtoDone := jf.getUserItemDataDTO(ctx, user.ID, itemID)
	if !dtoDone.Played || dtoDone.PlayCount != 1 || dtoDone.PlaybackPositionTicks != 0 {
		t.Fatalf("expected >=90%% stop to set Played=true PlayCount=1 ticks=0, got %+v", dtoDone)
	}
}
