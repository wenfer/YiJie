package discover

import (
	"container/list"
	"context"
	"database/sql"
	"encoding/json"
	"sync"
	"time"
)

const (
	defaultMemCacheCapacity = 512
	// R-M16: byte budgets keep the in-memory LRU bounded regardless of entry sizes.
	defaultMemCacheMaxBytes   = 32 << 20 // 32 MiB total
	defaultMemCacheMaxPayload = 4 << 20  // 4 MiB per entry
	maxSQLiteCacheRows        = 1000
	seenRingCapacity          = 60
	seenRingTTL               = 30 * time.Minute
	profileCacheTTL           = 5 * time.Minute

	ttlGenres       = 7 * 24 * time.Hour
	ttlTrending     = 6 * time.Hour
	ttlDiscover     = 12 * time.Hour
	ttlSearch       = 30 * time.Minute
	ttlDetail       = 24 * time.Hour
	ttlIDMapPos     = 14 * 24 * time.Hour
	ttlIDMapNeg     = 24 * time.Hour
	staleGraceLimit = 24 * time.Hour
)

// flightCall implements a lightweight pure-Go singleflight group without external dependencies.
type flightCall struct {
	wg  sync.WaitGroup
	val any
	err error
}

type flightGroup struct {
	mu    sync.Mutex
	calls map[string]*flightCall
}

func newFlightGroup() *flightGroup {
	return &flightGroup{calls: make(map[string]*flightCall)}
}

func (g *flightGroup) Do(key string, fn func() (any, error)) (any, error) {
	g.mu.Lock()
	if c, ok := g.calls[key]; ok {
		g.mu.Unlock()
		c.wg.Wait()
		return c.val, c.err
	}
	c := &flightCall{}
	c.wg.Add(1)
	g.calls[key] = c
	g.mu.Unlock()

	defer func() {
		g.mu.Lock()
		delete(g.calls, key)
		g.mu.Unlock()
		c.wg.Done()
	}()

	c.val, c.err = fn()
	return c.val, c.err
}

type memEntry struct {
	key       string
	payload   []byte
	fetchedAt time.Time
	expiresAt time.Time
}

// memLRU is a thread-safe fixed-capacity LRU cache with per-entry TTL.
type memLRU struct {
	mu         sync.Mutex
	cap        int
	bytes      int
	maxBytes   int
	maxPayload int
	ll         *list.List
	items      map[string]*list.Element
}

func newMemLRU(capacity int) *memLRU {
	if capacity <= 0 {
		capacity = defaultMemCacheCapacity
	}
	return &memLRU{
		cap:        capacity,
		maxBytes:   defaultMemCacheMaxBytes,
		maxPayload: defaultMemCacheMaxPayload,
		ll:         list.New(),
		items:      make(map[string]*list.Element, capacity),
	}
}

func (m *memLRU) Get(key string, now time.Time) (payload []byte, fresh bool, ok bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	elem, exists := m.items[key]
	if !exists {
		return nil, false, false
	}
	m.ll.MoveToFront(elem)
	ent := elem.Value.(*memEntry)
	if now.Before(ent.expiresAt) {
		return append([]byte(nil), ent.payload...), true, true
	}
	if now.Sub(ent.expiresAt) <= staleGraceLimit {
		return append([]byte(nil), ent.payload...), false, true
	}
	m.removeLocked(elem)
	return nil, false, false
}

func (m *memLRU) removeLocked(elem *list.Element) {
	ent := elem.Value.(*memEntry)
	m.bytes -= len(ent.payload) + len(ent.key)
	m.ll.Remove(elem)
	delete(m.items, ent.key)
}

func (m *memLRU) Set(key string, payload []byte, fetchedAt, expiresAt time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	// R-M16: reject oversized payloads and enforce a total byte budget so the
	// 512-entry LRU cannot balloon past its resident-memory share.
	if len(payload) > m.maxPayload {
		if elem, exists := m.items[key]; exists {
			m.removeLocked(elem)
		}
		return
	}
	cp := append([]byte(nil), payload...)
	entrySize := len(cp) + len(key)
	if elem, exists := m.items[key]; exists {
		m.ll.MoveToFront(elem)
		ent := elem.Value.(*memEntry)
		m.bytes += entrySize - (len(ent.payload) + len(ent.key))
		ent.payload = cp
		ent.fetchedAt = fetchedAt
		ent.expiresAt = expiresAt
	} else {
		m.bytes += entrySize
		ent := &memEntry{key: key, payload: cp, fetchedAt: fetchedAt, expiresAt: expiresAt}
		elem := m.ll.PushFront(ent)
		m.items[key] = elem
	}
	for m.ll.Len() > m.cap || (m.maxBytes > 0 && m.bytes > m.maxBytes) {
		back := m.ll.Back()
		if back == nil {
			break
		}
		m.removeLocked(back)
	}
}

func (m *memLRU) Clear() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ll.Init()
	m.items = make(map[string]*list.Element, m.cap)
	m.bytes = 0
}

// IDMapRecord caches cross-provider TMDB <-> Douban <-> IMDB mapping and Douban rating.
type IDMapRecord struct {
	MediaType    string
	TMDBID       string
	DoubanID     string
	IMDBID       string
	DoubanRating float64
	DoubanVotes  int
	Found        bool
}

type seenRing struct {
	keys      []string
	updatedAt time.Time
}

type profileCacheItem struct {
	profile   *UserProfile
	expiresAt time.Time
}

// Cache provides two-tier (L1 memory LRU + L2 SQLite discover_cache) caching, singleflight, ID mapping, and per-user rings.
type Cache struct {
	db     *sql.DB
	mem    *memLRU
	flight *flightGroup
	nowFn  func() time.Time

	profMu   sync.RWMutex
	profiles map[string]profileCacheItem

	seenMu sync.Mutex
	seen   map[string]*seenRing // key: userID + "|" + sectionID
}

func newCache(db *sql.DB) *Cache {
	return &Cache{
		db:       db,
		mem:      newMemLRU(defaultMemCacheCapacity),
		flight:   newFlightGroup(),
		nowFn:    time.Now,
		profiles: make(map[string]profileCacheItem),
		seen:     make(map[string]*seenRing),
	}
}

func (c *Cache) now() time.Time {
	if c != nil && c.nowFn != nil {
		return c.nowFn().UTC()
	}
	return time.Now().UTC()
}

// GetOrFetch resolves a JSON-serializable payload from L1 -> L2 -> singleflight upstream loader.
func (c *Cache) GetOrFetch(ctx context.Context, key, provider, kind string, ttl time.Duration, dest any, loader func(context.Context) (any, error)) error {
	now := c.now()
	if raw, fresh, ok := c.mem.Get(key, now); ok && fresh {
		if err := json.Unmarshal(raw, dest); err == nil {
			return nil
		}
	}

	var staleRaw []byte
	if c.db != nil {
		var payloadJSON, fetchedStr, expiresStr string
		err := c.db.QueryRowContext(ctx,
			`SELECT payload_json, fetched_at, expires_at FROM discover_cache WHERE cache_key = ?`, key,
		).Scan(&payloadJSON, &fetchedStr, &expiresStr)
		if err == nil {
			exp, pErr := time.Parse(time.RFC3339Nano, expiresStr)
			if pErr != nil {
				exp, _ = time.Parse(time.RFC3339, expiresStr)
			}
			fetched, _ := time.Parse(time.RFC3339Nano, fetchedStr)
			if now.Before(exp) {
				raw := []byte(payloadJSON)
				c.mem.Set(key, raw, fetched, exp)
				if uErr := json.Unmarshal(raw, dest); uErr == nil {
					return nil
				}
			} else if now.Sub(exp) <= staleGraceLimit {
				staleRaw = []byte(payloadJSON)
			}
		}
	}

	val, err := c.flight.Do(key, func() (any, error) {
		res, lErr := loader(ctx)
		if lErr != nil {
			return nil, lErr
		}
		raw, mErr := json.Marshal(res)
		if mErr != nil {
			return nil, mErr
		}
		tNow := c.now()
		exp := tNow.Add(ttl)
		c.mem.Set(key, raw, tNow, exp)
		if c.db != nil {
			_, _ = c.db.ExecContext(context.Background(), `
				INSERT INTO discover_cache(cache_key, provider, kind, payload_json, fetched_at, expires_at)
				VALUES(?, ?, ?, ?, ?, ?)
				ON CONFLICT(cache_key) DO UPDATE SET
					provider = excluded.provider,
					kind = excluded.kind,
					payload_json = excluded.payload_json,
					fetched_at = excluded.fetched_at,
					expires_at = excluded.expires_at
			`, key, provider, kind, string(raw), tNow.Format(time.RFC3339Nano), exp.Format(time.RFC3339Nano))
		}
		return raw, nil
	})
	if err != nil {
		// Stale-on-error fallback: keep UI responsive if upstream hiccups.
		if len(staleRaw) > 0 {
			if uErr := json.Unmarshal(staleRaw, dest); uErr == nil {
				return nil
			}
		}
		return err
	}
	raw, ok := val.([]byte)
	if !ok {
		return nil
	}
	return json.Unmarshal(raw, dest)
}

// ClearMemory drops all in-memory cache entries (profiles, L1 responses, seen rings).
func (c *Cache) ClearMemory() {
	c.mem.Clear()
	c.profMu.Lock()
	c.profiles = make(map[string]profileCacheItem)
	c.profMu.Unlock()
	c.seenMu.Lock()
	c.seen = make(map[string]*seenRing)
	c.seenMu.Unlock()
}

// ClearSQLiteByKind deletes cached rows matching kind (e.g. on settings change).
func (c *Cache) ClearAllCaches(ctx context.Context) {
	c.ClearMemory()
	if c.db != nil {
		_, _ = c.db.ExecContext(ctx, `DELETE FROM discover_cache`)
	}
}

// PruneExpired removes expired rows from discover_cache & discover_id_map and caps discover_cache at 1000 rows (LRU by fetched_at).
func (c *Cache) PruneExpired(ctx context.Context) {
	if c.db == nil {
		return
	}
	nowStr := c.now().Format(time.RFC3339Nano)
	_, _ = c.db.ExecContext(ctx, `DELETE FROM discover_cache WHERE expires_at < ?`, nowStr)
	_, _ = c.db.ExecContext(ctx, `DELETE FROM discover_id_map WHERE expires_at < ?`, nowStr)

	// Enforce 1000-row cap on discover_cache to keep SQLite compact for VACUUM INTO backups.
	var count int
	if err := c.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM discover_cache`).Scan(&count); err == nil && count > maxSQLiteCacheRows {
		excess := count - maxSQLiteCacheRows
		_, _ = c.db.ExecContext(ctx, `
			DELETE FROM discover_cache
			WHERE cache_key IN (
				SELECT cache_key FROM discover_cache ORDER BY fetched_at ASC LIMIT ?
			)
		`, excess)
	}
}

// LookupIDMapByTMDB returns a cached cross-provider mapping if present and unexpired.
func (c *Cache) LookupIDMapByTMDB(ctx context.Context, mediaType, tmdbID string) (*IDMapRecord, bool) {
	if c.db == nil || tmdbID == "" {
		return nil, false
	}
	var rec IDMapRecord
	var expStr string
	err := c.db.QueryRowContext(ctx, `
		SELECT media_type, tmdb_id, douban_id, imdb_id, douban_rating, douban_votes, expires_at
		FROM discover_id_map
		WHERE media_type = ? AND tmdb_id = ?
		ORDER BY updated_at DESC
		LIMIT 1
	`, mediaType, tmdbID).Scan(&rec.MediaType, &rec.TMDBID, &rec.DoubanID, &rec.IMDBID, &rec.DoubanRating, &rec.DoubanVotes, &expStr)
	if err != nil {
		return nil, false
	}
	exp, _ := time.Parse(time.RFC3339Nano, expStr)
	if !c.now().Before(exp) {
		return nil, false
	}
	rec.Found = rec.DoubanID != ""
	return &rec, true
}

// LookupIDMapByDouban returns a cached cross-provider mapping by Douban ID.
func (c *Cache) LookupIDMapByDouban(ctx context.Context, mediaType, doubanID string) (*IDMapRecord, bool) {
	if c.db == nil || doubanID == "" {
		return nil, false
	}
	var rec IDMapRecord
	var expStr string
	err := c.db.QueryRowContext(ctx, `
		SELECT media_type, tmdb_id, douban_id, imdb_id, douban_rating, douban_votes, expires_at
		FROM discover_id_map
		WHERE media_type = ? AND douban_id = ?
		ORDER BY updated_at DESC
		LIMIT 1
	`, mediaType, doubanID).Scan(&rec.MediaType, &rec.TMDBID, &rec.DoubanID, &rec.IMDBID, &rec.DoubanRating, &rec.DoubanVotes, &expStr)
	if err != nil {
		return nil, false
	}
	exp, _ := time.Parse(time.RFC3339Nano, expStr)
	if !c.now().Before(exp) {
		return nil, false
	}
	rec.Found = rec.TMDBID != ""
	return &rec, true
}

// SaveIDMap persists a positive (14d) or negative (24h) cross-provider mapping.
func (c *Cache) SaveIDMap(ctx context.Context, rec IDMapRecord, positive bool) {
	if c.db == nil || (rec.TMDBID == "" && rec.DoubanID == "") {
		return
	}
	ttl := ttlIDMapNeg
	if positive {
		ttl = ttlIDMapPos
	}
	now := c.now()
	exp := now.Add(ttl)
	_, _ = c.db.ExecContext(ctx, `
		INSERT INTO discover_id_map(media_type, tmdb_id, douban_id, imdb_id, douban_rating, douban_votes, updated_at, expires_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(media_type, tmdb_id, douban_id) DO UPDATE SET
			imdb_id = CASE WHEN excluded.imdb_id != '' THEN excluded.imdb_id ELSE discover_id_map.imdb_id END,
			douban_rating = CASE WHEN excluded.douban_rating > 0 THEN excluded.douban_rating ELSE discover_id_map.douban_rating END,
			douban_votes = CASE WHEN excluded.douban_votes > 0 THEN excluded.douban_votes ELSE discover_id_map.douban_votes END,
			updated_at = excluded.updated_at,
			expires_at = excluded.expires_at
	`, rec.MediaType, rec.TMDBID, rec.DoubanID, rec.IMDBID, rec.DoubanRating, rec.DoubanVotes, now.Format(time.RFC3339Nano), exp.Format(time.RFC3339Nano))
}

func (c *Cache) GetProfile(userID string) (*UserProfile, bool) {
	c.profMu.RLock()
	item, ok := c.profiles[userID]
	c.profMu.RUnlock()
	if !ok || !c.now().Before(item.expiresAt) {
		return nil, false
	}
	return item.profile, true
}

func (c *Cache) SetProfile(userID string, prof *UserProfile) {
	c.profMu.Lock()
	c.profiles[userID] = profileCacheItem{profile: prof, expiresAt: c.now().Add(profileCacheTTL)}
	c.profMu.Unlock()
}

func (c *Cache) InvalidateUser(userID string) {
	c.profMu.Lock()
	delete(c.profiles, userID)
	c.profMu.Unlock()

	prefix := userID + "|"
	c.seenMu.Lock()
	for k := range c.seen {
		if len(k) >= len(prefix) && k[:len(prefix)] == prefix {
			delete(c.seen, k)
		}
	}
	c.seenMu.Unlock()
}

func (c *Cache) GetSeen(userID, sectionID string) map[string]bool {
	k := userID + "|" + sectionID
	c.seenMu.Lock()
	defer c.seenMu.Unlock()
	ring, ok := c.seen[k]
	if !ok || c.now().Sub(ring.updatedAt) > seenRingTTL {
		delete(c.seen, k)
		return nil
	}
	out := make(map[string]bool, len(ring.keys))
	for _, id := range ring.keys {
		out[id] = true
	}
	return out
}

func (c *Cache) RecordSeen(userID, sectionID string, keys []string) {
	if len(keys) == 0 {
		return
	}
	k := userID + "|" + sectionID
	now := c.now()
	c.seenMu.Lock()
	defer c.seenMu.Unlock()
	ring, ok := c.seen[k]
	if !ok || now.Sub(ring.updatedAt) > seenRingTTL {
		ring = &seenRing{keys: make([]string, 0, seenRingCapacity)}
		c.seen[k] = ring
	}
	exists := make(map[string]bool, len(ring.keys))
	for _, existing := range ring.keys {
		exists[existing] = true
	}
	for _, key := range keys {
		if key == "" || exists[key] {
			continue
		}
		exists[key] = true
		ring.keys = append(ring.keys, key)
	}
	if len(ring.keys) > seenRingCapacity {
		ring.keys = ring.keys[len(ring.keys)-seenRingCapacity:]
	}
	ring.updatedAt = now
}
