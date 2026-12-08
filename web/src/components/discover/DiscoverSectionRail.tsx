import React, { useCallback, useEffect, useRef, useState } from 'react'
import type { DiscoverCard as DiscoverCardData, DiscoverMediaTab, DiscoverSection } from '../../lib/discoverTypes'
import type { WorkIntent } from '../../lib/api'
import LoadingButton from '../LoadingButton'
import { IconChevron, IconChevronLeft } from '../icons'
import DiscoverCard from './DiscoverCard'

interface DiscoverSectionRailProps {
  section: DiscoverSection
  activeTab: DiscoverMediaTab
  refreshing?: boolean
  error?: string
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
  resolveIntent,
  onRefresh,
  onViewMore,
  onOpenCard,
  onDismissCard,
  onToggleFavorite,
  onCreateIntent,
  onPlayLocalItem
}: DiscoverSectionRailProps) {
  const railRef = useRef<HTMLDivElement | null>(null)
  const [canPrev, setCanPrev] = useState(false)
  const [canNext, setCanNext] = useState(false)

  const syncScrollButtons = useCallback(() => {
    const el = railRef.current
    if (!el) return
    setCanPrev(el.scrollLeft > 4)
    setCanNext(el.scrollLeft + el.clientWidth < el.scrollWidth - 4)
  }, [])

  useEffect(() => {
    syncScrollButtons()
    const el = railRef.current
    if (!el) return

    const onScroll = () => syncScrollButtons()
    el.addEventListener('scroll', onScroll, { passive: true })

    let ro: ResizeObserver | null = null
    if (typeof ResizeObserver !== 'undefined') {
      ro = new ResizeObserver(() => syncScrollButtons())
      ro.observe(el)
    }

    return () => {
      el.removeEventListener('scroll', onScroll)
      ro?.disconnect()
    }
  }, [section.items.length, syncScrollButtons])

  const scrollByPage = (dir: -1 | 1) => {
    const el = railRef.current
    if (!el) return
    const delta = Math.max(260, Math.floor(el.clientWidth * 0.82)) * dir
    el.scrollBy({ left: delta, behavior: 'smooth' })
  }

  const showReason = section.kind === 'for_you' || section.id === 'for_you'
  const showMediaType = activeTab === 'all' || activeTab === 'anime'

  return (
    <section className="card discover-section">
      <div className="card-header">
        <h2>{section.title}</h2>
        <div className="discover-section-actions">
          {section.refreshable && (
            <LoadingButton
              type="button"
              loading={refreshing}
              loadingText="换一批"
              onClick={() => onRefresh(section)}
            >
              换一批
            </LoadingButton>
          )}
          {section.view_more_params && (
            <button type="button" onClick={() => onViewMore(section)}>
              查看更多
            </button>
          )}
        </div>
      </div>

      {error ? (
        <div className="discover-section-err" role="alert">
          <span>{error}</span>
          <button type="button" onClick={() => onRefresh(section)}>
            重试
          </button>
        </div>
      ) : section.items.length === 0 ? (
        <div className="empty-state" style={{ padding: '16px 12px' }}>
          <div>暂无内容</div>
          {section.refreshable && (
            <div className="empty-state-actions">
              <button type="button" onClick={() => onRefresh(section)}>
                换一批
              </button>
            </div>
          )}
        </div>
      ) : (
        <div className="discover-rail-wrap">
          {canPrev && (
            <button
              type="button"
              className="discover-rail-nav prev"
              aria-label="向左滚动"
              onClick={() => scrollByPage(-1)}
            >
              <IconChevronLeft size={18} />
            </button>
          )}
          <div
            ref={railRef}
            className="discover-rail"
            style={{ opacity: refreshing ? 0.6 : 1, transition: 'opacity 0.15s ease' }}
          >
            {section.items.map((card) => (
              <DiscoverCard
                key={card.canonical_key}
                card={card}
                intent={resolveIntent?.(card)}
                showReason={showReason}
                showMediaType={showMediaType}
                onOpen={onOpenCard}
                onDismiss={(c) => onDismissCard(c, section.id)}
                onToggleFavorite={onToggleFavorite}
                onCreateIntent={onCreateIntent}
                onPlayLocalItem={onPlayLocalItem}
              />
            ))}
          </div>
          {canNext && (
            <button
              type="button"
              className="discover-rail-nav next"
              aria-label="向右滚动"
              onClick={() => scrollByPage(1)}
            >
              <IconChevron size={18} />
            </button>
          )}
        </div>
      )}
    </section>
  )
}
