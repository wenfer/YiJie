import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import {
  api,
  getCinemaResume,
  isAbortError,
  listCollections,
  type CinemaSpotlightItem,
  type SmartCollection
} from '../lib/api'
import { useToast } from '../hooks/useToast'
import { useConfirm } from '../hooks/useConfirm'
import { mediaTypeLabel } from '../lib/labels'
import { hasUserPerm, navigateWithTransition, type AdminUserInfo, type NavKey } from '../layout/nav'
import { Skeleton } from '../components/Skeleton'
import Pagination from '../components/Pagination'
import CinemaHero from '../components/cinema/CinemaHero'
import CinemaRail from '../components/cinema/CinemaRail'
import CinemaPosterCard from '../components/cinema/CinemaPosterCard'
import { IconLibrary, IconMore } from '../components/icons'

export interface LibrariesBrowseState {
  viewMode: 'libraries' | 'items'
  libFilter: string
  page: number
  pageSize: number
  search: string
  searchApplied: string
  onlyMissing: boolean
  itemsDisplayMode: 'poster' | 'table'
}

interface Props {
  currentUser?: AdminUserInfo | null
  onSelectItem: (id: string) => void
  onPlayItem?: (id: string) => void
  onNavigate?: (key: NavKey) => void
  initialBrowseState?: Partial<LibrariesBrowseState>
  onBrowseStateChange?: (state: LibrariesBrowseState) => void
  resetNonce?: number
}

const PAGE_SIZE_OPTIONS = [24, 48, 96]

function libraryCoverUrl(lib: any): string {
  if (!lib?.id || !lib?.has_cover) return ''
  const tag = lib.cover_tag ? `&tag=${encodeURIComponent(lib.cover_tag)}` : ''
  return `/Items/${lib.id}/Images/Primary?maxWidth=720${tag}`
}

function formatResumeSubtitle(it: CinemaSpotlightItem): string {
  const parts: string[] = []
  if (it.series_name && it.season_number && it.episode_number) {
    parts.push(`S${String(it.season_number).padStart(2, '0')}E${String(it.episode_number).padStart(2, '0')}`)
  }
  const remTicks = Math.max(0, (it.runtime_ticks || 0) - (it.position_ticks || 0))
  const remMins = Math.ceil(remTicks / 600_000_000)
  if (remMins > 0 && it.runtime_ticks) {
    parts.push(`剩 ${remMins} 分钟`)
  } else if (typeof it.progress_pct === 'number' && it.progress_pct > 0) {
    parts.push(`已看 ${Math.round(it.progress_pct)}%`)
  }
  return parts.join('  ') || mediaTypeLabel(it.type)
}

export default function Libraries({
  currentUser,
  onSelectItem,
  onPlayItem,
  onNavigate,
  initialBrowseState,
  onBrowseStateChange,
  resetNonce
}: Props) {
  const canManageLibraries = hasUserPerm(currentUser, 'admin.libraries')

  const [libs, setLibs] = useState<any[]>([])
  const [libsLoading, setLibsLoading] = useState(true)
  const [spotlight, setSpotlight] = useState<CinemaSpotlightItem[]>([])
  const [resumeItems, setResumeItems] = useState<CinemaSpotlightItem[]>([])
  const [collections, setCollections] = useState<SmartCollection[]>([])
  const [activeCollectionId, setActiveCollectionId] = useState('')

  const [items, setItems] = useState<any[]>([])
  const [itemsLoading, setItemsLoading] = useState(true)
  const [totalItems, setTotalItems] = useState(0)
  const [page, setPage] = useState(initialBrowseState?.page || 1)
  const [pageSize, setPageSize] = useState(initialBrowseState?.pageSize || 24)

  const [search, setSearch] = useState(initialBrowseState?.search || '')
  const [searchApplied, setSearchApplied] = useState(initialBrowseState?.searchApplied || '')
  const [onlyMissing, setOnlyMissing] = useState(Boolean(initialBrowseState?.onlyMissing))
  const [libFilter, setLibFilter] = useState(initialBrowseState?.libFilter || '')

  const itemsAbortRef = useRef<AbortController | null>(null)
  const wallRef = useRef<HTMLElement | null>(null)
  const toast = useToast()

  const openDetailSmooth = useCallback(
    (itemId: string, posterEl?: HTMLElement | null) => {
      navigateWithTransition(() => onSelectItem(itemId), {
        sourceEl: posterEl,
        transitionName: posterEl ? 'cinema-poster' : undefined
      })
    },
    [onSelectItem]
  )

  const loadAuxMeta = useCallback(async () => {
    const [cols, resumeRes] = await Promise.all([
      listCollections().catch(() => [] as SmartCollection[]),
      getCinemaResume().catch(() => ({ spotlight: [], resume: [] }))
    ])
    setCollections(cols)
    setSpotlight(resumeRes.spotlight)
    setResumeItems(resumeRes.resume)
  }, [])

  const loadLibraries = useCallback(
    async (silent = false) => {
      if (!silent) setLibsLoading(true)
      try {
        const l = await api('/api/v1/libraries')
        setLibs(Array.isArray(l) ? l : [])
      } catch (e: any) {
        if (!silent) toast.err(e.message)
      } finally {
        if (!silent) setLibsLoading(false)
      }
    },
    [toast]
  )

  const loadItems = useCallback(
    async (
      nextPage = page,
      nextSize = pageSize,
      nextLib = libFilter,
      nextMissing = onlyMissing,
      nextSearch = searchApplied,
      silent = false
    ) => {
      itemsAbortRef.current?.abort()
      const controller = new AbortController()
      itemsAbortRef.current = controller
      if (!silent) setItemsLoading(true)
      try {
        const safePage = Math.max(1, nextPage)
        const off = (safePage - 1) * nextSize
        const itRes = await api(
          `/api/v1/items?paged=1&limit=${nextSize}&offset=${off}&library_id=${encodeURIComponent(nextLib)}&missing=${nextMissing ? '1' : ''}&q=${encodeURIComponent(nextSearch)}`,
          { signal: controller.signal }
        )
        if (controller.signal.aborted) return
        if (Array.isArray(itRes)) {
          setItems(itRes)
          setTotalItems(itRes.length)
        } else {
          setItems(itRes?.items || [])
          setTotalItems(itRes?.total ?? 0)
        }
      } catch (e: any) {
        if (isAbortError(e)) return
        if (!silent) toast.err(e.message)
      } finally {
        if (!silent && itemsAbortRef.current === controller) setItemsLoading(false)
      }
    },
    [libFilter, onlyMissing, page, pageSize, searchApplied, toast]
  )

  useEffect(() => {
    return () => itemsAbortRef.current?.abort()
  }, [])

  useEffect(() => {
    if (!resetNonce) return
    setLibFilter('')
    setSearch('')
    setSearchApplied('')
    setOnlyMissing(false)
    setPage(1)
    loadItems(1, pageSize, '', false, '')
  }, [resetNonce])

  useEffect(() => {
    onBrowseStateChange?.({
      viewMode: 'libraries',
      libFilter,
      page,
      pageSize,
      search,
      searchApplied,
      onlyMissing,
      itemsDisplayMode: 'poster'
    })
  }, [libFilter, page, pageSize, search, searchApplied, onlyMissing, onBrowseStateChange])

  useEffect(() => {
    loadLibraries()
    loadAuxMeta()
    loadItems(page, pageSize, libFilter, onlyMissing, searchApplied)
  }, [])

  const selectLibraryFilter = (libraryId: string, scrollToWall = false) => {
    setLibFilter(libraryId)
    setPage(1)
    loadItems(1, pageSize, libraryId, onlyMissing, searchApplied)
    if (scrollToWall && wallRef.current) {
      wallRef.current.scrollIntoView({
        behavior: window.matchMedia?.('(prefers-reduced-motion: reduce)').matches ? 'auto' : 'smooth',
        block: 'start'
      })
    }
  }

  const totalPages = Math.max(1, Math.ceil(totalItems / pageSize))
  const safePage = Math.min(page, totalPages)
  const activeLib = useMemo(() => libs.find((l) => l.id === libFilter) || null, [libs, libFilter])
  const totalLibItemCount = useMemo(
    () => libs.reduce((sum, l) => sum + Number(l.item_count || 0), 0),
    [libs]
  )
  const nonEmptyCollections = useMemo(
    () => collections.filter((c) => Array.isArray(c.items) && c.items.length > 0),
    [collections]
  )
  const activeCollection = useMemo(
    () =>
      nonEmptyCollections.find((c) => c.id === activeCollectionId) ||
      nonEmptyCollections[0] ||
      null,
    [nonEmptyCollections, activeCollectionId]
  )

  const goToPage = (targetPage: number) => {
    const clamped = Math.min(Math.max(1, targetPage), totalPages)
    setPage(clamped)
    loadItems(clamped, pageSize, libFilter, onlyMissing, searchApplied)
  }

  const showHero = spotlight.length > 0 && !searchApplied
  const isCompletelyEmpty =
    !libsLoading && !itemsLoading && totalItems === 0 && !searchApplied && !libFilter && !onlyMissing

  return (
    <div className="cinema-home-page">
      {showHero && (
        <CinemaHero
          items={spotlight}
          onPlay={(it) => onPlayItem?.(it.id)}
          onOpenDetail={(it) => openDetailSmooth(it.series_id || it.id)}
        />
      )}

      {isCompletelyEmpty ? (
        <div className="cinema-empty-theater">
          <IconLibrary size={40} />
          <h1 className="cinema-empty-title" tabIndex={-1}>
            片库暂无影片
          </h1>
          <p className="cinema-empty-desc">
            {canManageLibraries
              ? '前往发现页追更新片，或新建媒体库导入本地与网盘影片'
              : '前往发现页浏览热门影视并添加想看清单'}
          </p>
          <div className="row" style={{ gap: 10, justifyContent: 'center', marginTop: 8 }}>
            {onNavigate && (
              <button type="button" className="primary" onClick={() => onNavigate('discover')}>
                浏览发现
              </button>
            )}
            {canManageLibraries && onNavigate && (
              <button type="button" onClick={() => onNavigate('admin_libraries')}>
                新建媒体库
              </button>
            )}
          </div>
        </div>
      ) : (
        <div className="cinema-section-stack">
          {/* 1. 继续观看横轨 */}
          {resumeItems.length > 0 && !searchApplied && (
            <CinemaRail title="继续观看">
              {resumeItems.map((it) => {
                const imgUrl = it.has_backdrop
                  ? `/Items/${encodeURIComponent(it.id)}/Images/Backdrop?maxWidth=640`
                  : it.has_poster
                    ? `/Items/${encodeURIComponent(it.id)}/Images/Primary?maxWidth=480`
                    : ''
                const cardTitle = it.series_name ? `${it.series_name} · ${it.title}` : it.title
                return (
                  <CinemaPosterCard
                    key={it.id}
                    title={cardTitle}
                    subtitle={formatResumeSubtitle(it)}
                    imageUrl={imgUrl}
                    variant="resume"
                    inRail
                    progressPct={it.progress_pct}
                    badgeText={it.source_summary}
                    onOpen={() => (onPlayItem ? onPlayItem(it.id) : openDetailSmooth(it.series_id || it.id))}
                    onPlay={onPlayItem ? () => onPlayItem(it.id) : undefined}
                  />
                )
              })}
            </CinemaRail>
          )}

          {/* 2. 媒体库入口横轨 */}
          {libs.length > 0 && (
            <CinemaRail
              title="媒体库"
              actions={
                canManageLibraries && onNavigate ? (
                  <button
                    type="button"
                    className="cinema-overflow-btn"
                    aria-label="管理媒体库"
                    onClick={() => onNavigate('admin_libraries')}
                  >
                    <IconMore size={16} />
                    <span>管理</span>
                  </button>
                ) : undefined
              }
            >
              <button
                type="button"
                className={`cinema-lib-card is-all${libFilter === '' ? ' is-active' : ''}`}
                aria-pressed={libFilter === ''}
                onClick={() => selectLibraryFilter('', true)}
              >
                <div className="cinema-lib-card-scrim">
                  <span className="cinema-lib-card-name">全部片库</span>
                  <span className="cinema-lib-card-count">{totalLibItemCount} 部影片</span>
                </div>
              </button>

              {libs.map((l) => {
                const coverSrc = libraryCoverUrl(l)
                const isActive = libFilter === l.id
                return (
                  <button
                    key={l.id}
                    type="button"
                    className={`cinema-lib-card${isActive ? ' is-active' : ''}`}
                    aria-pressed={isActive}
                    onClick={() => selectLibraryFilter(l.id, true)}
                  >
                    {coverSrc && (
                      <img
                        src={coverSrc}
                        alt=""
                        width={400}
                        height={225}
                        loading="lazy"
                        decoding="async"
                        className="cinema-lib-card-img"
                      />
                    )}
                    <div className="cinema-lib-card-scrim">
                      <span className="cinema-lib-card-name">{l.name}</span>
                      <span className="cinema-lib-card-count">
                        {l.item_count} 部 · {mediaTypeLabel(l.type)}
                      </span>
                    </div>
                  </button>
                )
              })}
            </CinemaRail>
          )}

          {/* 3. 精选片单横轨 */}
          {nonEmptyCollections.length > 0 && activeCollection && !searchApplied && (
            <CinemaRail
              title="精选片单"
              belowFold
              actions={
                <div className="cinema-pill-row" role="tablist" aria-label="精选片单分类">
                  {nonEmptyCollections.map((col) => {
                    const isActive = col.id === activeCollection.id
                    return (
                      <button
                        key={col.id}
                        type="button"
                        role="tab"
                        aria-selected={isActive}
                        className={`cinema-pill${isActive ? ' is-active' : ''}`}
                        onClick={() => setActiveCollectionId(col.id)}
                      >
                        {col.name} ({col.item_count || col.items.length})
                      </button>
                    )
                  })}
                </div>
              }
            >
              {activeCollection.items.map((it) => {
                const posterSrc =
                  it.poster_url || `/Items/${encodeURIComponent(it.id)}/Images/Primary?maxWidth=360`
                const subParts = [it.year ? String(it.year) : '', mediaTypeLabel(it.type)].filter(Boolean)
                return (
                  <CinemaPosterCard
                    key={it.id}
                    title={it.title}
                    subtitle={subParts.join('  ')}
                    imageUrl={posterSrc}
                    inRail
                    rating={Number(it.community_rating || 0)}
                    onOpen={(el) => openDetailSmooth(it.id, el)}
                    onPlay={onPlayItem && it.type !== 'Series' ? () => onPlayItem(it.id) : undefined}
                  />
                )
              })}
            </CinemaRail>
          )}

          {/* 4. 全部影片 6-7 列无边框海报墙 */}
          <section ref={wallRef} className="cinema-rail-section" aria-label="全部影片">
            <div className="cinema-wall-header">
              <div className="row" style={{ gap: 10 }}>
                <h2 className="cinema-rail-title">
                  {activeLib ? activeLib.name : '全部影片'}
                </h2>
                <span className="muted" style={{ fontSize: 'var(--c-text-meta)', fontVariantNumeric: 'tabular-nums' }}>
                  {totalItems} 部
                </span>
                {activeLib && (
                  <button
                    type="button"
                    className="cinema-pill"
                    onClick={() => selectLibraryFilter('')}
                  >
                    清除筛选 ×
                  </button>
                )}
              </div>

              <form
                className="cinema-wall-filters"
                onSubmit={(e) => {
                  e.preventDefault()
                  const nextQ = search.trim()
                  setSearchApplied(nextQ)
                  setPage(1)
                  loadItems(1, pageSize, libFilter, onlyMissing, nextQ)
                }}
              >
                <input
                  type="search"
                  className="cinema-wall-search"
                  placeholder="在片库中筛选…"
                  aria-label="在片库中筛选"
                  value={search}
                  onChange={(e) => setSearch(e.target.value)}
                />
                {searchApplied && (
                  <button
                    type="button"
                    className="cinema-pill"
                    onClick={() => {
                      setSearch('')
                      setSearchApplied('')
                      setPage(1)
                      loadItems(1, pageSize, libFilter, onlyMissing, '')
                    }}
                  >
                    重置
                  </button>
                )}
                {canManageLibraries && (
                  <label className="row" style={{ gap: 6, fontSize: 'var(--c-text-meta)' }}>
                    <input
                      type="checkbox"
                      checked={onlyMissing}
                      onChange={(e) => {
                        const nextMissing = e.target.checked
                        setOnlyMissing(nextMissing)
                        setPage(1)
                        loadItems(1, pageSize, libFilter, nextMissing, searchApplied)
                      }}
                    />
                    仅看缺失
                  </label>
                )}
                <select
                  aria-label="每页显示数量"
                  value={pageSize}
                  onChange={(e) => {
                    const nextSize = parseInt(e.target.value, 10) || 24
                    setPageSize(nextSize)
                    setPage(1)
                    loadItems(1, nextSize, libFilter, onlyMissing, searchApplied)
                  }}
                  style={{ width: 92 }}
                >
                  {PAGE_SIZE_OPTIONS.map((sz) => (
                    <option key={sz} value={sz}>
                      {sz} 部/页
                    </option>
                  ))}
                </select>
              </form>
            </div>

            {itemsLoading && items.length === 0 ? (
              <div role="status" aria-label="加载中" style={{ display: 'flex', flexDirection: 'column', gap: 10 }}>
                <Skeleton style={{ width: '90%' }} />
                <Skeleton style={{ width: '82%' }} />
              </div>
            ) : items.length === 0 ? (
              <div className="cinema-empty-theater" style={{ margin: '24px auto' }}>
                <div className="cinema-empty-title">没有匹配的影片</div>
                {(libFilter || searchApplied || onlyMissing) && (
                  <button
                    type="button"
                    className="cinema-pill"
                    onClick={() => {
                      setLibFilter('')
                      setSearch('')
                      setSearchApplied('')
                      setOnlyMissing(false)
                      setPage(1)
                      loadItems(1, pageSize, '', false, '')
                    }}
                  >
                    查看全部影片
                  </button>
                )}
              </div>
            ) : (
              <>
                <div
                  className="cinema-poster-wall"
                  style={{ opacity: itemsLoading ? 0.6 : 1, transition: 'opacity 160ms ease' }}
                >
                  {items.map((it) => {
                    const posterSrc = it.has_poster
                      ? `/Items/${it.id}/Images/Primary?maxWidth=360&t=${encodeURIComponent(it.updated_at || '')}`
                      : ''
                    const firstGenre = Array.isArray(it.genres) && it.genres.length > 0 ? it.genres[0] : ''
                    const subParts = [it.year ? String(it.year) : '', firstGenre || mediaTypeLabel(it.type)].filter(Boolean)
                    const statusBadge = it.missing ? '缺失' : undefined
                    return (
                      <CinemaPosterCard
                        key={it.id}
                        title={it.title}
                        subtitle={subParts.join('  ')}
                        imageUrl={posterSrc}
                        rating={Number(it.community_rating || 0)}
                        badgeText={statusBadge}
                        onOpen={(el) => openDetailSmooth(it.id, el)}
                        onPlay={onPlayItem && !it.missing ? () => onPlayItem(it.id) : undefined}
                      />
                    )
                  })}
                </div>

                <Pagination
                  page={safePage}
                  totalPages={totalPages}
                  totalItems={totalItems}
                  pageSize={pageSize}
                  onPageChange={goToPage}
                />
              </>
            )}
          </section>
        </div>
      )}
    </div>
  )
}
