package jellyfin

import (
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const bandwidthTTL = 15 * time.Minute

type bandwidthEntry struct {
	bps       int64
	updatedAt time.Time
}

// bandwidthTracker maintains an EWMA estimate of downstream throughput (bps) per device/IP.
type bandwidthTracker struct {
	mu      sync.Mutex
	entries map[string]bandwidthEntry
}

func newBandwidthTracker() *bandwidthTracker {
	return &bandwidthTracker{
		entries: make(map[string]bandwidthEntry),
	}
}

func (b *bandwidthTracker) RecordTransfer(deviceID, remoteIP string, bytesWritten int64, elapsed time.Duration) {
	if b == nil || bytesWritten < 64*1024 {
		return
	}
	if elapsed < time.Millisecond {
		elapsed = time.Millisecond
	}
	sampleBps := int64(float64(bytesWritten) * 8.0 / elapsed.Seconds())
	if sampleBps <= 0 {
		return
	}
	// Cap localhost synthetic spikes so local loopback doesn't distort normal WAN estimates.
	if sampleBps > 1_000_000_000 {
		sampleBps = 1_000_000_000
	}
	b.recordKey(deviceID, sampleBps)
	if remoteIP != "" {
		b.recordKey("ip:"+remoteIP, sampleBps)
	}
}

func (b *bandwidthTracker) SetExplicit(deviceID, remoteIP string, bps int64) {
	if b == nil || bps <= 0 {
		return
	}
	now := time.Now().UTC()
	b.mu.Lock()
	defer b.mu.Unlock()
	if deviceID != "" {
		b.entries[deviceID] = bandwidthEntry{bps: bps, updatedAt: now}
	}
	if remoteIP != "" {
		b.entries["ip:"+remoteIP] = bandwidthEntry{bps: bps, updatedAt: now}
	}
}

func (b *bandwidthTracker) recordKey(key string, sampleBps int64) {
	if key == "" {
		return
	}
	now := time.Now().UTC()
	b.mu.Lock()
	defer b.mu.Unlock()
	if prev, ok := b.entries[key]; ok && now.Sub(prev.updatedAt) <= bandwidthTTL {
		sampleBps = int64(0.6*float64(prev.bps) + 0.4*float64(sampleBps))
	}
	b.entries[key] = bandwidthEntry{bps: sampleBps, updatedAt: now}
}

func (b *bandwidthTracker) Estimate(deviceID, remoteIP string) int64 {
	if b == nil {
		return 0
	}
	now := time.Now().UTC()
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, key := range []string{deviceID, "ip:" + remoteIP} {
		if key == "" || key == "ip:" {
			continue
		}
		if e, ok := b.entries[key]; ok && now.Sub(e.updatedAt) <= bandwidthTTL {
			return e.bps
		}
	}
	return 0
}

// extractRequestNetworkSpeedBps parses client-reported network speed hints from query or HTTP headers.
func extractRequestNetworkSpeedBps(r *http.Request) int64 {
	if r == nil {
		return 0
	}
	q := r.URL.Query()
	for _, k := range []string{"NetworkBandwidthBps", "EstimatedBandwidthBps", "Bandwidth"} {
		if raw := strings.TrimSpace(q.Get(k)); raw != "" {
			if v, err := strconv.ParseInt(raw, 10, 64); err == nil && v > 0 {
				return v
			}
		}
	}
	if raw := strings.TrimSpace(r.Header.Get("X-Network-Speed-Bps")); raw != "" {
		if v, err := strconv.ParseInt(raw, 10, 64); err == nil && v > 0 {
			return v
		}
	}
	if raw := strings.TrimSpace(r.Header.Get("Downlink")); raw != "" {
		if mbps, err := strconv.ParseFloat(raw, 64); err == nil && mbps > 0 {
			return int64(mbps * 1_000_000.0)
		}
	}
	if strings.EqualFold(strings.TrimSpace(r.Header.Get("Save-Data")), "on") {
		return 1_200_000
	}
	return 0
}

// safeBitrateBudget applies a 20% headroom factor to raw measured network speed to avoid rebuffering.
func safeBitrateBudget(rawSpeedBps int64) int64 {
	if rawSpeedBps <= 0 {
		return 0
	}
	budget := rawSpeedBps * 80 / 100
	if budget < 200_000 {
		budget = 200_000
	}
	return budget
}
