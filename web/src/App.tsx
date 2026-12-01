import React, { useEffect, useState } from 'react'
import { api } from './api'
import SetupWizard from './pages/SetupWizard'
import Dashboard from './pages/Dashboard'
import Libraries from './pages/Libraries'
import MediaDetail from './pages/MediaDetail'
import WatchOrganize from './pages/WatchOrganize'
import { StrmPage, PluginsPage } from './pages/StrmPlugins'
import { PlaybackProbe, UsersDevices, SettingsPage } from './pages/PlaybackProbe'

type NavKey = 'dashboard' | 'libraries' | 'detail' | 'organize' | 'strm' | 'plugins' | 'playback' | 'users' | 'settings'

export default function App() {
  const [loading, setLoading] = useState(true)
  const [setupDone, setSetupDone] = useState(false)
  const [authed, setAuthed] = useState(false)
  const [nav, setNav] = useState<NavKey>('dashboard')
  const [detailItemId, setDetailItemId] = useState('')
  const [loginUser, setLoginUser] = useState('')
  const [loginPass, setLoginPass] = useState('')
  const [loginErr, setLoginErr] = useState('')

  const checkState = async () => {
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
  }

  useEffect(() => { checkState() }, [])

  const doLogin = async (e: React.FormEvent) => {
    e.preventDefault()
    setLoginErr('')
    try {
      await api('/api/v1/auth/login', {
        method: 'POST',
        body: JSON.stringify({ username: loginUser, password: loginPass })
      })
      setAuthed(true)
    } catch (e: any) {
      setLoginErr(e.message)
    }
  }

  const doLogout = async () => {
    await api('/api/v1/auth/logout', { method: 'POST' })
    setAuthed(false)
  }

  if (loading) {
    return <div className="auth-wrap"><div className="card">yijie 正在加载...</div></div>
  }

  if (!setupDone) {
    return <SetupWizard onDone={() => checkState()} />
  }

  if (!authed) {
    return (
      <div className="auth-wrap">
        <div className="card">
          <h2 style={{ marginTop: 0 }}>yijie 管理端登录</h2>
          {loginErr && <div className="alert err" role="alert">{loginErr}</div>}
          <form onSubmit={doLogin}>
            <div style={{ marginBottom: 12 }}>
              <label>管理员用户名<input value={loginUser} onChange={(e) => setLoginUser(e.target.value)} required /></label>
            </div>
            <div style={{ marginBottom: 16 }}>
              <label>密码<input type="password" value={loginPass} onChange={(e) => setLoginPass(e.target.value)} required /></label>
            </div>
            <button type="submit" className="primary" style={{ width: '100%' }}>登录</button>
          </form>
        </div>
      </div>
    )
  }

  const navItems: { key: NavKey; label: string }[] = [
    { key: 'dashboard', label: '仪表盘' },
    { key: 'libraries', label: '媒体库' },
    { key: 'organize', label: '监控与整理' },
    { key: 'strm', label: '网盘与 strm' },
    { key: 'plugins', label: '插件' },
    { key: 'playback', label: '播放与转码' },
    { key: 'users', label: '用户与设备' },
    { key: 'settings', label: '系统设置' }
  ]

  return (
    <div className="layout">
      <aside className="sidebar" aria-label="主导航">
        <div className="brand">yijie</div>
        {navItems.map((it) => (
          <button
            key={it.key}
            className={`nav-item ${nav === it.key || (nav === 'detail' && it.key === 'libraries') ? 'active' : ''}`}
            onClick={() => setNav(it.key)}
          >
            {it.label}
          </button>
        ))}
        <div style={{ marginTop: 'auto', paddingTop: 16 }}>
          <button className="nav-item" onClick={doLogout}>退出登录</button>
        </div>
      </aside>

      <main className="main">
        {nav === 'dashboard' && <Dashboard />}
        {nav === 'libraries' && <Libraries onSelectItem={(id) => { setDetailItemId(id); setNav('detail') }} />}
        {nav === 'detail' && <MediaDetail itemId={detailItemId} onBack={() => setNav('libraries')} />}
        {nav === 'organize' && <WatchOrganize />}
        {nav === 'strm' && <StrmPage />}
        {nav === 'plugins' && <PluginsPage />}
        {nav === 'playback' && <PlaybackProbe />}
        {nav === 'users' && <UsersDevices />}
        {nav === 'settings' && <SettingsPage />}
      </main>
    </div>
  )
}
