//go:build linux

package pluginmgr

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"yijie/internal/delivery"
	"yijie/internal/discover"
	"yijie/internal/kernel"
	"yijie/sdk/pluginv2"
)

// Compile-time interface conformance assertions.
var (
	_ delivery.StreamResolver          = (*StreamResolverAdapter)(nil)
	_ kernel.CandidateResolver         = (*CandidateResolverAdapter)(nil)
	_ kernel.TransferSubmitter         = (*TransferSubmitterAdapter)(nil)
	_ discover.ExternalCatalogProvider = (*CatalogProviderAdapter)(nil)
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
		return nil, errors.New("plugin manager unavailable")
	}
	resp, err := a.mgr.ResolveStream(ctx, req.ProviderID, pluginv2.ResolveStreamRequest{
		RemoteRef:  req.RemoteRef,
		ClientName: req.ClientName,
		RemoteIP:   req.ClientIP,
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
		return nil, errors.New("plugin manager unavailable")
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

	var (
		all     []kernel.Candidate
		lastErr error
	)
	for _, rp := range resolvers {
		resp, err := a.mgr.ResolveCandidates(ctx, rp.ID, v2Req)
		if err != nil {
			lastErr = err
			continue
		}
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
			all = append(all, kernel.Candidate{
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
	}
	if len(all) == 0 && lastErr != nil {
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
		return nil, errors.New("plugin manager unavailable")
	}
	transferPlugins, err := a.mgr.ListRunningByCapability(ctx, pluginv2.CapabilityTransfer)
	if err != nil {
		return nil, err
	}
	if len(transferPlugins) == 0 {
		return nil, errors.New("no running transfer-capable v2 plugin available")
	}

	pluginID := pickTransferPlugin(transferPlugins, req.TargetProviderID, req.Candidate.ProviderHint, req.Candidate.ResolverPluginID)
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
		Title:            req.Candidate.Title,
	})
	if err != nil {
		return nil, err
	}
	return &kernel.TransferSubmitResult{
		TransferPluginID: pluginID,
		ExternalTaskID:   resp.TransferID,
		TargetProviderID: targetProvider,
	}, nil
}

func (a *TransferSubmitterAdapter) GetTransferStatus(ctx context.Context, transferPluginID, externalTaskID string) (*kernel.TransferStatusResult, error) {
	if a == nil || a.mgr == nil {
		return nil, errors.New("plugin manager unavailable")
	}
	resp, err := a.mgr.GetTransferStatus(ctx, transferPluginID, pluginv2.GetTransferStatusRequest{
		TransferID: externalTaskID,
	})
	if err != nil {
		return nil, err
	}

	out := &kernel.TransferStatusResult{
		State:       mapTransferState(resp.State),
		ProgressPct: int(resp.ProgressPct),
	}
	if out.State == kernel.AcqStateFailed {
		out.ErrorDetail = resp.Message
		if out.ErrorDetail == "" {
			out.ErrorDetail = resp.ErrorCode
		}
	}

	if out.State == kernel.AcqStateCompleted {
		ref := strings.TrimSpace(resp.RemoteRef)
		var tp kernel.TechProfile
		if len(resp.Artifacts) > 0 {
			art := resp.Artifacts[0]
			if ref == "" {
				ref = strings.TrimSpace(art.RemoteRef)
			}
			tp = mapTechProfile(art.TechProfile, art.SizeBytes)
		}
		if ref != "" {
			providerID := strings.TrimSpace(resp.TargetProviderID)
			if providerID == "" {
				providerID = transferPluginID
			}
			out.MountedAsset = &kernel.TransferMountedAsset{
				ProviderID:  providerID,
				SourceKind:  kernel.SourceKindVirtual,
				RemoteRef:   ref,
				FilePath:    fmt.Sprintf("virtual://%s/%s", providerID, strings.TrimLeft(ref, "/")),
				TechProfile: tp,
				Priority:    100,
			}
		}
	}
	return out, nil
}

func (a *TransferSubmitterAdapter) CancelTransfer(ctx context.Context, transferPluginID, externalTaskID string) error {
	if a == nil || a.mgr == nil {
		return errors.New("plugin manager unavailable")
	}
	_, err := a.mgr.CancelTransfer(ctx, transferPluginID, pluginv2.CancelTransferRequest{
		TransferID: externalTaskID,
	})
	return err
}

func pickTransferPlugin(running []PluginRecord, preferred ...string) string {
	for _, cand := range preferred {
		cand = strings.TrimSpace(cand)
		if cand == "" {
			continue
		}
		for _, p := range running {
			if p.ID == cand {
				return p.ID
			}
		}
	}
	return running[0].ID
}

func mapTransferState(st string) kernel.AcquisitionState {
	switch strings.ToLower(strings.TrimSpace(st)) {
	case pluginv2.TransferStateQueued:
		return kernel.AcqStatePending
	case pluginv2.TransferStateRunning:
		return kernel.AcqStateRunning
	case pluginv2.TransferStateCompleted:
		return kernel.AcqStateCompleted
	case pluginv2.TransferStateCanceled, "cancelled":
		return kernel.AcqStateCancelled
	case pluginv2.TransferStateFailed:
		return kernel.AcqStateFailed
	default:
		return kernel.AcqStateRunning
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

	var (
		sections []discover.ExternalFeedSection
		lastErr  error
	)
	for _, p := range plugins {
		resp, lErr := a.mgr.ListFeed(ctx, p.ID, pluginv2.ListFeedRequest{
			FeedID:   "trending",
			Page:     1,
			PageSize: 20,
		})
		if lErr != nil {
			lastErr = lErr
			continue
		}
		if len(resp.Items) == 0 {
			continue
		}
		items := make([]discover.ExternalCatalogItem, 0, len(resp.Items))
		for _, wc := range resp.Items {
			items = append(items, mapWorkCandidateToExternalItem(p, wc))
		}
		feedID := strings.TrimSpace(resp.FeedID)
		if feedID == "" {
			feedID = "trending"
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
	if len(sections) == 0 && lastErr != nil {
		return nil, lastErr
	}
	return sections, nil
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

	var (
		all     []discover.ExternalCatalogItem
		lastErr error
	)
	for _, p := range plugins {
		resp, sErr := a.mgr.SearchCatalog(ctx, p.ID, pluginv2.SearchCatalogRequest{
			Query:    q,
			Kind:     kind,
			Page:     int32(page),
			PageSize: 20,
		})
		if sErr != nil {
			lastErr = sErr
			continue
		}
		for _, wc := range resp.Items {
			all = append(all, mapWorkCandidateToExternalItem(p, wc))
		}
	}
	if len(all) == 0 && lastErr != nil {
		return nil, lastErr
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
