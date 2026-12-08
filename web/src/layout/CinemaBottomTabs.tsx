import React from 'react'
import { CINEMA_ITEMS, hasUserPerm, type AdminUserInfo, type NavKey } from './nav'

interface CinemaBottomTabsProps {
  nav: NavKey
  currentUser: AdminUserInfo | null
  onNavigate: (key: NavKey) => void
}

/** 移动端底部纯观影导航栏（<900px，仅 4 项导航，不含操作类按钮） */
export default function CinemaBottomTabs({ nav, currentUser, onNavigate }: CinemaBottomTabsProps) {
  const items = CINEMA_ITEMS.filter((it) => hasUserPerm(currentUser, it.requiredPerm))

  return (
    <nav className="cinema-bottom-tabs" aria-label="观影底部导航">
      {items.map((it) => {
        const active = nav === it.key || (nav === 'detail' && it.key === 'libraries')
        return (
          <button
            key={it.key}
            type="button"
            className="cinema-tab-btn"
            aria-current={active ? 'page' : undefined}
            aria-label={it.label}
            onClick={() => onNavigate(it.key)}
          >
            <it.icon size={22} filled={active} />
            <span>{it.shortLabel ?? it.label}</span>
          </button>
        )
      })}
    </nav>
  )
}
