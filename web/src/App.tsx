import React, { Suspense, lazy, useCallback, useEffect, useState } from 'react'
import { api } from './lib/api'
import { ToastProvider, useToast } from './hooks/useToast'
import { useScrolled } from './hooks/useScrolled'
import Sidebar from './layout/Sidebar'
import BottomTabs from './layout/BottomTabs'
import MorePage from './layout/MorePage'
import { navMeta, type NavKey } from './layout/nav'
import { SkeletonCard } from './components/Skeleton'

/* ---- 页面全部懒加载（React.lazy + 代码分割，按需拉取） ---- */
const SetupWizard = lazy(() => import('./pages/SetupWizard'))
const Dashboard = lazy(() => import('./pages/Dashboard'))
const Libraries = lazy(() => import('./pages/Libraries'))
const MediaDetail = lazy(() => import('./pages/MediaDetail'))
const WatchOrganize = lazy(() => import('./pages/WatchOrganize'))
const StrmPage = lazy(() =>
  import('./pages/StrmPlugins').then((m) => ({ default: m.StrmPage }))
)
const PluginsPage = lazy(() =>
  import('./pages/StrmPlugins').then((m) => ({ default: m.PluginsPage }))
)
const PlaybackProbe = lazy(() =>
  import('./pages/PlaybackProbe').then((m) => ({ default: m.PlaybackProbe }))
)
const UsersDevices = lazy(() =>
  import('./pages/PlaybackProbe').then((m) => ({ default: m.UsersDevices }))
)
const SettingsPage = lazy(() =>
  import('./pages/PlaybackProbe').then((m) => ({ default: m.SettingsPage }))
)

function LoginScreen({ onAuthed }: { onAuthed: () => void }) {
  const [username, setUsername] = useState('')
  const [password, setPassword] = useState('')
  const [err, setErr] = useState('')
  const [busy, setBusy] = useState(false)
  const toast = useToast()

  const doLogin = async (e: React.FormEvent) => {
    e.preventDefault()
    setErr('')
    setBusy(true)
    try {
      await api('/api/v1/auth/login', {
        method: 'POST',
        body: JSON.stringify({ username, password })
      })
      onAuthed()
    } catch (e: any) {
      // 出错时保留用户输入，仅提示错误
      setErr(e.message)
      toast.err(e.message)
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className="auth-wrap page-enter">
      <h1 className="auth-brand">yijie</h1>
      <p className="auth-sub">媒体管理 · 登录管理端</p>
      <div className="card">
        {err && <div className="alert err" role="alert">{err}</div>}
        <form onSubmit={doLogin}>
          <div style={{ marginBottom: 12 }}>
            <label>
              管理员用户名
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
  const [loading, setLoading] = useState(true)
  const [setupDone, setSetupDone] = useState(false)
  const [authed, setAuthed] = useState(false)
  const [nav, setNav] = useState<NavKey>('dashboard')
  const [detailItemId, setDetailItemId] = useState('')
  const scrolled = useScrolled()
  const toast = useToast()

  const checkState = useCallback(async () => {
    setLoading(true)
    try {
      const status = await api('/api/v1/setup/status')
      setSetupDone(Boolean(status.setup_completed))
      if (status.setup_completed) {
        try {
          await api('/api/v1/auth/me')
          setAuthed(true)
        } catch {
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

  const doLogout = async () => {
    try {
      await api('/api/v1/auth/logout', { method: 'POST' })
      toast.ok('已退出登录')
    } catch (e: any) {
      toast.err(e.message)
    }
    setAuthed(false)
    setNav('dashboard')
  }

  const navigate = useCallback((key: NavKey) => {
    setNav(key)
    // 切换页面回到顶部，符合移动端页面切换直觉
    window.scrollTo({ top: 0 })
  }, [])

  if (loading) {
    return (
      <div className="auth-wrap">
        <h1 className="auth-brand">yijie</h1>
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
    return <LoginScreen onAuthed={() => setAuthed(true)} />
  }

  const meta = navMeta(nav)

  return (
    <div className="layout">
      <Sidebar nav={nav} onNavigate={navigate} onLogout={doLogout} />
      <div style={{ flex: 1, minWidth: 0 }}>
        {/* 移动端毛玻璃吸顶顶栏：滚动后 Large Title 收缩为小标题 */}
        <div className={`topbar ${scrolled ? 'scrolled' : ''}`} aria-hidden={!scrolled}>
          <div className="topbar-inner">
            <span className="topbar-title">{meta.title}</span>
          </div>
        </div>

        <main className="main">
          <div key={nav} className="page-enter">
            <Suspense fallback={<SkeletonCard />}>
              {nav === 'dashboard' && <Dashboard />}
              {nav === 'libraries' && (
                <Libraries
                  onSelectItem={(id: string) => {
                    setDetailItemId(id)
                    navigate('detail')
                  }}
                />
              )}
              {nav === 'detail' && (
                <MediaDetail itemId={detailItemId} onBack={() => navigate('libraries')} />
              )}
              {nav === 'organize' && <WatchOrganize />}
              {nav === 'strm' && <StrmPage />}
              {nav === 'plugins' && <PluginsPage />}
              {nav === 'playback' && <PlaybackProbe />}
              {nav === 'users' && <UsersDevices />}
              {nav === 'settings' && <SettingsPage />}
              {nav === 'more' && <MorePage onNavigate={navigate} onLogout={doLogout} />}
            </Suspense>
          </div>
        </main>
      </div>
      <BottomTabs nav={nav} onNavigate={navigate} />
    </div>
  )
}

export default function App() {
  return (
    <ToastProvider>
      <Shell />
    </ToastProvider>
  )
}
