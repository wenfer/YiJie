package adminapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"yijie/internal/auth"
	"yijie/internal/crypto"
	"yijie/internal/delivery"
	"yijie/internal/kernel"
	"yijie/internal/notify"
	"yijie/internal/strm"
	"yijie/internal/telemetry"
	"yijie/sdk/pluginv2"
)

type workIntentView struct {
	ID                string                   `json:"id"`
	UserID            string                   `json:"user_id"`
	WorkID            string                   `json:"work_id"`
	WorkTitle         string                   `json:"work_title,omitempty"`
	WorkKind          string                   `json:"work_kind,omitempty"`
	PosterURL         string                   `json:"poster_url,omitempty"`
	ProjectedItemID   string                   `json:"projected_item_id,omitempty"`
	TMDBID            string                   `json:"tmdb_id,omitempty"`
	DoubanID          string                   `json:"douban_id,omitempty"`
	IMDBID            string                   `json:"imdb_id,omitempty"`
	BangumiID         string                   `json:"bangumi_id,omitempty"`
	IntentType        kernel.IntentType        `json:"intent_type"`
	AutonomyMode      kernel.AutonomyMode      `json:"autonomy_mode"`
	QualityProfileID  string                   `json:"quality_profile_id"`
	TargetProviderID  string                   `json:"target_provider_id,omitempty"`
	TargetLibraryID   string                   `json:"target_library_id,omitempty"`
	TargetSeason      int                      `json:"target_season,omitempty"`
	TargetEpisodes    []int                    `json:"target_episodes,omitempty"`
	FulfilledEpisodes int                      `json:"fulfilled_episodes,omitempty"`
	TotalEpisodes     int                      `json:"total_episodes,omitempty"`
	State             kernel.IntentState       `json:"state"`
	LastReason        string                   `json:"last_reason,omitempty"`
	Candidates        []kernel.ScoredCandidate `json:"candidates,omitempty"`
	CreatedAt         string                   `json:"created_at"`
	UpdatedAt         string                   `json:"updated_at"`
}

type acquisitionTaskView struct {
	ID               string                  `json:"id"`
	IntentID         string                  `json:"intent_id"`
	WorkID           string                  `json:"work_id"`
	WorkTitle        string                  `json:"work_title,omitempty"`
	ResolverPluginID string                  `json:"resolver_plugin_id"`
	TransferPluginID string                  `json:"transfer_plugin_id"`
	ExternalTaskID   string                  `json:"external_task_id,omitempty"`
	Candidate        kernel.Candidate        `json:"candidate"`
	TargetProviderID string                  `json:"target_provider_id"`
	State            kernel.AcquisitionState `json:"state"`
	ProgressPct      int                     `json:"progress_pct"`
	BoundSourceID    string                  `json:"bound_source_id,omitempty"`
	ErrorDetail      string                  `json:"error_detail,omitempty"`
	CreatedAt        string                  `json:"created_at"`
	UpdatedAt        string                  `json:"updated_at"`
}

type qualityProfileRulesView struct {
	PreferredResolutions []string `json:"preferred_resolutions,omitempty"`
	MinResolution        string   `json:"min_resolution,omitempty"`
	PreferredHDR         []string `json:"preferred_hdr,omitempty"`
	RequireHDR           bool     `json:"require_hdr,omitempty"`
	PreferHDR            bool     `json:"prefer_hdr,omitempty"`
	PreferredCodecs      []string `json:"preferred_codecs,omitempty"`
	PreferredSubtitles   []string `json:"preferred_subtitles,omitempty"`
	RequireSubtitles     bool     `json:"require_subtitles,omitempty"`
	ExcludeKeywords      []string `json:"exclude_keywords,omitempty"`
	MinSizeMB            int64    `json:"min_size_mb,omitempty"`
	MaxSizeMB            int64    `json:"max_size_mb,omitempty"`
	MinSizeBytes         int64    `json:"min_size_bytes,omitempty"`
	MaxSizeBytes         int64    `json:"max_size_bytes,omitempty"`
	MinConfidence        float64  `json:"min_confidence,omitempty"`
	MinScore             float64  `json:"min_score,omitempty"`
}

type qualityProfileView struct {
	ID          string                  `json:"id"`
	Name        string                  `json:"name"`
	Description string                  `json:"description,omitempty"`
	Rules       qualityProfileRulesView `json:"rules"`
	RulesJSON   string                  `json:"rules_json"`
	IsDefault   bool                    `json:"is_default"`
}

func toQualityProfileView(p kernel.QualityProfile) qualityProfileView {
	rawRules, _ := json.Marshal(p.Rules)
	preferHDR := p.Rules.PreferHDR || (len(p.Rules.PreferredHDR) > 0 && strings.ToLower(p.Rules.PreferredHDR[0]) != "sdr")
	return qualityProfileView{
		ID:          p.ID,
		Name:        p.Name,
		Description: p.Description,
		Rules: qualityProfileRulesView{
			PreferredResolutions: p.Rules.PreferredResolutions,
			MinResolution:        p.Rules.MinResolution,
			PreferredHDR:         p.Rules.PreferredHDR,
			RequireHDR:           p.Rules.RequireHDR,
			PreferHDR:            preferHDR,
			PreferredCodecs:      p.Rules.PreferredCodecs,
			PreferredSubtitles:   p.Rules.PreferredSubtitles,
			RequireSubtitles:     p.Rules.RequireSubtitles,
			ExcludeKeywords:      p.Rules.ExcludeKeywords,
			MinSizeMB:            p.Rules.MinSizeBytes / (1024 * 1024),
			MaxSizeMB:            p.Rules.MaxSizeBytes / (1024 * 1024),
			MinSizeBytes:         p.Rules.MinSizeBytes,
			MaxSizeBytes:         p.Rules.MaxSizeBytes,
			MinConfidence:        p.Rules.MinConfidence,
			MinScore:             p.Rules.MinScore,
		},
		RulesJSON: string(rawRules),
		IsDefault: p.IsDefault,
	}
}

func fromQualityProfilePayload(id string, req qualityProfileView) kernel.QualityProfile {
	r := req.Rules
	minBytes := r.MinSizeBytes
	if minBytes == 0 && r.MinSizeMB > 0 {
		minBytes = r.MinSizeMB * 1024 * 1024
	}
	maxBytes := r.MaxSizeBytes
	if maxBytes == 0 && r.MaxSizeMB > 0 {
		maxBytes = r.MaxSizeMB * 1024 * 1024
	}
	prefHDR := r.PreferredHDR
	if len(prefHDR) == 0 && (r.PreferHDR || r.RequireHDR) {
		prefHDR = []string{"dv", "hdr10+", "hdr10", "hlg"}
	}
	pid := strings.TrimSpace(id)
	if pid == "" {
		pid = strings.TrimSpace(req.ID)
	}
	return kernel.QualityProfile{
		ID:          pid,
		Name:        strings.TrimSpace(req.Name),
		Description: strings.TrimSpace(req.Description),
		IsDefault:   req.IsDefault,
		Rules: kernel.QualityRules{
			PreferredResolutions: r.PreferredResolutions,
			MinResolution:        r.MinResolution,
			PreferredHDR:         prefHDR,
			RequireHDR:           r.RequireHDR,
			PreferHDR:            r.PreferHDR,
			PreferredCodecs:      r.PreferredCodecs,
			PreferredSubtitles:   r.PreferredSubtitles,
			RequireSubtitles:     r.RequireSubtitles,
			ExcludeKeywords:      r.ExcludeKeywords,
			MinSizeBytes:         minBytes,
			MaxSizeBytes:         maxBytes,
			MinConfidence:        r.MinConfidence,
			MinScore:             r.MinScore,
		},
	}
}

type virtualMountView struct {
	ID                   string `json:"id"`
	Name                 string `json:"name"`
	PluginID             string `json:"plugin_id"`
	RemotePath           string `json:"remote_path"`
	LibraryID            string `json:"library_id"`
	TargetLibraryID      string `json:"target_library_id"`
	SyncMode             string `json:"sync_mode"`
	LocalStrmDir         string `json:"local_strm_dir,omitempty"`
	SyncIntervalMins     int    `json:"sync_interval_mins"`
	Enabled              bool   `json:"enabled"`
	SyncCursor           string `json:"sync_cursor,omitempty"`
	LastSyncAt           string `json:"last_sync_at,omitempty"`
	LastAttemptAt        string `json:"last_attempt_at,omitempty"`
	LastFullSyncAt       string `json:"last_full_sync_at,omitempty"`
	NextRetryAt          string `json:"next_retry_at,omitempty"`
	ConsecutiveErrors    int    `json:"consecutive_errors"`
	HasCheckpoint        bool   `json:"has_checkpoint"`
	InitialSyncCompleted bool   `json:"initial_sync_completed"`
	LastStatus           string `json:"last_status"`
	LastError            string `json:"last_error,omitempty"`
	MountedCount         int    `json:"mounted_count"`
	CreatedAt            string `json:"created_at"`
	UpdatedAt            string `json:"updated_at"`
}

func (s *Server) hydrateIntentView(ctx context.Context, it kernel.WorkIntent) workIntentView {
	v := workIntentView{
		ID:                it.ID,
		UserID:            it.UserID,
		WorkID:            it.WorkID,
		IntentType:        it.IntentType,
		AutonomyMode:      it.AutonomyMode,
		QualityProfileID:  it.QualityProfileID,
		TargetProviderID:  it.TargetProviderID,
		TargetLibraryID:   it.TargetLibraryID,
		TargetSeason:      it.TargetSeason,
		TargetEpisodes:    it.TargetEpisodes,
		FulfilledEpisodes: it.FulfilledEpisodes,
		TotalEpisodes:     it.TotalEpisodes,
		State:             it.State,
		LastReason:        it.LastReason,
		Candidates:        it.Candidates,
		CreatedAt:         it.CreatedAt,
		UpdatedAt:         it.UpdatedAt,
	}
	if v.Candidates == nil {
		v.Candidates = []kernel.ScoredCandidate{}
	}
	if s.db != nil && it.WorkID != "" {
		var metaJSON string
		if err := s.db.QueryRowContext(ctx, `SELECT title, kind, tmdb_id, douban_id, imdb_id, bangumi_id, metadata_json FROM media_works WHERE id = ?`, it.WorkID).
			Scan(&v.WorkTitle, &v.WorkKind, &v.TMDBID, &v.DoubanID, &v.IMDBID, &v.BangumiID, &metaJSON); err == nil {
			var meta map[string]any
			if json.Unmarshal([]byte(metaJSON), &meta) == nil {
				if p, ok := meta["poster_url"].(string); ok && p != "" {
					v.PosterURL = p
				} else if p, ok := meta["poster_path"].(string); ok && p != "" {
					v.PosterURL = p
				}
			}
		}
		v.ProjectedItemID = s.findProjectedItemID(ctx, it.WorkID)
	}
	return v
}

func (s *Server) hydrateAcquisitionView(ctx context.Context, t kernel.AcquisitionTask) acquisitionTaskView {
	v := acquisitionTaskView{
		ID:               t.ID,
		IntentID:         t.IntentID,
		WorkID:           t.WorkID,
		ResolverPluginID: t.ResolverPluginID,
		TransferPluginID: t.TransferPluginID,
		ExternalTaskID:   t.ExternalTaskID,
		Candidate:        t.Candidate,
		TargetProviderID: t.TargetProviderID,
		State:            t.State,
		ProgressPct:      t.ProgressPct,
		BoundSourceID:    t.BoundSourceID,
		ErrorDetail:      t.ErrorDetail,
		CreatedAt:        t.CreatedAt,
		UpdatedAt:        t.UpdatedAt,
	}
	if s.db != nil && t.WorkID != "" {
		_ = s.db.QueryRowContext(ctx, `SELECT title FROM media_works WHERE id = ?`, t.WorkID).Scan(&v.WorkTitle)
	}
	return v
}

func (s *Server) findProjectedItemID(ctx context.Context, workID string) string {
	if s.db == nil || workID == "" {
		return ""
	}
	var itemID string
	_ = s.db.QueryRowContext(ctx, `
		SELECT id FROM media_items
		WHERE work_id = ? AND missing = 0
		ORDER BY updated_at DESC LIMIT 1
	`, workID).Scan(&itemID)
	return itemID
}

func (s *Server) pickDefaultLibraryForKind(ctx context.Context, kind kernel.WorkKind) string {
	if s.db == nil {
		return ""
	}
	wantType := "movie"
	if kind == kernel.WorkKindSeries || kind == kernel.WorkKindSeason || kind == kernel.WorkKindEpisode {
		wantType = "series"
	}
	var libID string
	if err := s.db.QueryRowContext(ctx, `SELECT id FROM libraries WHERE type = ? ORDER BY created_at ASC LIMIT 1`, wantType).Scan(&libID); err == nil && libID != "" {
		return libID
	}
	_ = s.db.QueryRowContext(ctx, `SELECT id FROM libraries ORDER BY created_at ASC LIMIT 1`).Scan(&libID)
	return libID
}

func normalizeWorkKindInput(raw string) kernel.WorkKind {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "series", "tv", "show":
		return kernel.WorkKindSeries
	case "season":
		return kernel.WorkKindSeason
	case "episode":
		return kernel.WorkKindEpisode
	case "video":
		return kernel.WorkKindVideo
	default:
		return kernel.WorkKindMovie
	}
}

// --- Intents ---

func canManageAllIntents(sess *auth.AuthSession) bool {
	return sess != nil && (sess.User.IsAdmin() || sess.User.HasPermission(auth.PermAdminOrganize))
}

func (s *Server) handleListIntents(w http.ResponseWriter, r *http.Request) {
	if s.reconciler == nil {
		writeJSON(w, http.StatusOK, map[string]any{"items": []workIntentView{}})
		return
	}
	sess := currentAdminSession(r)
	if sess == nil {
		writeErr(w, http.StatusUnauthorized, "未登录")
		return
	}
	q := r.URL.Query()
	filter := kernel.ListIntentsFilter{
		WorkID: strings.TrimSpace(q.Get("work_id")),
		State:  kernel.IntentState(strings.TrimSpace(q.Get("state"))),
		UserID: strings.TrimSpace(q.Get("user_id")),
		Limit:  parseQueryInt(q.Get("limit"), 100),
		Offset: parseQueryInt(q.Get("offset"), 0),
	}
	if !canManageAllIntents(sess) {
		filter.UserID = sess.User.ID
	} else if q.Get("mine") == "1" || strings.EqualFold(q.Get("mine"), "true") {
		filter.UserID = sess.User.ID
	}

	intents, err := s.reconciler.ListIntents(r.Context(), filter)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	out := make([]workIntentView, 0, len(intents))
	for _, it := range intents {
		out = append(out, s.hydrateIntentView(r.Context(), it))
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": out})
}

func (s *Server) handleCreateIntent(w http.ResponseWriter, r *http.Request) {
	if s.workGraph == nil || s.reconciler == nil {
		writeErr(w, http.StatusServiceUnavailable, "待入库服务未启用")
		return
	}
	sess := currentAdminSession(r)
	if sess == nil {
		writeErr(w, http.StatusUnauthorized, "未登录")
		return
	}

	var req struct {
		WorkID           string `json:"work_id"`
		Title            string `json:"title"`
		OriginalTitle    string `json:"original_title"`
		Year             int    `json:"year"`
		Kind             string `json:"kind"`
		TMDBID           string `json:"tmdb_id"`
		DoubanID         string `json:"douban_id"`
		IMDBID           string `json:"imdb_id"`
		BangumiID        string `json:"bangumi_id"`
		PosterURL        string `json:"poster_url"`
		Overview         string `json:"overview"`
		IntentType       string `json:"intent_type"`
		AutonomyMode     string `json:"autonomy_mode"`
		QualityProfileID string `json:"quality_profile_id"`
		TargetProviderID string `json:"target_provider_id"`
		TargetLibraryID  string `json:"target_library_id"`
		TargetSeason     int    `json:"target_season"`
		TargetEpisodes   []int  `json:"target_episodes"`
		TotalEpisodes    int    `json:"total_episodes"`
		AutoReconcile    *bool  `json:"auto_reconcile"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体格式无效")
		return
	}

	workKind := normalizeWorkKindInput(req.Kind)
	workID := strings.TrimSpace(req.WorkID)
	if workID == "" {
		meta := map[string]any{}
		if strings.TrimSpace(req.PosterURL) != "" {
			meta["poster_url"] = strings.TrimSpace(req.PosterURL)
		}
		if strings.TrimSpace(req.Overview) != "" {
			meta["overview"] = strings.TrimSpace(req.Overview)
		}
		work, err := s.workGraph.UpsertWork(r.Context(), kernel.UpsertWorkInput{
			Kind:          workKind,
			Title:         strings.TrimSpace(req.Title),
			OriginalTitle: strings.TrimSpace(req.OriginalTitle),
			Year:          req.Year,
			CanonicalKeys: kernel.CanonicalKeys{
				TMDB:    strings.TrimSpace(req.TMDBID),
				Douban:  strings.TrimSpace(req.DoubanID),
				IMDB:    strings.TrimSpace(req.IMDBID),
				Bangumi: strings.TrimSpace(req.BangumiID),
			},
			Metadata: meta,
		})
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		workID = work.ID
	}

	targetLibID := strings.TrimSpace(req.TargetLibraryID)
	if targetLibID == "" {
		targetLibID = s.pickDefaultLibraryForKind(r.Context(), workKind)
	}

	intent, err := s.reconciler.CreateIntent(r.Context(), kernel.CreateIntentInput{
		UserID:           sess.User.ID,
		WorkID:           workID,
		IntentType:       kernel.IntentType(strings.TrimSpace(req.IntentType)),
		AutonomyMode:     kernel.AutonomyMode(strings.TrimSpace(req.AutonomyMode)),
		QualityProfileID: strings.TrimSpace(req.QualityProfileID),
		TargetProviderID: strings.TrimSpace(req.TargetProviderID),
		TargetLibraryID:  targetLibID,
		TargetSeason:     req.TargetSeason,
		TargetEpisodes:   req.TargetEpisodes,
		TotalEpisodes:    req.TotalEpisodes,
	})
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}

	autoReconcile := true
	if req.AutoReconcile != nil {
		autoReconcile = *req.AutoReconcile
	}

	var taskView *acquisitionTaskView
	if autoReconcile {
		if res, recErr := s.reconciler.ReconcileIntent(r.Context(), intent.ID); recErr == nil && res != nil {
			if res.Intent != nil {
				intent = res.Intent
			}
			if res.Task != nil {
				tv := s.hydrateAcquisitionView(r.Context(), *res.Task)
				taskView = &tv
			}
		} else if refreshed, gErr := s.reconciler.GetIntent(r.Context(), intent.ID); gErr == nil {
			intent = refreshed
		}
	}

	resp := map[string]any{
		"intent":  s.hydrateIntentView(r.Context(), *intent),
		"work_id": workID,
	}
	if taskView != nil {
		resp["task"] = taskView
	}
	writeJSON(w, http.StatusCreated, resp)
}

func (s *Server) handleReconcileIntent(w http.ResponseWriter, r *http.Request) {
	if s.reconciler == nil {
		writeErr(w, http.StatusServiceUnavailable, "待入库服务未启用")
		return
	}
	sess := currentAdminSession(r)
	id := strings.TrimSpace(r.PathValue("id"))
	existing, err := s.reconciler.GetIntent(r.Context(), id)
	if err != nil {
		if errors.Is(err, kernel.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "待入库记录不存在")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !canManageAllIntents(sess) && (sess == nil || existing.UserID != sess.User.ID) {
		writeErr(w, http.StatusForbidden, "无权操作其他用户的待入库记录")
		return
	}
	var req struct {
		QualityProfileID string `json:"quality_profile_id"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&req)
	}
	if qp := strings.TrimSpace(req.QualityProfileID); qp != "" && s.db != nil {
		_, _ = s.db.ExecContext(r.Context(), `UPDATE work_intents SET quality_profile_id = ?, updated_at = ? WHERE id = ?`,
			qp, time.Now().UTC().Format(time.RFC3339Nano), id)
	}
	res, err := s.reconciler.ReconcileIntent(r.Context(), id)
	if err != nil {
		if errors.Is(err, kernel.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "待入库记录不存在")
			return
		}
		if errors.Is(err, kernel.ErrRateLimited) {
			writeErr(w, http.StatusTooManyRequests, err.Error())
			return
		}
		// Return updated intent alongside error detail if available.
		if cur, gErr := s.reconciler.GetIntent(r.Context(), id); gErr == nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{
				"error":  err.Error(),
				"intent": s.hydrateIntentView(r.Context(), *cur),
			})
			return
		}
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	resp := map[string]any{
		"intent": s.hydrateIntentView(r.Context(), *res.Intent),
	}
	if res.Task != nil {
		resp["task"] = s.hydrateAcquisitionView(r.Context(), *res.Task)
	}
	if res.Source != nil {
		resp["source"] = res.Source
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleConfirmIntent(w http.ResponseWriter, r *http.Request) {
	if s.reconciler == nil {
		writeErr(w, http.StatusServiceUnavailable, "待入库服务未启用")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	var req struct {
		CandidateID      string `json:"candidate_id"`
		CandidateIndex   *int   `json:"candidate_index"`
		ResourceToken    string `json:"resource_token"`
		TargetProviderID string `json:"target_provider_id"`
		QualityProfileID string `json:"quality_profile_id"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&req)
	}

	intent, err := s.reconciler.GetIntent(r.Context(), id)
	if err != nil {
		if errors.Is(err, kernel.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "待入库记录不存在")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	sess := currentAdminSession(r)
	if !canManageAllIntents(sess) && (sess == nil || intent.UserID != sess.User.ID) {
		writeErr(w, http.StatusForbidden, "无权确认其他用户的待入库记录")
		return
	}

	if tp := strings.TrimSpace(req.TargetProviderID); tp != "" && s.db != nil {
		_, _ = s.db.ExecContext(r.Context(), `UPDATE work_intents SET target_provider_id = ?, updated_at = ? WHERE id = ?`,
			tp, time.Now().UTC().Format(time.RFC3339Nano), id)
	}
	if qp := strings.TrimSpace(req.QualityProfileID); qp != "" && s.db != nil {
		_, _ = s.db.ExecContext(r.Context(), `UPDATE work_intents SET quality_profile_id = ?, updated_at = ? WHERE id = ?`,
			qp, time.Now().UTC().Format(time.RFC3339Nano), id)
	}

	candID := strings.TrimSpace(req.CandidateID)
	if candID == "" && strings.TrimSpace(req.ResourceToken) != "" {
		tok := strings.TrimSpace(req.ResourceToken)
		for _, sc := range intent.Candidates {
			if sc.Candidate.ResourceToken == tok {
				candID = sc.Candidate.CandidateID
				break
			}
		}
	}
	if candID == "" && req.CandidateIndex != nil {
		idx := *req.CandidateIndex
		if idx < 0 || idx >= len(intent.Candidates) {
			writeErr(w, http.StatusBadRequest, "候选索引超出范围")
			return
		}
		candID = intent.Candidates[idx].Candidate.CandidateID
	}
	if candID == "" && len(intent.Candidates) > 0 {
		candID = intent.Candidates[0].Candidate.CandidateID
	}
	if candID == "" {
		writeErr(w, http.StatusBadRequest, "未提供有效的候选资源")
		return
	}

	task, err := s.reconciler.ConfirmCandidate(r.Context(), id, candID)
	if err != nil {
		if errors.Is(err, kernel.ErrNotFound) {
			writeErr(w, http.StatusNotFound, err.Error())
			return
		}
		if errors.Is(err, kernel.ErrRateLimited) {
			writeErr(w, http.StatusTooManyRequests, err.Error())
			return
		}
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}

	updated, err := s.reconciler.GetIntent(r.Context(), id)
	if err != nil {
		updated = intent
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"intent": s.hydrateIntentView(r.Context(), *updated),
		"task":   s.hydrateAcquisitionView(r.Context(), *task),
	})
}

func (s *Server) handleDeleteIntent(w http.ResponseWriter, r *http.Request) {
	if s.db == nil {
		writeErr(w, http.StatusServiceUnavailable, "数据库未初始化")
		return
	}
	sess := currentAdminSession(r)
	if sess == nil {
		writeErr(w, http.StatusUnauthorized, "未登录")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	var ownerID string
	if err := s.db.QueryRowContext(r.Context(), `SELECT user_id FROM work_intents WHERE id = ?`, id).Scan(&ownerID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeErr(w, http.StatusNotFound, "待入库记录不存在")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !canManageAllIntents(sess) && ownerID != sess.User.ID {
		writeErr(w, http.StatusForbidden, "无权删除其他用户的待入库记录")
		return
	}
	if _, err := s.db.ExecContext(r.Context(), `DELETE FROM work_intents WHERE id = ?`, id); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// --- Works ---

func (s *Server) handleListWorks(w http.ResponseWriter, r *http.Request) {
	if s.workGraph == nil {
		writeJSON(w, http.StatusOK, map[string]any{"items": []kernel.Work{}})
		return
	}
	q := r.URL.Query()
	playableOnly := q.Get("playable_only") == "1" || strings.EqualFold(q.Get("playable_only"), "true")
	works, err := s.workGraph.ListWorks(r.Context(), kernel.ListWorksFilter{
		Kind:         kernel.WorkKind(strings.TrimSpace(q.Get("kind"))),
		ParentWorkID: strings.TrimSpace(q.Get("parent_work_id")),
		Query:        strings.TrimSpace(q.Get("q")),
		PlayableOnly: playableOnly,
		Limit:        parseQueryInt(q.Get("limit"), 50),
		Offset:       parseQueryInt(q.Get("offset"), 0),
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if works == nil {
		works = []kernel.Work{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": works})
}

type workSourceView struct {
	ID          string            `json:"id"`
	ItemID      string            `json:"item_id,omitempty"`
	SourceKind  kernel.SourceKind `json:"source_kind"`
	ProviderID  string            `json:"provider_id,omitempty"`
	Label       string            `json:"label"`
	Resolution  string            `json:"resolution,omitempty"`
	VideoCodec  string            `json:"video_codec,omitempty"`
	HDR         bool              `json:"hdr,omitempty"`
	Priority    int               `json:"priority"`
	HealthState string            `json:"health_state"`
	SizeBytes   int64             `json:"size_bytes,omitempty"`
}

func formatWorkSourceView(src kernel.MediaSource) workSourceView {
	res := src.TechProfile.Resolution
	if res == "" && src.TechProfile.Height > 0 {
		switch {
		case src.TechProfile.Height >= 2000:
			res = "2160p"
		case src.TechProfile.Height >= 1000:
			res = "1080p"
		case src.TechProfile.Height >= 700:
			res = "720p"
		default:
			res = "480p"
		}
	}
	hdrStr := strings.ToLower(strings.TrimSpace(src.TechProfile.HDR))
	isHDR := hdrStr != "" && hdrStr != "sdr" && hdrStr != "none"

	prefix := "本地"
	switch src.SourceKind {
	case kernel.SourceKindVirtual:
		prefix = "云端"
		if src.ProviderID != "" && src.ProviderID != "virtual" && src.ProviderID != "http" {
			prefix += " (" + src.ProviderID + ")"
		}
	case kernel.SourceKindLive:
		prefix = "直播"
	}
	parts := []string{prefix}
	if res != "" {
		if res == "2160p" {
			parts = append(parts, "4K")
		} else {
			parts = append(parts, strings.ToUpper(res))
		}
	}
	if isHDR {
		parts = append(parts, strings.ToUpper(hdrStr))
	}
	if vc := strings.TrimSpace(src.TechProfile.VideoCodec); vc != "" {
		parts = append(parts, strings.ToUpper(vc))
	}

	return workSourceView{
		ID:          src.ID,
		ItemID:      src.ItemID,
		SourceKind:  src.SourceKind,
		ProviderID:  src.ProviderID,
		Label:       strings.Join(parts, " · "),
		Resolution:  res,
		VideoCodec:  src.TechProfile.VideoCodec,
		HDR:         isHDR,
		Priority:    src.Priority,
		HealthState: string(src.HealthState),
		SizeBytes:   src.TechProfile.SizeBytes,
	}
}

func (s *Server) handleGetWork(w http.ResponseWriter, r *http.Request) {
	if s.workGraph == nil {
		writeErr(w, http.StatusServiceUnavailable, "片库索引服务未启用")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	work, err := s.workGraph.GetWork(r.Context(), id)
	if err != nil {
		if errors.Is(err, kernel.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "作品不存在")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	sess := currentAdminSession(r)
	sourcesOut := make([]workSourceView, 0, len(work.Sources))
	for _, src := range work.Sources {
		if sess != nil && src.LibraryID != "" && !sess.User.CanAccessLibrary(src.LibraryID) {
			continue
		}
		sourcesOut = append(sourcesOut, formatWorkSourceView(src))
	}
	projectedItemID := ""
	if s.db != nil {
		var pid, plib string
		if s.db.QueryRowContext(r.Context(), `SELECT id, COALESCE(library_id, '') FROM media_items WHERE work_id = ? AND missing = 0 ORDER BY updated_at DESC LIMIT 1`, work.ID).Scan(&pid, &plib) == nil {
			if sess == nil || plib == "" || sess.User.CanAccessLibrary(plib) {
				projectedItemID = pid
			}
		}
	}
	resp := map[string]any{
		"work":              work,
		"sources":           sourcesOut,
		"projected_item_id": projectedItemID,
	}
	if sess != nil {
		if st, sErr := s.workGraph.GetUserWorkState(r.Context(), sess.User.ID, work.ID); sErr == nil {
			resp["user_state"] = st
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

// --- Acquisitions ---

func (s *Server) handleListAcquisitions(w http.ResponseWriter, r *http.Request) {
	if s.reconciler == nil {
		writeJSON(w, http.StatusOK, map[string]any{"items": []acquisitionTaskView{}})
		return
	}
	intentID := strings.TrimSpace(r.URL.Query().Get("intent_id"))
	tasksList, err := s.reconciler.ListAcquisitionTasks(r.Context(), intentID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	out := make([]acquisitionTaskView, 0, len(tasksList))
	for _, t := range tasksList {
		out = append(out, s.hydrateAcquisitionView(r.Context(), t))
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": out})
}

func (s *Server) handlePollAcquisition(w http.ResponseWriter, r *http.Request) {
	if s.reconciler == nil {
		writeErr(w, http.StatusServiceUnavailable, "待入库服务未启用")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	task, err := s.reconciler.PollAcquisition(r.Context(), id)
	if err != nil {
		if errors.Is(err, kernel.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "入库任务不存在")
			return
		}
		if errors.Is(err, kernel.ErrRateLimited) {
			writeErr(w, http.StatusTooManyRequests, err.Error())
			return
		}
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	resp := map[string]any{
		"task": s.hydrateAcquisitionView(r.Context(), *task),
	}
	if it, iErr := s.reconciler.GetIntent(r.Context(), task.IntentID); iErr == nil {
		resp["intent"] = s.hydrateIntentView(r.Context(), *it)
	}
	writeJSON(w, http.StatusOK, resp)
}

// --- Quality Profiles ---

func (s *Server) handleListQualityProfiles(w http.ResponseWriter, r *http.Request) {
	if s.db == nil {
		writeJSON(w, http.StatusOK, map[string]any{"items": []qualityProfileView{}})
		return
	}
	profiles, err := kernel.ListQualityProfiles(r.Context(), s.db)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	out := make([]qualityProfileView, 0, len(profiles))
	for _, p := range profiles {
		out = append(out, toQualityProfileView(p))
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": out})
}

func (s *Server) handleCreateQualityProfile(w http.ResponseWriter, r *http.Request) {
	if s.db == nil {
		writeErr(w, http.StatusServiceUnavailable, "数据库未初始化")
		return
	}
	var req qualityProfileView
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体格式无效")
		return
	}
	saved, err := kernel.UpsertQualityProfile(r.Context(), s.db, fromQualityProfilePayload("", req))
	if err != nil {
		if errors.Is(err, kernel.ErrInvalidInput) {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"profile": toQualityProfileView(*saved)})
}

func (s *Server) handleUpdateQualityProfile(w http.ResponseWriter, r *http.Request) {
	if s.db == nil {
		writeErr(w, http.StatusServiceUnavailable, "数据库未初始化")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeErr(w, http.StatusBadRequest, "画质策略 ID 不能为空")
		return
	}
	if _, err := kernel.GetQualityProfile(r.Context(), s.db, id); err != nil {
		if errors.Is(err, kernel.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "画质策略不存在")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	var req qualityProfileView
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体格式无效")
		return
	}
	saved, err := kernel.UpsertQualityProfile(r.Context(), s.db, fromQualityProfilePayload(id, req))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"profile": toQualityProfileView(*saved)})
}

func (s *Server) handleDeleteQualityProfile(w http.ResponseWriter, r *http.Request) {
	if s.db == nil {
		writeErr(w, http.StatusServiceUnavailable, "数据库未初始化")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if err := kernel.DeleteQualityProfile(r.Context(), s.db, id); err != nil {
		if errors.Is(err, kernel.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "画质策略不存在")
			return
		}
		if errors.Is(err, kernel.ErrInvalidInput) {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// --- M3 Notification Channels ---

func (s *Server) handleListNotificationChannels(w http.ResponseWriter, r *http.Request) {
	if s.notify == nil {
		writeJSON(w, http.StatusOK, map[string]any{"items": []notify.Channel{}})
		return
	}
	items, err := s.notify.ListChannels(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if items == nil {
		items = []notify.Channel{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleCreateNotificationChannel(w http.ResponseWriter, r *http.Request) {
	if s.notify == nil {
		writeErr(w, http.StatusServiceUnavailable, "事件通知服务未初始化")
		return
	}
	var req notify.CreateChannelInput
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体格式无效")
		return
	}
	ch, err := s.notify.CreateChannel(r.Context(), req)
	if err != nil {
		if errors.Is(err, notify.ErrInvalidInput) || errors.Is(err, notify.ErrSSRFBlocked) {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"channel": ch})
}

func (s *Server) handleUpdateNotificationChannel(w http.ResponseWriter, r *http.Request) {
	if s.notify == nil {
		writeErr(w, http.StatusServiceUnavailable, "事件通知服务未初始化")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	var req notify.UpdateChannelInput
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体格式无效")
		return
	}
	ch, err := s.notify.UpdateChannel(r.Context(), id, req)
	if err != nil {
		if errors.Is(err, notify.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "通知渠道不存在")
			return
		}
		if errors.Is(err, notify.ErrInvalidInput) || errors.Is(err, notify.ErrSSRFBlocked) {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"channel": ch})
}

func (s *Server) handleDeleteNotificationChannel(w http.ResponseWriter, r *http.Request) {
	if s.notify == nil {
		writeErr(w, http.StatusServiceUnavailable, "事件通知服务未初始化")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if err := s.notify.DeleteChannel(r.Context(), id); err != nil {
		if errors.Is(err, notify.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "通知渠道不存在")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleTestNotificationChannel(w http.ResponseWriter, r *http.Request) {
	if s.notify == nil {
		writeErr(w, http.StatusServiceUnavailable, "事件通知服务未初始化")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if err := s.notify.TestChannel(r.Context(), id); err != nil {
		if errors.Is(err, notify.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "通知渠道不存在")
			return
		}
		if errors.Is(err, notify.ErrSSRFBlocked) || errors.Is(err, notify.ErrInvalidInput) {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": "测试通知已发送"})
}

// --- M3 Progressive Enrichment ---

func (s *Server) handleRunEnrichmentBatch(w http.ResponseWriter, r *http.Request) {
	if s.enrichment == nil {
		writeErr(w, http.StatusServiceUnavailable, "渐进富化管线未初始化")
		return
	}
	limit := parseQueryInt(r.URL.Query().Get("limit"), 20)
	res, err := s.enrichment.EnrichPendingBatch(r.Context(), limit)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// --- Virtual Mounts ---

func toVirtualMountView(m strm.VirtualMount) virtualMountView {
	syncMode := strings.TrimSpace(m.SyncMode)
	if syncMode == "" {
		syncMode = strm.SyncModeVirtual
	}
	return virtualMountView{
		ID:                   m.ID,
		Name:                 m.Name,
		PluginID:             m.PluginID,
		RemotePath:           m.RemotePath,
		LibraryID:            m.TargetLibraryID,
		TargetLibraryID:      m.TargetLibraryID,
		SyncMode:             syncMode,
		LocalStrmDir:         m.LocalStrmDir,
		SyncIntervalMins:     m.SyncIntervalMins,
		Enabled:              m.Enabled,
		SyncCursor:           m.SyncCursor,
		LastSyncAt:           m.LastSyncAt,
		LastAttemptAt:        m.LastAttemptAt,
		LastFullSyncAt:       m.LastFullSyncAt,
		NextRetryAt:          m.NextRetryAt,
		ConsecutiveErrors:    m.ConsecutiveErrors,
		HasCheckpoint:        m.HasCheckpoint,
		InitialSyncCompleted: m.InitialSyncCompleted,
		LastStatus:           m.LastStatus,
		LastError:            m.LastError,
		MountedCount:         m.MountedCount,
		CreatedAt:            m.CreatedAt,
		UpdatedAt:            m.UpdatedAt,
	}
}

func (s *Server) isStoragePluginRunning(ctx context.Context, pluginID string) bool {
	if s.plugins == nil {
		return false
	}
	list, err := s.plugins.ListPlugins(ctx)
	if err != nil {
		return false
	}
	for _, p := range list {
		if p.ID == pluginID && p.Status == "running" && slices.Contains(p.Capabilities, pluginv2.CapabilityStorage) {
			return true
		}
	}
	return false
}

func (s *Server) handleListVirtualMounts(w http.ResponseWriter, r *http.Request) {
	if s.strm != nil {
		mounts, err := s.strm.ListVirtualMounts(r.Context())
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		out := make([]virtualMountView, 0, len(mounts))
		for _, m := range mounts {
			out = append(out, toVirtualMountView(m))
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": out})
		return
	}
	if s.db == nil {
		writeJSON(w, http.StatusOK, map[string]any{"items": []virtualMountView{}})
		return
	}
	rows, err := s.db.QueryContext(r.Context(), `
		SELECT id, name, plugin_id, remote_path, COALESCE(target_library_id, ''), enabled,
		       COALESCE(sync_mode, 'virtual'), COALESCE(local_strm_dir, ''), COALESCE(sync_interval_mins, 0),
		       sync_cursor, COALESCE(last_sync_at, ''), COALESCE(last_attempt_at, ''), COALESCE(last_full_sync_at, ''), COALESCE(next_retry_at, ''),
		       COALESCE(consecutive_errors, 0), COALESCE(sync_checkpoint_json, ''), COALESCE(initial_sync_completed, 0),
		       last_status, last_error, mounted_count, created_at, updated_at
		FROM virtual_mounts
		ORDER BY created_at DESC
	`)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()

	out := make([]virtualMountView, 0)
	for rows.Next() {
		var m virtualMountView
		var en, initDone int
		var cpRaw string
		if err := rows.Scan(&m.ID, &m.Name, &m.PluginID, &m.RemotePath, &m.TargetLibraryID, &en,
			&m.SyncMode, &m.LocalStrmDir, &m.SyncIntervalMins,
			&m.SyncCursor, &m.LastSyncAt, &m.LastAttemptAt, &m.LastFullSyncAt, &m.NextRetryAt,
			&m.ConsecutiveErrors, &cpRaw, &initDone,
			&m.LastStatus, &m.LastError, &m.MountedCount, &m.CreatedAt, &m.UpdatedAt); err != nil {
			continue
		}
		m.LibraryID = m.TargetLibraryID
		if strings.TrimSpace(m.SyncMode) == "" {
			m.SyncMode = strm.SyncModeVirtual
		}
		m.Enabled = en != 0
		m.InitialSyncCompleted = initDone != 0
		m.HasCheckpoint = strings.TrimSpace(cpRaw) != ""
		out = append(out, m)
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": out})
}

func (s *Server) handleCreateVirtualMount(w http.ResponseWriter, r *http.Request) {
	if s.db == nil {
		writeErr(w, http.StatusServiceUnavailable, "数据库未初始化")
		return
	}
	var req struct {
		Name             string `json:"name"`
		PluginID         string `json:"plugin_id"`
		RemotePath       string `json:"remote_path"`
		LibraryID        string `json:"library_id"`
		TargetLibraryID  string `json:"target_library_id"`
		SyncMode         string `json:"sync_mode"`
		LocalStrmDir     string `json:"local_strm_dir"`
		SyncIntervalMins int    `json:"sync_interval_mins"`
		Enabled          *bool  `json:"enabled"`
		AutoSync         *bool  `json:"auto_sync"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体格式无效")
		return
	}
	name := strings.TrimSpace(req.Name)
	pluginID := strings.TrimSpace(req.PluginID)
	remotePath := strings.TrimSpace(req.RemotePath)
	libID := strings.TrimSpace(req.LibraryID)
	if libID == "" {
		libID = strings.TrimSpace(req.TargetLibraryID)
	}
	if name == "" || pluginID == "" || remotePath == "" {
		writeErr(w, http.StatusBadRequest, "name、plugin_id 和 remote_path 为必填项")
		return
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	syncMode, modeErr := strm.NormalizeSyncMode(req.SyncMode)
	if modeErr != nil {
		writeErr(w, http.StatusBadRequest, modeErr.Error())
		return
	}
	syncInterval := req.SyncIntervalMins
	if syncInterval < 0 {
		syncInterval = 0
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	var libArg any
	if libID != "" {
		libArg = libID
	}

	// Check if (plugin_id, remote_path) already exists due to UNIQUE(plugin_id, remote_path).
	var existingID, existingLibID string
	_ = s.db.QueryRowContext(r.Context(),
		`SELECT id, COALESCE(target_library_id, '') FROM virtual_mounts WHERE plugin_id = ? AND remote_path = ? LIMIT 1`,
		pluginID, remotePath,
	).Scan(&existingID, &existingLibID)
	var view virtualMountView
	if existingID != "" {
		if existingLibID == "" && libID != "" {
			if s.strm != nil {
				rebound, rErr := s.strm.RebindOrphanVirtualMount(r.Context(), existingID, strm.VirtualMount{
					Name:             name,
					TargetLibraryID:  libID,
					SyncMode:         syncMode,
					LocalStrmDir:     req.LocalStrmDir,
					SyncIntervalMins: syncInterval,
					Enabled:          enabled,
				})
				if rErr != nil {
					writeErr(w, http.StatusBadRequest, rErr.Error())
					return
				}
				view = toVirtualMountView(*rebound)
			} else {
				if _, uErr := s.db.ExecContext(r.Context(), `
					UPDATE virtual_mounts
					SET name = ?, target_library_id = ?, enabled = ?, sync_mode = ?, local_strm_dir = ?, sync_interval_mins = ?,
					    sync_cursor = '', sync_checkpoint_json = '', next_retry_at = NULL, consecutive_errors = 0,
					    initial_sync_completed = 0, last_status = 'idle', last_error = '', mounted_count = 0, updated_at = ?
					WHERE id = ?
				`, name, libArg, boolToInt(enabled), syncMode, strings.TrimSpace(req.LocalStrmDir), syncInterval, now, existingID); uErr != nil {
					writeErr(w, http.StatusInternalServerError, uErr.Error())
					return
				}
				view = virtualMountView{
					ID:               existingID,
					Name:             name,
					PluginID:         pluginID,
					RemotePath:       remotePath,
					LibraryID:        libID,
					TargetLibraryID:  libID,
					SyncMode:         syncMode,
					LocalStrmDir:     strings.TrimSpace(req.LocalStrmDir),
					SyncIntervalMins: syncInterval,
					Enabled:          enabled,
					LastStatus:       "idle",
					CreatedAt:        now,
					UpdatedAt:        now,
				}
			}
		} else if existingLibID == libID && libID != "" {
			writeErr(w, http.StatusConflict, "该网盘目录已绑定到当前媒体库，无需重复添加")
			return
		} else {
			writeErr(w, http.StatusConflict, "该网盘目录已挂载到其他媒体库，请先移除原挂载后再绑定")
			return
		}
	} else if s.strm != nil {
		created, cErr := s.strm.CreateVirtualMount(r.Context(), strm.VirtualMount{
			Name:             name,
			PluginID:         pluginID,
			RemotePath:       remotePath,
			TargetLibraryID:  libID,
			SyncMode:         syncMode,
			LocalStrmDir:     req.LocalStrmDir,
			SyncIntervalMins: syncInterval,
			Enabled:          enabled,
		})
		if cErr != nil {
			writeErr(w, http.StatusBadRequest, cErr.Error())
			return
		}
		view = toVirtualMountView(*created)
	} else {
		id := "vm_" + crypto.RandomGUID()[:16]
		_, err := s.db.ExecContext(r.Context(), `
			INSERT INTO virtual_mounts(
				id, name, plugin_id, remote_path, target_library_id, enabled,
				sync_mode, local_strm_dir, sync_interval_mins,
				sync_cursor, last_status, last_error, mounted_count, created_at, updated_at
			) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, '', 'idle', '', 0, ?, ?)
		`, id, name, pluginID, remotePath, libArg, boolToInt(enabled), syncMode, strings.TrimSpace(req.LocalStrmDir), syncInterval, now, now)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		view = virtualMountView{
			ID:               id,
			Name:             name,
			PluginID:         pluginID,
			RemotePath:       remotePath,
			LibraryID:        libID,
			TargetLibraryID:  libID,
			SyncMode:         syncMode,
			LocalStrmDir:     strings.TrimSpace(req.LocalStrmDir),
			SyncIntervalMins: syncInterval,
			Enabled:          enabled,
			LastStatus:       "idle",
			CreatedAt:        now,
			UpdatedAt:        now,
		}
	}

	autoSync := req.AutoSync == nil || *req.AutoSync
	if enabled && autoSync && s.tasks != nil && s.strm != nil && s.isStoragePluginRunning(r.Context(), pluginID) {
		mountID := view.ID
		_, _ = s.tasks.Start(context.Background(), "vmount:"+mountID, "cloud_sync", func(ctx context.Context, update func(string)) error {
			update("正在执行首次网盘目录同步")
			_, sErr := s.strm.SyncVirtualMountWithMode(ctx, mountID, "")
			return sErr
		})
	}
	writeJSON(w, http.StatusCreated, view)
}

func (s *Server) handleUpdateVirtualMount(w http.ResponseWriter, r *http.Request) {
	if s.strm == nil {
		writeErr(w, http.StatusServiceUnavailable, "网盘目录同步服务未启用")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	var patch strm.VirtualMountPatch
	if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体格式无效")
		return
	}
	updated, err := s.strm.UpdateVirtualMount(r.Context(), id, patch)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeErr(w, http.StatusNotFound, "网盘目录不存在")
			return
		}
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, toVirtualMountView(*updated))
}

func (s *Server) handleDeleteVirtualMount(w http.ResponseWriter, r *http.Request) {
	if s.db == nil {
		writeErr(w, http.StatusServiceUnavailable, "数据库未初始化")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	purgeStrm := r.URL.Query().Get("purge_strm") == "1" || strings.EqualFold(r.URL.Query().Get("purge_strm"), "true")
	var pluginID, remotePath, targetLibID, syncMode, localStrmDir string
	_ = s.db.QueryRowContext(r.Context(),
		`SELECT plugin_id, remote_path, COALESCE(target_library_id, ''), COALESCE(sync_mode, 'virtual'), COALESCE(local_strm_dir, '') FROM virtual_mounts WHERE id = ?`,
		id,
	).Scan(&pluginID, &remotePath, &targetLibID, &syncMode, &localStrmDir)

	res, err := s.db.ExecContext(r.Context(), `DELETE FROM virtual_mounts WHERE id = ?`, id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		writeErr(w, http.StatusNotFound, "网盘目录不存在")
		return
	}

	if s.strm != nil {
		s.strm.CancelVirtualMountSync(id)
	}

	// Unmount sources belonging to this mount cleanly (preserving user progress on Works).
	if s.workGraph != nil && pluginID != "" {
		var query string
		var args []any
		if strings.EqualFold(syncMode, strm.SyncModeStrm) && localStrmDir != "" {
			query = `SELECT id FROM media_sources WHERE provider_id = ? AND root_path = ? AND kind = 'virtual_strm' AND missing = 0`
			args = []any{pluginID, filepath.Clean(localStrmDir)}
		} else if remotePath != "" {
			query = `SELECT id FROM media_sources WHERE provider_id = ? AND root_path = ? AND source_kind = 'virtual' AND missing = 0`
			args = []any{pluginID, remotePath}
		}
		if query != "" {
			if targetLibID != "" {
				query += ` AND library_id = ?`
				args = append(args, targetLibID)
			}
			if rows, qErr := s.db.QueryContext(r.Context(), query, args...); qErr == nil {
				var srcIDs []string
				for rows.Next() {
					var srcID string
					if rows.Scan(&srcID) == nil && srcID != "" {
						srcIDs = append(srcIDs, srcID)
					}
				}
				_ = rows.Close()
				for _, srcID := range srcIDs {
					_ = s.workGraph.UnmountSource(r.Context(), srcID, false)
				}
			}
		}
	}

	if purgeStrm && strings.EqualFold(syncMode, strm.SyncModeStrm) && localStrmDir != "" && s.cfg != nil {
		managedRoot := filepath.Clean(s.cfg.StrmDir())
		target := filepath.Clean(localStrmDir)
		if rel, rErr := filepath.Rel(managedRoot, target); rErr == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			_ = os.RemoveAll(target)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleSyncVirtualMount(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeErr(w, http.StatusBadRequest, "mount id 不能为空")
		return
	}
	mode := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("mode")))
	if mode != "" && mode != "incremental" && mode != "full" {
		writeErr(w, http.StatusBadRequest, "mode 仅支持 incremental 或 full")
		return
	}
	qAsync := strings.TrimSpace(r.URL.Query().Get("async"))
	isAsync := qAsync == "1" || strings.EqualFold(qAsync, "true")

	if isAsync && s.tasks != nil && s.strm != nil {
		jobID, err := s.tasks.Start(context.Background(), "vmount:"+id, "cloud_sync", func(ctx context.Context, update func(string)) error {
			update("正在同步网盘目录")
			_, sErr := s.strm.SyncVirtualMountWithMode(ctx, id, mode)
			return sErr
		})
		if err != nil {
			writeErr(w, http.StatusConflict, err.Error())
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"job_id": jobID})
		return
	}

	if s.strm == nil {
		writeErr(w, http.StatusBadGateway, "网盘目录同步服务未启用")
		return
	}
	res, err := s.strm.SyncVirtualMountWithMode(r.Context(), id, mode)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) || errors.Is(err, kernel.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "网盘目录不存在")
			return
		}
		var cdErr *strm.RetryCooldownError
		if errors.As(err, &cdErr) {
			retrySec := int(cdErr.RetryAfter.Seconds())
			if retrySec < 1 {
				retrySec = 1
			}
			w.Header().Set("Retry-After", strconv.Itoa(retrySec))
			writeJSON(w, http.StatusConflict, map[string]any{
				"error":       err.Error(),
				"cooldown":    true,
				"retry_after": retrySec,
				"retry_at":    cdErr.RetryAt.UTC().Format(time.RFC3339),
			})
			return
		}
		if res != nil && res.RateLimited {
			writeJSON(w, http.StatusTooManyRequests, map[string]any{
				"error":        err.Error(),
				"rate_limited": true,
				"result":       res,
			})
			return
		}
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleCancelVirtualMountSync(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	canceled := false
	if s.strm != nil {
		canceled = s.strm.CancelVirtualMountSync(id)
	}
	if s.tasks != nil && s.tasks.Cancel("vmount:"+id) {
		canceled = true
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "canceled": canceled})
}

// --- Delivery Traces ---

func (s *Server) handleListDeliveryTraces(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	filter := delivery.TraceFilter{
		WorkID:        strings.TrimSpace(q.Get("work_id")),
		SourceID:      strings.TrimSpace(q.Get("source_id")),
		TargetRef:     strings.TrimSpace(q.Get("target_ref")),
		ClientName:    strings.TrimSpace(q.Get("client_name")),
		Decision:      strings.TrimSpace(q.Get("decision")),
		ExcludeDirect: strings.TrimSpace(q.Get("decision")) == "",
		OnlyErrors:    q.Get("only_errors") == "1" || strings.EqualFold(q.Get("only_errors"), "true"),
		Limit:         parseQueryInt(q.Get("limit"), delivery.DefaultMaxDeliveryTraces),
		Offset:        parseQueryInt(q.Get("offset"), 0),
	}

	var traces []delivery.DeliveryTrace
	var err error
	if s.delivery != nil {
		traces, err = s.delivery.ListTraces(r.Context(), filter)
	} else if s.db != nil {
		traces, err = delivery.NewSQLiteTraceStore(s.db).List(r.Context(), filter)
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if traces == nil {
		traces = []delivery.DeliveryTrace{}
	}
	for i := range traces {
		if traces[i].FallbackReason != "" {
			traces[i].FallbackReason = telemetry.RedactSensitive(delivery.RedactText(traces[i].FallbackReason))
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": traces})
}

// --- M2 Smart Collections ---

func (s *Server) handleListCollections(w http.ResponseWriter, r *http.Request) {
	if s.collections == nil {
		writeJSON(w, http.StatusOK, map[string]any{"items": []kernel.SmartCollection{}})
		return
	}
	userID := ""
	sess := currentAdminSession(r)
	if sess != nil {
		userID = sess.User.ID
	}
	limit := parseQueryInt(r.URL.Query().Get("limit"), 24)
	cols, err := s.collections.ListForUserInLibraries(r.Context(), userID, allowedLibraryIDsForSession(sess), limit)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if cols == nil {
		cols = []kernel.SmartCollection{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": cols})
}

// --- M2 Unified KernelScheduler & RateBudget Status ---

func (s *Server) handleGetSchedulerStatus(w http.ResponseWriter, r *http.Request) {
	jobs := []kernel.SchedulerJobStatus{}
	if s.scheduler != nil {
		if list := s.scheduler.ListJobStatus(); list != nil {
			for i := range list {
				if list[i].LastError != "" {
					list[i].LastError = telemetry.RedactSensitive(delivery.RedactText(list[i].LastError))
				}
			}
			jobs = list
		}
	}
	budgets := []kernel.RateBudgetStatus{}
	if s.rateBudget != nil {
		if list := s.rateBudget.ListProviderStatuses(); list != nil {
			budgets = list
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"jobs":         jobs,
		"rate_budgets": budgets,
	})
}

func schedulerJobRequiredPerm(id string) string {
	switch strings.TrimSpace(id) {
	case "library_scheduled_scans":
		return auth.PermAdminLibraries
	case "playback_session_reap":
		return auth.PermAdminPlayback
	case "livetv_sync":
		return auth.PermAdminLiveTV
	case "discover_cache_prune":
		return auth.PermAdminSettings
	default:
		return auth.PermAdminOrganize
	}
}

func (s *Server) handleRunSchedulerJob(w http.ResponseWriter, r *http.Request) {
	if s.scheduler == nil {
		writeErr(w, http.StatusServiceUnavailable, "内核调度器未初始化")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if sess := currentAdminSession(r); sess == nil || !sess.User.HasPermission(schedulerJobRequiredPerm(id)) {
		writeErr(w, http.StatusForbidden, "当前角色缺少触发该调度任务的权限")
		return
	}
	if err := s.scheduler.RunNow(r.Context(), id); err != nil {
		if errors.Is(err, kernel.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "调度任务不存在")
			return
		}
		if errors.Is(err, kernel.ErrJobRunning) {
			writeErr(w, http.StatusConflict, "该调度任务正在运行中")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func parseQueryInt(raw string, def int) int {
	if raw == "" {
		return def
	}
	v, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || v < 0 {
		return def
	}
	return v
}
