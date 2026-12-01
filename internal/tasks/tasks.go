package tasks

import (
	"context"
	"errors"
	"sync"
	"time"

	"yijie/internal/crypto"
)

var ErrAlreadyRunning = errors.New("task with same key is already running")

type Status string

const (
	StatusRunning   Status = "running"
	StatusCompleted Status = "completed"
	StatusFailed    Status = "failed"
	StatusCancelled Status = "cancelled"
)

// JobInfo describes a background task managed by the task runner.
type JobInfo struct {
	ID         string     `json:"id"`
	Key        string     `json:"key"`
	Kind       string     `json:"kind"`
	Status     Status     `json:"status"`
	Message    string     `json:"message,omitempty"`
	Error      string     `json:"error,omitempty"`
	StartedAt  time.Time  `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
}

// Manager coordinates non-overlapping background tasks and retains recent task history.
type Manager struct {
	mu      sync.Mutex
	active  map[string]context.CancelFunc
	jobs    map[string]*JobInfo
	order   []string
	maxHist int
}

func NewManager() *Manager {
	return &Manager{
		active:  make(map[string]context.CancelFunc),
		jobs:    make(map[string]*JobInfo),
		maxHist: 200,
	}
}

// Start launches a deduplicated background task keyed by uniqueKey.
func (m *Manager) Start(parent context.Context, uniqueKey, kind string, fn func(ctx context.Context, update func(msg string)) error) (string, error) {
	m.mu.Lock()
	if _, exists := m.active[uniqueKey]; exists {
		m.mu.Unlock()
		return "", ErrAlreadyRunning
	}
	ctx, cancel := context.WithCancel(parent)
	id := crypto.RandomGUID()
	job := &JobInfo{
		ID:        id,
		Key:       uniqueKey,
		Kind:      kind,
		Status:    StatusRunning,
		StartedAt: time.Now().UTC(),
	}
	m.active[uniqueKey] = cancel
	m.jobs[id] = job
	m.order = append(m.order, id)
	if len(m.order) > m.maxHist {
		old := m.order[0]
		m.order = m.order[1:]
		delete(m.jobs, old)
	}
	m.mu.Unlock()

	go func() {
		defer cancel()
		err := fn(ctx, func(msg string) {
			m.mu.Lock()
			if j, ok := m.jobs[id]; ok {
				j.Message = msg
			}
			m.mu.Unlock()
		})
		now := time.Now().UTC()
		m.mu.Lock()
		delete(m.active, uniqueKey)
		if j, ok := m.jobs[id]; ok {
			j.FinishedAt = &now
			if err != nil {
				if errors.Is(err, context.Canceled) {
					j.Status = StatusCancelled
				} else {
					j.Status = StatusFailed
				}
				j.Error = err.Error()
			} else {
				j.Status = StatusCompleted
			}
		}
		m.mu.Unlock()
	}()

	return id, nil
}

// Cancel cancels an active task by uniqueKey if running.
func (m *Manager) Cancel(uniqueKey string) bool {
	m.mu.Lock()
	cancel, ok := m.active[uniqueKey]
	m.mu.Unlock()
	if ok {
		cancel()
		return true
	}
	return false
}

// IsRunning checks whether uniqueKey currently has an active task.
func (m *Manager) IsRunning(uniqueKey string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.active[uniqueKey]
	return ok
}

// List returns recent tasks newest-first.
func (m *Manager) List() []JobInfo {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]JobInfo, 0, len(m.order))
	for i := len(m.order) - 1; i >= 0; i-- {
		if j, ok := m.jobs[m.order[i]]; ok {
			out = append(out, *j)
		}
	}
	return out
}
