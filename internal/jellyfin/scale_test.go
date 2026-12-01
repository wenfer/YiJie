package jellyfin

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"sort"
	"sync"
	"testing"
	"time"

	"yijie/internal/auth"
	"yijie/internal/config"
	"yijie/internal/crypto"
	"yijie/internal/db"
	"yijie/internal/telemetry"
)

func TestScale100kItemsAnd1000ProgressUpdates(t *testing.T) {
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
	jf := NewServer(d.DB, cfg, authSvc, events, nil)

	_, err = authSvc.CreateUser(ctx, "scaleuser", "pass1234", auth.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	_, tok, err := authSvc.Authenticate(ctx, "scaleuser", "pass1234", "jellyfin", auth.ClientInfo{ClientName: "VidHub"})
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	libID := crypto.StableGUID("lib", "scale100k")
	if _, err := d.ExecContext(ctx, `INSERT INTO libraries(id, name, type, paths_json, scan_status, created_at, updated_at) VALUES(?, 'ScaleMovies', 'movie', '["/scale"]', 'idle', ?, ?)`, libID, now, now); err != nil {
		t.Fatal(err)
	}

	// Bulk insert 100,000 Movie items in batched transactions (NFR-01).
	const totalItems = 100000
	const batchSize = 5000
	var firstItemID string
	for start := 0; start < totalItems; start += batchSize {
		tx, err := d.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		stmt, err := tx.PrepareContext(ctx, `
			INSERT INTO media_items(id, library_id, parent_id, type, title, original_title, sort_title, overview, year, runtime_ticks, genres_json, studios_json, tags_json, scrape_status, missing, created_at, updated_at)
			VALUES(?, ?, ?, 'Movie', ?, ?, ?, 'overview', ?, 72000000000, '["Action"]', '[]', '[]', 'completed', 0, ?, ?)
		`)
		if err != nil {
			t.Fatal(err)
		}
		for i := start; i < start+batchSize; i++ {
			id := fmt.Sprintf("%032x", i+1)
			if i == 0 {
				firstItemID = id
			}
			title := fmt.Sprintf("Scale Movie %06d", i)
			year := 1980 + (i % 45)
			if _, err := stmt.ExecContext(ctx, id, libID, libID, title, title, title, year, now, now); err != nil {
				t.Fatal(err)
			}
		}
		_ = stmt.Close()
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}

	ts := httptest.NewServer(jf)
	defer ts.Close()

	// Warm up once
	warmReq, _ := http.NewRequest("GET", ts.URL+"/Items?ParentId="+libID+"&Limit=50&StartIndex=0", nil)
	warmReq.Header.Set("X-Emby-Token", tok)
	warmResp, err := http.DefaultClient.Do(warmReq)
	if err != nil || warmResp.StatusCode != 200 {
		t.Fatalf("warmup failed: %v %v", warmResp, err)
	}
	warmResp.Body.Close()

	// Measure 10 concurrent readers × 20 queries = 200 /Items requests (Limit=50)
	const workers = 10
	const perWorker = 20
	latencies := make([]time.Duration, 0, workers*perWorker)
	var latMu sync.Mutex
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(wid int) {
			defer wg.Done()
			cli := &http.Client{Timeout: 5 * time.Second}
			for j := 0; j < perWorker; j++ {
				startIdx := ((wid*perWorker + j) * 50) % (totalItems - 50)
				u := fmt.Sprintf("%s/Items?ParentId=%s&Limit=50&StartIndex=%d&SortBy=SortName", ts.URL, libID, startIdx)
				req, _ := http.NewRequest("GET", u, nil)
				req.Header.Set("X-Emby-Token", tok)
				t0 := time.Now()
				resp, err := cli.Do(req)
				dt := time.Since(t0)
				if err != nil || resp.StatusCode != 200 {
					t.Errorf("query failed: err=%v resp=%v", err, resp)
					return
				}
				var qr QueryResult
				_ = json.NewDecoder(resp.Body).Decode(&qr)
				resp.Body.Close()
				if qr.TotalRecordCount != totalItems || len(qr.Items) != 50 {
					t.Errorf("unexpected result: total=%d len=%d", qr.TotalRecordCount, len(qr.Items))
				}
				latMu.Lock()
				latencies = append(latencies, dt)
				latMu.Unlock()
			}
		}(w)
	}
	wg.Wait()

	sort.Slice(latencies, func(i, j int) bool { return latencies[i] < latencies[j] })
	p50 := latencies[len(latencies)/2]
	p95 := latencies[int(float64(len(latencies))*0.95)]
	maxLat := latencies[len(latencies)-1]

	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	t.Logf("NFR-01 100k /Items (10 concurrent, 200 reqs, Limit=50): P50=%v P95=%v Max=%v HeapAlloc=%.1fMB",
		p50, p95, maxLat, float64(ms.HeapAlloc)/(1024*1024))
	if p95 >= 500*time.Millisecond {
		t.Fatalf("NFR-01 failed: P95=%v >= 500ms", p95)
	}

	// Measure 1,000 sequential playback progress reports (NFR-03: <= 100ms)
	progLatencies := make([]time.Duration, 0, 1000)
	cli := &http.Client{Timeout: 5 * time.Second}
	for i := 0; i < 1000; i++ {
		body, _ := json.Marshal(map[string]any{
			"ItemId":        firstItemID,
			"PlaySessionId": "scale-session-1",
			"PositionTicks": int64((i + 1) * 1000000),
		})
		req, _ := http.NewRequest("POST", ts.URL+"/Sessions/Playing/Progress", bytes.NewReader(body))
		req.Header.Set("X-Emby-Token", tok)
		t0 := time.Now()
		resp, err := cli.Do(req)
		dt := time.Since(t0)
		if err != nil || resp.StatusCode != 204 {
			t.Fatalf("progress %d failed: %v %v", i, err, resp)
		}
		resp.Body.Close()
		progLatencies = append(progLatencies, dt)
	}
	sort.Slice(progLatencies, func(i, j int) bool { return progLatencies[i] < progLatencies[j] })
	pp50 := progLatencies[500]
	pp95 := progLatencies[950]
	ppMax := progLatencies[999]
	t.Logf("NFR-03 1000 Progress Reports: P50=%v P95=%v Max=%v", pp50, pp95, ppMax)
	if pp95 > 100*time.Millisecond {
		t.Fatalf("NFR-03 P95=%v > 100ms", pp95)
	}
}
