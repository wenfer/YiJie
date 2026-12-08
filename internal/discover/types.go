package discover

// GenreOpt represents one canonical filterable genre option returned by /discover/status and /discover/detail.
type GenreOpt struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// GenreCatalog groups filterable genres by top-level media tab.
type GenreCatalog struct {
	All   []GenreOpt `json:"all"`
	Movie []GenreOpt `json:"movie"`
	TV    []GenreOpt `json:"tv"`
	Anime []GenreOpt `json:"anime"`
}

// StatusResponse is returned by GET /api/v1/discover/status.
type StatusResponse struct {
	Mode           string       `json:"mode"` // "tmdb_primary" | "douban_only" | "unconfigured"
	TMDBEnabled    bool         `json:"tmdb_enabled"`
	TMDBConfigured bool         `json:"tmdb_configured"`
	DoubanEnabled  bool         `json:"douban_enabled"`
	Genres         GenreCatalog `json:"genres"`
}

// DiscoverCard is the unified poster card payload across home sections, search results, and similar lists.
type DiscoverCard struct {
	CanonicalKey   string   `json:"canonical_key"`
	Provider       string   `json:"provider"`   // "tmdb" | "douban" | "plugin:<id>"
	MediaType      string   `json:"media_type"` // "movie" | "tv"
	TMDBID         string   `json:"tmdb_id,omitempty"`
	IMDBID         string   `json:"imdb_id,omitempty"`
	DoubanID       string   `json:"douban_id,omitempty"`
	BangumiID      string   `json:"bangumi_id,omitempty"`
	Title          string   `json:"title"`
	OriginalTitle  string   `json:"original_title,omitempty"`
	Year           int      `json:"year,omitempty"`
	ReleaseDate    string   `json:"release_date,omitempty"`
	Overview       string   `json:"overview,omitempty"`
	Genres         []string `json:"genres"`
	Rating         float64  `json:"rating,omitempty"`
	RatingSource   string   `json:"rating_source,omitempty"` // "tmdb" | "douban"
	PosterURL      string   `json:"poster_url"`
	BackdropURL    string   `json:"backdrop_url,omitempty"`
	Reason         string   `json:"reason,omitempty"`
	Favorited      bool     `json:"favorited"`
	InLibrary      bool     `json:"in_library"`
	LocalItemID    string   `json:"local_item_id,omitempty"`
	LocalLibraryID string   `json:"local_library_id,omitempty"`
	Watched        bool     `json:"watched"`
}

// ViewMoreParams tells the frontend which search/filter state to open when clicking "查看更多".
type ViewMoreParams struct {
	MediaType string `json:"media_type,omitempty"`
	Genre     string `json:"genre,omitempty"`
	Sort      string `json:"sort,omitempty"`
}

// DiscoverSection is one horizontal rail on the Discover home screen.
type DiscoverSection struct {
	ID             string          `json:"id"`
	Kind           string          `json:"kind"` // "for_you" | "genre" | "trending" | "top_rated"
	Title          string          `json:"title"`
	Refreshable    bool            `json:"refreshable"`
	MediaType      string          `json:"media_type"` // "all" | "movie" | "tv" | "anime"
	Genre          string          `json:"genre,omitempty"`
	Batch          int             `json:"batch"`
	ViewMoreParams *ViewMoreParams `json:"view_more_params,omitempty"`
	Items          []DiscoverCard  `json:"items"`
}

// HomeMeta conveys mode and personalization state to the frontend.
type HomeMeta struct {
	Mode           string `json:"mode"` // "tmdb_primary" | "douban_only" | "unconfigured"
	DegradedReason string `json:"degraded_reason,omitempty"`
	Personalized   bool   `json:"personalized"`
	HasHistory     bool   `json:"has_history"`
}

// HomeResponse is returned by GET /api/v1/discover/home.
type HomeResponse struct {
	Meta     HomeMeta          `json:"meta"`
	Sections []DiscoverSection `json:"sections"`
}

// RefreshSectionRequest is the POST body for /api/v1/discover/sections/{sectionId}/refresh.
type RefreshSectionRequest struct {
	MediaType     string   `json:"media_type"`
	Batch         int      `json:"batch"`
	ExcludeKeys   []string `json:"exclude_keys,omitempty"`
	HideInLibrary bool     `json:"hide_in_library"`
}

// RefreshSectionResponse is returned by POST /api/v1/discover/sections/{sectionId}/refresh.
type RefreshSectionResponse struct {
	ID      string         `json:"id"`
	Batch   int            `json:"batch"`
	Items   []DiscoverCard `json:"items"`
	HasMore bool           `json:"has_more"`
}

// SearchQuery holds parsed parameters for GET /api/v1/discover/search.
type SearchQuery struct {
	Q             string
	MediaType     string // "all" | "movie" | "tv" | "anime"
	Genre         string // canonical genre slug
	YearFrom      int
	YearTo        int
	Sort          string // "recommended" | "rating" | "newest" | "trending"
	HideInLibrary bool
	Page          int
	PageSize      int
}

// SearchResponse is returned by GET /api/v1/discover/search.
type SearchResponse struct {
	Mode         string         `json:"mode"`
	Page         int            `json:"page"`
	PageSize     int            `json:"page_size"`
	TotalPages   int            `json:"total_pages"`
	TotalResults int            `json:"total_results"`
	Items        []DiscoverCard `json:"items"`
}

// PersonCredit represents a director or cast member in DiscoverDetail.
type PersonCredit struct {
	Name      string `json:"name"`
	Character string `json:"character,omitempty"`
	Role      string `json:"role,omitempty"`
	AvatarURL string `json:"avatar_url,omitempty"`
}

// DetailRatings holds dual-provider ratings.
type DetailRatings struct {
	TMDB        float64 `json:"tmdb,omitempty"`
	TMDBVotes   int     `json:"tmdb_votes,omitempty"`
	Douban      float64 `json:"douban,omitempty"`
	DoubanVotes int     `json:"douban_votes,omitempty"`
}

// LocalMatchInfo describes real-time local library & playback status for the current user.
type LocalMatchInfo struct {
	InLibrary     bool   `json:"in_library"`
	ItemID        string `json:"item_id,omitempty"`
	LibraryID     string `json:"library_id,omitempty"`
	LibraryName   string `json:"library_name,omitempty"`
	Watched       bool   `json:"watched"`
	IsFavorite    bool   `json:"is_favorite"`
	PositionTicks int64  `json:"position_ticks,omitempty"`
	RuntimeTicks  int64  `json:"runtime_ticks,omitempty"`
}

// ExternalURLs holds outbound links to TMDB/Douban/IMDB.
type ExternalURLs struct {
	TMDB   string `json:"tmdb,omitempty"`
	Douban string `json:"douban,omitempty"`
	IMDB   string `json:"imdb,omitempty"`
}

// DiscoverDetail is returned by GET /api/v1/discover/detail/{provider}/{mediaType}/{id}.
type DiscoverDetail struct {
	CanonicalKey   string         `json:"canonical_key"`
	Provider       string         `json:"provider"`
	MediaType      string         `json:"media_type"`
	TMDBID         string         `json:"tmdb_id,omitempty"`
	DoubanID       string         `json:"douban_id,omitempty"`
	IMDBID         string         `json:"imdb_id,omitempty"`
	Title          string         `json:"title"`
	OriginalTitle  string         `json:"original_title,omitempty"`
	Year           int            `json:"year,omitempty"`
	ReleaseDate    string         `json:"release_date,omitempty"`
	RuntimeMinutes int            `json:"runtime_minutes,omitempty"`
	SeasonsCount   int            `json:"seasons_count,omitempty"`
	EpisodesCount  int            `json:"episodes_count,omitempty"`
	OfficialRating string         `json:"official_rating,omitempty"`
	Overview       string         `json:"overview,omitempty"`
	Genres         []GenreOpt     `json:"genres"`
	PosterURL      string         `json:"poster_url"`
	BackdropURL    string         `json:"backdrop_url,omitempty"`
	Reason         string         `json:"reason,omitempty"`
	Favorited      bool           `json:"favorited"`
	Ratings        DetailRatings  `json:"ratings"`
	Directors      []PersonCredit `json:"directors"`
	Cast           []PersonCredit `json:"cast"`
	LocalMatch     LocalMatchInfo `json:"local_match"`
	ExternalURLs   ExternalURLs   `json:"external_urls"`
	Similar        []DiscoverCard `json:"similar"`
}

// FeedbackRequest is the POST body for /api/v1/discover/feedback.
type FeedbackRequest struct {
	CanonicalKey string   `json:"canonical_key"`
	MediaType    string   `json:"media_type"` // "movie" | "tv"
	TMDBID       string   `json:"tmdb_id,omitempty"`
	DoubanID     string   `json:"douban_id,omitempty"`
	Action       string   `json:"action"` // "not_interested" | "interested"
	Title        string   `json:"title,omitempty"`
	Genres       []string `json:"genres,omitempty"`
}

// FavoriteRequest is the POST body for /api/v1/discover/favorites.
type FavoriteRequest struct {
	CanonicalKey  string   `json:"canonical_key"`
	Provider      string   `json:"provider"`   // "tmdb" | "douban"
	MediaType     string   `json:"media_type"` // "movie" | "tv"
	TMDBID        string   `json:"tmdb_id,omitempty"`
	DoubanID      string   `json:"douban_id,omitempty"`
	Title         string   `json:"title"`
	OriginalTitle string   `json:"original_title,omitempty"`
	Year          int      `json:"year,omitempty"`
	ReleaseDate   string   `json:"release_date,omitempty"`
	Overview      string   `json:"overview,omitempty"`
	Genres        []string `json:"genres,omitempty"`
	Rating        float64  `json:"rating,omitempty"`
	RatingSource  string   `json:"rating_source,omitempty"`
	PosterURL     string   `json:"poster_url,omitempty"`
	BackdropURL   string   `json:"backdrop_url,omitempty"`
}

// FavoritesQuery holds parameters for GET /api/v1/discover/favorites.
type FavoritesQuery struct {
	MediaType        string // "all" | "movie" | "tv" | "anime"
	Q                string
	IncludeInLibrary bool
	Page             int
	PageSize         int
}

// FavoritesResponse is returned by GET /api/v1/discover/favorites.
type FavoritesResponse struct {
	Page         int            `json:"page"`
	PageSize     int            `json:"page_size"`
	TotalPages   int            `json:"total_pages"`
	TotalResults int            `json:"total_results"`
	Items        []DiscoverCard `json:"items"`
}

// UserScope captures the authenticated user and their library authorization boundaries.
type UserScope struct {
	UserID            string
	AllowAllLibraries bool
	AllowedLibraryIDs []string
}

// CanAccessLibrary checks whether the user is allowed to see items from libID.
func (u UserScope) CanAccessLibrary(libID string) bool {
	if u.AllowAllLibraries {
		return true
	}
	for _, id := range u.AllowedLibraryIDs {
		if id == libID {
			return true
		}
	}
	return false
}
