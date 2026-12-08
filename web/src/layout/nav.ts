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
  IconTV,
  IconDiscover,
  IconHeart,
  IconInbox
} from '../components/icons'

/**
 * 导航信息架构：明确隔离「观影面（Cinema）」与「运维面（Console）」。
 * tab === true 的项进入移动端底部 5 Tab；其余收进「更多」页。
 */
export type NavKey =
  | 'dashboard'
  | 'libraries'
  | 'discover'
  | 'favorites'
  | 'detail'
  | 'acquisitions'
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

export type NavSurface = 'cinema' | 'console'
export type NavGroup = 'cinema' | 'console_ops' | 'console_storage' | 'console_system'

export const NAV_GROUPS: Array<{ key: NavGroup; label: string; surface: NavSurface }> = [
  { key: 'cinema', label: '观影面', surface: 'cinema' },
  { key: 'console_ops', label: '运维面 · 调度', surface: 'console' },
  { key: 'console_storage', label: '运维面 · 存储与插件', surface: 'console' },
  { key: 'console_system', label: '运维面 · 诊断与系统', surface: 'console' }
]

export interface NavItem {
  key: NavKey
  label: string
  /** 移动端底部 Tab 缩写，缺省用 label */
  shortLabel?: string
  title: string
  icon: (props: { size?: number; filled?: boolean }) => ReactElement
  tab?: boolean
  requiredPerm?: string
  group?: NavGroup
  surface?: NavSurface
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
  // ---- 观影面（Cinema） ----
  { key: 'libraries', label: '媒体库', title: '媒体库', icon: IconLibrary, tab: true, requiredPerm: 'admin.libraries', group: 'cinema', surface: 'cinema' },
  { key: 'discover', label: '发现', title: '发现', icon: IconDiscover, tab: true, requiredPerm: 'admin.access', group: 'cinema', surface: 'cinema' },
  { key: 'favorites', label: '收藏', title: '收藏', icon: IconHeart, tab: false, requiredPerm: 'admin.access', group: 'cinema', surface: 'cinema' },
  { key: 'livetv', label: '电视直播', title: '电视直播', icon: IconTV, tab: false, requiredPerm: 'admin.livetv', group: 'cinema', surface: 'cinema' },

  // ---- 运维面（Console） ----
  { key: 'dashboard', label: '仪表盘', title: '仪表盘', icon: IconGauge, tab: true, requiredPerm: 'admin.access', group: 'console_ops', surface: 'console' },
  { key: 'acquisitions', label: '入库任务', shortLabel: '入库', title: '入库任务', icon: IconInbox, tab: false, requiredPerm: 'admin.organize', group: 'console_ops', surface: 'console' },
  { key: 'organize', label: '监控与整理', shortLabel: '整理', title: '监控与整理', icon: IconOrganize, tab: false, requiredPerm: 'admin.organize', group: 'console_ops', surface: 'console' },
  { key: 'strm', label: '虚拟挂载与网盘', title: '虚拟挂载与网盘', icon: IconCloud, requiredPerm: 'admin.organize', group: 'console_storage', surface: 'console' },
  { key: 'scraper', label: '刮削配置', title: '刮削配置', icon: IconScrape, requiredPerm: 'admin.libraries', group: 'console_storage', surface: 'console' },
  { key: 'plugins', label: '插件', title: '插件管理', icon: IconPuzzle, requiredPerm: 'admin.plugins', group: 'console_storage', surface: 'console' },
  { key: 'playback', label: '播放与诊断', shortLabel: '诊断', title: '播放与诊断', icon: IconPlay, tab: true, requiredPerm: 'admin.playback', group: 'console_system', surface: 'console' },
  { key: 'users', label: '用户与设备', title: '用户与设备', icon: IconUsers, requiredPerm: 'admin.users', group: 'console_system', surface: 'console' },
  { key: 'settings', label: '系统设置', title: '系统设置', icon: IconGear, requiredPerm: 'admin.settings', group: 'console_system', surface: 'console' },
  { key: 'more', label: '更多', title: '更多', icon: IconMore, tab: true }
]

/** detail 页归属观影面媒体库（顶部标题回退） */
export function navMeta(key: NavKey): NavItem {
  if (key === 'detail') {
    return { key: 'detail', label: '媒体详情', title: '媒体详情', icon: IconLibrary, tab: false, requiredPerm: 'admin.libraries', surface: 'cinema' }
  }
  return NAV_ITEMS.find((it) => it.key === key) || NAV_ITEMS[0]
}

/** 移动端底部 Tab（媒体库·发现·仪表盘·诊断·更多） */
export const TAB_ITEMS = NAV_ITEMS.filter((it) => it.tab)

/** 「更多」页收纳项 */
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
