package jellyfin

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"yijie/internal/auth"
	"yijie/internal/crypto"
)

type smartCollectionKind string

const (
	smartCollFavorites       smartCollectionKind = "favorites"
	smartCollSubscribedReady smartCollectionKind = "subscribed_ready"
	smartCollTopRated        smartCollectionKind = "top_rated"
	smartCollRecentlyAdded   smartCollectionKind = "recently_added"
)

type smartCollectionDef struct {
	id       string
	kind     smartCollectionKind
	name     string
	sortName string
	overview string
}

func (s *Server) boxsetsViewID() string {
	return crypto.StableGUID("boxsets", s.cfg.Get().ServerID)
}

func (s *Server) smartCollectionDefs() []smartCollectionDef {
	serverID := s.cfg.Get().ServerID
	return []smartCollectionDef{
		{
			id:       crypto.StableGUID("boxset", serverID+":favorites"),
			kind:     smartCollFavorites,
			name:     "我的收藏",
			sortName: "01_favorites",
			overview: "来自统一媒体图谱与个人收藏的影片与剧集",
		},
		{
			id:       crypto.StableGUID("boxset", serverID+":subscribed_ready"),
			kind:     smartCollSubscribedReady,
			name:     "追更与想看已就绪",
			sortName: "02_subscribed_ready",
			overview: "已入库且可直接播放的想看与追更作品",
		},
		{
			id:       crypto.StableGUID("boxset", serverID+":top_rated"),
			kind:     smartCollTopRated,
			name:     "高分精选",
			sortName: "03_top_rated",
			overview: "按评分排序的库内高分作品",
		},
		{
			id:       crypto.StableGUID("boxset", serverID+":recently_added"),
			kind:     smartCollRecentlyAdded,
			name:     "最近入库",
			sortName: "04_recently_added",
			overview: "最新挂载或扫描入库的影片与剧集",
		},
	}
}

func (s *Server) matchSmartCollection(id string) (smartCollectionDef, bool) {
	id = strings.TrimSpace(id)
	if id == "" {
		return smartCollectionDef{}, false
	}
	for _, def := range s.smartCollectionDefs() {
		if def.id == id {
			return def, true
		}
	}
	return smartCollectionDef{}, false
}

func (s *Server) hasPlayableItemsForUser(ctx context.Context, sess *auth.AuthSession) bool {
	where := []string{"m.missing = 0", "m.type IN ('Movie','Series','Video')"}
	var args []any
	if sess != nil {
		if libCond, libArgs := userLibraryFilterSQL(sess.User, "m.library_id"); libCond != "" {
			where = append(where, libCond)
			args = append(args, libArgs...)
		}
	}
	var exists int
	err := s.db.QueryRowContext(ctx, `SELECT 1 FROM media_items m WHERE `+strings.Join(where, " AND ")+` LIMIT 1`, args...).Scan(&exists)
	return err == nil && exists == 1
}

func (s *Server) boxsetsViewDTO() BaseItemDto {
	return BaseItemDto{
		Name:              "精选片单",
		SortName:          "精选片单",
		ServerId:          s.cfg.Get().ServerID,
		Id:                s.boxsetsViewID(),
		PlayAccess:        "Full",
		IsFolder:          true,
		Type:              "CollectionFolder",
		CollectionType:    "boxsets",
		LocationType:      "Virtual",
		ImageTags:         map[string]string{},
		BackdropImageTags: []string{},
	}
}

func (s *Server) querySmartCollectionItems(ctx context.Context, sess *auth.AuthSession, kind smartCollectionKind, limit, offset int) ([]BaseItemDto, int, error) {
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	userID := ""
	if sess != nil {
		userID = sess.User.ID
	}

	where := []string{"m.missing = 0"}
	var whereArgs []any
	if sess != nil {
		if libCond, libArgs := userLibraryFilterSQL(sess.User, "m.library_id"); libCond != "" {
			where = append(where, libCond)
			whereArgs = append(whereArgs, libArgs...)
		}
	}

	var orderSQL string
	switch kind {
	case smartCollFavorites:
		where = append(where, "m.type IN ('Movie','Series','Episode','Video')")
		where = append(where, `(
			(m.work_id != '' AND EXISTS (
				SELECT 1 FROM user_work_state uws
				WHERE uws.user_id = ? AND uws.work_id = m.work_id AND uws.is_favorite = 1
			))
			OR EXISTS (
				SELECT 1 FROM user_item_data uid
				WHERE uid.user_id = ? AND uid.item_id = m.id AND uid.is_favorite = 1
			)
		)`)
		whereArgs = append(whereArgs, userID, userID)
		orderSQL = "COALESCE(u.updated_at, m.created_at) DESC, m.sort_title ASC, m.id ASC"

	case smartCollSubscribedReady:
		where = append(where, "m.type IN ('Movie','Series','Video')")
		where = append(where, "m.work_id != ''")
		where = append(where, `EXISTS (
			SELECT 1 FROM work_intents wi
			WHERE wi.user_id = ? AND wi.work_id = m.work_id
			  AND wi.state IN ('fulfilled', 'acquiring', 'wanted', 'awaiting_confirm')
		)`)
		where = append(where, `(
			EXISTS (
				SELECT 1 FROM media_sources ms
				WHERE (ms.item_id = m.id OR ms.work_id = m.work_id)
				  AND ms.missing = 0 AND ms.health_state != 'unavailable'
			)
			OR EXISTS (
				SELECT 1 FROM media_items ep
				JOIN media_sources ms ON ms.item_id = ep.id
				WHERE ep.series_id = m.id AND ep.missing = 0
				  AND ms.missing = 0 AND ms.health_state != 'unavailable'
			)
		)`)
		whereArgs = append(whereArgs, userID)
		orderSQL = "m.updated_at DESC, m.sort_title ASC, m.id ASC"

	case smartCollTopRated:
		where = append(where, "m.type IN ('Movie','Series','Video')")
		where = append(where, "COALESCE(m.community_rating, 0) > 0")
		orderSQL = "COALESCE(m.community_rating, 0) DESC, COALESCE(m.year, 0) DESC, m.sort_title ASC, m.id ASC"

	case smartCollRecentlyAdded:
		where = append(where, "m.type IN ('Movie','Series','Video')")
		orderSQL = "m.created_at DESC, m.id ASC"

	default:
		return []BaseItemDto{}, 0, nil
	}

	whereSQL := strings.Join(where, " AND ")

	var total int
	if err := s.db.QueryRowContext(ctx, fmt.Sprintf(`SELECT COUNT(1) FROM media_items m WHERE %s`, whereSQL), whereArgs...).Scan(&total); err != nil {
		return nil, 0, err
	}
	if total == 0 {
		return []BaseItemDto{}, 0, nil
	}

	query := fmt.Sprintf(`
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
	fullArgs := append([]any{userID}, whereArgs...)
	fullArgs = append(fullArgs, limit, offset)

	rows, err := s.db.QueryContext(ctx, query, fullArgs...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	items, err := s.scanItemRows(ctx, rows, false)
	if err != nil {
		return nil, 0, err
	}
	return items, total, nil
}

func (s *Server) buildSmartBoxSetDTO(ctx context.Context, sess *auth.AuthSession, def smartCollectionDef) (BaseItemDto, int, error) {
	items, total, err := s.querySmartCollectionItems(ctx, sess, def.kind, 1, 0)
	if err != nil {
		return BaseItemDto{}, 0, err
	}
	imgTags := map[string]string{}
	if len(items) > 0 && items[0].ImageTags["Primary"] != "" {
		imgTags["Primary"] = crypto.StableGUID("boxsetimg", def.id+":"+items[0].Id)[:12]
	}
	cnt := total
	return BaseItemDto{
		Name:               def.name,
		SortName:           def.sortName,
		ServerId:           s.cfg.Get().ServerID,
		Id:                 def.id,
		Etag:               def.id,
		Overview:           def.overview,
		PlayAccess:         "Full",
		IsFolder:           true,
		Type:               "BoxSet",
		ParentId:           s.boxsetsViewID(),
		LocationType:       "Virtual",
		ImageTags:          imgTags,
		BackdropImageTags:  []string{},
		ChildCount:         &cnt,
		RecursiveItemCount: &cnt,
	}, total, nil
}

func (s *Server) handleSmartBoxSetsList(w http.ResponseWriter, r *http.Request, sess *auth.AuthSession) {
	q := r.URL.Query()
	startIndex := parseIntDefault(q.Get("StartIndex"), 0)
	if startIndex < 0 {
		startIndex = 0
	}
	limit := parseIntDefault(q.Get("Limit"), 100)
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	searchTerm := strings.ToLower(strings.TrimSpace(q.Get("SearchTerm")))

	all := make([]BaseItemDto, 0, 4)
	for _, def := range s.smartCollectionDefs() {
		if searchTerm != "" && !strings.Contains(strings.ToLower(def.name), searchTerm) {
			continue
		}
		dto, total, err := s.buildSmartBoxSetDTO(r.Context(), sess, def)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if total == 0 {
			continue
		}
		all = append(all, dto)
	}

	total := len(all)
	if startIndex > total {
		startIndex = total
	}
	end := startIndex + limit
	if end > total {
		end = total
	}
	writeJSON(w, http.StatusOK, QueryResult{
		Items:            all[startIndex:end],
		TotalRecordCount: total,
		StartIndex:       startIndex,
	})
}

func (s *Server) handleSmartBoxSetChildren(w http.ResponseWriter, r *http.Request, sess *auth.AuthSession, def smartCollectionDef) {
	q := r.URL.Query()
	startIndex := parseIntDefault(q.Get("StartIndex"), 0)
	if startIndex < 0 {
		startIndex = 0
	}
	limit := parseIntDefault(q.Get("Limit"), 100)
	if limit <= 0 || limit > 500 {
		limit = 100
	}

	items, total, err := s.querySmartCollectionItems(r.Context(), sess, def.kind, limit, startIndex)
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

func (s *Server) firstSmartBoxSetPosterPath(ctx context.Context, def smartCollectionDef) string {
	var poster string
	switch def.kind {
	case smartCollTopRated:
		_ = s.db.QueryRowContext(ctx, `SELECT poster_path FROM media_items WHERE missing = 0 AND poster_path != '' AND COALESCE(community_rating,0) > 0 ORDER BY community_rating DESC LIMIT 1`).Scan(&poster)
	case smartCollRecentlyAdded:
		_ = s.db.QueryRowContext(ctx, `SELECT poster_path FROM media_items WHERE missing = 0 AND poster_path != '' ORDER BY created_at DESC LIMIT 1`).Scan(&poster)
	default:
		_ = s.db.QueryRowContext(ctx, `SELECT poster_path FROM media_items WHERE missing = 0 AND poster_path != '' ORDER BY updated_at DESC LIMIT 1`).Scan(&poster)
	}
	return poster
}
