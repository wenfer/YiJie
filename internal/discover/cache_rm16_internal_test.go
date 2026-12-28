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
