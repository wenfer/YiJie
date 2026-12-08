package discover

import (
	"strconv"
	"strings"
)

type genreDef struct {
	Slug         string
	Name         string
	MovieTMDBIDs []int
	TVTMDBIDs    []int
	Aliases      []string
	InMovie      bool
	InTV         bool
	InAnime      bool
}

// canonicalGenres defines a unified genre taxonomy bridging TMDB Movie IDs, TMDB TV IDs, and Douban Chinese labels.
var canonicalGenres = []genreDef{
	{
		Slug: "action", Name: "动作",
		MovieTMDBIDs: []int{28}, TVTMDBIDs: []int{10759},
		Aliases: []string{"动作", "武侠", "action", "action & adventure", "动作冒险"},
		InMovie: true, InTV: true, InAnime: true,
	},
	{
		Slug: "adventure", Name: "冒险",
		MovieTMDBIDs: []int{12}, TVTMDBIDs: []int{10759},
		Aliases: []string{"冒险", "adventure"},
		InMovie: true, InTV: true, InAnime: true,
	},
	{
		Slug: "scifi", Name: "科幻",
		MovieTMDBIDs: []int{878}, TVTMDBIDs: []int{10765},
		Aliases: []string{"科幻", "sci-fi", "science fiction", "sci-fi & fantasy", "科幻奇幻"},
		InMovie: true, InTV: true, InAnime: true,
	},
	{
		Slug: "fantasy", Name: "奇幻",
		MovieTMDBIDs: []int{14}, TVTMDBIDs: []int{10765},
		Aliases: []string{"奇幻", "魔幻", "fantasy"},
		InMovie: true, InTV: true, InAnime: true,
	},
	{
		Slug: "drama", Name: "剧情",
		MovieTMDBIDs: []int{18}, TVTMDBIDs: []int{18},
		Aliases: []string{"剧情", "drama"},
		InMovie: true, InTV: true, InAnime: true,
	},
	{
		Slug: "comedy", Name: "喜剧",
		MovieTMDBIDs: []int{35}, TVTMDBIDs: []int{35},
		Aliases: []string{"喜剧", "搞笑", "comedy"},
		InMovie: true, InTV: true, InAnime: true,
	},
	{
		Slug: "thriller", Name: "惊悚",
		MovieTMDBIDs: []int{53}, TVTMDBIDs: []int{9648},
		Aliases: []string{"惊悚", "thriller"},
		InMovie: true, InTV: false, InAnime: true,
	},
	{
		Slug: "mystery", Name: "悬疑",
		MovieTMDBIDs: []int{9648}, TVTMDBIDs: []int{9648},
		Aliases: []string{"悬疑", "推理", "mystery"},
		InMovie: true, InTV: true, InAnime: true,
	},
	{
		Slug: "crime", Name: "犯罪",
		MovieTMDBIDs: []int{80}, TVTMDBIDs: []int{80},
		Aliases: []string{"犯罪", "crime"},
		InMovie: true, InTV: true, InAnime: false,
	},
	{
		Slug: "romance", Name: "爱情",
		MovieTMDBIDs: []int{10749}, TVTMDBIDs: []int{10749},
		Aliases: []string{"爱情", "恋爱", "romance"},
		InMovie: true, InTV: true, InAnime: true,
	},
	{
		Slug: "animation", Name: "动画",
		MovieTMDBIDs: []int{16}, TVTMDBIDs: []int{16},
		Aliases: []string{"动画", "动漫", "番剧", "animation", "anime"},
		InMovie: true, InTV: true, InAnime: false, // Intentionally excluded from anime tab
	},
	{
		Slug: "family", Name: "家庭",
		MovieTMDBIDs: []int{10751}, TVTMDBIDs: []int{10751},
		Aliases: []string{"家庭", "合家欢", "family"},
		InMovie: true, InTV: true, InAnime: true,
	},
	{
		Slug: "horror", Name: "恐怖",
		MovieTMDBIDs: []int{27}, TVTMDBIDs: []int{9648},
		Aliases: []string{"恐怖", "惊吓", "horror"},
		InMovie: true, InTV: false, InAnime: false,
	},
	{
		Slug: "war", Name: "战争",
		MovieTMDBIDs: []int{10752}, TVTMDBIDs: []int{10768},
		Aliases: []string{"战争", "war", "war & politics"},
		InMovie: true, InTV: true, InAnime: false,
	},
	{
		Slug: "history", Name: "历史",
		MovieTMDBIDs: []int{36}, TVTMDBIDs: []int{10768},
		Aliases: []string{"历史", "古装", "history"},
		InMovie: true, InTV: true, InAnime: false,
	},
	{
		Slug: "documentary", Name: "纪录片",
		MovieTMDBIDs: []int{99}, TVTMDBIDs: []int{99},
		Aliases: []string{"纪录片", "纪录", "documentary"},
		InMovie: true, InTV: true, InAnime: false,
	},
	{
		Slug: "music", Name: "音乐",
		MovieTMDBIDs: []int{10402}, TVTMDBIDs: []int{10402},
		Aliases: []string{"音乐", "歌舞", "music"},
		InMovie: true, InTV: false, InAnime: true,
	},
}

const tmdbAnimationGenreID = 16

var (
	genreBySlug    map[string]genreDef
	genreByAlias   map[string]string
	movieTMDBToSlug map[int]string
	tvTMDBToSlug    map[int]string
)

func init() {
	genreBySlug = make(map[string]genreDef, len(canonicalGenres))
	genreByAlias = make(map[string]string, len(canonicalGenres)*4)
	movieTMDBToSlug = make(map[int]string, len(canonicalGenres))
	tvTMDBToSlug = make(map[int]string, len(canonicalGenres))

	for _, g := range canonicalGenres {
		genreBySlug[g.Slug] = g
		genreByAlias[strings.ToLower(g.Slug)] = g.Slug
		genreByAlias[strings.ToLower(g.Name)] = g.Slug
		for _, a := range g.Aliases {
			genreByAlias[strings.ToLower(strings.TrimSpace(a))] = g.Slug
		}
		for _, id := range g.MovieTMDBIDs {
			if _, exists := movieTMDBToSlug[id]; !exists {
				movieTMDBToSlug[id] = g.Slug
			}
		}
		for _, id := range g.TVTMDBIDs {
			if _, exists := tvTMDBToSlug[id]; !exists {
				tvTMDBToSlug[id] = g.Slug
			}
		}
	}
}

// BuildGenreCatalog constructs the tab-aware genre options for /api/v1/discover/status.
func BuildGenreCatalog() GenreCatalog {
	cat := GenreCatalog{
		All:   make([]GenreOpt, 0, len(canonicalGenres)),
		Movie: make([]GenreOpt, 0, len(canonicalGenres)),
		TV:    make([]GenreOpt, 0, len(canonicalGenres)),
		Anime: make([]GenreOpt, 0, len(canonicalGenres)),
	}
	for _, g := range canonicalGenres {
		opt := GenreOpt{ID: g.Slug, Name: g.Name}
		cat.All = append(cat.All, opt)
		if g.InMovie {
			cat.Movie = append(cat.Movie, opt)
		}
		if g.InTV {
			cat.TV = append(cat.TV, opt)
		}
		if g.InAnime {
			cat.Anime = append(cat.Anime, opt)
		}
	}
	return cat
}

// NormalizeGenreSlug maps a canonical slug, Chinese/English genre name, or numeric TMDB genre ID to a canonical slug.
func NormalizeGenreSlug(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return ""
	}
	if slug, ok := genreByAlias[s]; ok {
		return slug
	}
	if id, err := strconv.Atoi(s); err == nil {
		if slug, ok := movieTMDBToSlug[id]; ok {
			return slug
		}
		if slug, ok := tvTMDBToSlug[id]; ok {
			return slug
		}
	}
	// Substring fallback for composite labels like "科幻 / 惊悚" or "Action & Adventure".
	for alias, slug := range genreByAlias {
		if len(alias) >= 2 && strings.Contains(s, alias) {
			return slug
		}
	}
	return ""
}

// GenreName returns the Chinese display label for a canonical genre slug.
func GenreName(slug string) string {
	if g, ok := genreBySlug[slug]; ok {
		return g.Name
	}
	return slug
}

// TMDBGenreIDToSlug converts a TMDB numeric genre ID to a canonical slug.
func TMDBGenreIDToSlug(mediaType string, id int) string {
	if mediaType == "tv" {
		if slug, ok := tvTMDBToSlug[id]; ok {
			return slug
		}
	}
	if slug, ok := movieTMDBToSlug[id]; ok {
		return slug
	}
	if slug, ok := tvTMDBToSlug[id]; ok {
		return slug
	}
	return ""
}

// TMDBGenreIDsToNames maps TMDB genre IDs to deduplicated Chinese names.
func TMDBGenreIDsToNames(mediaType string, ids []int) []string {
	seen := make(map[string]bool, len(ids))
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		slug := TMDBGenreIDToSlug(mediaType, id)
		if slug == "" || seen[slug] {
			continue
		}
		seen[slug] = true
		out = append(out, GenreName(slug))
	}
	return out
}

// TMDBGenreIDsToSlugs maps TMDB genre IDs to deduplicated canonical slugs.
func TMDBGenreIDsToSlugs(mediaType string, ids []int) []string {
	seen := make(map[string]bool, len(ids))
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		slug := TMDBGenreIDToSlug(mediaType, id)
		if slug == "" || seen[slug] {
			continue
		}
		seen[slug] = true
		out = append(out, slug)
	}
	return out
}

// SlugToTMDBGenreID returns the primary TMDB numeric genre ID for a canonical slug and mediaType ("movie" | "tv").
func SlugToTMDBGenreID(mediaType, slug string) int {
	g, ok := genreBySlug[NormalizeGenreSlug(slug)]
	if !ok {
		return 0
	}
	if mediaType == "tv" {
		if len(g.TVTMDBIDs) > 0 {
			return g.TVTMDBIDs[0]
		}
		if len(g.MovieTMDBIDs) > 0 {
			return g.MovieTMDBIDs[0]
		}
		return 0
	}
	if len(g.MovieTMDBIDs) > 0 {
		return g.MovieTMDBIDs[0]
	}
	if len(g.TVTMDBIDs) > 0 {
		return g.TVTMDBIDs[0]
	}
	return 0
}

// BuildTMDBWithGenres builds the TMDB `with_genres` query string combining anime constraint and optional genre filter.
func BuildTMDBWithGenres(targetMediaType, genreSlug string, animeOnly bool) string {
	parts := make([]string, 0, 2)
	if animeOnly {
		parts = append(parts, strconv.Itoa(tmdbAnimationGenreID))
	}
	norm := NormalizeGenreSlug(genreSlug)
	if norm != "" && (!animeOnly || norm != "animation") {
		if id := SlugToTMDBGenreID(targetMediaType, norm); id > 0 {
			idStr := strconv.Itoa(id)
			if len(parts) == 0 || parts[0] != idStr {
				parts = append(parts, idStr)
			}
		}
	}
	return strings.Join(parts, ",")
}

// HasGenreSlug reports whether a list of genre names or slugs contains the given canonical slug.
func HasGenreSlug(genres []string, wantSlug string) bool {
	want := NormalizeGenreSlug(wantSlug)
	if want == "" {
		return true
	}
	for _, g := range genres {
		if NormalizeGenreSlug(g) == want {
			return true
		}
	}
	return false
}

// HasTMDBAnimation checks if TMDB genre IDs include Animation (16).
func HasTMDBAnimation(ids []int) bool {
	for _, id := range ids {
		if id == tmdbAnimationGenreID {
			return true
		}
	}
	return false
}
