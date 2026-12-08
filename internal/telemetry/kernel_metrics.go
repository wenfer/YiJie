package telemetry

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"
)

// KernelMetrics holds low-overhead SQLite counts for M1-M3 declarative kernel observability.
// Only fixed, bounded enum labels are stored — never user data, channel names, URLs, or secrets.
type KernelMetrics struct {
	WorksByKind          map[string]int64
	WorksByEnrichment    map[string]int64
	SourcesByKindHealth  map[SourceMetricKey]int64
	IntentsByState       map[string]int64
	AcquisitionsByState  map[string]int64
	DeliveryByDecision   map[string]int64
	DeliveryFallbacks    int64
	VirtualMountsEnabled int64
	VirtualMountsDisabled int64
	NotifyByKindEnabled  map[NotifyMetricKey]int64
}

// SourceMetricKey identifies a (source_kind, health_state) tuple for yijie_sources_total.
type SourceMetricKey struct {
	Kind   string
	Health string
}

// NotifyMetricKey identifies a (kind, enabled) tuple for yijie_notification_channels_total.
type NotifyMetricKey struct {
	Kind    string
	Enabled bool
}

func newEmptyKernelMetrics() KernelMetrics {
	return KernelMetrics{
		WorksByKind: map[string]int64{
			"movie":   0,
			"series":  0,
			"season":  0,
			"episode": 0,
			"video":   0,
		},
		WorksByEnrichment: map[string]int64{
			"basic":     0,
			"enriching": 0,
			"enriched":  0,
			"failed":    0,
		},
		SourcesByKindHealth: map[SourceMetricKey]int64{
			{Kind: "local", Health: "healthy"}:   0,
			{Kind: "virtual", Health: "healthy"}: 0,
			{Kind: "live", Health: "healthy"}:    0,
		},
		IntentsByState: map[string]int64{
			"wanted":           0,
			"resolving":        0,
			"awaiting_confirm": 0,
			"acquiring":        0,
			"fulfilled":        0,
			"failed":           0,
		},
		AcquisitionsByState: map[string]int64{
			"pending":   0,
			"running":   0,
			"completed": 0,
			"failed":    0,
			"cancelled": 0,
		},
		DeliveryByDecision: map[string]int64{
			"direct":       0,
			"redirect_302": 0,
			"proxy":        0,
			"transcode":    0,
		},
		NotifyByKindEnabled: map[NotifyMetricKey]int64{
			{Kind: "webhook", Enabled: true}:  0,
			{Kind: "telegram", Enabled: true}: 0,
			{Kind: "feishu", Enabled: true}:   0,
			{Kind: "wecom", Enabled: true}:    0,
		},
	}
}

// CollectKernelMetrics queries M1-M3 SQLite tables cleanly and tolerates nil DB or missing/empty tables.
func CollectKernelMetrics(ctx context.Context, db *sql.DB) KernelMetrics {
	m := newEmptyKernelMetrics()
	if db == nil {
		return m
	}

	// 1. media_works by kind
	if rows, err := db.QueryContext(ctx, `SELECT kind, COUNT(1) FROM media_works GROUP BY kind`); err == nil {
		for rows.Next() {
			var k string
			var n int64
			if rows.Scan(&k, &n) == nil {
				m.WorksByKind[sanitizeMetricEnum(k)] = n
			}
		}
		_ = rows.Close()
	}

	// 2. media_works by enrichment_state
	if rows, err := db.QueryContext(ctx, `SELECT enrichment_state, COUNT(1) FROM media_works GROUP BY enrichment_state`); err == nil {
		for rows.Next() {
			var st string
			var n int64
			if rows.Scan(&st, &n) == nil {
				m.WorksByEnrichment[sanitizeMetricEnum(st)] = n
			}
		}
		_ = rows.Close()
	}

	// 3. media_sources (non-missing) by source_kind & health_state
	if rows, err := db.QueryContext(ctx, `SELECT source_kind, health_state, COUNT(1) FROM media_sources WHERE missing = 0 GROUP BY source_kind, health_state`); err == nil {
		for rows.Next() {
			var k, h string
			var n int64
			if rows.Scan(&k, &h, &n) == nil {
				m.SourcesByKindHealth[SourceMetricKey{
					Kind:   sanitizeMetricEnum(k),
					Health: sanitizeMetricEnum(h),
				}] = n
			}
		}
		_ = rows.Close()
	}

	// 4. work_intents by state
	if rows, err := db.QueryContext(ctx, `SELECT state, COUNT(1) FROM work_intents GROUP BY state`); err == nil {
		for rows.Next() {
			var st string
			var n int64
			if rows.Scan(&st, &n) == nil {
				m.IntentsByState[sanitizeMetricEnum(st)] = n
			}
		}
		_ = rows.Close()
	}

	// 5. acquisition_tasks by state
	if rows, err := db.QueryContext(ctx, `SELECT state, COUNT(1) FROM acquisition_tasks GROUP BY state`); err == nil {
		for rows.Next() {
			var st string
			var n int64
			if rows.Scan(&st, &n) == nil {
				m.AcquisitionsByState[sanitizeMetricEnum(st)] = n
			}
		}
		_ = rows.Close()
	}

	// 6. delivery_traces by decision + fallback/error count
	if rows, err := db.QueryContext(ctx, `SELECT decision, COUNT(1) FROM delivery_traces GROUP BY decision`); err == nil {
		for rows.Next() {
			var d string
			var n int64
			if rows.Scan(&d, &n) == nil {
				m.DeliveryByDecision[sanitizeMetricEnum(d)] = n
			}
		}
		_ = rows.Close()
	}
	_ = db.QueryRowContext(ctx, `SELECT COUNT(1) FROM delivery_traces WHERE fallback_reason != '' OR upstream_status >= 400`).Scan(&m.DeliveryFallbacks)

	// 7. virtual_mounts by enabled
	if rows, err := db.QueryContext(ctx, `SELECT enabled, COUNT(1) FROM virtual_mounts GROUP BY enabled`); err == nil {
		for rows.Next() {
			var en int
			var n int64
			if rows.Scan(&en, &n) == nil {
				if en != 0 {
					m.VirtualMountsEnabled += n
				} else {
					m.VirtualMountsDisabled += n
				}
			}
		}
		_ = rows.Close()
	}

	// 8. notification_channels by kind & enabled (counts ONLY — never names/endpoints/secrets)
	if rows, err := db.QueryContext(ctx, `SELECT kind, enabled, COUNT(1) FROM notification_channels GROUP BY kind, enabled`); err == nil {
		for rows.Next() {
			var k string
			var en int
			var n int64
			if rows.Scan(&k, &en, &n) == nil {
				m.NotifyByKindEnabled[NotifyMetricKey{
					Kind:    sanitizeMetricEnum(k),
					Enabled: en != 0,
				}] = n
			}
		}
		_ = rows.Close()
	}

	return m
}

// RenderKernelMetricsPrometheus formats KernelMetrics in strict Prometheus text exposition 0.0.4 format.
func RenderKernelMetricsPrometheus(m KernelMetrics) string {
	var b strings.Builder

	b.WriteString("# HELP yijie_works_total Total canonical media works by kind.\n")
	b.WriteString("# TYPE yijie_works_total gauge\n")
	for _, k := range sortedKeys(m.WorksByKind) {
		fmt.Fprintf(&b, "yijie_works_total{kind=\"%s\"} %d\n", escapePromLabel(k), m.WorksByKind[k])
	}

	b.WriteString("# HELP yijie_enrichment_works_total Total canonical media works by enrichment state.\n")
	b.WriteString("# TYPE yijie_enrichment_works_total gauge\n")
	for _, st := range sortedKeys(m.WorksByEnrichment) {
		fmt.Fprintf(&b, "yijie_enrichment_works_total{state=\"%s\"} %d\n", escapePromLabel(st), m.WorksByEnrichment[st])
	}

	b.WriteString("# HELP yijie_sources_total Non-missing media sources by kind and health state.\n")
	b.WriteString("# TYPE yijie_sources_total gauge\n")
	srcKeys := make([]SourceMetricKey, 0, len(m.SourcesByKindHealth))
	for k := range m.SourcesByKindHealth {
		srcKeys = append(srcKeys, k)
	}
	sort.Slice(srcKeys, func(i, j int) bool {
		if srcKeys[i].Kind != srcKeys[j].Kind {
			return srcKeys[i].Kind < srcKeys[j].Kind
		}
		return srcKeys[i].Health < srcKeys[j].Health
	})
	for _, k := range srcKeys {
		fmt.Fprintf(&b, "yijie_sources_total{kind=\"%s\",health=\"%s\"} %d\n",
			escapePromLabel(k.Kind), escapePromLabel(k.Health), m.SourcesByKindHealth[k])
	}

	b.WriteString("# HELP yijie_intents_total Declarative work intents by lifecycle state.\n")
	b.WriteString("# TYPE yijie_intents_total gauge\n")
	for _, st := range sortedKeys(m.IntentsByState) {
		fmt.Fprintf(&b, "yijie_intents_total{state=\"%s\"} %d\n", escapePromLabel(st), m.IntentsByState[st])
	}

	b.WriteString("# HELP yijie_acquisitions_total Acquisition tasks by execution state.\n")
	b.WriteString("# TYPE yijie_acquisitions_total gauge\n")
	for _, st := range sortedKeys(m.AcquisitionsByState) {
		fmt.Fprintf(&b, "yijie_acquisitions_total{state=\"%s\"} %d\n", escapePromLabel(st), m.AcquisitionsByState[st])
	}

	b.WriteString("# HELP yijie_delivery_traces_total Recorded stream delivery traces by routing decision.\n")
	b.WriteString("# TYPE yijie_delivery_traces_total counter\n")
	for _, d := range sortedKeys(m.DeliveryByDecision) {
		fmt.Fprintf(&b, "yijie_delivery_traces_total{decision=\"%s\"} %d\n", escapePromLabel(d), m.DeliveryByDecision[d])
	}

	b.WriteString("# HELP yijie_delivery_fallbacks_total Recorded stream delivery fallbacks or upstream error traces.\n")
	b.WriteString("# TYPE yijie_delivery_fallbacks_total counter\n")
	fmt.Fprintf(&b, "yijie_delivery_fallbacks_total %d\n", m.DeliveryFallbacks)

	b.WriteString("# HELP yijie_virtual_mounts_total Configured native virtual cloud mounts by enabled state.\n")
	b.WriteString("# TYPE yijie_virtual_mounts_total gauge\n")
	fmt.Fprintf(&b, "yijie_virtual_mounts_total{enabled=\"true\"} %d\n", m.VirtualMountsEnabled)
	fmt.Fprintf(&b, "yijie_virtual_mounts_total{enabled=\"false\"} %d\n", m.VirtualMountsDisabled)

	b.WriteString("# HELP yijie_notification_channels_total Configured notification channels by kind and enabled state.\n")
	b.WriteString("# TYPE yijie_notification_channels_total gauge\n")
	ntfKeys := make([]NotifyMetricKey, 0, len(m.NotifyByKindEnabled))
	for k := range m.NotifyByKindEnabled {
		ntfKeys = append(ntfKeys, k)
	}
	sort.Slice(ntfKeys, func(i, j int) bool {
		if ntfKeys[i].Kind != ntfKeys[j].Kind {
			return ntfKeys[i].Kind < ntfKeys[j].Kind
		}
		return ntfKeys[i].Enabled && !ntfKeys[j].Enabled
	})
	for _, k := range ntfKeys {
		enStr := "false"
		if k.Enabled {
			enStr = "true"
		}
		fmt.Fprintf(&b, "yijie_notification_channels_total{kind=\"%s\",enabled=\"%s\"} %d\n",
			escapePromLabel(k.Kind), enStr, m.NotifyByKindEnabled[k])
	}

	return b.String()
}

func sortedKeys(m map[string]int64) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func sanitizeMetricEnum(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return "unknown"
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' {
			b.WriteByte(c)
		}
	}
	if b.Len() == 0 {
		return "unknown"
	}
	return b.String()
}

func escapePromLabel(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	s = strings.ReplaceAll(s, "\n", `\n`)
	return s
}
