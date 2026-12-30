export type DiscoverMode = 'tmdb_primary' | 'douban_only' | 'unconfigured'

export type DiscoverMediaTab = 'all' | 'movie' | 'tv' | 'anime'

export const DISCOVER_MEDIA_TABS: ReadonlyArray<{ value: DiscoverMediaTab; label: string }> = [
  { value: 'all', label: '全部' },
  { value: 'movie', label: '电影' },
  { value: 'tv', label: '剧集' },
  { value: 'anime', label: '动画' }
]

export type DiscoverItemMediaType = 'movie' | 'tv'

export type DiscoverProvider = 'tmdb' | 'douban' | (string & {})

export type DiscoverSort = 'recommended' | 'rating' | 'newest' | 'trending'

export interface GenreOption {
  id: string
  name: string
}

export interface DiscoverStatusResponse {
  mode: DiscoverMode
  tmdb_enabled: boolean
  tmdb_configured: boolean
  douban_enabled: boolean
  genres: {
    all: GenreOption[]
    movie: GenreOption[]
    tv: GenreOption[]
    anime: GenreOption[]
  }
}

export interface DiscoverCard {
  canonical_key: string
  provider: DiscoverProvider
  media_type: DiscoverItemMediaType
  tmdb_id?: string
  douban_id?: string
  imdb_id?: string
  bangumi_id?: string
  title: string
  original_title?: string
  year?: number
  release_date?: string
  overview?: string
  genres?: string[]
  rating?: number
  rating_source?: DiscoverProvider
  poster_url?: string
  backdrop_url?: string
  reason?: string
  favorited?: boolean
  in_library?: boolean
  local_item_id?: string
  local_library_id?: string
  watched?: boolean
}

export interface DiscoverViewMoreParams {
  media_type?: DiscoverMediaTab
  genre?: string
  sort?: DiscoverSort
}

export interface DiscoverSection {
  id: string
  kind: string
  title: string
  refreshable: boolean
  media_type: DiscoverMediaTab
  genre?: string
  batch: number
  view_more_params?: DiscoverViewMoreParams
  items: DiscoverCard[]
}

export interface DiscoverHomeResponse {
  meta: {
    mode: DiscoverMode
    degraded_reason?: string
    personalized?: boolean
    has_history?: boolean
  }
  sections: DiscoverSection[]
}

export interface DiscoverSectionRefreshResponse {
  id: string
  batch: number
  items: DiscoverCard[]
  has_more: boolean
}

export interface DiscoverSearchResponse {
  mode: DiscoverMode
  page: number
  page_size: number
  total_pages: number
  total_results: number
  items: DiscoverCard[]
}

export interface PersonCredit {
  name: string
  character?: string
  role?: string
  avatar_url?: string
}

export interface DiscoverDetailRatings {
  tmdb?: number
  tmdb_votes?: number
  douban?: number
  douban_votes?: number
}

export interface DiscoverLocalMatch {
  in_library: boolean
  item_id?: string
  library_id?: string
  library_name?: string
  watched?: boolean
  is_favorite?: boolean
  position_ticks?: number
  runtime_ticks?: number
}

export interface DiscoverExternalUrls {
  tmdb?: string
  douban?: string
  imdb?: string
}

export interface DiscoverDetail {
  canonical_key: string
  provider: DiscoverProvider
  media_type: DiscoverItemMediaType
  tmdb_id?: string
  douban_id?: string
  imdb_id?: string
  title: string
  original_title?: string
  year?: number
  release_date?: string
  runtime_minutes?: number
  seasons_count?: number
  episodes_count?: number
  official_rating?: string
  overview?: string
  genres?: Array<GenreOption | string>
  poster_url?: string
  backdrop_url?: string
  reason?: string
  favorited?: boolean
  ratings?: DiscoverDetailRatings
  directors?: PersonCredit[]
  cast?: PersonCredit[]
  local_match?: DiscoverLocalMatch
  external_urls?: DiscoverExternalUrls
  similar?: DiscoverCard[]
}

export interface DiscoverBrowseState {
  mediaType: DiscoverMediaTab
  search: string
  searchApplied: string
  genre: string
  yearKey: string
  sort: DiscoverSort
  hideInLibrary: boolean
  forceResultView: boolean
  resultTitle: string
  page: number
  scrollY: number
}

export interface DiscoverFavoritesResponse {
  page: number
  page_size: number
  total_pages: number
  total_results: number
  items: DiscoverCard[]
}

export interface FavoritesBrowseState {
  mediaType: DiscoverMediaTab
  search: string
  searchApplied: string
  includeInLibrary: boolean
  page: number
  scrollY: number
}

export interface FavoritePayload {
  canonical_key: string
  provider: DiscoverProvider
  media_type: DiscoverItemMediaType
  tmdb_id?: string
  douban_id?: string
  imdb_id?: string
  bangumi_id?: string
  title: string
  original_title?: string
  year?: number
  release_date?: string
  overview?: string
  genres?: string[]
  rating?: number
  rating_source?: DiscoverProvider
  poster_url?: string
  backdrop_url?: string
}

export function cardToFavoritePayload(card: DiscoverCard): FavoritePayload {
  return {
    canonical_key: card.canonical_key,
    provider: card.provider,
    media_type: card.media_type,
    tmdb_id: card.tmdb_id,
    douban_id: card.douban_id,
    imdb_id: card.imdb_id,
    bangumi_id: card.bangumi_id,
    title: card.title,
    original_title: card.original_title,
    year: card.year,
    release_date: card.release_date,
    overview: card.overview,
    genres: card.genres,
    rating: card.rating,
    rating_source: card.rating_source,
    poster_url: card.poster_url,
    backdrop_url: card.backdrop_url
  }
}

export function detailToFavoritePayload(detail: DiscoverDetail, genres: GenreOption[]): DiscoverCard {
  const tmdbR = Number(detail.ratings?.tmdb || 0)
  const doubanR = Number(detail.ratings?.douban || 0)
  const rating = tmdbR > 0 ? tmdbR : doubanR > 0 ? doubanR : 0
  const ratingSource: DiscoverProvider = tmdbR > 0 ? 'tmdb' : doubanR > 0 ? 'douban' : detail.provider
  return {
    canonical_key: detail.canonical_key,
    provider: detail.provider,
    media_type: detail.media_type,
    tmdb_id: detail.tmdb_id,
    douban_id: detail.douban_id,
    title: detail.title,
    original_title: detail.original_title,
    year: detail.year,
    release_date: detail.release_date,
    overview: detail.overview,
    genres: genres.map((g) => g.name),
    rating,
    rating_source: ratingSource,
    poster_url: detail.poster_url,
    backdrop_url: detail.backdrop_url,
    favorited: detail.favorited,
    in_library: detail.local_match?.in_library
  }
}

export interface DiscoverDetailTarget {
  provider: DiscoverProvider
  mediaType: DiscoverItemMediaType
  id: string
  reason?: string
  fallbackCard?: DiscoverCard
}

export function resolveCardDetailTarget(card: DiscoverCard): DiscoverDetailTarget | null {
  const rawProvider = (card.provider || '').trim()
  const provider: DiscoverProvider = rawProvider || 'tmdb'
  const mediaType: DiscoverItemMediaType = card.media_type === 'tv' ? 'tv' : 'movie'

  let id = ''
  if (provider === 'douban') {
    id = card.douban_id || ''
  } else if (provider === 'tmdb') {
    id = card.tmdb_id || ''
  } else if (provider.startsWith('plugin:')) {
    id = card.tmdb_id || card.douban_id || card.bangumi_id || card.imdb_id || ''
  }

  if (!id && card.canonical_key) {
    const parts = card.canonical_key.split(':')
    if (parts.length >= 3 && parts[parts.length - 1]) {
      id = parts[0] === 'plugin' ? parts.slice(3).join(':') || parts[parts.length - 1] : parts[2]
    }
  }
  if (!id) {
    id = card.tmdb_id || card.douban_id || card.bangumi_id || card.imdb_id || card.canonical_key || ''
  }
  if (!id) return null
  return {
    provider,
    mediaType,
    id,
    reason: card.reason,
    fallbackCard: card
  }
}
