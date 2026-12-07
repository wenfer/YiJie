package jellyfin

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

const wsGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

type wsHub struct {
	mu                sync.RWMutex
	clients           map[*wsClient]struct{}
	keepAliveInterval time.Duration
}

func newWSHub() *wsHub {
	return &wsHub{
		clients:           make(map[*wsClient]struct{}),
		keepAliveInterval: 25 * time.Second,
	}
}

type wsClient struct {
	hub      *wsHub
	userID   string
	role     string
	deviceID string
	conn     net.Conn
	bw       *bufio.Writer
	writeMu  sync.Mutex
	sendCh   chan []byte
	done     chan struct{}
	closeOnce sync.Once
}

type wsMessageEnvelope struct {
	MessageType string          `json:"MessageType"`
	MessageId   string          `json:"MessageId,omitempty"`
	Data        json.RawMessage `json:"Data,omitempty"`
}

func newWSMessageID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func (c *wsClient) close() {
	c.closeOnce.Do(func() {
		close(c.done)
		c.hub.remove(c)
		_ = c.conn.Close()
	})
}

func (c *wsClient) enqueue(msg any) {
	raw, err := json.Marshal(msg)
	if err != nil {
		return
	}
	select {
	case c.sendCh <- raw:
	default:
		// Slow consumer: drop newest push rather than blocking playback endpoints.
	}
}

func (h *wsHub) add(c *wsClient) {
	h.mu.Lock()
	h.clients[c] = struct{}{}
	h.mu.Unlock()
}

func (h *wsHub) remove(c *wsClient) {
	h.mu.Lock()
	delete(h.clients, c)
	h.mu.Unlock()
}

func (h *wsHub) ClientCount() int {
	h.mu.RLock()
	n := len(h.clients)
	h.mu.RUnlock()
	return n
}

func (h *wsHub) snapshotClients() []*wsClient {
	h.mu.RLock()
	out := make([]*wsClient, 0, len(h.clients))
	for c := range h.clients {
		out = append(out, c)
	}
	h.mu.RUnlock()
	return out
}

// SetWebSocketKeepAlive overrides the periodic KeepAlive interval (intended for tests).
func (s *Server) SetWebSocketKeepAlive(d time.Duration) {
	if s.ws != nil && d > 0 {
		s.ws.mu.Lock()
		s.ws.keepAliveInterval = d
		s.ws.mu.Unlock()
	}
}

// handleWebSocket serves Jellyfin 12.x /socket (plus legacy /embywebsocket alias) read-only push channels (D35).
func (s *Server) handleWebSocket(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") ||
		!headerHasToken(r.Header.Get("Connection"), "upgrade") {
		http.Error(w, "websocket upgrade required", http.StatusUpgradeRequired)
		return
	}
	wsKey := strings.TrimSpace(r.Header.Get("Sec-WebSocket-Key"))
	if wsKey == "" {
		http.Error(w, "missing Sec-WebSocket-Key", http.StatusBadRequest)
		return
	}

	sess := sessionFromReq(r)
	if sess == nil {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}

	rc := http.NewResponseController(w)
	conn, rw, err := rc.Hijack()
	if err != nil {
		http.Error(w, "websocket hijack unsupported", http.StatusInternalServerError)
		return
	}

	sum := sha1.Sum([]byte(wsKey + wsGUID))
	accept := base64.StdEncoding.EncodeToString(sum[:])

	var sb strings.Builder
	sb.WriteString("HTTP/1.1 101 Switching Protocols\r\n")
	sb.WriteString("Upgrade: websocket\r\n")
	sb.WriteString("Connection: Upgrade\r\n")
	sb.WriteString("Sec-WebSocket-Accept: ")
	sb.WriteString(accept)
	sb.WriteString("\r\n\r\n")
	if _, err := rw.WriteString(sb.String()); err != nil {
		_ = conn.Close()
		return
	}
	if err := rw.Flush(); err != nil {
		_ = conn.Close()
		return
	}

	devID := r.URL.Query().Get("deviceId")
	if devID == "" {
		devID = sess.Client.DeviceID
	}

	client := &wsClient{
		hub:      s.ws,
		userID:   sess.User.ID,
		role:     string(sess.User.Role),
		deviceID: devID,
		conn:     conn,
		bw:       rw.Writer,
		sendCh:   make(chan []byte, 32),
		done:     make(chan struct{}),
	}
	s.ws.add(client)

	client.enqueue(map[string]any{
		"MessageType": "ForceKeepAlive",
		"MessageId":   newWSMessageID(),
		"Data":        int(s.wsKeepAlive().Seconds()),
	})

	go client.writeLoop(s.wsKeepAlive())
	s.wsReadLoop(client, rw.Reader)
}

func (s *Server) wsKeepAlive() time.Duration {
	if s.ws == nil {
		return 25 * time.Second
	}
	s.ws.mu.RLock()
	d := s.ws.keepAliveInterval
	s.ws.mu.RUnlock()
	if d <= 0 {
		return 25 * time.Second
	}
	return d
}

func (c *wsClient) writeLoop(keepAlive time.Duration) {
	ticker := time.NewTicker(keepAlive)
	defer ticker.Stop()
	defer c.close()

	for {
		select {
		case <-c.done:
			return
		case payload := <-c.sendCh:
			if err := c.writeFrame(0x1, payload); err != nil {
				return
			}
		case <-ticker.C:
			ka, _ := json.Marshal(map[string]any{
				"MessageType": "KeepAlive",
				"MessageId":   newWSMessageID(),
			})
			if err := c.writeFrame(0x1, ka); err != nil {
				return
			}
			if err := c.writeFrame(0x9, nil); err != nil {
				return
			}
		}
	}
}

func (c *wsClient) writeFrame(opcode byte, payload []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()

	_ = c.conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	var hdr [10]byte
	hdr[0] = 0x80 | (opcode & 0x0f)
	n := len(payload)
	hdrLen := 2
	switch {
	case n < 126:
		hdr[1] = byte(n)
	case n <= 65535:
		hdr[1] = 126
		binary.BigEndian.PutUint16(hdr[2:4], uint16(n))
		hdrLen = 4
	default:
		hdr[1] = 127
		binary.BigEndian.PutUint64(hdr[2:10], uint64(n))
		hdrLen = 10
	}
	if _, err := c.bw.Write(hdr[:hdrLen]); err != nil {
		return err
	}
	if n > 0 {
		if _, err := c.bw.Write(payload); err != nil {
			return err
		}
	}
	return c.bw.Flush()
}

func (s *Server) wsReadLoop(c *wsClient, br *bufio.Reader) {
	defer c.close()
	readTimeout := 3 * s.wsKeepAlive()
	if readTimeout < 30*time.Second {
		readTimeout = 30 * time.Second
	}
	for {
		_ = c.conn.SetReadDeadline(time.Now().Add(readTimeout))
		op, payload, err := readWSFrame(br)
		if err != nil {
			return
		}
		switch op {
		case 0x8: // Close
			_ = c.writeFrame(0x8, nil)
			return
		case 0x9: // Ping
			_ = c.writeFrame(0xA, payload)
		case 0xA: // Pong
			continue
		case 0x1, 0x2:
			var env wsMessageEnvelope
			if err := json.Unmarshal(payload, &env); err != nil {
				continue
			}
			switch env.MessageType {
			case "KeepAlive":
				c.enqueue(map[string]any{
					"MessageType": "KeepAlive",
					"MessageId":   newWSMessageID(),
				})
			case "SessionsStart":
				c.enqueue(map[string]any{
					"MessageType": "Sessions",
					"MessageId":   newWSMessageID(),
					"Data":        s.buildSessionsSnapshotFor(context.Background(), c.userID, c.role),
				})
			case "Play", "Playstate", "GeneralCommand", "SendString":
				// D35: explicitly status-only WebSocket channel; ignore remote-control commands.
				if s.logger != nil {
					s.logger.Debug("ignored unsupported jellyfin remote control ws message", "type", env.MessageType, "user_id", c.userID)
				}
			}
		}
	}
}

func readWSFrame(br *bufio.Reader) (byte, []byte, error) {
	var hdr [2]byte
	if _, err := io.ReadFull(br, hdr[:]); err != nil {
		return 0, nil, err
	}
	opcode := hdr[0] & 0x0f
	masked := (hdr[1] & 0x80) != 0
	length := uint64(hdr[1] & 0x7f)

	switch length {
	case 126:
		var b [2]byte
		if _, err := io.ReadFull(br, b[:]); err != nil {
			return 0, nil, err
		}
		length = uint64(binary.BigEndian.Uint16(b[:]))
	case 127:
		var b [8]byte
		if _, err := io.ReadFull(br, b[:]); err != nil {
			return 0, nil, err
		}
		length = binary.BigEndian.Uint64(b[:])
	}
	if length > 64*1024 {
		return 0, nil, io.ErrShortBuffer
	}

	var maskKey [4]byte
	if masked {
		if _, err := io.ReadFull(br, maskKey[:]); err != nil {
			return 0, nil, err
		}
	}

	payload := make([]byte, length)
	if length > 0 {
		if _, err := io.ReadFull(br, payload); err != nil {
			return 0, nil, err
		}
	}
	if masked {
		for i := range payload {
			payload[i] ^= maskKey[i%4]
		}
	}
	return opcode, payload, nil
}

func headerHasToken(headerVal, token string) bool {
	for _, part := range strings.Split(headerVal, ",") {
		if strings.EqualFold(strings.TrimSpace(part), token) {
			return true
		}
	}
	return false
}

func (s *Server) buildSessionsSnapshotFor(ctx context.Context, userID, role string) []SessionDto {
	if s.ws == nil {
		return nil
	}
	tokens, err := s.auth.ListActiveTokens(ctx)
	if err != nil {
		return []SessionDto{}
	}
	// Map latest active playback state by user+device when available.
	type playRow struct {
		itemID, mediaSourceID, playMethod, state string
		posTicks                                 int64
		isPaused                                 bool
	}
	activePlay := make(map[string]playRow)
	if s.db != nil {
		cutoff := time.Now().UTC().Add(-DefaultPlaybackSessionIdleTimeout).Format(time.RFC3339Nano)
		rows, qErr := s.db.QueryContext(ctx, `
			SELECT user_id, device_id, item_id, media_source_id, play_method, position_ticks, is_paused, state
			FROM playback_sessions
			WHERE state = 'playing' AND julianday(last_activity_at) >= julianday(?)
			ORDER BY last_activity_at DESC
		`, cutoff)
		if qErr == nil {
			defer rows.Close()
			for rows.Next() {
				var uid, did string
				var pr playRow
				var pausedInt int
				if rows.Scan(&uid, &did, &pr.itemID, &pr.mediaSourceID, &pr.playMethod, &pr.posTicks, &pausedInt, &pr.state) == nil {
					pr.isPaused = pausedInt != 0
					k := uid + "|" + did
					if _, exists := activePlay[k]; !exists {
						activePlay[k] = pr
					}
				}
			}
		}
	}

	out := make([]SessionDto, 0, len(tokens))
	for _, t := range tokens {
		if role != "admin" && t.UserID != userID {
			continue
		}
		dto := SessionDto{
			PlayState:           PlayerStateInfo{CanSeek: true, RepeatMode: "RepeatNone", PlaybackOrder: "Default"},
			AdditionalUsers:     []any{},
			RemoteEndPoint:      t.RemoteIP,
			Id:                  t.ID,
			UserId:              t.UserID,
			UserName:            t.Username,
			Client:              t.ClientName,
			LastActivityDate:    t.LastActiveAt,
			LastPlaybackCheckIn: t.LastActiveAt,
			DeviceName:          t.DeviceName,
			DeviceId:            t.DeviceID,
			ApplicationVersion:  t.ClientVersion,
			IsActive:            true,
		}
		if pr, ok := activePlay[t.UserID+"|"+t.DeviceID]; ok {
			dto.PlayState.PositionTicks = pr.posTicks
			dto.PlayState.IsPaused = pr.isPaused
			dto.PlayState.PlayMethod = pr.playMethod
			dto.PlayState.MediaSourceId = pr.mediaSourceID
		}
		out = append(out, dto)
	}
	return out
}

// NotifySessions pushes a Jellyfin "Sessions" update to relevant connected WebSocket clients (D35).
func (s *Server) NotifySessions(userID string) {
	if s.ws == nil || s.ws.ClientCount() == 0 {
		return
	}
	cache := make(map[string][]SessionDto)
	for _, c := range s.ws.snapshotClients() {
		if userID != "" && c.role != "admin" && c.userID != userID {
			continue
		}
		key := "user:" + c.userID
		if c.role == "admin" {
			key = "admin"
		}
		snap, ok := cache[key]
		if !ok {
			snap = s.buildSessionsSnapshotFor(context.Background(), c.userID, c.role)
			cache[key] = snap
		}
		c.enqueue(map[string]any{
			"MessageType": "Sessions",
			"MessageId":   newWSMessageID(),
			"Data":        snap,
		})
	}
}

// NotifyUserDataChanged pushes a "UserDataChanged" message for the given user and item IDs (D35).
func (s *Server) NotifyUserDataChanged(userID string, itemIDs ...string) {
	if s.ws == nil || s.ws.ClientCount() == 0 || len(itemIDs) == 0 {
		return
	}
	list := make([]UserItemDataDto, 0, len(itemIDs))
	ctx := context.Background()
	for _, id := range itemIDs {
		if id == "" {
			continue
		}
		list = append(list, s.getUserItemDataDTO(ctx, userID, id))
	}
	if len(list) == 0 {
		return
	}
	msg := map[string]any{
		"MessageType": "UserDataChanged",
		"MessageId":   newWSMessageID(),
		"Data": map[string]any{
			"UserId":       userID,
			"UserDataList": list,
		},
	}
	for _, c := range s.ws.snapshotClients() {
		if c.userID == userID {
			c.enqueue(msg)
		}
	}
}

// NotifyLibraryChanged broadcasts a "LibraryChanged" message to connected WebSocket clients (D35).
func (s *Server) NotifyLibraryChanged(libraryID string, itemIDs ...string) {
	var folders []string
	if libraryID != "" {
		folders = []string{libraryID}
	}
	s.broadcastLibraryChanged(folders, nil, itemIDs, nil)
}

// NotifyLibraryItemsRemoved broadcasts a "LibraryChanged" removal message to connected WebSocket clients.
func (s *Server) NotifyLibraryItemsRemoved(libraryID string, itemIDs ...string) {
	var folders []string
	if libraryID != "" {
		folders = []string{libraryID}
	}
	s.broadcastLibraryChanged(nil, folders, nil, itemIDs)
}

func (s *Server) broadcastLibraryChanged(foldersAdded, foldersRemoved, itemsAdded, itemsRemoved []string) {
	if s.ws == nil || s.ws.ClientCount() == 0 {
		return
	}
	nonNil := func(xs []string) []string {
		if xs == nil {
			return []string{}
		}
		return xs
	}
	fa := nonNil(foldersAdded)
	fr := nonNil(foldersRemoved)
	cf := fa
	if len(cf) == 0 {
		cf = fr
	}
	msg := map[string]any{
		"MessageType": "LibraryChanged",
		"MessageId":   newWSMessageID(),
		"Data": map[string]any{
			"FoldersAddedTo":     fa,
			"FoldersRemovedFrom": fr,
			"ItemsAdded":         nonNil(itemsAdded),
			"ItemsRemoved":       nonNil(itemsRemoved),
			"ItemsUpdated":       []string{},
			"CollectionFolders":  cf,
		},
	}
	for _, c := range s.ws.snapshotClients() {
		c.enqueue(msg)
	}
}
