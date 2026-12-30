package kernel

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// IntentType differentiates one-time acquisition wants from ongoing series subscriptions.
type IntentType string

const (
	IntentWant      IntentType = "want"
	IntentSubscribe IntentType = "subscribe"
)

// AutonomyMode controls whether high-confidence candidates auto-transfer or pause for approval.
type AutonomyMode string

const (
	AutonomyAuto   AutonomyMode = "auto"
	AutonomyManual AutonomyMode = "manual"
)

// IntentState represents the declarative lifecycle state of a WorkIntent.
type IntentState string

const (
	IntentStateWanted          IntentState = "wanted"
	IntentStateResolving       IntentState = "resolving"
	IntentStateAwaitingConfirm IntentState = "awaiting_confirm"
	IntentStateAcquiring       IntentState = "acquiring"
	IntentStateFulfilled       IntentState = "fulfilled"
	IntentStateFailed          IntentState = "failed"
)

// AcquisitionState tracks an individual transfer execution task.
type AcquisitionState string

const (
	AcqStatePending   AcquisitionState = "pending"
	AcqStateRunning   AcquisitionState = "running"
	AcqStateCompleted AcquisitionState = "completed"
	AcqStateFailed    AcquisitionState = "failed"
	AcqStateCancelled AcquisitionState = "cancelled"
)

// ErrRateLimited indicates a provider budget cooldown prevented immediate upstream execution.
var ErrRateLimited = errors.New("kernel: provider rate limited")

// ProviderRateLimitError associates a rate-limit error with the exact RateBudget
// key (such as a resolver plugin ID or transfer provider ID) so Reconciler
// records backoff on the offending key rather than cross-contaminating another provider.
type ProviderRateLimitError struct {
	ProviderID        string
	RetryAfter        time.Duration
	LocalBudgetDenial bool
	Err               error
}

func (e *ProviderRateLimitError) Error() string {
	if e == nil {
		return ErrRateLimited.Error()
	}
	if e.Err != nil {
		if e.ProviderID != "" {
			return fmt.Sprintf("%s: provider %s: %v", ErrRateLimited.Error(), e.ProviderID, e.Err)
		}
		return fmt.Sprintf("%s: %v", ErrRateLimited.Error(), e.Err)
	}
	if e.ProviderID != "" {
		return fmt.Sprintf("%s: provider %s", ErrRateLimited.Error(), e.ProviderID)
	}
	return ErrRateLimited.Error()
}

func (e *ProviderRateLimitError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

func (e *ProviderRateLimitError) Is(target error) bool {
	return target == ErrRateLimited
}

// ResolverKeyProvider is an optional interface that a CandidateResolver may
// implement to declare the RateBudget key (typically resolverPluginID) used for
// both admission gating and rate-limit backoff recording.
type ResolverKeyProvider interface {
	ResolverRateLimitKey() string
}

// WorkIntent stores a user's declarative desired state for a canonical Work.
type WorkIntent struct {
	ID                string            `json:"id"`
	UserID            string            `json:"user_id"`
	WorkID            string            `json:"work_id"`
	IntentType        IntentType        `json:"intent_type"`
	AutonomyMode      AutonomyMode      `json:"autonomy_mode"`
	QualityProfileID  string            `json:"quality_profile_id"`
	TargetProviderID  string            `json:"target_provider_id,omitempty"`
	TargetLibraryID   string            `json:"target_library_id,omitempty"`
	TargetSeason      int               `json:"target_season,omitempty"`
	TargetEpisodes    []int             `json:"target_episodes,omitempty"`
	FulfilledEpisodes int               `json:"fulfilled_episodes,omitempty"`
	TotalEpisodes     int               `json:"total_episodes,omitempty"`
	State             IntentState       `json:"state"`
	LastReason        string            `json:"last_reason,omitempty"`
	Candidates        []ScoredCandidate `json:"candidates,omitempty"`
	CreatedAt         string            `json:"created_at"`
	UpdatedAt         string            `json:"updated_at"`
}

// AcquisitionTask records a single transfer attempt spawned by a WorkIntent.
type AcquisitionTask struct {
	ID               string           `json:"id"`
	IntentID         string           `json:"intent_id"`
	WorkID           string           `json:"work_id"`
	ResolverPluginID string           `json:"resolver_plugin_id,omitempty"`
	TransferPluginID string           `json:"transfer_plugin_id,omitempty"`
	ExternalTaskID   string           `json:"external_task_id,omitempty"`
	Candidate        Candidate        `json:"candidate"`
	TargetProviderID string           `json:"target_provider_id,omitempty"`
	State            AcquisitionState `json:"state"`
	ProgressPct      int              `json:"progress_pct"`
	BoundSourceID    string           `json:"bound_source_id,omitempty"`
	ErrorDetail      string           `json:"error_detail,omitempty"`
	CreatedAt        string           `json:"created_at"`
	UpdatedAt        string           `json:"updated_at"`
}

// ResolveRequest passes canonical Work identity and quality preferences to a CandidateResolver.
type ResolveRequest struct {
	Work          Work
	SeasonNumber  int
	EpisodeNumber int
	Quality       QualityProfile
}

// CandidateResolver decouples the kernel Reconciler from external resolver plugin implementations.
type CandidateResolver interface {
	ResolveCandidates(ctx context.Context, req ResolveRequest) ([]Candidate, error)
}

// TransferSubmitRequest requests a TransferSubmitter to acquire a selected candidate for WorkID.
type TransferSubmitRequest struct {
	IntentID         string
	WorkID           string
	Candidate        Candidate
	TargetProviderID string
	TargetLibraryID  string
	TargetDir        string
	Options          map[string]string
}

// TransferArtifact describes one individual file/episode produced by a multi-artifact transfer.
type TransferArtifact struct {
	SourceKind    SourceKind
	RemoteRef     string
	LocalPath     string
	Label         string
	SeasonNumber  int
	EpisodeNumber int
	TechProfile   TechProfile
}

// TransferMountedAsset describes the resulting storage location produced by a completed transfer.
type TransferMountedAsset struct {
	ProviderID  string
	SourceKind  SourceKind
	RemoteRef   string
	FilePath    string
	RootPath    string
	StrmTarget  string
	TechProfile TechProfile
	Priority    int
}

// TransferSubmitResult is returned by TransferSubmitter.SubmitTransfer.
type TransferSubmitResult struct {
	TransferPluginID string
	ExternalTaskID   string
	TargetProviderID string
	ImmediateSource  *TransferMountedAsset
}

// TransferStatusResult is returned by TransferSubmitter.GetTransferStatus.
type TransferStatusResult struct {
	State        AcquisitionState
	ProgressPct  int
	ErrorDetail  string
	MountedAsset *TransferMountedAsset
	Artifacts    []TransferArtifact
}

// TransferSubmitter decouples the kernel Reconciler from external transfer/download plugins.
type TransferSubmitter interface {
	SubmitTransfer(ctx context.Context, req TransferSubmitRequest) (*TransferSubmitResult, error)
	GetTransferStatus(ctx context.Context, transferPluginID, externalTaskID string) (*TransferStatusResult, error)
	CancelTransfer(ctx context.Context, transferPluginID, externalTaskID string) error
}

// CreateIntentInput specifies desired state parameters for CreateIntent.
type CreateIntentInput struct {
	UserID           string
	WorkID           string
	IntentType       IntentType
	AutonomyMode     AutonomyMode
	QualityProfileID string
	TargetProviderID string
	TargetLibraryID  string
	TargetSeason     int
	TargetEpisodes   []int
	TotalEpisodes    int
}

// ListIntentsFilter filters WorkIntent queries.
type ListIntentsFilter struct {
	UserID string
	WorkID string
	State  IntentState
	Limit  int
	Offset int
}

// ReconcileResult summarizes the outcome of a ReconcileIntent pass.
type ReconcileResult struct {
	Intent     *WorkIntent       `json:"intent"`
	Task       *AcquisitionTask  `json:"task,omitempty"`
	Source     *MediaSource      `json:"source,omitempty"`
	Candidates []ScoredCandidate `json:"candidates,omitempty"`
}

// LocalIntakeRequest describes a locally downloaded artifact ready to enter the library graph.
type LocalIntakeRequest struct {
	SourcePath      string
	Work            *Work
	TargetLibraryID string
	SeasonNumber    int
	EpisodeNumber   int
	CandidateTitle  string
}

// LocalIntakeResult describes the canonical library placement after local intake processing.
type LocalIntakeResult struct {
	FinalPath string
	RootPath  string
	LibraryID string
	ModeUsed  string
	SizeBytes int64
	Note      string
}

// LocalIntakeHandler validates and ingests local downloader artifacts (e.g. hardlink, copy, move, or readonly mount).
type LocalIntakeHandler interface {
	IntakeLocalFile(ctx context.Context, req LocalIntakeRequest) (*LocalIntakeResult, error)
}

// ReconcilerConfig supplies optional pluggable adapters to the Reconciler.
type ReconcilerConfig struct {
	Resolver    CandidateResolver
	Transfer    TransferSubmitter
	Budget      *RateBudget
	LocalIntake LocalIntakeHandler
}

// Reconciler drives declarative WorkIntent transitions using pluggable resolver and transfer adapters.
type Reconciler struct {
	db          *sql.DB
	graph       *WorkGraph
	bus         *EventBus
	resolver    CandidateResolver
	transfer    TransferSubmitter
	budget      *RateBudget
	localIntake LocalIntakeHandler
	nowFn       func() time.Time
}

// NewReconciler creates a declarative intent Reconciler.
func NewReconciler(db *sql.DB, graph *WorkGraph, bus *EventBus, cfg ReconcilerConfig) *Reconciler {
	return &Reconciler{
		db:          db,
		graph:       graph,
		bus:         bus,
		resolver:    cfg.Resolver,
		transfer:    cfg.Transfer,
		budget:      cfg.Budget,
		localIntake: cfg.LocalIntake,
		nowFn:       func() time.Time { return time.Now().UTC() },
	}
}

func (r *Reconciler) nowRFC3339() string {
	return r.nowFn().UTC().Format(time.RFC3339Nano)
}

// StartEventListener subscribes to TopicSourceMounted and TopicSourceRemoved on the EventBus:
//   - TopicSourceMounted: auto-fulfills open intents when a playable source is mounted externally.
//   - TopicSourceRemoved: downgrades fulfilled intents back to wanted ("source_removed") if zero healthy sources remain.
//
// Call the returned stop function (or cancel ctx) to detach cleanly.
func (r *Reconciler) StartEventListener(ctx context.Context) func() {
	if r.bus == nil {
		return func() {}
	}
	mountedCh, unsubMounted := r.bus.Subscribe(TopicSourceMounted, CoreSubscriberBuffer)
	removedCh, unsubRemoved := r.bus.Subscribe(TopicSourceRemoved, CoreSubscriberBuffer)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for mountedCh != nil || removedCh != nil {
			select {
			case <-ctx.Done():
				return
			case evt, ok := <-mountedCh:
				if !ok {
					mountedCh = nil
					continue
				}
				payload, ok := evt.Payload.(SourceMountedEvent)
				if !ok || payload.WorkID == "" || payload.UpdatedOnly {
					continue
				}
				_ = r.fulfillOpenIntentsForWork(ctx, payload.WorkID, "source mounted: "+payload.SourceID)
			case evt, ok := <-removedCh:
				if !ok {
					removedCh = nil
					continue
				}
				payload, ok := evt.Payload.(SourceRemovedEvent)
				if !ok || payload.WorkID == "" {
					continue
				}
				_ = r.handleSourceRemovedForWork(ctx, payload.WorkID)
			}
		}
	}()
	return func() {
		unsubMounted()
		unsubRemoved()
		<-done
	}
}

func (r *Reconciler) handleSourceRemovedForWork(ctx context.Context, workID string) error {
	intents, err := r.ListIntents(ctx, ListIntentsFilter{WorkID: workID, Limit: 100})
	if err != nil {
		return err
	}
	_, playErr := r.graph.BestPlayableSource(ctx, workID)
	hasPlayable := playErr == nil
	for _, it := range intents {
		if it.State == IntentStateFulfilled && !hasPlayable {
			_ = r.updateIntentState(ctx, it.ID, it.UserID, it.WorkID, it.State, IntentStateWanted, "source_removed", nil)
		}
	}
	// If this work is a child episode/season of a series, refresh parent subscription progress.
	if w, err := r.graph.GetWork(ctx, workID); err == nil && w.ParentWorkID != "" {
		parentID := w.ParentWorkID
		if pw, pErr := r.graph.GetWork(ctx, parentID); pErr == nil && pw.Kind == WorkKindSeason && pw.ParentWorkID != "" {
			parentID = pw.ParentWorkID
		}
		if parentIntents, pErr := r.ListIntents(ctx, ListIntentsFilter{WorkID: parentID, Limit: 50}); pErr == nil {
			for _, pit := range parentIntents {
				if pit.IntentType == IntentSubscribe {
					_, _, _ = r.refreshSeriesSubscriptionProgress(ctx, &pit, "source_removed")
				}
			}
		}
	}
	return nil
}

func (r *Reconciler) fulfillOpenIntentsForWork(ctx context.Context, workID, reason string) error {
	intents, err := r.ListIntents(ctx, ListIntentsFilter{WorkID: workID, Limit: 100})
	if err != nil {
		return err
	}
	work, _ := r.graph.GetWork(ctx, workID)
	for _, it := range intents {
		if it.State == IntentStateFulfilled {
			continue
		}
		// R-M13: a series-level subscribe intent must not be marked fulfilled
		// merely because one child episode became playable. Gap-based progress
		// decides fulfillment for series subscriptions.
		if it.IntentType == IntentSubscribe && work != nil && work.Kind == WorkKindSeries {
			_, _, _ = r.refreshSeriesSubscriptionProgress(ctx, &it, reason)
			continue
		}
		if _, err := r.graph.BestPlayableSource(ctx, workID); err == nil {
			_ = r.updateIntentState(ctx, it.ID, it.UserID, it.WorkID, it.State, IntentStateFulfilled, reason, nil)
		}
	}
	// If this work is a child episode/season of a series, refresh any parent series subscription progress.
	if w, err := r.graph.GetWork(ctx, workID); err == nil && w.ParentWorkID != "" {
		parentID := w.ParentWorkID
		if pw, pErr := r.graph.GetWork(ctx, parentID); pErr == nil && pw.Kind == WorkKindSeason && pw.ParentWorkID != "" {
			parentID = pw.ParentWorkID
		}
		parentIntents, pErr := r.ListIntents(ctx, ListIntentsFilter{WorkID: parentID, Limit: 50})
		if pErr == nil {
			for _, pit := range parentIntents {
				if pit.IntentType == IntentSubscribe {
					_, _, _ = r.refreshSeriesSubscriptionProgress(ctx, &pit, reason)
				}
			}
		}
	}
	return nil
}

// CreateIntent creates or updates a user's declarative Want / Subscribe intent for a Work.
func (r *Reconciler) CreateIntent(ctx context.Context, in CreateIntentInput) (*WorkIntent, error) {
	if strings.TrimSpace(in.UserID) == "" || strings.TrimSpace(in.WorkID) == "" {
		return nil, fmt.Errorf("%w: user_id and work_id are required", ErrInvalidInput)
	}
	if in.IntentType == "" {
		in.IntentType = IntentWant
	}
	if in.IntentType != IntentWant && in.IntentType != IntentSubscribe {
		return nil, fmt.Errorf("%w: invalid intent_type %q", ErrInvalidInput, in.IntentType)
	}
	if in.AutonomyMode == "" {
		in.AutonomyMode = AutonomyManual
	}
	if in.AutonomyMode != AutonomyAuto && in.AutonomyMode != AutonomyManual {
		return nil, fmt.Errorf("%w: invalid autonomy_mode %q", ErrInvalidInput, in.AutonomyMode)
	}
	profileID := strings.TrimSpace(in.QualityProfileID)
	if profileID == "" {
		profileID = "balanced_1080p"
	}

	if _, err := r.graph.GetWork(ctx, in.WorkID); err != nil {
		return nil, err
	}

	now := r.nowRFC3339()
	targetEps := normalizePositiveInts(in.TargetEpisodes)
	targetEpsJSON, _ := json.Marshal(targetEps)
	totalEps := in.TotalEpisodes
	if totalEps <= 0 && len(targetEps) > 0 {
		totalEps = len(targetEps)
	}

	var existingID, prevState string
	err := r.db.QueryRowContext(ctx,
		`SELECT id, state FROM work_intents WHERE user_id = ? AND work_id = ?`,
		in.UserID, in.WorkID,
	).Scan(&existingID, &prevState)

	if err == nil && existingID != "" {
		nextState := IntentState(prevState)
		if nextState == IntentStateFailed {
			nextState = IntentStateWanted
		}
		_, err = r.db.ExecContext(ctx, `
			UPDATE work_intents SET
				intent_type = ?,
				autonomy_mode = ?,
				quality_profile_id = ?,
				target_provider_id = CASE WHEN ? != '' THEN ? ELSE target_provider_id END,
				target_library_id = CASE WHEN ? != '' THEN ? ELSE target_library_id END,
				target_season = CASE WHEN ? > 0 THEN ? ELSE target_season END,
				target_episodes_json = CASE WHEN ? != '[]' THEN ? ELSE target_episodes_json END,
				total_episodes = CASE WHEN ? > 0 THEN ? ELSE total_episodes END,
				state = ?,
				updated_at = ?
			WHERE id = ?
		`, string(in.IntentType), string(in.AutonomyMode), profileID,
			in.TargetProviderID, in.TargetProviderID,
			in.TargetLibraryID, in.TargetLibraryID,
			in.TargetSeason, in.TargetSeason,
			string(targetEpsJSON), string(targetEpsJSON),
			totalEps, totalEps,
			string(nextState), now, existingID)
		if err != nil {
			return nil, fmt.Errorf("update work_intents: %w", err)
		}
		intent, err := r.GetIntent(ctx, existingID)
		if err != nil {
			return nil, err
		}
		r.emitIntentChanged(intent, IntentState(prevState), "intent updated")
		return intent, nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}

	intentID := newKernelID("int")
	_, err = r.db.ExecContext(ctx, `
		INSERT INTO work_intents(
			id, user_id, work_id, intent_type, autonomy_mode, quality_profile_id,
			target_provider_id, target_library_id, target_season, target_episodes_json,
			fulfilled_episodes, total_episodes, state, last_reason, candidates_json, created_at, updated_at
		) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?, ?, '', '[]', ?, ?)
	`, intentID, in.UserID, in.WorkID, string(in.IntentType), string(in.AutonomyMode), profileID,
		in.TargetProviderID, in.TargetLibraryID, in.TargetSeason, string(targetEpsJSON),
		totalEps, string(IntentStateWanted), now, now)
	if err != nil {
		return nil, fmt.Errorf("insert work_intents: %w", err)
	}

	intent, err := r.GetIntent(ctx, intentID)
	if err != nil {
		return nil, err
	}
	r.emitIntentChanged(intent, "", "intent created")
	return intent, nil
}

// GetIntent loads a WorkIntent by ID.
func (r *Reconciler) GetIntent(ctx context.Context, intentID string) (*WorkIntent, error) {
	it, err := scanIntentRow(r.db.QueryRowContext(ctx, selectIntentBaseQuery+` WHERE id = ?`, intentID))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("%w: intent %s", ErrNotFound, intentID)
		}
		return nil, err
	}
	return it, nil
}

// ListIntents lists WorkIntents matching the provided filter.
func (r *Reconciler) ListIntents(ctx context.Context, f ListIntentsFilter) ([]WorkIntent, error) {
	var where []string
	var args []any
	if f.UserID != "" {
		where = append(where, "user_id = ?")
		args = append(args, f.UserID)
	}
	if f.WorkID != "" {
		where = append(where, "work_id = ?")
		args = append(args, f.WorkID)
	}
	if f.State != "" {
		where = append(where, "state = ?")
		args = append(args, string(f.State))
	}
	q := selectIntentBaseQuery
	if len(where) > 0 {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	q += " ORDER BY updated_at DESC, id ASC"
	limit := f.Limit
	if limit <= 0 {
		limit = 50
	}
	q += " LIMIT ? OFFSET ?"
	args = append(args, limit, max(0, f.Offset))

	rows, err := r.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []WorkIntent
	for rows.Next() {
		it, err := scanIntentRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *it)
	}
	return out, rows.Err()
}

const selectIntentBaseQuery = `
SELECT id, user_id, work_id, intent_type, autonomy_mode, quality_profile_id,
       target_provider_id, target_library_id, target_season, target_episodes_json,
       fulfilled_episodes, total_episodes, state, last_reason, candidates_json, created_at, updated_at
FROM work_intents`

func scanIntentRow(row interface{ Scan(dest ...any) error }) (*WorkIntent, error) {
	var it WorkIntent
	var itType, mode, state, targetEpsJSON, candsJSON string
	if err := row.Scan(
		&it.ID, &it.UserID, &it.WorkID, &itType, &mode, &it.QualityProfileID,
		&it.TargetProviderID, &it.TargetLibraryID, &it.TargetSeason, &targetEpsJSON,
		&it.FulfilledEpisodes, &it.TotalEpisodes, &state, &it.LastReason, &candsJSON,
		&it.CreatedAt, &it.UpdatedAt,
	); err != nil {
		return nil, err
	}
	it.IntentType = IntentType(itType)
	it.AutonomyMode = AutonomyMode(mode)
	it.State = IntentState(state)
	_ = json.Unmarshal([]byte(targetEpsJSON), &it.TargetEpisodes)
	_ = json.Unmarshal([]byte(candsJSON), &it.Candidates)
	return &it, nil
}

// ReconcileIntent compares desired state against actual mounted sources for intentID:
//  1. If a healthy playable source is already mounted on the Work, auto-fulfills immediately.
//  2. Otherwise resolves candidates via CandidateResolver and scores them with QualityProfile.
//  3. In auto mode with an eligible high-confidence top candidate, submits transfer automatically.
//  4. In manual mode or when no candidate passes confidence/quality gates, pauses in awaiting_confirm.
func (r *Reconciler) ReconcileIntent(ctx context.Context, intentID string) (*ReconcileResult, error) {
	intent, err := r.GetIntent(ctx, intentID)
	if err != nil {
		return nil, err
	}
	work, err := r.graph.GetWork(ctx, intent.WorkID)
	if err != nil {
		return nil, err
	}

	// Series subscriptions use episode-gap reconciliation.
	if intent.IntentType == IntentSubscribe && work.Kind == WorkKindSeries {
		sRes, err := r.ReconcileSeriesSubscription(ctx, intent.ID)
		if err != nil {
			return nil, err
		}
		out := &ReconcileResult{
			Intent:     sRes.Intent,
			Candidates: sRes.Intent.Candidates,
		}
		if len(sRes.CreatedTasks) > 0 {
			out.Task = sRes.CreatedTasks[0]
		}
		return out, nil
	}

	// Step 1: Auto-fulfill if a healthy playable source is already mounted.
	if src, err := r.graph.BestPlayableSource(ctx, work.ID); err == nil && src != nil {
		if err := r.updateIntentState(ctx, intent.ID, intent.UserID, intent.WorkID, intent.State, IntentStateFulfilled, "playable source already mounted", nil); err != nil {
			return nil, err
		}
		updated, err := r.GetIntent(ctx, intent.ID)
		if err != nil {
			return nil, err
		}
		return &ReconcileResult{Intent: updated, Source: src}, nil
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

	// Step 2: Gate resolver budget before transitioning to resolving, then fetch candidates.
	resolverKey, rlErr := r.allowResolverBudget()
	if rlErr != nil {
		_ = r.updateIntentState(ctx, intent.ID, intent.UserID, intent.WorkID, intent.State, IntentStateWanted, "resolver rate limited: "+rlErr.Error(), nil)
		return nil, rlErr
	}

	prevState := intent.State
	if err := r.updateIntentState(ctx, intent.ID, intent.UserID, intent.WorkID, prevState, IntentStateResolving, "resolving candidates", nil); err != nil {
		return nil, err
	}

	candidates, err := r.resolver.ResolveCandidates(ctx, ResolveRequest{
		Work:          *work,
		SeasonNumber:  work.SeasonNumber,
		EpisodeNumber: work.EpisodeNumber,
		Quality:       *profile,
	})
	if err != nil {
		if r.recordResolverRateLimited(err) {
			_ = r.updateIntentState(ctx, intent.ID, intent.UserID, intent.WorkID, IntentStateResolving, IntentStateWanted, "resolver rate limited: "+err.Error(), nil)
			return nil, fmt.Errorf("%w: %v", ErrRateLimited, err)
		}
		_ = r.updateIntentState(ctx, intent.ID, intent.UserID, intent.WorkID, IntentStateResolving, IntentStateFailed, "resolve failed: "+err.Error(), nil)
		return nil, err
	}
	if r.budget != nil && resolverKey != "" {
		r.budget.RecordSuccess(resolverKey)
	}

	ranked := RankCandidates(*profile, candidates)
	if len(ranked) == 0 {
		if err := r.updateIntentState(ctx, intent.ID, intent.UserID, intent.WorkID, IntentStateResolving, IntentStateFailed, "no candidates found", ranked); err != nil {
			return nil, err
		}
		updated, err := r.GetIntent(ctx, intent.ID)
		return &ReconcileResult{Intent: updated, Candidates: ranked}, err
	}

	// Step 3: Decide between automatic transfer and human confirmation pause.
	top := ranked[0]
	if intent.AutonomyMode == AutonomyAuto && top.Eligible {
		task, src, err := r.submitCandidateTransfer(ctx, intent, top.Candidate, ranked)
		if err != nil {
			return nil, err
		}
		updated, err := r.GetIntent(ctx, intent.ID)
		return &ReconcileResult{
			Intent:     updated,
			Task:       task,
			Source:     src,
			Candidates: ranked,
		}, err
	}

	reason := "awaiting manual selection"
	if intent.AutonomyMode == AutonomyAuto && !top.Eligible {
		reason = "top candidate rejected by policy: " + strings.Join(top.RejectReasons, ", ")
	}
	if err := r.updateIntentState(ctx, intent.ID, intent.UserID, intent.WorkID, IntentStateResolving, IntentStateAwaitingConfirm, reason, ranked); err != nil {
		return nil, err
	}
	updated, err := r.GetIntent(ctx, intent.ID)
	return &ReconcileResult{Intent: updated, Candidates: ranked}, err
}

// ConfirmCandidate approves a specific candidate from an intent's scored list and starts transfer.
func (r *Reconciler) ConfirmCandidate(ctx context.Context, intentID, candidateID string) (*AcquisitionTask, error) {
	intent, err := r.GetIntent(ctx, intentID)
	if err != nil {
		return nil, err
	}
	var chosen *Candidate
	for i := range intent.Candidates {
		if intent.Candidates[i].Candidate.CandidateID == candidateID {
			c := intent.Candidates[i].Candidate
			chosen = &c
			break
		}
	}
	if chosen == nil {
		return nil, fmt.Errorf("%w: candidate %s not found on intent %s", ErrNotFound, candidateID, intentID)
	}
	task, _, err := r.submitCandidateTransfer(ctx, intent, *chosen, intent.Candidates)
	return task, err
}

func (r *Reconciler) submitCandidateTransfer(ctx context.Context, intent *WorkIntent, cand Candidate, ranked []ScoredCandidate) (*AcquisitionTask, *MediaSource, error) {
	if r.transfer == nil {
		_ = r.updateIntentState(ctx, intent.ID, intent.UserID, intent.WorkID, intent.State, IntentStateFailed, "no transfer submitter configured", ranked)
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

	task, res, err := r.submitTransferTracked(ctx, intent, intent.WorkID, cand, targetProvider)
	if err != nil {
		if r.recordIfRateLimited(targetProvider, err) {
			_ = r.updateIntentState(ctx, intent.ID, intent.UserID, intent.WorkID, intent.State, IntentStateWanted, "transfer rate limited: "+err.Error(), ranked)
			return nil, nil, fmt.Errorf("%w: %v", ErrRateLimited, err)
		}
		_ = r.updateIntentState(ctx, intent.ID, intent.UserID, intent.WorkID, intent.State, IntentStateFailed, "transfer submit failed: "+err.Error(), ranked)
		return nil, nil, err
	}
	if r.budget != nil && targetProvider != "" {
		r.budget.RecordSuccess(targetProvider)
	}

	taskID := task.ID
	if err := r.updateIntentState(ctx, intent.ID, intent.UserID, intent.WorkID, intent.State, IntentStateAcquiring, "transfer submitted: "+taskID, ranked); err != nil {
		return nil, nil, err
	}
	r.emitAcquisitionUpdated(task)

	if res.ImmediateSource != nil {
		completedTask, src, err := r.CompleteAcquisition(ctx, taskID, *res.ImmediateSource)
		return completedTask, src, err
	}
	return task, nil, nil
}

// submitTransferTracked persists a pending acquisition task with an idempotency key BEFORE calling
// external SubmitTransfer, then binds external_task_id afterwards. This avoids orphan remote tasks
// when local DB writes fail, and compensates via CancelTransfer if binding fails after remote accept.
func (r *Reconciler) submitTransferTracked(ctx context.Context, intent *WorkIntent, workID string, cand Candidate, targetProvider string) (*AcquisitionTask, *TransferSubmitResult, error) {
	now := r.nowRFC3339()
	taskID := newKernelID("acq")
	candJSON, _ := json.Marshal(cand)
	if _, err := r.db.ExecContext(ctx, `
		INSERT INTO acquisition_tasks(
			id, intent_id, work_id, resolver_plugin_id, transfer_plugin_id, external_task_id,
			candidate_json, target_provider_id, state, progress_pct, bound_source_id, error_detail,
			created_at, updated_at, idempotency_key, artifact_progress_json
		) VALUES(?, ?, ?, ?, '', '', ?, ?, ?, 0, '', '', ?, ?, ?, '{}')
	`, taskID, intent.ID, workID, cand.ResolverPluginID, string(candJSON), targetProvider, string(AcqStatePending),
		now, now, taskID); err != nil {
		return nil, nil, fmt.Errorf("pre-insert acquisition_tasks before external submit: %w", err)
	}

	submitCtx := ctx
	if submitCtx == nil {
		submitCtx = context.Background()
	}
	opts := map[string]string{"idempotency_key": taskID}
	res, err := r.transfer.SubmitTransfer(submitCtx, TransferSubmitRequest{
		IntentID:         intent.ID,
		WorkID:           workID,
		Candidate:        cand,
		TargetProviderID: targetProvider,
		TargetLibraryID:  intent.TargetLibraryID,
		Options:          opts,
	})
	if err != nil {
		now = r.nowRFC3339()
		_, _ = r.db.ExecContext(ctx, `UPDATE acquisition_tasks SET state = ?, error_detail = ?, updated_at = ? WHERE id = ?`,
			string(AcqStateFailed), clipKernelText(err.Error(), 512), now, taskID)
		return nil, nil, err
	}
	if res == nil {
		now = r.nowRFC3339()
		_, _ = r.db.ExecContext(ctx, `UPDATE acquisition_tasks SET state = ?, error_detail = ?, updated_at = ? WHERE id = ?`,
			string(AcqStateFailed), "transfer submit returned nil result", now, taskID)
		return nil, nil, errors.New("transfer submit returned nil result")
	}

	now = r.nowRFC3339()
	_, uErr := r.db.ExecContext(ctx, `
		UPDATE acquisition_tasks SET
			transfer_plugin_id = ?, external_task_id = ?, target_provider_id = ?,
			state = ?, progress_pct = 0, error_detail = '', updated_at = ?
		WHERE id = ?
	`, res.TransferPluginID, res.ExternalTaskID, firstNonEmptyStr(res.TargetProviderID, targetProvider),
		string(AcqStateRunning), now, taskID)
	if uErr != nil {
		// Remote task accepted but local binding failed: compensate by cancelling the remote task.
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		_ = r.transfer.CancelTransfer(cctx, res.TransferPluginID, res.ExternalTaskID)
		cancel()
		_, _ = r.db.ExecContext(ctx, `UPDATE acquisition_tasks SET state = ?, error_detail = ?, updated_at = ? WHERE id = ?`,
			string(AcqStateFailed), "failed to bind external task id; cancel requested: "+clipKernelText(uErr.Error(), 256), now, taskID)
		return nil, nil, fmt.Errorf("bind external_task_id after transfer submit: %w", uErr)
	}

	task, err := r.GetAcquisitionTask(ctx, taskID)
	if err != nil {
		return nil, nil, err
	}
	return task, res, nil
}

func firstNonEmptyStr(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

func clipKernelText(s string, maxLen int) string {
	s = strings.TrimSpace(s)
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen]
}

type artifactProgressEntry struct {
	SourceID     string `json:"source_id,omitempty"`
	FinalPath    string `json:"final_path,omitempty"`
	RootPath     string `json:"root_path,omitempty"`
	LibraryID    string `json:"library_id,omitempty"`
	TargetWorkID string `json:"target_work_id,omitempty"`
}

func (r *Reconciler) loadArtifactProgress(ctx context.Context, taskID string) map[string]artifactProgressEntry {
	out := make(map[string]artifactProgressEntry)
	var raw string
	if err := r.db.QueryRowContext(ctx, `SELECT COALESCE(artifact_progress_json, '') FROM acquisition_tasks WHERE id = ?`, taskID).Scan(&raw); err != nil || raw == "" {
		return out
	}
	_ = json.Unmarshal([]byte(raw), &out)
	if out == nil {
		out = make(map[string]artifactProgressEntry)
	}
	return out
}

func (r *Reconciler) saveArtifactProgress(ctx context.Context, taskID string, progress map[string]artifactProgressEntry) error {
	raw, err := json.Marshal(progress)
	if err != nil {
		return err
	}
	_, err = r.db.ExecContext(ctx, `UPDATE acquisition_tasks SET artifact_progress_json = ?, updated_at = ? WHERE id = ?`,
		string(raw), r.nowRFC3339(), taskID)
	return err
}

// PollAcquisition queries the TransferSubmitter for the current status of taskID.
// When the transfer reports completion with a mounted asset, it calls CompleteAcquisition automatically.
func (r *Reconciler) PollAcquisition(ctx context.Context, taskID string) (*AcquisitionTask, error) {
	task, err := r.GetAcquisitionTask(ctx, taskID)
	if err != nil {
		return nil, err
	}
	if task.State == AcqStateCompleted || task.State == AcqStateFailed || task.State == AcqStateCancelled {
		return task, nil
	}
	if strings.TrimSpace(task.ExternalTaskID) == "" {
		// Pre-inserted submission row whose external submit is still in-flight or failed to bind.
		return task, nil
	}
	if r.transfer == nil {
		return nil, fmt.Errorf("%w: transfer submitter not configured", ErrInvalidInput)
	}
	if r.budget != nil && task.TargetProviderID != "" {
		if ok, retryAfter := r.budget.Allow(task.TargetProviderID); !ok {
			return nil, fmt.Errorf("%w: provider %s retry after %s", ErrRateLimited, task.TargetProviderID, retryAfter)
		}
	}

	st, err := r.transfer.GetTransferStatus(ctx, task.TransferPluginID, task.ExternalTaskID)
	if err != nil {
		if r.recordIfRateLimited(task.TargetProviderID, err) {
			return nil, fmt.Errorf("%w: %v", ErrRateLimited, err)
		}
		return nil, err
	}
	if r.budget != nil && task.TargetProviderID != "" {
		r.budget.RecordSuccess(task.TargetProviderID)
	}

	if st.State == AcqStateCompleted && (len(st.Artifacts) > 0 || st.MountedAsset != nil) {
		if len(st.Artifacts) > 0 {
			completed, _, err := r.completeAcquisitionArtifacts(ctx, taskID, st.MountedAsset, st.Artifacts)
			return completed, err
		}
		completed, _, err := r.CompleteAcquisition(ctx, taskID, *st.MountedAsset)
		return completed, err
	}

	now := r.nowRFC3339()
	pct := st.ProgressPct
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	_, err = r.db.ExecContext(ctx, `
		UPDATE acquisition_tasks SET state = ?, progress_pct = ?, error_detail = ?, updated_at = ? WHERE id = ?
	`, string(st.State), pct, st.ErrorDetail, now, taskID)
	if err != nil {
		return nil, err
	}

	if st.State == AcqStateFailed || st.State == AcqStateCancelled {
		if intent, iErr := r.GetIntent(ctx, task.IntentID); iErr == nil {
			reason := st.ErrorDetail
			if reason == "" {
				reason = "acquisition " + string(st.State)
			}
			_ = r.updateIntentState(ctx, intent.ID, intent.UserID, intent.WorkID, intent.State, IntentStateFailed, reason, nil)
		}
	}

	updated, err := r.GetAcquisitionTask(ctx, taskID)
	if err != nil {
		return nil, err
	}
	r.emitAcquisitionUpdated(updated)
	return updated, nil
}

func (r *Reconciler) completeAcquisitionArtifacts(ctx context.Context, taskID string, base *TransferMountedAsset, artifacts []TransferArtifact) (*AcquisitionTask, []*MediaSource, error) {
	task, err := r.GetAcquisitionTask(ctx, taskID)
	if err != nil {
		return nil, nil, err
	}
	intent, err := r.GetIntent(ctx, task.IntentID)
	if err != nil {
		return nil, nil, err
	}
	parentWork, _ := r.graph.GetWork(ctx, task.WorkID)
	seriesWork := parentWork
	if parentWork != nil && parentWork.Kind == WorkKindEpisode && parentWork.ParentWorkID != "" {
		if sw, sErr := r.graph.GetWork(ctx, parentWork.ParentWorkID); sErr == nil && sw != nil && sw.Kind == WorkKindSeries {
			seriesWork = sw
		}
	}

	sourceKind := SourceKindVirtual
	providerID := task.TargetProviderID
	priority := 0
	if base != nil {
		if base.SourceKind != "" {
			sourceKind = base.SourceKind
		}
		if base.ProviderID != "" {
			providerID = base.ProviderID
		}
		priority = base.Priority
	}
	if providerID == "" {
		providerID = task.TransferPluginID
	}

	progress := r.loadArtifactProgress(ctx, taskID)
	persistProgress := func() {
		_ = r.saveArtifactProgress(ctx, taskID, progress)
	}

	var mounted []*MediaSource
	for _, art := range artifacts {
		artLocalPath := strings.TrimSpace(art.LocalPath)
		ref := strings.TrimSpace(art.RemoteRef)
		if ref == "" {
			ref = artLocalPath
		}
		if ref == "" && artLocalPath == "" {
			continue
		}

		artSourceKind := art.SourceKind
		if artSourceKind == "" {
			if artLocalPath != "" {
				artSourceKind = SourceKindLocal
			} else {
				artSourceKind = sourceKind
			}
		}

		targetWork := parentWork
		targetWorkID := task.WorkID
		season := art.SeasonNumber
		epNum := art.EpisodeNumber
		if seriesWork != nil && seriesWork.Kind == WorkKindSeries && (art.SeasonNumber > 0 || art.EpisodeNumber > 0) {
			if season <= 0 {
				season = intent.TargetSeason
				if season <= 0 {
					season = 1
				}
			}
			epTitle := strings.TrimSpace(art.Label)
			if epTitle == "" {
				epTitle = fmt.Sprintf("%s S%02dE%02d", seriesWork.Title, season, epNum)
			}
			if epWork, uErr := r.graph.UpsertWork(ctx, UpsertWorkInput{
				Kind:          WorkKindEpisode,
				ParentWorkID:  seriesWork.ID,
				CanonicalKeys: DeriveEpisodeCanonicalKeys(seriesWork, season, epNum),
				Title:         epTitle,
				Year:          seriesWork.Year,
				SeasonNumber:  season,
				EpisodeNumber: epNum,
			}); uErr == nil && epWork != nil {
				targetWork = epWork
				targetWorkID = epWork.ID
			}
		}

		tp := art.TechProfile
		if tp.Resolution == "" {
			tp.Resolution = task.Candidate.Resolution
		}
		if tp.VideoCodec == "" {
			tp.VideoCodec = task.Candidate.Codec
		}
		if tp.HDR == "" {
			tp.HDR = task.Candidate.HDR
		}

		libID := intent.TargetLibraryID
		filePath := ""
		rootPath := ""
		skipIntake := false
		if ent, ok := progress[ref]; ok {
			if ent.SourceID != "" {
				if src, gErr := r.graph.GetSource(ctx, ent.SourceID); gErr == nil && src != nil {
					mounted = append(mounted, src)
					continue
				}
			}
			// Previously ingested (e.g. moved to library) but mount not yet recorded: skip re-intake.
			if ent.FinalPath != "" || ent.RootPath != "" || ent.LibraryID != "" {
				skipIntake = true
				filePath = ent.FinalPath
				rootPath = ent.RootPath
				if ent.LibraryID != "" {
					libID = ent.LibraryID
				}
				if ent.TargetWorkID != "" {
					targetWorkID = ent.TargetWorkID
				}
			}
		}

		if artSourceKind == SourceKindLocal {
			localPath := artLocalPath
			if localPath == "" && base != nil {
				localPath = strings.TrimSpace(base.FilePath)
			}
			if localPath == "" && !skipIntake {
				return nil, mounted, fmt.Errorf("local artifact %s missing local_path", ref)
			}
			if !skipIntake {
				filePath = localPath
				if r.localIntake != nil {
					intakeRes, iErr := r.localIntake.IntakeLocalFile(ctx, LocalIntakeRequest{
						SourcePath:      localPath,
						Work:            targetWork,
						TargetLibraryID: libID,
						SeasonNumber:    season,
						EpisodeNumber:   epNum,
						CandidateTitle:  task.Candidate.Title,
					})
					if iErr != nil {
						return nil, mounted, fmt.Errorf("intake local artifact %s: %w", localPath, iErr)
					}
					if intakeRes != nil {
						if strings.TrimSpace(intakeRes.FinalPath) != "" {
							filePath = strings.TrimSpace(intakeRes.FinalPath)
						}
						if strings.TrimSpace(intakeRes.RootPath) != "" {
							rootPath = strings.TrimSpace(intakeRes.RootPath)
						}
						if strings.TrimSpace(intakeRes.LibraryID) != "" {
							libID = strings.TrimSpace(intakeRes.LibraryID)
						}
						if tp.SizeBytes == 0 && intakeRes.SizeBytes > 0 {
							tp.SizeBytes = intakeRes.SizeBytes
						}
					}
				}
				progress[ref] = artifactProgressEntry{
					FinalPath:    filePath,
					RootPath:     rootPath,
					LibraryID:    libID,
					TargetWorkID: targetWorkID,
				}
				persistProgress()
			}
		} else if base != nil && len(artifacts) == 1 && strings.TrimSpace(base.FilePath) != "" {
			filePath = strings.TrimSpace(base.FilePath)
			rootPath = strings.TrimSpace(base.RootPath)
		}

		src, mErr := r.graph.MountSource(ctx, MountSourceInput{
			WorkID:      targetWorkID,
			LibraryID:   libID,
			ProviderID:  providerID,
			SourceKind:  artSourceKind,
			RemoteRef:   ref,
			RootPath:    rootPath,
			FilePath:    filePath,
			TechProfile: tp,
			Priority:    priority,
			HealthState: HealthHealthy,
		})
		if mErr != nil {
			return nil, mounted, fmt.Errorf("mount artifact %s: %w", ref, mErr)
		}
		progress[ref] = artifactProgressEntry{
			SourceID:     src.ID,
			FinalPath:    filePath,
			RootPath:     rootPath,
			LibraryID:    libID,
			TargetWorkID: targetWorkID,
		}
		persistProgress()
		mounted = append(mounted, src)
	}
	if len(mounted) == 0 && base != nil {
		t, s, err := r.CompleteAcquisition(ctx, taskID, *base)
		if s != nil {
			return t, []*MediaSource{s}, err
		}
		return t, nil, err
	}
	boundID := ""
	if len(mounted) > 0 {
		boundID = mounted[0].ID
	}

	now := r.nowRFC3339()
	_, err = r.db.ExecContext(ctx, `
		UPDATE acquisition_tasks SET
			state = ?,
			progress_pct = 100,
			bound_source_id = ?,
			error_detail = '',
			updated_at = ?
		WHERE id = ?
	`, string(AcqStateCompleted), boundID, now, taskID)
	if err != nil {
		return nil, mounted, err
	}
	if err := r.markIntentAfterAcquisitionComplete(ctx, intent, task, boundID); err != nil {
		return nil, mounted, err
	}
	updatedTask, err := r.GetAcquisitionTask(ctx, taskID)
	if err != nil {
		return nil, mounted, err
	}
	r.emitAcquisitionUpdated(updatedTask)
	return updatedTask, mounted, nil
}

func (r *Reconciler) resolverBudgetKey() string {
	if r.resolver != nil {
		if kp, ok := r.resolver.(ResolverKeyProvider); ok {
			if k := strings.TrimSpace(kp.ResolverRateLimitKey()); k != "" {
				return k
			}
		}
	}
	return "resolver"
}

func (r *Reconciler) allowResolverBudget() (string, error) {
	key := r.resolverBudgetKey()
	if r.budget == nil || key == "" {
		return key, nil
	}
	if ok, retryAfter := r.budget.Allow(key); !ok {
		return key, fmt.Errorf("%w: resolver %s retry after %s", ErrRateLimited, key, retryAfter)
	}
	return key, nil
}

// recordResolverRateLimited records backoff strictly against the resolver's
// RateBudget key (preferring an explicit plugin/provider key carried in err,
// then ResolverKeyProvider, else "resolver") — never against TargetProviderID.
func (r *Reconciler) recordResolverRateLimited(err error) bool {
	return r.recordIfRateLimited(r.resolverBudgetKey(), err)
}

func extractRateLimitPluginID(err error) string {
	if err == nil {
		return ""
	}
	var pErr *ProviderRateLimitError
	if errors.As(err, &pErr) && strings.TrimSpace(pErr.ProviderID) != "" {
		return strings.TrimSpace(pErr.ProviderID)
	}
	// Match pluginmgr's local budget denial format: "plugin <id> rate ..."
	msg := err.Error()
	const marker = "plugin "
	if idx := strings.Index(msg, marker); idx >= 0 {
		rest := msg[idx+len(marker):]
		if sp := strings.IndexByte(rest, ' '); sp > 0 {
			after := strings.ToLower(strings.TrimSpace(rest[sp+1:]))
			if strings.HasPrefix(after, "rate ") {
				return strings.TrimSpace(rest[:sp])
			}
		}
	}
	return ""
}

// IsLocalRateBudgetDenial reports whether err is a local RateBudget pacing/cooldown denial
// (which must not extend remote backoff).
func IsLocalRateBudgetDenial(err error) bool {
	if err == nil {
		return false
	}
	var pErr *ProviderRateLimitError
	if errors.As(err, &pErr) && pErr.LocalBudgetDenial {
		return true
	}
	lower := strings.ToLower(err.Error())
	return strings.Contains(lower, "rate limited, retry after")
}

// rateLimitHTTP429Pattern matches an HTTP 429 status code only when it appears in
// a status/error context (or directly followed by 429 phrasing), so unrelated
// numeric IDs containing "429" are never misclassified as rate limits.
var rateLimitHTTP429Pattern = regexp.MustCompile(`(?i)(?:(?:^|\b(?:http(?:\s+status)?|status(?:\s+code)?|upstream|error|code|desc)\s*[:=]?\s*)429\b|\b429\s+(?:too\s+many\s+requests|rate\s+limit(?:ed)?)\b)`)

var rateLimitErrorTokens = []string{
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
	"风控",
	"限流",
	"频繁",
}

// IsRateLimitError reports whether err represents a structured rate-limit or
// risk-control signal (sentinel ErrRateLimited, HTTP 429 with status context, or
// explicit rate-limit/risk-control tokens).
func IsRateLimitError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrRateLimited) {
		return true
	}
	msg := strings.ToLower(err.Error())
	if rateLimitHTTP429Pattern.MatchString(msg) {
		return true
	}
	for _, token := range rateLimitErrorTokens {
		if strings.Contains(msg, token) {
			return true
		}
	}
	return false
}

func (r *Reconciler) recordIfRateLimited(providerID string, err error) bool {
	if err == nil {
		return false
	}
	isRL := IsRateLimitError(err)
	if isRL && r.budget != nil && !IsLocalRateBudgetDenial(err) {
		var retryAfter time.Duration
		var pErr *ProviderRateLimitError
		if errors.As(err, &pErr) {
			retryAfter = pErr.RetryAfter
		}
		prov := extractRateLimitPluginID(err)
		if prov == "" {
			prov = strings.TrimSpace(providerID)
		}
		if prov == "" {
			prov = "resolver"
		}
		r.budget.RecordRateLimit(prov, retryAfter)
	}
	return isRL
}

// CompleteAcquisition binds the transfer result directly as a MediaSource carrying the known work_id
// with zero filename re-guessing, marks the acquisition task completed, and fulfills the intent.
func (r *Reconciler) CompleteAcquisition(ctx context.Context, taskID string, asset TransferMountedAsset) (*AcquisitionTask, *MediaSource, error) {
	task, err := r.GetAcquisitionTask(ctx, taskID)
	if err != nil {
		return nil, nil, err
	}
	intent, err := r.GetIntent(ctx, task.IntentID)
	if err != nil {
		return nil, nil, err
	}

	sourceKind := asset.SourceKind
	if sourceKind == "" {
		sourceKind = SourceKindVirtual
	}
	providerID := asset.ProviderID
	if providerID == "" {
		providerID = task.TargetProviderID
	}
	if providerID == "" {
		providerID = task.TransferPluginID
	}

	tp := asset.TechProfile
	if tp.Resolution == "" {
		tp.Resolution = task.Candidate.Resolution
	}
	if tp.VideoCodec == "" {
		tp.VideoCodec = task.Candidate.Codec
	}
	if tp.HDR == "" {
		tp.HDR = task.Candidate.HDR
	}
	if tp.SizeBytes == 0 {
		tp.SizeBytes = task.Candidate.SizeBytes
	}
	if len(tp.SubtitleTags) == 0 && len(task.Candidate.SubtitleTags) > 0 {
		tp.SubtitleTags = append([]string(nil), task.Candidate.SubtitleTags...)
	}

	libID := intent.TargetLibraryID
	filePath := strings.TrimSpace(asset.FilePath)
	rootPath := strings.TrimSpace(asset.RootPath)
	if sourceKind == SourceKindLocal {
		if filePath == "" && filepath.IsAbs(strings.TrimSpace(asset.RemoteRef)) {
			filePath = strings.TrimSpace(asset.RemoteRef)
		}
		if filePath == "" {
			return nil, nil, fmt.Errorf("local acquisition %s missing file_path", taskID)
		}
		if r.localIntake != nil {
			work, _ := r.graph.GetWork(ctx, task.WorkID)
			season, epNum := 0, 0
			if work != nil {
				season = work.SeasonNumber
				epNum = work.EpisodeNumber
			}
			intakeRes, iErr := r.localIntake.IntakeLocalFile(ctx, LocalIntakeRequest{
				SourcePath:      filePath,
				Work:            work,
				TargetLibraryID: libID,
				SeasonNumber:    season,
				EpisodeNumber:   epNum,
				CandidateTitle:  task.Candidate.Title,
			})
			if iErr != nil {
				return nil, nil, fmt.Errorf("intake local asset for work %s: %w", task.WorkID, iErr)
			}
			if intakeRes != nil {
				if strings.TrimSpace(intakeRes.FinalPath) != "" {
					filePath = strings.TrimSpace(intakeRes.FinalPath)
				}
				if strings.TrimSpace(intakeRes.RootPath) != "" {
					rootPath = strings.TrimSpace(intakeRes.RootPath)
				}
				if strings.TrimSpace(intakeRes.LibraryID) != "" {
					libID = strings.TrimSpace(intakeRes.LibraryID)
				}
				if tp.SizeBytes == 0 && intakeRes.SizeBytes > 0 {
					tp.SizeBytes = intakeRes.SizeBytes
				}
			}
		}
	}

	src, err := r.graph.MountSource(ctx, MountSourceInput{
		WorkID:      task.WorkID,
		LibraryID:   libID,
		ProviderID:  providerID,
		SourceKind:  sourceKind,
		RemoteRef:   asset.RemoteRef,
		RootPath:    rootPath,
		FilePath:    filePath,
		StrmTarget:  asset.StrmTarget,
		TechProfile: tp,
		Priority:    asset.Priority,
		HealthState: HealthHealthy,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("mount acquired source for work %s: %w", task.WorkID, err)
	}

	now := r.nowRFC3339()
	_, err = r.db.ExecContext(ctx, `
		UPDATE acquisition_tasks SET
			state = ?,
			progress_pct = 100,
			bound_source_id = ?,
			error_detail = '',
			updated_at = ?
		WHERE id = ?
	`, string(AcqStateCompleted), src.ID, now, taskID)
	if err != nil {
		return nil, src, err
	}

	if err := r.markIntentAfterAcquisitionComplete(ctx, intent, task, src.ID); err != nil {
		return nil, src, err
	}

	updatedTask, err := r.GetAcquisitionTask(ctx, taskID)
	if err != nil {
		return nil, src, err
	}
	r.emitAcquisitionUpdated(updatedTask)
	return updatedTask, src, nil
}

// GetAcquisitionTask loads an AcquisitionTask by ID.
func (r *Reconciler) GetAcquisitionTask(ctx context.Context, taskID string) (*AcquisitionTask, error) {
	t, err := scanAcquisitionTaskRow(r.db.QueryRowContext(ctx, selectAcquisitionTaskBaseQuery+` WHERE id = ?`, taskID))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("%w: acquisition task %s", ErrNotFound, taskID)
		}
		return nil, err
	}
	return t, nil
}

// ListAcquisitionTasks returns acquisition tasks for an intent (or all recent tasks if intentID is empty).
func (r *Reconciler) ListAcquisitionTasks(ctx context.Context, intentID string) ([]AcquisitionTask, error) {
	q := selectAcquisitionTaskBaseQuery
	var args []any
	if intentID != "" {
		q += ` WHERE intent_id = ?`
		args = append(args, intentID)
	}
	q += ` ORDER BY created_at DESC LIMIT 100`
	rows, err := r.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []AcquisitionTask
	for rows.Next() {
		t, err := scanAcquisitionTaskRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *t)
	}
	return out, rows.Err()
}

const selectAcquisitionTaskBaseQuery = `
SELECT id, intent_id, work_id, resolver_plugin_id, transfer_plugin_id, external_task_id,
       candidate_json, target_provider_id, state, progress_pct, bound_source_id, error_detail,
       created_at, updated_at
FROM acquisition_tasks`

func scanAcquisitionTaskRow(row interface{ Scan(dest ...any) error }) (*AcquisitionTask, error) {
	var t AcquisitionTask
	var candJSON, stateStr string
	if err := row.Scan(
		&t.ID, &t.IntentID, &t.WorkID, &t.ResolverPluginID, &t.TransferPluginID, &t.ExternalTaskID,
		&candJSON, &t.TargetProviderID, &stateStr, &t.ProgressPct, &t.BoundSourceID, &t.ErrorDetail,
		&t.CreatedAt, &t.UpdatedAt,
	); err != nil {
		return nil, err
	}
	t.State = AcquisitionState(stateStr)
	_ = json.Unmarshal([]byte(candJSON), &t.Candidate)
	return &t, nil
}

func (r *Reconciler) updateIntentState(ctx context.Context, intentID, userID, workID string, prevState, nextState IntentState, reason string, candidates []ScoredCandidate) error {
	// R-M13: identical state and reason must not write nor publish; otherwise
	// every reconcile pass fans out a TopicIntentChanged storm that re-triggers
	// the scheduler against upstream resolvers.
	var curState, curReason string
	if err := r.db.QueryRowContext(ctx,
		`SELECT COALESCE(state,''), COALESCE(last_reason,'') FROM work_intents WHERE id = ?`, intentID,
	).Scan(&curState, &curReason); err == nil && curState == string(nextState) && curReason == reason {
		return nil
	}

	now := r.nowRFC3339()
	if candidates != nil {
		raw, _ := json.Marshal(candidates)
		_, err := r.db.ExecContext(ctx, `
			UPDATE work_intents SET state = ?, last_reason = ?, candidates_json = ?, updated_at = ? WHERE id = ?
		`, string(nextState), reason, string(raw), now, intentID)
		if err != nil {
			return err
		}
	} else {
		_, err := r.db.ExecContext(ctx, `
			UPDATE work_intents SET state = ?, last_reason = ?, updated_at = ? WHERE id = ?
		`, string(nextState), reason, now, intentID)
		if err != nil {
			return err
		}
	}
	if r.bus != nil {
		r.bus.Publish(TopicIntentChanged, IntentChangedEvent{
			IntentID:  intentID,
			UserID:    userID,
			WorkID:    workID,
			PrevState: prevState,
			State:     nextState,
			Reason:    reason,
		})
	}
	return nil
}

func (r *Reconciler) emitIntentChanged(intent *WorkIntent, prevState IntentState, reason string) {
	if r.bus == nil || intent == nil {
		return
	}
	r.bus.Publish(TopicIntentChanged, IntentChangedEvent{
		IntentID:  intent.ID,
		UserID:    intent.UserID,
		WorkID:    intent.WorkID,
		PrevState: prevState,
		State:     intent.State,
		Reason:    reason,
	})
}

func (r *Reconciler) emitAcquisitionUpdated(task *AcquisitionTask) {
	if r.bus == nil || task == nil {
		return
	}
	r.bus.Publish(TopicAcquisitionUpdated, AcquisitionUpdatedEvent{
		TaskID:        task.ID,
		IntentID:      task.IntentID,
		WorkID:        task.WorkID,
		State:         task.State,
		ProgressPct:   task.ProgressPct,
		BoundSourceID: task.BoundSourceID,
		ErrorDetail:   task.ErrorDetail,
	})
}
