package jellyfin

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"yijie/internal/auth"
	"yijie/internal/crypto"
	"yijie/internal/kernel"
)

type smartCollectionDef struct {
	id       string
	kind     kernel.CollectionKind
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
			kind:     kernel.CollectionFavorites,
			name:     "我的收藏",
			sortName: "01_favorites",
			overview: "来自统一媒体图谱与个人收藏的影片与剧集",
		},
		{
			id:       crypto.StableGUID("boxset", serverID+":subscribed_ready"),
			kind:     kernel.CollectionSubscribedReady,
			name:     "追更与想看已就绪",
			sortName: "02_subscribed_ready",
			overview: "已入库且可直接播放的想看与追更作品",
		},
		{
			id:       crypto.StableGUID("boxset", serverID+":top_rated"),
			kind:     kernel.CollectionTopRated,
			name:     "高分精选",
			sortName: "03_top_rated",
			overview: "按评分排序的库内高分作品",
		},
		{
			id:       crypto.StableGUID("boxset", serverID+":recently_added"),
			kind:     kernel.CollectionRecentlyAdded,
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

func allowedLibrariesForSession(sess *auth.AuthSession) []string {
	if sess == nil || sess.User.IsAdmin() || sess.User.AllowAllLibraries {
		return nil // unrestricted
	}
	if len(sess.User.AllowedLibraryIDs) == 0 {
		return []string{} // non-nil empty -> strict empty set
	}
	out := make([]string, len(sess.User.AllowedLibraryIDs))
	copy(out, sess.User.AllowedLibraryIDs)
	return out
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

func (s *Server) querySmartCollectionItems(ctx context.Context, sess *auth.AuthSession, kind kernel.CollectionKind, limit, offset int) ([]BaseItemDto, int, error) {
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

	col, err := kernel.NewSmartCollections(s.db).GetCollectionInLibraries(ctx, userID, kind, allowedLibrariesForSession(sess), 200)
	if err != nil {
		return nil, 0, err
	}
	allIDs := col.ItemIDs()
	total := len(allIDs)
	if total == 0 || offset >= total {
		return []BaseItemDto{}, total, nil
	}
	end := offset + limit
	if end > total {
		end = total
	}
	pageIDs := allIDs[offset:end]

	placeholders := make([]string, len(pageIDs))
	args := make([]any, 0, len(pageIDs)+1)
	args = append(args, userID)
	for i, id := range pageIDs {
		placeholders[i] = "?"
		args = append(args, id)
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
		WHERE m.id IN (%s)
	`, strings.Join(placeholders, ","))

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	hydrated, err := s.scanItemRows(ctx, rows, false)
	if err != nil {
		return nil, 0, err
	}
	byID := make(map[string]BaseItemDto, len(hydrated))
	for _, it := range hydrated {
		byID[it.Id] = it
	}
	ordered := make([]BaseItemDto, 0, len(pageIDs))
	for _, id := range pageIDs {
		if dto, ok := byID[id]; ok {
			ordered = append(ordered, dto)
		}
	}
	return ordered, total, nil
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
	case kernel.CollectionTopRated:
		_ = s.db.QueryRowContext(ctx, `SELECT poster_path FROM media_items WHERE missing = 0 AND poster_path != '' AND COALESCE(community_rating,0) > 0 ORDER BY community_rating DESC LIMIT 1`).Scan(&poster)
	case kernel.CollectionRecentlyAdded:
		_ = s.db.QueryRowContext(ctx, `SELECT poster_path FROM media_items WHERE missing = 0 AND poster_path != '' ORDER BY created_at DESC LIMIT 1`).Scan(&poster)
	default:
		_ = s.db.QueryRowContext(ctx, `SELECT poster_path FROM media_items WHERE missing = 0 AND poster_path != '' ORDER BY updated_at DESC LIMIT 1`).Scan(&poster)
	}
	return poster
}
