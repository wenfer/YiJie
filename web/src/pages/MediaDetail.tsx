import React, { useEffect, useMemo, useRef, useState } from 'react'
import { api, getWorkDetail, isAbortError, type WorkSource } from '../lib/api'
import { formatBytes } from '../lib/format'
import { hasUserPerm, type AdminUserInfo } from '../layout/nav'
import { useToast } from '../hooks/useToast'
import { mediaTypeLabel } from '../lib/labels'
import { SkeletonCard } from '../components/Skeleton'
import { IconHeart, IconLibrary, IconMore, IconPlayTriangle } from '../components/icons'
import { formatTime } from '../components/player/playerPrefs'
import CinemaRail from '../components/cinema/CinemaRail'
import CinemaPosterCard from '../components/cinema/CinemaPosterCard'

function StarIcon() {
  return (
    <svg width="13" height="13" viewBox="0 0 24 24" fill="currentColor" aria-hidden="true">
      <polygon points="12 2.5 14.9 8.6 21.5 9.5 16.7 14.1 17.9 20.7 12 17.5 6.1 20.7 7.3 14.1 2.5 9.5 9.1 8.6 12 2.5" />
    </svg>
  )
}

interface Props {
  currentUser?: AdminUserInfo | null
  itemId: string
  onBack: (libraryId?: string) => void
  onPlayItem?: (itemId: string, opts?: { startFromZero?: boolean; sourceId?: string }) => void
  onSelectItem?: (itemId: string) => void
  onManageInConsole?: (itemId: string) => void
  refreshNonce?: number
  backLabel?: string
}

interface NormalizedSourceOption {
  id: string
  originLabel: string
  isLocal: boolean
  specLabel: string
  sizeBytes?: number
  degraded?: boolean
}

function normalizeSourceOption(src: any): NormalizedSourceOption {
  const sk = src.source_kind || (src.kind === 'local' ? 'local' : src.kind === 'live' ? 'live' : 'virtual')
  const isLocal = sk === 'local'
  let originLabel = isLocal ? '本地' : sk === 'live' ? '直播' : '云端'
  if (!isLocal && sk === 'virtual' && src.provider_id && src.provider_id !== 'virtual' && src.provider_id !== 'http') {
    originLabel = `云端 · ${src.provider_id}`
  }
  const rawRes = typeof src.resolution === 'string' ? src.resolution.trim() : ''
  const res =
    rawRes === '2160p'
      ? '4K'
      : rawRes ||
        (src.width >= 3600 || src.height >= 1800
          ? '4K'
          : src.height >= 1440
            ? '1440p'
            : src.width >= 1800 || src.height >= 900
              ? '1080p'
              : src.width >= 1200 || src.height >= 600
                ? '720p'
                : src.height > 0
                  ? `${src.height}p`
                  : '')
  const codec = src.video_codec ? String(src.video_codec).toUpperCase() : ''
  const parts = [res, src.hdr ? 'HDR' : '', codec].filter(Boolean)
  const rawLabel = typeof src.label === 'string' ? src.label.trim() : ''
  const labelDuplicatesOrigin =
    !rawLabel ||
    rawLabel.toLowerCase() === originLabel.toLowerCase() ||
    rawLabel === '本地' ||
    rawLabel === '云端' ||
    rawLabel === '直播'
  const specLabel =
    parts.join(' ') ||
    (!labelDuplicatesOrigin ? rawLabel : '') ||
    (src.container ? String(src.container).toUpperCase() : '')
  return {
    id: src.id,
    originLabel,
    isLocal,
    specLabel,
    sizeBytes: src.size_bytes,
    degraded: src.health_state === 'degraded'
  }
}

function formatSourceFilament(src: NormalizedSourceOption): string {
  const tokens: string[] = []
  const seen = new Set<string>()
  for (const raw of [src.specLabel, src.originLabel]) {
    if (!raw) continue
    for (const part of raw.split(/\s*[/·]\s*/)) {
      const clean = part.trim()
      if (!clean) continue
      const key = clean.toLowerCase()
      if (seen.has(key)) continue
      seen.add(key)
      tokens.push(clean)
    }
  }
  return tokens.join(' / ')
}

export default function MediaDetail({
  currentUser,
  itemId,
  onBack,
  onPlayItem,
  onSelectItem,
  onManageInConsole,
  refreshNonce = 0,
  backLabel = '← 返回媒体库'
}: Props) {
  const canManageLibraries = hasUserPerm(currentUser, 'admin.libraries')
  const [item, setItem] = useState<any>(null)
  const [activeSeasonNum, setActiveSeasonNum] = useState<number>(1)
  const [workSources, setWorkSources] = useState<WorkSource[]>([])
  const [selectedSourceId, setSelectedSourceId] = useState('')
  const [isFavorite, setIsFavorite] = useState(false)
  const [favBusy, setFavBusy] = useState(false)
  const [adminMenuOpen, setAdminMenuOpen] = useState(false)
  const [err, setErr] = useState('')
  const loadAbortRef = useRef<AbortController | null>(null)
  const adminMenuRef = useRef<HTMLDivElement | null>(null)
  const titleRef = useRef<HTMLHeadingElement | null>(null)
  const toast = useToast()

  const load = async () => {
    loadAbortRef.current?.abort()
    const controller = new AbortController()
    loadAbortRef.current = controller
    try {
      const d = await api(`/api/v1/items/${itemId}`, { signal: controller.signal })
      if (controller.signal.aborted) return
      setItem(d)
      if (Array.isArray(d.seasons) && d.seasons.length > 0) {
        const resSeason = d.resume_episode?.season_number
        setActiveSeasonNum(typeof resSeason === 'number' ? resSeason : d.seasons[0].season_number)
      }
      setIsFavorite(Boolean(d.user_data?.is_favorite))
      setErr('')
      if (d?.work_id) {
        getWorkDetail(d.work_id, controller.signal)
          .then((wd) => {
            if (!controller.signal.aborted) {
              setWorkSources(Array.isArray(wd?.sources) ? wd.sources : [])
            }
          })
          .catch(() => {
            if (!controller.signal.aborted) setWorkSources([])
          })
      } else {
        setWorkSources([])
      }
    } catch (e: any) {
      if (isAbortError(e)) return
      setErr(e.message)
    }
  }

  const prevItemIdRef = useRef('')

  useEffect(() => {
    if (prevItemIdRef.current !== itemId) {
      prevItemIdRef.current = itemId
      setItem(null)
    }
    setErr('')
    setAdminMenuOpen(false)
    setWorkSources([])
    setSelectedSourceId('')
    load()
    return () => loadAbortRef.current?.abort()
  }, [itemId, refreshNonce])

  useEffect(() => {
    if (!item?.id) return
    const raf = window.requestAnimationFrame(() => {
      titleRef.current?.focus({ preventScroll: true })
    })
    return () => window.cancelAnimationFrame(raf)
  }, [item?.id])

  useEffect(() => {
    if (!adminMenuOpen) return
    const onDown = (e: MouseEvent) => {
      if (adminMenuRef.current && !adminMenuRef.current.contains(e.target as Node)) {
        setAdminMenuOpen(false)
      }
    }
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') setAdminMenuOpen(false)
    }
    document.addEventListener('mousedown', onDown)
    window.addEventListener('keydown', onKey)
    return () => {
      document.removeEventListener('mousedown', onDown)
      window.removeEventListener('keydown', onKey)
    }
  }, [adminMenuOpen])

  const playableSourceOptions = useMemo<NormalizedSourceOption[]>(() => {
    const seen = new Set<string>()
    const out: NormalizedSourceOption[] = []
    for (const s of workSources) {
      if (!s?.id || s.health_state === 'unavailable' || seen.has(s.id)) continue
      seen.add(s.id)
      out.push(normalizeSourceOption(s))
    }
    const itemSources = Array.isArray(item?.sources) ? item.sources : []
    for (const s of itemSources) {
      if (!s?.id || s.missing || s.health_state === 'unavailable' || seen.has(s.id)) continue
      seen.add(s.id)
      out.push(normalizeSourceOption(s))
    }
    return out
  }, [workSources, item?.sources])

  useEffect(() => {
    if (playableSourceOptions.length === 0) {
      if (selectedSourceId) setSelectedSourceId('')
      return
    }
    if (!selectedSourceId || !playableSourceOptions.some((s) => s.id === selectedSourceId)) {
      setSelectedSourceId(playableSourceOptions[0].id)
    }
  }, [playableSourceOptions, selectedSourceId])

  const favTarget = useMemo(() => {
    if (!item) return null
    const mediaType = item.type === 'Series' || item.type === 'Episode' ? 'tv' : 'movie'
    if (item.tmdb_id) {
      return {
        provider: 'tmdb',
        external_id: String(item.tmdb_id),
        media_type: mediaType,
        canonical_key: `tmdb:${mediaType}:${item.tmdb_id}`
      }
    }
    if (item.douban_id) {
      return {
        provider: 'douban',
        external_id: String(item.douban_id),
        media_type: mediaType,
        canonical_key: `douban:${mediaType}:${item.douban_id}`
      }
    }
    return null
  }, [item])

  const toggleFavorite = async () => {
    if (!favTarget || favBusy || !item) return
    setFavBusy(true)
    try {
      if (isFavorite) {
        await api(`/api/v1/discover/favorites?canonical_key=${encodeURIComponent(favTarget.canonical_key)}`, {
          method: 'DELETE'
        })
        setIsFavorite(false)
        toast.ok('已取消收藏')
      } else {
        await api('/api/v1/discover/favorites', {
          method: 'POST',
          body: JSON.stringify({
            provider: favTarget.provider,
            external_id: favTarget.external_id,
            media_type: favTarget.media_type,
            title: item.title,
            original_title: item.original_title || '',
            year: item.year || 0,
            overview: item.overview || '',
            rating: Number(item.community_rating || 0)
          })
        })
        setIsFavorite(true)
        toast.ok('已加入收藏')
      }
    } catch (e: any) {
      toast.err(e?.message || '操作失败')
    } finally {
      setFavBusy(false)
    }
  }

  if (!item) return err ? <div className="card"><div className="alert err">{err}</div></div> : <SkeletonCard />

  const showSeason = item.type !== 'Movie' && item.type !== 'Video'
  const showEpisode = item.type === 'Episode'
  const seriesSeasons: any[] = Array.isArray(item.seasons) ? item.seasons : []
  const isSeriesPlayable = item.type === 'Series' && seriesSeasons.some((s: any) => Array.isArray(s.episodes) && s.episodes.length > 0)
  const isSinglePlayable = item.type !== 'Series' && !item.missing && Array.isArray(item.sources) && item.sources.some((s: any) => !s.missing)
  const canPlay = Boolean(onPlayItem) && !item.missing && (isSeriesPlayable || isSinglePlayable)
  const playTargetId = item.type === 'Series' ? (item.resume_episode?.id || item.id) : item.id
  const resumePosSec = item.type === 'Series' ? Number(item.resume_episode?.position_sec || 0) : Number(item.user_data?.position_sec || 0)
  const hasResumableProgress = resumePosSec >= 5
  const itemActors: any[] = Array.isArray(item.actors) ? item.actors : []
  const backdropBase = `/Items/${encodeURIComponent(itemId)}/Images/Backdrop`
  const pageBgUrl = item.has_backdrop
    ? `${backdropBase}?maxWidth=1920`
    : item.has_poster
      ? `/Items/${encodeURIComponent(itemId)}/Images/Primary?maxWidth=720`
      : ''
  const pageBgSrcSet = item.has_backdrop
    ? `${backdropBase}?maxWidth=1280 1280w, ${backdropBase}?maxWidth=1920 1920w, ${backdropBase}?maxWidth=2560 2560w`
    : undefined
  const isPosterFallback = !item.has_backdrop && Boolean(item.has_poster)
  const genreText = Array.isArray(item.genres) ? item.genres.slice(0, 3).join(' / ') : ''
  const ratingVal = Number(item.community_rating || 0)
  const activeSeasonEpisodes: any[] =
    seriesSeasons.find((s: any) => s.season_number === activeSeasonNum)?.episodes ||
    seriesSeasons[0]?.episodes ||
    []
  const hasViewerFacts =
    (Array.isArray(item.studios) && item.studios.length > 0) ||
    Boolean(item.premiere_date) ||
    (Array.isArray(item.tags) && item.tags.length > 0)

  return (
    <div className="cinema-detail-page">
      <section className="cinema-detail-hero" aria-label={item.title}>
        <div className="cinema-hero-media" aria-hidden="true">
          {pageBgUrl && (
            <img
              src={pageBgUrl}
              srcSet={pageBgSrcSet}
              sizes={item.has_backdrop ? '100vw' : undefined}
              alt=""
              width={1920}
              height={1080}
              decoding="async"
              fetchPriority="high"
              className={`cinema-hero-img${isPosterFallback ? ' is-poster-fallback' : ''}`}
            />
          )}
        </div>

        <div className="cinema-detail-hero-inner">
          <div className="cinema-detail-poster-wrap" style={{ viewTransitionName: 'cinema-poster' }}>
            {item.has_poster ? (
              <img
                src={`/Items/${encodeURIComponent(itemId)}/Images/Primary?maxWidth=480`}
                alt={item.title}
                width={300}
                height={450}
                decoding="async"
                className="cinema-detail-poster-img"
              />
            ) : (
              <div className="cinema-poster-placeholder">
                <IconLibrary size={28} />
                <span>{item.title}</span>
              </div>
            )}
          </div>

          <div className="cinema-detail-info">
            <button type="button" className="cinema-back-link" onClick={() => onBack(item.library_id)}>
              {backLabel}
            </button>

            <div className="cinema-detail-top-row">
              <div style={{ minWidth: 0 }}>
                <h1 ref={titleRef} className="cinema-hero-title" tabIndex={-1}>
                  {item.title}
                </h1>
                {item.original_title && item.original_title !== item.title && (
                  <div className="cinema-detail-orig">{item.original_title}</div>
                )}
              </div>

              {canManageLibraries && onManageInConsole && (
                <div ref={adminMenuRef} className="cinema-admin-wrap">
                  <button
                    type="button"
                    className="cinema-overflow-btn on-hero"
                    aria-label="在控制台管理"
                    aria-expanded={adminMenuOpen}
                    aria-haspopup="true"
                    onClick={() => setAdminMenuOpen((v) => !v)}
                  >
                    <IconMore size={18} />
                  </button>
                  {adminMenuOpen && (
                    <div className="cinema-admin-menu" role="menu" aria-label="控制台入口">
                      <button
                        type="button"
                        className="cinema-menu-item"
                        onClick={() => {
                          setAdminMenuOpen(false)
                          onManageInConsole(itemId)
                        }}
                      >
                        在管理台编辑此条目
                      </button>
                    </div>
                  )}
                </div>
              )}
            </div>

            <div className="cinema-hero-meta">
              {item.year ? <span>{item.year}</span> : null}
              {genreText ? <span>{genreText}</span> : null}
              {Number.isFinite(ratingVal) && ratingVal > 0 ? (
                <span className="cinema-rating-val">
                  <StarIcon />
                  <span>{ratingVal.toFixed(1)}</span>
                </span>
              ) : null}
              {item.runtime_minutes ? <span>{item.runtime_minutes} 分钟</span> : null}
              {item.official_rating ? <span>{item.official_rating}</span> : null}
              {showSeason && item.season_number ? <span>第 {item.season_number} 季</span> : null}
              {showEpisode && item.episode_number ? <span>第 {item.episode_number} 集</span> : null}
              {playableSourceOptions.length === 1 && (
                <span className="cinema-source-filament">
                  {formatSourceFilament(playableSourceOptions[0])}
                </span>
              )}
            </div>

            {item.overview && <p className="cinema-detail-plot">{item.overview}</p>}

            <div className="cinema-hero-actions" style={{ marginTop: 4 }}>
              {canPlay && (
                <button
                  type="button"
                  className="cinema-hero-cta"
                  onClick={() =>
                    onPlayItem?.(
                      playTargetId,
                      item.type !== 'Series' && selectedSourceId ? { sourceId: selectedSourceId } : undefined
                    )
                  }
                >
                  <IconPlayTriangle size={16} />
                  <span>{hasResumableProgress ? `继续播放 ${formatTime(resumePosSec)}` : '立即播放'}</span>
                </button>
              )}

              {canPlay && hasResumableProgress && (
                <button
                  type="button"
                  className="cinema-hero-secondary"
                  onClick={() =>
                    onPlayItem?.(playTargetId, {
                      startFromZero: true,
                      ...(item.type !== 'Series' && selectedSourceId ? { sourceId: selectedSourceId } : {})
                    })
                  }
                >
                  从头播放
                </button>
              )}

              {favTarget && (
                <button
                  type="button"
                  className="cinema-hero-secondary"
                  aria-pressed={isFavorite}
                  disabled={favBusy}
                  onClick={toggleFavorite}
                >
                  <IconHeart size={16} filled={isFavorite} />
                  <span>{isFavorite ? '已收藏' : '收藏'}</span>
                </button>
              )}
            </div>

            {item.type !== 'Series' && playableSourceOptions.length > 1 && (
              <div className="cinema-version-bar" role="radiogroup" aria-label="切换片源版本">
                {playableSourceOptions.map((src) => {
                  const active = selectedSourceId === src.id
                  return (
                    <button
                      key={src.id}
                      type="button"
                      role="radio"
                      aria-checked={active}
                      className={`cinema-version-chip${active ? ' is-active' : ''}`}
                      onClick={() => setSelectedSourceId(src.id)}
                    >
                      <span className="cinema-version-origin">{src.originLabel}</span>
                      {src.specLabel && src.specLabel.toLowerCase() !== src.originLabel.toLowerCase() ? (
                        <span>{src.specLabel}</span>
                      ) : null}
                      {src.sizeBytes ? (
                        <span style={{ opacity: 0.7 }}>{formatBytes(src.sizeBytes)}</span>
                      ) : null}
                    </button>
                  )
                })}
              </div>
            )}
          </div>
        </div>
      </section>

      <div className="cinema-section-stack">
        {item.type === 'Series' && seriesSeasons.length > 0 && (
          <CinemaRail
            title="分季选集"
            actions={
              <div className="cinema-pill-row" role="tablist" aria-label="选择季数">
                {seriesSeasons.map((s: any) => {
                  const isAct = activeSeasonNum === s.season_number
                  return (
                    <button
                      key={s.season_number}
                      type="button"
                      role="tab"
                      aria-selected={isAct}
                      className={`cinema-pill${isAct ? ' is-active' : ''}`}
                      onClick={() => setActiveSeasonNum(s.season_number)}
                    >
                      第 {s.season_number} 季
                    </button>
                  )
                })}
              </div>
            }
          >
            {activeSeasonEpisodes.map((ep: any) => {
              const durSec = Number(ep.runtime_ticks || 0) / 10_000_000
              const posSec = Number(ep.position_sec || 0)
              const pct = durSec > 0 && posSec > 0 ? Math.min(100, Math.round((posSec / durSec) * 100)) : 0
              const thumbUrl = ep.has_poster
                ? `/Items/${encodeURIComponent(ep.id)}/Images/Primary?maxWidth=480`
                : ''
              return (
                <CinemaPosterCard
                  key={ep.id}
                  title={`第 ${ep.episode_number} 集 · ${ep.title}`}
                  subtitle={ep.runtime_minutes ? `${ep.runtime_minutes} 分钟` : undefined}
                  imageUrl={thumbUrl}
                  variant="resume"
                  inRail
                  badgeText={ep.played ? '已看' : undefined}
                  badgeTone={ep.played ? 'ok' : 'default'}
                  progressPct={pct}
                  onOpen={() => (onPlayItem ? onPlayItem(ep.id) : onSelectItem?.(ep.id))}
                  onPlay={onPlayItem ? () => onPlayItem(ep.id) : undefined}
                />
              )
            })}
          </CinemaRail>
        )}

        {itemActors.length > 0 && (
          <CinemaRail title="演职员" belowFold>
            {itemActors.slice(0, 18).map((a: any, idx: number) => (
              <div key={`${a.name}-${idx}`} className="cinema-cast-card">
                <div className="cinema-cast-avatar" aria-hidden="true">
                  {a.thumb ? (
                    <img
                      src={a.thumb}
                      alt=""
                      width={84}
                      height={84}
                      loading="lazy"
                      decoding="async"
                      onError={(e) => {
                        e.currentTarget.style.display = 'none'
                      }}
                    />
                  ) : (
                    <span>{(a.name || '?').trim().charAt(0)}</span>
                  )}
                </div>
                <div className="cinema-cast-name" title={a.name}>
                  {a.name}
                </div>
                {a.character && (
                  <div className="cinema-cast-role" title={a.character}>
                    {a.character}
                  </div>
                )}
              </div>
            ))}
          </CinemaRail>
        )}

        {hasViewerFacts && (
          <div className="cinema-facts-strip">
            {item.premiere_date && (
              <div className="cinema-fact-item">
                <span className="cinema-fact-label">上映日期</span>
                <span className="cinema-fact-value">{item.premiere_date}</span>
              </div>
            )}
            {Array.isArray(item.studios) && item.studios.length > 0 && (
              <div className="cinema-fact-item">
                <span className="cinema-fact-label">制片厂</span>
                <span className="cinema-fact-value">{item.studios.join(' / ')}</span>
              </div>
            )}
            {Array.isArray(item.tags) && item.tags.length > 0 && (
              <div className="cinema-fact-item">
                <span className="cinema-fact-label">标签</span>
                <span className="cinema-fact-value">{item.tags.join(' / ')}</span>
              </div>
            )}
          </div>
        )}
      </div>
    </div>
  )
}
