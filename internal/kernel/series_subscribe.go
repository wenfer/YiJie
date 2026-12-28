package kernel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// SeriesReconcileResult reports episode-gap reconciliation outcomes for a series subscription.
type SeriesReconcileResult struct {
	Intent            *WorkIntent        `json:"intent"`
	Season            int                `json:"season"`
	TotalEpisodes     int                `json:"total_episodes"`
	FulfilledEpisodes int                `json:"fulfilled_episodes"`
	MissingEpisodes   []int              `json:"missing_episodes,omitempty"`
	CreatedTasks      []*AcquisitionTask `json:"created_tasks,omitempty"`
	AwaitingEpisodes  []int              `json:"awaiting_episodes,omitempty"`
}

// awaitingConfirmResolveTTL bounds how long a manual-awaiting-confirmation
// subscription is left untouched before reconcile may re-resolve it (R-M13).
const awaitingConfirmResolveTTL = 30 * time.Minute

func (r *Reconciler) awaitingConfirmStillFresh(intent *WorkIntent, now time.Time) bool {
	if intent.State != IntentStateAwaitingConfirm {
		return false
	}
	updated, err := time.Parse(time.RFC3339Nano, intent.UpdatedAt)
	if err != nil {
		if updated, err = time.Parse(time.RFC3339, intent.UpdatedAt); err != nil {
			return false
		}
	}
	return now.Sub(updated) < awaitingConfirmResolveTTL
}

// requestSeriesMetadataEnrichment resets a series Work back to the basic
// enrichment state so the lazy enrichment pipeline re-resolves its metadata
// (and ideally the total episode count) on the next batch.
func (r *Reconciler) requestSeriesMetadataEnrichment(ctx context.Context, seriesWork *Work) {
	if seriesWork == nil || seriesWork.ID == "" {
		return
	}
	if seriesWork.EnrichmentState == EnrichmentEnriched || seriesWork.EnrichmentState == EnrichmentEnriching {
		_, _ = r.db.ExecContext(ctx,
			`UPDATE media_works SET enrichment_state = ?, updated_at = ? WHERE id = ?`,
			string(EnrichmentBasic), r.nowRFC3339(), seriesWork.ID)
	}
}

func (r *Reconciler) ReconcileSeriesSubscription(ctx context.Context, intentID string) (*SeriesReconcileResult, error) {
	intent, err := r.GetIntent(ctx, intentID)
	if err != nil {
		return nil, err
	}
	seriesWork, err := r.graph.GetWork(ctx, intent.WorkID)
	if err != nil {
		return nil, err
	}
	if intent.IntentType != IntentSubscribe || seriesWork.Kind != WorkKindSeries {
		return nil, fmt.Errorf("%w: intent %s is not a series subscription", ErrInvalidInput, intentID)
	}

	// R-M13: never flip a manual candidate the user is still confirming back to
	// resolving (which re-fans-out every resolver); wait for its TTL to expire.
	if r.awaitingConfirmStillFresh(intent, r.nowFn()) {
		updated, gErr := r.GetIntent(ctx, intent.ID)
		if gErr != nil {
			return nil, gErr
		}
		return &SeriesReconcileResult{
			Intent:            updated,
			Season:            intent.TargetSeason,
			TotalEpisodes:     intent.TotalEpisodes,
			FulfilledEpisodes: intent.FulfilledEpisodes,
		}, nil
	}

	season := intent.TargetSeason
	if season <= 0 {
		season = 1
	}

	targetEps, err := r.resolveTargetEpisodeNumbers(ctx, seriesWork, intent, season)
	if err != nil {
		return nil, err
	}
	playableMap, err := r.listPlayableSeriesEpisodes(ctx, seriesWork.ID, season)
	if err != nil {
		return nil, err
	}

	var missingEps []int
	fulfilledCount := 0
	for _, ep := range targetEps {
		if _, ok := playableMap[ep]; ok {
			fulfilledCount++
		} else {
			missingEps = append(missingEps, ep)
		}
	}
	totalCount := len(targetEps)

	if err := r.persistSeriesProgress(ctx, intent.ID, season, targetEps, fulfilledCount, totalCount); err != nil {
		return nil, err
	}

	// R-M13: unknown episode count — no metadata, no child episodes, no user
	// hint. Trigger metadata enrichment instead of the old `[1]` fallback that
	// permanently limited tracking to episode one.
	if totalCount == 0 {
		r.requestSeriesMetadataEnrichment(ctx, seriesWork)
		_ = r.updateIntentState(ctx, intent.ID, intent.UserID, intent.WorkID, intent.State, intent.State,
			"awaiting series metadata enrichment to determine episode count", nil)
		updated, gErr := r.GetIntent(ctx, intent.ID)
		if gErr != nil {
			return nil, gErr
		}
		return &SeriesReconcileResult{
			Intent:        updated,
			Season:        season,
			TotalEpisodes: 0,
		}, nil
	}

	// All target episodes are already playable!
	if len(missingEps) == 0 && totalCount > 0 {
		if err := r.updateIntentState(ctx, intent.ID, intent.UserID, intent.WorkID, intent.State, IntentStateFulfilled,
			fmt.Sprintf("all S%02d episodes playable (%d/%d)", season, fulfilledCount, totalCount), nil); err != nil {
			return nil, err
		}
		updated, err := r.GetIntent(ctx, intent.ID)
		return &SeriesReconcileResult{
			Intent:            updated,
			Season:            season,
			TotalEpisodes:     totalCount,
			FulfilledEpisodes: fulfilledCount,
		}, err
	}

	if r.resolver == nil {
		_ = r.updateIntentState(ctx, intent.ID, intent.UserID, intent.WorkID, intent.State, IntentStateFailed, "no candidate resolver configured", nil)
		return nil, fmt.Errorf("%w: candidate resolver not configured", ErrInvalidInput)
	}

	profile, err := GetQualityProfile(ctx, r.db, intent.QualityProfileID)
	if err != nil {
		def := DefaultQualityProfile()
		profile = &def
	}

	if err := r.updateIntentState(ctx, intent.ID, intent.UserID, intent.WorkID, intent.State, IntentStateResolving,
		fmt.Sprintf("reconciling %d missing S%02d episodes", len(missingEps), season), nil); err != nil {
		return nil, err
	}

	var createdTasks []*AcquisitionTask
	var awaitingEps []int
	var awaitingCandidates []ScoredCandidate
	activeTasksCount := 0

	for _, epNum := range missingEps {
		epWork, err := r.graph.UpsertWork(ctx, UpsertWorkInput{
			Kind:          WorkKindEpisode,
			ParentWorkID:  seriesWork.ID,
			CanonicalKeys: DeriveEpisodeCanonicalKeys(seriesWork, season, epNum),
			Title:         fmt.Sprintf("%s S%02dE%02d", seriesWork.Title, season, epNum),
			Year:          seriesWork.Year,
			SeasonNumber:  season,
			EpisodeNumber: epNum,
		})
		if err != nil {
			return nil, err
		}

		// Do not submit duplicate transfers for episodes already acquiring.
		if active, err := r.hasActiveAcquisitionTask(ctx, intent.ID, epWork.ID); err == nil && active {
			activeTasksCount++
			continue
		}

		resolverKey, err := r.allowResolverBudget()
		if err != nil {
			awaitingEps = append(awaitingEps, epNum)
			continue
		}
		cands, err := r.resolver.ResolveCandidates(ctx, ResolveRequest{
			Work:          *epWork,
			SeasonNumber:  season,
			EpisodeNumber: epNum,
			Quality:       *profile,
		})
		if err != nil {
			if r.recordResolverRateLimited(err) {
				awaitingEps = append(awaitingEps, epNum)
				continue
			}
			return nil, err
		}
		if r.budget != nil && resolverKey != "" {
			r.budget.RecordSuccess(resolverKey)
		}
		ranked := RankCandidates(*profile, cands)
		if len(ranked) == 0 {
			awaitingEps = append(awaitingEps, epNum)
			continue
		}

		top := ranked[0]
		if intent.AutonomyMode == AutonomyAuto && top.Eligible {
			task, _, err := r.submitEpisodeTransfer(ctx, intent, epWork.ID, top.Candidate)
			if err != nil {
				if errors.Is(err, ErrRateLimited) {
					awaitingEps = append(awaitingEps, epNum)
					awaitingCandidates = append(awaitingCandidates, ranked...)
					continue
				}
				return nil, err
			}
			createdTasks = append(createdTasks, task)
			if task.State == AcqStateCompleted {
				fulfilledCount++
			} else {
				activeTasksCount++
			}
		} else {
			awaitingEps = append(awaitingEps, epNum)
			awaitingCandidates = append(awaitingCandidates, ranked...)
		}
	}

	// Re-check playable count in case transfers completed synchronously.
	if playableAfter, err := r.listPlayableSeriesEpisodes(ctx, seriesWork.ID, season); err == nil {
		fulfilledCount = 0
		var stillMissing []int
		for _, ep := range targetEps {
			if _, ok := playableAfter[ep]; ok {
				fulfilledCount++
			} else {
				stillMissing = append(stillMissing, ep)
			}
		}
		missingEps = stillMissing
	}
	_ = r.persistSeriesProgress(ctx, intent.ID, season, targetEps, fulfilledCount, totalCount)

	var nextState IntentState
	var reason string
	switch {
	case len(missingEps) == 0 && totalCount > 0:
		nextState = IntentStateFulfilled
		reason = fmt.Sprintf("all S%02d episodes playable (%d/%d)", season, fulfilledCount, totalCount)
	case activeTasksCount > 0 || len(createdTasks) > 0:
		nextState = IntentStateAcquiring
		reason = fmt.Sprintf("acquiring S%02d episodes (%d/%d ready)", season, fulfilledCount, totalCount)
	default:
		nextState = IntentStateAwaitingConfirm
		reason = fmt.Sprintf("awaiting confirmation for %d S%02d episodes", len(awaitingEps), season)
	}

	if err := r.updateIntentState(ctx, intent.ID, intent.UserID, intent.WorkID, IntentStateResolving, nextState, reason, awaitingCandidates); err != nil {
		return nil, err
	}

	updated, err := r.GetIntent(ctx, intent.ID)
	return &SeriesReconcileResult{
		Intent:            updated,
		Season:            season,
		TotalEpisodes:     totalCount,
		FulfilledEpisodes: fulfilledCount,
		MissingEpisodes:   missingEps,
		CreatedTasks:      createdTasks,
		AwaitingEpisodes:  awaitingEps,
	}, err
}

func (r *Reconciler) submitEpisodeTransfer(ctx context.Context, intent *WorkIntent, episodeWorkID string, cand Candidate) (*AcquisitionTask, *MediaSource, error) {
	if r.transfer == nil {
		return nil, nil, fmt.Errorf("%w: transfer submitter not configured", ErrInvalidInput)
	}
	targetProvider := intent.TargetProviderID
	if targetProvider == "" {
		targetProvider = cand.ProviderHint
	}
	if r.budget != nil && targetProvider != "" {
		if ok, retryAfter := r.budget.Allow(targetProvider); !ok {
			return nil, nil, fmt.Errorf("%w: provider %s retry after %s", ErrRateLimited, targetProvider, retryAfter)
		}
	}

	task, res, err := r.submitTransferTracked(ctx, intent, episodeWorkID, cand, targetProvider)
	if err != nil {
		if r.recordIfRateLimited(targetProvider, err) {
			return nil, nil, fmt.Errorf("%w: %v", ErrRateLimited, err)
		}
		return nil, nil, err
	}
	if r.budget != nil && targetProvider != "" {
		r.budget.RecordSuccess(targetProvider)
	}

	r.emitAcquisitionUpdated(task)

	if res.ImmediateSource != nil {
		return r.CompleteAcquisition(ctx, task.ID, *res.ImmediateSource)
	}
	return task, nil, nil
}

func (r *Reconciler) markIntentAfterAcquisitionComplete(ctx context.Context, intent *WorkIntent, task *AcquisitionTask, sourceID string) error {
	if intent.IntentType == IntentSubscribe && task.WorkID != intent.WorkID {
		_, _, err := r.refreshSeriesSubscriptionProgress(ctx, intent, "acquired episode source "+sourceID)
		return err
	}
	return r.updateIntentState(ctx, intent.ID, intent.UserID, intent.WorkID, intent.State, IntentStateFulfilled, "acquired source "+sourceID, nil)
}

func (r *Reconciler) refreshSeriesSubscriptionProgress(ctx context.Context, intent *WorkIntent, reason string) (int, int, error) {
	seriesWork, err := r.graph.GetWork(ctx, intent.WorkID)
	if err != nil || seriesWork.Kind != WorkKindSeries {
		return intent.FulfilledEpisodes, intent.TotalEpisodes, err
	}
	season := intent.TargetSeason
	if season <= 0 {
		season = 1
	}
	targetEps, err := r.resolveTargetEpisodeNumbers(ctx, seriesWork, intent, season)
	if err != nil {
		return 0, 0, err
	}
	playableMap, err := r.listPlayableSeriesEpisodes(ctx, seriesWork.ID, season)
	if err != nil {
		return 0, 0, err
	}
	fulfilled := 0
	for _, ep := range targetEps {
		if _, ok := playableMap[ep]; ok {
			fulfilled++
		}
	}
	total := len(targetEps)
	if err := r.persistSeriesProgress(ctx, intent.ID, season, targetEps, fulfilled, total); err != nil {
		return fulfilled, total, err
	}

	nextState := intent.State
	if total > 0 && fulfilled >= total {
		nextState = IntentStateFulfilled
	} else if nextState == IntentStateFulfilled && fulfilled < total {
		nextState = IntentStateWanted
	}
	if nextState != intent.State || reason != "" {
		_ = r.updateIntentState(ctx, intent.ID, intent.UserID, intent.WorkID, intent.State, nextState, reason, nil)
	}
	return fulfilled, total, nil
}

// ReconcileDueSubscriptions reconciles all active subscribe intents whose work or target episodes
// are not yet fully fulfilled. Designed to be called periodically by KernelScheduler.
func (r *Reconciler) ReconcileDueSubscriptions(ctx context.Context) (int, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, work_id FROM work_intents
		WHERE intent_type = 'subscribe'
		  AND (state IN ('wanted', 'awaiting_confirm', 'acquiring', 'failed') OR (total_episodes > 0 AND fulfilled_episodes < total_episodes))
		ORDER BY updated_at ASC
		LIMIT 100
	`)
	if err != nil {
		return 0, err
	}
	type subRef struct {
		intentID string
		workID   string
	}
	var refs []subRef
	for rows.Next() {
		var sr subRef
		if rows.Scan(&sr.intentID, &sr.workID) == nil {
			refs = append(refs, sr)
		}
	}
	_ = rows.Close()

	reconciled := 0
	var firstErr error
	for _, ref := range refs {
		if ctx.Err() != nil {
			return reconciled, ctx.Err()
		}
		w, err := r.graph.GetWork(ctx, ref.workID)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if w.Kind == WorkKindSeries {
			if _, err := r.ReconcileSeriesSubscription(ctx, ref.intentID); err != nil {
				if !errors.Is(err, ErrRateLimited) && firstErr == nil {
					firstErr = err
				}
				continue
			}
		} else {
			if _, err := r.ReconcileIntent(ctx, ref.intentID); err != nil {
				if !errors.Is(err, ErrRateLimited) && firstErr == nil {
					firstErr = err
				}
				continue
			}
		}
		reconciled++
	}
	return reconciled, firstErr
}

// pollWaitCap bounds how long PollActiveAcquisitions blocks waiting for one
// provider token before skipping to the next task (R-M14).
const pollWaitCap = 30 * time.Second

// PollActiveAcquisitions polls all pending/running acquisition tasks, mounting completed assets
// and respecting per-provider RateBudget cooldowns. Designed for KernelScheduler.
func (r *Reconciler) PollActiveAcquisitions(ctx context.Context) (int, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, COALESCE(target_provider_id, '') FROM acquisition_tasks
		WHERE state IN ('pending', 'running')
		ORDER BY updated_at ASC
		LIMIT 100
	`)
	if err != nil {
		return 0, err
	}
	type taskRef struct {
		id       string
		provider string
	}
	var refs []taskRef
	for rows.Next() {
		var tr taskRef
		if rows.Scan(&tr.id, &tr.provider) == nil && tr.id != "" {
			refs = append(refs, tr)
		}
	}
	_ = rows.Close()

	polled := 0
	var firstErr error
	for _, ref := range refs {
		if ctx.Err() != nil {
			return polled, ctx.Err()
		}
		// R-M14: block (bounded) for a provider token instead of burning
		// through the whole task list with non-blocking Allow denials, which
		// collapsed poll throughput to roughly one task per job interval.
		if r.budget != nil && ref.provider != "" {
			if err := r.budget.WaitAvailable(ctx, ref.provider, pollWaitCap); err != nil {
				if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrRateLimited) {
					continue
				}
				return polled, err
			}
		}
		if _, err := r.PollAcquisition(ctx, ref.id); err != nil {
			if errors.Is(err, ErrRateLimited) {
				continue
			}
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		polled++
	}
	return polled, firstErr
}

func (r *Reconciler) resolveTargetEpisodeNumbers(ctx context.Context, seriesWork *Work, intent *WorkIntent, season int) ([]int, error) {
	if len(intent.TargetEpisodes) > 0 {
		return normalizePositiveInts(intent.TargetEpisodes), nil
	}
	if intent.TotalEpisodes > 0 {
		return makeEpisodeRange(1, intent.TotalEpisodes), nil
	}
	if seriesWork.Metadata != nil {
		if v, ok := metadataInt(seriesWork.Metadata, "episode_count"); ok && v > 0 {
			return makeEpisodeRange(1, v), nil
		}
	}
	// Check existing child episode works for this series & season.
	rows, err := r.db.QueryContext(ctx, `
		SELECT DISTINCT episode_number FROM media_works
		WHERE kind = 'episode' AND season_number = ? AND episode_number > 0
		  AND (parent_work_id = ? OR parent_work_id IN (SELECT id FROM media_works WHERE kind = 'season' AND parent_work_id = ?))
		ORDER BY episode_number ASC
	`, season, seriesWork.ID, seriesWork.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var eps []int
	maxEp := 0
	for rows.Next() {
		var n int
		if rows.Scan(&n) == nil && n > 0 {
			eps = append(eps, n)
			if n > maxEp {
				maxEp = n
			}
		}
	}
	if maxEp > 0 {
		return makeEpisodeRange(1, maxEp), nil
	}
	// R-M13: never fall back to tracking only episode one. The caller triggers
	// metadata enrichment when the target list is empty.
	return []int{}, nil
}

func (r *Reconciler) listPlayableSeriesEpisodes(ctx context.Context, seriesWorkID string, season int) (map[int]string, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT mw.id, mw.episode_number
		FROM media_works mw
		WHERE mw.kind = 'episode'
		  AND mw.season_number = ?
		  AND mw.episode_number > 0
		  AND (mw.parent_work_id = ? OR mw.parent_work_id IN (SELECT id FROM media_works WHERE kind = 'season' AND parent_work_id = ?))
		  AND EXISTS (
		      SELECT 1 FROM media_sources ms
		      WHERE ms.work_id = mw.id AND ms.missing = 0 AND ms.health_state != 'unavailable'
		  )
	`, season, seriesWorkID, seriesWorkID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make(map[int]string)
	for rows.Next() {
		var id string
		var ep int
		if rows.Scan(&id, &ep) == nil {
			out[ep] = id
		}
	}
	return out, rows.Err()
}

func (r *Reconciler) hasActiveAcquisitionTask(ctx context.Context, intentID, workID string) (bool, error) {
	var cnt int
	err := r.db.QueryRowContext(ctx, `
		SELECT COUNT(1) FROM acquisition_tasks
		WHERE intent_id = ? AND work_id = ? AND state IN ('pending', 'running')
	`, intentID, workID).Scan(&cnt)
	return cnt > 0, err
}

func (r *Reconciler) persistSeriesProgress(ctx context.Context, intentID string, season int, targetEps []int, fulfilled, total int) error {
	rawEps, _ := json.Marshal(normalizePositiveInts(targetEps))
	_, err := r.db.ExecContext(ctx, `
		UPDATE work_intents SET
			target_season = ?,
			target_episodes_json = ?,
			fulfilled_episodes = ?,
			total_episodes = ?,
			updated_at = ?
		WHERE id = ?
	`, season, string(rawEps), fulfilled, total, r.nowRFC3339(), intentID)
	return err
}

func normalizePositiveInts(in []int) []int {
	if len(in) == 0 {
		return []int{}
	}
	seen := make(map[int]struct{}, len(in))
	out := make([]int, 0, len(in))
	for _, v := range in {
		if v <= 0 {
			continue
		}
		if _, ok := seen[v]; ok {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	slices.Sort(out)
	return out
}

func makeEpisodeRange(start, end int) []int {
	if end < start {
		return []int{}
	}
	out := make([]int, 0, end-start+1)
	for i := start; i <= end; i++ {
		out = append(out, i)
	}
	return out
}

func metadataInt(m map[string]any, key string) (int, bool) {
	raw, ok := m[key]
	if !ok || raw == nil {
		return 0, false
	}
	switch v := raw.(type) {
	case int:
		return v, true
	case int64:
		return int(v), true
	case float64:
		return int(v), true
	case json.Number:
		i, err := v.Int64()
		return int(i), err == nil
	default:
		s := strings.TrimSpace(fmt.Sprintf("%v", v))
		var parsed int
		if _, err := fmt.Sscanf(s, "%d", &parsed); err == nil {
			return parsed, true
		}
		return 0, false
	}
}
