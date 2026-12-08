import React from 'react'
import type { DiscoverCard as DiscoverCardData, DiscoverMediaTab, DiscoverSection } from '../../lib/discoverTypes'
import type { WorkIntent } from '../../lib/api'
import LoadingButton from '../LoadingButton'
import CinemaRail from '../cinema/CinemaRail'
import DiscoverCard from './DiscoverCard'
import './discover-cinema.css'

interface DiscoverSectionRailProps {
  section: DiscoverSection
  activeTab: DiscoverMediaTab
  refreshing?: boolean
  error?: string
  belowFold?: boolean
  resolveIntent?: (card: DiscoverCardData) => WorkIntent | undefined
  onRefresh: (section: DiscoverSection) => void
  onViewMore: (section: DiscoverSection) => void
  onOpenCard: (card: DiscoverCardData) => void
  onDismissCard: (card: DiscoverCardData, sectionId: string) => void
  onToggleFavorite?: (card: DiscoverCardData) => void
  onCreateIntent?: (card: DiscoverCardData) => void
  onPlayLocalItem?: (itemId: string) => void
}

export default function DiscoverSectionRail({
  section,
  activeTab,
  refreshing = false,
  error = '',
  belowFold = false,
  resolveIntent,
  onRefresh,
  onViewMore,
  onOpenCard,
  onDismissCard,
  onToggleFavorite,
  onCreateIntent,
  onPlayLocalItem
}: DiscoverSectionRailProps) {
  const showReason = section.kind === 'for_you' || section.id === 'for_you'
  const showMediaType = activeTab === 'all' || activeTab === 'anime'

  const actions = (section.refreshable || section.view_more_params) ? (
    <>
      {section.refreshable && (
        <LoadingButton
          type="button"
          className="cinema-ghost-btn"
          loading={refreshing}
          loadingText="换一批"
          onClick={() => onRefresh(section)}
        >
          换一批
        </LoadingButton>
      )}
      {section.view_more_params && (
        <button type="button" className="cinema-ghost-btn" onClick={() => onViewMore(section)}>
          查看更多
        </button>
      )}
    </>
  ) : undefined

  if (error) {
    return (
      <section className="cinema-rail-section" aria-label={section.title}>
        <div className="cinema-rail-head">
          <h2 className="cinema-rail-title">{section.title}</h2>
          {actions && <div className="cinema-rail-actions">{actions}</div>}
        </div>
        <div className="cinema-section-err" role="alert">
          <span>{error}</span>
          <button type="button" className="cinema-ghost-btn" onClick={() => onRefresh(section)}>
            重试
          </button>
        </div>
      </section>
    )
  }

  if (section.items.length === 0) {
    return (
      <section className="cinema-rail-section" aria-label={section.title}>
        <div className="cinema-rail-head">
          <h2 className="cinema-rail-title">{section.title}</h2>
          {actions && <div className="cinema-rail-actions">{actions}</div>}
        </div>
        <div className="cinema-empty-surface empty-state">
          <div>暂无内容</div>
        </div>
      </section>
    )
  }

  return (
    <div style={{ opacity: refreshing ? 0.6 : 1, transition: 'opacity 160ms ease' }}>
      <CinemaRail title={section.title} actions={actions} belowFold={belowFold}>
        {section.items.map((card) => (
          <DiscoverCard
            key={card.canonical_key}
            card={card}
            intent={resolveIntent?.(card)}
            showReason={showReason}
            showMediaType={showMediaType}
            inRail
            onOpen={onOpenCard}
            onDismiss={(c) => onDismissCard(c, section.id)}
            onToggleFavorite={onToggleFavorite}
            onCreateIntent={onCreateIntent}
            onPlayLocalItem={onPlayLocalItem}
          />
        ))}
      </CinemaRail>
    </div>
  )
}
