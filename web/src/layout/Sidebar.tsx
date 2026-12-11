import React, { useState } from 'react'
import {
  CINEMA_ITEMS,
  CONSOLE_GROUPS,
  CONSOLE_ITEMS,
  canAccessConsole,
  hasUserPerm,
  isCinemaNav,
  type AdminUserInfo,
  type NavKey
} from './nav'
import { IconChevronLeft, IconGear, IconLogout, IconSidebarToggle } from '../components/icons'
import { formatAppVersion } from '../lib/format'
import { userRoleLabel } from '../lib/labels'

interface SidebarProps {
  nav: NavKey
  currentUser: AdminUserInfo | null
  appVersion?: string
  onNavigate: (key: NavKey) => void
  onLogout: () => void
}

const COLLAPSE_STORAGE_KEY = 'yijie_sidebar_collapsed'

/** 桌面左侧边栏：严格隔离「前台观影」与「后台控制台」两种导航模式 */
export default function Sidebar({ nav, currentUser, appVersion, onNavigate, onLogout }: SidebarProps) {
  const [collapsed, setCollapsed] = useState<boolean>(() => {
    try {
      return window.localStorage.getItem(COLLAPSE_STORAGE_KEY) === '1'
    } catch {
      return false
    }
  })

  const toggleCollapse = () => {
    setCollapsed((prev) => {
      const next = !prev
      try {
        window.localStorage.setItem(COLLAPSE_STORAGE_KEY, next ? '1' : '0')
      } catch {
        // ignore storage errors
      }
      return next
    })
  }

  const inCinema = isCinemaNav(nav)
  const isAdmin = canAccessConsole(currentUser)
  const versionLabel = formatAppVersion(appVersion)

  const cinemaItems = CINEMA_ITEMS.filter((it) => hasUserPerm(currentUser, it.requiredPerm))
  const consoleItems = CONSOLE_ITEMS.filter((it) => hasUserPerm(currentUser, it.requiredPerm))

  return (
    <aside
      className={`sidebar glass-sidebar${collapsed ? ' collapsed' : ''}${inCinema ? ' is-cinema-mode' : ' is-console-mode'}`}
      aria-label={inCinema ? '前台导航' : '控制台导航'}
    >
      <div className="sidebar-head">
        <div className="sidebar-head-top">
          <div className="brand-wrap">
            <button
              type="button"
              className="brand brand-btn"
              onClick={() => onNavigate('libraries')}
              title="返回媒体库"
            >
              YiJie
            </button>
            {!inCinema && !collapsed && <span className="sidebar-mode-badge">控制台</span>}
          </div>
          <button
            type="button"
            className="sidebar-toggle"
            aria-label={collapsed ? '展开侧边栏' : '收起侧边栏'}
            aria-expanded={!collapsed}
            title={collapsed ? '展开侧边栏' : '收起侧边栏'}
            onClick={toggleCollapse}
          >
            <IconSidebarToggle size={18} />
          </button>
        </div>

        {currentUser && (
          <div className="sidebar-account">
            <div className="sidebar-account-meta">
              <div className="sidebar-account-name">{currentUser.username}</div>
              <div className="sidebar-account-role">
                {currentUser.role_name || userRoleLabel(currentUser.role_id || currentUser.role)}
              </div>
            </div>
            <button
              type="button"
              className="sidebar-logout-btn"
              aria-label="退出登录"
              title="退出登录"
              onClick={onLogout}
            >
              <IconLogout size={17} />
            </button>
          </div>
        )}
      </div>

      {inCinema ? (
        <nav className="sidebar-nav" aria-label="前台导航">
          {cinemaItems.map((it) => {
            const active = nav === it.key || (nav === 'detail' && it.key === 'libraries')
            return (
              <button
                key={it.key}
                type="button"
                className={`nav-item ${active ? 'active' : ''}`}
                aria-current={active ? 'page' : undefined}
                title={collapsed ? it.label : undefined}
                onClick={() => onNavigate(it.key)}
              >
                <it.icon size={20} filled={active} />
                <span className="nav-item-label">{it.label}</span>
              </button>
            )
          })}
        </nav>
      ) : (
        <nav className="sidebar-nav" aria-label="控制台导航">
          {CONSOLE_GROUPS.map((grp) => {
            const groupItems = consoleItems.filter((it) => (it.group || 'console_ops') === grp.key)
            if (groupItems.length === 0) return null
            return (
              <div key={grp.key}>
                <div className="sidebar-section-label">{grp.label}</div>
                {groupItems.map((it) => {
                  const active = nav === it.key
                  return (
                    <button
                      key={it.key}
                      type="button"
                      className={`nav-item ${active ? 'active' : ''}`}
                      aria-current={active ? 'page' : undefined}
                      title={collapsed ? it.label : undefined}
                      onClick={() => onNavigate(it.key)}
                    >
                      <it.icon size={20} filled={active} />
                      <span className="nav-item-label">{it.label}</span>
                    </button>
                  )
                })}
              </div>
            )
          })}
        </nav>
      )}

      {( !inCinema || (inCinema && isAdmin) ) && (
        <div className="sidebar-footer">
          {!inCinema ? (
            <>
              <button
                type="button"
                className="sidebar-mode-btn is-back"
                title={collapsed ? (versionLabel ? `返回前台 · ${versionLabel}` : '返回前台') : undefined}
                onClick={() => onNavigate('libraries')}
              >
                <IconChevronLeft size={18} />
                <span className="nav-item-label">返回前台</span>
              </button>
              {versionLabel && (
                <div className="sidebar-version" title={`当前版本 ${versionLabel}`}>
                  {versionLabel}
                </div>
              )}
            </>
          ) : (
            <button
              type="button"
              className="sidebar-mode-btn"
              title={collapsed ? '控制台' : undefined}
              onClick={() => onNavigate('dashboard')}
            >
              <IconGear size={18} />
              <span className="nav-item-label">控制台</span>
            </button>
          )}
        </div>
      )}
    </aside>
  )
}
