import { useEffect, useState } from 'react'

/**
 * 监听滚动，用于顶栏 Large Title 收缩（设计方案 2.3 / 7 节）。
 * 阈值默认 8px；仅切换布尔状态，动画交由 CSS（transform/opacity）。
 */
export function useScrolled(thresholdPx = 8): boolean {
  const [scrolled, setScrolled] = useState(false)
  useEffect(() => {
    const onScroll = () => {
      const y = window.scrollY || document.documentElement.scrollTop || 0
      setScrolled(y > thresholdPx)
    }
    onScroll()
    window.addEventListener('scroll', onScroll, { passive: true })
    return () => window.removeEventListener('scroll', onScroll)
  }, [thresholdPx])
  return scrolled
}
