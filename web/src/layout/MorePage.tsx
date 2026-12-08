import React from 'react'
import { CONSOLE_MORE_ITEMS, hasUserPerm, type AdminUserInfo, type NavKey } from './nav'
import { IconChevron, IconChevronLeft, IconLogout } from '../components/icons'
import { userRoleLabel } from '../lib/labels'

interface MorePageProps {
  currentUser: AdminUserInfo | null
  onNavigate: (key: NavKey) => void
  onLogout: () => void
}

/** 移动端控制台「更多」页：收纳次级运维导航 + 返回前台 + 退出登录 */
export default function MorePage({ currentUser, onNavigate, onLogout }: MorePageProps) {
  const consoleItems = CONSOLE_MORE_ITEMS.filter((it) => hasUserPerm(currentUser, it.requiredPerm))
  return (
    <div className="more-list page-enter">
      <h1 className="page-title" style={{ marginBottom: 4 }}>更多</h1>
      {currentUser && (
        <div className="muted" style={{ fontSize: 13, marginBottom: 10 }}>
          <strong>{currentUser.username}</strong> · {currentUser.role_name || userRoleLabel(currentUser.role_id || currentUser.role)}
        </div>
      )}
      <div className="more-group glass">
        <button
          type="button"
          className="more-item"
          onClick={() => onNavigate('libraries')}
        >
          <IconChevronLeft size={24} />
          返回前台
          <IconChevron className="more-chevron" size={16} />
        </button>
      </div>
      {consoleItems.length > 0 && (
        <div className="more-group glass">
          <div className="sidebar-section-label" style={{ paddingTop: 4 }}>控制台功能</div>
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
