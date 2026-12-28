package contract

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"yijie/internal/auth"
	"yijie/internal/config"
	"yijie/internal/db"
	"yijie/internal/jellyfin"
	"yijie/internal/kernel"
	"yijie/internal/library"
	"yijie/internal/telemetry"
)

type Tier string

const (
	TierP0 Tier = "P0"
	TierP1 Tier = "P1"
	TierP2 Tier = "P2"
)

type CaseResult struct {
	Name   string `json:"name"`
	Tier   Tier   `json:"tier"`
	Passed bool   `json:"passed"`
	Detail string `json:"detail,omitempty"`
}

type Report struct {
	AppName         string       `json:"app_name"`
	AppVersion      string       `json:"app_version"`
	JellyfinVersion string       `json:"jellyfin_version"`
	ExecutedAtUTC   string       `json:"executed_at_utc"`
	P0Total         int          `json:"p0_total"`
	P0Passed        int          `json:"p0_passed"`
	P0PassRate      float64      `json:"p0_pass_rate"`
	P1Total         int          `json:"p1_total"`
	P1Passed        int          `json:"p1_passed"`
	P1PassRate      float64      `json:"p1_pass_rate"`
	P2Total         int          `json:"p2_total"`
	P2Passed        int          `json:"p2_passed"`
	OverallPassed   bool         `json:"overall_passed"`
	Cases           []CaseResult `json:"cases"`
}

// Runner executes automated Jellyfin 12.x (12.4.0) contract verification against an isolated fixture server (FR-26).
type Runner struct{}

func NewRunner() *Runner { return &Runner{} }

var guidRe = regexp.MustCompile(`^[0-9a-f]{32}$`)

// contractSeedEpisodeCount is the exact number of Episode rows seeded by the
// contract fixture (TestShow.S01E01 / TestShow.S01E02 under Season 01).
const contractSeedEpisodeCount = 2

// verifyEpisodesSeedContract validates the Episodes payload returned by
// GET /Shows/{id}/Episodes beyond a bare HTTP 200: exact seed count (no
// duplicate projection rows), unique item ids and correct field ownership
// (SeriesId / SeasonId / ParentId / IndexNumber / ParentIndexNumber).
// It returns the list of violations; an empty list means the case passed.
func verifyEpisodesSeedContract(episodes []jellyfin.BaseItemDto, total int, seasons []jellyfin.BaseItemDto, seriesID string) []string {
	var violations []string
	add := func(format string, args ...any) {
		violations = append(violations, fmt.Sprintf(format, args...))
	}
	// Exact seed count: "at least N" would let duplicate projection rows
	// (the R-M07 class of defect) slip through as "contract passed".
	if total != contractSeedEpisodeCount || len(episodes) != contractSeedEpisodeCount {
		add("expected exactly %d episodes, got total=%d items=%d", contractSeedEpisodeCount, total, len(episodes))
	}
	seasonIDs := make(map[string]bool, len(seasons))
	for _, s := range seasons {
		if s.Type == "Season" {
			seasonIDs[s.Id] = true
		}
	}
	seenIDs := make(map[string]bool, len(episodes))
	seenIndexes := make(map[int]bool, len(episodes))
	for _, it := range episodes {
		if seenIDs[it.Id] {
			add("duplicate Episode item Id=%s", it.Id)
		}
		seenIDs[it.Id] = true
		if it.Type != "Episode" {
			add("item %s has Type=%q, want Episode", it.Id, it.Type)
		}
		if it.SeriesId != seriesID {
			add("item %s has SeriesId=%q, want %q", it.Id, it.SeriesId, seriesID)
		}
		if it.ParentId != it.SeasonId {
			add("item %s has ParentId=%q, want its Season item %q", it.Id, it.ParentId, it.SeasonId)
		}
		if it.SeasonId == "" {
			add("item %s has empty SeasonId", it.Id)
		} else if !seasonIDs[it.SeasonId] {
			add("item %s has SeasonId=%q not among the returned Season items", it.Id, it.SeasonId)
		}
		if it.IndexNumber == nil {
			add("item %s has no IndexNumber", it.Id)
		} else if it.IndexNumber != nil {
			if *it.IndexNumber < 1 || *it.IndexNumber > contractSeedEpisodeCount {
				add("item %s has IndexNumber=%d, want 1..%d", it.Id, *it.IndexNumber, contractSeedEpisodeCount)
			} else if seenIndexes[*it.IndexNumber] {
				add("item %s duplicates IndexNumber=%d", it.Id, *it.IndexNumber)
			}
			seenIndexes[*it.IndexNumber] = true
		}
		if it.ParentIndexNumber == nil {
			add("item %s has no ParentIndexNumber", it.Id)
		} else if *it.ParentIndexNumber != 1 {
			add("item %s has ParentIndexNumber=%d, want 1 (Season 01)", it.Id, *it.ParentIndexNumber)
		}
	}
	return violations
}

func (r *Runner) RunReport(ctx context.Context) (any, error) {
	return r.Execute(ctx)
}

func (r *Runner) Execute(ctx context.Context) (*Report, error) {
	tmp, err := os.MkdirTemp("", "yijie-contract-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)

	cfg, err := config.NewManager(filepath.Join(tmp, "cfg"), filepath.Join(tmp, "data"))
	if err != nil {
		return nil, err
	}
	d, err := db.Open(cfg.DBPath())
	if err != nil {
		return nil, err
	}
	defer d.Close()

	events := telemetry.NewEventStore(d.DB, nil)
	authSvc := auth.NewService(d.DB, cfg)
	libSvc := library.NewService(d.DB, cfg, events)
	jf := jellyfin.NewServer(d.DB, cfg, authSvc, events, nil)

	_, err = authSvc.CreateUser(ctx, "contract_admin", "pass1234", auth.RoleAdmin)
	if err != nil {
		return nil, err
	}
	_, err = authSvc.CreateUser(ctx, "contract_user", "pass1234", auth.RoleUser)
	if err != nil {
		return nil, err
	}

	mediaDir := filepath.Join(tmp, "media")
	tvDir := filepath.Join(tmp, "tv", "TestShow", "Season 01")
	_ = os.MkdirAll(mediaDir, 0o755)
	_ = os.MkdirAll(tvDir, 0o755)
	_ = os.WriteFile(filepath.Join(mediaDir, "FixtureMovie.2024.mp4"), bytes.Repeat([]byte("M"), 8192), 0o644)
	_ = os.WriteFile(filepath.Join(mediaDir, "FixtureMovie.2024.zh.srt"), []byte("1\n00:00:01,000 --> 00:00:02,000\nhi\n"), 0o644)
	_ = os.WriteFile(filepath.Join(tvDir, "TestShow.S01E01.mp4"), bytes.Repeat([]byte("E"), 4096), 0o644)
	_ = os.WriteFile(filepath.Join(tvDir, "TestShow.S01E02.mp4"), bytes.Repeat([]byte("E"), 4096), 0o644)

	libM, _ := libSvc.CreateLibrary(ctx, "电影", library.TypeMovie, []string{mediaDir})
	libT, _ := libSvc.CreateLibrary(ctx, "剧集", library.TypeSeries, []string{filepath.Join(tmp, "tv")})
	sumM, _ := libSvc.ScanLibrary(ctx, libM.ID, false)
	_, _ = libSvc.ScanLibrary(ctx, libT.ID, false)

	movieID := sumM.NewItemIDs[0]
	var seriesID, ep1ID string
	_ = d.QueryRow(`SELECT id FROM media_items WHERE type='Series' LIMIT 1`).Scan(&seriesID)
	_ = d.QueryRow(`SELECT id FROM media_items WHERE type='Episode' ORDER BY episode_number ASC LIMIT 1`).Scan(&ep1ID)

	// Attach a canonical Work + secondary virtual source (lower priority than local so default stream/subtitles keep using local)
	// to verify multi-source PlaybackInfo version switching and smart BoxSet collections.
	workGraph := kernel.NewWorkGraph(d.DB, nil)
	jf.SetWorkGraph(workGraph)
	if w, wErr := workGraph.UpsertWork(ctx, kernel.UpsertWorkInput{
		Kind:          kernel.WorkKindMovie,
		Title:         "FixtureMovie",
		Year:          2024,
		CanonicalKeys: kernel.CanonicalKeys{TMDB: "999001"},
	}); wErr == nil {
		_, _ = d.ExecContext(ctx, `UPDATE media_items SET work_id = ? WHERE id = ?`, w.ID, movieID)
		_, _ = d.ExecContext(ctx, `UPDATE media_sources SET work_id = ?, priority = 200 WHERE item_id = ?`, w.ID, movieID)
		_, _ = workGraph.MountSource(ctx, kernel.MountSourceInput{
			WorkID:     w.ID,
			LibraryID:  libM.ID,
			ProviderID: "contract-cloud",
			SourceKind: kernel.SourceKindVirtual,
			RemoteRef:  "fixture-movie-1080p.mkv",
			Priority:   50,
			TechProfile: kernel.TechProfile{
				Container:  "mkv",
				Resolution: "1080p",
				VideoCodec: "hevc",
				Width:      1920,
				Height:     1080,
			},
		})
	}

	ts := httptest.NewServer(jf)
	defer ts.Close()

	rep := &Report{
		AppName:         config.AppName,
		AppVersion:      config.AppVersion,
		JellyfinVersion: config.JellyfinVer,
		ExecutedAtUTC:   time.Now().UTC().Format(time.RFC3339),
	}

	check := func(tier Tier, name string, ok bool, detail string) {
		rep.Cases = append(rep.Cases, CaseResult{Name: name, Tier: tier, Passed: ok, Detail: detail})
		switch tier {
		case TierP0:
			rep.P0Total++
			if ok {
				rep.P0Passed++
			}
		case TierP1:
			rep.P1Total++
			if ok {
				rep.P1Passed++
			}
		case TierP2:
			rep.P2Total++
			if ok {
				rep.P2Passed++
			}
		}
	}

	doReq := func(method, path, token string, body []byte, hdrs map[string]string) (*http.Response, []byte) {
		var rBody *bytes.Reader
		if body != nil {
			rBody = bytes.NewReader(body)
		} else {
			rBody = bytes.NewReader(nil)
		}
		req, _ := http.NewRequestWithContext(ctx, method, ts.URL+path, rBody)
		if token != "" {
			req.Header.Set("X-Emby-Token", token)
		}
		for k, v := range hdrs {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return nil, nil
		}
		defer resp.Body.Close()
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(resp.Body)
		return resp, buf.Bytes()
	}

	// P0: Public info & Ping
	resp, b := doReq("GET", "/System/Info/Public", "", nil, nil)
	var pub jellyfin.PublicSystemInfo
	_ = json.Unmarshal(b, &pub)
	check(TierP0, "GET /System/Info/Public", resp != nil && resp.StatusCode == 200 && guidRe.MatchString(pub.Id) && pub.Version == config.JellyfinVer, "")

	resp, _ = doReq("GET", "/System/Ping", "", nil, nil)
	check(TierP0, "GET /System/Ping", resp != nil && resp.StatusCode == 200, "")

	// P0: Auth + wrong password 401 empty body
	resp, b = doReq("POST", "/Users/AuthenticateByName", "", []byte(`{"Username":"contract_admin","Pw":"wrong"}`), nil)
	check(TierP0, "POST /Users/AuthenticateByName (invalid -> 401 empty)", resp != nil && resp.StatusCode == 401 && len(b) == 0, "")

	resp, b = doReq("POST", "/Users/AuthenticateByName", "", []byte(`{"Username":"contract_admin","Pw":"pass1234","UnknownField":true}`), nil)
	var authRes jellyfin.AuthResult
	_ = json.Unmarshal(b, &authRes)
	tok := authRes.AccessToken
	check(TierP0, "POST /Users/AuthenticateByName (valid + ignore unknown)", resp != nil && resp.StatusCode == 200 && tok != "" && guidRe.MatchString(authRes.User.Id), "")

	// P0: /Users/Me & /Users/Public
	resp, _ = doReq("GET", "/Users/Me", tok, nil, nil)
	check(TierP0, "GET /Users/Me", resp != nil && resp.StatusCode == 200, "")
	resp, _ = doReq("GET", "/Users/Public", "", nil, nil)
	check(TierP0, "GET /Users/Public", resp != nil && resp.StatusCode == 200, "")

	// P0: Token standard (MediaBrowser Authorization header, ?ApiKey=) + legacy fallback + case-insensitive route
	resp, _ = doReq("GET", "/users/me?ApiKey="+tok, "", nil, nil)
	check(TierP0, "Token ApiKey + case-insensitive route", resp != nil && resp.StatusCode == 200, "")
	resp, _ = doReq("GET", "/Users/Me", "", nil, map[string]string{"Authorization": `MediaBrowser Client="Jellyfin Web", Device="Browser", DeviceId="dev-1", Version="12.4.0", Token="` + tok + `"`})
	check(TierP0, "Token MediaBrowser Authorization header", resp != nil && resp.StatusCode == 200, "")

	// P0: Views (new + legacy)
	resp, b = doReq("GET", "/UserViews", tok, nil, nil)
	var viewsRes jellyfin.QueryResult
	_ = json.Unmarshal(b, &viewsRes)
	check(TierP0, "GET /UserViews", resp != nil && resp.StatusCode == 200, "")
	resp, _ = doReq("GET", "/Users/"+authRes.User.Id+"/Views", tok, nil, nil)
	check(TierP0, "GET /Users/{id}/Views (legacy)", resp != nil && resp.StatusCode == 200, "")

	// P0: Concurrent /Items + /Persons
	var wg sync.WaitGroup
	var itemsOK, personsOK bool
	wg.Add(2)
	go func() {
		defer wg.Done()
		r1, _ := doReq("GET", "/Items?SearchTerm=Fixture", tok, nil, nil)
		itemsOK = r1 != nil && r1.StatusCode == 200
	}()
	go func() {
		defer wg.Done()
		r2, _ := doReq("GET", "/Persons?SearchTerm=Fixture", tok, nil, nil)
		personsOK = r2 != nil && r2.StatusCode == 200
	}()
	wg.Wait()
	check(TierP0, "Concurrent GET /Items + /Persons", itemsOK && personsOK, "")

	// P0: Item detail + Seasons + Episodes
	resp, _ = doReq("GET", "/Items/"+movieID, tok, nil, nil)
	check(TierP0, "GET /Items/{id}", resp != nil && resp.StatusCode == 200, "")
	resp, b = doReq("GET", "/Shows/"+seriesID+"/Seasons", tok, nil, nil)
	var seasonsRes jellyfin.QueryResult
	_ = json.Unmarshal(b, &seasonsRes)
	stSeasons := 0
	if resp != nil {
		stSeasons = resp.StatusCode
	}
	check(TierP0, "GET /Shows/{id}/Seasons (non-empty)",
		resp != nil && resp.StatusCode == 200 && len(seasonsRes.Items) >= 1 && seasonsRes.TotalRecordCount >= 1,
		fmt.Sprintf("status=%d total=%d items=%d series=%s", stSeasons, seasonsRes.TotalRecordCount, len(seasonsRes.Items), seriesID))
	resp, b = doReq("GET", "/Shows/"+seriesID+"/Episodes", tok, nil, nil)
	var epRes jellyfin.QueryResult
	_ = json.Unmarshal(b, &epRes)
	stEp := 0
	if resp != nil {
		stEp = resp.StatusCode
	}
	// R-M18: beyond HTTP 200, enforce the exact seeded episode count and
	// per-item field ownership (SeriesId/SeasonId/ParentId/IndexNumber/
	// ParentIndexNumber) so empty or duplicated projection rows fail the gate.
	epViolations := verifyEpisodesSeedContract(epRes.Items, epRes.TotalRecordCount, seasonsRes.Items, seriesID)
	foundEp1 := false
	for _, it := range epRes.Items {
		if it.Id == ep1ID {
			foundEp1 = true
		}
	}
	epOK := resp != nil && resp.StatusCode == 200 && len(epViolations) == 0 && foundEp1
	if resp == nil || resp.StatusCode != 200 {
		epViolations = append(epViolations, fmt.Sprintf("HTTP status=%d, want 200", stEp))
	}
	if !foundEp1 {
		epViolations = append(epViolations, "seeded episode 1 not found in the payload")
	}
	check(TierP0, "GET /Shows/{id}/Episodes (exact seed, correct ownership)", epOK,
		fmt.Sprintf("status=%d total=%d items=%d foundEp1=%v series=%s violations=%s",
			stEp, epRes.TotalRecordCount, len(epRes.Items), foundEp1, seriesID, strings.Join(epViolations, "; ")))

	// P0: PlaybackInfo (GET & POST) + explicit unsupported transcoding check
	resp, b = doReq("POST", "/Items/"+movieID+"/PlaybackInfo", tok, []byte(`{"EnableDirectPlay":true}`), nil)
	var pbInfo jellyfin.PlaybackInfoResponse
	_ = json.Unmarshal(b, &pbInfo)
	check(TierP0, "POST /Items/{id}/PlaybackInfo", resp != nil && resp.StatusCode == 200 && len(pbInfo.MediaSources) > 0 && pbInfo.MediaSources[0].SupportsDirectPlay, "")

	// P0: Stream 206 Range + HEAD + 401 unauth
	resp, _ = doReq("GET", "/Videos/"+movieID+"/stream", "", nil, nil)
	check(TierP0, "GET /Videos/{id}/stream (unauth -> 401)", resp != nil && resp.StatusCode == 401, "")
	resp, _ = doReq("GET", "/Videos/"+movieID+"/stream", tok, nil, map[string]string{"Range": "bytes=0-1023"})
	check(TierP0, "GET /Videos/{id}/stream (Range -> 206)", resp != nil && resp.StatusCode == 206, "")
	resp, b = doReq("HEAD", "/Videos/"+movieID+"/stream", tok, nil, nil)
	check(TierP0, "HEAD /Videos/{id}/stream (no body)", resp != nil && resp.StatusCode == 200 && len(b) == 0, "")

	// P0: Sessions Playing/Progress/Stopped/Ping + Capabilities
	psBody, _ := json.Marshal(map[string]any{"ItemId": movieID, "PlaySessionId": pbInfo.PlaySessionId, "PositionTicks": 10000000})
	resp, _ = doReq("POST", "/Sessions/Playing", tok, psBody, nil)
	check(TierP0, "POST /Sessions/Playing (204)", resp != nil && resp.StatusCode == 204, "")
	resp, _ = doReq("POST", "/Sessions/Playing/Progress", tok, psBody, nil)
	check(TierP0, "POST /Sessions/Playing/Progress (204)", resp != nil && resp.StatusCode == 204, "")
	resp, _ = doReq("POST", "/Sessions/Playing/Stopped", tok, psBody, nil)
	check(TierP0, "POST /Sessions/Playing/Stopped (204)", resp != nil && resp.StatusCode == 204, "")
	resp, _ = doReq("POST", "/Sessions/Playing/Ping?playSessionId="+pbInfo.PlaySessionId, tok, nil, nil)
	check(TierP0, "POST /Sessions/Playing/Ping (204)", resp != nil && resp.StatusCode == 204, "")
	resp, _ = doReq("POST", "/Sessions/Capabilities", tok, []byte(`{}`), nil)
	check(TierP0, "POST /Sessions/Capabilities (204)", resp != nil && resp.StatusCode == 204, "")
	resp, _ = doReq("POST", "/Sessions/Capabilities/Full", tok, []byte(`{}`), nil)
	check(TierP0, "POST /Sessions/Capabilities/Full (204)", resp != nil && resp.StatusCode == 204, "")

	// P0: Played POST/DELETE
	resp, _ = doReq("POST", "/UserPlayedItems/"+movieID, tok, nil, nil)
	check(TierP0, "POST /UserPlayedItems/{id} (200)", resp != nil && resp.StatusCode == 200, "")
	resp, _ = doReq("DELETE", "/UserPlayedItems/"+movieID, tok, nil, nil)
	check(TierP0, "DELETE /UserPlayedItems/{id} (200)", resp != nil && resp.StatusCode == 200, "")

	// P1 checks (all listed endpoints)
	resp, _ = doReq("GET", "/UserItems/Resume", tok, nil, nil)
	check(TierP1, "GET /UserItems/Resume", resp != nil && resp.StatusCode == 200, "")
	resp, _ = doReq("GET", "/Shows/NextUp", tok, nil, nil)
	check(TierP1, "GET /Shows/NextUp", resp != nil && resp.StatusCode == 200, "")
	resp, b = doReq("GET", "/Items/Latest", tok, nil, nil)
	var latest []jellyfin.BaseItemDto
	check(TierP1, "GET /Items/Latest (flat array)", resp != nil && resp.StatusCode == 200 && json.Unmarshal(b, &latest) == nil, "")
	resp, _ = doReq("GET", fmt.Sprintf("/Videos/%s/%s/Subtitles/100/Stream.srt", movieID, pbInfo.MediaSources[0].Id), tok, nil, nil)
	check(TierP1, "GET external subtitle stream", resp != nil && resp.StatusCode == 200, "")
	resp, _ = doReq("POST", "/UserFavoriteItems/"+ep1ID, tok, nil, nil)
	check(TierP1, "POST /UserFavoriteItems/{id}", resp != nil && resp.StatusCode == 200, "")
	resp, _ = doReq("GET", "/Branding/Configuration", "", nil, nil)
	check(TierP1, "GET /Branding/Configuration", resp != nil && resp.StatusCode == 200, "")
	resp, b = doReq("GET", "/QuickConnect/Enabled", "", nil, nil)
	qcTrim := string(bytes.TrimSpace(b))
	check(TierP1, "GET /QuickConnect/Enabled", resp != nil && resp.StatusCode == 200 && (qcTrim == "true" || qcTrim == "false"), "")
	resp, _ = doReq("GET", "/Sessions", tok, nil, nil)
	check(TierP1, "GET /Sessions", resp != nil && resp.StatusCode == 200, "")
	resp, _ = doReq("GET", "/System/Endpoint", tok, nil, nil)
	check(TierP1, "GET /System/Endpoint", resp != nil && resp.StatusCode == 200, "")
	resp, _ = doReq("DELETE", "/Videos/ActiveEncodings", tok, nil, nil)
	check(TierP1, "DELETE /Videos/ActiveEncodings (204)", resp != nil && resp.StatusCode == 204, "")
	resp, _ = doReq("GET", "/Search/Hints?SearchTerm=Fixture", tok, nil, nil)
	check(TierP1, "GET /Search/Hints", resp != nil && resp.StatusCode == 200, "")
	resp, _ = doReq("GET", "/Items/"+movieID+"/Download", tok, nil, nil)
	check(TierP1, "GET /Items/{id}/Download", resp != nil && resp.StatusCode == 200, "")

	// P1: M2 Multi-source PlaybackInfo version presentation
	multiOK := len(pbInfo.MediaSources) >= 2 &&
		pbInfo.MediaSources[0].Id != pbInfo.MediaSources[1].Id &&
		strings.Contains(pbInfo.MediaSources[0].Name, "[本地]") &&
		strings.Contains(pbInfo.MediaSources[1].Name, "[云端]")
	check(TierP1, "POST /Items/{id}/PlaybackInfo (multi-source versions)", multiOK, "")

	// P1: M2 Smart Collections (BoxSet) view, listing, detail & child retrieval
	var boxsetsViewID string
	for _, v := range viewsRes.Items {
		if v.CollectionType == "boxsets" {
			boxsetsViewID = v.Id
			break
		}
	}
	check(TierP1, "GET /UserViews includes BoxSet smart collections", boxsetsViewID != "", "")
	boxListOK := false
	boxDetailAndChildrenOK := false
	if boxsetsViewID != "" {
		resp, b = doReq("GET", "/Items?ParentId="+boxsetsViewID, tok, nil, nil)
		var boxRes jellyfin.QueryResult
		if resp != nil && resp.StatusCode == 200 && json.Unmarshal(b, &boxRes) == nil && len(boxRes.Items) > 0 {
			hasFav := false
			hasRecent := false
			for _, bs := range boxRes.Items {
				if bs.Type == "BoxSet" && bs.Name == "我的收藏" {
					hasFav = true
				}
				if bs.Type == "BoxSet" && bs.Name == "最近入库" {
					hasRecent = true
				}
			}
			boxListOK = hasFav && hasRecent
			firstID := boxRes.Items[0].Id
			rDet, bDet := doReq("GET", "/Items/"+firstID, tok, nil, nil)
			var bsDet jellyfin.BaseItemDto
			rCh, bCh := doReq("GET", "/Items?ParentId="+firstID, tok, nil, nil)
			var bsCh jellyfin.QueryResult
			boxDetailAndChildrenOK = rDet != nil && rDet.StatusCode == 200 && json.Unmarshal(bDet, &bsDet) == nil && bsDet.Type == "BoxSet" &&
				rCh != nil && rCh.StatusCode == 200 && json.Unmarshal(bCh, &bsCh) == nil && len(bsCh.Items) > 0
		}
	}
	check(TierP1, "GET /Items?ParentId={boxsets} (smart BoxSet listing)", boxListOK, "")
	check(TierP1, "GET /Items/{boxsetId} & child items", boxDetailAndChildrenOK, "")

	// P2 checks
	resp, _ = doReq("GET", "/Items/Filters", tok, nil, nil)
	check(TierP2, "GET /Items/Filters", resp != nil && resp.StatusCode == 200, "")
	resp, _ = doReq("GET", "/Items/Filters2", tok, nil, nil)
	check(TierP2, "GET /Items/Filters2", resp != nil && resp.StatusCode == 200, "")
	resp, _ = doReq("GET", "/Items/Root", tok, nil, nil)
	check(TierP2, "GET /Items/Root", resp != nil && resp.StatusCode == 200, "")
	resp, _ = doReq("GET", "/Items/"+movieID+"/Similar", tok, nil, nil)
	check(TierP2, "GET /Items/{id}/Similar", resp != nil && resp.StatusCode == 200, "")
	resp, _ = doReq("GET", "/System/Info", tok, nil, nil)
	check(TierP2, "GET /System/Info", resp != nil && resp.StatusCode == 200, "")
	resp, _ = doReq("GET", "/emby/UserViews", tok, nil, nil)
	check(TierP2, "GET /emby/UserViews (emby alias)", resp != nil && resp.StatusCode == 200, "")
	resp, _ = doReq("POST", "/Users/"+authRes.User.Id+"/PlayingItems/"+movieID, tok, nil, nil)
	check(TierP2, "POST /Users/{id}/PlayingItems/{id} (legacy)", resp != nil && resp.StatusCode == 204, "")

	if rep.P0Total > 0 {
		rep.P0PassRate = float64(rep.P0Passed) / float64(rep.P0Total) * 100
	}
	if rep.P1Total > 0 {
		rep.P1PassRate = float64(rep.P1Passed) / float64(rep.P1Total) * 100
	}
	rep.OverallPassed = rep.P0Passed == rep.P0Total && rep.P1PassRate >= 95.0 && rep.P2Passed == rep.P2Total
	return rep, nil
}
