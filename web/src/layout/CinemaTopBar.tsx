import React, { useEffect, useRef, useState } from 'react'
import {
  CINEMA_ITEMS,
  canAccessConsole,
  hasUserPerm,
  type AdminUserInfo,
  type NavKey
} from './nav'
import { IconChevronLeft, IconGear, IconLogout } from '../components/icons'
import { userRoleLabel } from '../lib/labels'

export type CinemaTheme = 'auto' | 'dark' | 'light'

interface CinemaTopBarProps {
  nav: NavKey
  scrolled: boolean
  isOverHero?: boolean
  currentUser: AdminUserInfo | null
  cinemaTheme: CinemaTheme
  onChangeTheme: (theme: CinemaTheme) => void
  onNavigate: (key: NavKey) => void
  onBackFromDetail?: () => void
  onOpenSearch: () => void
  onLogout: () => void
}

function SearchIcon() {
  return (
    <svg
      width="16"
      height="16"
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth="1.8"
      strokeLinecap="round"
      strokeLinejoin="round"
      aria-hidden="true"
    >
      <circle cx="11" cy="11" r="7" />
      <path d="M20 20l-3.6-3.6" />
    </svg>
  )
}

export default function CinemaTopBar({
  nav,
  scrolled,
  isOverHero = false,
  currentUser,
  cinemaTheme,
  onChangeTheme,
  onNavigate,
  onBackFromDetail,
  onOpenSearch,
  onLogout
}: CinemaTopBarProps) {
  const [menuOpen, setMenuOpen] = useState(false)
  const menuWrapRef = useRef<HTMLDivElement | null>(null)
  const avatarBtnRef = useRef<HTMLButtonElement | null>(null)
  const popoverRef = useRef<HTMLDivElement | null>(null)

  const items = CINEMA_ITEMS.filter((it) => hasUserPerm(currentUser, it.requiredPerm))
  const isAdmin = canAccessConsole(currentUser)
  const initial = (currentUser?.username || 'U').trim().charAt(0).toUpperCase() || 'U'

  useEffect(() => {
    if (!menuOpen) return
    const raf = window.requestAnimationFrame(() => {
      const first = popoverRef.current?.querySelector<HTMLButtonElement>('button:not([disabled])')
      first?.focus()
    })
    const onPointerDown = (e: MouseEvent) => {
      if (menuWrapRef.current && !menuWrapRef.current.contains(e.target as Node)) {
        setMenuOpen(false)
      }
    }
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        e.preventDefault()
        setMenuOpen(false)
        avatarBtnRef.current?.focus()
        return
      }
      if ((e.key === 'ArrowDown' || e.key === 'ArrowUp') && popoverRef.current) {
        const btns = Array.from(popoverRef.current.querySelectorAll<HTMLButtonElement>('button:not([disabled])'))
        if (btns.length === 0) return
        const idx = btns.indexOf(document.activeElement as HTMLButtonElement)
        if (idx === -1) return
        e.preventDefault()
        const nextIdx = e.key === 'ArrowDown' ? (idx + 1) % btns.length : (idx - 1 + btns.length) % btns.length
        btns[nextIdx].focus()
      }
    }
    document.addEventListener('mousedown', onPointerDown)
    window.addEventListener('keydown', onKeyDown)
    return () => {
      window.cancelAnimationFrame(raf)
      document.removeEventListener('mousedown', onPointerDown)
      window.removeEventListener('keydown', onKeyDown)
    }
  }, [menuOpen])

  const barClass = [
    'cinema-topbar',
    isOverHero ? 'is-over-hero' : 'is-solid',
    scrolled ? 'is-scrolled' : ''
  ]
    .filter(Boolean)
    .join(' ')

  return (
    <header className={barClass}>
      <div className="cinema-topbar-inner">
        <div className="cinema-topbar-left">
          {nav === 'detail' && onBackFromDetail ? (
            <button
              type="button"
              className="cinema-brand"
              aria-label="返回"
              onClick={onBackFromDetail}
            >
              <IconChevronLeft size={20} />
              <span style={{ marginLeft: 4, fontSize: 'var(--c-text-body)', fontWeight: 500 }}>返回</span>
            </button>
          ) : (
            <button
              type="button"
              className="cinema-brand"
              onClick={() => onNavigate('libraries')}
            >
              YiJie
            </button>
          )}
        </div>

        <nav className="cinema-nav" aria-label="观影导航">
          {items.map((it) => {
            const active = nav === it.key || (nav === 'detail' && it.key === 'libraries')
            return (
              <button
                key={it.key}
                type="button"
                className="cinema-nav-link"
                aria-current={active ? 'page' : undefined}
                onClick={() => onNavigate(it.key)}
              >
                {it.label}
              </button>
            )
          })}
        </nav>

        <div className="cinema-topbar-right">
          <button
            type="button"
            className="cinema-search-trigger"
            aria-label="搜索片库与发现"
            onClick={onOpenSearch}
          >
            <SearchIcon />
            <span className="cinema-search-label">搜索</span>
            <kbd className="cinema-search-kbd">/</kbd>
          </button>

          <div ref={menuWrapRef} className="cinema-account-wrap">
            <button
              ref={avatarBtnRef}
              type="button"
              className="cinema-avatar-btn"
              aria-label="账户与外观"
              aria-expanded={menuOpen}
              aria-haspopup="true"
              onClick={() => setMenuOpen((o) => !o)}
            >
              {initial}
            </button>

            {menuOpen && (
              <div ref={popoverRef} className="cinema-account-popover" role="region" aria-label="账户菜单">
                {currentUser && (
                  <div className="cinema-account-head">
                    <div className="cinema-account-name">{currentUser.username}</div>
                    <div className="cinema-account-role">
                      {currentUser.role_name ||
                        userRoleLabel(currentUser.role_id || currentUser.role)}
                    </div>
                  </div>
                )}

                <div className="cinema-theme-row">
                  <span>外观</span>
                  <div className="cinema-theme-pills" role="group" aria-label="观影外观">
                    <button
                      type="button"
                      className={`cinema-theme-pill${cinemaTheme === 'auto' ? ' active' : ''}`}
                      aria-pressed={cinemaTheme === 'auto'}
                      onClick={() => onChangeTheme('auto')}
                    >
                      自动
                    </button>
                    <button
                      type="button"
                      className={`cinema-theme-pill${cinemaTheme === 'dark' ? ' active' : ''}`}
                      aria-pressed={cinemaTheme === 'dark'}
                      onClick={() => onChangeTheme('dark')}
                    >
                      深色
                    </button>
                    <button
                      type="button"
                      className={`cinema-theme-pill${cinemaTheme === 'light' ? ' active' : ''}`}
                      aria-pressed={cinemaTheme === 'light'}
                      onClick={() => onChangeTheme('light')}
                    >
                      浅色
                    </button>
                  </div>
                </div>

                {isAdmin && (
                  <button
                    type="button"
                    className="cinema-menu-item"
                    onClick={() => {
                      setMenuOpen(false)
                      onNavigate('dashboard')
                    }}
                  >
                    <IconGear size={16} />
                    <span>进入控制台</span>
                  </button>
                )}

                <button
                  type="button"
                  className="cinema-menu-item danger"
                  onClick={() => {
                    setMenuOpen(false)
                    onLogout()
                  }}
                >
                  <IconLogout size={16} />
                  <span>退出登录</span>
                </button>
              </div>
            )}
          </div>
        </div>
      </div>
    </header>
  )
}
