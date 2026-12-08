import React, { useCallback, useEffect, useRef, useState } from 'react'
import { IconChevron, IconChevronLeft } from '../icons'

export interface CinemaRailProps {
  title: string
  actions?: React.ReactNode
  belowFold?: boolean
  ariaLabel?: string
  children: React.ReactNode
}

export default function CinemaRail({
  title,
  actions,
  belowFold = false,
  ariaLabel,
  children
}: CinemaRailProps) {
  const scrollerRef = useRef<HTMLDivElement | null>(null)
  const [canPrev, setCanPrev] = useState(false)
  const [canNext, setCanNext] = useState(false)

  const syncScrollState = useCallback(() => {
    const el = scrollerRef.current
    if (!el) return
    const maxScroll = el.scrollWidth - el.clientWidth
    setCanPrev(el.scrollLeft > 4)
    setCanNext(maxScroll > 4 && el.scrollLeft < maxScroll - 4)
  }, [])

  useEffect(() => {
    syncScrollState()
    const el = scrollerRef.current
    if (!el) return
    const ro = typeof ResizeObserver !== 'undefined' ? new ResizeObserver(syncScrollState) : null
    ro?.observe(el)
    return () => ro?.disconnect()
  }, [syncScrollState, children])

  const scrollByPage = (dir: -1 | 1) => {
    const el = scrollerRef.current
    if (!el) return
    const delta = Math.max(240, Math.round(el.clientWidth * 0.8)) * dir
    el.scrollBy({
      left: delta,
      behavior: window.matchMedia?.('(prefers-reduced-motion: reduce)').matches ? 'auto' : 'smooth'
    })
  }

  const scrollerClass = [
    'cinema-rail-scroller',
    canPrev || canNext ? 'has-mask' : '',
    canPrev ? 'more-start' : '',
    canNext ? 'more-end' : ''
  ]
    .filter(Boolean)
    .join(' ')

  return (
    <section
      className={`cinema-rail-section${belowFold ? ' is-below-fold' : ''}`}
      aria-label={ariaLabel || title}
    >
      <div className="cinema-rail-head">
        <h2 className="cinema-rail-title">{title}</h2>
        {actions && <div className="cinema-rail-actions">{actions}</div>}
      </div>

      <div className="cinema-rail-wrap">
        <button
          type="button"
          className="cinema-rail-arrow is-prev"
          aria-label={`向左浏览 ${title}`}
          disabled={!canPrev}
          onClick={() => scrollByPage(-1)}
        >
          <IconChevronLeft size={18} />
        </button>

        <div
          ref={scrollerRef}
          className={scrollerClass}
          onScroll={syncScrollState}
        >
          {children}
        </div>

        <button
          type="button"
          className="cinema-rail-arrow is-next"
          aria-label={`向右浏览 ${title}`}
          disabled={!canNext}
          onClick={() => scrollByPage(1)}
        >
          <IconChevron size={18} />
        </button>
      </div>
    </section>
  )
}
