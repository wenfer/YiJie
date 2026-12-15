import React, { Suspense, lazy, useCallback, useEffect, useRef, useState } from 'react'
import { api } from './lib/api'
import { ToastProvider, useToast } from './hooks/useToast'
import { ConfirmProvider } from './hooks/useConfirm'
import { useScrolled } from './hooks/useScrolled'
import Sidebar from './layout/Sidebar'
import BottomTabs from './layout/BottomTabs'
import MorePage from './layout/MorePage'
import CinemaTopBar, { type CinemaTheme } from './layout/CinemaTopBar'
import CinemaBottomTabs from './layout/CinemaBottomTabs'
import QuickSearchModal from './layout/QuickSearchModal'
import {
  buildLocationPath,
  canAccessConsole,
  hasUserPerm,
  isCinemaNav,
  navMeta,
  navigateWithTransition,
  parseLocationPath,
  type AdminUserInfo,
  type NavKey
} from './layout/nav'
import { IconChevronLeft, IconLogout } from './components/icons'
import { SkeletonCard } from './components/Skeleton'
import type { LibrariesBrowseState } from './pages/Libraries'
import type { DiscoverBrowseState, FavoritesBrowseState } from './lib/discoverTypes'

const DEFAULT_FAVORITES_BROWSE_STATE: FavoritesBrowseState = {
  mediaType: 'all',
  search: '',
  searchApplied: '',
  includeInLibrary: false,
  page: 1,
  scrollY: 0
}

const DEFAULT_DISCOVER_BROWSE_STATE: DiscoverBrowseState = {
  mediaType: 'all',
  search: '',
  searchApplied: '',
  genre: '',
  yearKey: '',
  sort: 'recommended',
  hideInLibrary: false,
  forceResultView: false,
  resultTitle: '',
  page: 1,
  scrollY: 0
}

const DEFAULT_LIBRARIES_BROWSE_STATE: LibrariesBrowseState = {
  viewMode: 'libraries',
  libFilter: '',
  page: 1,
  pageSize: 24,
  search: '',
  searchApplied: '',
  onlyMissing: false,
  itemsDisplayMode: 'poster'
}

/* ---- 页面全部懒加载（React.lazy + 代码分割，chunk 失效自动刷新恢复） ---- */
function lazyWithRetry<T extends React.ComponentType<any>>(
  factory: () => Promise<{ default: T }>
) {
  return lazy(async () => {
    const key = 'yijie_chunk_reloaded'
    try {
      const mod = await factory()
      sessionStorage.removeItem(key)
      return mod
    } catch (err) {
      if (!sessionStorage.getItem(key)) {
        sessionStorage.setItem(key, '1')
        window.location.reload()
        return new Promise<never>(() => {})
      }
      sessionStorage.removeItem(key)
      throw err
    }
  })
}

class AppErrorBoundary extends React.Component<
  { children: React.ReactNode },
  { error: Error | null }
> {
  state: { error: Error | null } = { error: null }

  static getDerivedStateFromError(error: Error) {
    return { error }
  }

  render() {
    if (this.state.error) {
      return (
        <div className="auth-wrap">
          <div className="card">
            <h2 style={{ marginTop: 0 }}>页面加载异常</h2>
            <div className="alert err">{this.state.error.message || '页面加载出错'}</div>
            <button
              type="button"
              className="primary"
              onClick={() => window.location.reload()}
            >
              刷新页面
            </button>
          </div>
        </div>
      )
    }
    return this.props.children
  }
}

class PageErrorBoundary extends React.Component<
  { children: React.ReactNode },
  { error: Error | null }
> {
  state: { error: Error | null } = { error: null }

  static getDerivedStateFromError(error: Error) {
    return { error }
  }

  render() {
    if (this.state.error) {
      return (
        <div className="card">
          <h2 style={{ marginTop: 0 }}>页面渲染异常</h2>
          <div className="alert err">{this.state.error.message || '页面显示出错'}</div>
          <div className="row" style={{ gap: 8 }}>
            <button
              type="button"
              className="primary"
              onClick={() => this.setState({ error: null })}
            >
              重试
            </button>
            <button type="button" onClick={() => window.location.reload()}>
              刷新页面
            </button>
          </div>
        </div>
      )
    }
    return this.props.children
  }
}

const SetupWizard = lazyWithRetry(() => import('./pages/SetupWizard'))
const Dashboard = lazyWithRetry(() => import('./pages/Dashboard'))
const AdminLibrariesPage = lazyWithRetry(() => import('./pages/AdminLibrariesPage'))
const Libraries = lazyWithRetry(() => import('./pages/Libraries'))
const Discover = lazyWithRetry(() => import('./pages/Discover'))
const Favorites = lazyWithRetry(() => import('./pages/Favorites'))
const MediaDetail = lazyWithRetry(() => import('./pages/MediaDetail'))
const AcquisitionsPage = lazyWithRetry(() => import('./pages/AcquisitionsPage'))
const WatchOrganize = lazyWithRetry(() => import('./pages/WatchOrganize'))
const StrmPage = lazyWithRetry(() => import('./pages/StrmPage'))
const LiveTVPage = lazyWithRetry(() => import('./pages/LiveTVPage'))
const LiveTVWatchPage = lazyWithRetry(() => import('./pages/LiveTVWatchPage'))
const PluginsPage = lazyWithRetry(() => import('./pages/PluginsPage'))
const PlaybackProbe = lazyWithRetry(() => import('./pages/PlaybackProbe'))
const UsersDevices = lazyWithRetry(() => import('./pages/UsersDevices'))
const SettingsPage = lazyWithRetry(() => import('./pages/SettingsPage'))
const TheaterPlayer = lazyWithRetry(() => import('./components/player/TheaterPlayer'))

function LoginScreen({ onAuthed }: { onAuthed: (u?: AdminUserInfo | null) => void }) {
  const [username, setUsername] = useState('')
  const [password, setPassword] = useState('')
  const [err, setErr] = useState('')
  const [busy, setBusy] = useState(false)

  const doLogin = async (e: React.FormEvent) => {
    e.preventDefault()
    setErr('')
    setBusy(true)
    try {
      const res = await api<{ user?: AdminUserInfo }>('/api/v1/auth/login', {
        method: 'POST',
        body: JSON.stringify({ username, password })
      })
      onAuthed(res?.user || null)
    } catch (e: any) {
      // 出错时保留用户输入，仅在登录卡片内提示错误
      setErr(e.message)
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className="auth-wrap page-enter">
      <h1 className="auth-brand">YiJie</h1>
      <div className="card">
        <h2 className="login-title">登录 YiJie</h2>
        {err && <div className="alert err" role="alert">{err}</div>}
        <form onSubmit={doLogin}>
          <div style={{ marginBottom: 12 }}>
            <label>
              用户名
              <input
                value={username}
                onChange={(e) => setUsername(e.target.value)}
                autoComplete="username"
                required
              />
            </label>
          </div>
          <div style={{ marginBottom: 16 }}>
            <label>
              密码
              <input
                type="password"
                value={password}
                onChange={(e) => setPassword(e.target.value)}
                autoComplete="current-password"
                required
              />
            </label>
          </div>
          <button type="submit" className="primary" style={{ width: '100%' }} disabled={busy} aria-busy={busy}>
            {busy ? '登录中…' : '登录'}
          </button>
        </form>
      </div>
    </div>
  )
}

function Shell() {
  const initialRoute = parseLocationPath(window.location.pathname)
  const [loading, setLoading] = useState(true)
  const [setupDone, setSetupDone] = useState(false)
  const [authed, setAuthed] = useState(false)
  const [currentUser, setCurrentUser] = useState<AdminUserInfo | null>(null)
  const [appVersion, setAppVersion] = useState('')
  const [nav, setNav] = useState<NavKey>(initialRoute.nav)
  const [detailItemId, setDetailItemId] = useState(initialRoute.itemId)
  const librariesBrowseRef = useRef<LibrariesBrowseState>(DEFAULT_LIBRARIES_BROWSE_STATE)
  const discoverStateRef = useRef<DiscoverBrowseState>(DEFAULT_DISCOVER_BROWSE_STATE)
  const favoritesStateRef = useRef<FavoritesBrowseState>(DEFAULT_FAVORITES_BROWSE_STATE)
  const detailOriginRef = useRef<'libraries' | 'discover' | 'favorites'>('libraries')
  const [librariesResetNonce, setLibrariesResetNonce] = useState(0)
  const [playTarget, setPlayTarget] = useState<{ itemId: string; startFromZero?: boolean; sourceId?: string } | null>(null)
  const [detailRefreshNonce, setDetailRefreshNonce] = useState(0)
  const [inspectItemId, setInspectItemId] = useState('')
  const [quickSearchOpen, setQuickSearchOpen] = useState(false)
  const [cinemaTheme, setCinemaTheme] = useState<CinemaTheme>(() => {
    try {
      const saved = window.localStorage.getItem('yijie_cinema_theme')
      if (saved === 'auto' || saved === 'light' || saved === 'dark') return saved
      return 'dark'
    } catch {
      return 'dark'
    }
  })
  const [systemPrefersLight, setSystemPrefersLight] = useState<boolean>(() => {
    try {
      return window.matchMedia?.('(prefers-color-scheme: light)').matches ?? false
    } catch {
      return false
    }
  })
  useEffect(() => {
    const mq = window.matchMedia?.('(prefers-color-scheme: light)')
    if (!mq) return
    const onChange = (e: MediaQueryListEvent) => setSystemPrefersLight(e.matches)
    mq.addEventListener?.('change', onChange)
    return () => mq.removeEventListener?.('change', onChange)
  }, [])
  const resolvedCinemaTheme = cinemaTheme === 'auto' ? (systemPrefersLight ? 'light' : 'dark') : cinemaTheme
  const scrolled = useScrolled()
  const toast = useToast()

  const handleChangeCinemaTheme = useCallback((next: CinemaTheme) => {
    setCinemaTheme(next)
    try {
      window.localStorage.setItem('yijie_cinema_theme', next)
    } catch {
      // ignore storage errors
    }
  }, [])

  const checkState = useCallback(async () => {
    setLoading(true)
    try {
      const status = await api('/api/v1/setup/status')
      setSetupDone(Boolean(status.setup_completed))
      setAppVersion(String(status?.app_version || '').trim())
      if (status.setup_completed) {
        try {
          const me = await api<AdminUserInfo>('/api/v1/auth/me')
          setCurrentUser(me || null)
          setAuthed(true)
        } catch {
          setCurrentUser(null)
          setAuthed(false)
        }
      }
    } finally {
      setLoading(false)
    }
  }, [])

  useEffect(() => {
    checkState()
  }, [checkState])

  useEffect(() => {
    const onPopState = () => {
      const next = parseLocationPath(window.location.pathname)
      setNav(next.nav)
      setDetailItemId(next.itemId)
    }
    window.addEventListener('popstate', onPopState)
    return () => window.removeEventListener('popstate', onPopState)
  }, [])

  useEffect(() => {
    if (!authed) return
    if (currentUser && !hasUserPerm(currentUser, navMeta(nav).requiredPerm)) {
      setNav('libraries')
      setDetailItemId('')
      window.history.replaceState(null, '', '/libraries')
      return
    }
    const targetPath = buildLocationPath(nav, detailItemId)
    if (window.location.pathname !== targetPath) {
      window.history.replaceState(null, '', targetPath)
    }
    document.title = `${navMeta(nav).title} · YiJie`
  }, [authed, currentUser, nav, detailItemId])

  const navigate = useCallback(
    (key: NavKey, nextItemId = '', transitionOpts?: { sourceEl?: HTMLElement | null; transitionName?: string }) => {
      const targetItemId = key === 'detail' ? nextItemId : ''
      if (key === 'libraries') {
        librariesBrowseRef.current = { ...librariesBrowseRef.current, viewMode: 'libraries' }
        setLibrariesResetNonce((n) => n + 1)
      }
      const applyUpdate = () => {
        setNav(key)
        setDetailItemId(targetItemId)
      }
      navigateWithTransition(applyUpdate, transitionOpts)
      const targetPath = buildLocationPath(key, targetItemId)
      if (window.location.pathname !== targetPath) {
        window.history.pushState(null, '', targetPath)
      }
      // 切换页面回到顶部，符合移动端页面切换直觉
      window.scrollTo({ top: 0 })
    },
    []
  )

  const backFromDetail = useCallback((libraryId?: string) => {
    if (detailOriginRef.current === 'discover' || detailOriginRef.current === 'favorites') {
      const targetNav = detailOriginRef.current
      detailOriginRef.current = 'libraries'
      setNav(targetNav)
      setDetailItemId('')
      const targetPath = buildLocationPath(targetNav)
      if (window.location.pathname !== targetPath) {
        window.history.pushState(null, '', targetPath)
      }
      return
    }
    if (librariesBrowseRef.current.viewMode !== 'items') {
      librariesBrowseRef.current = {
        ...librariesBrowseRef.current,
        viewMode: 'items',
        libFilter: libraryId || librariesBrowseRef.current.libFilter,
        page: 1
      }
    }
    setNav('libraries')
    setDetailItemId('')
    const targetPath = buildLocationPath('libraries')
    if (window.location.pathname !== targetPath) {
      window.history.pushState(null, '', targetPath)
    }
    window.scrollTo({ top: 0 })
  }, [])

  const handleBrowseStateChange = useCallback((state: LibrariesBrowseState) => {
    librariesBrowseRef.current = state
  }, [])

  const handleDiscoverStateChange = useCallback((state: DiscoverBrowseState) => {
    discoverStateRef.current = state
  }, [])

  const handleFavoritesStateChange = useCallback((state: FavoritesBrowseState) => {
    favoritesStateRef.current = state
  }, [])

  const openDiscoverWithGenre = useCallback(
    (genreId: string, genreName: string) => {
      const isAnime = genreId === 'animation'
      discoverStateRef.current = {
        ...DEFAULT_DISCOVER_BROWSE_STATE,
        mediaType: isAnime ? 'anime' : 'all',
        genre: isAnime ? '' : genreId,
        forceResultView: true,
        resultTitle: genreName
      }
      navigate('discover')
    },
    [navigate]
  )

  const openDiscoverWithQuery = useCallback(
    (query: string) => {
      const trimmed = query.trim()
      discoverStateRef.current = {
        ...DEFAULT_DISCOVER_BROWSE_STATE,
        search: trimmed,
        searchApplied: trimmed,
        forceResultView: Boolean(trimmed)
      }
      navigate('discover')
    },
    [navigate]
  )

  // Global `/` shortcut opens QuickSearchModal in Cinema mode without leaking `/` into the input
  useEffect(() => {
    if (!authed || !isCinemaNav(nav) || playTarget) return
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key !== '/' || e.metaKey || e.ctrlKey || e.altKey) return
      const target = e.target as HTMLElement | null
      if (
        target &&
        (target.tagName === 'INPUT' ||
          target.tagName === 'TEXTAREA' ||
          target.tagName === 'SELECT' ||
          target.isContentEditable)
      ) {
        return
      }
      e.preventDefault()
      e.stopPropagation()
      window.requestAnimationFrame(() => setQuickSearchOpen(true))
    }
    window.addEventListener('keydown', onKeyDown, true)
    return () => window.removeEventListener('keydown', onKeyDown, true)
  }, [authed, nav, playTarget])

  const doLogout = async () => {
    try {
      await api('/api/v1/auth/logout', { method: 'POST' })
      toast.ok('已退出登录')
    } catch (e: any) {
      toast.err(e.message)
    }
    setAuthed(false)
    setCurrentUser(null)
    setNav('libraries')
    setDetailItemId('')
    window.history.replaceState(null, '', '/libraries')
  }

  if (loading) {
    return (
      <div className="auth-wrap">
        <h1 className="auth-brand">YiJie</h1>
        <div className="card">
          <SkeletonCard />
        </div>
      </div>
    )
  }

  if (!setupDone) {
    return (
      <Suspense fallback={<SkeletonCard />}>
        <SetupWizard onDone={() => checkState()} />
      </Suspense>
    )
  }

  if (!authed) {
    return (
      <LoginScreen
        onAuthed={(u) => {
          if (u) setCurrentUser(u)
          if (u && !hasUserPerm(u, navMeta(nav).requiredPerm)) {
            setNav('libraries')
            setDetailItemId('')
            window.history.replaceState(null, '', '/libraries')
          }
          setAuthed(true)
          if (!u) checkState()
        }}
      />
    )
  }

  const meta = navMeta(nav)
  const inCinema = isCinemaNav(nav)
  const isAdmin = canAccessConsole(currentUser)

  const theaterPlayerNode = playTarget ? (
    <Suspense fallback={null}>
      <TheaterPlayer
        itemId={playTarget.itemId}
        startFromZero={playTarget.startFromZero}
        initialSourceId={playTarget.sourceId}
        onClose={() => {
          setPlayTarget(null)
          setDetailRefreshNonce((n) => n + 1)
        }}
        onItemChange={(nextId) => {
          setPlayTarget({ itemId: nextId })
        }}
      />
    </Suspense>
  ) : null

  if (inCinema) {
    return (
      <div className="app-cinema" data-cinema-theme={resolvedCinemaTheme}>
        <a href="#cinema-main" className="cinema-skip-link">
          跳到主要内容
        </a>
        <div className="cinema-scroll-sentinel" aria-hidden="true" />

        <CinemaTopBar
          nav={nav}
          scrolled={scrolled}
          isOverHero={nav === 'detail'}
          currentUser={currentUser}
          cinemaTheme={cinemaTheme}
          onChangeTheme={handleChangeCinemaTheme}
          onNavigate={navigate}
          onBackFromDetail={nav === 'detail' ? () => backFromDetail() : undefined}
          onOpenSearch={() => setQuickSearchOpen(true)}
          onLogout={doLogout}
        />

        <main id="cinema-main" className="cinema-main" tabIndex={-1}>
          <div key={nav}>
            <PageErrorBoundary key={nav}>
              <Suspense
                fallback={
                  <div className="cinema-container" style={{ paddingTop: 24 }}>
                    <SkeletonCard />
                  </div>
                }
              >
                {nav === 'libraries' && (
                  <div className="cinema-container">
                    <Libraries
                      currentUser={currentUser}
                      onSelectItem={(id: string) => {
                        detailOriginRef.current = 'libraries'
                        navigate('detail', id)
                      }}
                      onPlayItem={(id: string) => setPlayTarget({ itemId: id })}
                      onNavigate={navigate}
                      initialBrowseState={librariesBrowseRef.current}
                      resetNonce={librariesResetNonce}
                      onBrowseStateChange={handleBrowseStateChange}
                    />
                  </div>
                )}
                {nav === 'discover' && (
                  <div className="cinema-container">
                    <Discover
                      currentUser={currentUser}
                      onOpenLocalItem={(id: string) => {
                        detailOriginRef.current = 'discover'
                        navigate('detail', id)
                      }}
                      onPlayItem={(id: string) => setPlayTarget({ itemId: id })}
                      initialState={discoverStateRef.current}
                      onStateChange={handleDiscoverStateChange}
                    />
                  </div>
                )}
                {nav === 'favorites' && (
                  <div className="cinema-container">
                    <Favorites
                      currentUser={currentUser}
                      onNavigate={navigate}
                      onOpenLocalItem={(id: string) => {
                        detailOriginRef.current = 'favorites'
                        navigate('detail', id)
                      }}
                      onPlayItem={(id: string) => setPlayTarget({ itemId: id })}
                      onSelectGenreInDiscover={openDiscoverWithGenre}
                      initialState={favoritesStateRef.current}
                      onStateChange={handleFavoritesStateChange}
                    />
                  </div>
                )}
                {nav === 'tv' && (
                  <div className="cinema-container">
                    <LiveTVWatchPage />
                  </div>
                )}
                {nav === 'detail' && (
                  <div className="cinema-container">
                    <MediaDetail
                      currentUser={currentUser}
                      itemId={detailItemId}
                      onBack={backFromDetail}
                      onPlayItem={(id: string, opts?: { startFromZero?: boolean; sourceId?: string }) =>
                        setPlayTarget({ itemId: id, startFromZero: opts?.startFromZero, sourceId: opts?.sourceId })
                      }
                      onSelectItem={(id: string) => navigate('detail', id)}
                      onManageInConsole={(id: string) => {
                        setInspectItemId(id)
                        navigate('admin_libraries')
                      }}
                      refreshNonce={detailRefreshNonce}
                      backLabel={
                        detailOriginRef.current === 'discover'
                          ? '← 返回发现'
                          : detailOriginRef.current === 'favorites'
                            ? '← 返回收藏'
                            : '← 返回片库'
                      }
                    />
                  </div>
                )}
              </Suspense>
            </PageErrorBoundary>
          </div>
        </main>

        <CinemaBottomTabs nav={nav} currentUser={currentUser} onNavigate={navigate} />

        <QuickSearchModal
          open={quickSearchOpen}
          onClose={() => setQuickSearchOpen(false)}
          onSelectItem={(id) => {
            detailOriginRef.current = 'libraries'
            navigate('detail', id)
          }}
          onPlayItem={(id) => setPlayTarget({ itemId: id })}
          onSearchInDiscover={openDiscoverWithQuery}
        />

        {theaterPlayerNode}
      </div>
    )
  }

  return (
    <div className="layout">
      <Sidebar nav={nav} currentUser={currentUser} appVersion={appVersion} onNavigate={navigate} onLogout={doLogout} />
      <div style={{ flex: 1, minWidth: 0 }}>
        {/* 移动端顶部栏（<900px）：控制台模式标题、返回前台与退出登录 */}
        <header className={`mobile-topbar${scrolled ? ' scrolled' : ''}`}>
          <div className="mobile-topbar-left">
            <span className="mobile-topbar-brand">控制台</span>
            {scrolled && <span className="mobile-topbar-title">· {meta.title}</span>}
          </div>
          <div className="mobile-topbar-actions">
            {isAdmin && (
              <button
                type="button"
                className="mobile-mode-btn"
                onClick={() => navigate('libraries')}
              >
                <IconChevronLeft size={16} />
                <span>返回前台</span>
              </button>
            )}
            <button
              type="button"
              className="sidebar-logout-btn"
              aria-label="退出登录"
              title="退出登录"
              onClick={doLogout}
            >
              <IconLogout size={17} />
            </button>
          </div>
        </header>

        <main className="main">
          <div key={nav} className="page-enter">
            <PageErrorBoundary key={nav}>
              <Suspense fallback={<SkeletonCard />}>
                {nav === 'dashboard' && <Dashboard onNavigate={navigate} />}
                {nav === 'admin_libraries' && (
                  <AdminLibrariesPage
                    currentUser={currentUser}
                    onNavigate={navigate}
                    inspectItemId={inspectItemId}
                    onClearInspectItem={() => setInspectItemId('')}
                    onOpenInCinema={(libId) => {
                      librariesBrowseRef.current = {
                        ...librariesBrowseRef.current,
                        libFilter: libId,
                        page: 1
                      }
                      navigate('libraries')
                    }}
                  />
                )}
                {nav === 'acquisitions' && (
                  <AcquisitionsPage
                    onOpenLocalItem={(id: string) => {
                      detailOriginRef.current = 'libraries'
                      navigate('detail', id)
                    }}
                    onPlayItem={(id: string) => setPlayTarget({ itemId: id })}
                  />
                )}
                {nav === 'organize' && <WatchOrganize />}
                {nav === 'strm' && <StrmPage />}
                {nav === 'livetv' && <LiveTVPage />}
                {nav === 'plugins' && <PluginsPage />}
                {nav === 'playback' && <PlaybackProbe />}
                {nav === 'users' && <UsersDevices currentUserId={currentUser?.id} />}
                {nav === 'settings' && <SettingsPage currentUser={currentUser} />}
                {nav === 'more' && <MorePage currentUser={currentUser} appVersion={appVersion} onNavigate={navigate} onLogout={doLogout} />}
              </Suspense>
            </PageErrorBoundary>
          </div>
        </main>
      </div>
      <BottomTabs nav={nav} currentUser={currentUser} onNavigate={navigate} />
      {theaterPlayerNode}
    </div>
  )
}

export default function App() {
  return (
    <AppErrorBoundary>
      <ToastProvider>
        <ConfirmProvider>
          <Shell />
        </ConfirmProvider>
      </ToastProvider>
    </AppErrorBoundary>
  )
}
