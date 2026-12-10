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
import {
  createIMBindCode,
  deleteMyIMBinding,
  listMyIMBindings,
  type IMBindCode,
  type IMBinding
} from '../lib/api'
import Modal from '../components/Modal'
import LoadingButton from '../components/LoadingButton'

export type CinemaTheme = 'dark' | 'light'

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

function BotIcon() {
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
      <rect x="4" y="7" width="16" height="12" rx="3" />
      <path d="M12 7V3M9 12h.01M15 12h.01M9 15.5h6" />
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
  const [bindModalOpen, setBindModalOpen] = useState(false)
  const [myBindings, setMyBindings] = useState<IMBinding[]>([])
  const [bindCode, setBindCode] = useState<IMBindCode | null>(null)
  const [bindBusy, setBindBusy] = useState(false)
  const [bindErr, setBindErr] = useState('')
  const [copiedCode, setCopiedCode] = useState(false)
  const menuWrapRef = useRef<HTMLDivElement | null>(null)

  const openBindModal = async () => {
    setMenuOpen(false)
    setBindErr('')
    setCopiedCode(false)
    setBindModalOpen(true)
    try {
      const list = await listMyIMBindings()
      setMyBindings(list)
    } catch (e: any) {
      setBindErr(e?.message || '读取绑定记录失败')
    }
  }

  const handleGenerateBindCode = async () => {
    setBindBusy(true)
    setBindErr('')
    setCopiedCode(false)
    try {
      const bc = await createIMBindCode()
      setBindCode(bc)
    } catch (e: any) {
      setBindErr(e?.message || '生成绑定码失败')
    } finally {
      setBindBusy(false)
    }
  }

  const handleCopyBindCmd = async () => {
    if (!bindCode) return
    try {
      await navigator.clipboard.writeText(`/bind ${bindCode.code}`)
      setCopiedCode(true)
    } catch {
      setCopiedCode(false)
    }
  }

  const handleUnbindMine = async (id: string) => {
    setBindErr('')
    try {
      await deleteMyIMBinding(id)
      setMyBindings((prev) => prev.filter((item) => item.id !== id))
    } catch (e: any) {
      setBindErr(e?.message || '解绑失败')
    }
  }

  const items = CINEMA_ITEMS.filter((it) => hasUserPerm(currentUser, it.requiredPerm))
  const isAdmin = canAccessConsole(currentUser)
  const initial = (currentUser?.username || 'U').trim().charAt(0).toUpperCase() || 'U'

  useEffect(() => {
    if (!menuOpen) return
    const onPointerDown = (e: MouseEvent) => {
      if (menuWrapRef.current && !menuWrapRef.current.contains(e.target as Node)) {
        setMenuOpen(false)
      }
    }
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') setMenuOpen(false)
    }
    document.addEventListener('mousedown', onPointerDown)
    window.addEventListener('keydown', onKeyDown)
    return () => {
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
    <>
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
              <div className="cinema-account-popover" role="region" aria-label="账户菜单">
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
                  className="cinema-menu-item"
                  onClick={openBindModal}
                >
                  <BotIcon />
                  <span>机器人绑定</span>
                </button>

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

    <Modal
      open={bindModalOpen}
      title="机器人绑定"
      width="min(460px, 100%)"
      onClose={() => setBindModalOpen(false)}
    >
      <div className="config-fields" style={{ gap: 14 }}>
        {bindErr && <div className="alert err" style={{ marginBottom: 0 }}>{bindErr}</div>}

        <div className="row" style={{ justifyContent: 'space-between', alignItems: 'center', gap: 10 }}>
          <span className="muted" style={{ fontSize: 13 }}>
            向机器人私聊发送 <code>/bind 绑定码</code> 完成绑定
          </span>
          <LoadingButton
            type="button"
            className="primary"
            loading={bindBusy}
            loadingText="生成中…"
            onClick={handleGenerateBindCode}
          >
            生成绑定码
          </LoadingButton>
        </div>

        {bindCode && (
          <div className="alert" style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', gap: 12 }}>
            <div>
              <div style={{ fontSize: 12, color: 'var(--text-secondary)' }}>绑定码（5 分钟内有效）</div>
              <strong style={{ fontSize: 20, letterSpacing: 2 }}>{bindCode.code}</strong>
            </div>
            <button type="button" onClick={handleCopyBindCmd}>
              {copiedCode ? '已复制' : '复制指令'}
            </button>
          </div>
        )}

        <div>
          <div style={{ fontSize: 13, fontWeight: 600, marginBottom: 8 }}>已绑定账号</div>
          {myBindings.length === 0 ? (
            <div className="muted" style={{ fontSize: 13 }}>暂无已绑定账号</div>
          ) : (
            <div className="config-fields" style={{ gap: 8 }}>
              {myBindings.map((bd) => (
                <div
                  key={bd.id}
                  className="row"
                  style={{
                    justifyContent: 'space-between',
                    alignItems: 'center',
                    padding: '8px 10px',
                    borderRadius: 8,
                    border: '1px solid var(--border)'
                  }}
                >
                  <div>
                    <strong>{bd.bot_name || bd.platform}</strong>
                    <div className="muted" style={{ fontSize: 12 }}>
                      {bd.external_name ? `${bd.external_name} (${bd.external_user_id})` : bd.external_user_id}
                    </div>
                  </div>
                  <button type="button" className="danger" onClick={() => handleUnbindMine(bd.id)}>
                    解绑
                  </button>
                </div>
              ))}
            </div>
          )}
        </div>
      </div>
    </Modal>
    </>
  )
}
