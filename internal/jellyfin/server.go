package jellyfin

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"time"

	"yijie/internal/auth"
	"yijie/internal/config"
	"yijie/internal/delivery"
	"yijie/internal/kernel"
	"yijie/internal/library"
	"yijie/internal/livetv"
	"yijie/internal/telemetry"
	"yijie/internal/thumbs"
	"yijie/internal/transcode"
)

// StrmDeliverer handles delivery for http_strm and virtual_strm media sources (D11).
type StrmDeliverer interface {
	DeliverVirtualStrm(ctx context.Context, w http.ResponseWriter, r *http.Request, itemID, sourceID, pluginID, fileID, clientName string) error
	DeliverHTTPStrm(ctx context.Context, w http.ResponseWriter, r *http.Request, itemID, targetURL string) error
}

// TranscodeManager handles V0.2 on-demand HLS transcoding sessions (D22/D24/D25).
type TranscodeManager interface {
	StartOrReuse(ctx context.Context, req transcode.SessionRequest) (transcode.SessionInfo, error)
	GetSession(id string) (transcode.SessionInfo, bool)
	ResolveSegmentPath(transcodeID, filename string) (string, error)
	StopByPlaySessionOrDevice(playSessionID, deviceID string) int
	StopByPlaySessionOrDeviceForUser(userID string, isAdmin bool, playSessionID, deviceID string) int
	StopByItemID(itemID string) int
}

// ItemDeleter handles deleting media items and optionally their files and folders.
type ItemDeleter interface {
	DeleteItem(ctx context.Context, itemID string, opts library.DeleteOptions) (*library.DeleteResult, error)
}

// ThumbnailProvider exposes V0.2 preview/chapter thumbnails (FR-53).
type ThumbnailProvider interface {
	ListThumbnails(ctx context.Context, itemID, kind string) ([]thumbs.ThumbnailRecord, error)
	GetThumbnailPath(ctx context.Context, itemID, kind string, index int) (string, error)
}

type contextKey string

const sessionContextKey contextKey = "jf_session"

type cachedCount struct {
	total     int
	expiresAt time.Time
}

// Server implements the Jellyfin 12.x (12.4.0) compatible HTTP layer (FR-13 ~ FR-25).
type Server struct {
	db         *sql.DB
	cfg        *config.Manager
	auth       *auth.Service
	events     *telemetry.EventStore
	logger     *slog.Logger
	strm            StrmDeliverer
	delivery        *delivery.Engine
	defaultDelOnce  sync.Once
	defaultDel      *delivery.Engine
	workGraph       *kernel.WorkGraph
	transcode TranscodeManager
	thumbs    ThumbnailProvider
	deleter   ItemDeleter
	livetv    *livetv.Service
	imgSem    chan struct{} // bounded image resize concurrency (FR-18)
	playMu     sync.Mutex    // orders concurrent progress updates
	countMu    sync.Mutex
	countCache map[string]cachedCount
	bw         *bandwidthTracker
	ws         *wsHub
	qc         *quickConnectStore
	routes     []routeEntry
}

type routeEntry struct {
	method   string // "" means any
	segments []string
	prefix   bool
	authReq  bool
	handler  func(http.ResponseWriter, *http.Request, map[string]string)
}

func NewServer(db *sql.DB, cfg *config.Manager, authSvc *auth.Service, events *telemetry.EventStore, logger *slog.Logger) *Server {
	s := &Server{
		db:         db,
		cfg:        cfg,
		auth:       authSvc,
		events:     events,
		logger:     logger,
		imgSem:     make(chan struct{}, 8),
		countCache: make(map[string]cachedCount),
		bw:         newBandwidthTracker(),
		ws:         newWSHub(),
		qc:         newQuickConnectStore(),
	}
	s.registerRoutes()
	return s
}

func (s *Server) SetStrmDeliverer(d StrmDeliverer) {
	s.strm = d
}

// SetDeliveryEngine injects the Unified Delivery Engine for local, virtual, remote, and live streams.
func (s *Server) SetDeliveryEngine(eng *delivery.Engine) {
	s.delivery = eng
}

// deliveryEngine returns the injected Unified Delivery Engine or lazily initializes a default
// local/remote/live engine backed by s.db and cfg.AllowedLANHosts so all delivery paths
// share a single SSRF guard and trace pipeline.
func (s *Server) deliveryEngine() *delivery.Engine {
	if s.delivery != nil {
		return s.delivery
	}
	s.defaultDelOnce.Do(func() {
		s.defaultDel = delivery.NewEngine(delivery.Options{
			DB: s.db,
			GuardOpts: delivery.GuardOptions{
				AllowedLANHosts: func() []string {
					if s.cfg != nil {
						return s.cfg.Get().AllowedLANHosts
					}
					return nil
				},
			},
		})
	})
	return s.defaultDel
}

// SetWorkGraph injects the canonical WorkGraph so progress and favorite mutations mirror to user_work_state.
func (s *Server) SetWorkGraph(wg *kernel.WorkGraph) {
	s.workGraph = wg
}

func (s *Server) SetTranscodeManager(t TranscodeManager) {
	s.transcode = t
}

func (s *Server) SetThumbnailService(th ThumbnailProvider) {
	s.thumbs = th
}

// SetLibraryService injects the library service for item/folder deletion.
func (s *Server) SetLibraryService(d ItemDeleter) {
	s.deleter = d
}

// SetLiveTVService injects the Live TV service for IPTV channel discovery and playback.
func (s *Server) SetLiveTVService(svc *livetv.Service) {
	s.livetv = svc
}

func (s *Server) itemDeleter() ItemDeleter {
	if s.deleter != nil {
		return s.deleter
	}
	return library.NewService(s.db, s.cfg, s.events)
}

func (s *Server) registerRoutes() {
	add := func(method, pattern string, authReq bool, h func(http.ResponseWriter, *http.Request, map[string]string)) {
		segs := splitCleanPath(pattern)
		s.routes = append(s.routes, routeEntry{
			method:   strings.ToUpper(method),
			segments: segs,
			authReq:  authReq,
			handler:  h,
		})
	}

	// P0: System & Discovery
	add("GET", "/System/Info/Public", false, s.handleSystemInfoPublic)
	add("GET", "/System/Ping", false, s.handleSystemPing)
	add("POST", "/System/Ping", false, s.handleSystemPing)
	add("GET", "/System/Info", true, s.handleSystemInfo)
	add("GET", "/System/Endpoint", true, s.handleSystemEndpoint)

	// P1: Branding & QuickConnect
	add("GET", "/Branding/Configuration", false, s.handleBrandingConfig)
	add("GET", "/Branding/Css", false, s.handleBrandingCSS)
	add("GET", "/Branding/Css.css", false, s.handleBrandingCSS)
	add("GET", "/QuickConnect/Enabled", false, s.handleQuickConnectEnabled)
	add("GET", "/QuickConnect/Initiate", false, s.handleQuickConnectInitiate)
	add("POST", "/QuickConnect/Initiate", false, s.handleQuickConnectInitiate)
	add("GET", "/QuickConnect/Connect", false, s.handleQuickConnectConnect)
	add("POST", "/QuickConnect/Authorize", true, s.handleQuickConnectAuthorize)
	add("POST", "/Users/AuthenticateWithQuickConnect", false, s.handleAuthenticateWithQuickConnect)

	// P0: Auth & Users
	add("POST", "/Users/AuthenticateByName", false, s.handleAuthenticateByName)
	add("GET", "/Users/Public", false, s.handleUsersPublic)
	add("GET", "/Users/Me", true, s.handleUsersMe)
	add("GET", "/Users/{userId}", true, s.handleUsersByID)

	// P0/P1/P2: Views, Items, Persons, Shows, Search
	add("GET", "/UserViews", true, s.handleUserViews)
	add("GET", "/Users/{userId}/Views", true, s.handleUserViews)
	add("GET", "/Items", true, s.handleItems)
	add("DELETE", "/Items", true, s.handleDeleteItems)
	add("GET", "/Users/{userId}/Items", true, s.handleItems)
	add("GET", "/Items/Root", true, s.handleItemsRoot)
	add("GET", "/Users/{userId}/Items/Root", true, s.handleItemsRoot)
	add("GET", "/Items/Filters", true, s.handleItemsFilters)
	add("GET", "/Items/Filters2", true, s.handleItemsFilters2)
	add("GET", "/UserItems/Resume", true, s.handleResumeItems)
	add("GET", "/Users/{userId}/Items/Resume", true, s.handleResumeItems)
	add("GET", "/Items/Latest", true, s.handleLatestItems)
	add("GET", "/Users/{userId}/Items/Latest", true, s.handleLatestItems)
	add("GET", "/Shows/NextUp", true, s.handleNextUp)
	add("GET", "/Shows/{seriesId}/Seasons", true, s.handleShowSeasons)
	add("GET", "/Shows/{seriesId}/Episodes", true, s.handleShowEpisodes)
	add("GET", "/Items/{itemId}", true, s.handleItemDetail)
	add("DELETE", "/Items/{itemId}", true, s.handleDeleteItem)
	add("GET", "/Users/{userId}/Items/{itemId}", true, s.handleItemDetail)
	add("DELETE", "/Users/{userId}/Items/{itemId}", true, s.handleDeleteItem)
	add("GET", "/Items/{itemId}/Similar", true, s.handleSimilarItems)
	add("GET", "/Persons", true, s.handlePersons)
	add("GET", "/Search/Hints", true, s.handleSearchHints)

	// Live TV / IPTV
	add("GET", "/LiveTv/Info", true, s.handleLiveTvInfo)
	add("GET", "/LiveTv/Channels", true, s.handleLiveTvChannels)
	add("GET", "/LiveTv/Channels/{channelId}", true, s.handleLiveTvChannelByID)
	add("GET", "/LiveTv/Programs", true, s.handleLiveTvProgramsEmpty)
	add("POST", "/LiveTv/Programs", true, s.handleLiveTvProgramsEmpty)
	add("GET", "/LiveTv/Programs/Recommended", true, s.handleLiveTvProgramsEmpty)

	// P0: Images
	add("GET", "/Items/{itemId}/Images/{imageType}", false, s.handleItemImage)
	add("GET", "/Items/{itemId}/Images/{imageType}/{imageIndex}", false, s.handleItemImage)
	add("HEAD", "/Items/{itemId}/Images/{imageType}", false, s.handleItemImage)
	add("HEAD", "/Items/{itemId}/Images/{imageType}/{imageIndex}", false, s.handleItemImage)
	add("GET", "/Items/{itemId}/Thumbnails", true, s.handleItemThumbnails)
	add("GET", "/Items/{itemId}/Thumbnails/{index}", true, s.handleItemThumbnailImage)

	// P0/P1: PlaybackInfo, Stream, HLS Transcode, Subtitles, Download
	add("GET", "/Items/{itemId}/PlaybackInfo", true, s.handlePlaybackInfo)
	add("POST", "/Items/{itemId}/PlaybackInfo", true, s.handlePlaybackInfo)
	add("GET", "/Videos/SpeedTest", true, s.handleSpeedTest)
	add("GET", "/Videos/{itemId}/main.m3u8", true, s.handleHLSPlaylist)
	add("GET", "/Videos/{itemId}/live.m3u8", true, s.handleHLSPlaylist)
	add("GET", "/Videos/{itemId}/master.m3u8", true, s.handleHLSMasterPlaylist)
	add("GET", "/Videos/{itemId}/hls/{transcodeId}/{file}", true, s.handleHLSSegment)
	add("GET", "/Videos/{itemId}/stream", true, s.handleVideoStream)
	add("HEAD", "/Videos/{itemId}/stream", true, s.handleVideoStream)
	add("GET", "/Videos/{itemId}/{streamFile}", true, s.handleVideoStreamWithExt)
	add("HEAD", "/Videos/{itemId}/{streamFile}", true, s.handleVideoStreamWithExt)
	add("GET", "/Videos/{itemId}/{mediaSourceId}/Subtitles/{index}/{streamFile}", true, s.handleSubtitleStream)
	add("GET", "/Items/{itemId}/Download", true, s.handleDownload)

	// P0/P1/P2: Sessions, Progress, Played, Favorite, Capabilities, ActiveEncodings
	add("POST", "/Sessions/Capabilities", true, s.handleNoContent)
	add("POST", "/Sessions/Capabilities/Full", true, s.handleNoContent)
	add("GET", "/Sessions", true, s.handleSessionsList)
	add("POST", "/Sessions/Playing", true, s.handleSessionPlaying)
	add("POST", "/Sessions/Playing/Progress", true, s.handleSessionProgress)
	add("POST", "/Sessions/Playing/Stopped", true, s.handleSessionStopped)
	add("POST", "/Sessions/Playing/Ping", true, s.handleSessionPing)
	add("POST", "/Sessions/Logout", true, s.handleSessionsLogout)
	add("DELETE", "/Videos/ActiveEncodings", true, s.handleDeleteActiveEncodings)

	// D35: Jellyfin read-only status push WebSocket (/socket, /emby/socket, /embywebsocket)
	add("", "/socket", true, s.handleWebSocket)
	add("", "/embywebsocket", true, s.handleWebSocket)

	// Legacy PlayingItems (P2)
	add("POST", "/Users/{userId}/PlayingItems/{itemId}", true, s.handleLegacyPlayingStart)
	add("POST", "/Users/{userId}/PlayingItems/{itemId}/Progress", true, s.handleLegacyPlayingProgress)
	add("DELETE", "/Users/{userId}/PlayingItems/{itemId}", true, s.handleLegacyPlayingStop)

	// Played & Favorite (P0 & P1)
	add("POST", "/UserPlayedItems/{itemId}", true, s.handleMarkPlayed)
	add("DELETE", "/UserPlayedItems/{itemId}", true, s.handleUnmarkPlayed)
	add("POST", "/Users/{userId}/PlayedItems/{itemId}", true, s.handleMarkPlayed)
	add("DELETE", "/Users/{userId}/PlayedItems/{itemId}", true, s.handleUnmarkPlayed)

	add("POST", "/UserFavoriteItems/{itemId}", true, s.handleMarkFavorite)
	add("DELETE", "/UserFavoriteItems/{itemId}", true, s.handleUnmarkFavorite)
	add("POST", "/Users/{userId}/FavoriteItems/{itemId}", true, s.handleMarkFavorite)
	add("DELETE", "/Users/{userId}/FavoriteItems/{itemId}", true, s.handleUnmarkFavorite)
}

// ServeHTTP performs case-insensitive routing, /emby/* alias stripping, and token auth (FR-13/FR-25).
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	if len(path) >= 5 && strings.EqualFold(path[:5], "/emby") {
		if len(path) == 5 {
			path = "/"
		} else if path[5] == '/' {
			path = path[5:]
		}
	}

	segs := splitCleanPath(path)
	var matched *routeEntry
	var params map[string]string
	methodMatch := false

	for i := range s.routes {
		rt := &s.routes[i]
		p, ok := matchSegments(rt.segments, segs)
		if !ok {
			continue
		}
		if rt.method == "" || rt.method == strings.ToUpper(r.Method) {
			matched = rt
			params = p
			methodMatch = true
			break
		}
		matched = rt
	}

	if matched == nil {
		// EX-19: log unknown path with query redacted, return 404.
		if s.logger != nil {
			s.logger.Debug("unknown jellyfin route", "method", r.Method, "path", telemetry.RedactURLsInText(r.URL.Path))
		}
		http.NotFound(w, r)
		return
	}
	if !methodMatch {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	if matched.authReq {
		tok := auth.ExtractJellyfinToken(r)
		ip := auth.ExtractRemoteIP(r, s.cfg.Get().TrustedProxies)
		sess, err := s.auth.ValidateToken(r.Context(), tok, ip)
		if err != nil {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		// Prevent horizontal privilege escalation if {userId} in path differs from caller unless admin (FR-43/SEC-04).
		if uid := params["userId"]; uid != "" && !strings.EqualFold(uid, sess.User.ID) && !sess.User.IsAdmin() {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		ctx := context.WithValue(r.Context(), sessionContextKey, sess)
		r = r.WithContext(ctx)
	}

	matched.handler(w, r, params)
}

func sessionFromReq(r *http.Request) *auth.AuthSession {
	v, _ := r.Context().Value(sessionContextKey).(*auth.AuthSession)
	return v
}

func splitCleanPath(p string) []string {
	p = strings.Trim(p, "/")
	if p == "" {
		return nil
	}
	return strings.Split(p, "/")
}

func matchSegments(pattern, actual []string) (map[string]string, bool) {
	if len(pattern) != len(actual) {
		return nil, false
	}
	params := make(map[string]string)
	for i := range pattern {
		pat := pattern[i]
		act := actual[i]
		if strings.HasPrefix(pat, "{") && strings.HasSuffix(pat, "}") {
			key := pat[1 : len(pat)-1]
			params[key] = act
			continue
		}
		if !strings.EqualFold(pat, act) {
			return nil, false
		}
	}
	return params, true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) handleSystemInfoPublic(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	c := s.cfg.Get()
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	localAddr := ""
	if r.Host != "" {
		localAddr = scheme + "://" + r.Host
	}
	writeJSON(w, http.StatusOK, PublicSystemInfo{
		LocalAddress:           localAddr,
		ServerName:             c.ServerName,
		Version:                config.JellyfinVer,
		ProductName:            config.AppName,
		OperatingSystem:        "Linux",
		Id:                     c.ServerID,
		StartupWizardCompleted: c.SetupCompleted,
	})
}

func (s *Server) handleSystemInfo(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	c := s.cfg.Get()
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	localAddr := ""
	if r.Host != "" {
		localAddr = scheme + "://" + r.Host
	}
	writeJSON(w, http.StatusOK, SystemInfo{
		PublicSystemInfo: PublicSystemInfo{
			LocalAddress:           localAddr,
			ServerName:             c.ServerName,
			Version:                config.JellyfinVer,
			ProductName:            config.AppName,
			OperatingSystem:        "Linux",
			Id:                     c.ServerID,
			StartupWizardCompleted: c.SetupCompleted,
		},
		SystemArchitecture:         runtime.GOARCH,
		SupportsLibraryMonitor:     true,
		WebSocketPortNumber:        config.DefaultPort,
		CompletedInstallations:     []any{},
		OperatingSystemDisplayName: "Linux",
		EncoderLocation:            "System",
	})
}

func (s *Server) handleSystemPing(w http.ResponseWriter, _ *http.Request, _ map[string]string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`"` + config.AppName + `"`))
}

func (s *Server) handleSystemEndpoint(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	ip := auth.ExtractRemoteIP(r, s.cfg.Get().TrustedProxies)
	isLocal := ip == "127.0.0.1" || ip == "::1" || ip == "localhost"
	writeJSON(w, http.StatusOK, EndpointInfo{
		IsLocal:     isLocal,
		IsInNetwork: true,
	})
}

func (s *Server) handleBrandingConfig(w http.ResponseWriter, _ *http.Request, _ map[string]string) {
	writeJSON(w, http.StatusOK, map[string]any{
		"LoginDisclaimer":     "",
		"CustomCss":           "",
		"SplashscreenEnabled": false,
	})
}

func (s *Server) handleBrandingCSS(w http.ResponseWriter, _ *http.Request, _ map[string]string) {
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	w.WriteHeader(http.StatusOK)
}

func (s *Server) handleQuickConnectEnabled(w http.ResponseWriter, _ *http.Request, _ map[string]string) {
	writeJSON(w, http.StatusOK, s.cfg.Get().EnableQuickConnect)
}

type authByNameReq struct {
	Username string `json:"Username"`
	Pw       string `json:"Pw"`
}

func (s *Server) handleAuthenticateByName(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	var req authByNameReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	c := s.cfg.Get()
	clientInfo := auth.ExtractClientInfo(r, c.TrustedProxies)
	sess, rawToken, err := s.auth.Authenticate(r.Context(), req.Username, req.Pw, "jellyfin", clientInfo)
	if err != nil {
		if s.events != nil {
			s.events.RecordEvent(r.Context(), "client_login", map[string]any{
				"client_name": clientInfo.ClientName,
				"device_name": clientInfo.DeviceName,
				"success":     false,
				"reason":      err.Error(),
			})
		}
		if errors.Is(err, auth.ErrAccountLocked) || errors.Is(err, auth.ErrAccountDisabled) || errors.Is(err, auth.ErrAccountExpired) || errors.Is(err, auth.ErrSessionLimitExceeded) || errors.Is(err, auth.ErrInvalidCredentials) {
			// FR-15: wrong password returns 401 empty body.
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
		return
	}

	if s.events != nil {
		s.events.RecordEvent(r.Context(), "client_login", map[string]any{
			"user_id":     sess.User.ID,
			"client_name": clientInfo.ClientName,
			"device_name": clientInfo.DeviceName,
			"version":     clientInfo.ClientVersion,
			"success":     true,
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

func (s *Server) handleUsersPublic(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	// FR-15: minimal disclosure, never return credentials/private fields.
	users, err := s.auth.ListUsers(r.Context())
	if err != nil {
		writeJSON(w, http.StatusOK, []UserDto{})
		return
	}
	c := s.cfg.Get()
	now := time.Now().UTC()
	out := make([]UserDto, 0, len(users))
	for _, u := range users {
		if u.Disabled || u.IsExpired(now) {
			continue
		}
		out = append(out, s.toUserDTO(u, c.ServerID, ""))
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleUsersMe(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	sess := sessionFromReq(r)
	writeJSON(w, http.StatusOK, s.toUserDTO(sess.User, s.cfg.Get().ServerID, ""))
}

func (s *Server) handleUsersByID(w http.ResponseWriter, r *http.Request, params map[string]string) {
	sess := sessionFromReq(r)
	uid := params["userId"]
	if !strings.EqualFold(uid, sess.User.ID) && !sess.User.IsAdmin() {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if strings.EqualFold(uid, sess.User.ID) {
		writeJSON(w, http.StatusOK, s.toUserDTO(sess.User, s.cfg.Get().ServerID, ""))
		return
	}
	users, err := s.auth.ListUsers(r.Context())
	if err == nil {
		for _, u := range users {
			if strings.EqualFold(u.ID, uid) {
				writeJSON(w, http.StatusOK, s.toUserDTO(u, s.cfg.Get().ServerID, ""))
				return
			}
		}
	}
	http.NotFound(w, r)
}

func (s *Server) toUserDTO(u auth.User, serverID, lastLogin string) UserDto {
	c := s.cfg.Get()
	enableAllFolders := u.IsAdmin() || u.AllowAllLibraries
	enabledFolders := make([]any, 0, len(u.AllowedLibraryIDs))
	if !enableAllFolders {
		for _, id := range u.AllowedLibraryIDs {
			enabledFolders = append(enabledFolders, id)
		}
	}
	allowTranscode := c.EnableTranscoding && u.AllowsTranscode()
	return UserDto{
		Name:                  u.Username,
		ServerId:              serverID,
		Id:                    u.ID,
		HasPassword:           true,
		HasConfiguredPassword: true,
		LastLoginDate:         lastLogin,
		LastActivityDate:      lastLogin,
		Policy: UserPolicy{
			IsAdministrator:                  u.IsAdmin(),
			IsDisabled:                       u.Disabled,
			EnableMediaPlayback:              u.AllowsPlay(),
			EnableAudioPlaybackTranscoding:   allowTranscode,
			EnableVideoPlaybackTranscoding:   allowTranscode,
			EnablePlaybackRemuxing:           allowTranscode,
			EnableContentDownloading:         u.AllowsDownload(),
			EnableContentDeletion:            u.AllowsDelete(),
			EnableContentDeletionFromFolders: []any{},
			EnableAllFolders:                 enableAllFolders,
			EnabledFolders:                   enabledFolders,
			BlockedChannels:                  []any{},
			LoginAttemptsBeforeLockout:       c.LoginMaxFailures,
			MaxActiveSessions:                u.MaxActiveSessions,
		},
	}
}

func (s *Server) handleNoContent(w http.ResponseWriter, _ *http.Request, _ map[string]string) {
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleSessionsLogout(w http.ResponseWriter, r *http.Request, _ map[string]string) {
	tok := auth.ExtractJellyfinToken(r)
	_ = s.auth.RevokeRawToken(r.Context(), tok)
	w.WriteHeader(http.StatusNoContent)
}
