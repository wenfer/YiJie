import type { ReactElement } from 'react'
import {
  IconGauge,
  IconLibrary,
  IconOrganize,
  IconCloud,
  IconPuzzle,
  IconPlay,
  IconUsers,
  IconGear,
  IconMore,
  IconScrape,
  IconTV
} from '../components/icons'

/**
 * 导航信息架构（与既有路由一致，设计方案 2.2 节收敛规则）。
 * tab === true 的项进入移动端底部 5 Tab；其余收进「更多」页。
 */
export type NavKey =
  | 'dashboard'
  | 'libraries'
  | 'detail'
  | 'organize'
  | 'scraper'
  | 'strm'
  | 'livetv'
  | 'plugins'
  | 'playback'
  | 'users'
  | 'settings'
  | 'more'

export interface AdminUserInfo {
  id: string
  username: string
  role?: string
  role_id?: string
  role_name?: string
  permissions?: string[]
}

export type NavGroup = 'overview' | 'media' | 'automation' | 'system'

export const NAV_GROUPS: Array<{ key: NavGroup; label: string }> = [
  { key: 'overview', label: '' },
  { key: 'media', label: '媒体与内容' },
  { key: 'automation', label: '自动化与扩展' },
  { key: 'system', label: '系统与权限' }
]

export interface NavItem {
  key: NavKey
  label: string
  /** 移动端底部 Tab 缩写（设计方案 2.2：整理、播放），缺省用 label */
  shortLabel?: string
  title: string
  icon: (props: { size?: number; filled?: boolean }) => ReactElement
  tab?: boolean
  requiredPerm?: string
  group?: NavGroup
}

export function hasUserPerm(
  user: { role?: string; role_id?: string; permissions?: string[] } | null | undefined,
  perm?: string
): boolean {
  if (!perm) return true
  if (!user) return false
  if (user.role === 'admin' || user.role_id === 'admin') return true
  return Array.isArray(user.permissions) && user.permissions.includes(perm)
}

export const NAV_ITEMS: NavItem[] = [
  { key: 'dashboard', label: '仪表盘', title: '仪表盘', icon: IconGauge, tab: true, requiredPerm: 'admin.access', group: 'overview' },
  { key: 'libraries', label: '媒体库', title: '媒体库', icon: IconLibrary, tab: true, requiredPerm: 'admin.libraries', group: 'media' },
  { key: 'scraper', label: '刮削配置', title: '刮削配置', icon: IconScrape, requiredPerm: 'admin.libraries', group: 'media' },
  { key: 'livetv', label: '电视直播', title: '电视直播', icon: IconTV, requiredPerm: 'admin.livetv', group: 'media' },
  { key: 'organize', label: '监控与整理', shortLabel: '整理', title: '监控与整理', icon: IconOrganize, tab: true, requiredPerm: 'admin.organize', group: 'automation' },
  { key: 'strm', label: '网盘与 strm', title: '网盘与 strm', icon: IconCloud, requiredPerm: 'admin.organize', group: 'automation' },
  { key: 'plugins', label: '插件', title: '插件管理', icon: IconPuzzle, requiredPerm: 'admin.plugins', group: 'automation' },
  { key: 'playback', label: '播放与转码', shortLabel: '播放', title: '播放与转码', icon: IconPlay, tab: true, requiredPerm: 'admin.playback', group: 'system' },
  { key: 'users', label: '用户与设备', title: '用户与设备', icon: IconUsers, requiredPerm: 'admin.users', group: 'system' },
  { key: 'settings', label: '系统设置', title: '系统设置', icon: IconGear, requiredPerm: 'admin.settings', group: 'system' },
  { key: 'more', label: '更多', title: '更多', icon: IconMore, tab: true }
]

/** detail 页归属媒体库（顶部标题回退） */
export function navMeta(key: NavKey): NavItem {
  if (key === 'detail') {
    return { key: 'detail', label: '媒体详情', title: '媒体详情', icon: IconLibrary, tab: false, requiredPerm: 'admin.libraries' }
  }
  return NAV_ITEMS.find((it) => it.key === key) || NAV_ITEMS[0]
}

/** 移动端底部 Tab（保持顺序：仪表盘·媒体库·整理·播放·更多） */
export const TAB_ITEMS = NAV_ITEMS.filter((it) => it.tab)

/** 「更多」页收纳项（设计方案 2.2） */
export const MORE_ITEMS = NAV_ITEMS.filter((it) => !it.tab && it.key !== 'more')

const ROUTE_KEYS = new Set<NavKey>(NAV_ITEMS.map((it) => it.key))

export function parseLocationPath(pathname: string): { nav: NavKey; itemId: string } {
  const clean = pathname.replace(/\/+$/, '') || '/'
  const detailMatch = clean.match(/^\/admin\/libraries\/items\/([^/]+)$/)
  if (detailMatch?.[1]) {
    try {
      return { nav: 'detail', itemId: decodeURIComponent(detailMatch[1]) }
    } catch {
      return { nav: 'detail', itemId: detailMatch[1] }
    }
  }
  const adminMatch = clean.match(/^\/admin\/([a-z]+)$/)
  if (adminMatch?.[1]) {
    const k = adminMatch[1] as NavKey
    if (ROUTE_KEYS.has(k)) {
      return { nav: k, itemId: '' }
    }
  }
  return { nav: 'dashboard', itemId: '' }
}

export function buildLocationPath(nav: NavKey, itemId = ''): string {
  if (nav === 'detail' && itemId) {
    return `/admin/libraries/items/${encodeURIComponent(itemId)}`
  }
  if (nav === 'detail') {
    return '/admin/libraries'
  }
  return `/admin/${nav}`
}
