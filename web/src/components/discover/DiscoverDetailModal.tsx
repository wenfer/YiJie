import React, { useCallback, useEffect, useRef, useState } from 'react'
import {
  api,
  isAbortError,
  type AutonomyMode,
  type CreateIntentPayload,
  type WorkIntent
} from '../../lib/api'
import { intentStateLabel, intentStateTagClass } from '../../lib/labels'
import {
  detailToFavoritePayload,
  resolveCardDetailTarget,
  type DiscoverCard as DiscoverCardData,
  type DiscoverDetail,
  type DiscoverDetailTarget,
  type GenreOption,
  type PersonCredit
} from '../../lib/discoverTypes'
import Modal from '../Modal'
import EmptyState from '../EmptyState'
import { Skeleton } from '../Skeleton'
import { IconBookmark, IconDiscover, IconExternalLink, IconHeart, IconPlayTriangle } from '../icons'
import DiscoverCard from './DiscoverCard'

interface DiscoverDetailModalProps {
  target: DiscoverDetailTarget | null
  canAccessLibraries: boolean
  inLibraryBadgeText?: string
  allowDismiss?: boolean
  intent?: WorkIntent
  defaultAutonomyMode?: AutonomyMode
  onClose: () => void
  onSelectTarget: (next: DiscoverDetailTarget) => void
  onSelectGenre: (genreId: string, genreName: string) => void
  onOpenLocalItem: (itemId: string) => void
  onPlayLocalItem?: (itemId: string) => void
  onDismiss?: (card: DiscoverCardData) => void
  onToggleFavorite?: (card: DiscoverCardData, nextFavorited: boolean) => Promise<boolean> | boolean | void
  onCreateIntent?: (payload: CreateIntentPayload, canonicalKey: string) => Promise<WorkIntent | null>
  onDeleteIntent?: (intentId: string) => Promise<boolean>
}

function isSafeHttpUrl(raw?: string): boolean {
  if (!raw) return false
  return /^https?:\/\//i.test(raw.trim())
}

function normalizeGenres(raw?: Array<GenreOption | string>): GenreOption[] {
  if (!Array.isArray(raw)) return []
  return raw
    .map((g) => {
      if (typeof g === 'string') {
        const clean = g.trim()
        return clean ? { id: clean, name: clean } : null
      }
      if (g && typeof g === 'object' && g.name) {
        return { id: g.id || g.name, name: g.name }
      }
      return null
    })
    .filter((x): x is GenreOption => Boolean(x))
}

function CastAvatar({ person }: { person: PersonCredit }) {
  const [failed, setFailed] = useState(false)
  useEffect(() => {
    setFailed(false)
  }, [person.avatar_url])

  const initial = (person.name || '?').trim().slice(0, 1)
  if (person.avatar_url && !failed) {
    return (
      <img
        src={person.avatar_url}
        alt={person.name}
        loading="lazy"
        className="discover-cast-avatar"
        onError={() => setFailed(true)}
      />
    )
  }
  return (
    <div className="discover-cast-avatar discover-cast-avatar-fallback" aria-hidden="true">
      {initial}
    </div>
  )
}

export default function DiscoverDetailModal({
  target,
  canAccessLibraries,
  inLibraryBadgeText = '已在库中',
  allowDismiss = true,
  intent,
  defaultAutonomyMode = 'auto',
  onClose,
  onSelectTarget,
  onSelectGenre,
  onOpenLocalItem,
  onPlayLocalItem,
  onDismiss,
  onToggleFavorite,
  onCreateIntent,
  onDeleteIntent
}: DiscoverDetailModalProps) {
  const [detail, setDetail] = useState<DiscoverDetail | null>(null)
  const [loading, setLoading] = useState(false)
  const [err, setErr] = useState('')
  const [overviewExpanded, setOverviewExpanded] = useState(false)
  const [posterFailed, setPosterFailed] = useState(false)
  const [isFavorited, setIsFavorited] = useState(false)
  const [favBusy, setFavBusy] = useState(false)
  const [autonomyMode, setAutonomyMode] = useState<AutonomyMode>(defaultAutonomyMode)
  const [targetSeason, setTargetSeason] = useState<number>(0)
  const [intentBusy, setIntentBusy] = useState(false)
  const abortRef = useRef<AbortController | null>(null)
  const bodyRef = useRef<HTMLDivElement | null>(null)

  useEffect(() => {
    setAutonomyMode(defaultAutonomyMode)
    setTargetSeason(0)
  }, [defaultAutonomyMode, target])

  const loadDetail = useCallback(async (t: DiscoverDetailTarget) => {
    abortRef.current?.abort()
    const controller = new AbortController()
    abortRef.current = controller
    setLoading(true)
    setErr('')
    setDetail(null)
    setIsFavorited(Boolean(t.fallbackCard?.favorited))
    setOverviewExpanded(false)
    setPosterFailed(false)
    try {
      const path = `/api/v1/discover/detail/${encodeURIComponent(t.provider)}/${encodeURIComponent(t.mediaType)}/${encodeURIComponent(t.id)}`
      const res = await api<DiscoverDetail>(path, { signal: controller.signal })
      if (controller.signal.aborted) return
      setDetail(res)
      setIsFavorited(Boolean(res?.favorited))
    } catch (e: any) {
      if (isAbortError(e)) return
      setErr(e?.message || '加载失败')
    } finally {
      if (abortRef.current === controller) {
        setLoading(false)
      }
    }
  }, [])

  useEffect(() => {
    if (!target) {
      abortRef.current?.abort()
      setDetail(null)
      setErr('')
      setLoading(false)
      return
    }
    loadDetail(target)
    bodyRef.current?.scrollTo({ top: 0 })
    return () => abortRef.current?.abort()
  }, [target, loadDetail])

  const modalTitle = detail?.title || target?.fallbackCard?.title || '影片详情'
  const originalTitle = detail?.original_title || target?.fallbackCard?.original_title || ''
  const modalSubtitle = originalTitle && originalTitle !== modalTitle ? originalTitle : undefined

  const genres = normalizeGenres(detail?.genres)
  const reasonText = detail?.reason || target?.reason || ''
  const directors = Array.isArray(detail?.directors) ? detail!.directors : []
  const cast = Array.isArray(detail?.cast) ? detail!.cast : []
  const similar = Array.isArray(detail?.similar) ? detail!.similar : []

  const tmdbRating = Number(detail?.ratings?.tmdb || 0)
  const doubanRating = Number(detail?.ratings?.douban || 0)
  const localMatch = detail?.local_match
  const inLibrary = Boolean(localMatch?.in_library)
  const playableItemId = intent?.projected_item_id || (inLibrary ? localMatch?.item_id : '') || ''
  const canJumpLocal = Boolean(canAccessLibraries && playableItemId)
  const canPlayNow = Boolean(playableItemId && onPlayLocalItem)

  const heroBgUrl = detail?.backdrop_url || detail?.poster_url || ''
  const isPosterBgFallback = !detail?.backdrop_url && Boolean(detail?.poster_url)
  const overview = (detail?.overview || '').trim()
  const isLongOverview = overview.length > 140

  const externalUrls = detail?.external_urls || {}
  const extLinks = [
    { key: 'tmdb', label: 'TMDB', url: externalUrls.tmdb },
    { key: 'douban', label: '豆瓣', url: externalUrls.douban },
    { key: 'imdb', label: 'IMDb', url: externalUrls.imdb }
  ].filter((x) => isSafeHttpUrl(x.url))

  const handleDismiss = () => {
    if (!detail || !onDismiss) return
    onDismiss({
      canonical_key: detail.canonical_key,
      provider: detail.provider,
      media_type: detail.media_type,
      tmdb_id: detail.tmdb_id,
      douban_id: detail.douban_id,
      title: detail.title,
      genres: genres.map((g) => g.name)
    })
    onClose()
  }

  const handleToggleFav = async () => {
    if (!detail || !onToggleFavorite || favBusy) return
    const nextFav = !isFavorited
    setFavBusy(true)
    setIsFavorited(nextFav)
    try {
      const ok = await onToggleFavorite(detailToFavoritePayload(detail, genres), nextFav)
      if (ok === false) {
        setIsFavorited(!nextFav)
      }
    } catch {
      setIsFavorited(!nextFav)
    } finally {
      setFavBusy(false)
    }
  }

  const handleCreateIntent = async () => {
    if (!detail || !onCreateIntent || intentBusy) return
    setIntentBusy(true)
    try {
      const isSeries = detail.media_type === 'tv'
      await onCreateIntent(
        {
          title: detail.title,
          original_title: detail.original_title || undefined,
          year: detail.year || undefined,
          kind: isSeries ? 'series' : 'movie',
          tmdb_id: detail.tmdb_id || undefined,
          douban_id: detail.douban_id || undefined,
          imdb_id: detail.imdb_id || undefined,
          poster_url: detail.poster_url || undefined,
          overview: detail.overview || undefined,
          intent_type: isSeries ? 'subscribe' : 'want',
          autonomy_mode: autonomyMode,
          target_season: isSeries && targetSeason > 0 ? targetSeason : undefined,
          auto_reconcile: true
        },
        detail.canonical_key
      )
    } finally {
      setIntentBusy(false)
    }
  }

  const handleDeleteIntent = async () => {
    if (!intent || !onDeleteIntent || intentBusy) return
    setIntentBusy(true)
    try {
      await onDeleteIntent(intent.id)
    } finally {
      setIntentBusy(false)
    }
  }

  const showFavFooterBtn = Boolean(onToggleFavorite) && (!inLibrary || isFavorited)
  const showDismissFooterBtn = allowDismiss && Boolean(onDismiss) && !inLibrary && !intent
  const showIntentControls = Boolean(onCreateIntent) && !inLibrary && !playableItemId

  return (
    <Modal
      open={Boolean(target)}
      title={modalTitle}
      subtitle={modalSubtitle}
      width="min(820px, 100%)"
      maxHeight="calc(100vh - 48px)"
      onClose={onClose}
    >
      <div ref={bodyRef} className="discover-detail-body">
        {loading ? (
          <div className="discover-detail-skeleton" role="status" aria-label="加载中">
            <div className="discover-detail-skeleton-hero">
              <div className="skeleton discover-detail-skeleton-poster" />
              <div style={{ flex: 1, minWidth: 0 }}>
                <Skeleton variant="title" style={{ width: '55%' }} />
                <Skeleton style={{ width: '80%' }} />
                <Skeleton style={{ width: '68%' }} />
                <Skeleton style={{ width: '92%' }} />
              </div>
            </div>
            <Skeleton style={{ width: '100%' }} />
            <Skeleton style={{ width: '86%' }} />
          </div>
        ) : err ? (
          <EmptyState
            title="暂时无法加载详情"
            description={err}
            actions={
              target ? (
                <button type="button" className="primary" onClick={() => loadDetail(target)}>
                  重试
                </button>
              ) : undefined
            }
          />
        ) : detail ? (
          <>
            <div className={`discover-detail-hero${heroBgUrl ? ' has-bg' : ''}`}>
              {heroBgUrl && (
                <div className="discover-detail-hero-bg" aria-hidden="true">
                  <div
                    className={`discover-detail-hero-bg-img${isPosterBgFallback ? ' is-poster-fallback' : ''}`}
                    style={{ backgroundImage: `url(${heroBgUrl})` }}
                  />
                  <div className="discover-detail-hero-scrim" />
                </div>
              )}

              <div className="discover-detail-hero-inner">
                {detail.poster_url && !posterFailed ? (
                  <img
                    src={detail.poster_url}
                    alt={detail.title}
                    className="discover-detail-poster"
                    onError={() => setPosterFailed(true)}
                  />
                ) : (
                  <div className="discover-detail-poster discover-detail-poster-empty">
                    <IconDiscover size={26} />
                    <span>{detail.title}</span>
                  </div>
                )}

                <div className="discover-detail-meta">
                  <div className="media-meta-strip">
                    <span className="tag">{detail.media_type === 'tv' ? '剧集' : '电影'}</span>
                    {detail.year ? <span>{detail.year}</span> : null}
                    {detail.release_date ? (
                      <>
                        <span className="media-meta-dot">·</span>
                        <span>{detail.release_date}</span>
                      </>
                    ) : null}
                    {detail.runtime_minutes ? (
                      <>
                        <span className="media-meta-dot">·</span>
                        <span>{detail.runtime_minutes} 分钟</span>
                      </>
                    ) : null}
                    {detail.seasons_count ? (
                      <>
                        <span className="media-meta-dot">·</span>
                        <span>共 {detail.seasons_count} 季</span>
                      </>
                    ) : null}
                    {detail.episodes_count ? (
                      <>
                        <span className="media-meta-dot">·</span>
                        <span>{detail.episodes_count} 集</span>
                      </>
                    ) : null}
                    {detail.official_rating ? (
                      <>
                        <span className="media-meta-dot">·</span>
                        <span>{detail.official_rating}</span>
                      </>
                    ) : null}
                    {intent ? (
                      <>
                        <span className={intentStateTagClass(intent.state)}>
                          {intentStateLabel(intent.state)}
                        </span>
                        {(intent.total_episodes ?? 0) > 0 && (
                          <span className="tag ok">
                            已就绪 {intent.fulfilled_episodes ?? 0}/{intent.total_episodes} 集
                          </span>
                        )}
                      </>
                    ) : inLibrary ? (
                      <span className="tag ok">{inLibraryBadgeText}</span>
                    ) : null}
                  </div>

                  {(tmdbRating > 0 || doubanRating > 0 || reasonText) && (
                    <div className="tag-group">
                      {tmdbRating > 0 && (
                        <span className="tag discover-rating-tmdb">
                          TMDB ★ {tmdbRating.toFixed(1)}
                        </span>
                      )}
                      {doubanRating > 0 && (
                        <span className="tag ok">
                          豆瓣 ★ {doubanRating.toFixed(1)}
                        </span>
                      )}
                      {reasonText && <span className="tag">{reasonText}</span>}
                    </div>
                  )}

                  {genres.length > 0 && (
                    <div className="discover-genre-pills">
                      {genres.map((g) => (
                        <button
                          key={`${g.id}-${g.name}`}
                          type="button"
                          className="discover-genre-pill"
                          onClick={() => {
                            onClose()
                            onSelectGenre(g.id, g.name)
                          }}
                        >
                          {g.name}
                        </button>
                      ))}
                    </div>
                  )}

                  {directors.length > 0 && (
                    <div className="discover-detail-directors">
                      <span className="media-info-label">导演</span>
                      <span className="media-info-val">
                        {directors.map((d) => d.name).filter(Boolean).join('、')}
                      </span>
                    </div>
                  )}
                </div>
              </div>
            </div>

            <div className="discover-detail-section">
              <h3>剧情简介</h3>
              {overview ? (
                <>
                  <p className={`media-detail-plot${!overviewExpanded && isLongOverview ? ' is-clamped' : ''}`}>
                    {overview}
                  </p>
                  {isLongOverview && (
                    <button
                      type="button"
                      className="discover-text-toggle"
                      onClick={() => setOverviewExpanded((v) => !v)}
                    >
                      {overviewExpanded ? '收起' : '展开'}
                    </button>
                  )}
                </>
              ) : (
                <p className="media-detail-plot muted">暂无简介</p>
              )}
            </div>

            {cast.length > 0 && (
              <div className="discover-detail-section">
                <h3>演职员</h3>
                <div className="discover-cast-rail">
                  {cast.slice(0, 16).map((person, idx) => (
                    <div key={`${person.name}-${idx}`} className="discover-cast-item">
                      <CastAvatar person={person} />
                      <div className="discover-cast-name" title={person.name}>{person.name}</div>
                      {(person.character || person.role) && (
                        <div className="discover-cast-role" title={person.character || person.role}>
                          {person.character || person.role}
                        </div>
                      )}
                    </div>
                  ))}
                </div>
              </div>
            )}

            {similar.length > 0 && (
              <div className="discover-detail-section">
                <h3>相似推荐</h3>
                <div className="discover-similar-rail">
                  {similar.map((card) => (
                    <DiscoverCard
                      key={card.canonical_key}
                      card={card}
                      allowDismiss={false}
                      allowFavorite={false}
                      inLibraryBadgeText={inLibraryBadgeText}
                      compact
                      onOpen={(c) => {
                        const next = resolveCardDetailTarget(c)
                        if (next) onSelectTarget(next)
                      }}
                    />
                  ))}
                </div>
              </div>
            )}

            {(showFavFooterBtn || showDismissFooterBtn || showIntentControls || Boolean(intent) || extLinks.length > 0 || canJumpLocal || canPlayNow) && (
              <div className="modal-footer discover-detail-footer">
                <div className="discover-detail-footer-left">
                  {showFavFooterBtn && (
                    <button
                      type="button"
                      className={`discover-fav-btn${isFavorited ? ' is-favorited' : ''}`}
                      disabled={favBusy}
                      aria-pressed={isFavorited}
                      onClick={handleToggleFav}
                    >
                      <IconHeart size={15} filled={isFavorited} />
                      <span>{isFavorited ? '已收藏' : '收藏'}</span>
                    </button>
                  )}
                  {showDismissFooterBtn && (
                    <button type="button" onClick={handleDismiss}>
                      不感兴趣
                    </button>
                  )}
                </div>
                <div className="discover-detail-footer-right">
                  {extLinks.map((lnk) => (
                    <a
                      key={lnk.key}
                      href={lnk.url}
                      target="_blank"
                      rel="noopener noreferrer"
                      className="discover-ext-link"
                    >
                      {lnk.label}
                      <IconExternalLink size={13} />
                    </a>
                  ))}
                  {showIntentControls && !intent && (
                    <div className="discover-intent-group">
                      {detail.media_type === 'tv' && (
                        <select
                          aria-label="目标季数"
                          value={targetSeason}
                          onChange={(e) => setTargetSeason(Number(e.target.value) || 0)}
                          className="discover-intent-mode"
                        >
                          <option value={0}>全部季</option>
                          {Array.from(
                            { length: Math.max(1, Math.min(30, detail.seasons_count || 10)) },
                            (_, idx) => idx + 1
                          ).map((sn) => (
                            <option key={sn} value={sn}>
                              第 {sn} 季
                            </option>
                          ))}
                        </select>
                      )}
                      <select
                        aria-label="入库模式"
                        value={autonomyMode}
                        onChange={(e) => setAutonomyMode(e.target.value as AutonomyMode)}
                        className="discover-intent-mode"
                      >
                        <option value="auto">自动追更</option>
                        <option value="manual">手动选源</option>
                      </select>
                      <button
                        type="button"
                        className="primary discover-intent-btn"
                        disabled={intentBusy}
                        onClick={handleCreateIntent}
                      >
                        <IconBookmark size={14} />
                        <span>
                          {intentBusy ? '提交中...' : detail.media_type === 'tv' ? '追更' : '想看'}
                        </span>
                      </button>
                    </div>
                  )}
                  {intent && !playableItemId && (
                    <div className="discover-intent-group">
                      <span className={intentStateTagClass(intent.state)}>
                        {intentStateLabel(intent.state)}
                      </span>
                      {(intent.total_episodes ?? 0) > 0 && (
                        <span className="tag ok">
                          已就绪 {intent.fulfilled_episodes ?? 0}/{intent.total_episodes} 集
                        </span>
                      )}
                      {onDeleteIntent && (
                        <button
                          type="button"
                          disabled={intentBusy}
                          onClick={handleDeleteIntent}
                        >
                          {detail.media_type === 'tv' ? '取消追更' : '取消想看'}
                        </button>
                      )}
                    </div>
                  )}
                  {canJumpLocal && playableItemId && (
                    <button
                      type="button"
                      className={canPlayNow ? undefined : 'primary'}
                      onClick={() => {
                        onClose()
                        onOpenLocalItem(playableItemId)
                      }}
                    >
                      查看详情
                    </button>
                  )}
                  {canPlayNow && playableItemId && (
                    <button
                      type="button"
                      className="primary discover-intent-btn"
                      onClick={() => {
                        onClose()
                        onPlayLocalItem?.(playableItemId)
                      }}
                    >
                      <IconPlayTriangle size={13} />
                      <span>立即播放</span>
                    </button>
                  )}
                </div>
              </div>
            )}
          </>
        ) : null}
      </div>
    </Modal>
  )
}
