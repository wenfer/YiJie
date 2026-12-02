import React from 'react'
import { MORE_ITEMS, type NavKey } from './nav'
import { IconChevron, IconLogout } from '../components/icons'

interface MorePageProps {
  onNavigate: (key: NavKey) => void
  onLogout: () => void
}

/** 移动端「更多」页：收纳次级导航 + 退出登录（设计方案 2.2） */
export default function MorePage({ onNavigate, onLogout }: MorePageProps) {
  return (
    <div className="more-list page-enter">
      <h1 className="page-title" style={{ marginBottom: 4 }}>更多</h1>
      <div className="more-group glass">
        {MORE_ITEMS.map((it) => (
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
      <div className="more-group glass">
        <button type="button" className="more-item danger" onClick={onLogout}>
          <IconLogout size={26} />
          退出登录
        </button>
      </div>
      <p className="muted" style={{ textAlign: 'center', marginTop: 8 }}>
        YiJie 管理端 · Web 仅做管理与配置，播放请使用客户端
      </p>
    </div>
  )
}
