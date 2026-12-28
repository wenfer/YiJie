package kernel

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
)

// MetadataPatch holds enriched metadata and canonical external keys returned by a MetadataEnricher.
type MetadataPatch struct {
	Title         string         `json:"title,omitempty"`
	OriginalTitle string         `json:"original_title,omitempty"`
	Year          int            `json:"year,omitempty"`
	CanonicalKeys CanonicalKeys  `json:"canonical_keys,omitempty"`
	Metadata      map[string]any `json:"metadata,omitempty"`
}

// MetadataEnricher fetches supplemental metadata for a Work without coupling kernel to scraper implementations.
type MetadataEnricher interface {
	EnrichWork(ctx context.Context, work Work) (*MetadataPatch, error)
}

// SourceProber inspects technical stream metadata for a MediaSource without coupling kernel to FFprobe/plugin internals.
type SourceProber interface {
	ProbeSource(ctx context.Context, source MediaSource) (*TechProfile, error)
}

// EnrichBatchResult summarizes a bounded lazy enrichment batch pass.
type EnrichBatchResult struct {
	Processed int `json:"processed"`
	Enriched  int `json:"enriched"`
	Skipped   int `json:"skipped"`
	Failed    int `json:"failed"`
}

// EnrichmentPipeline lazily enriches Works (basic -> enriching -> enriched) while strictly
// honoring locked_fields_json and per-provider RateBudget cooldowns (Constitution Axiom 5).
type EnrichmentPipeline struct {
	db        *sql.DB
	workGraph *WorkGraph
	bus       *EventBus
	budget    *RateBudget
	enricher  MetadataEnricher
	prober    SourceProber
	nowFn     func() time.Time
}

// NewEnrichmentPipeline constructs a progressive enrichment pipeline.
func NewEnrichmentPipeline(
	db *sql.DB,
	workGraph *WorkGraph,
	bus *EventBus,
	budget *RateBudget,
	enricher MetadataEnricher,
	prober SourceProber,
) *EnrichmentPipeline {
	return &EnrichmentPipeline{
		db:        db,
		workGraph: workGraph,
		bus:       bus,
		budget:    budget,
		enricher:  enricher,
		prober:    prober,
		nowFn:     func() time.Time { return time.Now().UTC() },
	}
}

func (p *EnrichmentPipeline) nowRFC3339() string {
	return p.nowFn().UTC().Format(time.RFC3339Nano)
}

// EnrichWorkByID transitions a single Work from basic/failed -> enriching -> enriched.
// Returns (true, nil) when enriched, (false, nil) when already enriched/in-progress,
// (false, ErrRateLimited) when deferred by RateBudget, or (false, err) on failure.
func (p *EnrichmentPipeline) EnrichWorkByID(ctx context.Context, workID string) (bool, error) {
	if p == nil || p.db == nil || p.workGraph == nil {
		return false, fmt.Errorf("%w: enrichment pipeline not initialized", ErrInvalidInput)
	}
	workID = strings.TrimSpace(workID)
	if workID == "" {
		return false, fmt.Errorf("%w: work_id is required", ErrInvalidInput)
	}

	work, err := p.workGraph.GetWork(ctx, workID)
	if err != nil {
		return false, err
	}
	if work.EnrichmentState == EnrichmentEnriched || work.EnrichmentState == EnrichmentEnriching {
		return false, nil
	}

	// Atomically claim basic/failed -> enriching so concurrent workers never duplicate work.
	res, err := p.db.ExecContext(ctx, `
		UPDATE media_works SET enrichment_state = ?, updated_at = ?
		WHERE id = ? AND enrichment_state IN ('basic', 'failed')
	`, string(EnrichmentEnriching), p.nowRFC3339(), workID)
	if err != nil {
		return false, err
	}
	claimed, _ := res.RowsAffected()
	if claimed == 0 {
		return false, nil
	}

	locked := normalizeStringSet(work.LockedFields)
	isLocked := func(field string) bool {
		return slices.Contains(locked, strings.ToLower(field))
	}

	// 1. Metadata enrichment (strictly honoring locked_fields_json).
	if p.enricher != nil {
		patch, eErr := p.enricher.EnrichWork(ctx, *work)
		if eErr != nil {
			if errors.Is(eErr, ErrRateLimited) {
				_ = p.setEnrichmentState(ctx, workID, EnrichmentBasic)
				return false, ErrRateLimited
			}
			_ = p.setEnrichmentState(ctx, workID, EnrichmentFailed)
			return false, eErr
		}
		if patch != nil {
			updated, uErr := p.workGraph.UpsertWork(ctx, UpsertWorkInput{
				ID:              work.ID,
				Kind:            work.Kind,
				ParentWorkID:    work.ParentWorkID,
				CanonicalKeys:   patch.CanonicalKeys,
				Title:           patch.Title,
				OriginalTitle:   patch.OriginalTitle,
				Year:            patch.Year,
				SeasonNumber:    work.SeasonNumber,
				EpisodeNumber:   work.EpisodeNumber,
				Metadata:        patch.Metadata,
				EnrichmentState: EnrichmentEnriching,
			})
			if uErr != nil {
				_ = p.setEnrichmentState(ctx, workID, EnrichmentFailed)
				return false, uErr
			}
			work = updated
			p.syncProjectedItemMetadata(ctx, work, isLocked)
		}
	}

	// 2. Source probing (guarded by RateBudget for cloud virtual providers).
	deferred := false
	var probeErr error
	if p.prober != nil {
		for _, src := range work.Sources {
			if src.Missing || src.HealthState == HealthUnavailable {
				continue
			}
			if src.TechProfile.VideoCodec != "" && src.TechProfile.Height > 0 {
				continue
			}
			needsBudget := p.budget != nil && src.SourceKind == SourceKindVirtual && src.ProviderID != ""
			if needsBudget {
				if ok, _ := p.budget.Allow(src.ProviderID); !ok {
					deferred = true
					continue
				}
			}

			tp, pErr := p.prober.ProbeSource(ctx, src)
			if pErr != nil {
				if errors.Is(pErr, ErrRateLimited) {
					if needsBudget {
						p.budget.RecordRateLimit(src.ProviderID, 0)
					}
					deferred = true
					continue
				}
				_, _ = p.db.ExecContext(ctx, `
					UPDATE media_sources SET probe_status = 'failed', probe_error = ?, updated_at = ? WHERE id = ?
				`, pErr.Error(), p.nowRFC3339(), src.ID)
				if probeErr == nil {
					probeErr = pErr
				}
				continue
			}
			// R-M14: a nil profile means the prober made no real upstream
			// request (e.g. virtual sources are probed elsewhere). Recording
			// success here would wipe genuine risk-control backoff state.
			if needsBudget && tp != nil {
				p.budget.RecordSuccess(src.ProviderID)
			}
			if tp != nil {
				merged := mergeTechProfile(src.TechProfile, *tp)
				if err := p.persistSourceTechProfile(ctx, src.ID, merged); err != nil && probeErr == nil {
					probeErr = err
				}
			}
		}
	}

	if probeErr != nil {
		_ = p.setEnrichmentState(ctx, workID, EnrichmentFailed)
		return false, probeErr
	}
	if deferred {
		_ = p.setEnrichmentState(ctx, workID, EnrichmentBasic)
		return false, ErrRateLimited
	}

	if err := p.setEnrichmentState(ctx, workID, EnrichmentEnriched); err != nil {
		return false, err
	}
	if p.bus != nil {
		p.bus.Publish(TopicWorkUpserted, WorkUpsertedEvent{
			WorkID:  work.ID,
			Kind:    work.Kind,
			Title:   work.Title,
			Created: false,
		})
	}
	return true, nil
}

// EnrichPendingBatch processes up to limit pending works in basic/failed state.
func (p *EnrichmentPipeline) EnrichPendingBatch(ctx context.Context, limit int) (EnrichBatchResult, error) {
	var res EnrichBatchResult
	if p == nil || p.db == nil {
		return res, fmt.Errorf("%w: enrichment pipeline not initialized", ErrInvalidInput)
	}
	if limit <= 0 {
		limit = 20
	}
	if limit > 200 {
		limit = 200
	}

	rows, err := p.db.QueryContext(ctx, `
		SELECT id FROM media_works
		WHERE enrichment_state IN ('basic', 'failed')
		ORDER BY CASE enrichment_state WHEN 'basic' THEN 0 ELSE 1 END ASC, updated_at ASC
		LIMIT ?
	`, limit)
	if err != nil {
		return res, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil && id != "" {
			ids = append(ids, id)
		}
	}
	_ = rows.Close()

	for _, id := range ids {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		res.Processed++
		enriched, err := p.EnrichWorkByID(ctx, id)
		switch {
		case enriched && err == nil:
			res.Enriched++
		case errors.Is(err, ErrRateLimited) || (!enriched && err == nil):
			res.Skipped++
		default:
			res.Failed++
		}
	}
	return res, nil
}

// StartEventListener subscribes to TopicSourceMounted and newly created TopicWorkUpserted events
// to trigger bounded asynchronous lazy enrichment without blocking the EventBus.
func (p *EnrichmentPipeline) StartEventListener(ctx context.Context) func() {
	if p == nil || p.bus == nil {
		return func() {}
	}
	runCtx, cancel := context.WithCancel(ctx)
	srcCh, unsubSrc := p.bus.Subscribe(TopicSourceMounted, CoreSubscriberBuffer)
	wrkCh, unsubWrk := p.bus.Subscribe(TopicWorkUpserted, CoreSubscriberBuffer)
	queue := make(chan string, 64)

	var wg sync.WaitGroup
	enqueue := func(workID string) {
		if strings.TrimSpace(workID) == "" {
			return
		}
		select {
		case queue <- workID:
		default:
			// Bounded queue full: periodic EnrichPendingBatch will pick up remaining works cleanly.
		}
	}

	wg.Add(2)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-runCtx.Done():
				return
			case evt, ok := <-srcCh:
				if !ok {
					return
				}
				if payload, ok := evt.Payload.(SourceMountedEvent); ok && !payload.UpdatedOnly {
					enqueue(payload.WorkID)
				}
			case evt, ok := <-wrkCh:
				if !ok {
					return
				}
				if payload, ok := evt.Payload.(WorkUpsertedEvent); ok && payload.Created {
					enqueue(payload.WorkID)
				}
			}
		}
	}()

	go func() {
		defer wg.Done()
		for {
			select {
			case <-runCtx.Done():
				return
			case workID := <-queue:
				_, _ = p.EnrichWorkByID(runCtx, workID)
			}
		}
	}()

	var once sync.Once
	return func() {
		once.Do(func() {
			cancel()
			unsubSrc()
			unsubWrk()
			wg.Wait()
		})
	}
}

func (p *EnrichmentPipeline) setEnrichmentState(ctx context.Context, workID string, state EnrichmentState) error {
	_, err := p.db.ExecContext(ctx, `
		UPDATE media_works SET enrichment_state = ?, updated_at = ? WHERE id = ?
	`, string(state), p.nowRFC3339(), workID)
	return err
}

func (p *EnrichmentPipeline) persistSourceTechProfile(ctx context.Context, sourceID string, tp TechProfile) error {
	if tp.Resolution == "" && tp.Height > 0 {
		tp.Resolution = resolutionFromHeight(tp.Height)
	}
	raw, err := json.Marshal(tp)
	if err != nil {
		return err
	}
	_, err = p.db.ExecContext(ctx, `
		UPDATE media_sources SET
			tech_profile_json = ?,
			container = CASE WHEN ? != '' THEN ? ELSE container END,
			video_codec = CASE WHEN ? != '' THEN ? ELSE video_codec END,
			audio_codec = CASE WHEN ? != '' THEN ? ELSE audio_codec END,
			width = CASE WHEN ? > 0 THEN ? ELSE width END,
			height = CASE WHEN ? > 0 THEN ? ELSE height END,
			bitrate = CASE WHEN ? > 0 THEN ? ELSE bitrate END,
			size_bytes = CASE WHEN ? > 0 THEN ? ELSE size_bytes END,
			runtime_ticks = CASE WHEN ? > 0 THEN ? ELSE runtime_ticks END,
			probe_status = 'done',
			probe_error = '',
			updated_at = ?
		WHERE id = ?
	`, string(raw),
		tp.Container, tp.Container,
		tp.VideoCodec, tp.VideoCodec,
		tp.AudioCodec, tp.AudioCodec,
		tp.Width, tp.Width,
		tp.Height, tp.Height,
		tp.Bitrate, tp.Bitrate,
		tp.SizeBytes, tp.SizeBytes,
		tp.RuntimeTicks, tp.RuntimeTicks,
		p.nowRFC3339(), sourceID)
	return err
}

func (p *EnrichmentPipeline) syncProjectedItemMetadata(ctx context.Context, work *Work, isLocked func(string) bool) {
	if p.db == nil || work == nil {
		return
	}
	var overview, poster, backdrop string
	var rating float64
	if !isLocked("overview") {
		overview, _ = work.Metadata["overview"].(string)
	}
	if !isLocked("poster_path") {
		if v, ok := work.Metadata["poster_path"].(string); ok && v != "" {
			poster = v
		} else if v, ok := work.Metadata["poster_url"].(string); ok && v != "" {
			poster = v
		}
	}
	if !isLocked("backdrop_path") {
		if v, ok := work.Metadata["backdrop_path"].(string); ok && v != "" {
			backdrop = v
		} else if v, ok := work.Metadata["backdrop_url"].(string); ok && v != "" {
			backdrop = v
		}
	}
	if !isLocked("community_rating") {
		switch v := work.Metadata["community_rating"].(type) {
		case float64:
			rating = v
		case int:
			rating = float64(v)
		}
		if rating == 0 {
			if v, ok := work.Metadata["rating"].(float64); ok {
				rating = v
			}
		}
	}

	_, _ = p.db.ExecContext(ctx, `
		UPDATE media_items SET
			title = CASE WHEN ? != '' THEN ? ELSE title END,
			overview = CASE WHEN ? != '' THEN ? ELSE overview END,
			poster_path = CASE WHEN ? != '' THEN ? ELSE poster_path END,
			backdrop_path = CASE WHEN ? != '' THEN ? ELSE backdrop_path END,
			community_rating = CASE WHEN ? > 0 THEN ? ELSE community_rating END,
			updated_at = ?
		WHERE work_id = ?
	`, func() string {
		if isLocked("title") {
			return ""
		}
		return work.Title
	}(), work.Title,
		overview, overview,
		poster, poster,
		backdrop, backdrop,
		rating, rating,
		p.nowRFC3339(), work.ID)
}

func mergeTechProfile(base, patch TechProfile) TechProfile {
	out := base
	if patch.Container != "" {
		out.Container = patch.Container
	}
	if patch.VideoCodec != "" {
		out.VideoCodec = patch.VideoCodec
	}
	if patch.AudioCodec != "" {
		out.AudioCodec = patch.AudioCodec
	}
	if patch.Width > 0 {
		out.Width = patch.Width
	}
	if patch.Height > 0 {
		out.Height = patch.Height
	}
	if patch.Resolution != "" {
		out.Resolution = patch.Resolution
	} else if out.Resolution == "" && out.Height > 0 {
		out.Resolution = resolutionFromHeight(out.Height)
	}
	if patch.HDR != "" {
		out.HDR = patch.HDR
	}
	if patch.Bitrate > 0 {
		out.Bitrate = patch.Bitrate
	}
	if patch.SizeBytes > 0 {
		out.SizeBytes = patch.SizeBytes
	}
	if patch.RuntimeTicks > 0 {
		out.RuntimeTicks = patch.RuntimeTicks
	}
	if len(patch.SubtitleTags) > 0 {
		out.SubtitleTags = append([]string(nil), patch.SubtitleTags...)
	}
	if len(patch.AudioLanguages) > 0 {
		out.AudioLanguages = append([]string(nil), patch.AudioLanguages...)
	}
	return out
}
