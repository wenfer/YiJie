import React from 'react'
import { TAB_ITEMS, type NavKey } from './nav'

interface BottomTabsProps {
  nav: NavKey
  onNavigate: (key: NavKey) => void
}

/** 移动端底部毛玻璃 Tab 栏（<992px，CSS 控制显隐） */
export default function BottomTabs({ nav, onNavigate }: BottomTabsProps) {
  return (
    <nav className="tabbar" aria-label="底部导航">
      {TAB_ITEMS.map((it) => {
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
            <it.icon size={24} />
            {it.shortLabel ?? it.label}
          </button>
        )
      })}
    </nav>
  )
}
