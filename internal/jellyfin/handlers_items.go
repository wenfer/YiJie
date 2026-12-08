package jellyfin

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"

	"yijie/internal/auth"
	"yijie/internal/crypto"
	"yijie/internal/library"
)

func userLibraryFilterSQL(u auth.User, col string) (string, []any) {
	if u.IsAdmin() || u.AllowAllLibraries {
		return "", nil
	}
	if len(u.AllowedLibraryIDs) == 0 {
		return "1 = 0", nil
	}
	ph := make([]string, len(u.AllowedLibraryIDs))
	args := make([]any, len(u.AllowedLibraryIDs))
	for i, id := range u.AllowedLibraryIDs {
		ph[i] = "?"
		args[i] = id
	}
	return col + " IN (" + strings.Join(ph, ",") + ")", args
}

func (s *Server) handleUserViews(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	c := s.cfg.Get()
	sess := sessionFromReq(r)
	rows, err := s.db.QueryContext(r.Context(), `SELECT id, name, type, COALESCE(cover_path,''), created_at, updated_at FROM libraries ORDER BY created_at ASC`)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer rows.Close()

	items := make([]BaseItemDto, 0)
	for rows.Next() {
		var id, name, typ, coverPath, createdAt, updatedAt string
		if err := rows.Scan(&id, &name, &typ, &coverPath, &createdAt, &updatedAt); err != nil {
			continue
		}
		if sess != nil && !sess.User.CanAccessLibrary(id) {
			continue
		}
		collType := "movies"
		switch typ {
		case "series":
			collType = "tvshows"
		case "other":
			collType = "homevideos"
		}
		imgTags := map[string]string{}
		if strings.TrimSpace(coverPath) != "" {
			imgTags["Primary"] = crypto.StableGUID("libcover", coverPath+":"+updatedAt)[:12]
		}
		items = append(items, BaseItemDto{
			Name:              name,
			ServerId:          c.ServerID,
			Id:                id,
			DateCreated:       createdAt,
			PlayAccess:        "Full",
			IsFolder:          true,
			Type:              "CollectionFolder",
			CollectionType:    collType,
			LocationType:      "FileSystem",
			ImageTags:         imgTags,
			BackdropImageTags: []string{},
		})
	}
	if s.hasPlayableItemsForUser(r.Context(), sess) {
		items = append(items, s.boxsetsViewDTO())
	}
	allowLiveTV := sess == nil || sess.User.AllowsLiveTV()
	if allowLiveTV && s.livetv != nil && s.livetv.CountEnabledChannels(r.Context()) > 0 {
		items = append(items, BaseItemDto{
			Name:              "电视直播",
			ServerId:          c.ServerID,
			Id:                s.liveTVViewID(),
			PlayAccess:        "Full",
			IsFolder:          true,
			Type:              "CollectionFolder",
			CollectionType:    "livetv",
			LocationType:      "Virtual",
			ImageTags:         map[string]string{},
			BackdropImageTags: []string{},
		})
	}
	writeJSON(w, http.StatusOK, QueryResult{
		Items:            items,
		TotalRecordCount: len(items),
		StartIndex:       0,
	})
}

func (s *Server) handleItemsRoot(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	c := s.cfg.Get()
	writeJSON(w, http.StatusOK, BaseItemDto{
		Name:              "Media Folders",
		ServerId:          c.ServerID,
		Id:                crypto.StableGUID("root", c.ServerID),
		PlayAccess:        "Full",
		IsFolder:          true,
		Type:              "UserRootFolder",
		LocationType:      "FileSystem",
		ImageTags:         map[string]string{},
		BackdropImageTags: []string{},
	})
}

func (s *Server) handleItems(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	sess := sessionFromReq(r)
	q := r.URL.Query()
	parentID := strings.TrimSpace(q.Get("ParentId"))
	includeTypes := splitMultiParam(q.Get("IncludeItemTypes"))
	if parentID == s.boxsetsViewID() {
		s.handleSmartBoxSetsList(w, r, sess)
		return
	}
	if def, ok := s.matchSmartCollection(parentID); ok {
		s.handleSmartBoxSetChildren(w, r, sess, def)
		return
	}
	for _, t := range includeTypes {
		if strings.EqualFold(t, "BoxSet") {
			s.handleSmartBoxSetsList(w, r, sess)
			return
		}
	}
	if s.livetv != nil {
		if parentID == s.liveTVViewID() {
			if sess != nil && !sess.User.AllowsLiveTV() {
				writeJSON(w, http.StatusOK, QueryResult{Items: []BaseItemDto{}, TotalRecordCount: 0})
				return
			}
			s.handleLiveTvChannels(w, r, nil)
			return
		}
		for _, t := range includeTypes {
			if strings.EqualFold(t, "TvChannel") || strings.EqualFold(t, "LiveTvChannel") {
				if sess != nil && !sess.User.AllowsLiveTV() {
					writeJSON(w, http.StatusOK, QueryResult{Items: []BaseItemDto{}, TotalRecordCount: 0})
					return
				}
				s.handleLiveTvChannels(w, r, nil)
				return
			}
		}
	}
	searchTerm := strings.TrimSpace(q.Get("SearchTerm"))
	personIDs := splitMultiParam(q.Get("PersonIds"))
	genres := splitMultiParam(q.Get("Genres"))
	years := splitMultiParam(q.Get("Years"))
	filters := splitMultiParam(q.Get("Filters"))
	recursive := strings.EqualFold(q.Get("Recursive"), "true")
	sortBy := strings.ToLower(strings.TrimSpace(q.Get("SortBy")))
	sortOrder := strings.ToUpper(strings.TrimSpace(q.Get("SortOrder")))
	if sortOrder != "DESC" {
		sortOrder = "ASC"
	}

	startIndex := parseIntDefault(q.Get("StartIndex"), 0)
	if startIndex < 0 {
		startIndex = 0
	}
	limit := parseIntDefault(q.Get("Limit"), 100)
	if limit <= 0 || limit > 500 {
		limit = 100
	}

	where := []string{"m.missing = 0"}
	args := []any{}
	if sess != nil {
		if libCond, libArgs := userLibraryFilterSQL(sess.User, "m.library_id"); libCond != "" {
			where = append(where, libCond)
			args = append(args, libArgs...)
		}
	}

	if parentID != "" {
		if recursive {
			where = append(where, "(m.library_id = ? OR m.parent_id = ? OR m.series_id = ? OR m.season_id = ?)")
			args = append(args, parentID, parentID, parentID, parentID)
		} else {
			where = append(where, "m.parent_id = ?")
			args = append(args, parentID)
		}
	}

	if len(includeTypes) > 0 {
		ph := make([]string, len(includeTypes))
		for i, t := range includeTypes {
			ph[i] = "?"
			args = append(args, t)
		}
		where = append(where, "m.type IN ("+strings.Join(ph, ",")+")")
	} else if parentID == "" && searchTerm == "" {
		where = append(where, "m.type IN ('Movie','Series','Video')")
	}

	if searchTerm != "" {
		where = append(where, "(m.title LIKE ? OR m.original_title LIKE ?)")
		like := "%" + searchTerm + "%"
		args = append(args, like, like)
	}

	if len(years) > 0 {
		ph := make([]string, len(years))
		for i, y := range years {
			ph[i] = "?"
			args = append(args, y)
		}
		where = append(where, "CAST(m.year AS TEXT) IN ("+strings.Join(ph, ",")+")")
	}

	for _, g := range genres {
		where = append(where, "m.genres_json LIKE ?")
		args = append(args, "%"+g+"%")
	}

	if len(personIDs) > 0 {
		ph := make([]string, len(personIDs))
		for i, pid := range personIDs {
			ph[i] = "?"
			args = append(args, pid)
		}
		where = append(where, "EXISTS (SELECT 1 FROM item_persons ip WHERE ip.item_id = m.id AND ip.person_id IN ("+strings.Join(ph, ",")+"))")
	}

	for _, f := range filters {
		switch strings.ToLower(f) {
		case "isplayed":
			where = append(where, "COALESCE(u.played, 0) = 1")
		case "isunplayed":
			where = append(where, "COALESCE(u.played, 0) = 0")
		case "isfavorite":
			where = append(where, "COALESCE(u.is_favorite, 0) = 1")
		case "isresumable":
			where = append(where, "COALESCE(u.position_ticks, 0) > 0")
		}
	}

	whereSQL := strings.Join(where, " AND ")
	var total int
	needsUserJoin := false
	for _, f := range filters {
		switch strings.ToLower(f) {
		case "isplayed", "isunplayed", "isfavorite", "isresumable":
			needsUserJoin = true
		}
	}
	if needsUserJoin || strings.Contains(sortBy, "dateplayed") {
		countQuery := fmt.Sprintf(`SELECT COUNT(1) FROM media_items m LEFT JOIN user_item_data u ON u.item_id = m.id AND u.user_id = ? WHERE %s`, whereSQL)
		if err := s.db.QueryRowContext(r.Context(), countQuery, append([]any{sess.User.ID}, args...)...).Scan(&total); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
	} else {
		cacheKey := whereSQL + "|" + fmt.Sprint(args)
		nowT := time.Now()
		s.countMu.Lock()
		cc, hit := s.countCache[cacheKey]
		s.countMu.Unlock()
		if hit && nowT.Before(cc.expiresAt) {
			total = cc.total
		} else {
			countQuery := fmt.Sprintf(`SELECT COUNT(1) FROM media_items m WHERE %s`, whereSQL)
			if err := s.db.QueryRowContext(r.Context(), countQuery, args...).Scan(&total); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			s.countMu.Lock()
			if len(s.countCache) > 128 {
				s.countCache = make(map[string]cachedCount)
			}
			s.countCache[cacheKey] = cachedCount{total: total, expiresAt: nowT.Add(2 * time.Second)}
			s.countMu.Unlock()
		}
	}

	orderSQL := "m.sort_title " + sortOrder + ", m.id ASC"
	switch {
	case strings.Contains(sortBy, "datecreated"):
		orderSQL = "m.created_at " + sortOrder + ", m.id ASC"
	case strings.Contains(sortBy, "productionyear"):
		orderSQL = "COALESCE(m.year, 0) " + sortOrder + ", m.sort_title ASC"
	case strings.Contains(sortBy, "communityrating"):
		orderSQL = "COALESCE(m.community_rating, 0) " + sortOrder + ", m.sort_title ASC"
	case strings.Contains(sortBy, "indexnumber"):
		orderSQL = "COALESCE(m.season_number, 0) ASC, COALESCE(m.episode_number, 0) ASC, m.id ASC"
	case strings.Contains(sortBy, "dateplayed"):
		orderSQL = "COALESCE(u.last_played_at, '') " + sortOrder + ", m.id ASC"
	}

	var query string
	var fullArgs []any
	if !needsUserJoin && !strings.Contains(sortBy, "dateplayed") {
		// Deferred join: resolve LIMIT/OFFSET purely inside media_items covering index before joining user_item_data (NFR-01).
		query = fmt.Sprintf(`
			SELECT m.id, m.library_id, COALESCE(m.parent_id,''), COALESCE(m.series_id,''), COALESCE(m.season_id,''),
			       m.type, m.title, m.original_title, m.sort_title, m.overview, COALESCE(m.year,0), COALESCE(m.premiere_date,''),
			       COALESCE(m.season_number,0), COALESCE(m.episode_number,0), m.runtime_ticks, m.tmdb_id, m.imdb_id,
			       m.genres_json, m.studios_json, m.tags_json, m.official_rating, COALESCE(m.community_rating,0),
			       m.poster_path, m.backdrop_path, m.thumb_path, m.created_at,
			       COALESCE(u.position_ticks,0), COALESCE(u.played,0), COALESCE(u.play_count,0), COALESCE(u.is_favorite,0), COALESCE(u.last_played_at,'')
			FROM media_items m
			LEFT JOIN user_item_data u ON u.item_id = m.id AND u.user_id = ?
			WHERE m.id IN (
				SELECT m.id FROM media_items m WHERE %s ORDER BY %s LIMIT ? OFFSET ?
			)
			ORDER BY %s
		`, whereSQL, orderSQL, orderSQL)
		fullArgs = append([]any{sess.User.ID}, args...)
		fullArgs = append(fullArgs, limit, startIndex)
	} else {
		query = fmt.Sprintf(`
			SELECT m.id, m.library_id, COALESCE(m.parent_id,''), COALESCE(m.series_id,''), COALESCE(m.season_id,''),
			       m.type, m.title, m.original_title, m.sort_title, m.overview, COALESCE(m.year,0), COALESCE(m.premiere_date,''),
			       COALESCE(m.season_number,0), COALESCE(m.episode_number,0), m.runtime_ticks, m.tmdb_id, m.imdb_id,
			       m.genres_json, m.studios_json, m.tags_json, m.official_rating, COALESCE(m.community_rating,0),
			       m.poster_path, m.backdrop_path, m.thumb_path, m.created_at,
			       COALESCE(u.position_ticks,0), COALESCE(u.played,0), COALESCE(u.play_count,0), COALESCE(u.is_favorite,0), COALESCE(u.last_played_at,'')
			FROM media_items m
			LEFT JOIN user_item_data u ON u.item_id = m.id AND u.user_id = ?
			WHERE %s
			ORDER BY %s
			LIMIT ? OFFSET ?
		`, whereSQL, orderSQL)
		fullArgs = append([]any{sess.User.ID}, args...)
		fullArgs = append(fullArgs, limit, startIndex)
	}
	rows, err := s.db.QueryContext(r.Context(), query, fullArgs...)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer rows.Close()

	items, err := s.scanItemRows(r.Context(), rows, false)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusOK, QueryResult{
		Items:            items,
		TotalRecordCount: total,
		StartIndex:       startIndex,
	})
}

func (s *Server) handleItemDetail(w http.ResponseWriter, r *http.Request, params map[string]string) {
	sess := sessionFromReq(r)
	itemID := params["itemId"]
	if itemID == s.boxsetsViewID() {
		if !s.hasPlayableItemsForUser(r.Context(), sess) {
			http.NotFound(w, r)
			return
		}
		writeJSON(w, http.StatusOK, s.boxsetsViewDTO())
		return
	}
	if def, ok := s.matchSmartCollection(itemID); ok {
		dto, _, err := s.buildSmartBoxSetDTO(r.Context(), sess, def)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, http.StatusOK, dto)
		return
	}
	detailWhere := "m.id = ? AND m.missing = 0"
	detailArgs := []any{sess.User.ID, itemID}
	if libCond, libArgs := userLibraryFilterSQL(sess.User, "m.library_id"); libCond != "" {
		detailWhere += " AND " + libCond
		detailArgs = append(detailArgs, libArgs...)
	}
	rows, err := s.db.QueryContext(r.Context(), fmt.Sprintf(`
		SELECT m.id, m.library_id, COALESCE(m.parent_id,''), COALESCE(m.series_id,''), COALESCE(m.season_id,''),
		       m.type, m.title, m.original_title, m.sort_title, m.overview, COALESCE(m.year,0), COALESCE(m.premiere_date,''),
		       COALESCE(m.season_number,0), COALESCE(m.episode_number,0), m.runtime_ticks, m.tmdb_id, m.imdb_id,
		       m.genres_json, m.studios_json, m.tags_json, m.official_rating, COALESCE(m.community_rating,0),
		       m.poster_path, m.backdrop_path, m.thumb_path, m.created_at,
		       COALESCE(u.position_ticks,0), COALESCE(u.played,0), COALESCE(u.play_count,0), COALESCE(u.is_favorite,0), COALESCE(u.last_played_at,'')
		FROM media_items m
		LEFT JOIN user_item_data u ON u.item_id = m.id AND u.user_id = ?
		WHERE %s
	`, detailWhere), detailArgs...)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer rows.Close()

	items, err := s.scanItemRows(r.Context(), rows, true)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if len(items) == 0 {
		if s.livetv != nil && sess.User.AllowsLiveTV() {
			if ch, chErr := s.livetv.GetChannel(r.Context(), itemID); chErr == nil && ch.Enabled {
				writeJSON(w, http.StatusOK, s.channelToBaseItem(*ch, s.cfg.Get().ServerID))
				return
			}
		}
		http.NotFound(w, r)
		return
	}
	writeJSON(w, http.StatusOK, items[0])
}

func (s *Server) handleDeleteItem(w http.ResponseWriter, r *http.Request, params map[string]string) {
	itemID := strings.TrimSpace(params["itemId"])
	if itemID == "" {
		http.Error(w, "missing itemId", http.StatusBadRequest)
		return
	}
	s.deleteJellyfinItems(w, r, []string{itemID}, true)
}

func (s *Server) handleDeleteItems(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	q := r.URL.Query()
	raw := q.Get("Ids")
	if strings.TrimSpace(raw) == "" {
		raw = q.Get("ids")
	}
	ids := splitMultiParam(raw)
	if len(ids) == 0 {
		http.Error(w, "missing Ids", http.StatusBadRequest)
		return
	}
	s.deleteJellyfinItems(w, r, ids, len(ids) == 1)
}

func (s *Server) deleteJellyfinItems(w http.ResponseWriter, r *http.Request, ids []string, notFoundOnMissing bool) {
	sess := sessionFromReq(r)
	if sess == nil || !sess.User.AllowsDelete() {
		http.Error(w, "forbidden: content deletion is disabled for this user", http.StatusForbidden)
		return
	}
	q := r.URL.Query()
	opts := library.DeleteOptions{
		DeleteFiles:  parseBoolQueryDefault(q.Get, true, "deleteFiles", "delete_files"),
		DeleteFolder: parseBoolQueryDefault(q.Get, true, "deleteFolder", "delete_folder"),
	}
	deleter := s.itemDeleter()
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		var itemLibID string
		if qErr := s.db.QueryRowContext(r.Context(), `SELECT library_id FROM media_items WHERE id = ? AND missing = 0`, id).Scan(&itemLibID); qErr == nil {
			if !sess.User.CanAccessLibrary(itemLibID) {
				http.Error(w, "forbidden: library access denied", http.StatusForbidden)
				return
			}
		}
		if s.transcode != nil {
			s.transcode.StopByItemID(id)
		}
		res, err := deleter.DeleteItem(r.Context(), id, opts)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				if notFoundOnMissing {
					http.NotFound(w, r)
					return
				}
				continue
			}
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if res != nil {
			s.NotifyLibraryItemsRemoved(res.LibraryID, res.DeletedItemIDs...)
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func parseBoolQueryDefault(get func(string) string, def bool, keys ...string) bool {
	for _, k := range keys {
		if v := strings.TrimSpace(get(k)); v != "" {
			if b, err := strconv.ParseBool(v); err == nil {
				return b
			}
		}
	}
	return def
}

func (s *Server) handleShowSeasons(w http.ResponseWriter, r *http.Request, params map[string]string) {
	sess := sessionFromReq(r)
	seriesID := params["seriesId"]
	where := "m.series_id = ? AND m.type = 'Season' AND m.missing = 0"
	args := []any{sess.User.ID, seriesID}
	if libCond, libArgs := userLibraryFilterSQL(sess.User, "m.library_id"); libCond != "" {
		where += " AND " + libCond
		args = append(args, libArgs...)
	}
	rows, err := s.db.QueryContext(r.Context(), fmt.Sprintf(`
		SELECT m.id, m.library_id, COALESCE(m.parent_id,''), COALESCE(m.series_id,''), COALESCE(m.season_id,''),
		       m.type, m.title, m.original_title, m.sort_title, m.overview, COALESCE(m.year,0), COALESCE(m.premiere_date,''),
		       COALESCE(m.season_number,0), COALESCE(m.episode_number,0), m.runtime_ticks, m.tmdb_id, m.imdb_id,
		       m.genres_json, m.studios_json, m.tags_json, m.official_rating, COALESCE(m.community_rating,0),
		       m.poster_path, m.backdrop_path, m.thumb_path, m.created_at,
		       COALESCE(u.position_ticks,0), COALESCE(u.played,0), COALESCE(u.play_count,0), COALESCE(u.is_favorite,0), COALESCE(u.last_played_at,'')
		FROM media_items m
		LEFT JOIN user_item_data u ON u.item_id = m.id AND u.user_id = ?
		WHERE %s
		ORDER BY COALESCE(m.season_number, 0) ASC
	`, where), args...)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer rows.Close()
	items, _ := s.scanItemRows(r.Context(), rows, false)
	writeJSON(w, http.StatusOK, QueryResult{Items: items, TotalRecordCount: len(items)})
}

func (s *Server) handleShowEpisodes(w http.ResponseWriter, r *http.Request, params map[string]string) {
	sess := sessionFromReq(r)
	seriesID := params["seriesId"]
	seasonID := strings.TrimSpace(r.URL.Query().Get("SeasonId"))
	seasonNum := strings.TrimSpace(r.URL.Query().Get("Season"))

	where := "m.series_id = ? AND m.type = 'Episode' AND m.missing = 0"
	args := []any{sess.User.ID, seriesID}
	if libCond, libArgs := userLibraryFilterSQL(sess.User, "m.library_id"); libCond != "" {
		where += " AND " + libCond
		args = append(args, libArgs...)
	}
	if seasonID != "" {
		where += " AND m.season_id = ?"
		args = append(args, seasonID)
	}
	if seasonNum != "" {
		where += " AND m.season_number = ?"
		args = append(args, parseIntDefault(seasonNum, 1))
	}

	rows, err := s.db.QueryContext(r.Context(), fmt.Sprintf(`
		SELECT m.id, m.library_id, COALESCE(m.parent_id,''), COALESCE(m.series_id,''), COALESCE(m.season_id,''),
		       m.type, m.title, m.original_title, m.sort_title, m.overview, COALESCE(m.year,0), COALESCE(m.premiere_date,''),
		       COALESCE(m.season_number,0), COALESCE(m.episode_number,0), m.runtime_ticks, m.tmdb_id, m.imdb_id,
		       m.genres_json, m.studios_json, m.tags_json, m.official_rating, COALESCE(m.community_rating,0),
		       m.poster_path, m.backdrop_path, m.thumb_path, m.created_at,
		       COALESCE(u.position_ticks,0), COALESCE(u.played,0), COALESCE(u.play_count,0), COALESCE(u.is_favorite,0), COALESCE(u.last_played_at,'')
		FROM media_items m
		LEFT JOIN user_item_data u ON u.item_id = m.id AND u.user_id = ?
		WHERE %s
		ORDER BY COALESCE(m.season_number, 0) ASC, COALESCE(m.episode_number, 0) ASC
	`, where), args...)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer rows.Close()
	items, _ := s.scanItemRows(r.Context(), rows, false)
	writeJSON(w, http.StatusOK, QueryResult{Items: items, TotalRecordCount: len(items)})
}

func (s *Server) handleResumeItems(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	sess := sessionFromReq(r)
	limit := parseIntDefault(r.URL.Query().Get("Limit"), 20)
	where := "u.user_id = ? AND u.position_ticks > 0 AND u.played = 0 AND m.missing = 0 AND m.type IN ('Movie','Episode','Video')"
	args := []any{sess.User.ID}
	if libCond, libArgs := userLibraryFilterSQL(sess.User, "m.library_id"); libCond != "" {
		where += " AND " + libCond
		args = append(args, libArgs...)
	}
	args = append(args, limit)
	rows, err := s.db.QueryContext(r.Context(), fmt.Sprintf(`
		SELECT m.id, m.library_id, COALESCE(m.parent_id,''), COALESCE(m.series_id,''), COALESCE(m.season_id,''),
		       m.type, m.title, m.original_title, m.sort_title, m.overview, COALESCE(m.year,0), COALESCE(m.premiere_date,''),
		       COALESCE(m.season_number,0), COALESCE(m.episode_number,0), m.runtime_ticks, m.tmdb_id, m.imdb_id,
		       m.genres_json, m.studios_json, m.tags_json, m.official_rating, COALESCE(m.community_rating,0),
		       m.poster_path, m.backdrop_path, m.thumb_path, m.created_at,
		       u.position_ticks, u.played, u.play_count, u.is_favorite, COALESCE(u.last_played_at,'')
		FROM user_item_data u
		JOIN media_items m ON m.id = u.item_id
		WHERE %s
		ORDER BY u.updated_at DESC
		LIMIT ?
	`, where), args...)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer rows.Close()
	items, _ := s.scanItemRows(r.Context(), rows, false)
	writeJSON(w, http.StatusOK, QueryResult{Items: items, TotalRecordCount: len(items)})
}

// handleLatestItems MUST return a flat JSON array (FR-24).
func (s *Server) handleLatestItems(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	sess := sessionFromReq(r)
	limit := parseIntDefault(r.URL.Query().Get("Limit"), 16)
	parentID := strings.TrimSpace(r.URL.Query().Get("ParentId"))

	where := "m.missing = 0 AND m.type IN ('Movie','Series','Video')"
	args := []any{sess.User.ID}
	if libCond, libArgs := userLibraryFilterSQL(sess.User, "m.library_id"); libCond != "" {
		where += " AND " + libCond
		args = append(args, libArgs...)
	}
	if parentID != "" {
		where += " AND m.library_id = ?"
		args = append(args, parentID)
	}
	args = append(args, limit)

	rows, err := s.db.QueryContext(r.Context(), fmt.Sprintf(`
		SELECT m.id, m.library_id, COALESCE(m.parent_id,''), COALESCE(m.series_id,''), COALESCE(m.season_id,''),
		       m.type, m.title, m.original_title, m.sort_title, m.overview, COALESCE(m.year,0), COALESCE(m.premiere_date,''),
		       COALESCE(m.season_number,0), COALESCE(m.episode_number,0), m.runtime_ticks, m.tmdb_id, m.imdb_id,
		       m.genres_json, m.studios_json, m.tags_json, m.official_rating, COALESCE(m.community_rating,0),
		       m.poster_path, m.backdrop_path, m.thumb_path, m.created_at,
		       COALESCE(u.position_ticks,0), COALESCE(u.played,0), COALESCE(u.play_count,0), COALESCE(u.is_favorite,0), COALESCE(u.last_played_at,'')
		FROM media_items m
		LEFT JOIN user_item_data u ON u.item_id = m.id AND u.user_id = ?
		WHERE %s
		ORDER BY m.created_at DESC
		LIMIT ?
	`, where), args...)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer rows.Close()
	items, _ := s.scanItemRows(r.Context(), rows, false)
	writeJSON(w, http.StatusOK, items)
}

func (s *Server) handleNextUp(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	sess := sessionFromReq(r)
	seriesID := strings.TrimSpace(r.URL.Query().Get("SeriesId"))
	limit := parseIntDefault(r.URL.Query().Get("Limit"), 20)

	where := "m.type = 'Episode' AND m.missing = 0 AND COALESCE(u.played, 0) = 0"
	args := []any{sess.User.ID}
	if libCond, libArgs := userLibraryFilterSQL(sess.User, "m.library_id"); libCond != "" {
		where += " AND " + libCond
		args = append(args, libArgs...)
	}
	if seriesID != "" {
		where += " AND m.series_id = ?"
		args = append(args, seriesID)
	}
	args = append(args, limit)

	rows, err := s.db.QueryContext(r.Context(), fmt.Sprintf(`
		SELECT m.id, m.library_id, COALESCE(m.parent_id,''), COALESCE(m.series_id,''), COALESCE(m.season_id,''),
		       m.type, m.title, m.original_title, m.sort_title, m.overview, COALESCE(m.year,0), COALESCE(m.premiere_date,''),
		       COALESCE(m.season_number,0), COALESCE(m.episode_number,0), m.runtime_ticks, m.tmdb_id, m.imdb_id,
		       m.genres_json, m.studios_json, m.tags_json, m.official_rating, COALESCE(m.community_rating,0),
		       m.poster_path, m.backdrop_path, m.thumb_path, m.created_at,
		       COALESCE(u.position_ticks,0), COALESCE(u.played,0), COALESCE(u.play_count,0), COALESCE(u.is_favorite,0), COALESCE(u.last_played_at,'')
		FROM media_items m
		LEFT JOIN user_item_data u ON u.item_id = m.id AND u.user_id = ?
		WHERE %s
		ORDER BY COALESCE(m.season_number,0) ASC, COALESCE(m.episode_number,0) ASC
		LIMIT ?
	`, where), args...)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer rows.Close()
	items, _ := s.scanItemRows(r.Context(), rows, false)
	writeJSON(w, http.StatusOK, QueryResult{Items: items, TotalRecordCount: len(items)})
}

func (s *Server) handlePersons(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	c := s.cfg.Get()
	search := strings.TrimSpace(r.URL.Query().Get("SearchTerm"))
	limit := parseIntDefault(r.URL.Query().Get("Limit"), 50)
	query := `SELECT id, name, role_type FROM persons`
	var args []any
	if search != "" {
		query += ` WHERE name LIKE ?`
		args = append(args, "%"+search+"%")
	}
	query += ` ORDER BY name ASC LIMIT ?`
	args = append(args, limit)

	rows, err := s.db.QueryContext(r.Context(), query, args...)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer rows.Close()

	items := make([]BaseItemDto, 0)
	for rows.Next() {
		var id, name, roleType string
		if err := rows.Scan(&id, &name, &roleType); err == nil {
			items = append(items, BaseItemDto{
				Name:              name,
				ServerId:          c.ServerID,
				Id:                id,
				PlayAccess:        "Full",
				IsFolder:          false,
				Type:              "Person",
				LocationType:      "FileSystem",
				ImageTags:         map[string]string{},
				BackdropImageTags: []string{},
			})
		}
	}
	writeJSON(w, http.StatusOK, QueryResult{Items: items, TotalRecordCount: len(items)})
}

func (s *Server) handleSearchHints(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	sess := sessionFromReq(r)
	term := strings.TrimSpace(r.URL.Query().Get("SearchTerm"))
	limit := parseIntDefault(r.URL.Query().Get("Limit"), 25)
	where := "missing = 0 AND type IN ('Movie','Series','Episode','Video') AND (title LIKE ? OR original_title LIKE ?)"
	args := []any{"%" + term + "%", "%" + term + "%"}
	if sess != nil {
		if libCond, libArgs := userLibraryFilterSQL(sess.User, "library_id"); libCond != "" {
			where += " AND " + libCond
			args = append(args, libArgs...)
		}
	}
	args = append(args, limit)
	rows, err := s.db.QueryContext(r.Context(), fmt.Sprintf(`
		SELECT id, title, COALESCE(year,0), type, runtime_ticks, COALESCE(series_id,''), poster_path
		FROM media_items
		WHERE %s
		ORDER BY sort_title ASC
		LIMIT ?
	`, where), args...)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer rows.Close()

	hints := make([]SearchHint, 0)
	for rows.Next() {
		var id, title, typ, seriesID, poster string
		var year int
		var ticks int64
		if err := rows.Scan(&id, &title, &year, &typ, &ticks, &seriesID, &poster); err == nil {
			tag := ""
			if poster != "" {
				tag = "primary"
			}
			hints = append(hints, SearchHint{
				ItemId:          id,
				Id:              id,
				Name:            title,
				MatchedTerm:     term,
				ProductionYear:  year,
				Type:            typ,
				MediaType:       "Video",
				RunTimeTicks:    ticks,
				PrimaryImageTag: tag,
				SeriesId:        seriesID,
			})
		}
	}
	writeJSON(w, http.StatusOK, SearchHintResult{SearchHints: hints, TotalRecordCount: len(hints)})
}

func (s *Server) handleItemsFilters(w http.ResponseWriter, _ *http.Request, _ map[string]string) {
	writeJSON(w, http.StatusOK, map[string]any{
		"Genres":          []string{},
		"Tags":            []string{},
		"OfficialRatings": []string{},
		"Years":           []int{},
	})
}

func (s *Server) handleItemsFilters2(w http.ResponseWriter, _ *http.Request, _ map[string]string) {
	writeJSON(w, http.StatusOK, map[string]any{
		"Genres":          []NameIdPair{},
		"OfficialRatings": []NameIdPair{},
		"Years":           []NameIdPair{},
		"Tags":            []NameIdPair{},
	})
}

func (s *Server) handleSimilarItems(w http.ResponseWriter, _ *http.Request, _ map[string]string) {
	writeJSON(w, http.StatusOK, QueryResult{Items: []BaseItemDto{}, TotalRecordCount: 0})
}

// handleItemImage serves poster/backdrop/thumb images with bounded proportional scaling (FR-18).
func (s *Server) handleItemImage(w http.ResponseWriter, r *http.Request, params map[string]string) {
	itemID := params["itemId"]
	imgType := strings.ToLower(params["imageType"])

	var poster, backdrop, thumb, seriesID string
	var filePath string
	err := s.db.QueryRowContext(r.Context(), `SELECT poster_path, backdrop_path, thumb_path, COALESCE(series_id,'') FROM media_items WHERE id = ?`, itemID).
		Scan(&poster, &backdrop, &thumb, &seriesID)
	if err != nil {
		var libCover string
		if libErr := s.db.QueryRowContext(r.Context(), `SELECT COALESCE(cover_path,'') FROM libraries WHERE id = ?`, itemID).Scan(&libCover); libErr == nil && libCover != "" {
			switch imgType {
			case "primary", "thumb", "backdrop":
				filePath = libCover
			}
		}
		if filePath == "" {
			if def, ok := s.matchSmartCollection(itemID); ok {
				filePath = s.firstSmartBoxSetPosterPath(r.Context(), def)
			}
		}
		if filePath == "" && s.livetv != nil {
			if ch, chErr := s.livetv.GetChannel(r.Context(), itemID); chErr == nil && isSafePublicImageRedirect(ch.LogoURL) {
				http.Redirect(w, r, strings.TrimSpace(ch.LogoURL), http.StatusFound)
				return
			}
		}
		if filePath == "" {
			http.NotFound(w, r)
			return
		}
	} else {
		switch imgType {
		case "primary":
			filePath = poster
			if filePath == "" {
				filePath = thumb
			}
		case "backdrop":
			filePath = backdrop
		case "thumb":
			filePath = thumb
			if filePath == "" {
				filePath = poster
			}
		}
	}
	// Fallback to parent series poster/backdrop for seasons/episodes if missing.
	if filePath == "" && seriesID != "" {
		var sp, sb string
		if err := s.db.QueryRowContext(r.Context(), `SELECT poster_path, backdrop_path FROM media_items WHERE id = ?`, seriesID).Scan(&sp, &sb); err == nil {
			if imgType == "backdrop" {
				filePath = sb
			} else {
				filePath = sp
			}
		}
	}
	if filePath == "" {
		http.NotFound(w, r)
		return
	}

	maxW := parseIntDefault(r.URL.Query().Get("maxWidth"), 0)
	maxH := parseIntDefault(r.URL.Query().Get("maxHeight"), 0)
	// Bound max dimensions to prevent memory exhaustion (FR-18 / D17).
	if maxW > 4096 {
		maxW = 4096
	}
	if maxH > 4096 {
		maxH = 4096
	}

	if maxW <= 0 && maxH <= 0 {
		http.ServeFile(w, r, filePath)
		return
	}

	select {
	case s.imgSem <- struct{}{}:
		defer func() { <-s.imgSem }()
	case <-r.Context().Done():
		return
	}

	f, err := os.Open(filePath)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()

	src, _, err := image.Decode(f)
	if err != nil {
		http.ServeFile(w, r, filePath)
		return
	}
	b := src.Bounds()
	origW, origH := b.Dx(), b.Dy()
	if origW <= 0 || origH <= 0 {
		http.NotFound(w, r)
		return
	}
	targetW, targetH := fitDimensions(origW, origH, maxW, maxH)
	if targetW == origW && targetH == origH {
		http.ServeFile(w, r, filePath)
		return
	}

	dst := image.NewRGBA(image.Rect(0, 0, targetW, targetH))
	draw.BiLinear.Scale(dst, dst.Bounds(), src, b, draw.Over, nil)

	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	_ = jpeg.Encode(w, dst, &jpeg.Options{Quality: 85})
}

func fitDimensions(w, h, maxW, maxH int) (int, int) {
	if (maxW <= 0 || w <= maxW) && (maxH <= 0 || h <= maxH) {
		return w, h
	}
	scaleW := 1.0
	scaleH := 1.0
	if maxW > 0 && w > maxW {
		scaleW = float64(maxW) / float64(w)
	}
	if maxH > 0 && h > maxH {
		scaleH = float64(maxH) / float64(h)
	}
	scale := scaleW
	if scaleH < scale {
		scale = scaleH
	}
	nw := int(float64(w) * scale)
	nh := int(float64(h) * scale)
	if nw < 1 {
		nw = 1
	}
	if nh < 1 {
		nh = 1
	}
	return nw, nh
}

func (s *Server) scanItemRows(ctx context.Context, rows *sql.Rows, includeDetails bool) ([]BaseItemDto, error) {
	c := s.cfg.Get()
	canDelete := false
	canDownload := true
	canPlay := true
	if sess, _ := ctx.Value(sessionContextKey).(*auth.AuthSession); sess != nil {
		canDelete = sess.User.AllowsDelete()
		canDownload = sess.User.AllowsDownload()
		canPlay = sess.User.AllowsPlay()
	}
	playAccess := "Full"
	if !canPlay {
		playAccess = "None"
	}
	items := make([]BaseItemDto, 0)
	for rows.Next() {
		var (
			id, libID, parentID, seriesID, seasonID           string
			typ, title, origTitle, sortTitle, overview        string
			year, seaNum, epNum                               int
			premiere, tmdbID, imdbID                          string
			genresJSON, studiosJSON, tagsJSON, officialRating string
			rating                                            float64
			poster, backdrop, thumb, createdAt                string
			runtimeTicks, posTicks                            int64
			played, playCount, isFav                          int
			lastPlayed                                        string
		)
		if err := rows.Scan(
			&id, &libID, &parentID, &seriesID, &seasonID,
			&typ, &title, &origTitle, &sortTitle, &overview, &year, &premiere,
			&seaNum, &epNum, &runtimeTicks, &tmdbID, &imdbID,
			&genresJSON, &studiosJSON, &tagsJSON, &officialRating, &rating,
			&poster, &backdrop, &thumb, &createdAt,
			&posTicks, &played, &playCount, &isFav, &lastPlayed,
		); err != nil {
			return nil, err
		}

		var genres, studios, tags []string
		_ = json.Unmarshal([]byte(genresJSON), &genres)
		_ = json.Unmarshal([]byte(studiosJSON), &studios)
		_ = json.Unmarshal([]byte(tagsJSON), &tags)

		genrePairs := make([]NameIdPair, 0, len(genres))
		for _, g := range genres {
			genrePairs = append(genrePairs, NameIdPair{Name: g, Id: crypto.StableGUID("genre", g)})
		}
		studioPairs := make([]NameIdPair, 0, len(studios))
		for _, st := range studios {
			studioPairs = append(studioPairs, NameIdPair{Name: st, Id: crypto.StableGUID("studio", st)})
		}

		imageTags := map[string]string{}
		if poster != "" {
			imageTags["Primary"] = crypto.StableGUID("img", filepath.Base(poster))
		}
		if thumb != "" {
			imageTags["Thumb"] = crypto.StableGUID("img", filepath.Base(thumb))
		}
		backdropTags := []string{}
		if backdrop != "" {
			backdropTags = append(backdropTags, crypto.StableGUID("img", filepath.Base(backdrop)))
		}

		isFolder := typ == "Series" || typ == "Season"
		mediaType := ""
		if !isFolder {
			mediaType = "Video"
		}

		var idxPtr, parentIdxPtr *int
		if epNum > 0 {
			v := epNum
			idxPtr = &v
		} else if typ == "Season" && seaNum > 0 {
			v := seaNum
			idxPtr = &v
		}
		if typ == "Episode" && seaNum > 0 {
			v := seaNum
			parentIdxPtr = &v
		}

		providerIDs := map[string]string{}
		if tmdbID != "" {
			providerIDs["Tmdb"] = tmdbID
		}
		if imdbID != "" {
			providerIDs["Imdb"] = imdbID
		}

		var pct float64
		if runtimeTicks > 0 && posTicks > 0 {
			pct = float64(posTicks) / float64(runtimeTicks) * 100
		}

		dto := BaseItemDto{
			Name:              title,
			OriginalTitle:     origTitle,
			SortName:          sortTitle,
			ServerId:          c.ServerID,
			Id:                id,
			DateCreated:       createdAt,
			CanDelete:         canDelete,
			CanDownload:       !isFolder && canDownload,
			PremiereDate:      premiere,
			Overview:          overview,
			ProductionYear:    year,
			OfficialRating:    officialRating,
			CommunityRating:   rating,
			RunTimeTicks:      runtimeTicks,
			PlayAccess:        playAccess,
			IsFolder:          isFolder,
			Type:              typ,
			ParentId:          parentID,
			SeriesId:          seriesID,
			SeasonId:          seasonID,
			IndexNumber:       idxPtr,
			ParentIndexNumber: parentIdxPtr,
			MediaType:         mediaType,
			LocationType:      "FileSystem",
			ImageTags:         imageTags,
			BackdropImageTags: backdropTags,
			ProviderIds:       providerIDs,
			Genres:            genres,
			GenreItems:        genrePairs,
			Studios:           studioPairs,
			Tags:              tags,
			UserData: &UserItemDataDto{
				PlaybackPositionTicks: posTicks,
				PlayCount:             playCount,
				IsFavorite:            isFav != 0,
				Played:                played != 0,
				Key:                   id,
				LastPlayedDate:        lastPlayed,
				PlayedPercentage:      pct,
			},
		}

		if includeDetails {
			dto.People = s.loadItemPeople(ctx, id)
			if !isFolder {
				sources := s.loadMediaSources(ctx, id, "")
				dto.MediaSources = sources
				if len(sources) > 0 {
					dto.Container = sources[0].Container
					for _, ms := range sources[0].MediaStreams {
						if ms.Type == "Subtitle" {
							dto.HasSubtitles = true
							break
						}
					}
				}
			}
		}

		items = append(items, dto)
	}
	return items, rows.Err()
}

func (s *Server) loadItemPeople(ctx context.Context, itemID string) []PersonInfo {
	rows, err := s.db.QueryContext(ctx, `
		SELECT p.id, p.name, ip.role, ip.character_name
		FROM item_persons ip
		JOIN persons p ON p.id = ip.person_id
		WHERE ip.item_id = ?
		ORDER BY ip.sort_order ASC
	`, itemID)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []PersonInfo
	for rows.Next() {
		var p PersonInfo
		var charName string
		if err := rows.Scan(&p.Id, &p.Name, &p.Type, &charName); err == nil {
			p.Role = charName
			out = append(out, p)
		}
	}
	return out
}

func splitMultiParam(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	// FR-13: comma or pipe separated
	raw = strings.ReplaceAll(raw, "|", ",")
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		t := strings.TrimSpace(p)
		if t != "" {
			out = append(out, t)
		}
	}
	return out
}

func parseIntDefault(s string, def int) int {
	v, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		return def
	}
	return v
}

func isSafePublicImageRedirect(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return false
	}
	sc := strings.ToLower(u.Scheme)
	if (sc != "http" && sc != "https") || u.Host == "" {
		return false
	}
	h := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if h == "" || h == "localhost" || strings.HasSuffix(h, ".local") || strings.HasSuffix(h, ".internal") ||
		h == "169.254.169.254" || h == "metadata.google.internal" || h == "metadata.goog" {
		return false
	}
	if ip := net.ParseIP(h); ip != nil {
		if v4 := ip.To4(); v4 != nil {
			ip = v4
		}
		if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
			return false
		}
		if len(ip) == 4 && ip[0] == 100 && ip[1] >= 64 && ip[1] <= 127 {
			return false
		}
	}
	return true
}
