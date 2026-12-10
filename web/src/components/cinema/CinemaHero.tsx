import React, { useState } from 'react'
import type { CinemaSpotlightItem } from '../../lib/api'
import { formatTime } from '../player/playerPrefs'
import { IconPlayTriangle } from '../icons'

export interface CinemaHeroProps {
  items: CinemaSpotlightItem[]
  onPlay: (item: CinemaSpotlightItem) => void
  onOpenDetail: (item: CinemaSpotlightItem) => void
}

function StarIcon() {
  return (
    <svg width="13" height="13" viewBox="0 0 24 24" fill="currentColor" aria-hidden="true">
      <polygon points="12 2.5 14.9 8.6 21.5 9.5 16.7 14.1 17.9 20.7 12 17.5 6.1 20.7 7.3 14.1 2.5 9.5 9.1 8.6 12 2.5" />
    </svg>
  )
}

export default function CinemaHero({ items, onPlay, onOpenDetail }: CinemaHeroProps) {
  const [activeIndex, setActiveIndex] = useState(0)
  if (!items || items.length === 0) return null

  const safeIndex = activeIndex < items.length ? activeIndex : 0
  const current = items[safeIndex]
  const hasBackdrop = Boolean(current.has_backdrop)
  const backdropBase = `/Items/${encodeURIComponent(current.id)}/Images/Backdrop`
  const imgSrc = hasBackdrop
    ? `${backdropBase}?maxWidth=1920`
    : current.has_poster
      ? `/Items/${encodeURIComponent(current.id)}/Images/Primary?maxWidth=720`
      : ''
  const imgSrcSet = hasBackdrop
    ? `${backdropBase}?maxWidth=1280 1280w, ${backdropBase}?maxWidth=1920 1920w, ${backdropBase}?maxWidth=2560 2560w`
    : undefined

  const posSec = Math.floor((current.position_ticks || 0) / 10_000_000)
  const hasResume = posSec >= 5
  const genreText = Array.isArray(current.genres) ? current.genres.slice(0, 2).join(' / ') : ''
  const ratingVal = Number(current.community_rating || 0)
  const displayTitle = current.series_name
    ? `${current.series_name}${current.season_number && current.episode_number ? ` S${String(current.season_number).padStart(2, '0')}E${String(current.episode_number).padStart(2, '0')}` : ''}`
    : current.title

  return (
    <section className="cinema-hero" aria-label="精选推荐">
      <div className="cinema-hero-media" aria-hidden="true">
        {imgSrc && (
          <img
            key={current.id}
            src={imgSrc}
            srcSet={imgSrcSet}
            sizes={hasBackdrop ? '100vw' : undefined}
            alt=""
            width={1920}
            height={1080}
            decoding="async"
            fetchPriority="high"
            className={`cinema-hero-img${!hasBackdrop ? ' is-poster-fallback' : ''}`}
          />
        )}
      </div>

      <div className="cinema-hero-content">
        <h1 className="cinema-hero-title" tabIndex={-1}>
          {displayTitle}
        </h1>

        <div className="cinema-hero-meta">
          {current.year ? <span>{current.year}</span> : null}
          {genreText ? <span>{genreText}</span> : null}
          {Number.isFinite(ratingVal) && ratingVal > 0 ? (
            <span className="cinema-rating-val">
              <StarIcon />
              <span>{ratingVal.toFixed(1)}</span>
            </span>
          ) : null}
          {current.source_summary ? (
            <span className="cinema-source-filament">{current.source_summary}</span>
          ) : null}
        </div>

        {current.overview && <p className="cinema-hero-overview">{current.overview}</p>}

        <div className="cinema-hero-bottom">
          <div className="cinema-hero-actions">
            <button
              type="button"
              className="cinema-hero-cta"
              onClick={() => onPlay(current)}
            >
              <IconPlayTriangle size={16} />
              <span>{hasResume ? `继续观看 ${formatTime(posSec)}` : '立即播放'}</span>
            </button>
            <button
              type="button"
              className="cinema-hero-secondary"
              onClick={() => onOpenDetail(current)}
            >
              查看详情
            </button>
          </div>

          {items.length > 1 && (
            <div className="cinema-hero-dots" role="tablist" aria-label="切换精选影片">
              {items.map((it, idx) => (
                <button
                  key={it.id}
                  type="button"
                  role="tab"
                  className="cinema-hero-dot"
                  aria-selected={idx === safeIndex}
                  aria-label={`切换到 ${it.title}`}
                  onClick={() => setActiveIndex(idx)}
                />
              ))}
            </div>
          )}
        </div>
      </div>
    </section>
  )
}
