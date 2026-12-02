import React from 'react'

/**
 * 骨架屏（设计方案 6/7 节：渐变 shimmer 1.2s 循环）。
 * variants: text 单行文字 / title 标题 / block 卡片块
 */
export function Skeleton({
  variant = 'text',
  style
}: {
  variant?: 'text' | 'title' | 'block'
  style?: React.CSSProperties
}) {
  const cls =
    variant === 'title'
      ? 'skeleton skeleton-title'
      : variant === 'block'
        ? 'skeleton skeleton-block'
        : 'skeleton skeleton-text'
  return <div className={cls} style={style} aria-hidden="true" />
}

/** 卡片加载占位：标题 + 两行文字（用于 Suspense fallback 与页面 loading） */
export function SkeletonCard() {
  return (
    <div className="card" role="status" aria-label="加载中">
      <Skeleton variant="title" />
      <Skeleton style={{ width: '92%' }} />
      <Skeleton style={{ width: '78%' }} />
    </div>
  )
}

/** 统计格加载占位（仪表盘 grid-4） */
export function SkeletonStats({ count = 4 }: { count?: number }) {
  return (
    <div className="grid-4" role="status" aria-label="加载中">
      {Array.from({ length: count }, (_, i) => (
        <div key={i} className="stat-box">
          <Skeleton style={{ width: '60%' }} />
          <Skeleton variant="title" style={{ width: '45%', marginBottom: 0 }} />
        </div>
      ))}
    </div>
  )
}
