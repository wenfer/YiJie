import React from 'react'
import { CONSOLE_GROUPS, CONSOLE_MORE_ITEMS, hasUserPerm, type AdminUserInfo, type NavKey } from './nav'
import { IconChevron } from '../components/icons'
import { formatAppVersion } from '../lib/format'
import { userRoleLabel } from '../lib/labels'

interface MorePageProps {
  currentUser: AdminUserInfo | null
  appVersion?: string
  onNavigate: (key: NavKey) => void
  onLogout?: () => void
}

/** 移动端控制台「更多」页：按侧边栏分组展示次级运维导航（返回前台与退出登录由顶部栏常驻提供） */
export default function MorePage({ currentUser, appVersion, onNavigate }: MorePageProps) {
  const consoleItems = CONSOLE_MORE_ITEMS.filter((it) => hasUserPerm(currentUser, it.requiredPerm))
  const versionLabel = formatAppVersion(appVersion)
  return (
    <div className="more-list page-enter">
      <h1 className="page-title" style={{ marginBottom: 4 }}>更多</h1>
      {currentUser && (
        <div className="muted" style={{ fontSize: 13, marginBottom: 10 }}>
          <strong>{currentUser.username}</strong> · {currentUser.role_name || userRoleLabel(currentUser.role_id || currentUser.role)}
        </div>
      )}
      {CONSOLE_GROUPS.map((grp) => {
        const groupItems = consoleItems.filter((it) => (it.group || 'console_ops') === grp.key)
        if (groupItems.length === 0) return null
        return (
          <div key={grp.key} className="more-group glass">
            <div className="sidebar-section-label" style={{ paddingTop: 4 }}>{grp.label}</div>
            {groupItems.map((it) => (
              <button
                key={it.key}
                type="button"
                className="more-item"
                onClick={() => onNavigate(it.key)}
              >
                <it.icon size={22} />
                {it.label}
                <IconChevron className="more-chevron" size={16} />
              </button>
            ))}
          </div>
        )
      })}
      {versionLabel && (
        <div className="muted" style={{ textAlign: 'center', fontSize: 'var(--text-xs)', padding: '6px 0' }}>
          YiJie {versionLabel}
        </div>
      )}
    </div>
  )
}
