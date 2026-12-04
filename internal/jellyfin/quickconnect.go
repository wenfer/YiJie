package jellyfin

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"strings"
	"sync"
	"time"

	"yijie/internal/auth"
	"yijie/internal/crypto"
)

const quickConnectTTL = 10 * time.Minute

// QuickConnectResult matches the Jellyfin 12.x QuickConnect payload.
type QuickConnectResult struct {
	Authenticated bool   `json:"Authenticated"`
	Secret        string `json:"Secret"`
	Code          string `json:"Code"`
	DeviceId      string `json:"DeviceId,omitempty"`
	DeviceName    string `json:"DeviceName,omitempty"`
	AppName       string `json:"AppName,omitempty"`
	AppVersion    string `json:"AppVersion,omitempty"`
	DateAdded     string `json:"DateAdded"`
}

type quickConnectEntry struct {
	result    QuickConnectResult
	userID    string
	expiresAt time.Time
}

type quickConnectStore struct {
	mu       sync.Mutex
	bySecret map[string]*quickConnectEntry
	byCode   map[string]string
}

func newQuickConnectStore() *quickConnectStore {
	return &quickConnectStore{
		bySecret: make(map[string]*quickConnectEntry),
		byCode:   make(map[string]string),
	}
}

func (st *quickConnectStore) pruneLocked(now time.Time) {
	for sec, ent := range st.bySecret {
		if now.After(ent.expiresAt) {
			delete(st.byCode, ent.result.Code)
			delete(st.bySecret, sec)
		}
	}
}

func randomSixDigitCode() string {
	n, err := rand.Int(rand.Reader, big.NewInt(1000000))
	if err != nil {
		return fmt.Sprintf("%06d", time.Now().UnixNano()%1000000)
	}
	return fmt.Sprintf("%06d", n.Int64())
}

func (st *quickConnectStore) initiate(client auth.ClientInfo) (QuickConnectResult, error) {
	secret, err := crypto.RandomToken(16)
	if err != nil {
		return QuickConnectResult{}, err
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	now := time.Now().UTC()
	st.pruneLocked(now)

	code := randomSixDigitCode()
	for i := 0; i < 8; i++ {
		if _, exists := st.byCode[code]; !exists {
			break
		}
		code = randomSixDigitCode()
	}

	res := QuickConnectResult{
		Authenticated: false,
		Secret:        secret,
		Code:          code,
		DeviceId:      client.DeviceID,
		DeviceName:    client.DeviceName,
		AppName:       client.ClientName,
		AppVersion:    client.ClientVersion,
		DateAdded:     now.Format(time.RFC3339Nano),
	}
	st.bySecret[secret] = &quickConnectEntry{
		result:    res,
		expiresAt: now.Add(quickConnectTTL),
	}
	st.byCode[code] = secret
	return res, nil
}

func (st *quickConnectStore) get(secret string) (QuickConnectResult, bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.pruneLocked(time.Now().UTC())
	ent, ok := st.bySecret[strings.TrimSpace(secret)]
	if !ok {
		return QuickConnectResult{}, false
	}
	return ent.result, true
}

func (st *quickConnectStore) authorize(code, userID string) error {
	code = strings.TrimSpace(code)
	if code == "" || strings.TrimSpace(userID) == "" {
		return errors.New("授权码与用户不能为空")
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.pruneLocked(time.Now().UTC())
	sec, ok := st.byCode[code]
	if !ok {
		return errors.New("QuickConnect 授权码不存在或已过期")
	}
	ent, ok := st.bySecret[sec]
	if !ok {
		delete(st.byCode, code)
		return errors.New("QuickConnect 会话不存在或已过期")
	}
	ent.result.Authenticated = true
	ent.userID = userID
	return nil
}

func (st *quickConnectStore) consumeAuthorized(secret string) (string, bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.pruneLocked(time.Now().UTC())
	sec := strings.TrimSpace(secret)
	ent, ok := st.bySecret[sec]
	if !ok || !ent.result.Authenticated || ent.userID == "" {
		return "", false
	}
	uid := ent.userID
	delete(st.byCode, ent.result.Code)
	delete(st.bySecret, sec)
	return uid, true
}

// AuthorizeQuickConnect authorizes a pending QuickConnect 6-digit code for userID (used by Admin UI).
func (s *Server) AuthorizeQuickConnect(code, userID string) error {
	if !s.cfg.Get().EnableQuickConnect {
		return errors.New("QuickConnect 未启用")
	}
	if s.qc == nil {
		return errors.New("QuickConnect 服务未就绪")
	}
	return s.qc.authorize(code, userID)
}

func (s *Server) handleQuickConnectInitiate(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	c := s.cfg.Get()
	if !c.EnableQuickConnect {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	clientInfo := auth.ExtractClientInfo(r, c.TrustedProxies)
	res, err := s.qc.initiate(clientInfo)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleQuickConnectConnect(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	if !s.cfg.Get().EnableQuickConnect {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	secret := r.URL.Query().Get("secret")
	if secret == "" {
		secret = r.URL.Query().Get("Secret")
	}
	res, ok := s.qc.get(secret)
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleQuickConnectAuthorize(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	if !s.cfg.Get().EnableQuickConnect {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	sess := sessionFromReq(r)
	code := strings.TrimSpace(r.URL.Query().Get("code"))
	targetUserID := strings.TrimSpace(r.URL.Query().Get("userId"))
	if code == "" {
		var req struct {
			Code   string `json:"Code"`
			UserID string `json:"UserId"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		code = strings.TrimSpace(req.Code)
		if targetUserID == "" {
			targetUserID = strings.TrimSpace(req.UserID)
		}
	}
	if targetUserID == "" || sess.User.Role != auth.RoleAdmin {
		targetUserID = sess.User.ID
	}
	if err := s.qc.authorize(code, targetUserID); err != nil {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	writeJSON(w, http.StatusOK, true)
}

func (s *Server) handleAuthenticateWithQuickConnect(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	c := s.cfg.Get()
	if !c.EnableQuickConnect {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	var req struct {
		Secret string `json:"Secret"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.Secret) == "" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	userID, ok := s.qc.consumeAuthorized(req.Secret)
	if !ok {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	clientInfo := auth.ExtractClientInfo(r, c.TrustedProxies)
	sess, rawToken, err := s.auth.IssueSessionForUser(r.Context(), userID, "jellyfin", clientInfo)
	if err != nil {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if s.events != nil {
		s.events.RecordEvent(r.Context(), "client_login", map[string]any{
			"user_id":       sess.User.ID,
			"client_name":   clientInfo.ClientName,
			"device_name":   clientInfo.DeviceName,
			"version":       clientInfo.ClientVersion,
			"quick_connect": true,
			"success":       true,
		})
	}

	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	userDTO := s.toUserDTO(sess.User, c.ServerID, nowStr)
	writeJSON(w, http.StatusOK, AuthResult{
		User:        userDTO,
		AccessToken: rawToken,
		ServerId:    c.ServerID,
		SessionInfo: SessionDto{
			PlayState:           PlayerStateInfo{CanSeek: true, RepeatMode: "RepeatNone", PlaybackOrder: "Default"},
			AdditionalUsers:     []any{},
			RemoteEndPoint:      clientInfo.RemoteIP,
			Id:                  sess.TokenID,
			UserId:              sess.User.ID,
			UserName:            sess.User.Username,
			Client:              clientInfo.ClientName,
			LastActivityDate:    nowStr,
			LastPlaybackCheckIn: nowStr,
			DeviceName:          clientInfo.DeviceName,
			DeviceId:            clientInfo.DeviceID,
			ApplicationVersion:  clientInfo.ClientVersion,
			IsActive:            true,
		},
	})
}
