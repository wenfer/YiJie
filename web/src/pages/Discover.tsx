import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import {
  api,
  createIntent,
  deleteIntent,
  isAbortError,
  listIntents,
  type AutonomyMode,
  type CreateIntentPayload,
  type WorkIntent
} from '../lib/api'
import { intentStateLabel, intentStateTagClass } from '../lib/labels'
import { useToast } from '../hooks/useToast'
import { hasUserPerm, type AdminUserInfo, type NavKey } from '../layout/nav'
import {
  cardToFavoritePayload,
  resolveCardDetailTarget,
  type DiscoverBrowseState,
  type DiscoverCard as DiscoverCardData,
  type DiscoverDetailTarget,
  type DiscoverHomeResponse,
  type DiscoverMediaTab,
  type DiscoverMode,
  type DiscoverSearchResponse,
  type DiscoverSection,
  type DiscoverSectionRefreshResponse,
  type DiscoverSort,
  type DiscoverStatusResponse,
  type GenreOption
} from '../lib/discoverTypes'
import SegmentedControl from '../components/SegmentedControl'
import Pagination from '../components/Pagination'
import EmptyState from '../components/EmptyState'
import { Skeleton } from '../components/Skeleton'
import { IconDiscover, IconPlayTriangle } from '../components/icons'
import DiscoverCard from '../components/discover/DiscoverCard'
import DiscoverSectionRail from '../components/discover/DiscoverSectionRail'
import DiscoverDetailModal from '../components/discover/DiscoverDetailModal'

interface DiscoverProps {
  currentUser: AdminUserInfo | null
  onNavigate: (key: NavKey) => void
  onOpenLocalItem: (itemId: string) => void
  onPlayItem?: (itemId: string) => void
  initialState?: Partial<DiscoverBrowseState>
  onStateChange?: (state: DiscoverBrowseState) => void
}

const PAGE_SIZE = 20

const MEDIA_TABS: ReadonlyArray<{ value: DiscoverMediaTab; label: string }> = [
  { value: 'all', label: '全部' },
  { value: 'movie', label: '电影' },
  { value: 'tv', label: '剧集' },
  { value: 'anime', label: '动画' }
]

const SORT_OPTIONS: ReadonlyArray<{ value: DiscoverSort; label: string }> = [
  { value: 'recommended', label: '综合推荐' },
  { value: 'rating', label: '高分优先' },
  { value: 'newest', label: '最新上映' },
  { value: 'trending', label: '热门趋势' }
]

interface YearPreset {
  key: string
  label: string
  from?: number
  to?: number
}

const YEAR_PRESETS: ReadonlyArray<YearPreset> = [
  { key: '', label: '全部年份' },
  { key: '2026', label: '2026', from: 2026, to: 2026 },
  { key: '2025', label: '2025', from: 2025, to: 2025 },
  { key: '2024', label: '2024', from: 2024, to: 2024 },
  { key: '2023', label: '2023', from: 2023, to: 2023 },
  { key: '2020-2022', label: '2020–2022', from: 2020, to: 2022 },
  { key: '2010-2019', label: '2010–2019', from: 2010, to: 2019 },
  { key: '2000-2009', label: '2000–2009', from: 2000, to: 2009 },
  { key: 'before-2000', label: '更早', to: 1999 }
]

function PosterSkeletonItem() {
  return (
    <div className="discover-skeleton-card" aria-hidden="true">
      <div className="skeleton discover-skeleton-poster" />
      <div className="discover-skeleton-meta">
        <Skeleton style={{ width: '82%', marginBottom: 6 }} />
        <Skeleton style={{ width: '56%', marginBottom: 0 }} />
      </div>
    </div>
  )
}

function HomeSkeleton() {
  return (
    <div role="status" aria-label="加载中">
      {[0, 1].map((idx) => (
        <div key={idx} className="card discover-section">
          <div className="card-header">
            <Skeleton variant="title" style={{ width: 120, marginBottom: 0 }} />
          </div>
          <div className="discover-rail">
            {Array.from({ length: 7 }, (_, i) => (
              <PosterSkeletonItem key={i} />
            ))}
          </div>
        </div>
      ))}
    </div>
  )
}

function ResultGridSkeleton() {
  return (
    <div className="poster-wall-grid" role="status" aria-label="加载中">
      {Array.from({ length: 12 }, (_, i) => (
        <PosterSkeletonItem key={i} />
      ))}
    </div>
  )
}

export default function Discover({
  currentUser,
  onNavigate,
  onOpenLocalItem,
  onPlayItem,
  initialState,
  onStateChange
}: DiscoverProps) {
  const [mediaType, setMediaType] = useState<DiscoverMediaTab>(initialState?.mediaType || 'all')
  const [search, setSearch] = useState(initialState?.search || '')
  const [searchApplied, setSearchApplied] = useState(initialState?.searchApplied || '')
  const [genre, setGenre] = useState(initialState?.genre || '')
  const [yearKey, setYearKey] = useState(initialState?.yearKey || '')
  const [sort, setSort] = useState<DiscoverSort>(initialState?.sort || 'recommended')
  const [hideInLibrary, setHideInLibrary] = useState(Boolean(initialState?.hideInLibrary))
  const [forceResultView, setForceResultView] = useState(Boolean(initialState?.forceResultView))
  const [resultTitle, setResultTitle] = useState(initialState?.resultTitle || '')
  const [page, setPage] = useState(initialState?.page || 1)

  const [status, setStatus] = useState<DiscoverStatusResponse | null>(null)
  const [statusLoading, setStatusLoading] = useState(true)
  const [statusErr, setStatusErr] = useState('')
  const [degradedBannerDismissed, setDegradedBannerDismissed] = useState(false)

  const [homeMode, setHomeMode] = useState<DiscoverMode | null>(null)
  const [sections, setSections] = useState<DiscoverSection[]>([])
  const [homeLoading, setHomeLoading] = useState(true)
  const [homeErr, setHomeErr] = useState('')
  const [refreshingSections, setRefreshingSections] = useState<Record<string, boolean>>({})
  const [sectionErrors, setSectionErrors] = useState<Record<string, string>>({})

  const [searchMode, setSearchMode] = useState<DiscoverMode | null>(null)
  const [searchItems, setSearchItems] = useState<DiscoverCardData[]>([])
  const [totalResults, setTotalResults] = useState(0)
  const [totalPages, setTotalPages] = useState(1)
  const [searchLoading, setSearchLoading] = useState(false)
  const [searchErr, setSearchErr] = useState('')

  const [detailTarget, setDetailTarget] = useState<DiscoverDetailTarget | null>(null)
  const [intents, setIntents] = useState<WorkIntent[]>([])
  const [intentKeyMap, setIntentKeyMap] = useState<Record<string, string>>({})
  const [autonomyMode, setAutonomyMode] = useState<AutonomyMode>('auto')

  const statusAbortRef = useRef<AbortController | null>(null)
  const intentsAbortRef = useRef<AbortController | null>(null)
  const homeAbortRef = useRef<AbortController | null>(null)
  const searchAbortRef = useRef<AbortController | null>(null)
  const sectionRefreshAbortsRef = useRef<Map<string, AbortController>>(new Map())
  const seenKeysBySectionRef = useRef<Map<string, Set<string>>>(new Map())
  const isComposingRef = useRef(false)
  const restoredScrollRef = useRef(false)
  const scrollYRef = useRef(initialState?.scrollY || 0)

  const toast = useToast()
  const canAccessLibraries = hasUserPerm(currentUser, 'admin.libraries')

  const isResultView = Boolean(
    searchApplied || genre || yearKey || sort !== 'recommended' || forceResultView
  )

  const effectiveMode: DiscoverMode =
    status?.mode || (isResultView ? searchMode : homeMode) || 'tmdb_primary'

  const genreOptions: GenreOption[] = useMemo(() => {
    const map = status?.genres
    if (!map) return []
    const list = map[mediaType]
    return Array.isArray(list) ? list : []
  }, [status, mediaType])

  const emitBrowseState = useCallback(
    (scrollYVal: number) => {
      onStateChange?.({
        mediaType,
        search,
        searchApplied,
        genre,
        yearKey,
        sort,
        hideInLibrary,
        forceResultView,
        resultTitle,
        page,
        scrollY: scrollYVal
      })
    },
    [
      mediaType,
      search,
      searchApplied,
      genre,
      yearKey,
      sort,
      hideInLibrary,
      forceResultView,
      resultTitle,
      page,
      onStateChange
    ]
  )

  useEffect(() => {
    emitBrowseState(scrollYRef.current)
  }, [emitBrowseState])

  useEffect(() => {
    const onScroll = () => {
      scrollYRef.current = window.scrollY
    }
    window.addEventListener('scroll', onScroll, { passive: true })
    return () => {
      window.removeEventListener('scroll', onScroll)
      emitBrowseState(window.scrollY)
    }
  }, [emitBrowseState])

  const loadStatus = useCallback(async () => {
    statusAbortRef.current?.abort()
    const controller = new AbortController()
    statusAbortRef.current = controller
    setStatusLoading(true)
    setStatusErr('')
    try {
      const res = await api<DiscoverStatusResponse>('/api/v1/discover/status', {
        signal: controller.signal
      })
      if (controller.signal.aborted) return
      setStatus(res)
    } catch (e: any) {
      if (isAbortError(e)) return
      setStatusErr(e?.message || '网络连接失败')
    } finally {
      if (statusAbortRef.current === controller) {
        setStatusLoading(false)
      }
    }
  }, [])

  const loadIntents = useCallback(async () => {
    intentsAbortRef.current?.abort()
    const controller = new AbortController()
    intentsAbortRef.current = controller
    try {
      const items = await listIntents(controller.signal)
      if (controller.signal.aborted) return
      setIntents(items)
    } catch {
      // ignore if intent API is temporarily unavailable
    }
  }, [])

  useEffect(() => {
    loadStatus()
    loadIntents()
    return () => {
      statusAbortRef.current?.abort()
      intentsAbortRef.current?.abort()
      homeAbortRef.current?.abort()
      searchAbortRef.current?.abort()
      sectionRefreshAbortsRef.current.forEach((c) => c.abort())
      sectionRefreshAbortsRef.current.clear()
    }
  }, [loadStatus, loadIntents])

  const loadHome = useCallback(async () => {
    homeAbortRef.current?.abort()
    const controller = new AbortController()
    homeAbortRef.current = controller
    setHomeLoading(true)
    setHomeErr('')
    try {
      const params = new URLSearchParams({
        media_type: mediaType,
        hide_in_library: hideInLibrary ? '1' : '0'
      })
      const res = await api<DiscoverHomeResponse>(`/api/v1/discover/home?${params.toString()}`, {
        signal: controller.signal
      })
      if (controller.signal.aborted) return
      const nextSections = Array.isArray(res?.sections) ? res.sections : []
      setHomeMode(res?.meta?.mode || null)
      setSections(nextSections)
      setSectionErrors({})
      const seenMap = new Map<string, Set<string>>()
      for (const sec of nextSections) {
        seenMap.set(
          sec.id,
          new Set((sec.items || []).map((it) => it.canonical_key).filter(Boolean))
        )
      }
      seenKeysBySectionRef.current = seenMap
    } catch (e: any) {
      if (isAbortError(e)) return
      setHomeErr(e?.message || '网络连接失败')
    } finally {
      if (homeAbortRef.current === controller) {
        setHomeLoading(false)
      }
    }
  }, [mediaType, hideInLibrary])

  const loadSearch = useCallback(async () => {
    searchAbortRef.current?.abort()
    const controller = new AbortController()
    searchAbortRef.current = controller
    setSearchLoading(true)
    setSearchErr('')
    try {
      const params = new URLSearchParams({
        media_type: mediaType,
        sort,
        hide_in_library: hideInLibrary ? '1' : '0',
        page: String(page),
        page_size: String(PAGE_SIZE)
      })
      if (searchApplied) params.set('q', searchApplied)
      if (genre) params.set('genre', genre)
      const preset = YEAR_PRESETS.find((p) => p.key === yearKey)
      if (preset?.from) params.set('year_from', String(preset.from))
      if (preset?.to) params.set('year_to', String(preset.to))

      const res = await api<DiscoverSearchResponse>(
        `/api/v1/discover/search?${params.toString()}`,
        { signal: controller.signal }
      )
      if (controller.signal.aborted) return
      setSearchMode(res?.mode || null)
      setSearchItems(Array.isArray(res?.items) ? res.items : [])
      setTotalResults(Number(res?.total_results || 0))
      setTotalPages(Math.max(1, Number(res?.total_pages || 1)))
    } catch (e: any) {
      if (isAbortError(e)) return
      setSearchErr(e?.message || '网络连接失败')
    } finally {
      if (searchAbortRef.current === controller) {
        setSearchLoading(false)
      }
    }
  }, [mediaType, searchApplied, genre, yearKey, sort, hideInLibrary, page])

  useEffect(() => {
    if (status?.mode === 'unconfigured') return
    if (isResultView) {
      loadSearch()
    } else {
      loadHome()
    }
  }, [status?.mode, isResultView, loadHome, loadSearch])

  // Restore saved scroll position once content finishes loading after returning from MediaDetail
  useEffect(() => {
    if (restoredScrollRef.current) return
    const targetY = initialState?.scrollY || 0
    if (targetY <= 0) {
      restoredScrollRef.current = true
      return
    }
    const ready = isResultView ? !searchLoading : !homeLoading
    if (ready) {
      restoredScrollRef.current = true
      window.requestAnimationFrame(() => {
        window.scrollTo({ top: targetY })
      })
    }
  }, [initialState?.scrollY, isResultView, homeLoading, searchLoading])

  // Debounced search (400ms), skips IME composition
  useEffect(() => {
    const trimmed = search.trim()
    if (trimmed === searchApplied) return
    if (isComposingRef.current) return
    const timer = window.setTimeout(() => {
      if (isComposingRef.current) return
      setSearchApplied(trimmed)
      setPage(1)
      if (trimmed) {
        setResultTitle('')
      }
    }, 400)
    return () => window.clearTimeout(timer)
  }, [search, searchApplied])

  const handleTabChange = (nextTab: DiscoverMediaTab) => {
    setMediaType(nextTab)
    setPage(1)
    setResultTitle('')
    if (genre && status?.genres) {
      const nextGenres = status.genres[nextTab] || []
      if (!nextGenres.some((g) => g.id === genre)) {
        setGenre('')
      }
    }
  }

  const handleResetFilters = () => {
    setSearch('')
    setSearchApplied('')
    setGenre('')
    setYearKey('')
    setSort('recommended')
    setHideInLibrary(false)
    setForceResultView(false)
    setResultTitle('')
    setPage(1)
  }

  const handleBackToHome = () => {
    setSearch('')
    setSearchApplied('')
    setGenre('')
    setYearKey('')
    setSort('recommended')
    setForceResultView(false)
    setResultTitle('')
    setPage(1)
  }

  const handleRefreshSection = async (section: DiscoverSection) => {
    sectionRefreshAbortsRef.current.get(section.id)?.abort()
    const controller = new AbortController()
    sectionRefreshAbortsRef.current.set(section.id, controller)

    setRefreshingSections((prev) => ({ ...prev, [section.id]: true }))
    setSectionErrors((prev) => {
      if (!prev[section.id]) return prev
      const next = { ...prev }
      delete next[section.id]
      return next
    })

    const seenSet = seenKeysBySectionRef.current.get(section.id) || new Set<string>()
    for (const it of section.items) {
      if (it.canonical_key) seenSet.add(it.canonical_key)
    }
    const excludeKeys = Array.from(seenSet).slice(-120)

    try {
      const res = await api<DiscoverSectionRefreshResponse>(
        `/api/v1/discover/sections/${encodeURIComponent(section.id)}/refresh`,
        {
          method: 'POST',
          body: JSON.stringify({
            media_type: section.media_type || mediaType,
            batch: (section.batch || 0) + 1,
            exclude_keys: excludeKeys,
            hide_in_library: hideInLibrary
          }),
          signal: controller.signal
        }
      )
      if (controller.signal.aborted) return
      const nextItems = Array.isArray(res?.items) ? res.items : []
      for (const it of nextItems) {
        if (it.canonical_key) seenSet.add(it.canonical_key)
      }
      seenKeysBySectionRef.current.set(section.id, seenSet)
      setSections((prev) =>
        prev.map((sec) =>
          sec.id === section.id
            ? { ...sec, batch: res?.batch ?? sec.batch + 1, items: nextItems }
            : sec
        )
      )
    } catch (e: any) {
      if (isAbortError(e)) return
      setSectionErrors((prev) => ({
        ...prev,
        [section.id]: e?.message || '加载失败'
      }))
    } finally {
      if (sectionRefreshAbortsRef.current.get(section.id) === controller) {
        sectionRefreshAbortsRef.current.delete(section.id)
        setRefreshingSections((prev) => ({ ...prev, [section.id]: false }))
      }
    }
  }

  const handleViewMore = (section: DiscoverSection) => {
    const params = section.view_more_params || {}
    if (params.media_type) setMediaType(params.media_type)
    setSearch('')
    setSearchApplied('')
    setGenre(params.genre || '')
    setYearKey('')
    setSort(params.sort || 'recommended')
    setForceResultView(true)
    setResultTitle(section.title)
    setPage(1)
    window.scrollTo({ top: 0 })
  }

  const handleOpenCard = (card: DiscoverCardData) => {
    const next = resolveCardDetailTarget(card)
    if (next) {
      setDetailTarget(next)
    }
  }

  const handleDismissCard = async (card: DiscoverCardData) => {
    const key = card.canonical_key
    if (!key) return

    const prevSections = sections
    const prevSearchItems = searchItems
    const prevTotal = totalResults

    setSections((cur) =>
      cur.map((sec) => ({
        ...sec,
        items: sec.items.filter((it) => it.canonical_key !== key)
      }))
    )
    setSearchItems((cur) => cur.filter((it) => it.canonical_key !== key))
    if (isResultView && prevSearchItems.some((it) => it.canonical_key === key)) {
      setTotalResults((n) => Math.max(0, n - 1))
    }

    try {
      await api('/api/v1/discover/feedback', {
        method: 'POST',
        body: JSON.stringify({
          canonical_key: key,
          media_type: card.media_type,
          tmdb_id: card.tmdb_id || undefined,
          douban_id: card.douban_id || undefined,
          action: 'not_interested',
          title: card.title || undefined,
          genres: Array.isArray(card.genres) && card.genres.length > 0 ? card.genres : undefined
        })
      })
      toast.ok('已减少此类推荐')
    } catch (e: any) {
      setSections(prevSections)
      setSearchItems(prevSearchItems)
      setTotalResults(prevTotal)
      toast.err(e?.message || '操作失败')
    }
  }

  const resolveIntentForCard = useCallback(
    (card: DiscoverCardData): WorkIntent | undefined => {
      const mappedId = card.canonical_key ? intentKeyMap[card.canonical_key] : ''
      if (mappedId) {
        const hit = intents.find((it) => it.id === mappedId)
        if (hit) return hit
      }
      const targetKind = card.media_type === 'tv' ? 'series' : 'movie'
      const normTitle = (card.title || '').trim().toLowerCase()
      return intents.find((it) => {
        const kindMatch = !it.work_kind || it.work_kind === targetKind
        if (card.tmdb_id && it.tmdb_id && card.tmdb_id === it.tmdb_id && kindMatch) return true
        if (card.douban_id && it.douban_id && card.douban_id === it.douban_id && kindMatch) return true
        if (normTitle && it.work_title && it.work_title.trim().toLowerCase() === normTitle && kindMatch) {
          return true
        }
        return false
      })
    },
    [intents, intentKeyMap]
  )

  const detailIntent = useMemo(() => {
    if (!detailTarget) return undefined
    if (detailTarget.fallbackCard) {
      const hit = resolveIntentForCard(detailTarget.fallbackCard)
      if (hit) return hit
    }
    const targetKind = detailTarget.mediaType === 'tv' ? 'series' : 'movie'
    return intents.find((it) => {
      const kindMatch = !it.work_kind || it.work_kind === targetKind
      if (detailTarget.provider === 'tmdb' && it.tmdb_id === detailTarget.id && kindMatch) return true
      if (detailTarget.provider === 'douban' && it.douban_id === detailTarget.id && kindMatch) return true
      return false
    })
  }, [detailTarget, intents, resolveIntentForCard])

  const handleSubmitIntent = useCallback(
    async (payload: CreateIntentPayload, canonicalKey = ''): Promise<WorkIntent | null> => {
      try {
        const res = await createIntent(payload)
        const nextIntent = res.intent
        setIntents((prev) => {
          const rest = prev.filter((it) => it.id !== nextIntent.id && it.work_id !== nextIntent.work_id)
          return [nextIntent, ...rest]
        })
        if (canonicalKey) {
          setIntentKeyMap((prev) => ({ ...prev, [canonicalKey]: nextIntent.id }))
        }
        const actionWord = payload.intent_type === 'subscribe' ? '追更' : '想看'
        toast.ok(`已加入${actionWord} · ${intentStateLabel(nextIntent.state)}`)
        return nextIntent
      } catch (e: any) {
        toast.err(e?.message || '加入想看失败')
        return null
      }
    },
    [toast]
  )

  const handleQuickCreateIntent = useCallback(
    (card: DiscoverCardData) => {
      const isSeries = card.media_type === 'tv'
      void handleSubmitIntent(
        {
          title: card.title,
          original_title: card.original_title || undefined,
          year: card.year || undefined,
          kind: isSeries ? 'series' : 'movie',
          tmdb_id: card.tmdb_id || undefined,
          douban_id: card.douban_id || undefined,
          poster_url: card.poster_url || undefined,
          overview: card.overview || undefined,
          intent_type: isSeries ? 'subscribe' : 'want',
          autonomy_mode: autonomyMode,
          auto_reconcile: true
        },
        card.canonical_key
      )
    },
    [autonomyMode, handleSubmitIntent]
  )

  const handleDeleteIntent = useCallback(
    async (intentId: string): Promise<boolean> => {
      try {
        await deleteIntent(intentId)
        setIntents((prev) => prev.filter((it) => it.id !== intentId))
        toast.ok('已取消想看')
        return true
      } catch (e: any) {
        toast.err(e?.message || '操作失败')
        return false
      }
    },
    [toast]
  )

  const handleToggleFavorite = async (card: DiscoverCardData, desiredNext?: boolean): Promise<boolean> => {
    const key = card.canonical_key
    if (!key) return false
    const nextFav = desiredNext !== undefined ? desiredNext : !card.favorited

    const patchFav = (val: boolean) => {
      setSections((cur) =>
        cur.map((sec) => ({
          ...sec,
          items: sec.items.map((it) =>
            it.canonical_key === key ? { ...it, favorited: val } : it
          )
        }))
      )
      setSearchItems((cur) =>
        cur.map((it) => (it.canonical_key === key ? { ...it, favorited: val } : it))
      )
    }

    patchFav(nextFav)
    try {
      if (nextFav) {
        await api('/api/v1/discover/favorites', {
          method: 'POST',
          body: JSON.stringify(cardToFavoritePayload(card))
        })
        toast.ok('已加入收藏')
      } else {
        await api(`/api/v1/discover/favorites?canonical_key=${encodeURIComponent(key)}`, {
          method: 'DELETE'
        })
        toast.ok('已取消收藏')
      }
      return true
    } catch (e: any) {
      patchFav(!nextFav)
      toast.err(e?.message || '操作失败')
      return false
    }
  }

  const handleSelectGenreFromDetail = (genreId: string, genreName: string) => {
    setSearch('')
    setSearchApplied('')
    if (genreId === 'animation') {
      setMediaType('anime')
      setGenre('')
    } else {
      if (status?.genres && !(status.genres[mediaType] || []).some((g) => g.id === genreId)) {
        setMediaType('all')
      }
      setGenre(genreId)
    }
    setYearKey('')
    setSort('recommended')
    setForceResultView(true)
    setResultTitle(genreName)
    setPage(1)
    window.scrollTo({ top: 0 })
  }

  const hasResettableState = Boolean(
    search || searchApplied || genre || yearKey || sort !== 'recommended' || hideInLibrary || forceResultView
  )

  const selectedGenreName = useMemo(() => {
    if (!genre) return ''
    return genreOptions.find((g) => g.id === genre)?.name || ''
  }, [genre, genreOptions])

  const computedResultHeading = useMemo(() => {
    if (searchApplied) return `「${searchApplied}」的搜索结果`
    if (resultTitle) return resultTitle
    if (selectedGenreName) return selectedGenreName
    return '筛选结果'
  }, [searchApplied, resultTitle, selectedGenreName])

  const showUnconfigured = !statusLoading && effectiveMode === 'unconfigured'
  const showDegradedBanner =
    effectiveMode === 'douban_only' && canAccessLibraries && !degradedBannerDismissed
  const showMediaTypeOnCards = mediaType === 'all' || mediaType === 'anime'

  return (
    <div>
      <div className="page-header has-tabs">
        <h1 style={{ margin: 0 }}>发现</h1>
        <div className="page-header-tabs">
          <SegmentedControl
            options={MEDIA_TABS}
            value={mediaType}
            onChange={handleTabChange}
            ariaLabel="内容分类"
          />
        </div>
      </div>

      {showDegradedBanner && (
        <div className="alert warn discover-degraded-bar" role="status">
          <span>尚未配置 TMDB API Key，部分筛选与详情不可用</span>
          <div className="discover-degraded-actions">
            <button type="button" onClick={() => onNavigate('scraper')}>
              前往配置
            </button>
            <button
              type="button"
              className="discover-banner-close"
              aria-label="关闭提示"
              onClick={() => setDegradedBannerDismissed(true)}
            >
              ×
            </button>
          </div>
        </div>
      )}

      {showUnconfigured ? (
        <div className="card">
          <EmptyState
            icon={<IconDiscover size={40} />}
            title="尚未配置数据源"
            description={
              canAccessLibraries
                ? '请先在刮削配置中填写 TMDB API Key 或启用豆瓣数据源'
                : '请联系管理员配置数据源'
            }
            actions={
              canAccessLibraries ? (
                <button type="button" className="primary" onClick={() => onNavigate('scraper')}>
                  前往刮削配置
                </button>
              ) : undefined
            }
          />
        </div>
      ) : (
        <>
          <div className="card discover-toolbar-card">
            <form
              className="discover-search-bar"
              onSubmit={(e) => {
                e.preventDefault()
                const trimmed = search.trim()
                setSearchApplied(trimmed)
                setResultTitle('')
                setPage(1)
              }}
            >
              <div className="discover-search-input-wrap">
                <input
                  type="search"
                  placeholder="搜索电影、剧集或动画"
                  aria-label="搜索电影、剧集或动画"
                  value={search}
                  onCompositionStart={() => {
                    isComposingRef.current = true
                  }}
                  onCompositionEnd={(e) => {
                    isComposingRef.current = false
                    setSearch(e.currentTarget.value)
                  }}
                  onChange={(e) => setSearch(e.target.value)}
                />
                {search && (
                  <button
                    type="button"
                    className="discover-search-clear"
                    aria-label="清除搜索"
                    onClick={() => {
                      setSearch('')
                      setSearchApplied('')
                      setPage(1)
                    }}
                  >
                    ×
                  </button>
                )}
              </div>
              <button type="submit" className="primary">
                搜索
              </button>
            </form>

            <div className="discover-filter-row">
              <select
                aria-label="类型"
                value={genre}
                onChange={(e) => {
                  setGenre(e.target.value)
                  setResultTitle('')
                  setPage(1)
                }}
              >
                <option value="">全部类型</option>
                {genreOptions.map((g) => (
                  <option key={g.id} value={g.id}>
                    {g.name}
                  </option>
                ))}
              </select>

              <select
                aria-label="年份"
                value={yearKey}
                onChange={(e) => {
                  setYearKey(e.target.value)
                  setResultTitle('')
                  setPage(1)
                }}
              >
                {YEAR_PRESETS.map((p) => (
                  <option key={p.key || 'all'} value={p.key}>
                    {p.label}
                  </option>
                ))}
              </select>

              <select
                aria-label="排序"
                value={sort}
                disabled={Boolean(searchApplied)}
                onChange={(e) => {
                  setSort(e.target.value as DiscoverSort)
                  setResultTitle('')
                  setPage(1)
                }}
              >
                {SORT_OPTIONS.map((opt) => (
                  <option key={opt.value} value={opt.value}>
                    {opt.label}
                  </option>
                ))}
              </select>

              <select
                aria-label="想看入库模式"
                value={autonomyMode}
                onChange={(e) => setAutonomyMode(e.target.value as AutonomyMode)}
              >
                <option value="auto">自动追更</option>
                <option value="manual">手动选源</option>
              </select>

              <label className="row discover-hide-lib-toggle" style={{ gap: 6 }}>
                <input
                  type="checkbox"
                  checked={hideInLibrary}
                  onChange={(e) => {
                    setHideInLibrary(e.target.checked)
                    setPage(1)
                  }}
                />
                仅看未入库
              </label>

              {hasResettableState && (
                <button type="button" onClick={handleResetFilters}>
                  重置
                </button>
              )}
            </div>
          </div>

          {intents.length > 0 && !isResultView && (
            <section className="card discover-intents-strip" aria-label="我的想看与追更">
              <div className="card-header" style={{ marginBottom: 8 }}>
                <h2 style={{ margin: 0 }}>我的想看与追更</h2>
                <span className="muted" style={{ fontSize: 'var(--text-xs)' }}>
                  {intents.length} 部
                </span>
              </div>
              <div className="discover-intents-list">
                {intents.slice(0, 12).map((it) => (
                  <div key={it.id} className="discover-intent-chip">
                    <div className="discover-intent-chip-main">
                      <span className="discover-intent-chip-title" title={it.work_title || it.work_id}>
                        {it.work_title || it.work_id}
                      </span>
                      <span className={intentStateTagClass(it.state)}>
                        {intentStateLabel(it.state)}
                      </span>
                      {(it.total_episodes ?? 0) > 0 && (
                        <span className="tag ok">
                          已就绪 {it.fulfilled_episodes ?? 0}/{it.total_episodes} 集
                        </span>
                      )}
                    </div>
                    {it.projected_item_id && (
                      <div className="discover-intent-chip-actions">
                        {onPlayItem && (
                          <button
                            type="button"
                            className="primary discover-intent-play-btn"
                            onClick={() => onPlayItem(it.projected_item_id!)}
                          >
                            <IconPlayTriangle size={12} />
                            <span>播放</span>
                          </button>
                        )}
                        {canAccessLibraries && (
                          <button
                            type="button"
                            onClick={() => {
                              emitBrowseState(window.scrollY)
                              onOpenLocalItem(it.projected_item_id!)
                            }}
                          >
                            详情
                          </button>
                        )}
                      </div>
                    )}
                  </div>
                ))}
              </div>
            </section>
          )}

          {!isResultView ? (
            homeLoading && sections.length === 0 ? (
              <HomeSkeleton />
            ) : homeErr && sections.length === 0 ? (
              <div className="card">
                <EmptyState
                  icon={<IconDiscover size={40} />}
                  title="暂时无法加载内容"
                  description={homeErr || statusErr}
                  actions={
                    <>
                      <button
                        type="button"
                        className="primary"
                        onClick={() => {
                          loadStatus()
                          loadHome()
                        }}
                      >
                        重试
                      </button>
                      {canAccessLibraries && (
                        <button type="button" onClick={() => onNavigate('scraper')}>
                          检查刮削配置
                        </button>
                      )}
                    </>
                  }
                />
              </div>
            ) : sections.length === 0 ? (
              <div className="card">
                <EmptyState
                  icon={<IconDiscover size={40} />}
                  title="没有找到相关内容"
                  actions={
                    hideInLibrary ? (
                      <button type="button" onClick={() => setHideInLibrary(false)}>
                        显示全部内容
                      </button>
                    ) : (
                      <button type="button" onClick={loadHome}>
                        重试
                      </button>
                    )
                  }
                />
              </div>
            ) : (
              <div
                style={{
                  opacity: homeLoading ? 0.65 : 1,
                  transition: 'opacity 0.15s ease'
                }}
              >
                {sections.map((section) => (
                  <DiscoverSectionRail
                    key={`${section.id}-${mediaType}`}
                    section={section}
                    activeTab={mediaType}
                    refreshing={Boolean(refreshingSections[section.id])}
                    error={sectionErrors[section.id] || ''}
                    resolveIntent={resolveIntentForCard}
                    onRefresh={handleRefreshSection}
                    onViewMore={handleViewMore}
                    onOpenCard={handleOpenCard}
                    onDismissCard={handleDismissCard}
                    onToggleFavorite={(c) => handleToggleFavorite(c)}
                    onCreateIntent={handleQuickCreateIntent}
                    onPlayLocalItem={onPlayItem}
                  />
                ))}
              </div>
            )
          ) : (
            <div className="card">
              <div className="card-header">
                <div className="row" style={{ gap: 8 }}>
                  <h2 style={{ margin: 0 }}>{computedResultHeading}</h2>
                  {!searchLoading && totalResults > 0 && (
                    <span className="muted" style={{ fontSize: 'var(--text-xs)' }}>
                      共 {totalResults} 部
                    </span>
                  )}
                </div>
                <button type="button" onClick={handleBackToHome}>
                  返回推荐
                </button>
              </div>

              {searchLoading && searchItems.length === 0 ? (
                <ResultGridSkeleton />
              ) : searchErr ? (
                <EmptyState
                  icon={<IconDiscover size={40} />}
                  title="暂时无法加载内容"
                  description={searchErr}
                  actions={
                    <>
                      <button type="button" className="primary" onClick={loadSearch}>
                        重试
                      </button>
                      {canAccessLibraries && (
                        <button type="button" onClick={() => onNavigate('scraper')}>
                          检查刮削配置
                        </button>
                      )}
                    </>
                  }
                />
              ) : searchItems.length === 0 ? (
                <EmptyState
                  icon={<IconDiscover size={40} />}
                  title="没有找到相关内容"
                  actions={
                    <button type="button" onClick={handleResetFilters}>
                      清空筛选
                    </button>
                  }
                />
              ) : (
                <>
                  <div
                    className="poster-wall-grid"
                    style={{
                      opacity: searchLoading ? 0.65 : 1,
                      transition: 'opacity 0.15s ease'
                    }}
                  >
                    {searchItems.map((card) => (
                      <DiscoverCard
                        key={card.canonical_key}
                        card={card}
                        intent={resolveIntentForCard(card)}
                        showMediaType={showMediaTypeOnCards}
                        onOpen={handleOpenCard}
                        onDismiss={handleDismissCard}
                        onToggleFavorite={(c) => handleToggleFavorite(c)}
                        onCreateIntent={handleQuickCreateIntent}
                        onPlayLocalItem={onPlayItem}
                      />
                    ))}
                  </div>

                  <Pagination
                    page={page}
                    totalPages={totalPages}
                    totalItems={totalResults}
                    pageSize={PAGE_SIZE}
                    itemUnit="部"
                    onPageChange={(nextPage) => {
                      setPage(nextPage)
                      window.scrollTo({ top: 0 })
                    }}
                  />
                </>
              )}
            </div>
          )}
        </>
      )}

      <DiscoverDetailModal
        target={detailTarget}
        canAccessLibraries={canAccessLibraries}
        intent={detailIntent}
        defaultAutonomyMode={autonomyMode}
        onClose={() => setDetailTarget(null)}
        onSelectTarget={(next) => setDetailTarget(next)}
        onSelectGenre={handleSelectGenreFromDetail}
        onOpenLocalItem={(itemId) => {
          emitBrowseState(window.scrollY)
          onOpenLocalItem(itemId)
        }}
        onPlayLocalItem={onPlayItem}
        onDismiss={handleDismissCard}
        onToggleFavorite={handleToggleFavorite}
        onCreateIntent={handleSubmitIntent}
        onDeleteIntent={handleDeleteIntent}
      />
    </div>
  )
}
