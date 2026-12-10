import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { api, isAbortError, type AutonomyMode } from '../lib/api'
import { useIntents } from '../hooks/useIntents'
import { useToast } from '../hooks/useToast'
import { type AdminUserInfo, type NavKey } from '../layout/nav'
import {
  cardToFavoritePayload,
  resolveCardDetailTarget,
  type DiscoverCard as DiscoverCardData,
  type DiscoverDetailTarget,
  type DiscoverFavoritesResponse,
  type DiscoverMediaTab,
  type FavoritesBrowseState
} from '../lib/discoverTypes'
import Pagination from '../components/Pagination'
import EmptyState from '../components/EmptyState'
import { Skeleton } from '../components/Skeleton'
import { IconHeart } from '../components/icons'
import DiscoverCard from '../components/discover/DiscoverCard'
import DiscoverDetailModal from '../components/discover/DiscoverDetailModal'
import '../components/discover/discover-cinema.css'

interface FavoritesProps {
  currentUser: AdminUserInfo | null
  onNavigate: (key: NavKey) => void
  onOpenLocalItem: (itemId: string) => void
  onPlayItem?: (itemId: string) => void
  onSelectGenreInDiscover: (genreId: string, genreName: string) => void
  initialState?: Partial<FavoritesBrowseState>
  onStateChange?: (state: FavoritesBrowseState) => void
}

const PAGE_SIZE = 24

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
    <div className="cinema-poster-wall" role="status" aria-label="加载中">
      {Array.from({ length: 10 }, (_, i) => (
        <div key={i} className="cinema-skeleton-card" aria-hidden="true">
          <div className="skeleton cinema-skeleton-poster" />
          <Skeleton style={{ width: '80%', marginBottom: 4 }} />
          <Skeleton style={{ width: '52%', marginBottom: 0 }} />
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

  const abortRef = useRef<AbortController | null>(null)
  const {
    autonomyMode,
    setAutonomyMode,
    resolveIntentForCard,
    resolveIntentForTarget,
    submitIntent: handleSubmitIntent,
    quickCreateIntent: handleQuickCreateIntent,
    removeIntent: handleDeleteIntent
  } = useIntents()
  const isComposingRef = useRef(false)
  const restoredScrollRef = useRef(false)
  const scrollYRef = useRef(initialState?.scrollY || 0)

  const toast = useToast()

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

  useEffect(() => {
    loadFavorites()
    return () => abortRef.current?.abort()
  }, [loadFavorites])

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

  const detailIntent = useMemo(
    () => resolveIntentForTarget(detailTarget),
    [detailTarget, resolveIntentForTarget]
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
    <div className="cinema-container">
      <div className="cinema-page-subhead">
        <div className="cinema-page-top-row">
          <h1 tabIndex={-1} className="cinema-page-heading">收藏</h1>
          <div className="cinema-tabs-bar" role="tablist" aria-label="收藏分类">
            {MEDIA_TABS.map((t) => (
              <button
                key={t.value}
                type="button"
                role="tab"
                aria-selected={mediaType === t.value}
                className="cinema-tab-btn"
                onClick={() => {
                  setMediaType(t.value)
                  setPage(1)
                }}
              >
                {t.label}
              </button>
            ))}
          </div>
        </div>

        <div className="cinema-controls-row">
          <form
            className="cinema-inline-search"
            onSubmit={(e) => {
              e.preventDefault()
              setSearchApplied(search.trim())
              setPage(1)
            }}
          >
            <div className="cinema-inline-search-wrap">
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
                  className="cinema-inline-search-clear"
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

          <div className="cinema-scope-pills" role="radiogroup" aria-label="入库状态筛选">
            {SCOPE_OPTIONS.map((opt) => {
              const checked = (includeInLibrary ? 'all' : 'uncollected') === opt.value
              return (
                <button
                  key={opt.value}
                  type="button"
                  role="radio"
                  aria-checked={checked}
                  className="cinema-scope-pill"
                  onClick={() => {
                    setIncludeInLibrary(opt.value === 'all')
                    setPage(1)
                  }}
                >
                  {opt.label}
                </button>
              )
            })}
          </div>

          <select
            aria-label="入库模式"
            value={autonomyMode}
            onChange={(e) => setAutonomyMode(e.target.value as AutonomyMode)}
          >
            <option value="auto">自动入库</option>
            <option value="manual">手动选源</option>
          </select>

          {hasFilters && (
            <button type="button" className="cinema-ghost-btn" onClick={handleReset}>
              重置
            </button>
          )}
        </div>
      </div>

      {loading && items.length === 0 ? (
        <FavoritesGridSkeleton />
      ) : err ? (
        <div className="cinema-empty-surface">
          <EmptyState
            icon={<IconHeart size={40} />}
            title="收藏加载失败"
            description={err}
            actions={
              <button type="button" className="primary" onClick={loadFavorites}>
                重试
              </button>
            }
          />
        </div>
      ) : items.length === 0 ? (
        <div className="cinema-empty-surface">
          {hasFilters ? (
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
          )}
        </div>
      ) : (
        <>
          <div
            className="cinema-poster-wall"
            style={{
              opacity: loading ? 0.65 : 1,
              transition: 'opacity 160ms ease'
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

      <DiscoverDetailModal
        target={detailTarget}
        canAccessLibraries={Boolean(currentUser)}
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
