import React from 'react'
import { MORE_ITEMS, hasUserPerm, type AdminUserInfo, type NavKey } from './nav'
import { IconChevron, IconLogout } from '../components/icons'
import { userRoleLabel } from '../lib/labels'

interface MorePageProps {
  currentUser: AdminUserInfo | null
  onNavigate: (key: NavKey) => void
  onLogout: () => void
}

/** 移动端「更多」页：收纳次级导航 + 退出登录（设计方案 2.2） */
export default function MorePage({ currentUser, onNavigate, onLogout }: MorePageProps) {
  const visibleItems = MORE_ITEMS.filter((it) => hasUserPerm(currentUser, it.requiredPerm))
  const cinemaItems = visibleItems.filter((it) => it.surface === 'cinema')
  const consoleItems = visibleItems.filter((it) => it.surface !== 'cinema')
  return (
    <div className="more-list page-enter">
      <h1 className="page-title" style={{ marginBottom: 4 }}>更多</h1>
      {currentUser && (
        <div className="muted" style={{ fontSize: 13, marginBottom: 10 }}>
          <strong>{currentUser.username}</strong> · {currentUser.role_name || userRoleLabel(currentUser.role_id || currentUser.role)}
        </div>
      )}
      {cinemaItems.length > 0 && (
        <div className="more-group glass">
          <div className="sidebar-section-label is-cinema" style={{ paddingTop: 4 }}>观影面</div>
          {cinemaItems.map((it) => (
            <button
              key={it.key}
              type="button"
              className="more-item"
              onClick={() => onNavigate(it.key)}
            >
              <it.icon size={26} />
              {it.label}
              <IconChevron className="more-chevron" size={16} />
            </button>
          ))}
        </div>
      )}
      {consoleItems.length > 0 && (
        <div className="more-group glass">
          <div className="sidebar-section-label" style={{ paddingTop: 4 }}>运维面</div>
          {consoleItems.map((it) => (
            <button
              key={it.key}
              type="button"
              className="more-item"
              onClick={() => onNavigate(it.key)}
            >
              <it.icon size={26} />
              {it.label}
              <IconChevron className="more-chevron" size={16} />
            </button>
          ))}
        </div>
      )}
      <div className="more-group glass">
        <button type="button" className="more-item danger" onClick={onLogout}>
          <IconLogout size={26} />
          退出登录
        </button>
      </div>
    </div>
  )
}
