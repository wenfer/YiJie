import React, { useState } from 'react'
import { NAV_GROUPS, NAV_ITEMS, hasUserPerm, type AdminUserInfo, type NavKey } from './nav'
import { IconLogout, IconSidebarToggle } from '../components/icons'
import { userRoleLabel } from '../lib/labels'

interface SidebarProps {
  nav: NavKey
  currentUser: AdminUserInfo | null
  onNavigate: (key: NavKey) => void
  onLogout: () => void
}

const COLLAPSE_STORAGE_KEY = 'yijie_sidebar_collapsed'

/** 桌面左侧边栏（支持分组、收起/展开，用户信息与退出位于顶部避免底栏被窗口遮挡） */
export default function Sidebar({ nav, currentUser, onNavigate, onLogout }: SidebarProps) {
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

  const visibleItems = NAV_ITEMS.filter(
    (it) => it.key !== 'more' && hasUserPerm(currentUser, it.requiredPerm)
  )

  return (
    <aside className={`sidebar glass-sidebar${collapsed ? ' collapsed' : ''}`} aria-label="主导航">
      <div className="sidebar-head">
        <div className="sidebar-head-top">
          <div className="brand">YiJie</div>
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

      <nav aria-label="主导航">
        {NAV_GROUPS.map((grp) => {
          const groupItems = visibleItems.filter((it) => (it.group || 'overview') === grp.key)
          if (groupItems.length === 0) return null
          return (
            <div key={grp.key}>
              {grp.label && <div className="sidebar-section-label">{grp.label}</div>}
              {groupItems.map((it) => {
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
            </div>
          )
        })}
      </nav>
    </aside>
  )
}
