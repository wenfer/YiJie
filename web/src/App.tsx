import React, { Suspense, lazy, useCallback, useEffect, useRef, useState } from 'react'
import { api } from './lib/api'
import { ToastProvider, useToast } from './hooks/useToast'
import { ConfirmProvider } from './hooks/useConfirm'
import { useScrolled } from './hooks/useScrolled'
import Sidebar from './layout/Sidebar'
import BottomTabs from './layout/BottomTabs'
import MorePage from './layout/MorePage'
import {
  buildLocationPath,
  canAccessConsole,
  hasUserPerm,
  isCinemaNav,
  navMeta,
  parseLocationPath,
  type AdminUserInfo,
  type NavKey
} from './layout/nav'
import { IconChevronLeft, IconGear, IconLogout } from './components/icons'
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
            <div className="alert err">{this.state.error.message || '前端渲染发生未知错误'}</div>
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
          <div className="alert err">{this.state.error.message || '当前视图发生未知错误'}</div>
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
const Libraries = lazyWithRetry(() => import('./pages/Libraries'))
const Discover = lazyWithRetry(() => import('./pages/Discover'))
const Favorites = lazyWithRetry(() => import('./pages/Favorites'))
const MediaDetail = lazyWithRetry(() => import('./pages/MediaDetail'))
const AcquisitionsPage = lazyWithRetry(() => import('./pages/AcquisitionsPage'))
const WatchOrganize = lazyWithRetry(() => import('./pages/WatchOrganize'))
const ScraperConfig = lazyWithRetry(() => import('./pages/ScraperConfig'))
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
  const [nav, setNav] = useState<NavKey>(initialRoute.nav)
  const [detailItemId, setDetailItemId] = useState(initialRoute.itemId)
  const librariesBrowseRef = useRef<LibrariesBrowseState>(DEFAULT_LIBRARIES_BROWSE_STATE)
  const discoverStateRef = useRef<DiscoverBrowseState>(DEFAULT_DISCOVER_BROWSE_STATE)
  const favoritesStateRef = useRef<FavoritesBrowseState>(DEFAULT_FAVORITES_BROWSE_STATE)
  const detailOriginRef = useRef<'libraries' | 'discover' | 'favorites'>('libraries')
  const [librariesResetNonce, setLibrariesResetNonce] = useState(0)
  const [playTarget, setPlayTarget] = useState<{ itemId: string; startFromZero?: boolean; sourceId?: string } | null>(null)
  const [detailRefreshNonce, setDetailRefreshNonce] = useState(0)
  const scrolled = useScrolled()
  const toast = useToast()

  const checkState = useCallback(async () => {
    setLoading(true)
    try {
      const status = await api('/api/v1/setup/status')
      setSetupDone(Boolean(status.setup_completed))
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

  const navigate = useCallback((key: NavKey, nextItemId = '') => {
    const targetItemId = key === 'detail' ? nextItemId : ''
    if (key === 'libraries') {
      librariesBrowseRef.current = { ...librariesBrowseRef.current, viewMode: 'libraries' }
      setLibrariesResetNonce((n) => n + 1)
    }
    setNav(key)
    setDetailItemId(targetItemId)
    const targetPath = buildLocationPath(key, targetItemId)
    if (window.location.pathname !== targetPath) {
      window.history.pushState(null, '', targetPath)
    }
    // 切换页面回到顶部，符合移动端页面切换直觉
    window.scrollTo({ top: 0 })
  }, [])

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

  return (
    <div className="layout">
      <Sidebar nav={nav} currentUser={currentUser} onNavigate={navigate} onLogout={doLogout} />
      <div style={{ flex: 1, minWidth: 0 }}>
        {/* 移动端顶部栏（<900px）：提供当前模式标题、前后台切换与退出登录 */}
        <header className={`mobile-topbar${scrolled ? ' scrolled' : ''}`}>
          <div className="mobile-topbar-left">
            <span className="mobile-topbar-brand">{inCinema ? 'YiJie' : '控制台'}</span>
            {scrolled && <span className="mobile-topbar-title">· {meta.title}</span>}
          </div>
          <div className="mobile-topbar-actions">
            {inCinema && isAdmin && (
              <button
                type="button"
                className="mobile-mode-btn"
                onClick={() => navigate('dashboard')}
              >
                <IconGear size={16} />
                <span>控制台</span>
              </button>
            )}
            {!inCinema && (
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
                {nav === 'dashboard' && <Dashboard />}
                {nav === 'libraries' && (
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
                )}
                {nav === 'discover' && (
                  <Discover
                    currentUser={currentUser}
                    onNavigate={navigate}
                    onOpenLocalItem={(id: string) => {
                      detailOriginRef.current = 'discover'
                      navigate('detail', id)
                    }}
                    onPlayItem={(id: string) => setPlayTarget({ itemId: id })}
                    initialState={discoverStateRef.current}
                    onStateChange={handleDiscoverStateChange}
                  />
                )}
                {nav === 'favorites' && (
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
                )}
                {nav === 'tv' && (
                  <LiveTVWatchPage
                    currentUser={currentUser}
                    onNavigate={navigate}
                  />
                )}
                {nav === 'detail' && (
                  <MediaDetail
                    currentUser={currentUser}
                    itemId={detailItemId}
                    onBack={backFromDetail}
                    onPlayItem={(id: string, opts?: { startFromZero?: boolean; sourceId?: string }) =>
                      setPlayTarget({ itemId: id, startFromZero: opts?.startFromZero, sourceId: opts?.sourceId })
                    }
                    onSelectItem={(id: string) => navigate('detail', id)}
                    refreshNonce={detailRefreshNonce}
                    backLabel={
                      detailOriginRef.current === 'discover'
                        ? '← 返回发现'
                        : detailOriginRef.current === 'favorites'
                          ? '← 返回收藏'
                          : '← 返回媒体列表'
                    }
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
                {nav === 'scraper' && <ScraperConfig />}
                {nav === 'strm' && <StrmPage />}
                {nav === 'livetv' && <LiveTVPage />}
                {nav === 'plugins' && <PluginsPage />}
                {nav === 'playback' && <PlaybackProbe />}
                {nav === 'users' && <UsersDevices currentUserId={currentUser?.id} />}
                {nav === 'settings' && <SettingsPage />}
                {nav === 'more' && <MorePage currentUser={currentUser} onNavigate={navigate} onLogout={doLogout} />}
              </Suspense>
            </PageErrorBoundary>
          </div>
        </main>
      </div>
      <BottomTabs nav={nav} currentUser={currentUser} onNavigate={navigate} />
      {playTarget && (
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
      )}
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
