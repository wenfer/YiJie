package bot

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"strings"
	"sync"
	"time"
)

const (
	callbackReplayTTL      = 24 * time.Hour
	maxMemoryReplayEntries = 8192
)

// ReplayGuard claims (platform, botID, eventID) tuples so a captured webhook callback
// cannot be replayed within the 24h replay window (R-G03 / CWE-294).
// DB-backed guards survive restarts; the in-memory default is used for standalone adapters.
type ReplayGuard struct {
	db     *sql.DB
	nowFn  func() time.Time
	mu     sync.Mutex
	mem    map[string]time.Time
	maxMem int
}

func newDBReplayGuard(db *sql.DB, nowFn func() time.Time) *ReplayGuard {
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	return &ReplayGuard{db: db, nowFn: nowFn}
}

func newMemoryReplayGuard(nowFn func() time.Time) *ReplayGuard {
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	return &ReplayGuard{nowFn: nowFn, mem: make(map[string]time.Time), maxMem: maxMemoryReplayEntries}
}

var defaultReplayGuard = newMemoryReplayGuard(nil)

func (s *Store) ReplayGuard() *ReplayGuard {
	return newDBReplayGuard(s.db, s.now)
}

// Claim returns true only for the first occurrence of an event within the replay window.
// Fails closed on empty eventID so callers cannot bypass replay protection.
func (g *ReplayGuard) Claim(platform, botID, eventID string) bool {
	if g == nil {
		return true
	}
	eventID = strings.TrimSpace(eventID)
	if eventID == "" {
		return false
	}
	now := g.nowFn().UTC()
	cutoff := now.Add(-callbackReplayTTL).Unix()
	if g.db != nil {
		return g.claimDB(platform, botID, eventID, now.Unix(), cutoff)
	}
	return g.claimMemory(platform, botID, eventID, now, cutoff)
}

// fallbackReplayEventID derives a deterministic SHA-256 deduplication key from
// request headers/auth parameters and raw body when an IM callback omits an event/message ID.
func fallbackReplayEventID(rawBody []byte, headerParts ...string) string {
	h := sha256.New()
	for _, p := range headerParts {
		_, _ = h.Write([]byte(strings.TrimSpace(p)))
		_, _ = h.Write([]byte{0})
	}
	_, _ = h.Write([]byte{0xff})
	_, _ = h.Write(rawBody)
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

func (g *ReplayGuard) claimDB(platform, botID, eventID string, nowUnix, cutoff int64) bool {
	_, _ = g.db.Exec(`DELETE FROM bot_callback_replays WHERE seen_at < ?`, cutoff)
	res, err := g.db.Exec(`INSERT OR IGNORE INTO bot_callback_replays(platform, bot_id, event_id, seen_at) VALUES(?, ?, ?, ?)`,
		platform, botID, eventID, nowUnix)
	if err != nil {
		return false // fail closed on DB errors
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return false
	}
	if affected == 1 {
		return true
	}
	// Expired row from an earlier window: refresh only if still stale (guards concurrent claims).
	upd, err := g.db.Exec(`UPDATE bot_callback_replays SET seen_at = ? WHERE platform = ? AND bot_id = ? AND event_id = ? AND seen_at < ?`,
		nowUnix, platform, botID, eventID, cutoff)
	if err != nil {
		return false
	}
	n, err := upd.RowsAffected()
	return err == nil && n == 1
}

func (g *ReplayGuard) claimMemory(platform, botID, eventID string, now time.Time, cutoff int64) bool {
	key := platform + "|" + botID + "|" + eventID
	g.mu.Lock()
	defer g.mu.Unlock()
	if seen, ok := g.mem[key]; ok {
		if seen.Unix() >= cutoff {
			return false
		}
	}
	if len(g.mem) >= g.maxMem {
		for k, ts := range g.mem {
			if ts.Unix() < cutoff {
				delete(g.mem, k)
			}
		}
		for len(g.mem) >= g.maxMem {
			var oldestKey string
			var oldestTS time.Time
			for k, ts := range g.mem {
				if oldestKey == "" || ts.Before(oldestTS) {
					oldestKey, oldestTS = k, ts
				}
			}
			if oldestKey == "" {
				break
			}
			delete(g.mem, oldestKey)
		}
	}
	g.mem[key] = now
	return true
}
