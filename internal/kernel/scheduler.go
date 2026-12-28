package kernel

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// ErrJobRunning is returned by RunNow when the target job is already executing.
var ErrJobRunning = errors.New("kernel: scheduler job already running")

// defaultJobExecTimeout bounds every job execution unless the spec overrides it.
// This prevents a hung plugin RPC or stuck scan from permanently occupying the
// job slot and never releasing the non-overlapping guard (R-M15).
const defaultJobExecTimeout = 30 * time.Minute

// SchedulerJobSpec defines one periodic and/or event-triggered kernel job.
type SchedulerJobSpec struct {
	ID            string
	Name          string
	Interval      time.Duration
	TriggerTopics []EventTopic
	Run           func(ctx context.Context) error
	// Debounce coalesces bursts of trigger events into a single run. Events
	// arriving while a run is executing (or inside the debounce window) are
	// never dropped: they set a dirty flag that schedules a follow-up run
	// after the current execution completes (R-M13).
	Debounce time.Duration
	// ExecTimeout bounds each run. Zero uses defaultJobExecTimeout.
	ExecTimeout time.Duration
}

// SchedulerJobStatus exposes runtime observability for one registered job.
type SchedulerJobStatus struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	IntervalSec    int64  `json:"interval_sec"`
	Running        bool   `json:"running"`
	LastRunAt      string `json:"last_run_at,omitempty"`
	NextRunAt      string `json:"next_run_at,omitempty"`
	LastDurationMs int64  `json:"last_duration_ms"`
	LastError      string `json:"last_error,omitempty"`
	RunCount       int64  `json:"run_count"`
}

type scheduledJob struct {
	spec           SchedulerJobSpec
	running        atomic.Bool
	dirty          atomic.Bool
	mu             sync.RWMutex
	lastRunAt      time.Time
	nextRunAt      time.Time
	lastDurationMs int64
	lastError      string
	runCount       int64
	// trigger bookkeeping (guarded by triggerMu, R-M13 debounce)
	triggerMu       sync.Mutex
	lastTriggerAt   time.Time
	debouncePending bool
	// runningSince records when the current execution started, for deep health.
	runningSince time.Time
}

// SchedulerDeepHealth summarizes whether the scheduler loop is alive and no
// job is stuck beyond its execution timeout (R-M15 deep health check).
type SchedulerDeepHealth struct {
	Healthy   bool                 `json:"healthy"`
	Started   bool                 `json:"started"`
	StuckJobs []string             `json:"stuck_jobs,omitempty"`
	StaleJobs []string             `json:"stale_jobs,omitempty"`
	JobCount  int                  `json:"job_count"`
	Details   []SchedulerJobStatus `json:"jobs,omitempty"`
}

// DeepHealth reports scheduler liveness: periodic jobs whose next run is
// massively overdue or jobs running longer than their exec timeout are
// reported as unhealthy with the offending job IDs.
func (s *KernelScheduler) DeepHealth() SchedulerDeepHealth {
	now := s.nowFn()
	out := SchedulerDeepHealth{Healthy: true}

	s.mu.RLock()
	started := s.started
	jobs := make([]*scheduledJob, 0, len(s.order))
	for _, id := range s.order {
		if j, ok := s.jobs[id]; ok {
			jobs = append(jobs, j)
		}
	}
	startedAt := s.startedAt
	s.mu.RUnlock()
	out.Started = started
	out.JobCount = len(jobs)

	for _, j := range jobs {
		j.mu.RLock()
		running := j.running.Load()
		runStart := j.runningSince
		interval := j.spec.Interval
		lastRun := j.lastRunAt
		id := j.spec.ID
		j.mu.RUnlock()

		// Stuck: still running far beyond its execution timeout.
		if running && !runStart.IsZero() {
			limit := j.spec.ExecTimeout
			if limit <= 0 {
				limit = defaultJobExecTimeout
			}
			if elapsed := now.Sub(runStart); elapsed > limit+limit/2 {
				out.StuckJobs = append(out.StuckJobs, id)
			}
		}
		// Stale: a periodic job that should have fired but never recorded a run.
		if interval > 0 && !running && lastRun.IsZero() && started {
			anchor := startedAt
			if anchor.IsZero() {
				anchor = now
			}
			if anchor.Add(3 * interval).Before(now) {
				out.StaleJobs = append(out.StaleJobs, id)
			}
		}
	}
	if len(out.StuckJobs) > 0 || len(out.StaleJobs) > 0 {
		out.Healthy = false
	}
	return out
}

// KernelScheduler unifies periodic and event-triggered background tasks with
// non-overlapping execution guards, panic recovery, observability, and clean shutdown.
type KernelScheduler struct {
	bus       *EventBus
	nowFn     func() time.Time
	mu        sync.RWMutex
	jobs      map[string]*scheduledJob
	order     []string
	started   bool
	startedAt time.Time
	cancel    context.CancelFunc
	unsubs    []func()
	wg        sync.WaitGroup
}

// NewKernelScheduler creates a unified scheduler optionally wired to EventBus.
func NewKernelScheduler(bus *EventBus) *KernelScheduler {
	return &KernelScheduler{
		bus:   bus,
		nowFn: func() time.Time { return time.Now().UTC() },
		jobs:  make(map[string]*scheduledJob),
	}
}

// WithClock overrides the scheduler clock for deterministic testing.
func (s *KernelScheduler) WithClock(fn func() time.Time) *KernelScheduler {
	s.mu.Lock()
	defer s.mu.Unlock()
	if fn != nil {
		s.nowFn = fn
	}
	return s
}

// Register registers a named job before Start.
func (s *KernelScheduler) Register(spec SchedulerJobSpec) error {
	spec.ID = strings.TrimSpace(spec.ID)
	spec.Name = strings.TrimSpace(spec.Name)
	if spec.ID == "" {
		return fmt.Errorf("%w: scheduler job id is required", ErrInvalidInput)
	}
	if spec.Run == nil {
		return fmt.Errorf("%w: scheduler job %s run func is required", ErrInvalidInput, spec.ID)
	}
	if spec.Name == "" {
		spec.Name = spec.ID
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.jobs[spec.ID]; exists {
		return fmt.Errorf("%w: duplicate scheduler job id %q", ErrInvalidInput, spec.ID)
	}
	job := &scheduledJob{spec: spec}
	s.jobs[spec.ID] = job
	s.order = append(s.order, spec.ID)
	return nil
}

// Start launches all registered periodic timers and EventBus triggers until ctx is cancelled or Stop is called.
func (s *KernelScheduler) Start(ctx context.Context) {
	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return
	}
	s.started = true
	s.startedAt = s.nowFn()
	runCtx, cancel := context.WithCancel(ctx)
	s.cancel = cancel

	now := s.nowFn()
	snapshot := make([]*scheduledJob, 0, len(s.order))
	for _, id := range s.order {
		j := s.jobs[id]
		if j.spec.Interval > 0 {
			j.mu.Lock()
			j.nextRunAt = now.Add(j.spec.Interval)
			j.mu.Unlock()
		}
		snapshot = append(snapshot, j)
	}
	s.mu.Unlock()

	for _, job := range snapshot {
		if job.spec.Interval > 0 {
			s.startPeriodic(runCtx, job)
		}
		if s.bus != nil && len(job.spec.TriggerTopics) > 0 {
			s.startEventTriggers(runCtx, job)
		}
	}
}

func (s *KernelScheduler) startPeriodic(ctx context.Context, job *scheduledJob) {
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		ticker := time.NewTicker(job.spec.Interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				job.mu.Lock()
				job.nextRunAt = s.nowFn().Add(job.spec.Interval)
				job.mu.Unlock()
				if !job.running.CompareAndSwap(false, true) {
					continue
				}
				// Periodic execution covers any events queued prior to this start;
				// events arriving while it executes will be drained by runHeldLoop.
				job.dirty.Store(false)
				if job.spec.Debounce > 0 {
					job.triggerMu.Lock()
					job.lastTriggerAt = s.nowFn()
					job.triggerMu.Unlock()
				}
				s.launchHeld(ctx, job)
			}
		}
	}()
}

func (s *KernelScheduler) startEventTriggers(ctx context.Context, job *scheduledJob) {
	for _, topic := range job.spec.TriggerTopics {
		ch, unsub := s.bus.Subscribe(topic, CoreSubscriberBuffer)
		s.mu.Lock()
		s.unsubs = append(s.unsubs, unsub)
		s.mu.Unlock()

		s.wg.Add(1)
		go func(evCh <-chan Event) {
			defer s.wg.Done()
			for {
				select {
				case <-ctx.Done():
					return
				case _, ok := <-evCh:
					if !ok {
						return
					}
					s.tryTrigger(ctx, job)
				}
			}
		}(ch)
	}
}

const maxDirtyReruns = 8

// tryTrigger coalesces trigger events without ever dropping or starving them (R-M13):
// events arriving while a run executes (or inside the debounce window) mark dirty;
// an active runner drains dirty on completion, and deferred events inside the
// debounce window are guaranteed to run via a single trailing-edge timer bound
// to ctx and wg (without extending lastTriggerAt on deferred bursts).
func (s *KernelScheduler) tryTrigger(ctx context.Context, job *scheduledJob) {
	if ctx.Err() != nil {
		return
	}
	// Mark dirty BEFORE checking running so an exiting runner cannot miss it.
	job.dirty.Store(true)
	s.scheduleOrRunDirty(ctx, job)
}

func (s *KernelScheduler) scheduleOrRunDirty(ctx context.Context, job *scheduledJob) {
	for {
		if ctx.Err() != nil || !job.dirty.Load() {
			return
		}
		if !job.running.CompareAndSwap(false, true) {
			return
		}
		if debounce := job.spec.Debounce; debounce > 0 {
			job.triggerMu.Lock()
			now := s.nowFn()
			if !job.lastTriggerAt.IsZero() {
				if elapsed := now.Sub(job.lastTriggerAt); elapsed >= 0 && elapsed < debounce {
					// Keep lastTriggerAt anchored to the actual run start so continuous
					// bursts cannot starve execution; schedule one trailing-edge timer.
					s.armDebounceTimerLocked(ctx, job, debounce-elapsed)
					job.running.Store(false)
					job.triggerMu.Unlock()
					return
				}
			}
			if !job.dirty.Swap(false) {
				job.running.Store(false)
				job.triggerMu.Unlock()
				continue
			}
			job.lastTriggerAt = now
			job.triggerMu.Unlock()
			s.launchHeld(ctx, job)
			return
		}
		if !job.dirty.Swap(false) {
			job.running.Store(false)
			continue
		}
		s.launchHeld(ctx, job)
		return
	}
}

// armDebounceTimerLocked schedules a single trailing-edge timer goroutine bound
// to ctx and s.wg. Caller must hold job.triggerMu.
func (s *KernelScheduler) armDebounceTimerLocked(ctx context.Context, job *scheduledJob, delay time.Duration) {
	if job.debouncePending || ctx.Err() != nil {
		return
	}
	if delay <= 0 {
		delay = time.Millisecond
	}
	job.debouncePending = true
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			job.triggerMu.Lock()
			job.debouncePending = false
			job.triggerMu.Unlock()
			return
		case <-timer.C:
			job.triggerMu.Lock()
			job.debouncePending = false
			job.triggerMu.Unlock()
			s.scheduleOrRunDirty(ctx, job)
		}
	}()
}

// launchHeld starts a background runner assuming the caller already acquired job.running.
func (s *KernelScheduler) launchHeld(ctx context.Context, job *scheduledJob) {
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.runHeldLoop(ctx, job)
	}()
}

// runHeldLoop executes job (while holding job.running) and drains coalesced dirty
// triggers on completion, respecting ctx cancellation and debounce windows.
func (s *KernelScheduler) runHeldLoop(ctx context.Context, job *scheduledJob) {
	for i := 0; ; i++ {
		if ctx.Err() != nil {
			job.running.Store(false)
			return
		}
		_ = s.executeHeld(ctx, job)
		// executeHeld always releases job.running in its defer.

		if ctx.Err() != nil || !job.dirty.Load() {
			return
		}
		if i >= maxDirtyReruns {
			return // bounded degradation for immediate reruns
		}
		if !job.running.CompareAndSwap(false, true) {
			// Another runner owns the job and will drain dirty.
			return
		}
		if debounce := job.spec.Debounce; debounce > 0 {
			job.triggerMu.Lock()
			now := s.nowFn()
			if !job.lastTriggerAt.IsZero() {
				if elapsed := now.Sub(job.lastTriggerAt); elapsed >= 0 && elapsed < debounce {
					s.armDebounceTimerLocked(ctx, job, debounce-elapsed)
					job.running.Store(false)
					job.triggerMu.Unlock()
					return
				}
			}
			if !job.dirty.Swap(false) {
				job.running.Store(false)
				job.triggerMu.Unlock()
				if job.dirty.Load() && ctx.Err() == nil {
					s.scheduleOrRunDirty(ctx, job)
				}
				return
			}
			job.lastTriggerAt = now
			job.triggerMu.Unlock()
			continue
		}
		if !job.dirty.Swap(false) {
			job.running.Store(false)
			if job.dirty.Load() && ctx.Err() == nil {
				s.scheduleOrRunDirty(ctx, job)
			}
			return
		}
	}
}

// Stop cancels all scheduled loops, unsubscribes EventBus listeners, and waits for active runs to finish.
func (s *KernelScheduler) Stop() {
	s.mu.Lock()
	cancel := s.cancel
	unsubs := s.unsubs
	s.unsubs = nil
	s.started = false
	s.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	for _, fn := range unsubs {
		fn()
	}
	s.wg.Wait()
}

// RunNow executes the specified registered job synchronously, respecting the non-overlapping guard and panic recovery.
func (s *KernelScheduler) RunNow(ctx context.Context, jobID string) error {
	s.mu.RLock()
	job, ok := s.jobs[strings.TrimSpace(jobID)]
	s.mu.RUnlock()
	if !ok {
		return fmt.Errorf("%w: scheduler job %q", ErrNotFound, jobID)
	}
	if !job.running.CompareAndSwap(false, true) {
		return fmt.Errorf("%w: %s", ErrJobRunning, jobID)
	}
	return s.executeHeld(ctx, job)
}

func (s *KernelScheduler) executeHeld(ctx context.Context, job *scheduledJob) (runErr error) {
	started := s.nowFn()
	job.mu.Lock()
	job.runningSince = started
	job.mu.Unlock()
	defer func() {
		if rec := recover(); rec != nil {
			runErr = fmt.Errorf("panic: %v", rec)
		}
		finished := s.nowFn()
		durMs := finished.Sub(started).Milliseconds()
		if durMs < 0 {
			durMs = 0
		}
		job.mu.Lock()
		job.lastRunAt = finished
		job.lastDurationMs = durMs
		job.runCount++
		job.runningSince = time.Time{}
		if runErr != nil {
			job.lastError = runErr.Error()
		} else {
			job.lastError = ""
		}
		if job.spec.Interval > 0 {
			job.nextRunAt = finished.Add(job.spec.Interval)
		}
		job.running.Store(false)
		job.mu.Unlock()
	}()

	// R-M15: bound every execution so a hung plugin RPC or scan cannot hold the
	// job slot forever. A caller-provided earlier deadline always wins.
	limit := job.spec.ExecTimeout
	if limit <= 0 {
		limit = defaultJobExecTimeout
	}
	if dl, ok := ctx.Deadline(); ok {
		if until := time.Until(dl); until < limit {
			limit = until
		}
	}
	if limit <= 0 {
		runErr = job.spec.Run(ctx)
		return runErr
	}
	runCtx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	runErr = job.spec.Run(runCtx)
	return runErr
}

// ListJobStatus returns a stable snapshot of all registered jobs and their execution metrics.
func (s *KernelScheduler) ListJobStatus() []SchedulerJobStatus {
	s.mu.RLock()
	order := append([]string(nil), s.order...)
	jobs := make([]*scheduledJob, 0, len(order))
	for _, id := range order {
		if j, ok := s.jobs[id]; ok {
			jobs = append(jobs, j)
		}
	}
	s.mu.RUnlock()

	out := make([]SchedulerJobStatus, 0, len(jobs))
	for _, j := range jobs {
		j.mu.RLock()
		var lastRun, nextRun string
		if !j.lastRunAt.IsZero() {
			lastRun = j.lastRunAt.UTC().Format(time.RFC3339)
		}
		if !j.nextRunAt.IsZero() {
			nextRun = j.nextRunAt.UTC().Format(time.RFC3339)
		}
		st := SchedulerJobStatus{
			ID:             j.spec.ID,
			Name:           j.spec.Name,
			IntervalSec:    int64(j.spec.Interval / time.Second),
			Running:        j.running.Load(),
			LastRunAt:      lastRun,
			NextRunAt:      nextRun,
			LastDurationMs: j.lastDurationMs,
			LastError:      j.lastError,
			RunCount:       j.runCount,
		}
		j.mu.RUnlock()
		out = append(out, st)
	}
	return out
}
