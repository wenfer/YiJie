package kernel

import (
	"sync"
	"testing"
)

func TestEventBusPerTopicDropsAndObserver(t *testing.T) {
	bus := NewEventBus()
	defer bus.Close()
	if CoreSubscriberBuffer < 1024 {
		t.Fatalf("core subscriber buffer too small: %d", CoreSubscriberBuffer)
	}

	var mu sync.Mutex
	var observed []EventTopic
	bus.SetDropObserver(func(topic EventTopic, total uint64) {
		mu.Lock()
		observed = append(observed, topic)
		mu.Unlock()
	})

	// Buffer 1: first event queued, next two dropped.
	_, unsub := bus.Subscribe(TopicSourceMounted, 1)
	defer unsub()
	bus.Publish(TopicSourceMounted, SourceMountedEvent{SourceID: "s1"})
	bus.Publish(TopicSourceMounted, SourceMountedEvent{SourceID: "s2"})
	bus.Publish(TopicSourceMounted, SourceMountedEvent{SourceID: "s3"})

	if got := bus.TopicDroppedCount(TopicSourceMounted); got != 2 {
		t.Fatalf("expected 2 dropped for %s, got %d", TopicSourceMounted, got)
	}
	byTopic := bus.DroppedByTopic()
	if byTopic[TopicSourceMounted] != 2 {
		t.Fatalf("unexpected DroppedByTopic map: %+v", byTopic)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(observed) != 2 {
		t.Fatalf("expected drop observer called twice, got %v", observed)
	}
}

func TestEventBusWildcardDropsTrackedSeparately(t *testing.T) {
	bus := NewEventBus()
	defer bus.Close()
	_, unsub := bus.SubscribeAll(1)
	defer unsub()
	bus.Publish(TopicWorkUpserted, WorkUpsertedEvent{WorkID: "w1"})
	bus.Publish(TopicWorkUpserted, WorkUpsertedEvent{WorkID: "w2"})
	if got := bus.TopicDroppedCount(TopicAll); got != 1 {
		t.Fatalf("expected 1 wildcard drop, got %d", got)
	}
	if got := bus.TopicDroppedCount(TopicWorkUpserted); got != 0 {
		t.Fatalf("expected 0 topic-specific drops, got %d", got)
	}
}
