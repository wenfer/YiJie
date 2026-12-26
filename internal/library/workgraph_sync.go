package library

import (
	"context"
	"strings"
	"time"

	"yijie/internal/kernel"
)

// WorkGraphSyncOptions controls event emission metadata when projecting media_items into WorkGraph.
type WorkGraphSyncOptions struct {
	EmitMountEvent bool
	Trigger        string
	BatchID        string
	InitialSync    bool
}

// SyncItemToWorkGraph upserts the canonical media_works entry for a scanned/scraped media_items row,
// links media_items.work_id + media_sources.work_id (so local files automatically merge with virtual
// cloud sources sharing the same canonical key), and emits TopicSourceMounted on the EventBus.
func (s *Service) SyncItemToWorkGraph(ctx context.Context, itemID string) (string, error) {
	return s.SyncItemToWorkGraphWithOptions(ctx, itemID, WorkGraphSyncOptions{EmitMountEvent: true})
}

// SyncItemMetadataToWorkGraph updates canonical Work metadata without re-emitting TopicSourceMounted.
func (s *Service) SyncItemMetadataToWorkGraph(ctx context.Context, itemID string) (string, error) {
	return s.SyncItemToWorkGraphWithOptions(ctx, itemID, WorkGraphSyncOptions{EmitMountEvent: false})
}

// SyncItemToWorkGraphWithOptions upserts WorkGraph entries and optionally emits enriched TopicSourceMounted events.
func (s *Service) SyncItemToWorkGraphWithOptions(ctx context.Context, itemID string, opts WorkGraphSyncOptions) (string, error) {
	itemID = strings.TrimSpace(itemID)
	if s.db == nil || itemID == "" {
		return "", nil
	}
	wg := s.getWorkGraph()
	bus := s.getEventBus()
	if wg == nil && bus == nil {
		return "", nil
	}

	var (
		libraryID, seriesID, itemType, title, origTitle           string
		overview, posterPath, tmdbID, imdbID, doubanID, existingW string
		year, seasonNum, episodeNum                               int
		communityRating                                           float64
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT library_id, COALESCE(series_id,''), type, title, COALESCE(original_title,''),
		       COALESCE(year,0), COALESCE(season_number,0), COALESCE(episode_number,0),
		       COALESCE(tmdb_id,''), COALESCE(imdb_id,''), COALESCE(douban_id,''), COALESCE(overview,''),
		       COALESCE(poster_path,''), COALESCE(community_rating,0), COALESCE(work_id,'')
		FROM media_items WHERE id = ?
	`, itemID).Scan(
		&libraryID, &seriesID, &itemType, &title, &origTitle,
		&year, &seasonNum, &episodeNum,
		&tmdbID, &imdbID, &doubanID, &overview,
		&posterPath, &communityRating, &existingW,
	)
	if err != nil {
		return "", err
	}

	workID := existingW
	if wg != nil {
		var parentWorkID string
		if strings.EqualFold(itemType, "Episode") && seriesID != "" {
			if pwid, pErr := s.ensureSeriesWork(ctx, wg, seriesID); pErr == nil {
				parentWorkID = pwid
			}
		}

		kind := mapItemTypeToWorkKind(itemType)
		meta := make(map[string]any)
		if overview != "" {
			meta["overview"] = overview
		}
		if posterPath != "" {
			meta["poster_path"] = posterPath
		}
		if communityRating > 0 {
			meta["rating"] = communityRating
		}
		enrich := kernel.EnrichmentBasic
		if tmdbID != "" || imdbID != "" || doubanID != "" || overview != "" {
			enrich = kernel.EnrichmentEnriched
		}

		work, uErr := wg.UpsertWork(ctx, kernel.UpsertWorkInput{
			Kind:         kind,
			ParentWorkID: parentWorkID,
			CanonicalKeys: kernel.CanonicalKeys{
				TMDB:     tmdbID,
				IMDB:     imdbID,
				Douban:   doubanID,
				LocalKey: "local:" + itemID,
			},
			Title:           title,
			OriginalTitle:   origTitle,
			Year:            year,
			SeasonNumber:    seasonNum,
			EpisodeNumber:   episodeNum,
			Metadata:        meta,
			EnrichmentState: enrich,
		})
		if uErr != nil {
			return "", uErr
		}
		workID = work.ID

		now := time.Now().UTC().Format(time.RFC3339Nano)
		if _, err := s.db.ExecContext(ctx, `UPDATE media_items SET work_id = ?, updated_at = ? WHERE id = ?`, workID, now, itemID); err != nil {
			return workID, err
		}
	}

	// Link all active media_sources for this item to work_id and emit TopicSourceMounted.
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, kind, file_path, COALESCE(strm_target,''), COALESCE(plugin_id,''), COALESCE(plugin_file_id,''),
		       COALESCE(container,''), COALESCE(video_codec,''), COALESCE(audio_codec,''),
		       COALESCE(width,0), COALESCE(height,0), COALESCE(bitrate,0), COALESCE(size_bytes,0), COALESCE(runtime_ticks,0),
		       COALESCE(priority,100)
		FROM media_sources
		WHERE item_id = ? AND missing = 0
	`, itemID)
	if err != nil {
		return workID, err
	}
	type srcInfo struct {
		id           string
		kind         string
		filePath     string
		strmTarget   string
		pluginID     string
		pluginFileID string
		container    string
		videoCodec   string
		audioCodec   string
		width        int
		height       int
		bitrate      int64
		sizeBytes    int64
		runtimeTicks int64
		priority     int
	}
	var srcs []srcInfo
	for rows.Next() {
		var r srcInfo
		if rows.Scan(&r.id, &r.kind, &r.filePath, &r.strmTarget, &r.pluginID, &r.pluginFileID,
			&r.container, &r.videoCodec, &r.audioCodec, &r.width, &r.height, &r.bitrate, &r.sizeBytes, &r.runtimeTicks, &r.priority) == nil {
			srcs = append(srcs, r)
		}
	}
	_ = rows.Close()

	for _, src := range srcs {
		srcKind := kernel.SourceKindLocal
		providerID := "local"
		remoteRef := src.filePath
		priority := src.priority
		switch src.kind {
		case "virtual_strm", "virtual":
			srcKind = kernel.SourceKindVirtual
			providerID = src.pluginID
			if providerID == "" {
				providerID = "virtual"
			}
			if src.pluginFileID != "" {
				remoteRef = src.pluginFileID
			}
		case "http_strm":
			srcKind = kernel.SourceKindVirtual
			providerID = "http"
			if src.strmTarget != "" {
				remoteRef = src.strmTarget
			}
		case "live":
			srcKind = kernel.SourceKindLive
			providerID = "live"
			if src.strmTarget != "" {
				remoteRef = src.strmTarget
			}
		default:
			if priority == 100 {
				priority = 120 // Local direct play ranks above default virtual priority (100).
			}
		}

		tp := kernel.TechProfile{
			Container:    src.container,
			VideoCodec:   src.videoCodec,
			AudioCodec:   src.audioCodec,
			Width:        src.width,
			Height:       src.height,
			Resolution:   resolutionFromDimensions(src.width, src.height),
			Bitrate:      src.bitrate,
			SizeBytes:    src.sizeBytes,
			RuntimeTicks: src.runtimeTicks,
		}
		// All source projection/linking goes through WorkGraph.MountSource in one transaction
		// (R-M08): no parallel SQL patch that force-revives health_state or swallows errors.
		if workID != "" && wg != nil {
			if _, mErr := wg.MountSource(ctx, kernel.MountSourceInput{
				ID:            src.id,
				WorkID:        workID,
				LibraryID:     libraryID,
				ProviderID:    providerID,
				SourceKind:    srcKind,
				RemoteRef:     remoteRef,
				FilePath:      src.filePath,
				StrmTarget:    src.strmTarget,
				TechProfile:   tp,
				Priority:      priority,
				HealthState:   kernel.HealthHealthy,
				SuppressEvent: true,
			}); mErr != nil {
				return workID, mErr
			}
		}

		if bus != nil && workID != "" && opts.EmitMountEvent {
			seriesTitle := ""
			if strings.EqualFold(itemType, "Episode") && seriesID != "" {
				_ = s.db.QueryRowContext(ctx, `SELECT title FROM media_items WHERE id = ?`, seriesID).Scan(&seriesTitle)
			}
			bus.Publish(kernel.TopicSourceMounted, kernel.SourceMountedEvent{
				SourceID:      src.id,
				WorkID:        workID,
				ProviderID:    providerID,
				SourceKind:    srcKind,
				ItemID:        itemID,
				LibraryID:     libraryID,
				Priority:      priority,
				InitialSync:   opts.InitialSync,
				Trigger:       opts.Trigger,
				BatchID:       opts.BatchID,
				WorkKind:      mapItemTypeToWorkKind(itemType),
				Title:         title,
				SeriesTitle:   strings.TrimSpace(seriesTitle),
				SeasonNumber:  seasonNum,
				EpisodeNumber: episodeNum,
			})
		}
	}

	return workID, nil
}

func (s *Service) ensureSeriesWork(ctx context.Context, wg *kernel.WorkGraph, seriesID string) (string, error) {
	var (
		title, origTitle, tmdbID, imdbID, doubanID, overview, posterPath string
		year                                                             int
		communityRating                                                  float64
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT title, COALESCE(original_title,''), COALESCE(year,0), COALESCE(tmdb_id,''), COALESCE(imdb_id,''), COALESCE(douban_id,''),
		       COALESCE(overview,''), COALESCE(poster_path,''), COALESCE(community_rating,0)
		FROM media_items WHERE id = ?
	`, seriesID).Scan(&title, &origTitle, &year, &tmdbID, &imdbID, &doubanID, &overview, &posterPath, &communityRating)
	if err != nil {
		return "", err
	}
	meta := make(map[string]any)
	if overview != "" {
		meta["overview"] = overview
	}
	if posterPath != "" {
		meta["poster_path"] = posterPath
	}
	if communityRating > 0 {
		meta["rating"] = communityRating
	}
	work, err := wg.UpsertWork(ctx, kernel.UpsertWorkInput{
		Kind: kernel.WorkKindSeries,
		CanonicalKeys: kernel.CanonicalKeys{
			TMDB:     tmdbID,
			IMDB:     imdbID,
			Douban:   doubanID,
			LocalKey: "local:" + seriesID,
		},
		Title:         title,
		OriginalTitle: origTitle,
		Year:          year,
		Metadata:      meta,
	})
	if err != nil {
		return "", err
	}
	_, _ = s.db.ExecContext(ctx, `UPDATE media_items SET work_id = ?, updated_at = ? WHERE id = ?`,
		work.ID, time.Now().UTC().Format(time.RFC3339Nano), seriesID)
	return work.ID, nil
}

func mapItemTypeToWorkKind(itemType string) kernel.WorkKind {
	switch strings.ToLower(strings.TrimSpace(itemType)) {
	case "movie":
		return kernel.WorkKindMovie
	case "series":
		return kernel.WorkKindSeries
	case "season":
		return kernel.WorkKindSeason
	case "episode":
		return kernel.WorkKindEpisode
	default:
		return kernel.WorkKindVideo
	}
}

func resolutionFromDimensions(width, height int) string {
	switch {
	case height >= 2000 || width >= 3800:
		return "2160p"
	case height >= 1000 || width >= 1900:
		return "1080p"
	case height >= 700 || width >= 1200:
		return "720p"
	case height > 0:
		return "480p"
	default:
		return ""
	}
}
