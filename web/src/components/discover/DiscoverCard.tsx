import React, { useEffect, useState } from 'react'
import type { DiscoverCard as DiscoverCardData } from '../../lib/discoverTypes'
import type { WorkIntent } from '../../lib/api'
import { intentStateLabel } from '../../lib/labels'
import { IconBookmark, IconDiscover, IconHeart, IconNotInterested, IconPlayTriangle } from '../icons'
import './discover-cinema.css'

interface DiscoverCardProps {
  card: DiscoverCardData
  intent?: WorkIntent
  showReason?: boolean
  showMediaType?: boolean
  allowDismiss?: boolean
  allowFavorite?: boolean
  inLibraryBadgeText?: string
  compact?: boolean
  inRail?: boolean
  onOpen: (card: DiscoverCardData) => void
  onDismiss?: (card: DiscoverCardData) => void
  onToggleFavorite?: (card: DiscoverCardData) => void
  onCreateIntent?: (card: DiscoverCardData) => void
  onPlayLocalItem?: (itemId: string) => void
}

function itemMediaTypeLabel(t: 'movie' | 'tv'): string {
  return t === 'tv' ? '剧集' : '电影'
}

export default function DiscoverCard({
  card,
  intent,
  showReason = false,
  showMediaType = false,
  allowDismiss = true,
  allowFavorite = true,
  inLibraryBadgeText = '已入库',
  compact = false,
  inRail = false,
  onOpen,
  onDismiss,
  onToggleFavorite,
  onCreateIntent,
  onPlayLocalItem
}: DiscoverCardProps) {
  const [imgFailed, setImgFailed] = useState(false)

  useEffect(() => {
    setImgFailed(false)
  }, [card.poster_url])

  const firstGenre = Array.isArray(card.genres) && card.genres.length > 0 ? card.genres[0] : ''
  const subParts = [
    card.year ? String(card.year) : '',
    showMediaType ? itemMediaTypeLabel(card.media_type) : '',
    firstGenre
  ].filter(Boolean)

  const hasPoster = Boolean(card.poster_url) && !imgFailed
  const ratingVal = Number(card.rating)
  const favorited = Boolean(card.favorited)
  const playableItemId = intent?.projected_item_id || (card.in_library ? card.local_item_id : '') || ''
  const showPlay = Boolean(playableItemId && onPlayLocalItem)
  const showQuickIntent = !compact && !card.in_library && !intent && Boolean(onCreateIntent)
  const showDismiss = allowDismiss && Boolean(onDismiss) && !card.in_library && !intent
  const showFav = allowFavorite && Boolean(onToggleFavorite) && (!card.in_library || favorited)
  const quickIntentLabel = card.media_type === 'tv' ? '追更' : '想看'

  const statusBadgeText = intent
    ? (intent.total_episodes ?? 0) > 0
      ? `${intentStateLabel(intent.state)} ${intent.fulfilled_episodes ?? 0}/${intent.total_episodes}`
      : intentStateLabel(intent.state)
    : card.in_library
      ? inLibraryBadgeText
      : ''
  const statusIsOk = Boolean(card.in_library || intent?.state === 'fulfilled')

  const cardClass = [
    'cinema-poster-card',
    inRail && !compact ? 'is-rail-item' : '',
    compact ? 'is-compact' : ''
  ]
    .filter(Boolean)
    .join(' ')

  return (
    <article className={cardClass}>
      <div className="cinema-poster-media">
        <button
          type="button"
          className="cinema-poster-trigger"
          onClick={() => onOpen(card)}
          aria-label={`查看 ${card.title}`}
        >
          <div className="cinema-poster-frame">
            {hasPoster ? (
              <img
                src={card.poster_url}
                alt={card.title}
                width={300}
                height={450}
                loading="lazy"
                decoding="async"
                className="cinema-poster-img"
                onError={() => setImgFailed(true)}
              />
            ) : (
              <div className="cinema-poster-placeholder">
                <IconDiscover size={26} />
                <span>{card.title}</span>
              </div>
            )}

            {(statusBadgeText || (Number.isFinite(ratingVal) && ratingVal > 0)) && (
              <div className="cinema-poster-top-badges">
                {statusBadgeText && (
                  <span className={`cinema-poster-badge${statusIsOk ? ' is-ok' : ''}`}>
                    {statusBadgeText}
                  </span>
                )}
                {Number.isFinite(ratingVal) && ratingVal > 0 && (
                  <span className="cinema-poster-badge is-rating">{ratingVal.toFixed(1)}</span>
                )}
              </div>
            )}
          </div>
        </button>

        {(showPlay || showQuickIntent || showFav || showDismiss) && (
          <div className="cinema-discover-actions">
            {showPlay && (
              <button
                type="button"
                className="cinema-discover-act-btn is-play"
                aria-label={`播放 ${card.title}`}
                title="立即播放"
                onClick={(e) => {
                  e.stopPropagation()
                  onPlayLocalItem?.(playableItemId)
                }}
              >
                <IconPlayTriangle size={13} />
              </button>
            )}
            {showQuickIntent && (
              <button
                type="button"
                className="cinema-discover-act-btn"
                aria-label={quickIntentLabel}
                title={quickIntentLabel}
                onClick={(e) => {
                  e.stopPropagation()
                  onCreateIntent?.(card)
                }}
              >
                <IconBookmark size={14} />
              </button>
            )}
            {showFav && (
              <button
                type="button"
                className={`cinema-discover-act-btn${favorited ? ' is-favorited' : ''}`}
                aria-label={favorited ? '取消收藏' : '收藏'}
                aria-pressed={favorited}
                title={favorited ? '取消收藏' : '收藏'}
                onClick={(e) => {
                  e.stopPropagation()
                  onToggleFavorite?.(card)
                }}
              >
                <IconHeart size={14} filled={favorited} />
              </button>
            )}
            {showDismiss && (
              <button
                type="button"
                className="cinema-discover-act-btn"
                aria-label="不感兴趣"
                title="不感兴趣"
                onClick={(e) => {
                  e.stopPropagation()
                  onDismiss?.(card)
                }}
              >
                <IconNotInterested size={14} />
              </button>
            )}
          </div>
        )}
      </div>

      <div className="cinema-poster-meta is-clickable" onClick={() => onOpen(card)}>
        <div className="cinema-poster-title">{card.title}</div>
        {subParts.length > 0 && (
          <div className="cinema-discover-sub-row">
            {subParts.map((part, idx) => (
              <span key={`${part}-${idx}`}>{part}</span>
            ))}
          </div>
        )}
        {showReason && card.reason && (
          <div className="cinema-discover-reason" title={card.reason}>
            {card.reason}
          </div>
        )}
      </div>
    </article>
  )
}
