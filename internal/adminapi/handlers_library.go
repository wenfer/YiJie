package adminapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"yijie/internal/auth"
	"yijie/internal/library"
	"yijie/internal/scraper"
	"yijie/internal/telemetry"
	"yijie/internal/thumbs"
)

func (s *Server) handleListLibraries(w http.ResponseWriter, r *http.Request) {
	list, err := s.lib.ListLibraries(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	sess := currentAdminSession(r)
	out := make([]library.Library, 0, len(list))
	for _, lib := range list {
		if sess != nil && !sess.User.CanAccessLibrary(lib.ID) {
			continue
		}
		out = append(out, lib)
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleCreateLibrary(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name             string              `json:"name"`
		Type             library.LibraryType `json:"type"`
		Paths            []string            `json:"paths"`
		ScanIntervalMins *int                `json:"scan_interval_mins"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	lib, err := s.lib.CreateLibrary(r.Context(), req.Name, req.Type, req.Paths)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.ScanIntervalMins != nil {
		if err := s.lib.SetScanInterval(r.Context(), lib.ID, *req.ScanIntervalMins); err == nil {
			lib.ScanIntervalMins = *req.ScanIntervalMins
		}
	}
	writeJSON(w, http.StatusCreated, lib)
}

func (s *Server) handleUpdateLibrary(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name             string   `json:"name"`
		Paths            []string `json:"paths"`
		ScanIntervalMins *int     `json:"scan_interval_mins"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	id := r.PathValue("id")
	if err := s.lib.UpdateLibrary(r.Context(), id, req.Name, req.Paths); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.ScanIntervalMins != nil {
		if err := s.lib.SetScanInterval(r.Context(), id, *req.ScanIntervalMins); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleDeleteLibrary(w http.ResponseWriter, r *http.Request) {
	if err := s.lib.DeleteLibrary(r.Context(), r.PathValue("id")); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleUploadLibraryCover(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeErr(w, http.StatusBadRequest, "缺少媒体库 ID")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 11<<20)
	if err := r.ParseMultipartForm(10 << 20); err != nil {
		writeErr(w, http.StatusBadRequest, "封面图片解析失败或超过 10MB 限制")
		return
	}
	file, _, err := r.FormFile("file")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "请上传名为 file 的图片文件")
		return
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, (10<<20)+1))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "读取图片数据失败")
		return
	}
	tag, err := s.lib.SaveLibraryCover(r.Context(), id, data)
	if err != nil {
		if strings.Contains(err.Error(), "不存在") {
			writeErr(w, http.StatusNotFound, err.Error())
			return
		}
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"has_cover": true,
		"cover_tag": tag,
	})
}

func (s *Server) handleDeleteLibraryCover(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeErr(w, http.StatusBadRequest, "缺少媒体库 ID")
		return
	}
	if err := s.lib.ClearLibraryCover(r.Context(), id); err != nil {
		if strings.Contains(err.Error(), "不存在") {
			writeErr(w, http.StatusNotFound, err.Error())
			return
		}
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"has_cover": false,
	})
}

func (s *Server) handleGenerateLibraryCover(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeErr(w, http.StatusBadRequest, "缺少媒体库 ID")
		return
	}
	tag, _, err := s.lib.GenerateLibraryCover(r.Context(), id, true)
	if err != nil {
		if strings.Contains(err.Error(), "不存在") {
			writeErr(w, http.StatusNotFound, err.Error())
			return
		}
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"has_cover":  true,
		"cover_auto": true,
		"cover_tag":  tag,
	})
}

func (s *Server) handleScrapeLibrary(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	force := r.URL.Query().Get("force") == "1" || r.URL.Query().Get("force") == "true"
	if s.scr == nil {
		writeErr(w, http.StatusNotImplemented, "刮削服务未启用")
		return
	}
	jobID, err := s.tasks.Start(context.Background(), "scrape:"+id, "library_scrape", func(ctx context.Context, update func(string)) error {
		update("正在批量刮削媒体库")
		s.scr.ResumeAutoScrape()
		rows, qErr := s.db.QueryContext(ctx, `
			SELECT id FROM media_items
			WHERE library_id = ? AND type IN ('Movie','Series','Video') AND (scrape_status != 'completed' OR ? = 1)
			ORDER BY created_at DESC
		`, id, func() int {
			if force {
				return 1
			}
			return 0
		}())
		if qErr != nil {
			return qErr
		}
		var itemIDs []string
		for rows.Next() {
			var itemID string
			if rows.Scan(&itemID) == nil {
				itemIDs = append(itemIDs, itemID)
			}
		}
		_ = rows.Close()
		for i, itemID := range itemIDs {
			if ctx.Err() != nil || s.scr.IsAutoScrapeStopped() {
				break
			}
			update(fmt.Sprintf("正在刮削 %d / %d", i+1, len(itemIDs)))
			_ = s.scr.ScrapeItem(ctx, itemID, "", force, false)
			if s.lib != nil {
				_, _ = s.lib.SyncItemMetadataToWorkGraph(ctx, itemID)
			}
		}
		if ctx.Err() == nil {
			_, _, _ = s.lib.GenerateLibraryCover(ctx, id, false)
		}
		if s.onLibraryChanged != nil {
			s.onLibraryChanged(id, itemIDs)
		}
		return nil
	})
	if err != nil {
		writeErr(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"job_id": jobID})
}

func (s *Server) handleScanLibrary(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	full := r.URL.Query().Get("full") == "true"
	jobID, err := s.tasks.Start(context.Background(), "scan:"+id, "library_scan", func(ctx context.Context, update func(string)) error {
		update("正在扫描媒体库")
		_, err := s.lib.ScanLibrary(ctx, id, full)
		return err
	})
	if err != nil {
		writeErr(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"job_id": jobID})
}

func (s *Server) handleCleanupMissing(w http.ResponseWriter, r *http.Request) {
	n, err := s.lib.CleanupMissing(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]int64{"removed": n})
}

func (s *Server) handleAdminItems(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	libID := q.Get("library_id")
	typ := q.Get("type")
	missing := q.Get("missing")
	search := strings.TrimSpace(q.Get("q"))
	paged := q.Get("paged") == "1" || q.Get("paged") == "true"

	limit := 200
	if paged {
		limit = 50
	}
	if rawLim := strings.TrimSpace(q.Get("limit")); rawLim != "" {
		if v, err := strconv.Atoi(rawLim); err == nil {
			if v < 1 {
				v = 1
			} else if v > 500 {
				v = 500
			}
			limit = v
		}
	}
	offset := 0
	if rawOff := strings.TrimSpace(q.Get("offset")); rawOff != "" {
		if v, err := strconv.Atoi(rawOff); err == nil && v >= 0 {
			offset = v
		}
	} else if rawPage := strings.TrimSpace(q.Get("page")); rawPage != "" {
		if p, err := strconv.Atoi(rawPage); err == nil && p >= 1 {
			offset = (p - 1) * limit
		}
	}

	where := []string{"1=1"}
	args := []any{}
	sess := currentAdminSession(r)
	if libID != "" {
		if sess != nil && !sess.User.CanAccessLibrary(libID) {
			writeErr(w, http.StatusForbidden, "当前账号无权访问该媒体库")
			return
		}
		where = append(where, "library_id = ?")
		args = append(args, libID)
	} else if allowedLibs := allowedLibraryIDsForSession(sess); allowedLibs != nil {
		if len(allowedLibs) == 0 {
			where = append(where, "1=0")
		} else {
			ph := make([]string, len(allowedLibs))
			for i, id := range allowedLibs {
				ph[i] = "?"
				args = append(args, id)
			}
			where = append(where, "library_id IN ("+strings.Join(ph, ",")+")")
		}
	}
	if typ != "" {
		where = append(where, "type = ?")
		args = append(args, typ)
	} else {
		where = append(where, "type IN ('Movie','Series','Video')")
	}
	if missing == "1" || missing == "true" {
		where = append(where, "missing = 1")
	}
	if search != "" {
		where = append(where, "(title LIKE ? OR original_title LIKE ?)")
		args = append(args, "%"+search+"%", "%"+search+"%")
	}

	whereSQL := strings.Join(where, " AND ")
	var total int
	if err := s.db.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM media_items WHERE `+whereSQL, args...).Scan(&total); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	queryArgs := append(append([]any{}, args...), limit, offset)
	rows, err := s.db.QueryContext(r.Context(), `
		SELECT id, library_id, type, title, original_title, overview, COALESCE(year,0), COALESCE(season_number,0), COALESCE(episode_number,0),
		       runtime_ticks, tmdb_id, poster_path, COALESCE(backdrop_path,''), scrape_status, scrape_error, missing,
		       COALESCE(community_rating,0), COALESCE(official_rating,''), COALESCE(genres_json,'[]'), created_at, updated_at
		FROM media_items
		WHERE `+whereSQL+`
		ORDER BY created_at DESC LIMIT ? OFFSET ?
	`, queryArgs...)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()

	canViewInternal := canViewInternalFields(sess)
	out := make([]map[string]any, 0)
	for rows.Next() {
		var id, lid, ityp, title, orig, overview, tmdbID, poster, backdrop, scStat, scErr, officialRating, genresJSON, cat, uat string
		var year, sea, ep, miss int
		var ticks int64
		var commRating float64
		if rows.Scan(&id, &lid, &ityp, &title, &orig, &overview, &year, &sea, &ep, &ticks, &tmdbID, &poster, &backdrop, &scStat, &scErr, &miss, &commRating, &officialRating, &genresJSON, &cat, &uat) == nil {
			var genres []string
			_ = json.Unmarshal([]byte(genresJSON), &genres)
			if genres == nil {
				genres = []string{}
			}
			itemMap := map[string]any{
				"id": id, "library_id": lid, "type": ityp, "title": title, "original_title": orig,
				"overview": overview, "year": year, "season_number": sea, "episode_number": ep,
				"runtime_ticks": ticks, "tmdb_id": tmdbID, "has_poster": poster != "", "has_backdrop": backdrop != "",
				"scrape_status": scStat, "missing": miss != 0,
				"community_rating": commRating, "official_rating": officialRating, "genres": genres,
				"created_at": cat, "updated_at": uat,
			}
			if canViewInternal {
				itemMap["scrape_error"] = scErr
			}
			out = append(out, itemMap)
		}
	}
	w.Header().Set("X-Total-Count", strconv.Itoa(total))
	if paged {
		totalPages := (total + limit - 1) / limit
		if totalPages < 1 {
			totalPages = 1
		}
		page := (offset / limit) + 1
		writeJSON(w, http.StatusOK, map[string]any{
			"items":       out,
			"total":       total,
			"limit":       limit,
			"offset":      offset,
			"page":        page,
			"total_pages": totalPages,
		})
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleAdminItemDetail(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var (
		lid, ityp, seriesID, workID, title, orig, sortTitle, overview, premiereDate, tmdbID, doubanID, imdbID, genresJSON, studiosJSON, tagsJSON, officialRating, lockedJSON, nfoPath, poster, backdrop, scStat, scErr, cat, uat string
		year, sea, ep, miss                                                                                                                                                                                                      int
		ticks                                                                                                                                                                                                                    int64
		commRating                                                                                                                                                                                                               float64
	)
	err := s.db.QueryRowContext(r.Context(), `
		SELECT library_id, type, COALESCE(series_id,''), COALESCE(work_id,''), title, original_title, sort_title, overview, COALESCE(premiere_date,''), COALESCE(year,0), COALESCE(season_number,0), COALESCE(episode_number,0),
		       runtime_ticks, tmdb_id, COALESCE(douban_id,''), imdb_id, genres_json, studios_json, tags_json, official_rating, COALESCE(community_rating,0),
		       locked_fields_json, nfo_path, poster_path, COALESCE(backdrop_path,''), scrape_status, scrape_error, missing, created_at, updated_at
		FROM media_items WHERE id = ?
	`, id).Scan(&lid, &ityp, &seriesID, &workID, &title, &orig, &sortTitle, &overview, &premiereDate, &year, &sea, &ep, &ticks, &tmdbID, &doubanID, &imdbID, &genresJSON, &studiosJSON, &tagsJSON, &officialRating, &commRating, &lockedJSON, &nfoPath, &poster, &backdrop, &scStat, &scErr, &miss, &cat, &uat)
	if err != nil {
		writeErr(w, http.StatusNotFound, "条目不存在")
		return
	}

	sess := currentAdminSession(r)
	if sess != nil && !sess.User.CanAccessLibrary(lid) {
		writeErr(w, http.StatusForbidden, "当前账号无权访问该媒体库")
		return
	}

	var genres, studios, tags, locked []string
	_ = json.Unmarshal([]byte(genresJSON), &genres)
	_ = json.Unmarshal([]byte(studiosJSON), &studios)
	_ = json.Unmarshal([]byte(tagsJSON), &tags)
	_ = json.Unmarshal([]byte(lockedJSON), &locked)
	if genres == nil {
		genres = []string{}
	}
	if studios == nil {
		studios = []string{}
	}
	if tags == nil {
		tags = []string{}
	}
	if locked == nil {
		locked = []string{}
	}

	userID := ""
	if sess != nil {
		userID = sess.User.ID
	}
	canViewInternal := canViewInternalFields(sess)

	actors := []scraper.Actor{}
	if s.scr != nil {
		actors = s.scr.ListItemActors(r.Context(), id)
	}
	var nfoRoot, nfoTargetPath, nfoPreviewXML, nfoDiskXML string
	var nfoExists bool
	if s.scr != nil && canViewInternal {
		if snap, sErr := s.scr.BuildItemNFO(r.Context(), id); sErr == nil && snap != nil {
			nfoRoot = snap.RootElement
			nfoTargetPath = snap.TargetPath
			nfoExists = snap.ExistsOnDisk
			nfoPreviewXML = snap.PreviewXML
			nfoDiskXML = snap.DiskXML
		}
	}

	sources := []map[string]any{}
	var sRows *sql.Rows
	if workID != "" {
		sRows, err = s.db.QueryContext(r.Context(), `
			SELECT id, COALESCE(library_id,''), file_path, kind, COALESCE(source_kind,'local'), COALESCE(provider_id,''), strm_target,
			       container, video_codec, audio_codec, width, height, size_bytes, priority, COALESCE(health_state,'healthy'),
			       COALESCE(tech_profile_json,'{}'), probe_status, probe_error, missing
			FROM media_sources WHERE (item_id = ? OR work_id = ?) AND missing = 0
			ORDER BY CASE health_state WHEN 'healthy' THEN 0 WHEN 'degraded' THEN 1 ELSE 2 END ASC, priority DESC, created_at ASC
		`, id, workID)
	} else {
		sRows, err = s.db.QueryContext(r.Context(), `
			SELECT id, COALESCE(library_id,''), file_path, kind, COALESCE(source_kind,'local'), COALESCE(provider_id,''), strm_target,
			       container, video_codec, audio_codec, width, height, size_bytes, priority, COALESCE(health_state,'healthy'),
			       COALESCE(tech_profile_json,'{}'), probe_status, probe_error, missing
			FROM media_sources WHERE item_id = ?
			ORDER BY CASE health_state WHEN 'healthy' THEN 0 WHEN 'degraded' THEN 1 ELSE 2 END ASC, priority DESC, created_at ASC
		`, id)
	}
	if err == nil {
		for sRows.Next() {
			var sid, sLibID, fp, kind, sk, prov, st, cont, vc, ac, hs, techJSON, ps, pe string
			var wPx, hPx, prio, sMiss int
			var sz int64
			if sRows.Scan(&sid, &sLibID, &fp, &kind, &sk, &prov, &st, &cont, &vc, &ac, &wPx, &hPx, &sz, &prio, &hs, &techJSON, &ps, &pe, &sMiss) == nil {
				if sess != nil && sLibID != "" && !sess.User.CanAccessLibrary(sLibID) {
					continue
				}
				resLabel, isHDR := parseSourceTechSummary(techJSON, hPx)
				sources = append(sources, map[string]any{
					"id": sid, "file_path": fp, "kind": kind, "source_kind": sk, "provider_id": prov, "strm_target": telemetry.RedactURL(st),
					"container": cont, "video_codec": vc, "audio_codec": ac, "width": wPx, "height": hPx,
					"resolution": resLabel, "hdr": isHDR,
					"size_bytes": sz, "priority": prio, "health_state": hs, "probe_status": ps, "probe_error": pe, "missing": sMiss != 0,
				})
			}
		}
		_ = sRows.Close()
	}

	subtitles := []map[string]any{}
	subRows, _ := s.db.QueryContext(r.Context(), `SELECT id, source_id, stream_index, file_path, language, title, codec FROM external_subtitles WHERE item_id = ? ORDER BY stream_index ASC`, id)
	if subRows != nil {
		for subRows.Next() {
			var subID, subSrcID, sfp, slang, stitle, scodec string
			var sidx int
			if subRows.Scan(&subID, &subSrcID, &sidx, &sfp, &slang, &stitle, &scodec) == nil {
				subtitles = append(subtitles, map[string]any{
					"id": subID, "source_id": subSrcID, "stream_index": sidx, "file_path": sfp,
					"language": slang, "title": stitle, "codec": scodec,
				})
			}
		}
		_ = subRows.Close()
	}

	var thumbsList []thumbs.ThumbnailRecord
	if s.thumbs != nil {
		thumbsList, _ = s.thumbs.ListThumbnails(r.Context(), id, "")
	}

	var seriesTitle string
	if ityp == "Episode" && seriesID != "" {
		_ = s.db.QueryRowContext(r.Context(), `SELECT title FROM media_items WHERE id = ?`, seriesID).Scan(&seriesTitle)
	}

	var userPosTicks int64
	var userPlayed, userPlayCount, userFav int
	var userLastPlayed string
	if userID != "" {
		// Single authoritative source: user_work_state; user_item_data is a read-only projection (R-M09).
		if workID != "" {
			_ = s.db.QueryRowContext(r.Context(), `
				SELECT COALESCE(position_ticks,0), COALESCE(played,0), COALESCE(play_count,0), COALESCE(is_favorite,0), COALESCE(last_played_at,'')
				FROM user_work_state WHERE user_id = ? AND work_id = ?
			`, userID, workID).Scan(&userPosTicks, &userPlayed, &userPlayCount, &userFav, &userLastPlayed)
		} else {
			_ = s.db.QueryRowContext(r.Context(), `
				SELECT COALESCE(position_ticks,0), COALESCE(played,0), COALESCE(play_count,0), COALESCE(is_favorite,0), COALESCE(last_played_at,'')
				FROM user_item_data WHERE user_id = ? AND item_id = ?
			`, userID, id).Scan(&userPosTicks, &userPlayed, &userPlayCount, &userFav, &userLastPlayed)
		}
	}
	userData := map[string]any{
		"position_ticks": userPosTicks,
		"position_sec":   float64(userPosTicks) / 10_000_000.0,
		"played":         userPlayed != 0,
		"play_count":     userPlayCount,
		"is_favorite":    userFav != 0,
		"last_played_at": userLastPlayed,
	}

	var seasonsOut []map[string]any
	var resumeEpisode map[string]any
	if ityp == "Series" {
		seasonsOut, resumeEpisode = s.loadSeriesSeasonsForDetail(r.Context(), id, userID)
	}

	resp := map[string]any{
		"id": id, "library_id": lid, "work_id": workID, "type": ityp, "series_id": seriesID, "series_title": seriesTitle,
		"title": title, "original_title": orig, "sort_title": sortTitle,
		"overview": overview, "premiere_date": premiereDate, "year": year, "season_number": sea, "episode_number": ep,
		"runtime_ticks": ticks, "runtime_minutes": int(ticks / (60 * 10_000_000)),
		"community_rating": commRating, "official_rating": officialRating,
		"tmdb_id": tmdbID, "douban_id": doubanID, "imdb_id": imdbID,
		"genres": genres, "studios": studios, "tags": tags, "actors": actors,
		"locked_fields": locked, "nfo_path": nfoPath, "nfo_root": nfoRoot,
		"nfo_target_path": nfoTargetPath, "nfo_exists": nfoExists,
		"nfo_preview_xml": nfoPreviewXML, "nfo_disk_xml": nfoDiskXML,
		"has_poster": poster != "", "has_backdrop": backdrop != "",
		"scrape_status": scStat, "scrape_error": scErr, "missing": miss != 0,
		"sources": sources, "subtitles": subtitles, "thumbnails": thumbsList,
		"user_data": userData, "created_at": cat, "updated_at": uat,
	}
	if seasonsOut != nil {
		resp["seasons"] = seasonsOut
	}
	if resumeEpisode != nil {
		resp["resume_episode"] = resumeEpisode
	}
	if !canViewInternal {
		stripInternalFields(resp)
	}
	writeJSON(w, http.StatusOK, resp)
}

// canViewInternalFields reports whether the session belongs to a library or
// console administrator allowed to inspect server-internal diagnostics
// (nfo_*, scrape_error, file_path, strm_target, probe_error).
func canViewInternalFields(sess *auth.AuthSession) bool {
	if sess == nil {
		return false
	}
	return sess.User.IsAdmin() ||
		sess.User.HasPermission(auth.PermAdminLibraries) ||
		sess.User.HasPermission(auth.PermAdminAccess)
}

// stripInternalFields removes server-internal keys from an item-detail
// payload before returning it to plain media-play viewers (R-G12).
func stripInternalFields(resp map[string]any) {
	for _, k := range []string{"nfo_path", "nfo_root", "nfo_target_path", "nfo_exists", "nfo_preview_xml", "nfo_disk_xml", "scrape_error"} {
		delete(resp, k)
	}
	if raw, ok := resp["sources"].([]map[string]any); ok {
		for _, src := range raw {
			for _, k := range []string{"file_path", "strm_target", "probe_error"} {
				delete(src, k)
			}
		}
	}
	if raw, ok := resp["subtitles"].([]map[string]any); ok {
		for _, sub := range raw {
			delete(sub, "file_path")
		}
	}
	switch raw := resp["thumbnails"].(type) {
	case []thumbs.ThumbnailRecord:
		if len(raw) > 0 {
			sanitized := make([]thumbs.ThumbnailRecord, len(raw))
			copy(sanitized, raw)
			for i := range sanitized {
				sanitized[i].ImagePath = ""
			}
			resp["thumbnails"] = sanitized
		}
	case []map[string]any:
		for _, th := range raw {
			delete(th, "image_path")
		}
	}
}

func (s *Server) loadSeriesSeasonsForDetail(ctx context.Context, seriesID, userID string) ([]map[string]any, map[string]any) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT m.id, m.title, COALESCE(m.season_number,0), COALESCE(m.episode_number,0),
		       m.runtime_ticks, m.overview, m.poster_path,
		       COALESCE(u.position_ticks, 0), COALESCE(u.played, 0), COALESCE(u.last_played_at, '')
		FROM media_items m
		LEFT JOIN user_item_data u ON u.item_id = m.id AND u.user_id = ?
		WHERE m.series_id = ? AND m.type = 'Episode' AND m.missing = 0
		ORDER BY COALESCE(m.season_number,0) ASC, COALESCE(m.episode_number,0) ASC, m.title ASC
	`, userID, seriesID)
	if err != nil {
		return nil, nil
	}
	defer rows.Close()

	type epRow struct {
		id, title, overview, lastPlayed string
		season, episode                 int
		ticks, posTicks                 int64
		played, hasPoster               bool
	}
	var all []epRow
	seasonOrder := make([]int, 0, 4)
	bySeason := make(map[int][]map[string]any)

	for rows.Next() {
		var er epRow
		var poster string
		var playedInt int
		if rows.Scan(&er.id, &er.title, &er.season, &er.episode, &er.ticks, &er.overview, &poster, &er.posTicks, &playedInt, &er.lastPlayed) != nil {
			continue
		}
		er.played = playedInt != 0
		er.hasPoster = poster != ""
		all = append(all, er)

		if _, exists := bySeason[er.season]; !exists {
			seasonOrder = append(seasonOrder, er.season)
		}
		bySeason[er.season] = append(bySeason[er.season], map[string]any{
			"id":              er.id,
			"title":           er.title,
			"season_number":   er.season,
			"episode_number":  er.episode,
			"runtime_ticks":   er.ticks,
			"runtime_minutes": int(er.ticks / (60 * 10_000_000)),
			"overview":        er.overview,
			"has_poster":      er.hasPoster,
			"position_ticks":  er.posTicks,
			"position_sec":    float64(er.posTicks) / 10_000_000.0,
			"played":          er.played,
		})
	}
	if len(all) == 0 {
		return []map[string]any{}, nil
	}

	seasonsOut := make([]map[string]any, 0, len(seasonOrder))
	for _, sn := range seasonOrder {
		seasonsOut = append(seasonsOut, map[string]any{
			"season_number": sn,
			"episodes":      bySeason[sn],
		})
	}

	// Pick resume_episode: (a) most recently played unfinished episode, (b) first unwatched episode after latest played, else (c) first episode.
	pickIdx := -1
	bestUnfinishedTS := ""
	latestPlayedIdx := -1
	latestPlayedTS := ""
	for i, er := range all {
		if er.posTicks > 0 && !er.played && er.lastPlayed >= bestUnfinishedTS {
			bestUnfinishedTS = er.lastPlayed
			pickIdx = i
		}
		if (er.played || er.posTicks > 0) && er.lastPlayed >= latestPlayedTS {
			latestPlayedTS = er.lastPlayed
			latestPlayedIdx = i
		}
	}
	if pickIdx < 0 && latestPlayedIdx >= 0 {
		for i := latestPlayedIdx + 1; i < len(all); i++ {
			if !all[i].played {
				pickIdx = i
				break
			}
		}
	}
	if pickIdx < 0 {
		for i, er := range all {
			if !er.played {
				pickIdx = i
				break
			}
		}
	}
	if pickIdx < 0 {
		pickIdx = 0
	}

	chosen := all[pickIdx]
	resumeEp := map[string]any{
		"id":             chosen.id,
		"title":          chosen.title,
		"season_number":  chosen.season,
		"episode_number": chosen.episode,
		"position_sec":   float64(chosen.posTicks) / 10_000_000.0,
		"runtime_sec":    float64(chosen.ticks) / 10_000_000.0,
	}
	return seasonsOut, resumeEp
}

func (s *Server) handleReprobeItem(w http.ResponseWriter, r *http.Request) {
	if s.lib == nil {
		writeErr(w, http.StatusNotImplemented, "媒体库服务未启用")
		return
	}
	n, err := s.lib.ReprobeItem(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"probed": n})
}

func (s *Server) handleListItemThumbnails(w http.ResponseWriter, r *http.Request) {
	if s.thumbs == nil {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	list, err := s.thumbs.ListThumbnails(r.Context(), r.PathValue("id"), r.URL.Query().Get("kind"))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleGenerateItemThumbnails(w http.ResponseWriter, r *http.Request) {
	if s.thumbs == nil {
		writeErr(w, http.StatusNotImplemented, "预览图服务未启用")
		return
	}
	var req struct {
		Kind        string `json:"kind"`
		IntervalSec int    `json:"interval_sec"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	list, err := s.thumbs.GenerateItemThumbnails(r.Context(), r.PathValue("id"), req.Kind, req.IntervalSec)
	if err != nil {
		code := http.StatusBadRequest
		if errors.Is(err, thumbs.ErrThrottledByPlayback) {
			code = http.StatusTooManyRequests
		}
		writeErr(w, code, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleDeleteAdminItem(w http.ResponseWriter, r *http.Request) {
	if s.lib == nil {
		writeErr(w, http.StatusNotImplemented, "媒体库服务未启用")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeErr(w, http.StatusBadRequest, "缺少条目 ID")
		return
	}
	q := r.URL.Query()
	deleteFiles := parseAdminBoolDefault(q.Get("delete_files"), true)
	deleteFolder := parseAdminBoolDefault(q.Get("delete_folder"), true)

	if s.transcode != nil {
		s.transcode.StopByItemID(id)
	}
	res, err := s.lib.DeleteItem(r.Context(), id, library.DeleteOptions{
		DeleteFiles:  deleteFiles,
		DeleteFolder: deleteFolder,
	})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeErr(w, http.StatusNotFound, "媒体条目不存在")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if res != nil {
		if s.onLibraryItemsRemoved != nil {
			s.onLibraryItemsRemoved(res.LibraryID, res.DeletedItemIDs)
		} else if s.onLibraryChanged != nil {
			s.onLibraryChanged(res.LibraryID, nil)
		}
	}
	writeJSON(w, http.StatusOK, res)
}

func parseAdminBoolDefault(raw string, def bool) bool {
	if raw = strings.TrimSpace(raw); raw != "" {
		if b, err := strconv.ParseBool(raw); err == nil {
			return b
		}
	}
	return def
}

func (s *Server) handleEditItemMetadata(w http.ResponseWriter, r *http.Request) {
	var edit scraper.EditableMetadata
	if err := json.NewDecoder(r.Body).Decode(&edit); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	itemID := r.PathValue("id")
	if err := s.scr.EditMetadata(r.Context(), itemID, edit); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if s.lib != nil {
		_, _ = s.lib.SyncItemToWorkGraph(r.Context(), itemID)
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleScrapeItem(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ExternalID      string `json:"external_id"`
		Provider        string `json:"provider"`
		ForceRemote     bool   `json:"force_remote"`
		OverwriteLocked bool   `json:"overwrite_locked"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	itemID := r.PathValue("id")
	if err := s.scr.ScrapeItemWithProvider(r.Context(), itemID, req.ExternalID, req.Provider, req.ForceRemote || req.ExternalID != "", req.OverwriteLocked); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if s.lib != nil {
		_, _ = s.lib.SyncItemToWorkGraph(r.Context(), itemID)
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleScrapeSearch(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("q")
	mediaType := r.URL.Query().Get("type")
	provider := r.URL.Query().Get("provider")
	cands, err := s.scr.SearchWithProvider(r.Context(), q, 0, mediaType, provider)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, cands)
}

func (s *Server) handleScrapeTest(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Provider       string `json:"provider"`
		Query          string `json:"query"`
		ScrapeProxyURL string `json:"scrape_proxy_url"`
		TMDBAPIKey     string `json:"tmdb_api_key"`
		TMDBBaseURL    string `json:"tmdb_base_url"`
		DoubanCookie   string `json:"douban_cookie"`
		DoubanBaseURL  string `json:"douban_base_url"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	cfgSnap := s.cfg.Get()
	origTMDBBase := strings.TrimSpace(cfgSnap.TMDBBaseURL)
	origDoubanBase := strings.TrimSpace(cfgSnap.DoubanBaseURL)
	origProxy := strings.TrimSpace(cfgSnap.ScrapeProxyURL)
	suppliedTMDBKey := strings.TrimSpace(req.TMDBAPIKey) != "" && req.TMDBAPIKey != "********"
	suppliedDoubanCookie := strings.TrimSpace(req.DoubanCookie) != "" && req.DoubanCookie != "********"

	if strings.TrimSpace(req.ScrapeProxyURL) != "" {
		cfgSnap.ScrapeProxyURL = strings.TrimSpace(req.ScrapeProxyURL)
	}
	if suppliedTMDBKey {
		cfgSnap.TMDBAPIKey = strings.TrimSpace(req.TMDBAPIKey)
	}
	if strings.TrimSpace(req.TMDBBaseURL) != "" {
		cfgSnap.TMDBBaseURL = strings.TrimSpace(req.TMDBBaseURL)
	}
	if suppliedDoubanCookie {
		cfgSnap.DoubanCookie = strings.TrimSpace(req.DoubanCookie)
	}
	if strings.TrimSpace(req.DoubanBaseURL) != "" {
		cfgSnap.DoubanBaseURL = strings.TrimSpace(req.DoubanBaseURL)
	}
	// Never forward stored credentials to caller-overridden endpoints or proxies.
	if !suppliedTMDBKey && (strings.TrimSpace(cfgSnap.TMDBBaseURL) != origTMDBBase || strings.TrimSpace(cfgSnap.ScrapeProxyURL) != origProxy) {
		cfgSnap.TMDBAPIKey = ""
	}
	if !suppliedDoubanCookie && (strings.TrimSpace(cfgSnap.DoubanBaseURL) != origDoubanBase || strings.TrimSpace(cfgSnap.ScrapeProxyURL) != origProxy) {
		cfgSnap.DoubanCookie = ""
	}
	start := time.Now()
	cands, err := scraper.TestProvider(r.Context(), cfgSnap, req.Provider, req.Query)
	latency := time.Since(start).Milliseconds()
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	sampleTitle, sampleID := "", ""
	if len(cands) > 0 {
		sampleTitle = cands[0].Title
		sampleID = cands[0].ExternalID
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"provider":     strings.ToLower(strings.TrimSpace(req.Provider)),
		"count":        len(cands),
		"sample_title": sampleTitle,
		"sample_id":    sampleID,
		"latency_ms":   latency,
	})
}

// --- Cinema Resume & Hero Spotlight ---

type cinemaSpotlightItem struct {
	ID              string   `json:"id"`
	WorkID          string   `json:"work_id,omitempty"`
	LibraryID       string   `json:"library_id"`
	Title           string   `json:"title"`
	Type            string   `json:"type"`
	Year            int      `json:"year,omitempty"`
	Overview        string   `json:"overview,omitempty"`
	CommunityRating float64  `json:"community_rating,omitempty"`
	Genres          []string `json:"genres"`
	SeriesID        string   `json:"series_id,omitempty"`
	SeriesName      string   `json:"series_name,omitempty"`
	SeasonNumber    int      `json:"season_number,omitempty"`
	EpisodeNumber   int      `json:"episode_number,omitempty"`
	RuntimeTicks    int64    `json:"runtime_ticks"`
	PositionTicks   int64    `json:"position_ticks"`
	ProgressPct     int      `json:"progress_pct"`
	HasPoster       bool     `json:"has_poster"`
	HasBackdrop     bool     `json:"has_backdrop"`
	SourceSummary   string   `json:"source_summary,omitempty"`
}

func computeProgressPct(posTicks, runtimeTicks int64) int {
	if posTicks <= 0 || runtimeTicks <= 0 {
		return 0
	}
	pct := int(math.Round(float64(posTicks) * 100.0 / float64(runtimeTicks)))
	if pct < 1 {
		return 1
	}
	if pct > 99 {
		return 99
	}
	return pct
}

func (s *Server) formatItemSourceSummary(ctx context.Context, itemID, workID, itemType string) string {
	var (
		sourceKind, legacyKind, techJSON string
		height                           int
		err                              error
	)
	if itemType == "Series" {
		err = s.db.QueryRowContext(ctx, `
			SELECT COALESCE(ms.source_kind, ''), COALESCE(ms.kind, ''), COALESCE(ms.tech_profile_json, '{}'), COALESCE(ms.height, 0)
			FROM media_sources ms
			JOIN media_items ep ON ep.id = ms.item_id
			WHERE ep.series_id = ? AND ep.missing = 0 AND ms.missing = 0 AND COALESCE(ms.health_state, 'healthy') != 'unavailable'
			ORDER BY CASE ms.health_state WHEN 'healthy' THEN 0 WHEN 'degraded' THEN 1 ELSE 2 END ASC, ms.priority DESC, ms.created_at ASC
			LIMIT 1
		`, itemID).Scan(&sourceKind, &legacyKind, &techJSON, &height)
	} else if workID != "" {
		err = s.db.QueryRowContext(ctx, `
			SELECT COALESCE(source_kind, ''), COALESCE(kind, ''), COALESCE(tech_profile_json, '{}'), COALESCE(height, 0)
			FROM media_sources
			WHERE (item_id = ? OR work_id = ?) AND missing = 0 AND COALESCE(health_state, 'healthy') != 'unavailable'
			ORDER BY CASE health_state WHEN 'healthy' THEN 0 WHEN 'degraded' THEN 1 ELSE 2 END ASC, priority DESC, created_at ASC
			LIMIT 1
		`, itemID, workID).Scan(&sourceKind, &legacyKind, &techJSON, &height)
	} else {
		err = s.db.QueryRowContext(ctx, `
			SELECT COALESCE(source_kind, ''), COALESCE(kind, ''), COALESCE(tech_profile_json, '{}'), COALESCE(height, 0)
			FROM media_sources
			WHERE item_id = ? AND missing = 0 AND COALESCE(health_state, 'healthy') != 'unavailable'
			ORDER BY CASE health_state WHEN 'healthy' THEN 0 WHEN 'degraded' THEN 1 ELSE 2 END ASC, priority DESC, created_at ASC
			LIMIT 1
		`, itemID).Scan(&sourceKind, &legacyKind, &techJSON, &height)
	}
	if err != nil {
		return ""
	}

	resLabel, isHDR := parseSourceTechSummary(techJSON, height)
	if strings.EqualFold(resLabel, "2160p") {
		resLabel = "4K"
	}
	sk := strings.ToLower(strings.TrimSpace(sourceKind))
	if sk == "" {
		lk := strings.ToLower(strings.TrimSpace(legacyKind))
		if lk == "local" {
			sk = "local"
		} else if lk == "live" {
			sk = "live"
		} else {
			sk = "virtual"
		}
	}
	origin := "云端"
	if sk == "local" {
		origin = "本地"
	} else if sk == "live" {
		origin = "直播"
	}

	specParts := make([]string, 0, 2)
	if resLabel != "" {
		specParts = append(specParts, resLabel)
	}
	if isHDR {
		specParts = append(specParts, "HDR")
	}
	if len(specParts) == 0 {
		return origin
	}
	return strings.Join(specParts, " ") + " / " + origin
}

func (s *Server) handleCinemaResume(w http.ResponseWriter, r *http.Request) {
	sess := currentAdminSession(r)
	if sess == nil {
		writeErr(w, http.StatusUnauthorized, "未登录")
		return
	}
	ctx := r.Context()
	allowedLibs := allowedLibraryIDsForSession(sess)

	libFilterSQL := ""
	var libFilterArgs []any
	if allowedLibs != nil {
		if len(allowedLibs) == 0 {
			writeJSON(w, http.StatusOK, map[string]any{
				"spotlight": []cinemaSpotlightItem{},
				"resume":    []cinemaSpotlightItem{},
			})
			return
		}
		ph := make([]string, len(allowedLibs))
		for i, id := range allowedLibs {
			ph[i] = "?"
			libFilterArgs = append(libFilterArgs, id)
		}
		libFilterSQL = " AND mi.library_id IN (" + strings.Join(ph, ",") + ")"
	}

	// 1. Resume rail: up to 12 in-progress playable items merging user_work_state and user_item_data.
	resumeArgs := append([]any{sess.User.ID, sess.User.ID}, libFilterArgs...)
	resumeRows, err := s.db.QueryContext(ctx, `
		SELECT mi.id, COALESCE(mi.work_id, ''), mi.library_id, mi.title, mi.type,
		       COALESCE(mi.year, 0), COALESCE(mi.overview, ''), COALESCE(mi.community_rating, 0), COALESCE(mi.genres_json, '[]'),
		       COALESCE(mi.series_id, ''), COALESCE(ser.title, ''), COALESCE(mi.season_number, 0), COALESCE(mi.episode_number, 0),
		       COALESCE(mi.runtime_ticks, 0),
		       MAX(COALESCE(uid.position_ticks, 0), COALESCE(uws.position_ticks, 0)) AS eff_pos,
		       COALESCE(mi.poster_path, ''), COALESCE(mi.backdrop_path, '')
		FROM media_items mi
		LEFT JOIN media_items ser ON ser.id = mi.series_id
		LEFT JOIN user_item_data uid ON uid.user_id = ? AND uid.item_id = mi.id
		LEFT JOIN user_work_state uws ON uws.user_id = ? AND uws.work_id = mi.work_id AND mi.work_id != ''
		WHERE mi.missing = 0
		  AND mi.type IN ('Movie', 'Episode', 'Video')
		  AND MAX(COALESCE(uid.position_ticks, 0), COALESCE(uws.position_ticks, 0)) > 0
		  AND COALESCE(uid.played, 0) = 0
		  AND COALESCE(uws.played, 0) = 0`+libFilterSQL+`
		ORDER BY CASE WHEN COALESCE(uws.last_played_at, '') > COALESCE(uid.last_played_at, '') THEN COALESCE(uws.last_played_at, '') ELSE COALESCE(uid.last_played_at, '') END DESC,
		         mi.updated_at DESC
		LIMIT 12
	`, resumeArgs...)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	resume := make([]cinemaSpotlightItem, 0, 12)
	for resumeRows.Next() {
		var (
			it                                   cinemaSpotlightItem
			genresJSON, posterPath, backdropPath string
		)
		if resumeRows.Scan(
			&it.ID, &it.WorkID, &it.LibraryID, &it.Title, &it.Type,
			&it.Year, &it.Overview, &it.CommunityRating, &genresJSON,
			&it.SeriesID, &it.SeriesName, &it.SeasonNumber, &it.EpisodeNumber,
			&it.RuntimeTicks, &it.PositionTicks, &posterPath, &backdropPath,
		) != nil {
			continue
		}
		if !sess.User.CanAccessLibrary(it.LibraryID) {
			continue
		}
		_ = json.Unmarshal([]byte(genresJSON), &it.Genres)
		if it.Genres == nil {
			it.Genres = []string{}
		}
		it.HasPoster = posterPath != ""
		it.HasBackdrop = backdropPath != ""
		it.ProgressPct = computeProgressPct(it.PositionTicks, it.RuntimeTicks)
		it.SourceSummary = s.formatItemSourceSummary(ctx, it.ID, it.WorkID, it.Type)
		resume = append(resume, it)
	}
	_ = resumeRows.Close()

	// 2. Spotlight: up to 5 featured playable Movie/Series items, prioritizing in-progress items & backdrops.
	spotlight := make([]cinemaSpotlightItem, 0, 5)
	seenSpotlight := make(map[string]bool, 5)
	for _, rItem := range resume {
		if len(spotlight) >= 5 {
			break
		}
		if rItem.Type == "Movie" && !seenSpotlight[rItem.ID] {
			seenSpotlight[rItem.ID] = true
			spotlight = append(spotlight, rItem)
		} else if rItem.Type == "Episode" && rItem.SeriesID != "" && !seenSpotlight[rItem.SeriesID] {
			var (
				ser                                  cinemaSpotlightItem
				genresJSON, posterPath, backdropPath string
			)
			if s.db.QueryRowContext(ctx, `
				SELECT id, COALESCE(work_id, ''), library_id, title, type,
				       COALESCE(year, 0), COALESCE(overview, ''), COALESCE(community_rating, 0), COALESCE(genres_json, '[]'),
				       COALESCE(runtime_ticks, 0), COALESCE(poster_path, ''), COALESCE(backdrop_path, '')
				FROM media_items WHERE id = ? AND missing = 0
			`, rItem.SeriesID).Scan(
				&ser.ID, &ser.WorkID, &ser.LibraryID, &ser.Title, &ser.Type,
				&ser.Year, &ser.Overview, &ser.CommunityRating, &genresJSON,
				&ser.RuntimeTicks, &posterPath, &backdropPath,
			) == nil && sess.User.CanAccessLibrary(ser.LibraryID) {
				_ = json.Unmarshal([]byte(genresJSON), &ser.Genres)
				if ser.Genres == nil {
					ser.Genres = []string{}
				}
				ser.HasPoster = posterPath != ""
				ser.HasBackdrop = backdropPath != ""
				ser.PositionTicks = rItem.PositionTicks
				ser.ProgressPct = rItem.ProgressPct
				ser.SeasonNumber = rItem.SeasonNumber
				ser.EpisodeNumber = rItem.EpisodeNumber
				ser.SourceSummary = rItem.SourceSummary
				seenSpotlight[ser.ID] = true
				spotlight = append(spotlight, ser)
			}
		}
	}

	if len(spotlight) < 5 {
		spotRows, sErr := s.db.QueryContext(ctx, `
			SELECT mi.id, COALESCE(mi.work_id, ''), mi.library_id, mi.title, mi.type,
			       COALESCE(mi.year, 0), COALESCE(mi.overview, ''), COALESCE(mi.community_rating, 0), COALESCE(mi.genres_json, '[]'),
			       COALESCE(mi.runtime_ticks, 0), COALESCE(mi.poster_path, ''), COALESCE(mi.backdrop_path, '')
			FROM media_items mi
			WHERE mi.missing = 0
			  AND mi.type IN ('Movie', 'Series')`+libFilterSQL+`
			ORDER BY CASE WHEN COALESCE(mi.backdrop_path, '') != '' THEN 0 ELSE 1 END ASC,
			         COALESCE(mi.community_rating, 0) DESC,
			         mi.created_at DESC
			LIMIT 15
		`, libFilterArgs...)
		if sErr == nil {
			for spotRows.Next() && len(spotlight) < 5 {
				var (
					it                                   cinemaSpotlightItem
					genresJSON, posterPath, backdropPath string
				)
				if spotRows.Scan(
					&it.ID, &it.WorkID, &it.LibraryID, &it.Title, &it.Type,
					&it.Year, &it.Overview, &it.CommunityRating, &genresJSON,
					&it.RuntimeTicks, &posterPath, &backdropPath,
				) != nil {
					continue
				}
				if seenSpotlight[it.ID] || !sess.User.CanAccessLibrary(it.LibraryID) {
					continue
				}
				_ = json.Unmarshal([]byte(genresJSON), &it.Genres)
				if it.Genres == nil {
					it.Genres = []string{}
				}
				it.HasPoster = posterPath != ""
				it.HasBackdrop = backdropPath != ""
				it.SourceSummary = s.formatItemSourceSummary(ctx, it.ID, it.WorkID, it.Type)
				seenSpotlight[it.ID] = true
				spotlight = append(spotlight, it)
			}
			_ = spotRows.Close()
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"spotlight": spotlight,
		"resume":    resume,
	})
}

// --- Watch & Organize ---
