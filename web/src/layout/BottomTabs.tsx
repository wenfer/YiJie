import React from 'react'
import { TAB_ITEMS, hasUserPerm, type AdminUserInfo, type NavKey } from './nav'

interface BottomTabsProps {
  nav: NavKey
  currentUser: AdminUserInfo | null
  onNavigate: (key: NavKey) => void
}

/** 移动端底部毛玻璃 Tab 栏（<900px，CSS 控制显隐） */
export default function BottomTabs({ nav, currentUser, onNavigate }: BottomTabsProps) {
  const items = TAB_ITEMS.filter((it) => hasUserPerm(currentUser, it.requiredPerm))
  return (
    <nav className="tabbar" aria-label="底部导航">
      {items.map((it) => {
        const active = nav === it.key || (nav === 'detail' && it.key === 'libraries')
        return (
          <button
            key={it.key}
            type="button"
            className={`tab-item ${active ? 'active' : ''}`}
            aria-current={active ? 'page' : undefined}
            aria-label={it.label}
            onClick={() => onNavigate(it.key)}
          >
            <it.icon size={24} filled={active} />
            {it.shortLabel ?? it.label}
          </button>
        )
      })}
    </nav>
  )
}
