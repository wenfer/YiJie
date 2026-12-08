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

// SchedulerJobSpec defines one periodic and/or event-triggered kernel job.
type SchedulerJobSpec struct {
	ID            string
	Name          string
	Interval      time.Duration
	TriggerTopics []EventTopic
	Run           func(ctx context.Context) error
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
	mu             sync.RWMutex
	lastRunAt      time.Time
	nextRunAt      time.Time
	lastDurationMs int64
	lastError      string
	runCount       int64
}

// KernelScheduler unifies periodic and event-triggered background tasks with
// non-overlapping execution guards, panic recovery, observability, and clean shutdown.
type KernelScheduler struct {
	bus     *EventBus
	nowFn   func() time.Time
	mu      sync.RWMutex
	jobs    map[string]*scheduledJob
	order   []string
	started bool
	cancel  context.CancelFunc
	unsubs  []func()
	wg      sync.WaitGroup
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
				s.wg.Add(1)
				go func() {
					defer s.wg.Done()
					_ = s.executeHeld(ctx, job)
				}()
			}
		}
	}()
}

func (s *KernelScheduler) startEventTriggers(ctx context.Context, job *scheduledJob) {
	for _, topic := range job.spec.TriggerTopics {
		ch, unsub := s.bus.Subscribe(topic, 16)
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
					if !job.running.CompareAndSwap(false, true) {
						continue
					}
					s.wg.Add(1)
					go func() {
						defer s.wg.Done()
						_ = s.executeHeld(ctx, job)
					}()
				}
			}
		}(ch)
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
		if runErr != nil {
			job.lastError = runErr.Error()
		} else {
			job.lastError = ""
		}
		if job.spec.Interval > 0 {
			job.nextRunAt = finished.Add(job.spec.Interval)
		}
		job.mu.Unlock()
		job.running.Store(false)
	}()

	runErr = job.spec.Run(ctx)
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
