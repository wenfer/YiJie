package kernel

import (
	"context"
	"math"
	"math/rand"
	"sort"
	"strings"
	"sync"
	"time"
)

// ProviderBudgetConfig defines token-bucket rate limiting and exponential backoff
// parameters protecting a cloud storage or external provider account.
type ProviderBudgetConfig struct {
	RatePerSec     float64       `json:"rate_per_sec"`
	Burst          int           `json:"burst"`
	InitialBackoff time.Duration `json:"initial_backoff"`
	MaxBackoff     time.Duration `json:"max_backoff"`
	BackoffFactor  float64       `json:"backoff_factor"`
}

// DefaultProviderBudgetConfig returns conservative cloud-safe defaults.
func DefaultProviderBudgetConfig() ProviderBudgetConfig {
	return ProviderBudgetConfig{
		RatePerSec:     2.0,
		Burst:          5,
		InitialBackoff: 5 * time.Second,
		MaxBackoff:     15 * time.Minute,
		BackoffFactor:  2.0,
	}
}

// ConservativeProviderBudgetConfig returns vendor-agnostic risk-control defaults
// applied across cloud storage providers to avoid triggering upstream rate limits.
func ConservativeProviderBudgetConfig() ProviderBudgetConfig {
	return ProviderBudgetConfig{
		RatePerSec:     0.6,
		Burst:          1,
		InitialBackoff: 15 * time.Minute,
		MaxBackoff:     24 * time.Hour,
		BackoffFactor:  4.0,
	}
}

func (c ProviderBudgetConfig) normalized() ProviderBudgetConfig {
	def := DefaultProviderBudgetConfig()
	if c.RatePerSec <= 0 {
		c.RatePerSec = def.RatePerSec
	}
	if c.Burst <= 0 {
		c.Burst = def.Burst
	}
	if c.InitialBackoff <= 0 {
		c.InitialBackoff = def.InitialBackoff
	}
	if c.MaxBackoff < c.InitialBackoff {
		c.MaxBackoff = def.MaxBackoff
		if c.MaxBackoff < c.InitialBackoff {
			c.MaxBackoff = c.InitialBackoff
		}
	}
	if c.BackoffFactor < 1.0 {
		c.BackoffFactor = def.BackoffFactor
	}
	return c
}

// ProviderBudgetStatus is a read-only diagnostic snapshot of a provider's budget state.
type ProviderBudgetStatus struct {
	ProviderID          string        `json:"provider_id"`
	AvailableTokens     float64       `json:"available_tokens"`
	Burst               int           `json:"burst"`
	RatePerSec          float64       `json:"rate_per_sec"`
	ConsecutiveFailures int           `json:"consecutive_failures"`
	InBackoff           bool          `json:"in_backoff"`
	BackoffUntil        time.Time     `json:"backoff_until,omitempty"`
	RetryAfter          time.Duration `json:"retry_after"`
}

type providerBucket struct {
	cfg                 ProviderBudgetConfig
	tokens              float64
	lastRefill          time.Time
	consecutiveFailures int
	backoffUntil        time.Time
}

func (b *providerBucket) refill(now time.Time) {
	if b.lastRefill.IsZero() {
		b.lastRefill = now
		b.tokens = float64(b.cfg.Burst)
		return
	}
	if now.After(b.lastRefill) {
		elapsed := now.Sub(b.lastRefill).Seconds()
		b.tokens = math.Min(float64(b.cfg.Burst), b.tokens+elapsed*b.cfg.RatePerSec)
		b.lastRefill = now
	}
}

// RateBudget coordinates per-provider token buckets and exponential backoff cooldowns.
type RateBudget struct {
	mu         sync.Mutex
	defaultCfg ProviderBudgetConfig
	buckets    map[string]*providerBucket
	nowFn      func() time.Time
}

// NewRateBudget constructs a RateBudget with default per-provider settings.
func NewRateBudget(defaultCfg ProviderBudgetConfig) *RateBudget {
	return &RateBudget{
		defaultCfg: defaultCfg.normalized(),
		buckets:    make(map[string]*providerBucket),
		nowFn:      func() time.Time { return time.Now().UTC() },
	}
}

// WithClock overrides the clock source (primarily for deterministic unit testing).
func (rb *RateBudget) WithClock(nowFn func() time.Time) *RateBudget {
	rb.mu.Lock()
	defer rb.mu.Unlock()
	if nowFn != nil {
		rb.nowFn = nowFn
	}
	return rb
}

// Configure sets or updates the budget configuration for a specific provider.
func (rb *RateBudget) Configure(providerID string, cfg ProviderBudgetConfig) {
	key := normalizeProviderKey(providerID)
	norm := cfg.normalized()

	rb.mu.Lock()
	defer rb.mu.Unlock()
	now := rb.nowFn()
	b, ok := rb.buckets[key]
	if !ok {
		rb.buckets[key] = &providerBucket{
			cfg:        norm,
			tokens:     float64(norm.Burst),
			lastRefill: now,
		}
		return
	}
	b.refill(now)
	b.cfg = norm
	if b.tokens > float64(norm.Burst) {
		b.tokens = float64(norm.Burst)
	}
}

func (rb *RateBudget) getOrCreateLocked(providerID string, now time.Time) *providerBucket {
	key := normalizeProviderKey(providerID)
	b, ok := rb.buckets[key]
	if !ok {
		b = &providerBucket{
			cfg:        rb.defaultCfg,
			tokens:     float64(rb.defaultCfg.Burst),
			lastRefill: now,
		}
		rb.buckets[key] = b
	}
	return b
}

// Allow attempts to consume one request token for providerID without blocking.
// When denied, retryAfter indicates how long the caller should wait before retrying.
func (rb *RateBudget) Allow(providerID string) (bool, time.Duration) {
	rb.mu.Lock()
	defer rb.mu.Unlock()

	now := rb.nowFn()
	b := rb.getOrCreateLocked(providerID, now)

	if now.Before(b.backoffUntil) {
		return false, b.backoffUntil.Sub(now)
	}

	b.refill(now)
	if b.tokens >= 1.0 {
		b.tokens -= 1.0
		return true, 0
	}

	missing := 1.0 - b.tokens
	waitSec := missing / b.cfg.RatePerSec
	waitDur := time.Duration(math.Ceil(waitSec * float64(time.Second)))
	if waitDur <= 0 {
		waitDur = time.Millisecond
	}
	return false, waitDur
}

// Wait blocks until a token is acquired for providerID or ctx is cancelled.
func (rb *RateBudget) Wait(ctx context.Context, providerID string) error {
	for {
		ok, retryAfter := rb.Allow(providerID)
		if ok {
			return nil
		}
		timer := time.NewTimer(retryAfter)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

// retryAfterLocked reports how long the caller must wait before a request to
// providerID would be admitted (0 when immediately allowed). It neither
// consumes a token nor mutates refill state.
func (rb *RateBudget) retryAfterLocked(providerID string, now time.Time) time.Duration {
	b := rb.getOrCreateLocked(providerID, now)
	if now.Before(b.backoffUntil) {
		return b.backoffUntil.Sub(now)
	}
	b.refill(now)
	if b.tokens >= 1.0 {
		return 0
	}
	missing := 1.0 - b.tokens
	waitSec := missing / b.cfg.RatePerSec
	d := time.Duration(math.Ceil(waitSec * float64(time.Second)))
	if d <= 0 {
		d = time.Millisecond
	}
	return d
}

// WaitAvailable blocks until a token for providerID would be admitted WITHOUT
// consuming it, or until maxWait elapses / ctx is cancelled (R-M14). Use it to
// pace batch loops whose real consumption happens in the callee's own Allow.
func (rb *RateBudget) WaitAvailable(ctx context.Context, providerID string, maxWait time.Duration) error {
	deadline := time.Time{}
	if maxWait > 0 {
		deadline = rb.nowFn().Add(maxWait)
	}
	for {
		rb.mu.Lock()
		now := rb.nowFn()
		wait := rb.retryAfterLocked(providerID, now)
		rb.mu.Unlock()
		if wait <= 0 {
			return nil
		}
		if !deadline.IsZero() {
			if remaining := deadline.Sub(now); remaining <= 0 {
				return ErrRateLimited
			} else if wait > remaining {
				wait = remaining
			}
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

// WaitWithJitter acquires a token for providerID and adds bounded random jitter (up to ±jitterFrac of one token interval)
// to break predictable periodic request bursts. Skips extra jitter for high-rate budgets (>= 100 req/s).
func (rb *RateBudget) WaitWithJitter(ctx context.Context, providerID string, jitterFrac float64) error {
	if err := rb.Wait(ctx, providerID); err != nil {
		return err
	}
	if jitterFrac <= 0 {
		return nil
	}
	rb.mu.Lock()
	b := rb.getOrCreateLocked(providerID, rb.nowFn())
	rate := b.cfg.RatePerSec
	rb.mu.Unlock()
	if rate <= 0 || rate >= 100 {
		return nil
	}
	interval := time.Duration(float64(time.Second) / rate)
	extraMax := float64(interval) * jitterFrac
	if extraMax <= 0 {
		return nil
	}
	extra := time.Duration(rand.Float64() * extraMax)
	if extra <= 0 {
		return nil
	}
	timer := time.NewTimer(extra)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// SetBackoffUntil hydrates a persisted cooldown deadline into the in-memory bucket.
func (rb *RateBudget) SetBackoffUntil(providerID string, until time.Time, consecutiveFailures int) {
	rb.mu.Lock()
	defer rb.mu.Unlock()
	now := rb.nowFn()
	b := rb.getOrCreateLocked(providerID, now)
	if until.After(b.backoffUntil) {
		b.backoffUntil = until
	}
	if consecutiveFailures > b.consecutiveFailures {
		b.consecutiveFailures = consecutiveFailures
	}
}

// RecordRateLimit records an upstream 429/403 risk-control signal and enters or escalates
// exponential backoff for providerID, returning the effective cooldown duration.
func (rb *RateBudget) RecordRateLimit(providerID string, serverRetryAfter time.Duration) time.Duration {
	rb.mu.Lock()
	defer rb.mu.Unlock()

	now := rb.nowFn()
	b := rb.getOrCreateLocked(providerID, now)
	b.consecutiveFailures++

	exp := math.Pow(b.cfg.BackoffFactor, float64(b.consecutiveFailures-1))
	computedFloat := float64(b.cfg.InitialBackoff) * exp
	computed := b.cfg.MaxBackoff
	if computedFloat < float64(b.cfg.MaxBackoff) {
		computed = time.Duration(computedFloat)
	}

	delay := computed
	if serverRetryAfter > delay {
		delay = serverRetryAfter
	}

	b.tokens = 0
	b.lastRefill = now
	b.backoffUntil = now.Add(delay)
	return delay
}

// RecordSuccess clears exponential backoff state after a successful upstream call.
func (rb *RateBudget) RecordSuccess(providerID string) {
	rb.mu.Lock()
	defer rb.mu.Unlock()

	now := rb.nowFn()
	b := rb.getOrCreateLocked(providerID, now)
	b.consecutiveFailures = 0
	b.backoffUntil = time.Time{}
}

// Status returns a diagnostic snapshot for providerID.
func (rb *RateBudget) Status(providerID string) ProviderBudgetStatus {
	rb.mu.Lock()
	defer rb.mu.Unlock()

	now := rb.nowFn()
	b := rb.getOrCreateLocked(providerID, now)
	b.refill(now)

	inBackoff := now.Before(b.backoffUntil)
	var retryAfter time.Duration
	if inBackoff {
		retryAfter = b.backoffUntil.Sub(now)
	}
	return ProviderBudgetStatus{
		ProviderID:          normalizeProviderKey(providerID),
		AvailableTokens:     b.tokens,
		Burst:               b.cfg.Burst,
		RatePerSec:          b.cfg.RatePerSec,
		ConsecutiveFailures: b.consecutiveFailures,
		InBackoff:           inBackoff,
		BackoffUntil:        b.backoffUntil,
		RetryAfter:          retryAfter,
	}
}

// RateBudgetStatus is a Console-friendly diagnostic snapshot for a provider's rate budget.
type RateBudgetStatus struct {
	ProviderID      string  `json:"provider_id"`
	TokensRemaining float64 `json:"tokens_remaining"`
	Capacity        int     `json:"capacity"`
	RatePerSec      float64 `json:"rate_per_sec"`
	BackoffUntil    string  `json:"backoff_until,omitempty"`
	Consecutive429  int     `json:"consecutive_429"`
	InBackoff       bool    `json:"in_backoff"`
}

// ListProviderStatuses returns sorted rate-budget status snapshots for all tracked providers.
func (rb *RateBudget) ListProviderStatuses() []RateBudgetStatus {
	rb.mu.Lock()
	defer rb.mu.Unlock()

	now := rb.nowFn()
	keys := make([]string, 0, len(rb.buckets))
	for k := range rb.buckets {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	out := make([]RateBudgetStatus, 0, len(keys))
	for _, k := range keys {
		b := rb.buckets[k]
		b.refill(now)
		inBackoff := now.Before(b.backoffUntil)
		var backoffUntil string
		if inBackoff {
			backoffUntil = b.backoffUntil.UTC().Format(time.RFC3339)
		}
		out = append(out, RateBudgetStatus{
			ProviderID:      k,
			TokensRemaining: math.Round(b.tokens*100) / 100,
			Capacity:        b.cfg.Burst,
			RatePerSec:      b.cfg.RatePerSec,
			BackoffUntil:    backoffUntil,
			Consecutive429:  b.consecutiveFailures,
			InBackoff:       inBackoff,
		})
	}
	return out
}

func normalizeProviderKey(providerID string) string {
	p := strings.TrimSpace(strings.ToLower(providerID))
	if p == "" {
		return "default"
	}
	return p
}
