package kernel

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
)

// CollectionKind identifies a built-in dynamic SmartCollection category.
type CollectionKind string

const (
	CollectionFavorites       CollectionKind = "favorites"
	CollectionSubscribedReady CollectionKind = "subscribed_ready"
	CollectionTopRated        CollectionKind = "top_rated"
	CollectionRecentlyAdded   CollectionKind = "recently_added"
)

// CollectionItem represents one playable projected media item inside a SmartCollection.
type CollectionItem struct {
	ID              string  `json:"id"`
	WorkID          string  `json:"work_id,omitempty"`
	Title           string  `json:"title"`
	Year            int     `json:"year,omitempty"`
	Type            string  `json:"type"`
	PosterURL       string  `json:"poster_url,omitempty"`
	CommunityRating float64 `json:"community_rating,omitempty"`
}

// SmartCollection groups playable media items computed dynamically from unified kernel state.
type SmartCollection struct {
	ID        string           `json:"id"`
	Kind      CollectionKind   `json:"kind"`
	Name      string           `json:"name"`
	ItemCount int              `json:"item_count"`
	Items     []CollectionItem `json:"items"`
}

// ItemIDs returns the projected media_items IDs contained in this collection.
func (c SmartCollection) ItemIDs() []string {
	out := make([]string, 0, len(c.Items))
	for _, it := range c.Items {
		if it.ID != "" {
			out = append(out, it.ID)
		}
	}
	return out
}

// SmartCollections queries unified user_work_state, work_intents, and playable media_items/media_works
// to produce smart collections shared by Jellyfin BoxSets and Web Cinema.
type SmartCollections struct {
	db *sql.DB
}

// NewSmartCollections creates a SmartCollections service backed by SQLite.
func NewSmartCollections(db *sql.DB) *SmartCollections {
	return &SmartCollections{db: db}
}

// ListForUser builds all four standard smart collections for userID across all libraries.
func (sc *SmartCollections) ListForUser(ctx context.Context, userID string, limitPerCollection int) ([]SmartCollection, error) {
	return sc.ListForUserInLibraries(ctx, userID, nil, limitPerCollection)
}

// ListForUserInLibraries builds all four standard smart collections restricted to allowedLibraryIDs.
// A nil allowedLibraryIDs slice means unrestricted; a non-nil empty slice yields empty collections.
func (sc *SmartCollections) ListForUserInLibraries(ctx context.Context, userID string, allowedLibraryIDs []string, limitPerCollection int) ([]SmartCollection, error) {
	if limitPerCollection <= 0 {
		limitPerCollection = 24
	}
	kinds := []CollectionKind{
		CollectionFavorites,
		CollectionSubscribedReady,
		CollectionTopRated,
		CollectionRecentlyAdded,
	}
	out := make([]SmartCollection, 0, len(kinds))
	for _, k := range kinds {
		col, err := sc.GetCollectionInLibraries(ctx, userID, k, allowedLibraryIDs, limitPerCollection)
		if err != nil {
			return nil, err
		}
		out = append(out, *col)
	}
	return out, nil
}

// GetCollection computes one SmartCollection for userID across all libraries.
func (sc *SmartCollections) GetCollection(ctx context.Context, userID string, kind CollectionKind, limit int) (*SmartCollection, error) {
	return sc.GetCollectionInLibraries(ctx, userID, kind, nil, limit)
}

// GetCollectionInLibraries computes one SmartCollection restricted to allowedLibraryIDs.
// A nil allowedLibraryIDs slice means unrestricted; a non-nil empty slice yields an empty collection.
func (sc *SmartCollections) GetCollectionInLibraries(ctx context.Context, userID string, kind CollectionKind, allowedLibraryIDs []string, limit int) (*SmartCollection, error) {
	if sc == nil || sc.db == nil {
		return nil, fmt.Errorf("%w: smart collections db is nil", ErrInvalidInput)
	}
	if limit <= 0 {
		limit = 24
	}
	if limit > 200 {
		limit = 200
	}

	var name string
	switch kind {
	case CollectionFavorites:
		name = "我的收藏"
	case CollectionSubscribedReady:
		name = "追更与想看已就绪"
	case CollectionTopRated:
		name = "高分精选"
	case CollectionRecentlyAdded:
		name = "最近入库"
	default:
		return nil, fmt.Errorf("%w: unknown collection kind %q", ErrInvalidInput, kind)
	}

	if allowedLibraryIDs != nil && len(allowedLibraryIDs) == 0 {
		return &SmartCollection{
			ID:        "col_" + string(kind),
			Kind:      kind,
			Name:      name,
			ItemCount: 0,
			Items:     []CollectionItem{},
		}, nil
	}

	var items []CollectionItem
	var err error
	switch kind {
	case CollectionFavorites:
		items, err = sc.queryFavorites(ctx, userID, allowedLibraryIDs, limit)
	case CollectionSubscribedReady:
		items, err = sc.querySubscribedReady(ctx, userID, allowedLibraryIDs, limit)
	case CollectionTopRated:
		items, err = sc.queryTopRated(ctx, allowedLibraryIDs, limit)
	case CollectionRecentlyAdded:
		items, err = sc.queryRecentlyAdded(ctx, allowedLibraryIDs, limit)
	}
	if err != nil {
		return nil, err
	}
	if items == nil {
		items = []CollectionItem{}
	}
	return &SmartCollection{
		ID:        "col_" + string(kind),
		Kind:      kind,
		Name:      name,
		ItemCount: len(items),
		Items:     items,
	}, nil
}

func libraryFilterClause(alias string, allowedLibraryIDs []string) (string, []any) {
	if allowedLibraryIDs == nil {
		return "", nil
	}
	placeholders := make([]string, 0, len(allowedLibraryIDs))
	args := make([]any, 0, len(allowedLibraryIDs))
	for _, id := range allowedLibraryIDs {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		placeholders = append(placeholders, "?")
		args = append(args, id)
	}
	if len(placeholders) == 0 {
		return " AND 1=0", nil
	}
	return " AND " + alias + ".library_id IN (" + strings.Join(placeholders, ",") + ")", args
}

func (sc *SmartCollections) queryFavorites(ctx context.Context, userID string, allowedLibraryIDs []string, limit int) ([]CollectionItem, error) {
	if strings.TrimSpace(userID) == "" {
		return []CollectionItem{}, nil
	}
	libCond, libArgs := libraryFilterClause("mi", allowedLibraryIDs)
	args := []any{userID, userID}
	args = append(args, libArgs...)
	args = append(args, limit)
	rows, err := sc.db.QueryContext(ctx, `
		SELECT mi.id, COALESCE(mi.work_id, ''), mi.title, COALESCE(mi.year, 0), mi.type,
		       COALESCE(mi.poster_path, ''), COALESCE(mi.community_rating, 0), COALESCE(mw.metadata_json, '{}'),
		       COALESCE(uws.updated_at, uid.updated_at, mi.updated_at) AS fav_updated
		FROM media_items mi
		LEFT JOIN media_works mw ON mw.id = mi.work_id AND mi.work_id != ''
		LEFT JOIN user_work_state uws ON uws.user_id = ? AND uws.work_id = mi.work_id AND mi.work_id != ''
		LEFT JOIN user_item_data uid ON uid.user_id = ? AND uid.item_id = mi.id
		WHERE mi.missing = 0
		  AND mi.type IN ('Movie', 'Series', 'Episode', 'Video')
		  AND (COALESCE(uws.is_favorite, 0) = 1 OR COALESCE(uid.is_favorite, 0) = 1)`+libCond+`
		ORDER BY fav_updated DESC, mi.title ASC
		LIMIT ?
	`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanCollectionItems(rows, true)
}

func (sc *SmartCollections) querySubscribedReady(ctx context.Context, userID string, allowedLibraryIDs []string, limit int) ([]CollectionItem, error) {
	var args []any
	userFilter := ""
	if strings.TrimSpace(userID) != "" {
		userFilter = "AND wi.user_id = ?"
		args = append(args, userID)
	}
	libCond, libArgs := libraryFilterClause("mi", allowedLibraryIDs)
	args = append(args, libArgs...)
	args = append(args, limit)

	rows, err := sc.db.QueryContext(ctx, `
		SELECT mi.id, COALESCE(mi.work_id, ''), mi.title, COALESCE(mi.year, 0), mi.type,
		       COALESCE(mi.poster_path, ''), COALESCE(mi.community_rating, 0), COALESCE(mw.metadata_json, '{}'),
		       wi.updated_at AS sort_ts
		FROM work_intents wi
		JOIN media_works mw ON mw.id = wi.work_id
		JOIN media_items mi ON mi.work_id = wi.work_id AND mi.missing = 0
		WHERE (wi.state = 'fulfilled' OR wi.fulfilled_episodes > 0
		       OR EXISTS (SELECT 1 FROM media_sources ms WHERE ms.work_id = wi.work_id AND ms.missing = 0 AND ms.health_state != 'unavailable')
		       OR EXISTS (
		           SELECT 1 FROM media_works ep
		           JOIN media_sources ms ON ms.work_id = ep.id AND ms.missing = 0 AND ms.health_state != 'unavailable'
		           WHERE ep.parent_work_id = wi.work_id AND ep.kind = 'episode'
		       ))
		  `+userFilter+libCond+`
		ORDER BY sort_ts DESC, mi.title ASC
		LIMIT ?
	`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanCollectionItems(rows, true)
}

func (sc *SmartCollections) queryTopRated(ctx context.Context, allowedLibraryIDs []string, limit int) ([]CollectionItem, error) {
	libCond, libArgs := libraryFilterClause("mi", allowedLibraryIDs)
	args := append(libArgs, limit)
	rows, err := sc.db.QueryContext(ctx, `
		SELECT mi.id, COALESCE(mi.work_id, ''), mi.title, COALESCE(mi.year, 0), mi.type,
		       COALESCE(mi.poster_path, ''), COALESCE(mi.community_rating, 0), COALESCE(mw.metadata_json, '{}')
		FROM media_items mi
		LEFT JOIN media_works mw ON mw.id = mi.work_id AND mi.work_id != ''
		WHERE mi.missing = 0
		  AND mi.type IN ('Movie', 'Series')
		  AND COALESCE(mi.community_rating, 0) > 0`+libCond+`
		ORDER BY mi.community_rating DESC, mi.updated_at DESC
		LIMIT ?
	`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanCollectionItems(rows, false)
}

func (sc *SmartCollections) queryRecentlyAdded(ctx context.Context, allowedLibraryIDs []string, limit int) ([]CollectionItem, error) {
	libCond, libArgs := libraryFilterClause("mi", allowedLibraryIDs)
	args := append(libArgs, limit)
	rows, err := sc.db.QueryContext(ctx, `
		SELECT mi.id, COALESCE(mi.work_id, ''), mi.title, COALESCE(mi.year, 0), mi.type,
		       COALESCE(mi.poster_path, ''), COALESCE(mi.community_rating, 0), COALESCE(mw.metadata_json, '{}')
		FROM media_items mi
		LEFT JOIN media_works mw ON mw.id = mi.work_id AND mi.work_id != ''
		WHERE mi.missing = 0
		  AND mi.type IN ('Movie', 'Series', 'Video')`+libCond+`
		ORDER BY mi.created_at DESC, mi.id ASC
		LIMIT ?
	`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanCollectionItems(rows, false)
}

func scanCollectionItems(rows *sql.Rows, hasExtraSortCol bool) ([]CollectionItem, error) {
	seen := make(map[string]struct{})
	out := make([]CollectionItem, 0)
	for rows.Next() {
		var it CollectionItem
		var posterPath, metaJSON, sortTS string
		var err error
		if hasExtraSortCol {
			err = rows.Scan(&it.ID, &it.WorkID, &it.Title, &it.Year, &it.Type, &posterPath, &it.CommunityRating, &metaJSON, &sortTS)
		} else {
			err = rows.Scan(&it.ID, &it.WorkID, &it.Title, &it.Year, &it.Type, &posterPath, &it.CommunityRating, &metaJSON)
		}
		if err != nil {
			return nil, err
		}
		if _, dup := seen[it.ID]; dup {
			continue
		}
		seen[it.ID] = struct{}{}
		it.PosterURL = resolveCollectionPoster(it.ID, posterPath, metaJSON)
		out = append(out, it)
	}
	return out, rows.Err()
}

func resolveCollectionPoster(itemID, posterPath, metaJSON string) string {
	p := strings.TrimSpace(posterPath)
	if p != "" {
		if strings.HasPrefix(p, "http://") || strings.HasPrefix(p, "https://") ||
			strings.HasPrefix(p, "/Items/") || strings.HasPrefix(p, "/api/v1/") {
			return p
		}
		return "/Items/" + itemID + "/Images/Primary"
	}
	var meta map[string]any
	if json.Unmarshal([]byte(metaJSON), &meta) == nil {
		if u, ok := meta["poster_url"].(string); ok && strings.TrimSpace(u) != "" {
			return strings.TrimSpace(u)
		}
	}
	return ""
}
