package kernel

import (
	"crypto/rand"
	"encoding/hex"
	"sync"
	"sync/atomic"
	"time"
)

// EventTopic identifies a typed domain event channel on the kernel EventBus.
type EventTopic string

// CoreSubscriberBuffer is the minimum channel buffer for core kernel subscribers
// (Reconciler, Scheduler triggers, Enrichment) so bulk scan bursts do not silently
// drop state events (R-G16).
const CoreSubscriberBuffer = 1024

const (
	TopicWorkUpserted        EventTopic = "work.upserted"
	TopicSourceMounted       EventTopic = "source.mounted"
	TopicSourceRemoved       EventTopic = "source.removed"
	TopicBatchSyncFinished   EventTopic = "sync.batch_finished"
	TopicProviderRateLimited EventTopic = "provider.rate_limited"
	TopicIntentChanged       EventTopic = "intent.changed"
	TopicAcquisitionUpdated  EventTopic = "acquisition.updated"
	TopicDeliveryTraced      EventTopic = "delivery.traced"
	TopicUserStateChanged    EventTopic = "user_state.changed"
	TopicAll                 EventTopic = "*"
)

// Event is an immutable envelope emitted on the kernel EventBus.
type Event struct {
	ID         string     `json:"id"`
	Topic      EventTopic `json:"topic"`
	OccurredAt time.Time  `json:"occurred_at"`
	Payload    any        `json:"payload"`
}

// WorkUpsertedEvent is published whenever a canonical work is created or merged.
type WorkUpsertedEvent struct {
	WorkID  string   `json:"work_id"`
	Kind    WorkKind `json:"kind"`
	Title   string   `json:"title"`
	Created bool     `json:"created"`
}

// SourceMountedEvent is published when a media source is mounted onto a work.
type SourceMountedEvent struct {
	SourceID      string     `json:"source_id"`
	WorkID        string     `json:"work_id"`
	ProviderID    string     `json:"provider_id"`
	SourceKind    SourceKind `json:"source_kind"`
	ItemID        string     `json:"item_id,omitempty"`
	LibraryID     string     `json:"library_id,omitempty"`
	Priority      int        `json:"priority"`
	UpdatedOnly   bool       `json:"updated_only,omitempty"`
	InitialSync   bool       `json:"initial_sync,omitempty"`
	Trigger       string     `json:"trigger,omitempty"`
	BatchID       string     `json:"batch_id,omitempty"`
	WorkKind      WorkKind   `json:"work_kind,omitempty"`
	Title         string     `json:"title,omitempty"`
	SeriesTitle   string     `json:"series_title,omitempty"`
	SeasonNumber  int        `json:"season_number,omitempty"`
	EpisodeNumber int        `json:"episode_number,omitempty"`
}

// BatchSyncFinishedEvent is published when a local library scan or cloud mirror sync pass completes.
type BatchSyncFinishedEvent struct {
	LibraryID   string `json:"library_id,omitempty"`
	ProviderID  string `json:"provider_id,omitempty"`
	MountID     string `json:"mount_id,omitempty"`
	BatchID     string `json:"batch_id,omitempty"`
	InitialSync bool   `json:"initial_sync,omitempty"`
	Added       int    `json:"added"`
	Updated     int    `json:"updated"`
	Removed     int    `json:"removed"`
}

// ProviderRateLimitedEvent is published when a cloud provider triggers rate-limit/risk-control backoff.
type ProviderRateLimitedEvent struct {
	ProviderID        string        `json:"provider_id"`
	MountID           string        `json:"mount_id,omitempty"`
	MountName         string        `json:"mount_name,omitempty"`
	Reason            string        `json:"reason,omitempty"`
	RetryAfter        time.Duration `json:"retry_after"`
	BackoffUntil      time.Time     `json:"backoff_until"`
	ConsecutiveErrors int           `json:"consecutive_errors"`
}

// SourceRemovedEvent is published when a media source is unmounted or marked unavailable.
type SourceRemovedEvent struct {
	SourceID  string `json:"source_id"`
	WorkID    string `json:"work_id"`
	Hard      bool   `json:"hard"`
	Remaining int    `json:"remaining"`
}

// IntentChangedEvent is published whenever a WorkIntent is created or transitions state.
type IntentChangedEvent struct {
	IntentID  string      `json:"intent_id"`
	UserID    string      `json:"user_id"`
	WorkID    string      `json:"work_id"`
	PrevState IntentState `json:"prev_state,omitempty"`
	State     IntentState `json:"state"`
	Reason    string      `json:"reason,omitempty"`
}

// AcquisitionUpdatedEvent is published when an AcquisitionTask changes state or progress.
type AcquisitionUpdatedEvent struct {
	TaskID        string           `json:"task_id"`
	IntentID      string           `json:"intent_id"`
	WorkID        string           `json:"work_id"`
	State         AcquisitionState `json:"state"`
	ProgressPct   int              `json:"progress_pct"`
	BoundSourceID string           `json:"bound_source_id,omitempty"`
	ErrorDetail   string           `json:"error_detail,omitempty"`
}

// DeliveryTracedEvent is published when a delivery trace record is emitted.
type DeliveryTracedEvent struct {
	TraceID        string `json:"trace_id"`
	WorkID         string `json:"work_id"`
	SourceID       string `json:"source_id"`
	ClientName     string `json:"client_name"`
	Decision       string `json:"decision"`
	FallbackReason string `json:"fallback_reason,omitempty"`
	UpstreamStatus int    `json:"upstream_status"`
	LatencyMs      int64  `json:"latency_ms"`
}

// UserStateChangedEvent is published when a user's progress or favorite state changes.
type UserStateChangedEvent struct {
	UserID        string `json:"user_id"`
	WorkID        string `json:"work_id"`
	PositionTicks int64  `json:"position_ticks"`
	Played        bool   `json:"played"`
	IsFavorite    bool   `json:"is_favorite"`
}

type busSubscriber struct {
	id    uint64
	topic EventTopic
	ch    chan Event
}

// EventBus provides non-blocking typed in-process publish/subscribe fan-out.
type EventBus struct {
	mu             sync.RWMutex
	subs           map[EventTopic]map[uint64]*busSubscriber
	nextID         atomic.Uint64
	dropped        atomic.Uint64
	droppedByTopic sync.Map     // EventTopic -> *atomic.Uint64
	dropObserver   atomic.Value // func(topic EventTopic, total uint64)
	closed         bool
	nowFn          func() time.Time
}

// NewEventBus creates a new in-process kernel EventBus.
func NewEventBus() *EventBus {
	return &EventBus{
		subs:  make(map[EventTopic]map[uint64]*busSubscriber),
		nowFn: func() time.Time { return time.Now().UTC() },
	}
}

// Subscribe registers a subscriber channel for a specific topic (or TopicAll for wildcard).
// The returned unsubscribe function is idempotent and closes the channel.
func (b *EventBus) Subscribe(topic EventTopic, buffer int) (<-chan Event, func()) {
	if buffer <= 0 {
		buffer = 32
	}
	ch := make(chan Event, buffer)

	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		close(ch)
		return ch, func() {}
	}
	id := b.nextID.Add(1)
	if b.subs[topic] == nil {
		b.subs[topic] = make(map[uint64]*busSubscriber)
	}
	b.subs[topic][id] = &busSubscriber{id: id, topic: topic, ch: ch}
	b.mu.Unlock()

	var once sync.Once
	unsubscribe := func() {
		once.Do(func() {
			b.mu.Lock()
			defer b.mu.Unlock()
			if m, ok := b.subs[topic]; ok {
				if sub, exists := m[id]; exists {
					delete(m, id)
					close(sub.ch)
				}
				if len(m) == 0 {
					delete(b.subs, topic)
				}
			}
		})
	}
	return ch, unsubscribe
}

// SubscribeAll registers a wildcard subscriber receiving events from all topics.
func (b *EventBus) SubscribeAll(buffer int) (<-chan Event, func()) {
	return b.Subscribe(TopicAll, buffer)
}

// Publish emits an event to all matching subscribers without blocking.
// Slow subscribers with full buffers drop the event and increment DroppedCount.
func (b *EventBus) Publish(topic EventTopic, payload any) Event {
	evt := Event{
		ID:         newKernelID("evt"),
		Topic:      topic,
		OccurredAt: b.nowFn(),
		Payload:    payload,
	}
	if b == nil {
		return evt
	}

	b.mu.RLock()
	if b.closed {
		b.mu.RUnlock()
		return evt
	}

	droppedTopics := b.deliverLocked(topic, evt)
	if topic != TopicAll {
		droppedTopics = append(droppedTopics, b.deliverLocked(TopicAll, evt)...)
	}
	b.mu.RUnlock()
	if len(droppedTopics) > 0 {
		if cb, _ := b.dropObserver.Load().(func(topic EventTopic, total uint64)); cb != nil {
			for _, t := range droppedTopics {
				cb(t, b.TopicDroppedCount(t))
			}
		}
	}
	return evt
}

func (b *EventBus) topicDropCounter(topic EventTopic) *atomic.Uint64 {
	if v, ok := b.droppedByTopic.Load(topic); ok {
		return v.(*atomic.Uint64)
	}
	c := &atomic.Uint64{}
	actual, _ := b.droppedByTopic.LoadOrStore(topic, c)
	return actual.(*atomic.Uint64)
}

func (b *EventBus) deliverLocked(topic EventTopic, evt Event) []EventTopic {
	subs := b.subs[topic]
	var droppedTopics []EventTopic
	for _, sub := range subs {
		select {
		case sub.ch <- evt:
		default:
			b.dropped.Add(1)
			b.topicDropCounter(topic).Add(1)
			droppedTopics = append(droppedTopics, topic)
		}
	}
	return droppedTopics
}

// DroppedCount returns the total number of events dropped due to full subscriber buffers.
func (b *EventBus) DroppedCount() uint64 {
	return b.dropped.Load()
}

// TopicDroppedCount returns the drop count accumulated for one subscribed topic.
func (b *EventBus) TopicDroppedCount(topic EventTopic) uint64 {
	if v, ok := b.droppedByTopic.Load(topic); ok {
		return v.(*atomic.Uint64).Load()
	}
	return 0
}

// DroppedByTopic returns a snapshot of per-topic drop counters (R-G16).
func (b *EventBus) DroppedByTopic() map[EventTopic]uint64 {
	out := make(map[EventTopic]uint64)
	b.droppedByTopic.Range(func(k, v any) bool {
		if n := v.(*atomic.Uint64).Load(); n > 0 {
			out[k.(EventTopic)] = n
		}
		return true
	})
	return out
}

// SetDropObserver registers a callback invoked (outside the bus lock) whenever
// an event is dropped due to a full subscriber buffer. Used for alerting and
// terminal-event reconciliation compensation (R-G16).
func (b *EventBus) SetDropObserver(fn func(topic EventTopic, total uint64)) {
	if fn == nil {
		b.dropObserver.Store((func(EventTopic, uint64))(nil))
		return
	}
	b.dropObserver.Store(fn)
}

// Close stops the EventBus and closes all active subscriber channels.
func (b *EventBus) Close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return
	}
	b.closed = true
	for topic, subs := range b.subs {
		for id, sub := range subs {
			close(sub.ch)
			delete(subs, id)
		}
		delete(b.subs, topic)
	}
}

func newKernelID(prefix string) string {
	var raw [12]byte
	_, _ = rand.Read(raw[:])
	if prefix == "" {
		return hex.EncodeToString(raw[:])
	}
	return prefix + "_" + hex.EncodeToString(raw[:])
}
