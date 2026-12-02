import React from 'react'
import { NAV_ITEMS, type NavKey } from './nav'
import { IconLogout } from '../components/icons'

interface SidebarProps {
  nav: NavKey
  onNavigate: (key: NavKey) => void
  onLogout: () => void
}

/** 桌面左侧毛玻璃侧边栏（≥992px，CSS 控制显隐） */
export default function Sidebar({ nav, onNavigate, onLogout }: SidebarProps) {
  return (
    <aside className="sidebar glass-sidebar" aria-label="主导航">
      <div className="brand">YiJie</div>
      <nav aria-label="主导航">
        {NAV_ITEMS.filter((it) => it.key !== 'more').map((it) => {
          const active =
            nav === it.key ||
            (nav === 'detail' && it.key === 'libraries') ||
            (nav === 'more' && false)
          return (
            <button
              key={it.key}
              type="button"
              className={`nav-item ${active ? 'active' : ''}`}
              aria-current={active ? 'page' : undefined}
              onClick={() => onNavigate(it.key)}
            >
              <it.icon />
              {it.label}
            </button>
          )
        })}
      </nav>
      <div className="logout-zone">
        <button type="button" className="nav-item" onClick={onLogout}>
          <IconLogout />
          退出登录
        </button>
      </div>
    </aside>
  )
}
