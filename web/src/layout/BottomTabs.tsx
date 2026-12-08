import React from 'react'
import {
  CINEMA_ITEMS,
  CONSOLE_TAB_ITEMS,
  canAccessConsole,
  hasUserPerm,
  isCinemaNav,
  type AdminUserInfo,
  type NavKey
} from './nav'
import { IconGear } from '../components/icons'

interface BottomTabsProps {
  nav: NavKey
  currentUser: AdminUserInfo | null
  onNavigate: (key: NavKey) => void
}

/** 移动端底部毛玻璃 Tab 栏（<900px，严格按当前模式隔离前台与控制台导航） */
export default function BottomTabs({ nav, currentUser, onNavigate }: BottomTabsProps) {
  const inCinema = isCinemaNav(nav)
  const isAdmin = canAccessConsole(currentUser)

  if (inCinema) {
    const items = CINEMA_ITEMS.filter((it) => hasUserPerm(currentUser, it.requiredPerm))
    return (
      <nav className="tabbar" aria-label="前台底部导航">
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
        {isAdmin && (
          <button
            type="button"
            className="tab-item"
            aria-label="进入控制台"
            onClick={() => onNavigate('dashboard')}
          >
            <IconGear size={24} />
            控制台
          </button>
        )}
      </nav>
    )
  }

  const items = CONSOLE_TAB_ITEMS.filter((it) => hasUserPerm(currentUser, it.requiredPerm))
  return (
    <nav className="tabbar" aria-label="控制台底部导航">
      {items.map((it) => {
        const active = nav === it.key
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
