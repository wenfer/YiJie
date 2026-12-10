import React, { useRef, useState } from 'react'
import { IconLibrary, IconPlayTriangle } from '../icons'

export interface CinemaPosterCardProps {
  title: string
  subtitle?: string
  imageUrl?: string
  variant?: 'poster' | 'resume'
  inRail?: boolean
  rating?: number
  badgeText?: string
  badgeTone?: 'default' | 'ok'
  progressPct?: number
  onOpen: (posterEl: HTMLElement | null) => void
  onPlay?: () => void
  topRightSlot?: React.ReactNode
}

export default function CinemaPosterCard({
  title,
  subtitle,
  imageUrl,
  variant = 'poster',
  inRail = false,
  rating,
  badgeText,
  badgeTone = 'default',
  progressPct,
  onOpen,
  onPlay,
  topRightSlot
}: CinemaPosterCardProps) {
  const [imgFailed, setImgFailed] = useState(false)
  const frameRef = useRef<HTMLDivElement | null>(null)

  const isResume = variant === 'resume'
  const showImage = Boolean(imageUrl && !imgFailed)
  const clampedPct =
    typeof progressPct === 'number' && progressPct > 0
      ? Math.min(100, Math.max(2, progressPct))
      : 0

  const cardClass = [
    'cinema-poster-card',
    inRail && !isResume ? 'is-rail-item' : '',
    isResume ? 'is-resume' : ''
  ]
    .filter(Boolean)
    .join(' ')

  return (
    <article className={cardClass}>
      <div className="cinema-poster-media">
        <button
          type="button"
          className="cinema-poster-trigger"
          onClick={() => onOpen(frameRef.current)}
          aria-label={isResume ? `继续观看 ${title}` : `查看 ${title}`}
        >
          <div ref={frameRef} className="cinema-poster-frame">
            {showImage ? (
              <img
                src={imageUrl}
                alt={title}
                width={isResume ? 480 : 300}
                height={isResume ? 270 : 450}
                loading="lazy"
                decoding="async"
                className="cinema-poster-img"
                onError={() => setImgFailed(true)}
              />
            ) : (
              <div className="cinema-poster-placeholder">
                <IconLibrary size={26} />
                <span>{title}</span>
              </div>
            )}

            {(badgeText || (typeof rating === 'number' && rating > 0)) && (
              <div className="cinema-poster-top-badges">
                {badgeText && (
                  <span className={`cinema-poster-badge${badgeTone === 'ok' ? ' is-ok' : ''}`}>
                    {badgeText}
                  </span>
                )}
                {typeof rating === 'number' && rating > 0 && (
                  <span className="cinema-poster-badge is-rating">{rating.toFixed(1)}</span>
                )}
              </div>
            )}

            {clampedPct > 0 && (
              <div className="cinema-progress-track" aria-hidden="true">
                <div className="cinema-progress-fill" style={{ width: `${clampedPct}%` }} />
              </div>
            )}
          </div>
        </button>

        {topRightSlot}

        {onPlay && (
          <button
            type="button"
            className="cinema-poster-play"
            aria-label={`播放 ${title}`}
            title="立即播放"
            onClick={(e) => {
              e.stopPropagation()
              onPlay()
            }}
          >
            <IconPlayTriangle size={15} />
          </button>
        )}
      </div>

      <div className="cinema-poster-meta is-clickable" onClick={() => onOpen(frameRef.current)}>
        <div className="cinema-poster-title">{title}</div>
        {subtitle && <div className="cinema-poster-sub">{subtitle}</div>}
      </div>
    </article>
  )
}
