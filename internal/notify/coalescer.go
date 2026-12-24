package notify

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"yijie/internal/kernel"
)

const (
	DefaultCoalesceDebounce = 15 * time.Second
	DefaultCoalesceMaxWait  = 60 * time.Second

	maxCoalescedSampleItems = 64
	maxCoalescedSeenKeys    = 4096
)

// MountedItemSummary holds minimal per-item metadata needed to format batched notifications.
type MountedItemSummary struct {
	SourceID      string            `json:"source_id"`
	WorkID        string            `json:"work_id"`
	SourceKind    kernel.SourceKind `json:"source_kind"`
	WorkKind      kernel.WorkKind   `json:"work_kind,omitempty"`
	Title         string            `json:"title,omitempty"`
	SeriesTitle   string            `json:"series_title,omitempty"`
	SeasonNumber  int               `json:"season_number,omitempty"`
	EpisodeNumber int               `json:"episode_number,omitempty"`
}

// SourceMountBatch groups newly mounted sources sharing a (library_id, provider_id) bucket.
type SourceMountBatch struct {
	LibraryID    string               `json:"library_id,omitempty"`
	ProviderID   string               `json:"provider_id,omitempty"`
	InitialSync  bool                 `json:"initial_sync,omitempty"`
	TotalCount   int                  `json:"total_count,omitempty"`
	MovieCount   int                  `json:"movie_count,omitempty"`
	EpisodeCount int                  `json:"episode_count,omitempty"`
	OtherCount   int                  `json:"other_count,omitempty"`
	Items        []MountedItemSummary `json:"items"`
}

type coalesceBucket struct {
	key          string
	libraryID    string
	providerID   string
	initialSync  bool
	firstAt      time.Time
	totalCount   int
	movieCount   int
	episodeCount int
	otherCount   int
	items        []MountedItemSummary
	seen         map[string]bool
	timer        *time.Timer
}

// SourceMountCoalescer batches high-volume TopicSourceMounted events per (library_id, provider_id)
// using a sliding debounce window bounded by maxWait and optional early flush on TopicBatchSyncFinished.
type SourceMountCoalescer struct {
	mu       sync.Mutex
	debounce time.Duration
	maxWait  time.Duration
	onFlush  func(context.Context, SourceMountBatch)
	buckets  map[string]*coalesceBucket
	stopped  bool
	nowFn    func() time.Time
}

// NewSourceMountCoalescer constructs a coalescer with safe defaults (15s debounce / 60s maxWait).
func NewSourceMountCoalescer(debounce, maxWait time.Duration, onFlush func(context.Context, SourceMountBatch)) *SourceMountCoalescer {
	if debounce <= 0 {
		debounce = DefaultCoalesceDebounce
	}
	if maxWait < debounce {
		maxWait = debounce
		if maxWait < DefaultCoalesceMaxWait && debounce == DefaultCoalesceDebounce {
			maxWait = DefaultCoalesceMaxWait
		}
	}
	return &SourceMountCoalescer{
		debounce: debounce,
		maxWait:  maxWait,
		onFlush:  onFlush,
		buckets:  make(map[string]*coalesceBucket),
		nowFn:    func() time.Time { return time.Now().UTC() },
	}
}

// Add enqueues a SourceMountedEvent. UpdatedOnly events are silently ignored.
func (c *SourceMountCoalescer) Add(ctx context.Context, evt kernel.SourceMountedEvent) {
	if c == nil || evt.UpdatedOnly {
		return
	}
	key := evt.LibraryID + "|" + evt.ProviderID
	dedupKey := evt.SourceID
	if dedupKey == "" {
		dedupKey = evt.WorkID
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped {
		return
	}
	now := c.nowFn()
	b := c.buckets[key]
	if b == nil {
		b = &coalesceBucket{
			key:        key,
			libraryID:  evt.LibraryID,
			providerID: evt.ProviderID,
			firstAt:    now,
			seen:       make(map[string]bool),
		}
		c.buckets[key] = b
	}
	if dedupKey != "" && b.seen[dedupKey] {
		return
	}
	if dedupKey != "" && len(b.seen) < maxCoalescedSeenKeys {
		b.seen[dedupKey] = true
	}
	if evt.InitialSync {
		b.initialSync = true
	}
	b.totalCount++
	switch evt.WorkKind {
	case kernel.WorkKindMovie:
		b.movieCount++
	case kernel.WorkKindEpisode:
		b.episodeCount++
	default:
		b.otherCount++
	}
	if len(b.items) < maxCoalescedSampleItems {
		b.items = append(b.items, MountedItemSummary{
			SourceID:      evt.SourceID,
			WorkID:        evt.WorkID,
			SourceKind:    evt.SourceKind,
			WorkKind:      evt.WorkKind,
			Title:         strings.TrimSpace(evt.Title),
			SeriesTitle:   strings.TrimSpace(evt.SeriesTitle),
			SeasonNumber:  evt.SeasonNumber,
			EpisodeNumber: evt.EpisodeNumber,
		})
	}

	elapsed := now.Sub(b.firstAt)
	remainingMax := c.maxWait - elapsed
	wait := c.debounce
	if remainingMax <= 0 {
		wait = time.Millisecond
	} else if remainingMax < wait {
		wait = remainingMax
	}

	if b.timer != nil {
		b.timer.Stop()
	}
	bucketKey := key
	b.timer = time.AfterFunc(wait, func() {
		c.flushKey(ctx, bucketKey)
	})
}

func buildSourceMountBatch(b *coalesceBucket) SourceMountBatch {
	return SourceMountBatch{
		LibraryID:    b.libraryID,
		ProviderID:   b.providerID,
		InitialSync:  b.initialSync,
		TotalCount:   b.totalCount,
		MovieCount:   b.movieCount,
		EpisodeCount: b.episodeCount,
		OtherCount:   b.otherCount,
		Items:        append([]MountedItemSummary(nil), b.items...),
	}
}

func (c *SourceMountCoalescer) flushKey(ctx context.Context, key string) {
	c.mu.Lock()
	b := c.buckets[key]
	if b == nil || b.totalCount == 0 {
		delete(c.buckets, key)
		c.mu.Unlock()
		return
	}
	if b.timer != nil {
		b.timer.Stop()
		b.timer = nil
	}
	batch := buildSourceMountBatch(b)
	delete(c.buckets, key)
	fn := c.onFlush
	c.mu.Unlock()

	if fn != nil {
		fn(ctx, batch)
	}
}

// FlushMatching immediately flushes buckets matching libraryID/providerID (empty acts as wildcard).
func (c *SourceMountCoalescer) FlushMatching(ctx context.Context, libraryID, providerID string) {
	if c == nil {
		return
	}
	var ready []SourceMountBatch
	c.mu.Lock()
	for k, b := range c.buckets {
		if libraryID != "" && b.libraryID != libraryID {
			continue
		}
		if providerID != "" && b.providerID != providerID {
			continue
		}
		if b.timer != nil {
			b.timer.Stop()
			b.timer = nil
		}
		if b.totalCount > 0 {
			ready = append(ready, buildSourceMountBatch(b))
		}
		delete(c.buckets, k)
	}
	fn := c.onFlush
	c.mu.Unlock()

	if fn != nil {
		for _, batch := range ready {
			fn(ctx, batch)
		}
	}
}

// Stop cancels all pending timers. When flush is true, pending batches are delivered using ctx.
func (c *SourceMountCoalescer) Stop(ctx context.Context, flush bool) {
	if c == nil {
		return
	}
	var ready []SourceMountBatch
	c.mu.Lock()
	c.stopped = true
	for k, b := range c.buckets {
		if b.timer != nil {
			b.timer.Stop()
			b.timer = nil
		}
		if flush && b.totalCount > 0 {
			ready = append(ready, buildSourceMountBatch(b))
		}
		delete(c.buckets, k)
	}
	fn := c.onFlush
	c.mu.Unlock()

	if flush && fn != nil {
		for _, batch := range ready {
			fn(ctx, batch)
		}
	}
}

type epGroup struct {
	seriesTitle string
	count       int
	bySeason    map[int][]int
}

// FormatMountedBatch turns a SourceMountBatch into a single user-readable notification title, body, and metadata.
// Episodes sharing the same SeriesTitle are folded cleanly (e.g. 《三体》S01E01–E20（共 20 集）), and title lookups
// are bounded to at most 10 items to avoid DB query storms on huge imports.
func sourceKindLabel(k kernel.SourceKind) string {
	switch k {
	case kernel.SourceKindLocal:
		return "本地"
	case kernel.SourceKindVirtual:
		return "网盘"
	case kernel.SourceKindLive:
		return "直播"
	default:
		return "媒体"
	}
}

func FormatMountedBatch(
	batch SourceMountBatch,
	lookupTitle func(workID string) string,
	lookupLibrary func(libID string) string,
) (title, body string, metadata map[string]any) {
	total := len(batch.Items)
	truncated := false
	if batch.TotalCount > total {
		total = batch.TotalCount
		truncated = true
	}
	prov := strings.TrimSpace(batch.ProviderID)
	if prov == "" {
		prov = "unknown"
	}
	scopeLabel := ""
	if batch.LibraryID != "" && lookupLibrary != nil {
		scopeLabel = strings.TrimSpace(lookupLibrary(batch.LibraryID))
	}
	if scopeLabel == "" {
		if total > 0 {
			scopeLabel = sourceKindLabel(batch.Items[0].SourceKind)
		} else {
			scopeLabel = "媒体库"
		}
	}

	resolveTitle := func(it MountedItemSummary, lookups *int) string {
		if it.Title != "" {
			return it.Title
		}
		if lookupTitle != nil && *lookups < 10 && it.WorkID != "" {
			*lookups++
			if t := strings.TrimSpace(lookupTitle(it.WorkID)); t != "" {
				return t
			}
		}
		return it.WorkID
	}

	meta := map[string]any{
		"library_id":   batch.LibraryID,
		"provider_id":  prov,
		"count":        total,
		"initial_sync": batch.InitialSync,
	}

	// Single-item non-initial mount uses concise end-user wording without internal enums.
	if total == 1 && len(batch.Items) == 1 && !batch.InitialSync {
		it := batch.Items[0]
		lookups := 0
		workTitle := resolveTitle(it, &lookups)
		if it.WorkKind == kernel.WorkKindEpisode && it.SeriesTitle != "" {
			if it.SeasonNumber > 0 && it.EpisodeNumber > 0 {
				workTitle = fmt.Sprintf("%s S%02dE%02d", it.SeriesTitle, it.SeasonNumber, it.EpisodeNumber)
			} else {
				workTitle = it.SeriesTitle
			}
		}
		meta["source_id"] = it.SourceID
		meta["work_id"] = it.WorkID
		meta["source_kind"] = string(it.SourceKind)
		return "新影片入库：" + workTitle,
			fmt.Sprintf("《%s》已入库（%s）", workTitle, scopeLabel),
			meta
	}

	// Fold episodes by SeriesTitle and count breakdowns across movies / episodes / others.
	var movieCount, epCount, otherCount int
	var entryOrder []string
	epGroups := make(map[string]*epGroup)
	lookups := 0

	for _, it := range batch.Items {
		switch it.WorkKind {
		case kernel.WorkKindMovie:
			movieCount++
		case kernel.WorkKindEpisode:
			epCount++
		default:
			otherCount++
		}
		if it.WorkKind == kernel.WorkKindEpisode && it.SeriesTitle != "" {
			g := epGroups[it.SeriesTitle]
			if g == nil {
				g = &epGroup{
					seriesTitle: it.SeriesTitle,
					bySeason:    make(map[int][]int),
				}
				epGroups[it.SeriesTitle] = g
				entryOrder = append(entryOrder, "series:"+it.SeriesTitle)
			}
			g.count++
			if it.SeasonNumber > 0 && it.EpisodeNumber > 0 {
				eps := g.bySeason[it.SeasonNumber]
				if !slices.Contains(eps, it.EpisodeNumber) {
					g.bySeason[it.SeasonNumber] = append(eps, it.EpisodeNumber)
				}
			}
			continue
		}
		if len(entryOrder) < 12 {
			t := resolveTitle(it, &lookups)
			entryOrder = append(entryOrder, "item:"+t)
		}
	}

	folded := make([]string, 0, len(entryOrder))
	for _, key := range entryOrder {
		if strings.HasPrefix(key, "series:") {
			st := strings.TrimPrefix(key, "series:")
			folded = append(folded, formatEpisodeGroup(epGroups[st]))
		} else {
			folded = append(folded, "《"+strings.TrimPrefix(key, "item:")+"》")
		}
	}

	// 2..10 folded entries (and not initial bulk import or truncated): list entries cleanly in one message.
	if !truncated && len(folded) <= 10 && !batch.InitialSync {
		return fmt.Sprintf("新入库 %d 项（%s）", total, scopeLabel),
			strings.Join(folded, "\n"),
			meta
	}

	if truncated {
		movieCount = batch.MovieCount
		epCount = batch.EpisodeCount
		otherCount = batch.OtherCount
	}

	// Bulk (> 10 folded entries) or initial sync: concise digest summary with top 3 samples.
	var parts []string
	if movieCount > 0 {
		parts = append(parts, fmt.Sprintf("电影 %d", movieCount))
	}
	if epCount > 0 {
		parts = append(parts, fmt.Sprintf("剧集 %d 集", epCount))
	}
	if otherCount > 0 {
		parts = append(parts, fmt.Sprintf("其他 %d", otherCount))
	}
	breakdown := strings.Join(parts, "、")
	if breakdown == "" {
		breakdown = fmt.Sprintf("共 %d 项", total)
	}
	samples := folded
	if len(samples) > 3 {
		samples = samples[:3]
	}
	if len(samples) > 0 {
		return fmt.Sprintf("片库同步完成（%s）", scopeLabel),
			fmt.Sprintf("本次新增入库 %d 项（%s），包含 %s 等。", total, breakdown, strings.Join(samples, "、")),
			meta
	}
	return fmt.Sprintf("片库同步完成（%s）", scopeLabel),
		fmt.Sprintf("本次新增入库 %d 项（%s）。", total, breakdown),
		meta
}

func formatEpisodeGroup(g *epGroup) string {
	if g == nil {
		return ""
	}
	if len(g.bySeason) == 1 {
		for season, eps := range g.bySeason {
			if len(eps) == 0 {
				continue
			}
			slices.Sort(eps)
			contiguous := true
			for i := 1; i < len(eps); i++ {
				if eps[i] != eps[i-1]+1 {
					contiguous = false
					break
				}
			}
			if len(eps) == 1 && g.count == 1 {
				return fmt.Sprintf("《%s》S%02dE%02d", g.seriesTitle, season, eps[0])
			}
			if contiguous && len(eps) == g.count {
				return fmt.Sprintf("《%s》S%02dE%02d–E%02d（共 %d 集）", g.seriesTitle, season, eps[0], eps[len(eps)-1], g.count)
			}
		}
	}
	return fmt.Sprintf("《%s》（共 %d 集）", g.seriesTitle, g.count)
}
