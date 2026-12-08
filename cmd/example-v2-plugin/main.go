package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"yijie/sdk/pluginv2"
)

var exampleV2Manifest = pluginv2.Manifest{
	ID:              "example-v2",
	Name:            "YiJie v2 Four-Slot Reference Plugin",
	Version:         "2.0.0",
	ContractVersion: pluginv2.ContractVersion,
	Entrypoint:      "example-v2-plugin",
	Description:     "Reference yijie.plugin.v2 plugin implementing Catalog, Storage, Resolver, and Transfer slots with deterministic fixtures.",
	Capabilities: []string{
		pluginv2.CapabilityCatalog,
		pluginv2.CapabilityStorage,
		pluginv2.CapabilityResolver,
		pluginv2.CapabilityTransfer,
	},
	ConfigSchema: []pluginv2.ConfigField{
		{Key: "base_url", Label: "Stream Base URL", Type: "string", Required: false, Default: "http://127.0.0.1:18080"},
		{Key: "fixture_dir", Label: "Local Fixture Directory", Type: "dir", Required: false, Description: "Optional directory of local media fixtures exposed via StoragePlugin"},
		{Key: "delivery_mode", Label: "Preferred Delivery Mode", Type: "select", Required: false, Default: pluginv2.DeliveryModeRedirect, Options: []string{pluginv2.DeliveryModeRedirect, pluginv2.DeliveryModeProxy}},
		{Key: "api_token", Label: "API Token", Type: "secret", Required: false},
		{Key: "instant_complete", Label: "Complete Transfers Immediately", Type: "bool", Required: false, Default: "false"},
	},
	Permissions: pluginv2.Permissions{
		NetworkDomains: []string{"127.0.0.1", "localhost", "media.example.invalid"},
		ReadPaths:      []string{"/tmp", "/media"},
		WritePaths:     []string{"/tmp", "/media"},
		ResourceLimits: &pluginv2.ResourceLimits{
			MaxMemoryMB:  128,
			MaxCPUMilli:  500,
			MaxOpenFiles: 128,
			MaxPids:      32,
		},
	},
	Sandbox: &pluginv2.SandboxMeta{
		RequireOutboundProxy: true,
	},
}

type fixtureCatalogItem struct {
	work       pluginv2.WorkCandidate
	episodes   []pluginv2.EpisodeSummary
	feeds      []string
	candidates []pluginv2.ResourceCandidate
}

type transferJob struct {
	id               string
	workID           string
	resourceToken    string
	targetProviderID string
	targetDir        string
	title            string
	state            string
	progressPct      float64
	message          string
	polls            int
	remoteRef        string
	artifacts        []pluginv2.BoundArtifact
	profile          pluginv2.TechProfile
}

// ExampleV2Plugin implements CorePlugin plus all four orthogonal v2 slots.
type ExampleV2Plugin struct {
	mu      sync.RWMutex
	perms   pluginv2.Permissions
	cfg     map[string]string
	catalog []fixtureCatalogItem
	entries map[string]pluginv2.StorageEntry // keyed by remote_ref
	changes []pluginv2.StorageChange
	tasks   map[string]*transferJob
	taskSeq int
	now     func() time.Time
}

func NewExampleV2Plugin() *ExampleV2Plugin {
	return NewExampleV2PluginWithPermissions(exampleV2Manifest.Permissions)
}

func NewExampleV2PluginWithPermissions(perms pluginv2.Permissions) *ExampleV2Plugin {
	p := &ExampleV2Plugin{
		perms:   perms,
		cfg:     make(map[string]string),
		catalog: seedCatalogFixtures(),
		entries: make(map[string]pluginv2.StorageEntry),
		tasks:   make(map[string]*transferJob),
		now:     func() time.Time { return time.Now().UTC() },
	}
	p.seedStorageLocked()
	return p
}

func seedCatalogFixtures() []fixtureCatalogItem {
	return []fixtureCatalogItem{
		{
			work: pluginv2.WorkCandidate{
				Kind: "movie",
				CanonicalKeys: pluginv2.CanonicalKeys{
					TMDB:   "438631",
					IMDB:   "tt1160419",
					Douban: "3001114",
				},
				Title:         "Dune",
				OriginalTitle: "Dune: Part One",
				Year:          2021,
				Overview:      "Paul Atreides leads nomadic tribes in a struggle for the desert planet Arrakis.",
				Rating:        8.0,
				Genres:        []string{"Sci-Fi", "Adventure"},
			},
			feeds: []string{"trending", "popular_movies"},
			candidates: []pluginv2.ResourceCandidate{
				{
					CandidateID:   "cand-dune-2021-4k-dv",
					Title:         "Dune.2021.2160p.UHD.BluRay.REMUX.DV.HDR10.Atmos.HEVC.mkv",
					ResourceToken: "tok:dune-2021:2160p-dv",
					ProviderHint:  "example-v2",
					TechProfile: pluginv2.TechProfile{
						Resolution:   "2160p",
						VideoCodec:   "hevc",
						HDR:          "dv",
						AudioCodec:   "atmos",
						SubtitleTags: []string{"zh-Hans", "zh-Hant", "en"},
						SourceType:   "remux",
						Container:    "mkv",
						SizeBytes:    45097156608,
						DurationSec:  9330,
					},
					Confidence:   0.96,
					Seeders:      128,
					ReleaseGroup: "YiJieRef",
				},
				{
					CandidateID:   "cand-dune-2021-1080p",
					Title:         "Dune.2021.1080p.WEB-DL.H264.AAC.mp4",
					ResourceToken: "tok:dune-2021:1080p",
					ProviderHint:  "example-v2",
					TechProfile: pluginv2.TechProfile{
						Resolution:   "1080p",
						VideoCodec:   "h264",
						HDR:          "sdr",
						AudioCodec:   "aac",
						SubtitleTags: []string{"zh-Hans", "en"},
						SourceType:   "web-dl",
						Container:    "mp4",
						SizeBytes:    8589934592,
						DurationSec:  9330,
					},
					Confidence:   0.88,
					Seeders:      64,
					ReleaseGroup: "YiJieRef",
				},
			},
		},
		{
			work: pluginv2.WorkCandidate{
				Kind: "movie",
				CanonicalKeys: pluginv2.CanonicalKeys{
					TMDB:   "872585",
					IMDB:   "tt15398776",
					Douban: "35593344",
				},
				Title:         "Oppenheimer",
				OriginalTitle: "Oppenheimer",
				Year:          2023,
				Overview:      "The story of J. Robert Oppenheimer and the Manhattan Project.",
				Rating:        8.3,
				Genres:        []string{"Drama", "History"},
			},
			feeds: []string{"trending", "popular_movies"},
			candidates: []pluginv2.ResourceCandidate{
				{
					CandidateID:   "cand-opp-2023-4k-hdr10",
					Title:         "Oppenheimer.2023.2160p.BluRay.HDR10.TrueHD.HEVC.mkv",
					ResourceToken: "tok:oppenheimer-2023:2160p-hdr10",
					ProviderHint:  "example-v2",
					TechProfile: pluginv2.TechProfile{
						Resolution:   "2160p",
						VideoCodec:   "hevc",
						HDR:          "hdr10",
						AudioCodec:   "truehd",
						SubtitleTags: []string{"zh-Hans", "en"},
						SourceType:   "bluray",
						Container:    "mkv",
						SizeBytes:    38654705664,
						DurationSec:  10800,
					},
					Confidence:   0.95,
					Seeders:      96,
					ReleaseGroup: "YiJieRef",
				},
			},
		},
		{
			work: pluginv2.WorkCandidate{
				Kind: "series",
				CanonicalKeys: pluginv2.CanonicalKeys{
					TMDB:   "83867",
					IMDB:   "tt9253284",
					Douban: "30377957",
				},
				Title:         "Andor",
				OriginalTitle: "Andor",
				Year:          2022,
				Overview:      "Cassian Andor embarks on a path that is destined to turn him into a rebel hero.",
				Rating:        8.4,
				Genres:        []string{"Sci-Fi", "Thriller"},
				SeasonCount:   1,
				EpisodeCount:  3,
			},
			episodes: []pluginv2.EpisodeSummary{
				{SeasonNumber: 1, EpisodeNumber: 1, Title: "Kassa", AirDate: "2022-09-21", RuntimeSec: 2520},
				{SeasonNumber: 1, EpisodeNumber: 2, Title: "That Would Be Me", AirDate: "2022-09-21", RuntimeSec: 2280},
				{SeasonNumber: 1, EpisodeNumber: 3, Title: "Reckoning", AirDate: "2022-09-21", RuntimeSec: 2640},
			},
			feeds: []string{"trending", "popular_series"},
			candidates: []pluginv2.ResourceCandidate{
				{
					CandidateID:   "cand-andor-s01-4k",
					Title:         "Andor.S01E01-E03.2160p.WEB-DL.DV.Atmos.HEVC.mkv",
					ResourceToken: "tok:andor-s01:2160p-dv",
					ProviderHint:  "example-v2",
					TechProfile: pluginv2.TechProfile{
						Resolution:   "2160p",
						VideoCodec:   "hevc",
						HDR:          "dv",
						AudioCodec:   "atmos",
						SubtitleTags: []string{"zh-Hans", "zh-Hant", "en"},
						SourceType:   "web-dl",
						Container:    "mkv",
						SizeBytes:    19327352832,
						DurationSec:  7440,
					},
					Confidence:   0.94,
					Seeders:      80,
					ReleaseGroup: "YiJieRef",
				},
			},
		},
	}
}

func (p *ExampleV2Plugin) seedStorageLocked() {
	baseline := pluginv2.StorageEntry{
		RemoteRef:    "exv2/movies/Library.Sample.2024.1080p.mkv",
		Path:         "/movies",
		Name:         "Library.Sample.2024.1080p.mkv",
		IsDir:        false,
		SizeBytes:    2147483648,
		ModifiedUnix: 1700000000,
		MimeType:     "video/x-matroska",
		TechProfile: &pluginv2.TechProfile{
			Resolution: "1080p",
			VideoCodec: "hevc",
			HDR:        "sdr",
			Container:  "mkv",
			SizeBytes:  2147483648,
		},
	}
	p.entries[baseline.RemoteRef] = baseline
}

// -----------------------------------------------------------------------------
// CorePlugin
// -----------------------------------------------------------------------------

func (p *ExampleV2Plugin) Configure(_ context.Context, cfg map[string]string) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.cfg = make(map[string]string, len(cfg))
	for k, v := range cfg {
		p.cfg[k] = v
	}

	if dir := strings.TrimSpace(p.cfg["fixture_dir"]); dir != "" {
		if err := pluginv2.CheckPathPermission(p.perms, dir, false); err != nil {
			return fmt.Errorf("fixture_dir permission denied: %w", err)
		}
		if err := p.loadLocalFixturesLocked(dir); err != nil {
			return err
		}
	}
	return nil
}

func (p *ExampleV2Plugin) loadLocalFixturesLocked(dir string) error {
	items, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("read fixture_dir: %w", err)
	}
	for _, it := range items {
		if it.IsDir() {
			continue
		}
		info, err := it.Info()
		if err != nil {
			continue
		}
		name := it.Name()
		ref := "exv2/fixtures/" + name
		p.entries[ref] = pluginv2.StorageEntry{
			RemoteRef:    ref,
			Path:         "/fixtures",
			Name:         name,
			IsDir:        false,
			SizeBytes:    info.Size(),
			ModifiedUnix: info.ModTime().UTC().Unix(),
			MimeType:     mimeTypeForName(name),
		}
	}
	return nil
}

func (p *ExampleV2Plugin) Health(_ context.Context) (*pluginv2.HealthResponse, error) {
	if err := p.checkAuth(); err != nil {
		return &pluginv2.HealthResponse{Healthy: false, Message: err.Error()}, nil
	}
	return &pluginv2.HealthResponse{Healthy: true, Message: "example-v2-ready"}, nil
}

func (p *ExampleV2Plugin) checkAuth() error {
	p.mu.RLock()
	tok := strings.TrimSpace(p.cfg["api_token"])
	p.mu.RUnlock()
	if strings.EqualFold(tok, "invalid") {
		return errors.New("unauthorized: api_token rejected")
	}
	return nil
}

// -----------------------------------------------------------------------------
// CatalogPlugin
// -----------------------------------------------------------------------------

func (p *ExampleV2Plugin) SearchCatalog(ctx context.Context, req pluginv2.SearchCatalogRequest) (*pluginv2.SearchCatalogResponse, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := p.checkAuth(); err != nil {
		return nil, err
	}
	q := strings.ToLower(strings.TrimSpace(req.Query))
	kind := strings.ToLower(strings.TrimSpace(req.Kind))

	var matched []pluginv2.WorkCandidate
	for _, item := range p.catalog {
		if kind != "" && strings.ToLower(item.work.Kind) != kind {
			continue
		}
		if req.Year > 0 && item.work.Year != req.Year {
			continue
		}
		if q == "" ||
			strings.Contains(strings.ToLower(item.work.Title), q) ||
			strings.Contains(strings.ToLower(item.work.OriginalTitle), q) ||
			strings.EqualFold(item.work.CanonicalKeys.TMDB, q) ||
			strings.EqualFold(item.work.CanonicalKeys.IMDB, q) {
			matched = append(matched, item.work)
		}
	}
	page, pageSize := normalizePagination(req.Page, req.PageSize, 20)
	sliced, hasMore := sliceWorkCandidates(matched, page, pageSize)
	return &pluginv2.SearchCatalogResponse{
		Items:   sliced,
		Total:   int32(len(matched)),
		HasMore: hasMore,
	}, nil
}

func (p *ExampleV2Plugin) GetWorkDetail(ctx context.Context, req pluginv2.GetWorkDetailRequest) (*pluginv2.GetWorkDetailResponse, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := p.checkAuth(); err != nil {
		return nil, err
	}
	for _, item := range p.catalog {
		if matchCanonicalKeys(item.work.CanonicalKeys, req.CanonicalKeys) {
			return &pluginv2.GetWorkDetailResponse{
				Work:     item.work,
				Episodes: append([]pluginv2.EpisodeSummary(nil), item.episodes...),
			}, nil
		}
	}
	return nil, fmt.Errorf("work not found for canonical keys %+v", req.CanonicalKeys)
}

func (p *ExampleV2Plugin) ListFeed(ctx context.Context, req pluginv2.ListFeedRequest) (*pluginv2.ListFeedResponse, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := p.checkAuth(); err != nil {
		return nil, err
	}
	feedID := strings.ToLower(strings.TrimSpace(req.FeedID))
	if feedID == "" {
		feedID = "trending"
	}
	kind := strings.ToLower(strings.TrimSpace(req.Kind))

	var items []pluginv2.WorkCandidate
	for _, it := range p.catalog {
		if kind != "" && strings.ToLower(it.work.Kind) != kind {
			continue
		}
		for _, f := range it.feeds {
			if f == feedID {
				items = append(items, it.work)
				break
			}
		}
	}
	page, pageSize := normalizePagination(req.Page, req.PageSize, 20)
	sliced, hasMore := sliceWorkCandidates(items, page, pageSize)
	return &pluginv2.ListFeedResponse{
		FeedID:  feedID,
		Title:   feedTitle(feedID),
		Items:   sliced,
		HasMore: hasMore,
	}, nil
}

// -----------------------------------------------------------------------------
// ResolverPlugin
// -----------------------------------------------------------------------------

func (p *ExampleV2Plugin) ResolveCandidates(ctx context.Context, req pluginv2.ResolveCandidatesRequest) (*pluginv2.ResolveCandidatesResponse, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := p.checkAuth(); err != nil {
		return nil, err
	}
	var out []pluginv2.ResourceCandidate
	titleLower := strings.ToLower(strings.TrimSpace(req.Title))
	for _, item := range p.catalog {
		matched := matchCanonicalKeys(item.work.CanonicalKeys, req.CanonicalKeys)
		if !matched && titleLower != "" {
			if strings.Contains(strings.ToLower(item.work.Title), titleLower) ||
				strings.Contains(strings.ToLower(item.work.OriginalTitle), titleLower) {
				matched = true
			}
		}
		if matched {
			out = append(out, item.candidates...)
		}
	}
	// Provide a deterministic medium-confidence fallback candidate for arbitrary titles so manual confirmation can be tested.
	if len(out) == 0 && titleLower != "" {
		slug := sanitizeSlug(req.Title)
		out = append(out, pluginv2.ResourceCandidate{
			CandidateID:   "cand-fallback-" + slug,
			Title:         fmt.Sprintf("%s.1080p.WEB-DL.H264.mkv", slug),
			ResourceToken: "tok:fallback:" + slug,
			ProviderHint:  "example-v2",
			TechProfile: pluginv2.TechProfile{
				Resolution:   "1080p",
				VideoCodec:   "h264",
				HDR:          "sdr",
				AudioCodec:   "aac",
				SubtitleTags: []string{"zh-Hans"},
				SourceType:   "web-dl",
				Container:    "mkv",
				SizeBytes:    4294967296,
			},
			Confidence:   0.65,
			Seeders:      12,
			ReleaseGroup: "YiJieRef",
		})
	}
	if req.MaxResults > 0 && len(out) > int(req.MaxResults) {
		out = out[:req.MaxResults]
	}
	return &pluginv2.ResolveCandidatesResponse{Candidates: out}, nil
}

// -----------------------------------------------------------------------------
// TransferPlugin
// -----------------------------------------------------------------------------

func (p *ExampleV2Plugin) SubmitTransfer(ctx context.Context, req pluginv2.SubmitTransferRequest) (*pluginv2.SubmitTransferResponse, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := p.checkAuth(); err != nil {
		return nil, err
	}
	workID := strings.TrimSpace(req.WorkID)
	token := strings.TrimSpace(req.ResourceToken)
	if workID == "" {
		return nil, errors.New("work_id required")
	}
	if token == "" {
		return nil, errors.New("resource_token required")
	}
	if strings.HasPrefix(token, "error://") {
		return nil, errors.New("simulated transfer rejection")
	}

	targetDir := cleanLogicalDir(req.TargetDir)
	if targetDir == "/" {
		targetDir = "/acquired/" + sanitizeSlug(workID)
	}
	targetProvider := strings.TrimSpace(req.TargetProviderID)
	if targetProvider == "" {
		targetProvider = exampleV2Manifest.ID
	}

	candTitle, profile := p.lookupCandidateByToken(token, req.Title)

	p.mu.Lock()
	defer p.mu.Unlock()
	p.taskSeq++
	id := fmt.Sprintf("tx-%d", p.taskSeq)
	job := &transferJob{
		id:               id,
		workID:           workID,
		resourceToken:    token,
		targetProviderID: targetProvider,
		targetDir:        targetDir,
		title:            candTitle,
		state:            pluginv2.TransferStateRunning,
		progressPct:      25,
		message:          "transfer accepted",
		profile:          profile,
	}
	p.tasks[id] = job
	return &pluginv2.SubmitTransferResponse{
		TransferID: id,
		State:      job.state,
		Message:    job.message,
	}, nil
}

func (p *ExampleV2Plugin) GetTransferStatus(ctx context.Context, req pluginv2.GetTransferStatusRequest) (*pluginv2.GetTransferStatusResponse, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := p.checkAuth(); err != nil {
		return nil, err
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	job, ok := p.tasks[strings.TrimSpace(req.TransferID)]
	if !ok {
		return nil, fmt.Errorf("transfer %q not found", req.TransferID)
	}
	instant := strings.EqualFold(strings.TrimSpace(p.cfg["instant_complete"]), "true")

	if job.state == pluginv2.TransferStateRunning || job.state == pluginv2.TransferStateQueued {
		job.polls++
		if instant || job.polls >= 2 {
			p.completeTransferLocked(job)
		} else {
			job.state = pluginv2.TransferStateRunning
			job.progressPct = 60
			job.message = "transferring into target storage"
		}
	}

	return &pluginv2.GetTransferStatusResponse{
		TransferID:       job.id,
		WorkID:           job.workID,
		State:            job.state,
		ProgressPct:      job.progressPct,
		Message:          job.message,
		RemoteRef:        job.remoteRef,
		TargetProviderID: job.targetProviderID,
		Artifacts:        append([]pluginv2.BoundArtifact(nil), job.artifacts...),
	}, nil
}

func (p *ExampleV2Plugin) CancelTransfer(ctx context.Context, req pluginv2.CancelTransferRequest) (*pluginv2.CancelTransferResponse, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := p.checkAuth(); err != nil {
		return nil, err
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	job, ok := p.tasks[strings.TrimSpace(req.TransferID)]
	if !ok {
		return nil, fmt.Errorf("transfer %q not found", req.TransferID)
	}
	if job.state == pluginv2.TransferStateCompleted || job.state == pluginv2.TransferStateCanceled || job.state == pluginv2.TransferStateFailed {
		return &pluginv2.CancelTransferResponse{
			TransferID: job.id,
			Canceled:   false,
			State:      job.state,
			Message:    "transfer already in terminal state",
		}, nil
	}
	job.state = pluginv2.TransferStateCanceled
	job.message = "canceled by caller"
	return &pluginv2.CancelTransferResponse{
		TransferID: job.id,
		Canceled:   true,
		State:      job.state,
		Message:    job.message,
	}, nil
}

func (p *ExampleV2Plugin) completeTransferLocked(job *transferJob) {
	fileName := filepath.Base(job.title)
	if fileName == "" || fileName == "." || fileName == "/" {
		fileName = sanitizeSlug(job.workID) + ".mkv"
	}
	if !strings.Contains(fileName, ".") {
		fileName += ".mkv"
	}
	relDir := strings.TrimPrefix(job.targetDir, "/")
	remoteRef := path.Join("exv2", relDir, fileName)
	profileCopy := job.profile
	if profileCopy.SizeBytes == 0 {
		profileCopy.SizeBytes = 1024 * 1024 * 1024
	}
	entry := pluginv2.StorageEntry{
		RemoteRef:    remoteRef,
		Path:         job.targetDir,
		Name:         fileName,
		IsDir:        false,
		SizeBytes:    profileCopy.SizeBytes,
		ModifiedUnix: p.now().Unix(),
		MimeType:     mimeTypeForName(fileName),
		TechProfile:  &profileCopy,
	}
	p.entries[remoteRef] = entry

	entryCopy := entry
	p.changes = append(p.changes, pluginv2.StorageChange{
		Op:        pluginv2.ChangeOpUpsert,
		Entry:     &entryCopy,
		RemoteRef: remoteRef,
		EventUnix: p.now().Unix(),
	})

	job.state = pluginv2.TransferStateCompleted
	job.progressPct = 100
	job.message = "completed"
	job.remoteRef = remoteRef
	job.artifacts = []pluginv2.BoundArtifact{{
		RemoteRef:   remoteRef,
		Path:        job.targetDir,
		Name:        fileName,
		SizeBytes:   entry.SizeBytes,
		TechProfile: &profileCopy,
	}}
}

// -----------------------------------------------------------------------------
// StoragePlugin
// -----------------------------------------------------------------------------

func (p *ExampleV2Plugin) ListDir(ctx context.Context, req pluginv2.ListDirRequest) (*pluginv2.ListDirResponse, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := p.checkAuth(); err != nil {
		return nil, err
	}

	reqDir := cleanLogicalDir(req.Path)

	p.mu.RLock()
	defer p.mu.RUnlock()

	var matched []pluginv2.StorageEntry
	for _, entry := range p.entries {
		entryDir := cleanLogicalDir(entry.Path)
		if reqDir == "/" || entryDir == reqDir || strings.HasPrefix(entryDir, reqDir+"/") {
			matched = append(matched, entry)
		}
	}
	sort.Slice(matched, func(i, j int) bool {
		return matched[i].RemoteRef < matched[j].RemoteRef
	})

	offset := 0
	if cur := strings.TrimSpace(req.Cursor); cur != "" {
		if n, err := strconv.Atoi(cur); err == nil && n >= 0 {
			offset = n
		}
	}
	pageSize := int(req.PageSize)
	if pageSize <= 0 {
		pageSize = 100
	}
	if offset > len(matched) {
		offset = len(matched)
	}
	end := offset + pageSize
	hasMore := false
	nextCursor := ""
	if end < len(matched) {
		hasMore = true
		nextCursor = strconv.Itoa(end)
	} else {
		end = len(matched)
	}

	return &pluginv2.ListDirResponse{
		Entries:      matched[offset:end],
		NextCursor:   nextCursor,
		HasMore:      hasMore,
		ChangeCursor: strconv.Itoa(len(p.changes)),
	}, nil
}

func (p *ExampleV2Plugin) WatchChanges(ctx context.Context, req pluginv2.WatchChangesRequest) (*pluginv2.WatchChangesResponse, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := p.checkAuth(); err != nil {
		return nil, err
	}

	p.mu.RLock()
	defer p.mu.RUnlock()

	start := 0
	if cur := strings.TrimSpace(req.Cursor); cur != "" {
		n, err := strconv.Atoi(cur)
		if err != nil || n < 0 || n > len(p.changes) {
			return &pluginv2.WatchChangesResponse{
				NextCursor:    strconv.Itoa(len(p.changes)),
				ResetRequired: true,
			}, nil
		}
		start = n
	}

	root := cleanLogicalDir(req.RootPath)
	limit := int(req.Limit)
	if limit <= 0 {
		limit = 100
	}

	var out []pluginv2.StorageChange
	nextIdx := start
	for i := start; i < len(p.changes) && len(out) < limit; i++ {
		ch := p.changes[i]
		nextIdx = i + 1
		if root != "/" && ch.Entry != nil {
			entryDir := cleanLogicalDir(ch.Entry.Path)
			if entryDir != root && !strings.HasPrefix(entryDir, root+"/") {
				continue
			}
		}
		out = append(out, ch)
	}

	return &pluginv2.WatchChangesResponse{
		Changes:    out,
		NextCursor: strconv.Itoa(nextIdx),
		HasMore:    nextIdx < len(p.changes),
	}, nil
}

func (p *ExampleV2Plugin) ResolveStream(ctx context.Context, req pluginv2.ResolveStreamRequest) (*pluginv2.ResolveStreamResponse, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := p.checkAuth(); err != nil {
		return nil, err
	}
	ref := strings.TrimSpace(req.RemoteRef)
	if ref == "" {
		return nil, errors.New("remote_ref required")
	}

	p.mu.RLock()
	entry, ok := p.entries[ref]
	baseURL := strings.TrimRight(strings.TrimSpace(p.cfg["base_url"]), "/")
	mode := strings.TrimSpace(p.cfg["delivery_mode"])
	p.mu.RUnlock()

	if !ok {
		return nil, fmt.Errorf("remote_ref %q not found", ref)
	}
	if baseURL == "" {
		baseURL = "http://127.0.0.1:18080"
	}
	if req.PreferredMode == pluginv2.DeliveryModeProxy || req.PreferredMode == pluginv2.DeliveryModeRedirect {
		mode = req.PreferredMode
	}
	if mode == "" {
		mode = pluginv2.DeliveryModeRedirect
	}

	target := fmt.Sprintf("%s/%s", baseURL, strings.TrimLeft(path.Clean("/"+ref), "/"))
	if err := pluginv2.CheckNetworkPermission(p.perms, target); err != nil {
		return nil, err
	}

	var headers map[string]string
	if mode == pluginv2.DeliveryModeProxy {
		headers = map[string]string{
			"X-YiJie-Plugin": exampleV2Manifest.ID,
		}
	}

	return &pluginv2.ResolveStreamResponse{
		URL:           target,
		ExpiresAtUnix: p.now().Add(10 * time.Minute).Unix(),
		Headers:       headers,
		DeliveryMode:  mode,
		StreamKind:    pluginv2.StreamKindOriginal,
		SizeBytes:     entry.SizeBytes,
		ContentType:   entry.MimeType,
	}, nil
}

// -----------------------------------------------------------------------------
// Helpers
// -----------------------------------------------------------------------------

func (p *ExampleV2Plugin) lookupCandidateByToken(token, fallbackTitle string) (string, pluginv2.TechProfile) {
	for _, item := range p.catalog {
		for _, c := range item.candidates {
			if c.ResourceToken == token {
				return c.Title, c.TechProfile
			}
		}
	}
	title := strings.TrimSpace(fallbackTitle)
	if title == "" {
		title = sanitizeSlug(token) + ".mkv"
	}
	return title, pluginv2.TechProfile{
		Resolution: "1080p",
		VideoCodec: "h264",
		HDR:        "sdr",
		Container:  "mkv",
		SizeBytes:  4294967296,
	}
}

func matchCanonicalKeys(a, b pluginv2.CanonicalKeys) bool {
	if a.TMDB != "" && b.TMDB != "" && strings.EqualFold(a.TMDB, b.TMDB) {
		return true
	}
	if a.IMDB != "" && b.IMDB != "" && strings.EqualFold(a.IMDB, b.IMDB) {
		return true
	}
	if a.Douban != "" && b.Douban != "" && strings.EqualFold(a.Douban, b.Douban) {
		return true
	}
	if a.Bangumi != "" && b.Bangumi != "" && strings.EqualFold(a.Bangumi, b.Bangumi) {
		return true
	}
	return false
}

func normalizePagination(page, pageSize, defaultSize int32) (int, int) {
	p := int(page)
	if p < 1 {
		p = 1
	}
	ps := int(pageSize)
	if ps <= 0 {
		ps = int(defaultSize)
	}
	return p, ps
}

func sliceWorkCandidates(items []pluginv2.WorkCandidate, page, pageSize int) ([]pluginv2.WorkCandidate, bool) {
	start := (page - 1) * pageSize
	if start >= len(items) {
		return nil, false
	}
	end := start + pageSize
	hasMore := false
	if end < len(items) {
		hasMore = true
	} else {
		end = len(items)
	}
	return items[start:end], hasMore
}

func feedTitle(feedID string) string {
	switch feedID {
	case "popular_movies":
		return "Popular Movies"
	case "popular_series":
		return "Popular Series"
	default:
		return "Trending"
	}
}

func cleanLogicalDir(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "/"
	}
	c := path.Clean("/" + s)
	if c == "." {
		return "/"
	}
	return c
}

func sanitizeSlug(s string) string {
	s = strings.TrimSpace(s)
	var b strings.Builder
	for _, r := range s {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.':
			b.WriteRune(r)
		default:
			b.WriteRune('.')
		}
	}
	out := strings.Trim(b.String(), ".")
	if out == "" {
		return "media"
	}
	return out
}

func mimeTypeForName(name string) string {
	switch strings.ToLower(path.Ext(name)) {
	case ".mp4", ".m4v":
		return "video/mp4"
	case ".mkv":
		return "video/x-matroska"
	case ".ts":
		return "video/mp2t"
	default:
		return "application/octet-stream"
	}
}

func main() {
	if err := pluginv2.Serve(exampleV2Manifest, NewExampleV2Plugin()); err != nil {
		log.Fatalf("example-v2-plugin exited: %v", err)
	}
}
