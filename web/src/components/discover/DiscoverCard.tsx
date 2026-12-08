import React, { useEffect, useState } from 'react'
import type { DiscoverCard as DiscoverCardData } from '../../lib/discoverTypes'
import type { WorkIntent } from '../../lib/api'
import { intentStateLabel, intentStateTagClass } from '../../lib/labels'
import { IconBookmark, IconDiscover, IconHeart, IconNotInterested, IconPlayTriangle } from '../icons'

interface DiscoverCardProps {
  card: DiscoverCardData
  intent?: WorkIntent
  showReason?: boolean
  showMediaType?: boolean
  allowDismiss?: boolean
  allowFavorite?: boolean
  inLibraryBadgeText?: string
  compact?: boolean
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
  inLibraryBadgeText = '已在库中',
  compact = false,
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

  return (
    <article className={`poster-card discover-card${compact ? ' discover-card-compact' : ''}`}>
      <div className="poster-card-art">
        {hasPoster ? (
          <img
            src={card.poster_url}
            alt={card.title}
            loading="lazy"
            onError={() => setImgFailed(true)}
          />
        ) : (
          <div className="poster-card-placeholder">
            <IconDiscover size={26} />
            <span>{card.title}</span>
          </div>
        )}

        <div className="poster-card-badges">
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
          ) : card.in_library ? (
            <span className="tag ok">{inLibraryBadgeText}</span>
          ) : null}
        </div>

        {Number.isFinite(ratingVal) && ratingVal > 0 && (
          <span className="poster-card-rating">★ {ratingVal.toFixed(1)}</span>
        )}

        {(showPlay || showQuickIntent || showFav || showDismiss) && (
          <div className="discover-card-actions">
            {showPlay && (
              <button
                type="button"
                className="discover-card-action discover-card-play"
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
                className="discover-card-action discover-card-intent"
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
                className={`discover-card-action discover-card-fav${favorited ? ' is-favorited' : ''}`}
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
                className="discover-card-action discover-card-dismiss"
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

      <div className="poster-card-info">
        <button
          type="button"
          className="discover-card-title-btn"
          onClick={() => onOpen(card)}
          aria-label={`查看 ${card.title}`}
        >
          <span className="poster-card-title">{card.title}</span>
        </button>
        <div className="poster-card-sub">{subParts.join(' · ') || '-'}</div>
        {showReason && card.reason && (
          <div className="discover-card-reason" title={card.reason}>
            {card.reason}
          </div>
        )}
      </div>
    </article>
  )
}
