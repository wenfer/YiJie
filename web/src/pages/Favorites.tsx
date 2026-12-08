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
import { intentStateLabel } from '../lib/labels'
import { useToast } from '../hooks/useToast'
import { hasUserPerm, type AdminUserInfo, type NavKey } from '../layout/nav'
import {
  cardToFavoritePayload,
  resolveCardDetailTarget,
  type DiscoverCard as DiscoverCardData,
  type DiscoverDetailTarget,
  type DiscoverFavoritesResponse,
  type DiscoverMediaTab,
  type FavoritesBrowseState
} from '../lib/discoverTypes'
import SegmentedControl from '../components/SegmentedControl'
import Pagination from '../components/Pagination'
import EmptyState from '../components/EmptyState'
import { Skeleton } from '../components/Skeleton'
import { IconHeart } from '../components/icons'
import DiscoverCard from '../components/discover/DiscoverCard'
import DiscoverDetailModal from '../components/discover/DiscoverDetailModal'

interface FavoritesProps {
  currentUser: AdminUserInfo | null
  onNavigate: (key: NavKey) => void
  onOpenLocalItem: (itemId: string) => void
  onPlayItem?: (itemId: string) => void
  onSelectGenreInDiscover: (genreId: string, genreName: string) => void
  initialState?: Partial<FavoritesBrowseState>
  onStateChange?: (state: FavoritesBrowseState) => void
}

const PAGE_SIZE = 20

const MEDIA_TABS: ReadonlyArray<{ value: DiscoverMediaTab; label: string }> = [
  { value: 'all', label: '全部' },
  { value: 'movie', label: '电影' },
  { value: 'tv', label: '剧集' },
  { value: 'anime', label: '动画' }
]

const SCOPE_OPTIONS: ReadonlyArray<{ value: 'uncollected' | 'all'; label: string }> = [
  { value: 'uncollected', label: '未入库' },
  { value: 'all', label: '全部收藏' }
]

function FavoritesGridSkeleton() {
  return (
    <div className="poster-wall-grid" role="status" aria-label="加载中">
      {Array.from({ length: 10 }, (_, i) => (
        <div key={i} className="discover-skeleton-card" aria-hidden="true">
          <div className="skeleton discover-skeleton-poster" />
          <div className="discover-skeleton-meta">
            <Skeleton style={{ width: '82%', marginBottom: 6 }} />
            <Skeleton style={{ width: '56%', marginBottom: 0 }} />
          </div>
        </div>
      ))}
    </div>
  )
}

export default function Favorites({
  currentUser,
  onNavigate,
  onOpenLocalItem,
  onPlayItem,
  onSelectGenreInDiscover,
  initialState,
  onStateChange
}: FavoritesProps) {
  const [mediaType, setMediaType] = useState<DiscoverMediaTab>(initialState?.mediaType || 'all')
  const [search, setSearch] = useState(initialState?.search || '')
  const [searchApplied, setSearchApplied] = useState(initialState?.searchApplied || '')
  const [includeInLibrary, setIncludeInLibrary] = useState(Boolean(initialState?.includeInLibrary))
  const [page, setPage] = useState(initialState?.page || 1)

  const [items, setItems] = useState<DiscoverCardData[]>([])
  const [totalResults, setTotalResults] = useState(0)
  const [totalPages, setTotalPages] = useState(1)
  const [loading, setLoading] = useState(true)
  const [err, setErr] = useState('')
  const [detailTarget, setDetailTarget] = useState<DiscoverDetailTarget | null>(null)
  const [intents, setIntents] = useState<WorkIntent[]>([])
  const [intentKeyMap, setIntentKeyMap] = useState<Record<string, string>>({})
  const [autonomyMode, setAutonomyMode] = useState<AutonomyMode>('auto')

  const abortRef = useRef<AbortController | null>(null)
  const intentsAbortRef = useRef<AbortController | null>(null)
  const isComposingRef = useRef(false)
  const restoredScrollRef = useRef(false)
  const scrollYRef = useRef(initialState?.scrollY || 0)

  const toast = useToast()
  const canAccessLibraries = hasUserPerm(currentUser, 'admin.libraries')

  const emitState = useCallback(
    (scrollYVal: number) => {
      onStateChange?.({
        mediaType,
        search,
        searchApplied,
        includeInLibrary,
        page,
        scrollY: scrollYVal
      })
    },
    [mediaType, search, searchApplied, includeInLibrary, page, onStateChange]
  )

  useEffect(() => {
    emitState(scrollYRef.current)
  }, [emitState])

  useEffect(() => {
    const onScroll = () => {
      scrollYRef.current = window.scrollY
    }
    window.addEventListener('scroll', onScroll, { passive: true })
    return () => {
      window.removeEventListener('scroll', onScroll)
      emitState(window.scrollY)
    }
  }, [emitState])

  const loadFavorites = useCallback(async () => {
    abortRef.current?.abort()
    const controller = new AbortController()
    abortRef.current = controller
    setLoading(true)
    setErr('')

    const qs = new URLSearchParams()
    qs.set('media_type', mediaType)
    if (searchApplied) qs.set('q', searchApplied)
    if (includeInLibrary) qs.set('include_in_library', '1')
    qs.set('page', String(page))
    qs.set('page_size', String(PAGE_SIZE))

    try {
      const res = await api<DiscoverFavoritesResponse>(`/api/v1/discover/favorites?${qs.toString()}`, {
        signal: controller.signal
      })
      if (controller.signal.aborted) return
      setItems(Array.isArray(res?.items) ? res.items : [])
      setTotalResults(Number(res?.total_results || 0))
      setTotalPages(Math.max(1, Number(res?.total_pages || 1)))
    } catch (e: any) {
      if (isAbortError(e)) return
      setErr(e?.message || '网络连接失败')
    } finally {
      if (abortRef.current === controller) {
        setLoading(false)
      }
    }
  }, [mediaType, searchApplied, includeInLibrary, page])

  const loadIntents = useCallback(async () => {
    intentsAbortRef.current?.abort()
    const controller = new AbortController()
    intentsAbortRef.current = controller
    try {
      const list = await listIntents(controller.signal)
      if (controller.signal.aborted) return
      setIntents(list)
    } catch {
      // ignore if intent API is temporarily unavailable
    }
  }, [])

  useEffect(() => {
    loadFavorites()
    return () => abortRef.current?.abort()
  }, [loadFavorites])

  useEffect(() => {
    loadIntents()
    return () => intentsAbortRef.current?.abort()
  }, [loadIntents])

  useEffect(() => {
    if (restoredScrollRef.current) return
    const targetY = initialState?.scrollY || 0
    if (targetY <= 0) {
      restoredScrollRef.current = true
      return
    }
    if (!loading) {
      restoredScrollRef.current = true
      window.requestAnimationFrame(() => {
        window.scrollTo({ top: targetY })
      })
    }
  }, [initialState?.scrollY, loading])

  useEffect(() => {
    const trimmed = search.trim()
    if (trimmed === searchApplied) return
    if (isComposingRef.current) return
    const timer = window.setTimeout(() => {
      if (isComposingRef.current) return
      setSearchApplied(trimmed)
      setPage(1)
    }, 350)
    return () => window.clearTimeout(timer)
  }, [search, searchApplied])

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

    const prevItems = items
    const prevTotal = totalResults

    if (!nextFav) {
      setItems((cur) => cur.filter((it) => it.canonical_key !== key))
      setTotalResults((n) => Math.max(0, n - 1))
    } else if (!prevItems.some((it) => it.canonical_key === key)) {
      if (includeInLibrary || !card.in_library) {
        setItems((cur) => [{ ...card, favorited: true }, ...cur])
        setTotalResults((n) => n + 1)
      }
    }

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
      setItems(prevItems)
      setTotalResults(prevTotal)
      toast.err(e?.message || '操作失败')
      return false
    }
  }

  const handleReset = () => {
    setMediaType('all')
    setSearch('')
    setSearchApplied('')
    setIncludeInLibrary(false)
    setPage(1)
  }

  const hasFilters = Boolean(mediaType !== 'all' || search || searchApplied || includeInLibrary)
  const showMediaTypeOnCards = mediaType === 'all' || mediaType === 'anime'

  return (
    <div>
      <div className="page-header has-tabs">
        <h1 style={{ margin: 0 }}>收藏</h1>
        <div className="page-header-tabs">
          <SegmentedControl
            options={MEDIA_TABS}
            value={mediaType}
            onChange={(nextTab) => {
              setMediaType(nextTab)
              setPage(1)
            }}
            ariaLabel="收藏分类"
          />
        </div>
      </div>

      <div className="card discover-toolbar-card">
        <form
          className="discover-search-bar"
          onSubmit={(e) => {
            e.preventDefault()
            setSearchApplied(search.trim())
            setPage(1)
          }}
        >
          <div className="discover-search-input-wrap">
            <input
              type="search"
              placeholder="搜索收藏影片"
              aria-label="搜索收藏影片"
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

        <div className="discover-filter-row" style={{ justifyContent: 'space-between' }}>
          <div className="row" style={{ gap: 8 }}>
            <SegmentedControl
              variant="radio"
              options={SCOPE_OPTIONS}
              value={includeInLibrary ? 'all' : 'uncollected'}
              onChange={(v) => {
                setIncludeInLibrary(v === 'all')
                setPage(1)
              }}
              ariaLabel="入库状态筛选"
            />
            <select
              aria-label="想看入库模式"
              value={autonomyMode}
              onChange={(e) => setAutonomyMode(e.target.value as AutonomyMode)}
            >
              <option value="auto">自动追更</option>
              <option value="manual">手动选源</option>
            </select>
          </div>
          {hasFilters && (
            <button type="button" onClick={handleReset}>
              重置
            </button>
          )}
        </div>
      </div>

      <div className="card">
        {loading && items.length === 0 ? (
          <FavoritesGridSkeleton />
        ) : err ? (
          <EmptyState
            icon={<IconHeart size={40} />}
            title="暂时无法加载收藏"
            description={err}
            actions={
              <button type="button" className="primary" onClick={loadFavorites}>
                重试
              </button>
            }
          />
        ) : items.length === 0 ? (
          hasFilters ? (
            <EmptyState
              icon={<IconHeart size={40} />}
              title="没有找到相关内容"
              actions={
                <button type="button" onClick={handleReset}>
                  重置
                </button>
              }
            />
          ) : (
            <EmptyState
              icon={<IconHeart size={40} />}
              title="暂无收藏"
              actions={
                <button type="button" className="primary" onClick={() => onNavigate('discover')}>
                  去发现
                </button>
              }
            />
          )
        ) : (
          <>
            <div
              className="poster-wall-grid"
              style={{
                opacity: loading ? 0.65 : 1,
                transition: 'opacity 0.15s ease'
              }}
            >
              {items.map((card) => (
                <DiscoverCard
                  key={card.canonical_key}
                  card={card}
                  intent={resolveIntentForCard(card)}
                  showMediaType={showMediaTypeOnCards}
                  allowDismiss={false}
                  inLibraryBadgeText="已入库"
                  onOpen={(c) => {
                    const next = resolveCardDetailTarget(c)
                    if (next) setDetailTarget(next)
                  }}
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

      <DiscoverDetailModal
        target={detailTarget}
        canAccessLibraries={canAccessLibraries}
        inLibraryBadgeText="已入库"
        allowDismiss={false}
        intent={detailIntent}
        defaultAutonomyMode={autonomyMode}
        onClose={() => setDetailTarget(null)}
        onSelectTarget={(next) => setDetailTarget(next)}
        onSelectGenre={(genreId, genreName) => {
          emitState(window.scrollY)
          onSelectGenreInDiscover(genreId, genreName)
        }}
        onOpenLocalItem={(itemId) => {
          emitState(window.scrollY)
          onOpenLocalItem(itemId)
        }}
        onPlayLocalItem={onPlayItem}
        onToggleFavorite={handleToggleFavorite}
        onCreateIntent={handleSubmitIntent}
        onDeleteIntent={handleDeleteIntent}
      />
    </div>
  )
}
