package kernel

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

// WorkKind enumerates the canonical logical media types in the Work Graph.
type WorkKind string

const (
	WorkKindMovie   WorkKind = "movie"
	WorkKindSeries  WorkKind = "series"
	WorkKindSeason  WorkKind = "season"
	WorkKindEpisode WorkKind = "episode"
	WorkKindVideo   WorkKind = "video"
)

// EnrichmentState tracks progressive metadata enrichment for a Work.
type EnrichmentState string

const (
	EnrichmentBasic     EnrichmentState = "basic"
	EnrichmentEnriching EnrichmentState = "enriching"
	EnrichmentEnriched  EnrichmentState = "enriched"
	EnrichmentFailed    EnrichmentState = "failed"
)

// SourceKind classifies how a MediaSource is stored and delivered.
type SourceKind string

const (
	SourceKindLocal   SourceKind = "local"
	SourceKindVirtual SourceKind = "virtual"
	SourceKindLive    SourceKind = "live"
)

// HealthState tracks source availability for multi-source fallback ordering.
type HealthState string

const (
	HealthHealthy     HealthState = "healthy"
	HealthDegraded    HealthState = "degraded"
	HealthUnavailable HealthState = "unavailable"
)

// Common domain errors returned by WorkGraph and Reconciler.
var (
	ErrNotFound     = errors.New("kernel: not found")
	ErrInvalidInput = errors.New("kernel: invalid input")
)

// CanonicalKeys anchors a logical Work across external catalogs or unmatched local files.
type CanonicalKeys struct {
	TMDB     string `json:"tmdb,omitempty"`
	IMDB     string `json:"imdb,omitempty"`
	Douban   string `json:"douban,omitempty"`
	Bangumi  string `json:"bangumi,omitempty"`
	LocalKey string `json:"local_key,omitempty"`
}

func (k CanonicalKeys) normalized() CanonicalKeys {
	return CanonicalKeys{
		TMDB:     strings.TrimSpace(k.TMDB),
		IMDB:     strings.ToLower(strings.TrimSpace(k.IMDB)),
		Douban:   strings.TrimSpace(k.Douban),
		Bangumi:  strings.TrimSpace(k.Bangumi),
		LocalKey: strings.TrimSpace(k.LocalKey),
	}
}

func (k CanonicalKeys) merge(other CanonicalKeys) CanonicalKeys {
	a := k.normalized()
	b := other.normalized()
	if b.TMDB != "" {
		a.TMDB = b.TMDB
	}
	if b.IMDB != "" {
		a.IMDB = b.IMDB
	}
	if b.Douban != "" {
		a.Douban = b.Douban
	}
	if b.Bangumi != "" {
		a.Bangumi = b.Bangumi
	}
	if b.LocalKey != "" && a.LocalKey == "" {
		a.LocalKey = b.LocalKey
	}
	return a
}

// TechProfile captures normalized technical media properties of a mounted MediaSource.
type TechProfile struct {
	Container      string   `json:"container,omitempty"`
	VideoCodec     string   `json:"video_codec,omitempty"`
	AudioCodec     string   `json:"audio_codec,omitempty"`
	Width          int      `json:"width,omitempty"`
	Height         int      `json:"height,omitempty"`
	Resolution     string   `json:"resolution,omitempty"`
	HDR            string   `json:"hdr,omitempty"`
	Bitrate        int64    `json:"bitrate,omitempty"`
	SizeBytes      int64    `json:"size_bytes,omitempty"`
	RuntimeTicks   int64    `json:"runtime_ticks,omitempty"`
	SubtitleTags   []string `json:"subtitle_tags,omitempty"`
	AudioLanguages []string `json:"audio_languages,omitempty"`
}

// Work is the first-class logical media entity decoupled from physical storage.
type Work struct {
	ID              string          `json:"id"`
	Kind            WorkKind        `json:"kind"`
	ParentWorkID    string          `json:"parent_work_id,omitempty"`
	CanonicalKeys   CanonicalKeys   `json:"canonical_keys"`
	Title           string          `json:"title"`
	OriginalTitle   string          `json:"original_title,omitempty"`
	Year            int             `json:"year,omitempty"`
	SeasonNumber    int             `json:"season_number,omitempty"`
	EpisodeNumber   int             `json:"episode_number,omitempty"`
	Metadata        map[string]any  `json:"metadata,omitempty"`
	LockedFields    []string        `json:"locked_fields,omitempty"`
	EnrichmentState EnrichmentState `json:"enrichment_state"`
	Sources         []MediaSource   `json:"sources,omitempty"`
	CreatedAt       string          `json:"created_at"`
	UpdatedAt       string          `json:"updated_at"`
}

// MediaSource represents one concrete local, virtual cloud, or live stream asset mounted under a Work.
type MediaSource struct {
	ID          string      `json:"id"`
	WorkID      string      `json:"work_id"`
	ItemID      string      `json:"item_id,omitempty"`
	LibraryID   string      `json:"library_id,omitempty"`
	ProviderID  string      `json:"provider_id"`
	SourceKind  SourceKind  `json:"source_kind"`
	RemoteRef   string      `json:"remote_ref"`
	RootPath    string      `json:"root_path,omitempty"`
	FilePath    string      `json:"file_path"`
	LegacyKind  string      `json:"legacy_kind"`
	StrmTarget  string      `json:"strm_target,omitempty"`
	TechProfile TechProfile `json:"tech_profile"`
	Priority    int         `json:"priority"`
	HealthState HealthState `json:"health_state"`
	Missing     bool        `json:"missing"`
	CreatedAt   string      `json:"created_at"`
	UpdatedAt   string      `json:"updated_at"`
}

// UserWorkState stores per-user watch progress and favorites strictly against a Work ID.
type UserWorkState struct {
	UserID        string `json:"user_id"`
	WorkID        string `json:"work_id"`
	PositionTicks int64  `json:"position_ticks"`
	Played        bool   `json:"played"`
	PlayCount     int    `json:"play_count"`
	IsFavorite    bool   `json:"is_favorite"`
	LastPlayedAt  string `json:"last_played_at,omitempty"`
	UpdatedAt     string `json:"updated_at"`
}

// UpsertWorkInput specifies fields to create or merge a canonical Work.
type UpsertWorkInput struct {
	ID              string
	Kind            WorkKind
	ParentWorkID    string
	CanonicalKeys   CanonicalKeys
	Title           string
	OriginalTitle   string
	Year            int
	SeasonNumber    int
	EpisodeNumber   int
	Metadata        map[string]any
	LockedFields    []string
	EnrichmentState EnrichmentState
}

// MountSourceInput specifies a source to mount onto an existing Work.
// Higher Priority values are preferred during source selection (default 100 when omitted/0).
type MountSourceInput struct {
	ID              string
	WorkID          string
	PreferredItemID string // reuse an existing scanned media_items row instead of creating a bare stub
	SuppressEvent   bool   // caller emits its own enriched TopicSourceMounted event
	LibraryID       string
	ProviderID      string
	SourceKind      SourceKind
	RemoteRef       string
	RootPath        string
	FilePath        string
	StrmTarget      string
	TechProfile     TechProfile
	Priority        int
	HealthState     HealthState
}

// ListWorksFilter constrains WorkGraph.ListWorks queries.
type ListWorksFilter struct {
	Kind         WorkKind
	ParentWorkID string
	Query        string
	PlayableOnly bool
	Limit        int
	Offset       int
}

// WorkGraph manages canonical Works, multi-source mounting/projection, and decoupled user state.
type WorkGraph struct {
	db    *sql.DB
	bus   *EventBus
	nowFn func() time.Time
}

// NewWorkGraph creates a WorkGraph backed by SQLite and an optional EventBus.
func NewWorkGraph(db *sql.DB, bus *EventBus) *WorkGraph {
	return &WorkGraph{
		db:    db,
		bus:   bus,
		nowFn: func() time.Time { return time.Now().UTC() },
	}
}

func (g *WorkGraph) nowRFC3339() string {
	return g.nowFn().UTC().Format(time.RFC3339Nano)
}

func validWorkKind(k WorkKind) bool {
	switch k {
	case WorkKindMovie, WorkKindSeries, WorkKindSeason, WorkKindEpisode, WorkKindVideo:
		return true
	default:
		return false
	}
}

func validSourceKind(k SourceKind) bool {
	switch k {
	case SourceKindLocal, SourceKindVirtual, SourceKindLive:
		return true
	default:
		return false
	}
}

func validHealthState(h HealthState) bool {
	switch h {
	case HealthHealthy, HealthDegraded, HealthUnavailable:
		return true
	default:
		return false
	}
}

// UpsertWork creates a new canonical Work or merges into an existing Work matching any
// canonical external key (tmdb, imdb, douban, bangumi), local_key fallback, or explicit ID.
func (g *WorkGraph) UpsertWork(ctx context.Context, in UpsertWorkInput) (*Work, error) {
	if !validWorkKind(in.Kind) {
		return nil, fmt.Errorf("%w: invalid work kind %q", ErrInvalidInput, in.Kind)
	}
	keys := in.CanonicalKeys.normalized()
	title := strings.TrimSpace(in.Title)
	origTitle := strings.TrimSpace(in.OriginalTitle)
	parentID := strings.TrimSpace(in.ParentWorkID)
	enrich := in.EnrichmentState
	if enrich == "" {
		enrich = EnrichmentBasic
	}

	tx, err := g.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	existing, err := g.findExistingWorkTx(ctx, tx, in.ID, in.Kind, parentID, in.SeasonNumber, in.EpisodeNumber, keys, title, origTitle, in.Year)
	if err != nil {
		return nil, err
	}

	now := g.nowRFC3339()
	var workID string
	var created bool
	var finalTitle string

	if existing == nil {
		if title == "" {
			return nil, fmt.Errorf("%w: title is required when creating a work", ErrInvalidInput)
		}
		workID = strings.TrimSpace(in.ID)
		if workID == "" {
			workID = newKernelID("wrk")
		}
		meta := make(map[string]any)
		maps.Copy(meta, in.Metadata)
		keysJSON, _ := json.Marshal(keys)
		metaJSON, _ := json.Marshal(meta)
		locked := normalizeStringSet(in.LockedFields)
		lockedJSON, _ := json.Marshal(locked)

		var parentArg any
		if parentID != "" {
			parentArg = parentID
		}

		_, err = tx.ExecContext(ctx, `
			INSERT INTO media_works(
				id, kind, parent_work_id, canonical_keys_json,
				tmdb_id, imdb_id, douban_id, bangumi_id, local_key,
				title, original_title, year, season_number, episode_number,
				metadata_json, locked_fields_json, enrichment_state, created_at, updated_at
			) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`, workID, string(in.Kind), parentArg, string(keysJSON),
			keys.TMDB, keys.IMDB, keys.Douban, keys.Bangumi, keys.LocalKey,
			title, origTitle, in.Year, in.SeasonNumber, in.EpisodeNumber,
			string(metaJSON), string(lockedJSON), string(enrich), now, now)
		if err != nil {
			return nil, fmt.Errorf("insert media_works: %w", err)
		}
		created = true
		finalTitle = title
	} else {
		workID = existing.ID
		mergedKeys := existing.CanonicalKeys.merge(keys)
		existingLocked := normalizeStringSet(existing.LockedFields)
		locked := normalizeStringSet(append(existingLocked, in.LockedFields...))
		wasLocked := func(field string) bool {
			return slices.Contains(existingLocked, strings.ToLower(field))
		}

		finalTitle = existing.Title
		if title != "" && !wasLocked("title") {
			finalTitle = title
		}
		finalOrig := existing.OriginalTitle
		if origTitle != "" && !wasLocked("original_title") {
			finalOrig = origTitle
		}
		finalYear := existing.Year
		if in.Year > 0 && !wasLocked("year") {
			finalYear = in.Year
		}
		finalParent := existing.ParentWorkID
		if parentID != "" && finalParent == "" {
			finalParent = parentID
		}
		finalEnrich := existing.EnrichmentState
		if in.EnrichmentState != "" {
			finalEnrich = in.EnrichmentState
		}

		mergedMeta := make(map[string]any, len(existing.Metadata)+len(in.Metadata))
		maps.Copy(mergedMeta, existing.Metadata)
		for k, v := range in.Metadata {
			if wasLocked(k) {
				continue
			}
			mergedMeta[k] = v
		}

		keysJSON, _ := json.Marshal(mergedKeys)
		metaJSON, _ := json.Marshal(mergedMeta)
		lockedJSON, _ := json.Marshal(locked)

		var parentArg any
		if finalParent != "" {
			parentArg = finalParent
		}

		_, err = tx.ExecContext(ctx, `
			UPDATE media_works SET
				parent_work_id = ?,
				canonical_keys_json = ?,
				tmdb_id = ?,
				imdb_id = ?,
				douban_id = ?,
				bangumi_id = ?,
				local_key = ?,
				title = ?,
				original_title = ?,
				year = ?,
				metadata_json = ?,
				locked_fields_json = ?,
				enrichment_state = ?,
				updated_at = ?
			WHERE id = ?
		`, parentArg, string(keysJSON),
			mergedKeys.TMDB, mergedKeys.IMDB, mergedKeys.Douban, mergedKeys.Bangumi, mergedKeys.LocalKey,
			finalTitle, finalOrig, finalYear, string(metaJSON), string(lockedJSON), string(finalEnrich), now, workID)
		if err != nil {
			return nil, fmt.Errorf("update media_works: %w", err)
		}
		// Keep projected media_items canonical external IDs in sync.
		_, _ = tx.ExecContext(ctx, `
			UPDATE media_items SET
				tmdb_id = CASE WHEN ? != '' THEN ? ELSE tmdb_id END,
				imdb_id = CASE WHEN ? != '' THEN ? ELSE imdb_id END,
				douban_id = CASE WHEN ? != '' THEN ? ELSE douban_id END,
				updated_at = ?
			WHERE work_id = ?
		`, mergedKeys.TMDB, mergedKeys.TMDB, mergedKeys.IMDB, mergedKeys.IMDB, mergedKeys.Douban, mergedKeys.Douban, now, workID)
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}

	if g.bus != nil {
		g.bus.Publish(TopicWorkUpserted, WorkUpsertedEvent{
			WorkID:  workID,
			Kind:    in.Kind,
			Title:   finalTitle,
			Created: created,
		})
	}
	return g.GetWork(ctx, workID)
}

// DeriveEpisodeCanonicalKeys derives a per-episode canonical key set from its parent Series.
// Series-level external IDs identify the show, not the episode, so they are intentionally not
// inherited; LocalKey is derived from (seriesKey, season, episode) to prevent multi-episode
// collapse into a single Episode Work (R-M06).
func DeriveEpisodeCanonicalKeys(series *Work, season, episode int) CanonicalKeys {
	base := ""
	if series != nil {
		base = strings.TrimSpace(series.CanonicalKeys.LocalKey)
		if base == "" {
			base = "series:" + normalizeWorkTitleMatch(series.OriginalTitle)
			if base == "series:" {
				base = "series:" + normalizeWorkTitleMatch(series.Title)
			}
			if series.Year > 0 {
				base += fmt.Sprintf(":%d", series.Year)
			}
		}
	}
	return CanonicalKeys{LocalKey: fmt.Sprintf("%s:S%02dE%02d", base, season, episode)}
}

func canonicalKeysConflict(a, b CanonicalKeys) bool {
	if a.TMDB != "" && b.TMDB != "" && a.TMDB != b.TMDB {
		return true
	}
	if a.IMDB != "" && b.IMDB != "" && a.IMDB != b.IMDB {
		return true
	}
	if a.Douban != "" && b.Douban != "" && a.Douban != b.Douban {
		return true
	}
	if a.Bangumi != "" && b.Bangumi != "" && a.Bangumi != b.Bangumi {
		return true
	}
	return false
}

func normalizeWorkTitleMatch(s string) string {
	return strings.ToLower(strings.Join(strings.Fields(strings.TrimSpace(s)), " "))
}

func (g *WorkGraph) findExistingWorkTx(ctx context.Context, tx *sql.Tx, explicitID string, kind WorkKind, parentID string, season, episode int, keys CanonicalKeys, title, origTitle string, year int) (*Work, error) {
	if id := strings.TrimSpace(explicitID); id != "" {
		w, err := scanWorkRow(tx.QueryRowContext(ctx, selectWorkBaseQuery+` WHERE id = ?`, id))
		if err == nil {
			return w, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
	}

	// An episode without an episode number is a non-season source; it must never merge into a
	// numbered episode via series-level external IDs or parent/season lookup (R-M06).
	noEpNum := kind == WorkKindEpisode && episode <= 0

	type keyLookup struct {
		col string
		val string
	}
	lookups := []keyLookup{
		{"tmdb_id", keys.TMDB},
		{"imdb_id", keys.IMDB},
		{"douban_id", keys.Douban},
		{"bangumi_id", keys.Bangumi},
	}
	if !noEpNum {
		for _, lk := range lookups {
			if lk.val == "" {
				continue
			}
			q := selectWorkBaseQuery + ` WHERE kind = ? AND ` + lk.col + ` = ? AND season_number = ? AND episode_number = ? LIMIT 1`
			w, err := scanWorkRow(tx.QueryRowContext(ctx, q, string(kind), lk.val, season, episode))
			if err == nil {
				return w, nil
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return nil, err
			}
		}
	}

	if keys.LocalKey != "" {
		// LocalKey dedup must carry season/episode numbers for season and episode works so
		// multiple episodes of the same series never collapse into one Work (R-M06).
		var q string
		var args []any
		switch kind {
		case WorkKindEpisode:
			q = selectWorkBaseQuery + ` WHERE kind = ? AND local_key = ? AND season_number = ? AND episode_number = ? LIMIT 1`
			args = []any{string(kind), keys.LocalKey, season, episode}
		case WorkKindSeason:
			q = selectWorkBaseQuery + ` WHERE kind = ? AND local_key = ? AND season_number = ? LIMIT 1`
			args = []any{string(kind), keys.LocalKey, season}
		default:
			q = selectWorkBaseQuery + ` WHERE kind = ? AND local_key = ? LIMIT 1`
			args = []any{string(kind), keys.LocalKey}
		}
		w, err := scanWorkRow(tx.QueryRowContext(ctx, q, args...))
		if err == nil {
			return w, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
	}

	if !noEpNum && parentID != "" && (kind == WorkKindSeason || kind == WorkKindEpisode) {
		w, err := scanWorkRow(tx.QueryRowContext(ctx,
			selectWorkBaseQuery+` WHERE kind = ? AND parent_work_id = ? AND season_number = ? AND episode_number = ? LIMIT 1`,
			string(kind), parentID, season, episode))
		if err == nil {
			return w, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
	}

	// Title + Year fallback for top-level works when external IDs haven't been linked yet
	// (e.g. a virtual mount synced "Dune (2021)" before an acquisition brought tmdb_id + original_title="Dune").
	if year > 0 && (kind == WorkKindMovie || kind == WorkKindSeries) {
		normTitle := normalizeWorkTitleMatch(title)
		normOrig := normalizeWorkTitleMatch(origTitle)
		if normTitle != "" || normOrig != "" {
			rows, qErr := tx.QueryContext(ctx,
				selectWorkBaseQuery+` WHERE kind = ? AND year = ? AND season_number = 0 AND episode_number = 0`,
				string(kind), year)
			if qErr != nil {
				return nil, qErr
			}
			var matched *Work
			for rows.Next() {
				cand, sErr := scanWorkRow(rows)
				if sErr != nil {
					continue
				}
				if canonicalKeysConflict(cand.CanonicalKeys, keys) {
					continue
				}
				candTitle := normalizeWorkTitleMatch(cand.Title)
				candOrig := normalizeWorkTitleMatch(cand.OriginalTitle)
				if (normTitle != "" && (normTitle == candTitle || normTitle == candOrig)) ||
					(normOrig != "" && (normOrig == candTitle || normOrig == candOrig)) {
					matched = cand
					break
				}
			}
			_ = rows.Close()
			if matched != nil {
				return matched, nil
			}
		}
	}
	return nil, nil
}

const selectWorkBaseQuery = `
SELECT id, kind, COALESCE(parent_work_id, ''), canonical_keys_json,
       tmdb_id, imdb_id, douban_id, bangumi_id, local_key,
       title, original_title, year, season_number, episode_number,
       metadata_json, locked_fields_json, enrichment_state, created_at, updated_at
FROM media_works`

func scanWorkRow(row interface{ Scan(dest ...any) error }) (*Work, error) {
	var w Work
	var kindStr, keysJSON, metaJSON, lockedJSON, enrichStr string
	var tmdb, imdb, douban, bangumi, localKey string
	if err := row.Scan(
		&w.ID, &kindStr, &w.ParentWorkID, &keysJSON,
		&tmdb, &imdb, &douban, &bangumi, &localKey,
		&w.Title, &w.OriginalTitle, &w.Year, &w.SeasonNumber, &w.EpisodeNumber,
		&metaJSON, &lockedJSON, &enrichStr, &w.CreatedAt, &w.UpdatedAt,
	); err != nil {
		return nil, err
	}
	w.Kind = WorkKind(kindStr)
	w.EnrichmentState = EnrichmentState(enrichStr)
	_ = json.Unmarshal([]byte(keysJSON), &w.CanonicalKeys)
	if tmdb != "" {
		w.CanonicalKeys.TMDB = tmdb
	}
	if imdb != "" {
		w.CanonicalKeys.IMDB = imdb
	}
	if douban != "" {
		w.CanonicalKeys.Douban = douban
	}
	if bangumi != "" {
		w.CanonicalKeys.Bangumi = bangumi
	}
	if localKey != "" {
		w.CanonicalKeys.LocalKey = localKey
	}
	w.Metadata = make(map[string]any)
	_ = json.Unmarshal([]byte(metaJSON), &w.Metadata)
	_ = json.Unmarshal([]byte(lockedJSON), &w.LockedFields)
	return &w, nil
}

// MountSource attaches or updates a MediaSource under a canonical Work.
// When LibraryID is provided, WorkGraph projects the Work onto a single media_items row
// in that library so Jellyfin/Infuse clients can discover and play mounted sources immediately.
func (g *WorkGraph) MountSource(ctx context.Context, in MountSourceInput) (*MediaSource, error) {
	if strings.TrimSpace(in.WorkID) == "" {
		return nil, fmt.Errorf("%w: work_id is required", ErrInvalidInput)
	}
	if !validSourceKind(in.SourceKind) {
		return nil, fmt.Errorf("%w: invalid source_kind %q", ErrInvalidInput, in.SourceKind)
	}
	health := in.HealthState
	if health == "" {
		health = HealthHealthy
	}
	if !validHealthState(health) {
		return nil, fmt.Errorf("%w: invalid health_state %q", ErrInvalidInput, health)
	}
	priority := in.Priority // default 100 applies only on INSERT (R-M08)

	providerID := strings.TrimSpace(in.ProviderID)
	if providerID == "" {
		switch in.SourceKind {
		case SourceKindLocal:
			providerID = "local"
		case SourceKindLive:
			providerID = "live"
		default:
			providerID = "virtual"
		}
	}
	remoteRef := strings.TrimSpace(in.RemoteRef)
	filePath := strings.TrimSpace(in.FilePath)
	if filePath == "" {
		if in.SourceKind == SourceKindLocal && remoteRef != "" {
			filePath = remoteRef
		} else if remoteRef != "" {
			filePath = fmt.Sprintf("%s://%s/%s", in.SourceKind, providerID, strings.TrimLeft(remoteRef, "/"))
		} else {
			filePath = fmt.Sprintf("%s://%s/%s", in.SourceKind, providerID, newKernelID("ref"))
		}
	}
	if remoteRef == "" {
		remoteRef = filePath
	}

	legacyKind, pluginID, pluginFileID, strmTarget := mapLegacySourceFields(in.SourceKind, providerID, remoteRef, strings.TrimSpace(in.StrmTarget))

	tx, err := g.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	work, err := scanWorkRow(tx.QueryRowContext(ctx, selectWorkBaseQuery+` WHERE id = ?`, in.WorkID))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("%w: work %s", ErrNotFound, in.WorkID)
		}
		return nil, err
	}

	now := g.nowRFC3339()
	libraryID := strings.TrimSpace(in.LibraryID)

	// Deduplicate existing mounted source by explicit ID, (work_id, provider_id, remote_ref),
	// (provider_id, remote_ref) across works, or file_path BEFORE projecting, so an existing
	// scanned media_items row is preserved instead of being replaced by a bare stub (R-M08).
	sourceID := strings.TrimSpace(in.ID)
	if sourceID == "" {
		_ = tx.QueryRowContext(ctx,
			`SELECT id FROM media_sources WHERE work_id = ? AND provider_id = ? AND remote_ref = ? LIMIT 1`,
			in.WorkID, providerID, remoteRef,
		).Scan(&sourceID)
	}
	if sourceID == "" && providerID != "" && remoteRef != "" {
		_ = tx.QueryRowContext(ctx,
			`SELECT id FROM media_sources WHERE provider_id = ? AND remote_ref = ? LIMIT 1`,
			providerID, remoteRef,
		).Scan(&sourceID)
	}
	if sourceID == "" {
		_ = tx.QueryRowContext(ctx,
			`SELECT id FROM media_sources WHERE file_path = ? LIMIT 1`,
			filePath,
		).Scan(&sourceID)
	}
	if sourceID == "" {
		sourceID = newKernelID("src")
	}

	var oldItemID, oldLibraryID, oldWorkID, oldTechJSON string
	var oldMissing, oldPriority int
	var exists int
	if scanErr := tx.QueryRowContext(ctx,
		`SELECT COALESCE(item_id, ''), COALESCE(library_id, ''), COALESCE(work_id, ''), COALESCE(missing, 0),
		        COALESCE(priority, 0), COALESCE(tech_profile_json, '{}')
		 FROM media_sources WHERE id = ?`,
		sourceID,
	).Scan(&oldItemID, &oldLibraryID, &oldWorkID, &oldMissing, &oldPriority, &oldTechJSON); scanErr == nil {
		exists = 1
	}

	// If this source is moving across works and no explicit library was provided on this call,
	// preserve projection in the source's existing library so it remains visible under the new Work.
	if libraryID == "" && oldLibraryID != "" && oldWorkID != "" && oldWorkID != in.WorkID {
		libraryID = oldLibraryID
	}

	var itemID string
	if libraryID != "" {
		preferredItemID := strings.TrimSpace(in.PreferredItemID)
		if preferredItemID == "" {
			preferredItemID = oldItemID
		}
		itemID, err = g.ensureProjectedItemTx(ctx, tx, work, libraryID, preferredItemID, in.TechProfile.RuntimeTicks, now)
		if err != nil {
			return nil, err
		}
	}

	tp := in.TechProfile
	if tp.Resolution == "" && tp.Height > 0 {
		tp.Resolution = resolutionFromHeight(tp.Height)
	}
	tpJSON, _ := json.Marshal(tp)

	var itemArg, libArg any
	if itemID != "" {
		itemArg = itemID
	}
	if libraryID != "" {
		libArg = libraryID
	}

	if exists > 0 {
		// Field-masked tech profile update: a partial mount (e.g. container+size only from
		// organize) must not zero previously probed codec/width/bitrate (R-M08).
		_, err = tx.ExecContext(ctx, `
			UPDATE media_sources SET
				item_id = COALESCE(?, item_id),
				library_id = COALESCE(?, library_id),
				work_id = ?,
				provider_id = ?,
				source_kind = ?,
				remote_ref = ?,
				root_path = ?,
				file_path = ?,
				kind = ?,
				strm_target = ?,
				plugin_id = ?,
				plugin_file_id = ?,
				container = CASE WHEN ? != '' THEN ? ELSE container END,
				video_codec = CASE WHEN ? != '' THEN ? ELSE video_codec END,
				audio_codec = CASE WHEN ? != '' THEN ? ELSE audio_codec END,
				width = CASE WHEN ? > 0 THEN ? ELSE width END,
				height = CASE WHEN ? > 0 THEN ? ELSE height END,
				bitrate = CASE WHEN ? > 0 THEN ? ELSE bitrate END,
				size_bytes = CASE WHEN ? > 0 THEN ? ELSE size_bytes END,
				runtime_ticks = CASE WHEN ? > 0 THEN ? ELSE runtime_ticks END,
				tech_profile_json = ?,
				priority = CASE WHEN ? > 0 THEN ? ELSE priority END,
				health_state = ?,
				missing = 0,
				updated_at = ?
			WHERE id = ?
		`, itemArg, libArg, in.WorkID, providerID, string(in.SourceKind), remoteRef,
			in.RootPath, filePath, legacyKind, strmTarget, pluginID, pluginFileID,
			tp.Container, tp.Container, tp.VideoCodec, tp.VideoCodec, tp.AudioCodec, tp.AudioCodec,
			tp.Width, tp.Width, tp.Height, tp.Height, tp.Bitrate, tp.Bitrate, tp.SizeBytes, tp.SizeBytes, tp.RuntimeTicks, tp.RuntimeTicks,
			mergeTechProfileJSON(oldTechJSON, tp), priority, priority, string(health), now, sourceID)
	} else {
		if priority == 0 {
			priority = 100
		}
		_, err = tx.ExecContext(ctx, `
			INSERT INTO media_sources(
				id, item_id, library_id, work_id, provider_id, source_kind, remote_ref,
				root_path, file_path, kind, strm_target, plugin_id, plugin_file_id,
				container, video_codec, audio_codec, width, height, bitrate, size_bytes,
				mtime_unix, runtime_ticks, tech_profile_json, priority, health_state,
				probe_status, probe_error, missing, created_at, updated_at
			) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?, ?, ?, ?, 'pending', '', 0, ?, ?)
		`, sourceID, itemArg, libArg, in.WorkID, providerID, string(in.SourceKind), remoteRef,
			in.RootPath, filePath, legacyKind, strmTarget, pluginID, pluginFileID,
			tp.Container, tp.VideoCodec, tp.AudioCodec, tp.Width, tp.Height, tp.Bitrate, tp.SizeBytes,
			tp.RuntimeTicks, string(tpJSON), priority, string(health), now, now)
	}
	if err != nil {
		return nil, fmt.Errorf("upsert media_sources: %w", err)
	}

	// Clean up orphaned 0-source media_items stub and unreferenced media_works when a source
	// was reassigned from an older stub item/work (e.g. filename-parsed virtual mount merged into enriched acquisition).
	if exists > 0 {
		g.cleanupOrphanedStubAfterReassignTx(ctx, tx, oldItemID, itemID, oldWorkID, in.WorkID, now)
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}

	src, err := g.GetSource(ctx, sourceID)
	if err != nil {
		return nil, err
	}
	if g.bus != nil && !in.SuppressEvent {
		isNewOrRecovered := (exists == 0) || (oldMissing != 0) || (oldWorkID != "" && oldWorkID != in.WorkID)
		g.bus.Publish(TopicSourceMounted, SourceMountedEvent{
			SourceID:      src.ID,
			WorkID:        src.WorkID,
			ProviderID:    src.ProviderID,
			SourceKind:    src.SourceKind,
			ItemID:        src.ItemID,
			LibraryID:     src.LibraryID,
			Priority:      src.Priority,
			UpdatedOnly:   !isNewOrRecovered,
			WorkKind:      work.Kind,
			Title:         work.Title,
			SeasonNumber:  work.SeasonNumber,
			EpisodeNumber: work.EpisodeNumber,
		})
	}
	return src, nil
}

func (g *WorkGraph) cleanupOrphanedStubAfterReassignTx(ctx context.Context, tx *sql.Tx, oldItemID, newItemID, oldWorkID, newWorkID, now string) {
	if oldItemID != "" && newItemID != "" && oldItemID != newItemID {
		var remSources, childItems int
		_ = tx.QueryRowContext(ctx, `SELECT COUNT(1) FROM media_sources WHERE item_id = ? AND missing = 0`, oldItemID).Scan(&remSources)
		_ = tx.QueryRowContext(ctx, `SELECT COUNT(1) FROM media_items WHERE parent_id = ? OR series_id = ? OR season_id = ?`, oldItemID, oldItemID, oldItemID).Scan(&childItems)
		if remSources == 0 && childItems == 0 {
			_, _ = tx.ExecContext(ctx, `
				INSERT INTO user_item_data(user_id, item_id, position_ticks, played, play_count, is_favorite, last_played_at, updated_at)
				SELECT user_id, ?, position_ticks, played, play_count, is_favorite, last_played_at, ?
				FROM user_item_data WHERE item_id = ?
				ON CONFLICT(user_id, item_id) DO UPDATE SET
					position_ticks = CASE WHEN user_item_data.position_ticks > 0 THEN user_item_data.position_ticks ELSE excluded.position_ticks END,
					played = CASE WHEN user_item_data.played = 1 OR excluded.played = 1 THEN 1 ELSE 0 END,
					play_count = MAX(user_item_data.play_count, excluded.play_count),
					is_favorite = CASE WHEN user_item_data.is_favorite = 1 OR excluded.is_favorite = 1 THEN 1 ELSE 0 END,
					updated_at = excluded.updated_at
			`, newItemID, now, oldItemID)
			_, _ = tx.ExecContext(ctx, `DELETE FROM media_items WHERE id = ?`, oldItemID)
		}
	}

	if oldWorkID != "" && newWorkID != "" && oldWorkID != newWorkID {
		var remSources, remItems, childWorks, remIntents int
		_ = tx.QueryRowContext(ctx, `SELECT COUNT(1) FROM media_sources WHERE work_id = ?`, oldWorkID).Scan(&remSources)
		_ = tx.QueryRowContext(ctx, `SELECT COUNT(1) FROM media_items WHERE work_id = ?`, oldWorkID).Scan(&remItems)
		_ = tx.QueryRowContext(ctx, `SELECT COUNT(1) FROM media_works WHERE parent_work_id = ?`, oldWorkID).Scan(&childWorks)
		_ = tx.QueryRowContext(ctx, `SELECT COUNT(1) FROM work_intents WHERE work_id = ?`, oldWorkID).Scan(&remIntents)
		if remSources == 0 && remItems == 0 && childWorks == 0 && remIntents == 0 {
			_, _ = tx.ExecContext(ctx, `
				INSERT INTO user_work_state(user_id, work_id, position_ticks, played, play_count, is_favorite, last_played_at, updated_at)
				SELECT user_id, ?, position_ticks, played, play_count, is_favorite, last_played_at, ?
				FROM user_work_state WHERE work_id = ?
				ON CONFLICT(user_id, work_id) DO UPDATE SET
					position_ticks = CASE WHEN user_work_state.position_ticks > 0 THEN user_work_state.position_ticks ELSE excluded.position_ticks END,
					played = CASE WHEN user_work_state.played = 1 OR excluded.played = 1 THEN 1 ELSE 0 END,
					play_count = MAX(user_work_state.play_count, excluded.play_count),
					is_favorite = CASE WHEN user_work_state.is_favorite = 1 OR excluded.is_favorite = 1 THEN 1 ELSE 0 END,
					updated_at = excluded.updated_at
			`, newWorkID, now, oldWorkID)
			_, _ = tx.ExecContext(ctx, `DELETE FROM media_works WHERE id = ?`, oldWorkID)
			_ = g.backfillUserItemDataForWorkTx(ctx, tx, newWorkID)
		}
	}
}

func mapLegacySourceFields(sk SourceKind, providerID, remoteRef, strmTarget string) (legacyKind, pluginID, pluginFileID, target string) {
	target = strmTarget
	switch sk {
	case SourceKindLocal:
		return "local", "", "", target
	case SourceKindLive:
		if target == "" && (strings.HasPrefix(remoteRef, "http://") || strings.HasPrefix(remoteRef, "https://") || strings.HasPrefix(remoteRef, "rtsp://") || strings.HasPrefix(remoteRef, "rtmp://")) {
			target = remoteRef
		}
		return "live", providerID, remoteRef, target
	default: // SourceKindVirtual
		if providerID != "" && providerID != "http" && providerID != "https" && providerID != "virtual" {
			return "virtual_strm", providerID, remoteRef, target
		}
		if strings.HasPrefix(remoteRef, "http://") || strings.HasPrefix(remoteRef, "https://") {
			if target == "" {
				target = remoteRef
			}
			return "http_strm", "", "", target
		}
		return "virtual", providerID, remoteRef, target
	}
}

// projectedHierarchyTx resolves media_items hierarchy columns for a Work under the unified
// Series->Episode two-level contract (R-M07). Legacy three-level Season intermediates remain
// supported when the parent Work itself is a Season.
func projectedHierarchyTx(ctx context.Context, tx *sql.Tx, work *Work, libraryID string) (parentItemID, seriesItemID, seasonItemID string, err error) {
	if work.ParentWorkID == "" {
		return "", "", "", nil
	}
	var parentKind string
	if err := tx.QueryRowContext(ctx, `SELECT kind FROM media_works WHERE id = ?`, work.ParentWorkID).Scan(&parentKind); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", "", "", nil
		}
		return "", "", "", err
	}
	var pid string
	var grandParent sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT id, parent_id FROM media_items WHERE work_id = ? AND library_id = ? LIMIT 1`, work.ParentWorkID, libraryID).Scan(&pid, &grandParent); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", "", "", nil
		}
		return "", "", "", err
	}
	if pid == "" {
		return "", "", "", nil
	}
	if WorkKind(parentKind) == WorkKindSeason && work.Kind == WorkKindEpisode {
		seasonItemID = pid
		if grandParent.Valid && grandParent.String != "" && grandParent.String != libraryID {
			seriesItemID = grandParent.String
		}
		return pid, seriesItemID, seasonItemID, nil
	}
	// Unified Series->Episode: the parent Series item is both parent_id and series_id.
	return pid, pid, "", nil
}

func (g *WorkGraph) ensureProjectedItemTx(ctx context.Context, tx *sql.Tx, work *Work, libraryID, preferredItemID string, runtimeTicks int64, now string) (string, error) {
	itemID := strings.TrimSpace(preferredItemID)
	if itemID == "" {
		_ = tx.QueryRowContext(ctx, `SELECT id FROM media_items WHERE work_id = ? AND library_id = ? LIMIT 1`, work.ID, libraryID).Scan(&itemID)
	}
	parentItemID, seriesItemID, seasonItemID, err := projectedHierarchyTx(ctx, tx, work, libraryID)
	if err != nil {
		return "", err
	}

	if itemID != "" {
		var prevWorkID string
		_ = tx.QueryRowContext(ctx, `SELECT COALESCE(work_id, '') FROM media_items WHERE id = ?`, itemID).Scan(&prevWorkID)

		// Preserve the scanned item (poster/NFO/hierarchy/tech params) and repair stale hierarchy
		// columns on every mount, never overwriting them with libraryID (R-M07 / R-M08).
		set := []string{
			"work_id = ?",
			"missing = 0",
			"runtime_ticks = CASE WHEN ? > 0 THEN ? ELSE runtime_ticks END",
			"tmdb_id = CASE WHEN ? != '' THEN ? ELSE tmdb_id END",
			"imdb_id = CASE WHEN ? != '' THEN ? ELSE imdb_id END",
			"douban_id = CASE WHEN ? != '' THEN ? ELSE douban_id END",
			"updated_at = ?",
		}
		args := []any{work.ID, runtimeTicks, runtimeTicks,
			work.CanonicalKeys.TMDB, work.CanonicalKeys.TMDB,
			work.CanonicalKeys.IMDB, work.CanonicalKeys.IMDB,
			work.CanonicalKeys.Douban, work.CanonicalKeys.Douban, now}
		if parentItemID != "" {
			set = append(set, "parent_id = ?")
			args = append(args, parentItemID)
		}
		if seriesItemID != "" {
			set = append(set, "series_id = ?")
			args = append(args, seriesItemID)
		}
		if seasonItemID != "" {
			set = append(set, "season_id = ?")
			args = append(args, seasonItemID)
		} else if work.Kind == WorkKindEpisode {
			set = append(set, "season_id = NULL")
		}
		args = append(args, itemID)
		if _, err = tx.ExecContext(ctx, `UPDATE media_items SET `+strings.Join(set, ", ")+` WHERE id = ?`, args...); err != nil {
			return "", err
		}
		if err = g.backfillUserItemDataTx(ctx, tx, itemID, prevWorkID, work.ID); err != nil {
			return "", err
		}
		return itemID, nil
	}

	itemType := workKindToJellyfinType(work.Kind)
	itemID = newKernelID("itm")
	var parentArg, seriesArg, seasonArg any
	if parentItemID != "" {
		parentArg = parentItemID
	}
	if seriesItemID != "" {
		seriesArg = seriesItemID
	}
	if seasonItemID != "" {
		seasonArg = seasonItemID
	}

	overview, _ := work.Metadata["overview"].(string)
	posterPath, _ := work.Metadata["poster_path"].(string)
	backdropPath, _ := work.Metadata["backdrop_path"].(string)

	var yearArg, seasonArgNum, episodeArg any
	if work.Year > 0 {
		yearArg = work.Year
	}
	if work.SeasonNumber > 0 {
		seasonArgNum = work.SeasonNumber
	}
	if work.EpisodeNumber > 0 {
		episodeArg = work.EpisodeNumber
	}

	_, err = tx.ExecContext(ctx, `
		INSERT INTO media_items(
			id, library_id, parent_id, series_id, season_id, type,
			title, original_title, sort_title, overview, year,
			season_number, episode_number, runtime_ticks,
			tmdb_id, imdb_id, douban_id, poster_path, backdrop_path,
			work_id, missing, created_at, updated_at
		) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?, ?)
	`, itemID, libraryID, parentArg, seriesArg, seasonArg, itemType,
		work.Title, work.OriginalTitle, strings.ToLower(work.Title), overview, yearArg,
		seasonArgNum, episodeArg, runtimeTicks,
		work.CanonicalKeys.TMDB, work.CanonicalKeys.IMDB, work.CanonicalKeys.Douban, posterPath, backdropPath,
		work.ID, now, now)
	if err != nil {
		return "", fmt.Errorf("project media_items: %w", err)
	}
	if err = g.backfillUserItemDataTx(ctx, tx, itemID, "", work.ID); err != nil {
		return "", err
	}
	return itemID, nil
}

// BindItemToWork binds or rebinds a media_items row to workID and synchronously
// backfills its user_item_data read-only projection from authoritative
// user_work_state in the same transaction.
func (g *WorkGraph) BindItemToWork(ctx context.Context, itemID, workID string) error {
	itemID = strings.TrimSpace(itemID)
	workID = strings.TrimSpace(workID)
	if itemID == "" || workID == "" {
		return fmt.Errorf("%w: item_id and work_id are required", ErrInvalidInput)
	}
	tx, err := g.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	var prevWorkID string
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(work_id, '') FROM media_items WHERE id = ?`, itemID).Scan(&prevWorkID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: item %s", ErrNotFound, itemID)
		}
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE media_items SET work_id = ?, updated_at = ? WHERE id = ?`, workID, g.nowRFC3339(), itemID); err != nil {
		return fmt.Errorf("bind media_items.work_id: %w", err)
	}
	if err := g.backfillUserItemDataTx(ctx, tx, itemID, prevWorkID, workID); err != nil {
		return err
	}
	return tx.Commit()
}

// backfillUserItemDataTx converges user_item_data for itemID from authoritative
// user_work_state in the same transaction that creates or (re)binds media_items.work_id.
func (g *WorkGraph) backfillUserItemDataTx(ctx context.Context, tx *sql.Tx, itemID, oldWorkID, newWorkID string) error {
	if itemID == "" || newWorkID == "" {
		return nil
	}
	if oldWorkID == "" {
		// Promote any pre-link unattached item state only when user_work_state
		// has no authoritative row yet; existing user_work_state always wins.
		if _, err := tx.ExecContext(ctx, `
			INSERT OR IGNORE INTO user_work_state(user_id, work_id, position_ticks, played, play_count, is_favorite, last_played_at, updated_at)
			SELECT user_id, ?, position_ticks, played, play_count, is_favorite, last_played_at, updated_at
			FROM user_item_data
			WHERE item_id = ?
		`, newWorkID, itemID); err != nil {
			return fmt.Errorf("promote unlinked user_item_data: %w", err)
		}
	} else if oldWorkID != newWorkID {
		// Item rebound to a different Work: clear stale projections for users
		// that have no authoritative state on the new Work.
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM user_item_data
			WHERE item_id = ?
			  AND user_id NOT IN (SELECT user_id FROM user_work_state WHERE work_id = ?)
		`, itemID, newWorkID); err != nil {
			return fmt.Errorf("clear stale user_item_data on rebind: %w", err)
		}
	}

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO user_item_data(user_id, item_id, position_ticks, played, play_count, is_favorite, last_played_at, updated_at)
		SELECT user_id, ?, position_ticks, played, play_count, is_favorite, last_played_at, updated_at
		FROM user_work_state
		WHERE work_id = ?
		ON CONFLICT(user_id, item_id) DO UPDATE SET
			position_ticks = excluded.position_ticks,
			played = excluded.played,
			play_count = excluded.play_count,
			is_favorite = excluded.is_favorite,
			last_played_at = excluded.last_played_at,
			updated_at = excluded.updated_at
	`, itemID, newWorkID); err != nil {
		return fmt.Errorf("backfill user_item_data: %w", err)
	}
	return nil
}

func (g *WorkGraph) backfillUserItemDataForWorkTx(ctx context.Context, tx *sql.Tx, workID string) error {
	if workID == "" {
		return nil
	}
	_, err := tx.ExecContext(ctx, `
		INSERT INTO user_item_data(user_id, item_id, position_ticks, played, play_count, is_favorite, last_played_at, updated_at)
		SELECT u.user_id, m.id, u.position_ticks, u.played, u.play_count, u.is_favorite, u.last_played_at, u.updated_at
		FROM user_work_state u
		JOIN media_items m ON m.work_id = u.work_id
		WHERE u.work_id = ?
		ON CONFLICT(user_id, item_id) DO UPDATE SET
			position_ticks = excluded.position_ticks,
			played = excluded.played,
			play_count = excluded.play_count,
			is_favorite = excluded.is_favorite,
			last_played_at = excluded.last_played_at,
			updated_at = excluded.updated_at
	`, workID)
	return err
}

// mergeTechProfileJSON keeps previously probed fields when a later mount supplies only a
// partial TechProfile (R-M08).
func mergeTechProfileJSON(oldJSON string, tp TechProfile) string {
	var merged TechProfile
	_ = json.Unmarshal([]byte(oldJSON), &merged)
	if tp.Container != "" {
		merged.Container = tp.Container
	}
	if tp.VideoCodec != "" {
		merged.VideoCodec = tp.VideoCodec
	}
	if tp.AudioCodec != "" {
		merged.AudioCodec = tp.AudioCodec
	}
	if tp.Width > 0 {
		merged.Width = tp.Width
	}
	if tp.Height > 0 {
		merged.Height = tp.Height
	}
	if tp.Resolution != "" {
		merged.Resolution = tp.Resolution
	}
	if tp.HDR != "" {
		merged.HDR = tp.HDR
	}
	if tp.Bitrate > 0 {
		merged.Bitrate = tp.Bitrate
	}
	if tp.SizeBytes > 0 {
		merged.SizeBytes = tp.SizeBytes
	}
	if tp.RuntimeTicks > 0 {
		merged.RuntimeTicks = tp.RuntimeTicks
	}
	if len(tp.SubtitleTags) > 0 {
		merged.SubtitleTags = tp.SubtitleTags
	}
	if len(tp.AudioLanguages) > 0 {
		merged.AudioLanguages = tp.AudioLanguages
	}
	b, _ := json.Marshal(merged)
	return string(b)
}

func workKindToJellyfinType(k WorkKind) string {
	switch k {
	case WorkKindMovie:
		return "Movie"
	case WorkKindSeries:
		return "Series"
	case WorkKindSeason:
		return "Season"
	case WorkKindEpisode:
		return "Episode"
	default:
		return "Video"
	}
}

// UnmountSource removes (hard=true) or marks missing/unavailable (hard=false) a MediaSource.
// The parent Work and all UserWorkState rows are always preserved (Axiom 1).
func (g *WorkGraph) UnmountSource(ctx context.Context, sourceID string, hard bool) error {
	tx, err := g.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	var workID, itemID sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT work_id, item_id FROM media_sources WHERE id = ?`, sourceID).Scan(&workID, &itemID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: source %s", ErrNotFound, sourceID)
		}
		return err
	}

	now := g.nowRFC3339()
	if hard {
		if _, err := tx.ExecContext(ctx, `DELETE FROM media_sources WHERE id = ?`, sourceID); err != nil {
			return err
		}
	} else {
		if _, err := tx.ExecContext(ctx, `
			UPDATE media_sources SET missing = 1, health_state = 'unavailable', updated_at = ? WHERE id = ?
		`, now, sourceID); err != nil {
			return err
		}
	}

	var remaining int
	if workID.Valid && workID.String != "" {
		_ = tx.QueryRowContext(ctx, `
			SELECT COUNT(1) FROM media_sources
			WHERE work_id = ? AND missing = 0 AND health_state != 'unavailable'
		`, workID.String).Scan(&remaining)
	}

	if itemID.Valid && itemID.String != "" {
		var itemActive int
		_ = tx.QueryRowContext(ctx, `
			SELECT COUNT(1) FROM media_sources
			WHERE item_id = ? AND missing = 0 AND health_state != 'unavailable'
		`, itemID.String).Scan(&itemActive)
		if itemActive == 0 {
			_, _ = tx.ExecContext(ctx, `UPDATE media_items SET missing = 1, updated_at = ? WHERE id = ?`, now, itemID.String)
		}
	}

	if err := tx.Commit(); err != nil {
		return err
	}

	if g.bus != nil {
		g.bus.Publish(TopicSourceRemoved, SourceRemovedEvent{
			SourceID:  sourceID,
			WorkID:    workID.String,
			Hard:      hard,
			Remaining: remaining,
		})
	}
	return nil
}

// UpdateSourceHealth updates the health state of a mounted source (e.g. degraded after upstream failure).
func (g *WorkGraph) UpdateSourceHealth(ctx context.Context, sourceID string, state HealthState) error {
	if !validHealthState(state) {
		return fmt.Errorf("%w: invalid health state %q", ErrInvalidInput, state)
	}
	res, err := g.db.ExecContext(ctx, `
		UPDATE media_sources SET health_state = ?, updated_at = ? WHERE id = ?
	`, string(state), g.nowRFC3339(), sourceID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return fmt.Errorf("%w: source %s", ErrNotFound, sourceID)
	}
	return nil
}

// GetSource loads a single MediaSource by ID.
func (g *WorkGraph) GetSource(ctx context.Context, sourceID string) (*MediaSource, error) {
	src, err := scanSourceRow(g.db.QueryRowContext(ctx, selectSourceBaseQuery+` WHERE id = ?`, sourceID))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("%w: source %s", ErrNotFound, sourceID)
		}
		return nil, err
	}
	return src, nil
}

// ListSources returns sources mounted on workID ordered by health, then descending priority, then oldest first.
func (g *WorkGraph) ListSources(ctx context.Context, workID string, includeMissing bool) ([]MediaSource, error) {
	q := selectSourceBaseQuery + ` WHERE work_id = ?`
	if !includeMissing {
		q += ` AND missing = 0`
	}
	q += ` ORDER BY missing ASC,
		CASE health_state WHEN 'healthy' THEN 0 WHEN 'degraded' THEN 1 ELSE 2 END ASC,
		priority DESC, created_at ASC`

	rows, err := g.db.QueryContext(ctx, q, workID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []MediaSource
	for rows.Next() {
		src, err := scanSourceRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *src)
	}
	return out, rows.Err()
}

// BestPlayableSource returns the highest-priority non-missing, non-unavailable source for workID.
func (g *WorkGraph) BestPlayableSource(ctx context.Context, workID string) (*MediaSource, error) {
	sources, err := g.ListSources(ctx, workID, false)
	if err != nil {
		return nil, err
	}
	for i := range sources {
		if sources[i].HealthState != HealthUnavailable {
			return &sources[i], nil
		}
	}
	return nil, ErrNotFound
}

const selectSourceBaseQuery = `
SELECT id, COALESCE(work_id, ''), COALESCE(item_id, ''), COALESCE(library_id, ''),
       provider_id, source_kind, remote_ref, root_path, file_path, kind, strm_target,
       container, video_codec, audio_codec, width, height, bitrate, size_bytes, runtime_ticks,
       tech_profile_json, priority, health_state, missing, created_at, updated_at
FROM media_sources`

func scanSourceRow(row interface{ Scan(dest ...any) error }) (*MediaSource, error) {
	var s MediaSource
	var sk, hs, tpJSON string
	var miss int
	var container, vCodec, aCodec string
	var width, height int
	var bitrate, sizeBytes, runtimeTicks int64
	if err := row.Scan(
		&s.ID, &s.WorkID, &s.ItemID, &s.LibraryID,
		&s.ProviderID, &sk, &s.RemoteRef, &s.RootPath, &s.FilePath, &s.LegacyKind, &s.StrmTarget,
		&container, &vCodec, &aCodec, &width, &height, &bitrate, &sizeBytes, &runtimeTicks,
		&tpJSON, &s.Priority, &hs, &miss, &s.CreatedAt, &s.UpdatedAt,
	); err != nil {
		return nil, err
	}
	s.SourceKind = SourceKind(sk)
	s.HealthState = HealthState(hs)
	s.Missing = miss != 0
	_ = json.Unmarshal([]byte(tpJSON), &s.TechProfile)
	if s.TechProfile.Container == "" {
		s.TechProfile.Container = container
	}
	if s.TechProfile.VideoCodec == "" {
		s.TechProfile.VideoCodec = vCodec
	}
	if s.TechProfile.AudioCodec == "" {
		s.TechProfile.AudioCodec = aCodec
	}
	if s.TechProfile.Width == 0 {
		s.TechProfile.Width = width
	}
	if s.TechProfile.Height == 0 {
		s.TechProfile.Height = height
	}
	if s.TechProfile.Bitrate == 0 {
		s.TechProfile.Bitrate = bitrate
	}
	if s.TechProfile.SizeBytes == 0 {
		s.TechProfile.SizeBytes = sizeBytes
	}
	if s.TechProfile.RuntimeTicks == 0 {
		s.TechProfile.RuntimeTicks = runtimeTicks
	}
	return &s, nil
}

// GetWork fetches a canonical Work along with its priority-ordered active MediaSources.
func (g *WorkGraph) GetWork(ctx context.Context, workID string) (*Work, error) {
	w, err := scanWorkRow(g.db.QueryRowContext(ctx, selectWorkBaseQuery+` WHERE id = ?`, workID))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("%w: work %s", ErrNotFound, workID)
		}
		return nil, err
	}
	sources, err := g.ListSources(ctx, workID, false)
	if err != nil {
		return nil, err
	}
	w.Sources = sources
	return w, nil
}

// ListWorks lists canonical Works matching the provided filter, hydrating their active sources.
func (g *WorkGraph) ListWorks(ctx context.Context, f ListWorksFilter) ([]Work, error) {
	var where []string
	var args []any

	if f.Kind != "" {
		where = append(where, "kind = ?")
		args = append(args, string(f.Kind))
	}
	if f.ParentWorkID != "" {
		where = append(where, "parent_work_id = ?")
		args = append(args, f.ParentWorkID)
	}
	if q := strings.TrimSpace(f.Query); q != "" {
		like := "%" + q + "%"
		where = append(where, "(title LIKE ? OR original_title LIKE ?)")
		args = append(args, like, like)
	}
	if f.PlayableOnly {
		where = append(where, `EXISTS (SELECT 1 FROM media_sources ms WHERE ms.work_id = media_works.id AND ms.missing = 0 AND ms.health_state != 'unavailable')`)
	}

	query := selectWorkBaseQuery
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	query += " ORDER BY updated_at DESC, id ASC"
	limit := f.Limit
	if limit <= 0 {
		limit = 50
	}
	query += " LIMIT ? OFFSET ?"
	args = append(args, limit, max(0, f.Offset))

	rows, err := g.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var works []Work
	for rows.Next() {
		w, err := scanWorkRow(rows)
		if err != nil {
			return nil, err
		}
		works = append(works, *w)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range works {
		sources, err := g.ListSources(ctx, works[i].ID, false)
		if err != nil {
			return nil, err
		}
		works[i].Sources = sources
	}
	return works, nil
}

// UserWorkStatePatch describes a field-level mutation to the canonical user_work_state (R-M09).
// Nil fields are left untouched; the single transaction converges the read-only user_item_data
// projection without ever reading it as an authority.
type UserWorkStatePatch struct {
	UserID             string
	WorkID             string
	PositionTicks      *int64
	Played             *bool
	PlayCount          *int
	IsFavorite         *bool
	LastPlayedAt       *string
	UpdatedAt          *string
	IncrementPlayCount int
}

func boolToIntValue(v bool) int {
	if v {
		return 1
	}
	return 0
}

// PatchUserWorkState is the single authoritative write entry for per-user progress and favorites.
func (g *WorkGraph) PatchUserWorkState(ctx context.Context, patch UserWorkStatePatch) (*UserWorkState, error) {
	if strings.TrimSpace(patch.UserID) == "" || strings.TrimSpace(patch.WorkID) == "" {
		return nil, fmt.Errorf("%w: user_id and work_id are required", ErrInvalidInput)
	}
	now := g.nowRFC3339()
	if patch.UpdatedAt != nil && strings.TrimSpace(*patch.UpdatedAt) != "" {
		now = strings.TrimSpace(*patch.UpdatedAt)
	}

	tx, err := g.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	var pos int64
	var played, playCount, fav int
	var lastPlayed string
	err = tx.QueryRowContext(ctx, `
		SELECT COALESCE(position_ticks,0), COALESCE(played,0), COALESCE(play_count,0), COALESCE(is_favorite,0), COALESCE(last_played_at,'')
		FROM user_work_state WHERE user_id = ? AND work_id = ?
	`, patch.UserID, patch.WorkID).Scan(&pos, &played, &playCount, &fav, &lastPlayed)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if patch.PositionTicks != nil {
		pos = *patch.PositionTicks
	}
	if patch.Played != nil {
		played = boolToIntValue(*patch.Played)
	}
	if patch.PlayCount != nil {
		playCount = *patch.PlayCount
	}
	playCount += patch.IncrementPlayCount
	if patch.IsFavorite != nil {
		fav = boolToIntValue(*patch.IsFavorite)
	}
	var lastPlayedArg any
	if patch.LastPlayedAt != nil && strings.TrimSpace(*patch.LastPlayedAt) != "" {
		lastPlayed = strings.TrimSpace(*patch.LastPlayedAt)
		lastPlayedArg = lastPlayed
	}

	_, err = tx.ExecContext(ctx, `
		INSERT INTO user_work_state(user_id, work_id, position_ticks, played, play_count, is_favorite, last_played_at, updated_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(user_id, work_id) DO UPDATE SET
			position_ticks = excluded.position_ticks,
			played = excluded.played,
			play_count = excluded.play_count,
			is_favorite = excluded.is_favorite,
			last_played_at = COALESCE(excluded.last_played_at, user_work_state.last_played_at),
			updated_at = excluded.updated_at
	`, patch.UserID, patch.WorkID, pos, played, playCount, fav, lastPlayedArg, now)
	if err != nil {
		return nil, fmt.Errorf("upsert user_work_state: %w", err)
	}

	// Converge the read-only projection in the same transaction; projection errors must not be swallowed.
	_, err = tx.ExecContext(ctx, `
		INSERT INTO user_item_data(user_id, item_id, position_ticks, played, play_count, is_favorite, last_played_at, updated_at)
		SELECT ?, id, ?, ?, ?, ?, ?, ?
		FROM media_items WHERE work_id = ?
		ON CONFLICT(user_id, item_id) DO UPDATE SET
			position_ticks = excluded.position_ticks,
			played = excluded.played,
			play_count = excluded.play_count,
			is_favorite = excluded.is_favorite,
			last_played_at = COALESCE(excluded.last_played_at, user_item_data.last_played_at),
			updated_at = excluded.updated_at
	`, patch.UserID, pos, played, playCount, fav, lastPlayedArg, now, patch.WorkID)
	if err != nil {
		return nil, fmt.Errorf("project user_item_data: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}

	out := &UserWorkState{
		UserID: patch.UserID, WorkID: patch.WorkID,
		PositionTicks: pos, Played: played != 0, PlayCount: playCount,
		IsFavorite: fav != 0, LastPlayedAt: lastPlayed, UpdatedAt: now,
	}
	if g.bus != nil {
		g.bus.Publish(TopicUserStateChanged, UserStateChangedEvent{
			UserID:        out.UserID,
			WorkID:        out.WorkID,
			PositionTicks: out.PositionTicks,
			Played:        out.Played,
			IsFavorite:    out.IsFavorite,
		})
	}
	return out, nil
}

// SetUserWorkState persists a full unified playback/favorite state against a Work ID.
func (g *WorkGraph) SetUserWorkState(ctx context.Context, st UserWorkState) (*UserWorkState, error) {
	return g.PatchUserWorkState(ctx, UserWorkStatePatch{
		UserID:        st.UserID,
		WorkID:        st.WorkID,
		PositionTicks: &st.PositionTicks,
		Played:        &st.Played,
		PlayCount:     &st.PlayCount,
		IsFavorite:    &st.IsFavorite,
		LastPlayedAt:  &st.LastPlayedAt,
		UpdatedAt:     &st.UpdatedAt,
	})
}

// GetUserWorkState loads per-user progress and favorite state for a canonical Work.
func (g *WorkGraph) GetUserWorkState(ctx context.Context, userID, workID string) (*UserWorkState, error) {
	var st UserWorkState
	var played, fav int
	var lastPlayed sql.NullString
	err := g.db.QueryRowContext(ctx, `
		SELECT user_id, work_id, position_ticks, played, play_count, is_favorite, last_played_at, updated_at
		FROM user_work_state
		WHERE user_id = ? AND work_id = ?
	`, userID, workID).Scan(&st.UserID, &st.WorkID, &st.PositionTicks, &played, &st.PlayCount, &fav, &lastPlayed, &st.UpdatedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	st.Played = played != 0
	st.IsFavorite = fav != 0
	st.LastPlayedAt = lastPlayed.String
	return &st, nil
}

func normalizeStringSet(items []string) []string {
	if len(items) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(items))
	out := make([]string, 0, len(items))
	for _, s := range items {
		norm := strings.ToLower(strings.TrimSpace(s))
		if norm == "" {
			continue
		}
		if _, ok := seen[norm]; ok {
			continue
		}
		seen[norm] = struct{}{}
		out = append(out, norm)
	}
	slices.Sort(out)
	return out
}

func resolutionFromHeight(h int) string {
	switch {
	case h >= 2000:
		return "2160p"
	case h >= 1000:
		return "1080p"
	case h >= 700:
		return "720p"
	case h > 0:
		return "480p"
	default:
		return ""
	}
}
