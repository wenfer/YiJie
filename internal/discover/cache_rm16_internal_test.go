package discover

import (
	"testing"
	"time"
)

// TestB2R_M16MemLRUByteBudget reproduces the unbounded payload memory: the
// in-memory LRU must reject oversized payloads and evict under a total byte
// budget instead of growing without limit.
func TestB2R_M16MemLRUByteBudget(t *testing.T) {
	m := newMemLRU(8)
	now := time.Now()

	big := make([]byte, defaultMemCacheMaxPayload+1)
	m.Set("oversize", big, now, now.Add(time.Hour))
	if _, _, ok := m.Get("oversize", now); ok {
		t.Fatal("oversized payload must be rejected")
	}

	filler := make([]byte, 1024)
	for i := 0; i < 200; i++ {
		m.Set(string(rune('a'+i%26))+string(rune('a'+i/26))+time.Duration(i).String(), filler, now, now.Add(time.Hour))
	}
	if m.bytes > m.maxBytes {
		t.Fatalf("total bytes %d exceed budget %d", m.bytes, m.maxBytes)
	}
	if m.ll.Len() > m.cap {
		t.Fatalf("entry count %d exceeds capacity %d", m.ll.Len(), m.cap)
	}
	m.Clear()
	if m.bytes != 0 || m.ll.Len() != 0 {
		t.Fatalf("Clear must reset bytes/entries, got %d bytes, %d entries", m.bytes, m.ll.Len())
	}
}

func TestMemLRUOversizedSetEvictsExistingStaleEntry(t *testing.T) {
	m := newMemLRU(8)
	now := time.Now()

	m.Set("hot-key", []byte(`{"v":1}`), now, now.Add(time.Hour))
	got, fresh, ok := m.Get("hot-key", now)
	if !ok || !fresh || string(got) != `{"v":1}` {
		t.Fatalf("expected seeded key to hit, ok=%v fresh=%v got=%q", ok, fresh, string(got))
	}
	if m.bytes == 0 {
		t.Fatal("expected non-zero byte accounting before oversized write")
	}

	oversized := make([]byte, defaultMemCacheMaxPayload+1)
	m.Set("hot-key", oversized, now, now.Add(time.Hour))

	if _, _, ok := m.Get("hot-key", now); ok {
		t.Fatal("oversized Set must evict pre-existing L1 entry instead of leaving stale data")
	}
	if m.bytes != 0 || m.ll.Len() != 0 {
		t.Fatalf("expected L1 bytes and entries to drop to 0 after eviction, got bytes=%d len=%d", m.bytes, m.ll.Len())
	}
}
