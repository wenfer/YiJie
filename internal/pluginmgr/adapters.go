package pluginmgr

import (
	"context"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"yijie/internal/delivery"
	"yijie/internal/discover"
	"yijie/internal/kernel"
	"yijie/sdk/pluginv2"
)

// Compile-time interface conformance assertions.
var (
	_ delivery.StreamResolver                = (*StreamResolverAdapter)(nil)
	_ kernel.CandidateResolver               = (*CandidateResolverAdapter)(nil)
	_ kernel.TransferSubmitter               = (*TransferSubmitterAdapter)(nil)
	_ discover.ExternalCatalogProvider       = (*CatalogProviderAdapter)(nil)
	_ discover.ExternalCatalogDetailProvider = (*CatalogProviderAdapter)(nil)
)

// StreamResolverAdapter adapts Manager's StoragePlugin.ResolveStream to delivery.StreamResolver.
type StreamResolverAdapter struct {
	mgr *Manager
}

// NewStreamResolverAdapter returns a delivery.StreamResolver backed by running v2 Storage plugins.
func NewStreamResolverAdapter(mgr *Manager) *StreamResolverAdapter {
	return &StreamResolverAdapter{mgr: mgr}
}

func (a *StreamResolverAdapter) ResolveStream(ctx context.Context, req delivery.ResolveRequest) (*delivery.ResolvedStream, error) {
	if a == nil || a.mgr == nil {
		return nil, errors.New("插件服务未启用")
	}
	preferredMode := ""
	if req.Extra != nil {
		preferredMode = strings.TrimSpace(req.Extra["preferred_mode"])
	}
	resp, err := a.mgr.ResolveStream(ctx, req.ProviderID, pluginv2.ResolveStreamRequest{
		RemoteRef:     req.RemoteRef,
		ClientName:    req.ClientName,
		RemoteIP:      req.ClientIP,
		UserAgent:     strings.TrimSpace(req.UserAgent),
		PreferredMode: preferredMode,
	})
	if err != nil {
		return nil, err
	}
	var exp time.Time
	if resp.ExpiresAtUnix > 0 {
		exp = time.Unix(resp.ExpiresAtUnix, 0).UTC()
	}
	return &delivery.ResolvedStream{
		URL:       resp.URL,
		Headers:   resp.Headers,
		Mode:      resp.DeliveryMode,
		Kind:      resp.StreamKind,
		ExpiresAt: exp,
	}, nil
}

// CandidateResolverAdapter adapts Manager's ResolverPlugin slot to kernel.CandidateResolver.
type CandidateResolverAdapter struct {
	mgr *Manager
}

// NewCandidateResolverAdapter returns a kernel.CandidateResolver fanning out across running v2 Resolver plugins.
func NewCandidateResolverAdapter(mgr *Manager) *CandidateResolverAdapter {
	return &CandidateResolverAdapter{mgr: mgr}
}

func (a *CandidateResolverAdapter) ResolveCandidates(ctx context.Context, req kernel.ResolveRequest) ([]kernel.Candidate, error) {
	if a == nil || a.mgr == nil {
		return nil, errors.New("插件服务未启用")
	}
	resolvers, err := a.mgr.ListRunningByCapability(ctx, pluginv2.CapabilityResolver)
	if err != nil {
		return nil, err
	}
	if len(resolvers) == 0 {
		return nil, nil
	}

	v2Req := pluginv2.ResolveCandidatesRequest{
		WorkID: req.Work.ID,
		Kind:   string(req.Work.Kind),
		CanonicalKeys: pluginv2.CanonicalKeys{
			TMDB:    req.Work.CanonicalKeys.TMDB,
			IMDB:    req.Work.CanonicalKeys.IMDB,
			Douban:  req.Work.CanonicalKeys.Douban,
			Bangumi: req.Work.CanonicalKeys.Bangumi,
		},
		Title:         req.Work.Title,
		OriginalTitle: req.Work.OriginalTitle,
		Year:          int32(req.Work.Year),
		MaxResults:    20,
	}
	if req.SeasonNumber > 0 || req.EpisodeNumber > 0 {
		v2Req.EpisodeRange = &pluginv2.EpisodeRange{
			Season:       int32(req.SeasonNumber),
			EpisodeStart: int32(req.EpisodeNumber),
			EpisodeEnd:   int32(req.EpisodeNumber),
		}
	}

	// R-O1: bounded parallel fan-out; results are reassembled in resolver order.
	results, errs := fanOutRPC(ctx, len(resolvers), pluginFanoutConcurrency, pluginv2.DefaultRPCTimeout("ResolveCandidates"), func(callCtx context.Context, i int) ([]kernel.Candidate, error) {
		rp := resolvers[i]
		resp, err := a.mgr.ResolveCandidates(callCtx, rp.ID, v2Req)
		if err != nil {
			return nil, err
		}
		out := make([]kernel.Candidate, 0, len(resp.Candidates))
		for _, c := range resp.Candidates {
			extra := make(map[string]any, len(c.Extra)+2)
			for k, v := range c.Extra {
				extra[k] = v
			}
			if c.ReleaseGroup != "" {
				extra["release_group"] = c.ReleaseGroup
			}
			if c.Seeders > 0 {
				extra["seeders"] = c.Seeders
			}
			out = append(out, kernel.Candidate{
				CandidateID:      c.CandidateID,
				ResolverPluginID: rp.ID,
				Title:            c.Title,
				Resolution:       c.TechProfile.Resolution,
				Codec:            c.TechProfile.VideoCodec,
				HDR:              c.TechProfile.HDR,
				SubtitleTags:     append([]string(nil), c.TechProfile.SubtitleTags...),
				SizeBytes:        c.TechProfile.SizeBytes,
				Confidence:       c.Confidence,
				ResourceToken:    c.ResourceToken,
				ProviderHint:     c.ProviderHint,
				Extra:            extra,
			})
		}
		return out, nil
	})
	return mergeResolverResults(resolvers, results, errs, a.mgr.getRateBudget())
}

// Some plugins return only an HTTP status, without "Too Many Requests".
// Require status context so a resource ID containing 429 is not a denial.
var resolverHTTP429 = regexp.MustCompile(`(?i)(?:^|\b(?:http|status|upstream|desc)[ :=]+)429\b`)

func mergeResolverResults(resolvers []PluginRecord, results [][]kernel.Candidate, errs []error, budget *kernel.RateBudget) ([]kernel.Candidate, error) {
	var all []kernel.Candidate
	for _, candidates := range results {
		all = append(all, candidates...)
	}
	var lastErr error
	var limited *kernel.ProviderRateLimitError
	for i, rp := range resolvers {
		err := errs[i]
		if err == nil {
			continue
		}
		lastErr = err
		if !isRateLimitError(err) && !resolverHTTP429.MatchString(err.Error()) {
			continue
		}
		// Manager.allowRateBudget denied the call locally; never extend its cooldown.
		if strings.Contains(err.Error(), "rate limited, retry after") {
			continue
		}
		if len(all) == 0 && limited == nil {
			// Reconciler records the one error returned to it.
			limited = &kernel.ProviderRateLimitError{ProviderID: rp.ID, Err: err}
		} else if budget != nil {
			// Partial success or another resolver's error hides this denial.
			budget.RecordRateLimit(rp.ID, 0)
		}
	}
	if limited != nil {
		return nil, limited
	}
	if len(all) == 0 {
		return nil, lastErr
	}
	return all, nil
}

// TransferSubmitterAdapter adapts Manager's TransferPlugin slot to kernel.TransferSubmitter.
type TransferSubmitterAdapter struct {
	mgr *Manager
}

// NewTransferSubmitterAdapter returns a kernel.TransferSubmitter backed by running v2 Transfer plugins.
func NewTransferSubmitterAdapter(mgr *Manager) *TransferSubmitterAdapter {
	return &TransferSubmitterAdapter{mgr: mgr}
}

func (a *TransferSubmitterAdapter) SubmitTransfer(ctx context.Context, req kernel.TransferSubmitRequest) (*kernel.TransferSubmitResult, error) {
	if a == nil || a.mgr == nil {
		return nil, errors.New("插件服务未启用")
	}
	transferPlugins, err := a.mgr.ListRunningByCapability(ctx, pluginv2.CapabilityTransfer)
	if err != nil {
		return nil, err
	}
	if len(transferPlugins) == 0 {
		return nil, errors.New("当前没有运行中的下载或转存插件")
	}

	tokenScheme := pluginv2.ExtractResourceTokenScheme(req.Candidate.ResourceToken)
	compatible := make([]PluginRecord, 0, len(transferPlugins))
	for _, p := range transferPlugins {
		if pluginv2.SupportsTransferScheme(p.TransferSchemes, tokenScheme) {
			compatible = append(compatible, p)
		}
	}

	if explicitID := strings.TrimSpace(req.TargetProviderID); explicitID != "" {
		for _, p := range transferPlugins {
			if p.ID == explicitID && !pluginv2.SupportsTransferScheme(p.TransferSchemes, tokenScheme) {
				return nil, fmt.Errorf("指定的下载/转存插件 %q 不支持 %s 协议（仅支持: %s）", explicitID, tokenScheme, strings.Join(p.TransferSchemes, ", "))
			}
		}
	}
	if len(compatible) == 0 {
		return nil, fmt.Errorf("没有支持 %s 协议的运行中下载/转存插件", tokenScheme)
	}

	defaultID := a.mgr.DefaultTransferPluginID()
	pluginID := pickTransferPlugin(compatible, tokenScheme, req.TargetProviderID, req.Candidate.ProviderHint, req.Candidate.ResolverPluginID, defaultID)
	targetProvider := strings.TrimSpace(req.TargetProviderID)
	if targetProvider == "" {
		targetProvider = strings.TrimSpace(req.Candidate.ProviderHint)
	}
	if targetProvider == "" {
		targetProvider = pluginID
	}

	resp, err := a.mgr.SubmitTransfer(ctx, pluginID, pluginv2.SubmitTransferRequest{
		WorkID:           req.WorkID,
		ResourceToken:    req.Candidate.ResourceToken,
		TargetProviderID: targetProvider,
		TargetDir:        strings.TrimSpace(req.TargetDir),
		Title:            req.Candidate.Title,
		Options:          req.Options,
	})
	if err != nil {
		return nil, wrapRateLimitError(err)
	}
	return &kernel.TransferSubmitResult{
		TransferPluginID: pluginID,
		ExternalTaskID:   resp.TransferID,
		TargetProviderID: targetProvider,
	}, nil
}

func (a *TransferSubmitterAdapter) GetTransferStatus(ctx context.Context, transferPluginID, externalTaskID string) (*kernel.TransferStatusResult, error) {
	if a == nil || a.mgr == nil {
		return nil, errors.New("插件服务未启用")
	}
	resp, err := a.mgr.GetTransferStatus(ctx, transferPluginID, pluginv2.GetTransferStatusRequest{
		TransferID: externalTaskID,
	})
	if err != nil {
		return nil, wrapRateLimitError(err)
	}

	state, knownState := mapTransferState(resp.State)
	out := &kernel.TransferStatusResult{
		State:       state,
		ProgressPct: int(resp.ProgressPct),
	}
	if !knownState {
		// R-G09: unknown states must not hang polling as "running" forever.
		// Treat as a diagnostic failure and surface the raw state.
		out.State = kernel.AcqStateFailed
		out.ErrorDetail = fmt.Sprintf("unknown transfer state %q", resp.State)
		if a.mgr != nil && a.mgr.logger != nil {
			a.mgr.logger.Warn("unknown plugin transfer state treated as failed",
				"plugin_id", transferPluginID, "transfer_id", externalTaskID, "state", resp.State)
		}
	}
	if out.State == kernel.AcqStateFailed && out.ErrorDetail == "" {
		out.ErrorDetail = resp.Message
		if out.ErrorDetail == "" {
			out.ErrorDetail = resp.ErrorCode
		}
	}

	if out.State == kernel.AcqStateCompleted {
		topKind := normalizeStorageKind(resp.StorageKind)
		if len(resp.Artifacts) > 0 {
			out.Artifacts = make([]kernel.TransferArtifact, 0, len(resp.Artifacts))
			for _, art := range resp.Artifacts {
				artLocal := strings.TrimSpace(art.LocalPath)
				artRef := strings.TrimSpace(art.RemoteRef)
				if artRef == "" && artLocal != "" {
					artRef = artLocal
				}
				if artRef == "" {
					continue
				}
				artKind := topKind
				if strings.TrimSpace(art.StorageKind) != "" {
					artKind = normalizeStorageKind(art.StorageKind)
				} else if artLocal != "" {
					artKind = kernel.SourceKindLocal
				}

				label := strings.TrimSpace(art.Name)
				if label == "" && strings.TrimSpace(art.Path) != "" {
					label = path.Base(strings.TrimSpace(art.Path))
				}
				if label == "" && artLocal != "" {
					label = filepath.Base(artLocal)
				}
				if label == "" {
					label = artRef
				}
				season, episode := parseSeasonEpisode(label, art.Path, artRef)
				out.Artifacts = append(out.Artifacts, kernel.TransferArtifact{
					SourceKind:    artKind,
					RemoteRef:     artRef,
					LocalPath:     artLocal,
					Label:         label,
					SeasonNumber:  season,
					EpisodeNumber: episode,
					TechProfile:   mapTechProfile(art.TechProfile, art.SizeBytes),
				})
			}
		}

		topLocal := strings.TrimSpace(resp.LocalPath)
		ref := strings.TrimSpace(resp.RemoteRef)
		var tp kernel.TechProfile
		if len(resp.Artifacts) > 0 {
			art := resp.Artifacts[0]
			if ref == "" {
				ref = strings.TrimSpace(art.RemoteRef)
			}
			if topLocal == "" {
				topLocal = strings.TrimSpace(art.LocalPath)
			}
			tp = mapTechProfile(art.TechProfile, art.SizeBytes)
		}
		if ref == "" && topLocal != "" {
			ref = topLocal
		}
		if ref != "" || topLocal != "" {
			providerID := strings.TrimSpace(resp.TargetProviderID)
			if providerID == "" {
				providerID = transferPluginID
			}
			assetKind := topKind
			if assetKind == "" || (topKind == kernel.SourceKindVirtual && topLocal != "") {
				if topLocal != "" {
					assetKind = kernel.SourceKindLocal
				} else {
					assetKind = kernel.SourceKindVirtual
				}
			}
			filePath := topLocal
			if assetKind != kernel.SourceKindLocal {
				filePath = fmt.Sprintf("virtual://%s/%s", providerID, strings.TrimLeft(ref, "/"))
			}
			out.MountedAsset = &kernel.TransferMountedAsset{
				ProviderID:  providerID,
				SourceKind:  assetKind,
				RemoteRef:   ref,
				FilePath:    filePath,
				TechProfile: tp,
				Priority:    100,
			}
		}
	}
	return out, nil
}

func normalizeStorageKind(raw string) kernel.SourceKind {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case pluginv2.StorageKindLocal:
		return kernel.SourceKindLocal
	default:
		return kernel.SourceKindVirtual
	}
}

func (a *TransferSubmitterAdapter) CancelTransfer(ctx context.Context, transferPluginID, externalTaskID string) error {
	if a == nil || a.mgr == nil {
		return errors.New("插件服务未启用")
	}
	_, err := a.mgr.CancelTransfer(ctx, transferPluginID, pluginv2.CancelTransferRequest{
		TransferID: externalTaskID,
	})
	return err
}

func pickTransferPlugin(compatible []PluginRecord, tokenScheme string, preferred ...string) string {
	for _, cand := range preferred {
		cand = strings.TrimSpace(cand)
		if cand == "" {
			continue
		}
		for _, p := range compatible {
			if p.ID == cand {
				return p.ID
			}
		}
	}
	// Prefer a plugin that explicitly declares support for tokenScheme over a legacy wildcard plugin.
	if tokenScheme != "" {
		for _, p := range compatible {
			if len(p.TransferSchemes) > 0 && pluginv2.SupportsTransferScheme(p.TransferSchemes, tokenScheme) {
				return p.ID
			}
		}
	}
	return compatible[0].ID
}

func mapTransferState(st string) (kernel.AcquisitionState, bool) {
	switch strings.ToLower(strings.TrimSpace(st)) {
	case pluginv2.TransferStateQueued:
		return kernel.AcqStatePending, true
	case pluginv2.TransferStateRunning:
		return kernel.AcqStateRunning, true
	case pluginv2.TransferStateCompleted:
		return kernel.AcqStateCompleted, true
	case pluginv2.TransferStateCanceled, "cancelled":
		return kernel.AcqStateCancelled, true
	case pluginv2.TransferStateFailed:
		return kernel.AcqStateFailed, true
	default:
		return kernel.AcqStateFailed, false
	}
}

func mapTechProfile(tp *pluginv2.TechProfile, fallbackSize int64) kernel.TechProfile {
	out := kernel.TechProfile{
		SizeBytes: fallbackSize,
	}
	if tp == nil {
		return out
	}
	out.Container = tp.Container
	out.VideoCodec = tp.VideoCodec
	out.AudioCodec = tp.AudioCodec
	out.Resolution = tp.Resolution
	out.HDR = tp.HDR
	out.SubtitleTags = append([]string(nil), tp.SubtitleTags...)
	if tp.SizeBytes > 0 {
		out.SizeBytes = tp.SizeBytes
	}
	if tp.DurationSec > 0 {
		out.RuntimeTicks = tp.DurationSec * 10_000_000
	}
	return out
}

// CatalogProviderAdapter adapts Manager's CatalogPlugin slot to discover.ExternalCatalogProvider.
type CatalogProviderAdapter struct {
	mgr *Manager
}

// NewCatalogProviderAdapter returns a discover.ExternalCatalogProvider backed by running v2 Catalog plugins.
func NewCatalogProviderAdapter(mgr *Manager) *CatalogProviderAdapter {
	return &CatalogProviderAdapter{mgr: mgr}
}

func (a *CatalogProviderAdapter) ListPluginFeeds(ctx context.Context) ([]discover.ExternalFeedSection, error) {
	if a == nil || a.mgr == nil {
		return nil, nil
	}
	plugins, err := a.mgr.ListRunningByCapability(ctx, pluginv2.CapabilityCatalog)
	if err != nil {
		return nil, err
	}
	if len(plugins) == 0 {
		return nil, nil
	}

	// R-O1: fan out per plugin with bounded concurrency, keep plugin order stable.
	results, errs := fanOutRPC(ctx, len(plugins), pluginFanoutConcurrency, pluginv2.DefaultRPCTimeout("ListFeed"), func(callCtx context.Context, i int) ([]discover.ExternalFeedSection, error) {
		return a.listPluginFeedsFor(callCtx, plugins[i])
	})
	var (
		sections []discover.ExternalFeedSection
		lastErr  error
	)
	for i := range plugins {
		// Keep partial sections even when a plugin reports an error on another feed.
		sections = append(sections, results[i]...)
		if errs[i] != nil {
			lastErr = errs[i]
		}
	}
	if len(sections) == 0 && lastErr != nil {
		return nil, lastErr
	}
	return sections, nil
}

// listPluginFeedsFor fetches all configured feeds of a single Catalog plugin.
func (a *CatalogProviderAdapter) listPluginFeedsFor(ctx context.Context, p PluginRecord) ([]discover.ExternalFeedSection, error) {
	feedIDs := a.resolvePluginFeedIDs(ctx, p)
	seenFeed := make(map[string]bool, len(feedIDs))
	var (
		sections []discover.ExternalFeedSection
		lastErr  error
	)
	for _, requestedFeed := range feedIDs {
		resp, lErr := a.mgr.ListFeed(ctx, p.ID, pluginv2.ListFeedRequest{
			FeedID:   requestedFeed,
			Page:     1,
			PageSize: 20,
		})
		if (lErr != nil || len(resp.Items) == 0) && requestedFeed == "" {
			// Graceful fallback for plugins that require an explicit default feed name.
			resp, lErr = a.mgr.ListFeed(ctx, p.ID, pluginv2.ListFeedRequest{
				FeedID:   "trending",
				Page:     1,
				PageSize: 20,
			})
		}
		if lErr != nil {
			lastErr = lErr
			continue
		}
		if len(resp.Items) == 0 {
			continue
		}
		feedID := strings.TrimSpace(resp.FeedID)
		if feedID == "" {
			feedID = strings.TrimSpace(requestedFeed)
		}
		if feedID == "" {
			feedID = "default"
		}
		if seenFeed[feedID] {
			continue
		}
		seenFeed[feedID] = true

		items := make([]discover.ExternalCatalogItem, 0, len(resp.Items))
		for _, wc := range resp.Items {
			items = append(items, mapWorkCandidateToExternalItem(p, wc))
		}
		title := strings.TrimSpace(resp.Title)
		if title == "" {
			title = p.Name
		}
		sections = append(sections, discover.ExternalFeedSection{
			PluginID:   p.ID,
			PluginName: p.Name,
			FeedID:     feedID,
			Title:      title,
			MediaType:  "all",
			Items:      items,
		})
	}
	return sections, lastErr
}

func (a *CatalogProviderAdapter) resolvePluginFeedIDs(ctx context.Context, p PluginRecord) []string {
	cfg, err := a.mgr.GetMaskedConfig(ctx, p.ID)
	if err == nil {
		for _, key := range []string{"feed_ids", "feeds"} {
			if raw := strings.TrimSpace(cfg[key]); raw != "" && raw != "******" {
				var ids []string
				for _, part := range strings.Split(raw, ",") {
					if id := strings.TrimSpace(part); id != "" {
						ids = append(ids, id)
					}
				}
				if len(ids) > 0 {
					return ids
				}
			}
		}
	}
	return []string{""}
}

// GetPluginWorkDetail fetches detailed catalog metadata for a work from a specific running CatalogPlugin.
func (a *CatalogProviderAdapter) GetPluginWorkDetail(ctx context.Context, pluginID, mediaType, externalID string) (*discover.ExternalCatalogItem, error) {
	if a == nil || a.mgr == nil {
		return nil, errors.New("插件服务未启用")
	}
	pluginID = strings.TrimSpace(pluginID)
	externalID = strings.TrimSpace(externalID)
	if pluginID == "" || externalID == "" {
		return nil, errors.New("缺少插件 ID 或外部条目 ID")
	}
	rec, err := a.mgr.GetPlugin(ctx, pluginID)
	if err != nil {
		return nil, err
	}
	kind := ""
	switch strings.ToLower(strings.TrimSpace(mediaType)) {
	case "movie":
		kind = "movie"
	case "tv", "series":
		kind = "series"
	}
	resp, err := a.mgr.GetWorkDetail(ctx, pluginID, pluginv2.GetWorkDetailRequest{
		CanonicalKeys: canonicalKeysFromExternalID(externalID),
		Kind:          kind,
	})
	if err != nil {
		return nil, wrapRateLimitError(err)
	}
	item := mapWorkCandidateToExternalItem(*rec, resp.Work)
	return &item, nil
}

func canonicalKeysFromExternalID(externalID string) pluginv2.CanonicalKeys {
	id := strings.TrimSpace(externalID)
	lower := strings.ToLower(id)
	keys := pluginv2.CanonicalKeys{
		Extra: map[string]string{"external_id": id},
	}
	switch {
	case strings.HasPrefix(lower, "tmdb:"):
		parts := strings.Split(id, ":")
		keys.TMDB = strings.TrimSpace(parts[len(parts)-1])
	case strings.HasPrefix(lower, "douban:"):
		parts := strings.Split(id, ":")
		keys.Douban = strings.TrimSpace(parts[len(parts)-1])
	case strings.HasPrefix(lower, "bangumi:"):
		parts := strings.Split(id, ":")
		keys.Bangumi = strings.TrimSpace(parts[len(parts)-1])
	case strings.HasPrefix(lower, "imdb:"):
		parts := strings.Split(id, ":")
		keys.IMDB = strings.TrimSpace(parts[len(parts)-1])
	case strings.HasPrefix(lower, "tt"):
		keys.IMDB = id
	case strings.HasPrefix(lower, "plugin:"):
		// Plugin-scoped slug/canonical key: passed via Extra["external_id"].
	default:
		// R-G09: opaque/unknown external IDs must NOT be written into every
		// external site's canonical key slot (caused cross-site mismatches).
		// Keep the raw id only in Extra["external_id"].
	}
	return keys
}

func (a *CatalogProviderAdapter) SearchPluginCatalog(ctx context.Context, query, mediaType string, page int) ([]discover.ExternalCatalogItem, error) {
	if a == nil || a.mgr == nil {
		return nil, nil
	}
	q := strings.TrimSpace(query)
	if q == "" {
		return nil, nil
	}
	plugins, err := a.mgr.ListRunningByCapability(ctx, pluginv2.CapabilityCatalog)
	if err != nil {
		return nil, err
	}
	if len(plugins) == 0 {
		return nil, nil
	}

	kind := ""
	switch strings.ToLower(strings.TrimSpace(mediaType)) {
	case "movie":
		kind = "movie"
	case "tv", "series":
		kind = "series"
	}
	if page < 1 {
		page = 1
	}

	// R-O1: bounded parallel search, reassembled in plugin list order.
	results, errs := fanOutRPC(ctx, len(plugins), pluginFanoutConcurrency, pluginv2.DefaultRPCTimeout("SearchCatalog"), func(callCtx context.Context, i int) ([]discover.ExternalCatalogItem, error) {
		p := plugins[i]
		resp, sErr := a.mgr.SearchCatalog(callCtx, p.ID, pluginv2.SearchCatalogRequest{
			Query:    q,
			Kind:     kind,
			Page:     int32(page),
			PageSize: 20,
		})
		if sErr != nil {
			return nil, sErr
		}
		out := make([]discover.ExternalCatalogItem, 0, len(resp.Items))
		for _, wc := range resp.Items {
			out = append(out, mapWorkCandidateToExternalItem(p, wc))
		}
		return out, nil
	})
	var (
		all     []discover.ExternalCatalogItem
		lastErr error
	)
	for i := range plugins {
		if errs[i] != nil {
			lastErr = errs[i]
			continue
		}
		all = append(all, results[i]...)
	}
	if len(all) == 0 && lastErr != nil {
		return nil, wrapRateLimitError(lastErr)
	}
	return all, nil
}

func mapWorkCandidateToExternalItem(p PluginRecord, wc pluginv2.WorkCandidate) discover.ExternalCatalogItem {
	mt := "movie"
	if strings.EqualFold(wc.Kind, "series") || strings.EqualFold(wc.Kind, "tv") ||
		strings.EqualFold(wc.Kind, "season") || strings.EqualFold(wc.Kind, "episode") {
		mt = "tv"
	}
	return discover.ExternalCatalogItem{
		PluginID:      p.ID,
		PluginName:    p.Name,
		MediaType:     mt,
		TMDBID:        strings.TrimSpace(wc.CanonicalKeys.TMDB),
		IMDBID:        strings.TrimSpace(wc.CanonicalKeys.IMDB),
		DoubanID:      strings.TrimSpace(wc.CanonicalKeys.Douban),
		BangumiID:     strings.TrimSpace(wc.CanonicalKeys.Bangumi),
		Title:         strings.TrimSpace(wc.Title),
		OriginalTitle: strings.TrimSpace(wc.OriginalTitle),
		Year:          int(wc.Year),
		Overview:      strings.TrimSpace(wc.Overview),
		Genres:        append([]string(nil), wc.Genres...),
		Rating:        wc.Rating,
		PosterURL:     strings.TrimSpace(wc.PosterURL),
		BackdropURL:   strings.TrimSpace(wc.BackdropURL),
	}
}

var seasonEpisodeRe = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])s(\d{1,2})e(\d{1,3})(?:[^0-9]|$)`)

func parseSeasonEpisode(candidates ...string) (int, int) {
	for _, s := range candidates {
		if m := seasonEpisodeRe.FindStringSubmatch(s); len(m) == 3 {
			season, err1 := strconv.Atoi(m[1])
			ep, err2 := strconv.Atoi(m[2])
			if err1 == nil && err2 == nil {
				return season, ep
			}
		}
	}
	return 0, 0
}

func isRateLimitError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, kernel.ErrRateLimited) {
		return true
	}
	if st, ok := status.FromError(err); ok && st.Code() == codes.ResourceExhausted {
		return true
	}
	// R-G05: structured risk-control/rate-limit tokens only. Bare numeric
	// substrings like "403" caused false positives on IDs/URLs/messages.
	lower := strings.ToLower(err.Error())
	for _, token := range []string{
		"resourceexhausted",
		"too many requests",
		"rate limit",
		"rate_limit",
		"ratelimit",
		"quota exceeded",
		"quota_exceeded",
		"risk_control",
		"risk-control",
		"captcha",
		"验证码",
		"限流",
		"风控",
		"请求过于频繁",
		"操作频繁",
		"请求频繁",
	} {
		if strings.Contains(lower, token) {
			return true
		}
	}
	return false
}

func wrapRateLimitError(err error) error {
	if err == nil || errors.Is(err, kernel.ErrRateLimited) {
		return err
	}
	if isRateLimitError(err) {
		return fmt.Errorf("%w: %v", kernel.ErrRateLimited, err)
	}
	return err
}
