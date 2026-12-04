package jellyfin

// PascalCase response DTOs matching Jellyfin 12.x (12.4.0) contract (FR-13).

type PublicSystemInfo struct {
	LocalAddress           string `json:"LocalAddress"`
	ServerName             string `json:"ServerName"`
	Version                string `json:"Version"`
	ProductName            string `json:"ProductName"`
	OperatingSystem        string `json:"OperatingSystem"`
	Id                     string `json:"Id"`
	StartupWizardCompleted bool   `json:"StartupWizardCompleted"`
}

type SystemInfo struct {
	PublicSystemInfo
	HasUpdateAvailable       bool   `json:"HasUpdateAvailable"`
	EncoderLocation          string `json:"EncoderLocation"`
	SystemArchitecture       string `json:"SystemArchitecture"`
	CanSelfRestart           bool   `json:"CanSelfRestart"`
	CanLaunchWebBrowser      bool   `json:"CanLaunchWebBrowser"`
	SupportsLibraryMonitor   bool   `json:"SupportsLibraryMonitor"`
	WebSocketPortNumber      int    `json:"WebSocketPortNumber"`
	CompletedInstallations   []any  `json:"CompletedInstallations"`
	HasPendingRestart        bool   `json:"HasPendingRestart"`
	IsShuttingDown           bool   `json:"IsShuttingDown"`
	OperatingSystemDisplayName string `json:"OperatingSystemDisplayName"`
}

type EndpointInfo struct {
	IsLocal     bool `json:"IsLocal"`
	IsInNetwork bool `json:"IsInNetwork"`
}

type UserPolicy struct {
	IsAdministrator                  bool  `json:"IsAdministrator"`
	IsHidden                         bool  `json:"IsHidden"`
	IsDisabled                       bool  `json:"IsDisabled"`
	EnableMediaPlayback              bool  `json:"EnableMediaPlayback"`
	EnableAudioPlaybackTranscoding   bool  `json:"EnableAudioPlaybackTranscoding"`
	EnableVideoPlaybackTranscoding   bool  `json:"EnableVideoPlaybackTranscoding"`
	EnablePlaybackRemuxing           bool  `json:"EnablePlaybackRemuxing"`
	EnableContentDownloading         bool  `json:"EnableContentDownloading"`
	EnableContentDeletion            bool  `json:"EnableContentDeletion"`
	EnableContentDeletionFromFolders []any `json:"EnableContentDeletionFromFolders"`
	EnableAllFolders                 bool  `json:"EnableAllFolders"`
	EnabledFolders                   []any `json:"EnabledFolders"`
	BlockedChannels                  []any `json:"BlockedChannels"`
	InvalidLoginAttemptCount         int   `json:"InvalidLoginAttemptCount"`
	LoginAttemptsBeforeLockout       int   `json:"LoginAttemptsBeforeLockout"`
	MaxActiveSessions                int   `json:"MaxActiveSessions"`
}

type UserDto struct {
	Name                      string     `json:"Name"`
	ServerId                  string     `json:"ServerId"`
	Id                        string     `json:"Id"`
	HasPassword               bool       `json:"HasPassword"`
	HasConfiguredPassword     bool       `json:"HasConfiguredPassword"`
	HasConfiguredEasyPassword bool       `json:"HasConfiguredEasyPassword"`
	EnableAutoLogin           bool       `json:"EnableAutoLogin"`
	LastLoginDate             string     `json:"LastLoginDate,omitempty"`
	LastActivityDate          string     `json:"LastActivityDate,omitempty"`
	Policy                    UserPolicy `json:"Policy"`
}

type AuthResult struct {
	User        UserDto    `json:"User"`
	SessionInfo SessionDto `json:"SessionInfo"`
	AccessToken string     `json:"AccessToken"`
	ServerId    string     `json:"ServerId"`
}

type SessionDto struct {
	PlayState             PlayerStateInfo `json:"PlayState"`
	AdditionalUsers       []any           `json:"AdditionalUsers"`
	Capabilities          map[string]any  `json:"Capabilities,omitempty"`
	RemoteEndPoint        string          `json:"RemoteEndPoint,omitempty"`
	Id                    string          `json:"Id"`
	UserId                string          `json:"UserId"`
	UserName              string          `json:"UserName"`
	Client                string          `json:"Client"`
	LastActivityDate      string          `json:"LastActivityDate"`
	LastPlaybackCheckIn   string          `json:"LastPlaybackCheckIn"`
	DeviceName            string          `json:"DeviceName"`
	DeviceId              string          `json:"DeviceId"`
	ApplicationVersion    string          `json:"ApplicationVersion"`
	IsActive              bool            `json:"IsActive"`
	SupportsMediaControl  bool            `json:"SupportsMediaControl"`
	SupportsRemoteControl bool            `json:"SupportsRemoteControl"`
	NowPlayingItem        *BaseItemDto    `json:"NowPlayingItem,omitempty"`
}

type PlayerStateInfo struct {
	PositionTicks       int64  `json:"PositionTicks,omitempty"`
	CanSeek             bool   `json:"CanSeek"`
	IsPaused            bool   `json:"IsPaused"`
	IsMuted             bool   `json:"IsMuted"`
	PlayMethod          string `json:"PlayMethod,omitempty"`
	MediaSourceId       string `json:"MediaSourceId,omitempty"`
	RepeatMode          string `json:"RepeatMode"`
	PlaybackOrder       string `json:"PlaybackOrder"`
}

type UserItemDataDto struct {
	PlaybackPositionTicks int64  `json:"PlaybackPositionTicks"`
	PlayCount             int    `json:"PlayCount"`
	IsFavorite            bool   `json:"IsFavorite"`
	Played                bool   `json:"Played"`
	Key                   string `json:"Key"`
	LastPlayedDate        string `json:"LastPlayedDate,omitempty"`
	PlayedPercentage      float64 `json:"PlayedPercentage,omitempty"`
}

type MediaStream struct {
	Codec                  string `json:"Codec"`
	Language               string `json:"Language,omitempty"`
	DisplayTitle           string `json:"DisplayTitle,omitempty"`
	Title                  string `json:"Title,omitempty"`
	Type                   string `json:"Type"` // Video, Audio, Subtitle
	Index                  int    `json:"Index"`
	IsExternal             bool   `json:"IsExternal"`
	IsDefault              bool   `json:"IsDefault"`
	IsForced               bool   `json:"IsForced"`
	DeliveryMethod         string `json:"DeliveryMethod,omitempty"`
	DeliveryUrl            string `json:"DeliveryUrl,omitempty"`
	Width                  int    `json:"Width,omitempty"`
	Height                 int    `json:"Height,omitempty"`
	BitRate                int64  `json:"BitRate,omitempty"`
	SupportsExternalStream bool   `json:"SupportsExternalStream"`
}

type MediaSourceInfo struct {
	Protocol             string        `json:"Protocol"` // File, Http
	Id                   string        `json:"Id"`
	Path                 string        `json:"Path"`
	Type                 string        `json:"Type"` // Default
	Container            string        `json:"Container"`
	Size                 int64         `json:"Size,omitempty"`
	Name                 string        `json:"Name"`
	IsRemote             bool          `json:"IsRemote"`
	RunTimeTicks         int64         `json:"RunTimeTicks,omitempty"`
	SupportsTranscoding  bool          `json:"SupportsTranscoding"`
	SupportsDirectStream bool          `json:"SupportsDirectStream"`
	SupportsDirectPlay   bool          `json:"SupportsDirectPlay"`
	IsInfiniteStream     bool          `json:"IsInfiniteStream"`
	RequiresOpening      bool          `json:"RequiresOpening"`
	RequiresClosing      bool          `json:"RequiresClosing"`
	MediaStreams            []MediaStream `json:"MediaStreams"`
	DefaultAudioStreamIndex int           `json:"DefaultAudioStreamIndex,omitempty"`
	DirectStreamUrl         string        `json:"DirectStreamUrl,omitempty"`
	TranscodingUrl          string        `json:"TranscodingUrl,omitempty"`
	TranscodingSubProtocol  string        `json:"TranscodingSubProtocol,omitempty"`
	TranscodingContainer    string        `json:"TranscodingContainer,omitempty"`
	Bitrate                 int64         `json:"Bitrate,omitempty"`
	ETag                    string        `json:"ETag,omitempty"`
}

type NameIdPair struct {
	Name string `json:"Name"`
	Id   string `json:"Id,omitempty"`
}

type PersonInfo struct {
	Name            string `json:"Name"`
	Id              string `json:"Id"`
	Role            string `json:"Role,omitempty"`
	Type            string `json:"Type"`
	PrimaryImageTag string `json:"PrimaryImageTag,omitempty"`
}

type BaseItemDto struct {
	Name                  string            `json:"Name"`
	OriginalTitle         string            `json:"OriginalTitle,omitempty"`
	SortName              string            `json:"SortName,omitempty"`
	ServerId              string            `json:"ServerId"`
	Id                    string            `json:"Id"`
	Etag                  string            `json:"Etag,omitempty"`
	DateCreated           string            `json:"DateCreated,omitempty"`
	CanDelete             bool              `json:"CanDelete"`
	CanDownload           bool              `json:"CanDownload"`
	HasSubtitles          bool              `json:"HasSubtitles,omitempty"`
	Container             string            `json:"Container,omitempty"`
	PremiereDate          string            `json:"PremiereDate,omitempty"`
	Overview              string            `json:"Overview,omitempty"`
	ProductionYear        int               `json:"ProductionYear,omitempty"`
	OfficialRating        string            `json:"OfficialRating,omitempty"`
	CommunityRating       float64           `json:"CommunityRating,omitempty"`
	RunTimeTicks          int64             `json:"RunTimeTicks,omitempty"`
	PlayAccess            string            `json:"PlayAccess"`
	IsFolder              bool              `json:"IsFolder"`
	Type                  string            `json:"Type"`
	CollectionType        string            `json:"CollectionType,omitempty"`
	ParentId              string            `json:"ParentId,omitempty"`
	SeriesId              string            `json:"SeriesId,omitempty"`
	SeriesName            string            `json:"SeriesName,omitempty"`
	SeasonId              string            `json:"SeasonId,omitempty"`
	SeasonName            string            `json:"SeasonName,omitempty"`
	IndexNumber           *int              `json:"IndexNumber,omitempty"`
	ParentIndexNumber     *int              `json:"ParentIndexNumber,omitempty"`
	UserData              *UserItemDataDto  `json:"UserData,omitempty"`
	MediaType             string            `json:"MediaType,omitempty"`
	LocationType          string            `json:"LocationType"`
	ImageTags             map[string]string `json:"ImageTags"`
	BackdropImageTags     []string          `json:"BackdropImageTags"`
	ProviderIds           map[string]string `json:"ProviderIds,omitempty"`
	Genres                []string          `json:"Genres,omitempty"`
	GenreItems            []NameIdPair      `json:"GenreItems,omitempty"`
	Studios               []NameIdPair      `json:"Studios,omitempty"`
	Tags                  []string          `json:"Tags,omitempty"`
	People                []PersonInfo      `json:"People,omitempty"`
	MediaSources          []MediaSourceInfo `json:"MediaSources,omitempty"`
	ChildCount            *int              `json:"ChildCount,omitempty"`
	RecursiveItemCount    *int              `json:"RecursiveItemCount,omitempty"`
	PrimaryImageAspectRatio *float64        `json:"PrimaryImageAspectRatio,omitempty"`
}

type QueryResult struct {
	Items            []BaseItemDto `json:"Items"`
	TotalRecordCount int           `json:"TotalRecordCount"`
	StartIndex       int           `json:"StartIndex"`
}

type PlaybackInfoResponse struct {
	MediaSources  []MediaSourceInfo `json:"MediaSources"`
	PlaySessionId string            `json:"PlaySessionId"`
	ErrorCode     string            `json:"ErrorCode,omitempty"`
}

type SearchHint struct {
	ItemId          string  `json:"ItemId"`
	Id              string  `json:"Id"`
	Name            string  `json:"Name"`
	MatchedTerm     string  `json:"MatchedTerm,omitempty"`
	ProductionYear  int     `json:"ProductionYear,omitempty"`
	Type            string  `json:"Type"`
	MediaType       string  `json:"MediaType,omitempty"`
	RunTimeTicks    int64   `json:"RunTimeTicks,omitempty"`
	PrimaryImageTag string  `json:"PrimaryImageTag,omitempty"`
	Series          string  `json:"Series,omitempty"`
	SeriesId        string  `json:"SeriesId,omitempty"`
	ChannelId       string  `json:"ChannelId,omitempty"`
}

type SearchHintResult struct {
	SearchHints      []SearchHint `json:"SearchHints"`
	TotalRecordCount int          `json:"TotalRecordCount"`
}
