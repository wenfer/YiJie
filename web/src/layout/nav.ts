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
 * 双模式门户导航信息架构：
 * - 前台观影面（Cinema）：默认入口 `/libraries`，仅包含纯观影导航（媒体库、发现、收藏、电视直播）
 * - 后台控制台（Console）：`/admin/*`，仅具备管理员权限的用户可切换进入，聚焦运维与配置
 */
export type NavKey =
  | 'libraries'
  | 'discover'
  | 'favorites'
  | 'tv'
  | 'detail'
  | 'dashboard'
  | 'admin_libraries'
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

export const CONSOLE_GROUPS: Array<{ key: NavGroup; label: string }> = [
  { key: 'console_ops', label: '概览与任务' },
  { key: 'console_storage', label: '存储与插件' },
  { key: 'console_system', label: '诊断与系统' }
]

export interface NavItem {
  key: NavKey
  label: string
  /** 移动端底部 Tab 缩写，缺省用 label */
  shortLabel?: string
  title: string
  icon: (props: { size?: number; filled?: boolean }) => ReactElement
  tab?: boolean
  /** 字符串表示所需单个权限；数组表示满足任一权限即可 */
  requiredPerm?: string | string[]
  group?: NavGroup
  surface: NavSurface
}

export function hasUserPerm(
  user: { role?: string; role_id?: string; permissions?: string[] } | null | undefined,
  perm?: string | string[]
): boolean {
  if (!perm || (Array.isArray(perm) && perm.length === 0)) return true
  if (!user) return false
  if (user.role === 'admin' || user.role_id === 'admin') return true
  const perms = Array.isArray(user.permissions) ? user.permissions : []
  if (Array.isArray(perm)) {
    return perm.some((p) => perms.includes(p))
  }
  return perms.includes(perm)
}

export function canAccessConsole(
  user: { role?: string; role_id?: string; permissions?: string[] } | null | undefined
): boolean {
  return hasUserPerm(user, 'admin.access')
}

export const CINEMA_NAV_KEYS = new Set<NavKey>(['libraries', 'detail', 'discover', 'favorites', 'tv'])

export function isCinemaNav(key: NavKey): boolean {
  return CINEMA_NAV_KEYS.has(key)
}

export const NAV_ITEMS: NavItem[] = [
  // ---- 前台观影面（Cinema） ----
  { key: 'libraries', label: '片库', shortLabel: '片库', title: '片库', icon: IconLibrary, tab: true, group: 'cinema', surface: 'cinema' },
  { key: 'discover', label: '发现', title: '发现', icon: IconDiscover, tab: true, group: 'cinema', surface: 'cinema' },
  { key: 'favorites', label: '收藏', title: '收藏', icon: IconHeart, tab: true, group: 'cinema', surface: 'cinema' },
  {
    key: 'tv',
    label: '电视直播',
    shortLabel: '直播',
    title: '电视直播',
    icon: IconTV,
    tab: true,
    requiredPerm: ['media.livetv', 'admin.livetv', 'admin.access'],
    group: 'cinema',
    surface: 'cinema'
  },

  // ---- 后台控制台（Console） ----
  { key: 'dashboard', label: '仪表盘', title: '仪表盘', icon: IconGauge, tab: true, requiredPerm: 'admin.access', group: 'console_ops', surface: 'console' },
  { key: 'acquisitions', label: '入库任务', shortLabel: '入库', title: '入库任务', icon: IconInbox, tab: true, requiredPerm: 'admin.organize', group: 'console_ops', surface: 'console' },
  { key: 'organize', label: '监控与整理', shortLabel: '整理', title: '监控与整理', icon: IconOrganize, requiredPerm: 'admin.organize', group: 'console_ops', surface: 'console' },
  { key: 'admin_libraries', label: '媒体库管理', shortLabel: '媒体库', title: '媒体库管理', icon: IconLibrary, tab: true, requiredPerm: 'admin.libraries', group: 'console_storage', surface: 'console' },
  { key: 'strm', label: '网盘挂载', title: '网盘挂载', icon: IconCloud, requiredPerm: 'admin.organize', group: 'console_storage', surface: 'console' },
  { key: 'livetv', label: '电视直播源', title: '电视直播源', icon: IconTV, requiredPerm: 'admin.livetv', group: 'console_storage', surface: 'console' },
  { key: 'scraper', label: '刮削配置', title: '刮削配置', icon: IconScrape, requiredPerm: 'admin.libraries', group: 'console_storage', surface: 'console' },
  { key: 'plugins', label: '插件', title: '插件管理', icon: IconPuzzle, requiredPerm: 'admin.plugins', group: 'console_storage', surface: 'console' },
  { key: 'playback', label: '播放与诊断', shortLabel: '诊断', title: '播放与诊断', icon: IconPlay, tab: true, requiredPerm: 'admin.playback', group: 'console_system', surface: 'console' },
  { key: 'users', label: '用户与设备', title: '用户与设备', icon: IconUsers, requiredPerm: 'admin.users', group: 'console_system', surface: 'console' },
  { key: 'settings', label: '系统设置', title: '系统设置', icon: IconGear, requiredPerm: 'admin.settings', group: 'console_system', surface: 'console' },
  { key: 'more', label: '更多', title: '更多', icon: IconMore, tab: true, requiredPerm: 'admin.access', surface: 'console' }
]

export const CINEMA_ITEMS = NAV_ITEMS.filter((it) => it.surface === 'cinema')
export const CONSOLE_ITEMS = NAV_ITEMS.filter((it) => it.surface === 'console' && it.key !== 'more')
export const CONSOLE_TAB_ITEMS = NAV_ITEMS.filter((it) => it.surface === 'console' && it.tab)
export const CONSOLE_MORE_ITEMS = NAV_ITEMS.filter(
  (it) => it.surface === 'console' && !it.tab && it.key !== 'more'
)

/** detail 页归属观影面媒体库（顶部标题回退） */
export function navMeta(key: NavKey): NavItem {
  if (key === 'detail') {
    return { key: 'detail', label: '媒体详情', title: '媒体详情', icon: IconLibrary, tab: false, surface: 'cinema' }
  }
  return NAV_ITEMS.find((it) => it.key === key) || NAV_ITEMS[0]
}

const CONSOLE_ROUTE_KEYS = new Set<NavKey>(
  NAV_ITEMS.filter((it) => it.surface === 'console').map((it) => it.key)
)

const CINEMA_SIMPLE_KEYS = new Set<NavKey>(['libraries', 'discover', 'favorites', 'tv'])

export function parseLocationPath(pathname: string): { nav: NavKey; itemId: string } {
  const clean = pathname.replace(/\/+$/, '') || '/'
  if (clean === '/' || clean === '/index.html') {
    return { nav: 'libraries', itemId: '' }
  }

  // Clean Cinema detail route & legacy /admin/libraries/items/:id
  const detailMatch = clean.match(/^\/(?:admin\/)?libraries\/items\/([^/]+)$/)
  if (detailMatch?.[1]) {
    try {
      return { nav: 'detail', itemId: decodeURIComponent(detailMatch[1]) }
    } catch {
      return { nav: 'detail', itemId: detailMatch[1] }
    }
  }

  // Clean Cinema root routes (/libraries, /discover, /favorites, /tv)
  const rootMatch = clean.match(/^\/([a-z]+)$/)
  if (rootMatch?.[1]) {
    const k = rootMatch[1] as NavKey
    if (CINEMA_SIMPLE_KEYS.has(k)) {
      return { nav: k, itemId: '' }
    }
    if (rootMatch[1] === 'admin') {
      return { nav: 'dashboard', itemId: '' }
    }
  }

  // Console Media Library management (/admin/libraries)
  if (clean === '/admin/libraries') {
    return { nav: 'admin_libraries', itemId: '' }
  }

  // Console routes (/admin/<key>) + legacy /admin/discover|favorites|tv
  const adminMatch = clean.match(/^\/admin\/([a-z]+)$/)
  if (adminMatch?.[1]) {
    const k = adminMatch[1] as NavKey
    if (CONSOLE_ROUTE_KEYS.has(k) || CINEMA_SIMPLE_KEYS.has(k)) {
      return { nav: k, itemId: '' }
    }
  }

  return { nav: 'libraries', itemId: '' }
}

export function buildLocationPath(nav: NavKey, itemId = ''): string {
  if (nav === 'detail' && itemId) {
    return `/libraries/items/${encodeURIComponent(itemId)}`
  }
  if (nav === 'detail' || nav === 'libraries') {
    return '/libraries'
  }
  if (nav === 'discover' || nav === 'favorites' || nav === 'tv') {
    return `/${nav}`
  }
  if (nav === 'admin_libraries') {
    return '/admin/libraries'
  }
  return `/admin/${nav}`
}

let viewTransitionActive = false

/**
 * 渐进增强视图切换：支持 View Transitions 且未开启降低动效时平滑过渡，
 * 捕获 skipped/AbortError 拒绝并在过渡结束后清理临时 view-transition-name。
 */
export function navigateWithTransition(
  updateDOM: () => void,
  opts?: { sourceEl?: HTMLElement | null; transitionName?: string }
): void {
  const doc = document as Document & {
    startViewTransition?: (cb: () => void) => {
      ready?: Promise<void>
      updateCallbackDone?: Promise<void>
      finished?: Promise<void>
    }
  }
  const prefersReduced =
    typeof window !== 'undefined' &&
    window.matchMedia?.('(prefers-reduced-motion: reduce)').matches

  if (viewTransitionActive || typeof doc.startViewTransition !== 'function' || prefersReduced) {
    updateDOM()
    return
  }

  const el = opts?.sourceEl ?? null
  const name = opts?.transitionName ?? ''
  if (el && name) {
    el.style.viewTransitionName = name
  }

  viewTransitionActive = true
  const cleanup = () => {
    viewTransitionActive = false
    if (el && name && el.style.viewTransitionName === name) {
      el.style.viewTransitionName = ''
    }
  }

  try {
    const vt = doc.startViewTransition(() => {
      updateDOM()
    })
    vt.ready?.catch(() => {})
    vt.updateCallbackDone?.catch(() => {})
    if (vt.finished) {
      vt.finished.catch(() => {}).finally(cleanup)
    } else {
      cleanup()
    }
  } catch {
    cleanup()
    updateDOM()
  }
}
