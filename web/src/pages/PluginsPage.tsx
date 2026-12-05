import React, { useEffect, useState } from 'react'
import { createPortal } from 'react-dom'
import { api } from '../lib/api'
import { useToast } from '../hooks/useToast'
import { useConfirm } from '../hooks/useConfirm'
import { pluginStatusLabel } from '../lib/labels'
import DirPickerModal from '../components/DirPickerModal'

function formatBytes(bytes: number): string {
  if (!bytes || bytes <= 0) return '0 B'
  const units = ['B', 'KB', 'MB', 'GB']
  let idx = 0
  let v = bytes
  while (v >= 1024 && idx < units.length - 1) {
    v /= 1024
    idx++
  }
  return `${v >= 10 || idx === 0 ? v.toFixed(0) : v.toFixed(1)} ${units[idx]}`
}

function isSupportedPluginArchive(filename: string): boolean {
  const lower = filename.toLowerCase().trim()
  return lower.endsWith('.tar.gz') || lower.endsWith('.tgz') || lower.endsWith('.zip')
}

export default function PluginsPage() {
  const [plugins, setPlugins] = useState<any[]>([])
  const [pluginStats, setPluginStats] = useState<any>({ installed_count: 0, running_count: 0, total_calls: 0, total_errors: 0, plugins: [] })
  const [sandboxInfo, setSandboxInfo] = useState<any>(null)
  const [sandboxOpen, setSandboxOpen] = useState(false)

  const [installOpen, setInstallOpen] = useState(false)
  const [installMode, setInstallMode] = useState<'upload' | 'path'>('upload')
  const [installFile, setInstallFile] = useState<File | null>(null)
  const [installDragging, setInstallDragging] = useState(false)
  const [archivePath, setArchivePath] = useState('')
  const [installing, setInstalling] = useState(false)
  const [installErr, setInstallErr] = useState('')

  const [enableTarget, setEnableTarget] = useState<any>(null)
  const [riskConfirm, setRiskConfirm] = useState(false)
  const [degradedConfirm, setDegradedConfirm] = useState(false)
  const [enabling, setEnabling] = useState(false)

  const [selected, setSelected] = useState<any>(null)
  const [detailTab, setDetailTab] = useState<'config' | 'upgrade' | 'logs'>('config')
  const [cfgVals, setCfgVals] = useState<Record<string, string>>({})
  const [savingCfg, setSavingCfg] = useState(false)
  const [upgradeMode, setUpgradeMode] = useState<'upload' | 'path'>('upload')
  const [upgradeFile, setUpgradeFile] = useState<File | null>(null)
  const [upgradeArchivePath, setUpgradeArchivePath] = useState('')
  const [upgrading, setUpgrading] = useState(false)
  const [logs, setLogs] = useState<string[]>([])
  const [detailErr, setDetailErr] = useState('')

  const [cfgRemoteDirKey, setCfgRemoteDirKey] = useState('')
  const [cfgLocalDirKey, setCfgLocalDirKey] = useState('')
  const [qrFieldKey, setQrFieldKey] = useState('')
  const [qrApp, setQrApp] = useState('web')
  const [qrSessionId, setQrSessionId] = useState('')
  const [qrImage, setQrImage] = useState('')
  const [qrState, setQrState] = useState('')
  const [qrMessage, setQrMessage] = useState('')
  const [qrLoading, setQrLoading] = useState(false)
  const [qrErr, setQrErr] = useState('')

  // L2 扩展调试状态
  const [l2PluginId, setL2PluginId] = useState('')
  const [l2Keyword, setL2Keyword] = useState('')
  const [l2TargetDir, setL2TargetDir] = useState('')
  const [l2Filename, setL2Filename] = useState('')
  const [l2PickerOpen, setL2PickerOpen] = useState(false)
  const [l2Results, setL2Results] = useState<any[]>([])
  const [l2TaskId, setL2TaskId] = useState('')
  const [l2TaskInfo, setL2TaskInfo] = useState<any>(null)

  const toast = useToast()
  const confirm = useConfirm()

  const load = async () => {
    try {
      const [list, st, sb] = await Promise.all([
        api('/api/v1/plugins'),
        api('/api/v1/plugins/stats').catch(() => null),
        api('/api/v1/plugins/sandbox').catch(() => null)
      ])
      setPlugins(list || [])
      if (st) setPluginStats(st)
      if (sb) setSandboxInfo(sb)
    } catch (e: any) { toast.err(e.message) }
  }

  useEffect(() => { load() }, [])

  useEffect(() => {
    if (!installOpen && !enableTarget && !selected && !qrFieldKey) return
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== 'Escape') return
      if (cfgRemoteDirKey || cfgLocalDirKey || l2PickerOpen) return
      if (qrFieldKey) setQrFieldKey('')
      else if (enableTarget) setEnableTarget(null)
      else if (installOpen) setInstallOpen(false)
      else if (selected) setSelected(null)
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [installOpen, enableTarget, selected, qrFieldKey, cfgRemoteDirKey, cfgLocalDirKey, l2PickerOpen])

  const startQRLogin = async (fieldKey: string, appOverride?: string) => {
    if (!selected) return
    const targetApp = appOverride ?? qrApp
    setQrFieldKey(fieldKey)
    setQrLoading(true)
    setQrErr('')
    setQrSessionId('')
    setQrImage('')
    setQrState('loading')
    setQrMessage('正在获取二维码...')
    try {
      const res = await api(`/api/v1/plugins/${selected.id}/auth/qr/start`, {
        method: 'POST',
        body: JSON.stringify({ app: targetApp })
      })
      setQrSessionId(res?.session_id || '')
      setQrImage(res?.qrcode_image || '')
      setQrState('waiting')
      setQrMessage(res?.message || '请使用手机扫码确认登录')
    } catch (e: any) {
      setQrState('failed')
      setQrErr(e.message || '发起扫码登录失败')
    } finally {
      setQrLoading(false)
    }
  }

  useEffect(() => {
    if (!qrFieldKey || !qrSessionId || !selected) return
    if (qrState === 'confirmed' || qrState === 'expired' || qrState === 'canceled' || qrState === 'failed') return

    let stopped = false
    const timer = window.setInterval(async () => {
      if (stopped) return
      try {
        const res = await api(`/api/v1/plugins/${selected.id}/auth/qr/status?session_id=${encodeURIComponent(qrSessionId)}`)
        if (stopped) return
        const st = res?.state || 'waiting'
        setQrState(st)
        setQrMessage(res?.message || '')
        if (st === 'confirmed') {
          window.clearInterval(timer)
          setCfgVals((prev) => ({ ...prev, [qrFieldKey]: '********' }))
          toast.ok(`插件 ${selected.name} 扫码登录成功，凭据已保存`)
          load()
          window.setTimeout(() => {
            setQrFieldKey('')
          }, 800)
        } else if (st === 'expired' || st === 'canceled' || st === 'failed') {
          window.clearInterval(timer)
        }
      } catch (e: any) {
        if (!stopped) {
          setQrErr(e.message || '轮询扫码状态失败')
        }
      }
    }, 2000)

    return () => {
      stopped = true
      window.clearInterval(timer)
    }
  }, [qrFieldKey, qrSessionId, qrState, selected?.id])

  const l2Plugins = plugins.filter((p) => p.status === 'running' && (p.capabilities || []).some((c: string) => String(c).startsWith('L2.')))
  const activeL2 = l2Plugins.find((p) => p.id === l2PluginId) || l2Plugins[0] || null
  const hasCap = (p: any, cap: string) => Boolean(p && (p.capabilities || []).includes(cap))

  const statsMap = new Map<string, any>()
  for (const s of pluginStats.plugins || []) {
    statsMap.set(s.plugin_id, s)
  }

  const openInstallModal = () => {
    setInstallErr('')
    setInstallFile(null)
    setArchivePath('')
    setInstallMode('upload')
    setInstallOpen(true)
  }

  const onSelectInstallFile = (f: File | null) => {
    setInstallErr('')
    if (!f) {
      setInstallFile(null)
      return
    }
    if (!isSupportedPluginArchive(f.name)) {
      setInstallErr('仅支持 .tar.gz、.tgz 或 .zip 格式的插件安装包')
      return
    }
    setInstallFile(f)
  }

  const installArchive = async (e: React.FormEvent) => {
    e.preventDefault()
    setInstallErr('')
    setInstalling(true)
    try {
      if (installMode === 'upload') {
        if (!installFile) {
          setInstallErr('请选择需要上传的插件压缩包')
          return
        }
        const form = new FormData()
        form.append('file', installFile)
        await api('/api/v1/plugins/install', { method: 'POST', body: form, timeoutMs: 120_000 })
      } else {
        const trimmed = archivePath.trim()
        if (!trimmed) {
          setInstallErr('请输入插件安装包路径')
          return
        }
        await api('/api/v1/plugins/install', {
          method: 'POST',
          body: JSON.stringify({ archive_path: trimmed })
        })
      }
      setInstallOpen(false)
      setInstallFile(null)
      setArchivePath('')
      toast.ok('插件安装成功，请按需配置参数后启用')
      load()
    } catch (e: any) {
      setInstallErr(e.message)
    } finally {
      setInstalling(false)
    }
  }

  const inspectPlugin = async (p: any) => {
    setSelected(p)
    setDetailTab('config')
    setDetailErr('')
    setUpgradeFile(null)
    setUpgradeArchivePath('')
    try {
      const [c, l] = await Promise.all([
        api(`/api/v1/plugins/${p.id}/config`),
        api(`/api/v1/plugins/${p.id}/logs`)
      ])
      setCfgVals(c || {})
      setLogs(l?.lines || [])
    } catch {}
  }

  const refreshLogs = async () => {
    if (!selected) return
    try {
      const l = await api(`/api/v1/plugins/${selected.id}/logs`)
      setLogs(l?.lines || [])
    } catch {}
  }

  const savePluginConfig = async (e: React.FormEvent) => {
    e.preventDefault()
    if (!selected) return
    setDetailErr('')
    setSavingCfg(true)
    try {
      await api(`/api/v1/plugins/${selected.id}/config`, {
        method: 'PUT',
        body: JSON.stringify(cfgVals)
      })
      toast.ok(`插件 ${selected.name} 配置已加密保存`)
    } catch (e: any) {
      setDetailErr(e.message)
    } finally {
      setSavingCfg(false)
    }
  }

  const upgradePlugin = async (e: React.FormEvent) => {
    e.preventDefault()
    if (!selected) return
    setDetailErr('')
    setUpgrading(true)
    try {
      if (upgradeMode === 'upload') {
        if (!upgradeFile) {
          setDetailErr('请选择升级压缩包 (.tar.gz / .tgz / .zip)')
          return
        }
        const form = new FormData()
        form.append('file', upgradeFile)
        await api(`/api/v1/plugins/${selected.id}/upgrade`, { method: 'POST', body: form, timeoutMs: 120_000 })
      } else {
        const trimmed = upgradeArchivePath.trim()
        if (!trimmed) {
          setDetailErr('请输入升级安装包路径')
          return
        }
        await api(`/api/v1/plugins/${selected.id}/upgrade`, {
          method: 'POST',
          body: JSON.stringify({ archive_path: trimmed })
        })
      }
      setUpgradeFile(null)
      setUpgradeArchivePath('')
      toast.ok(`插件 ${selected.name} 升级成功`)
      load()
    } catch (e: any) {
      setDetailErr(e.message)
      load()
    } finally {
      setUpgrading(false)
    }
  }

  const confirmEnable = async () => {
    if (!enableTarget || !riskConfirm) return
    if (sandboxInfo && sandboxInfo.level !== 'strict' && !degradedConfirm) return
    setEnabling(true)
    try {
      await api(`/api/v1/plugins/${enableTarget.id}/enable`, {
        method: 'POST',
        body: JSON.stringify({ risk_confirmed: true, degraded_confirmed: degradedConfirm })
      })
      toast.ok(`插件 ${enableTarget.name} 已启用`)
      setEnableTarget(null)
      load()
    } catch (e: any) {
      toast.err(e.message)
    } finally {
      setEnabling(false)
    }
  }

  const runL2Search = async (e: React.FormEvent) => {
    e.preventDefault()
    if (!activeL2) return
    try {
      const r = await api(`/api/v1/plugins/${activeL2.id}/l2/search`, {
        method: 'POST',
        body: JSON.stringify({ keyword: l2Keyword.trim(), media_type: 'movie' })
      })
      setL2Results(r?.items || [])
      load()
    } catch (e: any) { toast.err(e.message) }
  }

  const runL2Action = async (kind: 'offline' | 'download', resource: string) => {
    if (!activeL2) return
    if (!l2TargetDir.trim()) {
      toast.err('请先指定下载/离线保存目录')
      return
    }
    try {
      const r = await api(`/api/v1/plugins/${activeL2.id}/l2/${kind}`, {
        method: 'POST',
        body: JSON.stringify({
          resource,
          target_dir: l2TargetDir.trim(),
          filename: l2Filename.trim() || undefined
        })
      })
      if (r?.task_id) {
        setL2TaskId(r.task_id)
        const st = await api(`/api/v1/plugins/${activeL2.id}/l2/tasks/${encodeURIComponent(r.task_id)}`)
        setL2TaskInfo(st)
      }
      toast.ok(r?.message || `已提交 ${kind} 任务`)
      load()
    } catch (e: any) { toast.err(e.message) }
  }

  const queryL2Task = async (tid?: string) => {
    const id = tid || l2TaskId
    if (!activeL2 || !id) return
    try {
      const st = await api(`/api/v1/plugins/${activeL2.id}/l2/tasks/${encodeURIComponent(id)}`)
      setL2TaskInfo(st)
      load()
    } catch (e: any) { toast.err(e.message) }
  }

  const sandboxBadgeClass = !sandboxInfo || sandboxInfo.level === 'strict' ? '' : sandboxInfo.level === 'partial' ? 'warn' : 'err'
  const sandboxBadgeText = !sandboxInfo
    ? '沙箱状态检测中'
    : sandboxInfo.level === 'strict'
      ? '沙箱隔离 5/5'
      : sandboxInfo.level === 'partial'
        ? '沙箱部分降级'
        : '沙箱未隔离'

  const isPan115Selected = Boolean(selected && String(selected.id || '').toLowerCase().includes('115'))

  return (
    <div>
      <div className="page-header">
        <div>
          <h1 style={{ margin: 0 }}>插件管理</h1>
          <p className="page-subtitle">安装、配置并启停沙箱隔离存储或扩展插件。</p>
        </div>
        <div className="row" style={{ flexShrink: 0, gap: 8 }}>
          {sandboxInfo && (
            <button
              type="button"
              className={`sandbox-pill ${sandboxBadgeClass}`}
              onClick={() => setSandboxOpen((v) => !v)}
              title="查看宿主 Linux 沙箱隔离详情"
            >
              <span className="sandbox-pill-dot" aria-hidden="true" />
              {sandboxBadgeText}
            </button>
          )}
          <button type="button" onClick={load}>刷新</button>
          <button type="button" className="primary" onClick={openInstallModal}>+ 安装插件</button>
        </div>
      </div>

      {sandboxOpen && sandboxInfo && (
        <div className="card" data-testid="sandbox-status-card">
          <div className="card-header">
            <div>
              <h2>宿主沙箱隔离详情</h2>
              <span className="muted" style={{ fontSize: 12 }}>
                内核 <code>{sandboxInfo.kernel_version}</code>（{sandboxInfo.arch}）· Landlock <code>v{sandboxInfo.landlock_abi || 0}</code> · cgroup v2 {sandboxInfo.cgroup_v2_writable ? '可写' : '回退 prlimit'}
              </span>
            </div>
            <button type="button" onClick={() => setSandboxOpen(false)}>收起</button>
          </div>
          <div className="row" style={{ flexWrap: 'wrap', gap: 8 }}>
            {[sandboxInfo.process_isolation, sandboxInfo.resource_limit, sandboxInfo.landlock, sandboxInfo.seccomp, sandboxInfo.network_ns].filter(Boolean).map((layer: any) => (
              <span key={layer.name} className={`tag ${layer.available ? 'ok' : 'err'}`} title={layer.detail}>
                {layer.name}: {layer.available ? (layer.mode || '可用') : '缺失'}
              </span>
            ))}
          </div>
          {(sandboxInfo.recommendations || []).length > 0 && (
            <div className="muted" style={{ fontSize: 12, marginTop: 8 }}>
              建议：{sandboxInfo.recommendations.join('；')}
            </div>
          )}
        </div>
      )}

      <div className="card">
        <div className="card-header">
          <h2>已安装插件</h2>
          <span className="tag">
            运行中 {pluginStats.running_count || 0} / 已安装 {plugins.length} · 调用 {pluginStats.total_calls || 0}
          </span>
        </div>
        {plugins.length === 0 ? (
          <div className="empty-state">
            暂无已安装插件，点击右上角「+ 安装插件」上传 `.tar.gz` 或 `.zip` 插件包。
          </div>
        ) : (
          <div className="table-scroll">
            <table>
              <thead>
                <tr>
                  <th className="col-title">插件</th>
                  <th className="col-nowrap">版本 / 契约</th>
                  <th className="col-tags">能力</th>
                  <th className="col-nowrap">调用统计</th>
                  <th className="col-text">状态</th>
                  <th className="col-actions">操作</th>
                </tr>
              </thead>
              <tbody>
                {plugins.map((p) => {
                  const ps = statsMap.get(p.id)
                  return (
                    <tr key={p.id}>
                      <td data-label="插件" className="col-title">
                        <div><strong>{p.name}</strong></div>
                        <div className="muted" style={{ fontSize: 12 }}><code>{p.id}</code></div>
                      </td>
                      <td data-label="版本 / 契约" className="col-nowrap">{p.version} / v{p.contract_version}</td>
                      <td data-label="能力" className="col-tags">
                        <div className="row" style={{ gap: 4, flexWrap: 'wrap' }}>
                          {(p.capabilities || []).map((c: string) => (
                            <span key={c} className="tag">{c}</span>
                          ))}
                        </div>
                      </td>
                      <td data-label="调用统计" className="col-nowrap">
                        {ps ? (
                          <span className="muted" style={{ fontSize: 12 }}>
                            {ps.calls} 次{ps.errors > 0 ? `（失败 ${ps.errors}）` : ''} · {ps.avg_latency_ms}ms
                          </span>
                        ) : (
                          <span className="muted" style={{ fontSize: 12 }}>—</span>
                        )}
                      </td>
                      <td data-label="状态" className="col-text">
                        <span className={`tag ${p.status === 'running' ? 'ok' : p.status === 'error' || p.status === 'disabled' ? 'err' : 'warn'}`}>
                          {pluginStatusLabel(p.status)}
                        </span>
                        {p.last_error && (
                          <div className="muted" style={{ fontSize: 12, marginTop: 4 }}>{p.last_error}</div>
                        )}
                      </td>
                      <td data-label="操作" className="col-actions">
                        <div className="table-actions">
                          <button type="button" onClick={() => inspectPlugin(p)}>配置与详情</button>
                          {p.status === 'running' ? (
                            <button
                              type="button"
                              onClick={async () => {
                                try {
                                  await api(`/api/v1/plugins/${p.id}/disable`, { method: 'POST' })
                                  toast.ok(`插件 ${p.name} 已停止`)
                                  load()
                                } catch (e: any) { toast.err(e.message) }
                              }}
                            >
                              停止
                            </button>
                          ) : (
                            <button
                              type="button"
                              className="tinted"
                              onClick={() => {
                                setEnableTarget(p)
                                setRiskConfirm(Boolean(p.risk_confirmed))
                                setDegradedConfirm(false)
                              }}
                            >
                              启用
                            </button>
                          )}
                          <button
                            type="button"
                            className="danger"
                            onClick={async () => {
                              const ok = await confirm({
                                title: `卸载插件「${p.name}」`,
                                message: '卸载后插件将停止服务并从系统中移除。',
                                confirmLabel: '卸载插件',
                                destructive: true
                              })
                              if (!ok) return
                              try {
                                await api(`/api/v1/plugins/${p.id}`, { method: 'DELETE' })
                                if (selected?.id === p.id) setSelected(null)
                                toast.ok(`插件 ${p.name} 已卸载`)
                                load()
                              } catch (e: any) { toast.err(e.message) }
                            }}
                          >
                            卸载
                          </button>
                        </div>
                      </td>
                    </tr>
                  )
                })}
              </tbody>
            </table>
          </div>
        )}
      </div>

      {activeL2 && (
        <details className="card" data-testid="l2-panel">
          <summary style={{ cursor: 'pointer', fontWeight: 600 }}>
            L2 扩展能力调试（{activeL2.name}）
          </summary>
          <div style={{ marginTop: 14 }}>
            <div className="card-header">
              <div className="row" style={{ gap: 8 }}>
                <span className="tag">{activeL2.name} · v{activeL2.contract_version}</span>
              </div>
              {l2Plugins.length > 1 && (
                <select value={activeL2.id} onChange={(e) => setL2PluginId(e.target.value)} style={{ maxWidth: 240 }}>
                  {l2Plugins.map((p) => <option key={p.id} value={p.id}>{p.name} ({p.id})</option>)}
                </select>
              )}
            </div>
            {hasCap(activeL2, 'L2.Search') && (
              <form onSubmit={runL2Search} className="row" style={{ marginBottom: 12 }}>
                <input value={l2Keyword} onChange={(e) => setL2Keyword(e.target.value)} placeholder="搜索关键字" style={{ maxWidth: 220 }} required />
                <div className="input-action-row" style={{ marginTop: 0, maxWidth: 320 }}>
                  <input value={l2TargetDir} onChange={(e) => setL2TargetDir(e.target.value)} placeholder="保存目录（如 /downloads）" />
                  <button type="button" onClick={() => setL2PickerOpen(true)}>浏览</button>
                </div>
                <input value={l2Filename} onChange={(e) => setL2Filename(e.target.value)} placeholder="保存文件名（可选）" style={{ maxWidth: 180 }} />
                <button type="submit" className="primary">插件搜索</button>
              </form>
            )}
            {l2Results.length > 0 && (
              <div className="table-scroll">
                <table style={{ marginBottom: 12 }}>
                  <thead>
                    <tr>
                      <th className="col-title">标题</th>
                      <th className="col-path">资源标识</th>
                      <th className="col-nowrap">大小</th>
                      <th className="col-text">附加信息</th>
                      <th className="col-actions">操作</th>
                    </tr>
                  </thead>
                  <tbody>
                    {l2Results.map((it: any) => {
                      const resId = it.resource_id || it.resource || it.id
                      return (
                        <tr key={resId}>
                          <td data-label="标题" className="col-title">{it.title}</td>
                          <td data-label="资源标识" className="col-path"><code>{resId}</code></td>
                          <td data-label="大小" className="col-nowrap">{it.size_bytes ? formatBytes(it.size_bytes) : '-'}</td>
                          <td data-label="附加信息" className="col-text">{it.extra || it.source || '-'}</td>
                          <td data-label="操作" className="col-actions">
                            <div className="table-actions">
                              {hasCap(activeL2, 'L2.AddOffline') && (
                                <button type="button" onClick={() => runL2Action('offline', resId)}>添加离线任务</button>
                              )}
                              {hasCap(activeL2, 'L2.Download') && (
                                <button type="button" onClick={() => runL2Action('download', resId)}>下载到本地</button>
                              )}
                            </div>
                          </td>
                        </tr>
                      )
                    })}
                  </tbody>
                </table>
              </div>
            )}
            {hasCap(activeL2, 'L2.TaskStatus') && l2TaskId && (
              <div className="row" style={{ gap: 12 }}>
                <span>最近任务：<code>{l2TaskId}</code></span>
                <button type="button" onClick={() => queryL2Task()}>查询进度</button>
                {l2TaskInfo && (
                  <span className={`tag ${(l2TaskInfo.state || l2TaskInfo.status) === 'completed' ? 'ok' : (l2TaskInfo.state || l2TaskInfo.status) === 'failed' ? 'err' : 'warn'}`}>
                    {l2TaskInfo.state || l2TaskInfo.status} ({l2TaskInfo.progress_pct}%) - {l2TaskInfo.message}
                  </span>
                )}
              </div>
            )}
          </div>
        </details>
      )}

      {installOpen && createPortal(
        <div
          className="modal-backdrop"
          role="dialog"
          aria-modal="true"
          aria-label="安装插件"
          onClick={(e) => { if (e.target === e.currentTarget) setInstallOpen(false) }}
        >
          <div className="modal-dialog" style={{ width: 'min(540px, 100%)' }}>
            <div className="modal-header">
              <div>
                <h2 className="modal-title">安装插件</h2>
              </div>
              <button type="button" className="modal-close" aria-label="关闭" onClick={() => setInstallOpen(false)}>×</button>
            </div>

            {installErr && <div className="alert err" style={{ marginBottom: 0 }}>{installErr}</div>}

            <div>
              <div className="segmented-inline" role="tablist" aria-label="安装方式">
                <button type="button" className={installMode === 'upload' ? 'active' : ''} onClick={() => { setInstallMode('upload'); setInstallErr('') }}>
                  上传安装包
                </button>
                <button type="button" className={installMode === 'path' ? 'active' : ''} onClick={() => { setInstallMode('path'); setInstallErr('') }}>
                  服务端本地路径
                </button>
              </div>
            </div>

            <form onSubmit={installArchive} className="config-fields">
              {installMode === 'upload' ? (
                <label
                  className={`upload-dropzone ${installDragging ? 'dragging' : ''}`}
                  onDragOver={(e) => { e.preventDefault(); setInstallDragging(true) }}
                  onDragLeave={() => setInstallDragging(false)}
                  onDrop={(e) => {
                    e.preventDefault()
                    setInstallDragging(false)
                    const f = e.dataTransfer.files?.[0] || null
                    onSelectInstallFile(f)
                  }}
                >
                  <input
                    type="file"
                    accept=".tar.gz,.tgz,.zip"
                    style={{ display: 'none' }}
                    onChange={(e) => onSelectInstallFile(e.target.files?.[0] || null)}
                  />
                  {installFile ? (
                    <>
                      <span className="upload-dropzone-title">{installFile.name}</span>
                      <span className="upload-dropzone-sub">{formatBytes(installFile.size)} · 点击更换</span>
                    </>
                  ) : (
                    <>
                      <span className="upload-dropzone-title">点击选择或拖拽插件包到此处</span>
                      <span className="upload-dropzone-sub">支持 .tar.gz / .tgz / .zip（最大 256 MB）</span>
                    </>
                  )}
                </label>
              ) : (
                <label>
                  服务端压缩包路径
                  <input
                    value={archivePath}
                    onChange={(e) => setArchivePath(e.target.value)}
                    placeholder="/path/to/plugin.tar.gz"
                    required
                  />
                </label>
              )}

              <div className="modal-footer" style={{ justifyContent: 'flex-end' }}>
                <div className="row" style={{ gap: 8 }}>
                  <button type="button" onClick={() => setInstallOpen(false)}>取消</button>
                  <button type="submit" className="primary" disabled={installing}>
                    {installing ? '安装中...' : '开始安装'}
                  </button>
                </div>
              </div>
            </form>
          </div>
        </div>,
        document.body
      )}

      {enableTarget && createPortal(
        <div
          className="modal-backdrop"
          role="dialog"
          aria-modal="true"
          aria-label="核对权限并启用插件"
          onClick={(e) => { if (e.target === e.currentTarget) setEnableTarget(null) }}
        >
          <div className="modal-dialog" style={{ width: 'min(560px, 100%)' }}>
            <div className="modal-header">
              <div>
                <h2 className="modal-title">启用插件：{enableTarget.name}</h2>
                <p className="modal-subtitle">
                  <code>{enableTarget.id}</code> · {enableTarget.version} / v{enableTarget.contract_version}
                </p>
              </div>
              <button type="button" className="modal-close" aria-label="关闭" onClick={() => setEnableTarget(null)}>×</button>
            </div>

            <div className="plugin-perm-list">
              <div className="plugin-perm-row">
                <span className="plugin-perm-label">声明能力</span>
                <span>{(enableTarget.capabilities || []).join(', ') || '无'}</span>
              </div>
              <div className="plugin-perm-row">
                <span className="plugin-perm-label">网络白名单</span>
                <span>{(enableTarget.permissions?.network_domains || []).join(', ') || '无'}</span>
              </div>
              {(enableTarget.permissions?.read_dirs || []).length > 0 && (
                <div className="plugin-perm-row">
                  <span className="plugin-perm-label">读取目录</span>
                  <span>{enableTarget.permissions.read_dirs.join(', ')}</span>
                </div>
              )}
              {(enableTarget.permissions?.write_dirs || []).length > 0 && (
                <div className="plugin-perm-row">
                  <span className="plugin-perm-label">写入目录</span>
                  <span>{enableTarget.permissions.write_dirs.join(', ')}</span>
                </div>
              )}
            </div>

            <div className="config-fields" style={{ gap: 10 }}>
              <label className="row" style={{ gap: 8, margin: 0 }}>
                <input
                  type="checkbox"
                  checked={riskConfirm}
                  onChange={(e) => setRiskConfirm(e.target.checked)}
                  style={{ width: 'auto' }}
                />
                <span>我已核对以上权限声明，并知悉第三方插件风险由使用者自负</span>
              </label>

              {sandboxInfo && sandboxInfo.level !== 'strict' && (
                <label className="row" style={{ gap: 8, margin: 0, color: 'var(--danger-text)' }}>
                  <input
                    type="checkbox"
                    checked={degradedConfirm}
                    onChange={(e) => setDegradedConfirm(e.target.checked)}
                    style={{ width: 'auto' }}
                  />
                  <span>
                    宿主缺失 {(sandboxInfo.missing_layers || []).join('、')}，确认在降级沙箱下运行并记录审计日志
                  </span>
                </label>
              )}
            </div>

            <div className="modal-footer" style={{ justifyContent: 'flex-end' }}>
              <div className="row" style={{ gap: 8 }}>
                <button type="button" onClick={() => setEnableTarget(null)}>取消</button>
                <button
                  type="button"
                  className="primary"
                  disabled={enabling || !riskConfirm || (sandboxInfo && sandboxInfo.level !== 'strict' && !degradedConfirm)}
                  onClick={confirmEnable}
                >
                  {enabling ? '启用中...' : '确认启用'}
                </button>
              </div>
            </div>
          </div>
        </div>,
        document.body
      )}

      {selected && createPortal(
        <div
          className="modal-backdrop"
          role="dialog"
          aria-modal="true"
          aria-label="插件配置与详情"
          onClick={(e) => { if (e.target === e.currentTarget) setSelected(null) }}
        >
          <div className="modal-dialog" style={{ width: 'min(660px, 100%)' }}>
            <div className="modal-header">
              <div>
                <h2 className="modal-title">{selected.name}</h2>
                <p className="modal-subtitle">
                  <code>{selected.id}</code> · {selected.version} / v{selected.contract_version} · 域名白名单：{(selected.permissions?.network_domains || []).join(', ') || '无'}
                </p>
              </div>
              <button type="button" className="modal-close" aria-label="关闭" onClick={() => setSelected(null)}>×</button>
            </div>

            {detailErr && <div className="alert err" style={{ marginBottom: 0 }}>{detailErr}</div>}

            <div>
              <div className="segmented-inline" role="tablist">
                <button type="button" className={detailTab === 'config' ? 'active' : ''} onClick={() => setDetailTab('config')}>参数配置</button>
                <button type="button" className={detailTab === 'upgrade' ? 'active' : ''} onClick={() => setDetailTab('upgrade')}>插件升级</button>
                <button type="button" className={detailTab === 'logs' ? 'active' : ''} onClick={() => { setDetailTab('logs'); refreshLogs() }}>运行日志</button>
              </div>
            </div>

            {detailTab === 'config' && (
              <form onSubmit={savePluginConfig} className="config-fields">
                {selected.status !== 'running' && (selected.config_schema || []).some((f: any) => f.type === 'remote_dir' || f.auth_method === 'qrcode') && (
                  <div className="row" style={{ justifyContent: 'space-between', padding: '8px 12px', borderRadius: 8, background: 'var(--surface-subtle)', border: '1px solid var(--glass-hairline)' }}>
                    <span className="muted" style={{ fontSize: 12 }}>插件未运行，启用后即可扫码或浏览云端目录</span>
                    <button
                      type="button"
                      className="primary"
                      onClick={() => {
                        const target = selected
                        setSelected(null)
                        setEnableTarget(target)
                        setRiskConfirm(Boolean(target.risk_confirmed))
                        setDegradedConfirm(false)
                      }}
                    >
                      去启用
                    </button>
                  </div>
                )}

                {(selected.config_schema || []).length === 0 ? (
                  <div className="empty-state">该插件无需配置参数</div>
                ) : (
                  (selected.config_schema || []).map((f: any) => {
                    const val = cfgVals[f.key] ?? f.default ?? ''
                    const hasQR = f.auth_method === 'qrcode'
                    const isSelect = f.type === 'select' || (Array.isArray(f.options) && f.options.length > 0)
                    const isRemoteDir = f.type === 'remote_dir'
                    const isLocalDir = f.type === 'dir'
                    const isBool = f.type === 'bool'

                    return (
                      <div key={f.key}>
                        {isBool ? (
                          <label className="row" style={{ gap: 8, margin: 0 }}>
                            <input
                              type="checkbox"
                              checked={val === 'true' || val === '1'}
                              onChange={(e) => setCfgVals({ ...cfgVals, [f.key]: e.target.checked ? 'true' : 'false' })}
                              style={{ width: 'auto' }}
                            />
                            <span>{f.label || f.key}</span>
                          </label>
                        ) : (
                          <label>
                            {f.label || f.key} {f.required ? <span style={{ color: 'var(--danger-text)' }}>*</span> : null}
                            {isSelect ? (
                              <select
                                value={val}
                                onChange={(e) => setCfgVals({ ...cfgVals, [f.key]: e.target.value })}
                              >
                                {(f.options || []).map((opt: string) => (
                                  <option key={opt} value={opt}>{opt}</option>
                                ))}
                              </select>
                            ) : (isRemoteDir || isLocalDir || hasQR) ? (
                              <div className="input-action-row">
                                <input
                                  type={f.type === 'secret' ? 'password' : 'text'}
                                  value={cfgVals[f.key] ?? ''}
                                  placeholder={f.default || ''}
                                  onChange={(e) => setCfgVals({ ...cfgVals, [f.key]: e.target.value })}
                                />
                                {hasQR && (
                                  <button
                                    type="button"
                                    disabled={selected.status !== 'running'}
                                    title={selected.status !== 'running' ? '请先启用插件后再扫码' : '使用手机扫码自动获取'}
                                    onClick={() => startQRLogin(f.key)}
                                  >
                                    扫码获取
                                  </button>
                                )}
                                {isRemoteDir && (
                                  <button
                                    type="button"
                                    disabled={selected.status !== 'running'}
                                    title={selected.status !== 'running' ? '请先启用插件并完成登录配置' : '浏览云端目录'}
                                    onClick={() => setCfgRemoteDirKey(f.key)}
                                  >
                                    浏览目录
                                  </button>
                                )}
                                {isLocalDir && (
                                  <button
                                    type="button"
                                    onClick={() => setCfgLocalDirKey(f.key)}
                                  >
                                    浏览目录
                                  </button>
                                )}
                              </div>
                            ) : (
                              <input
                                type={f.type === 'secret' ? 'password' : f.type === 'number' ? 'number' : 'text'}
                                value={cfgVals[f.key] ?? ''}
                                placeholder={f.default || ''}
                                onChange={(e) => setCfgVals({ ...cfgVals, [f.key]: e.target.value })}
                              />
                            )}
                            {f.description && <span className="field-hint">{f.description}</span>}
                          </label>
                        )}
                      </div>
                    )
                  })
                )}
                {(selected.config_schema || []).length > 0 && (
                  <div className="modal-footer" style={{ justifyContent: 'flex-end' }}>
                    <div className="row" style={{ gap: 8 }}>
                      <button type="button" onClick={() => setSelected(null)}>取消</button>
                      <button type="submit" className="primary" disabled={savingCfg}>
                        {savingCfg ? '保存中...' : '保存配置'}
                      </button>
                    </div>
                  </div>
                )}
              </form>
            )}

            {detailTab === 'upgrade' && (
              <form onSubmit={upgradePlugin} className="config-fields">
                <div>
                  <div className="segmented-inline">
                    <button type="button" className={upgradeMode === 'upload' ? 'active' : ''} onClick={() => setUpgradeMode('upload')}>上传升级包</button>
                    <button type="button" className={upgradeMode === 'path' ? 'active' : ''} onClick={() => setUpgradeMode('path')}>本地路径</button>
                  </div>
                </div>
                {upgradeMode === 'upload' ? (
                  <label className="upload-dropzone">
                    <input
                      type="file"
                      accept=".tar.gz,.tgz,.zip"
                      style={{ display: 'none' }}
                      onChange={(e) => {
                        const f = e.target.files?.[0] || null
                        if (f && !isSupportedPluginArchive(f.name)) {
                          setDetailErr('仅支持 .tar.gz / .tgz / .zip 格式')
                          return
                        }
                        setDetailErr('')
                        setUpgradeFile(f)
                      }}
                    />
                    {upgradeFile ? (
                      <>
                        <span className="upload-dropzone-title">{upgradeFile.name}</span>
                        <span className="upload-dropzone-sub">{formatBytes(upgradeFile.size)} · 点击更换</span>
                      </>
                    ) : (
                      <>
                        <span className="upload-dropzone-title">点击选择新版本插件包</span>
                        <span className="upload-dropzone-sub">升级失败自动回滚至原版本</span>
                      </>
                    )}
                  </label>
                ) : (
                  <label>
                    升级包路径 (.tar.gz / .zip)
                    <input
                      value={upgradeArchivePath}
                      onChange={(e) => setUpgradeArchivePath(e.target.value)}
                      placeholder="/path/to/plugin-new.tar.gz"
                      required
                    />
                  </label>
                )}
                <div className="modal-footer" style={{ justifyContent: 'flex-end' }}>
                  <div className="row" style={{ gap: 8 }}>
                    <button type="button" onClick={() => setSelected(null)}>取消</button>
                    <button type="submit" className="primary" disabled={upgrading}>
                      {upgrading ? '升级中...' : '执行升级'}
                    </button>
                  </div>
                </div>
              </form>
            )}

            {detailTab === 'logs' && (
              <div className="config-fields">
                <div className="log-box">{logs.length ? logs.join('\n') : '暂无运行日志'}</div>
                <div className="modal-footer">
                  <span className="muted" style={{ fontSize: 12 }}>共 {logs.length} 条记录</span>
                  <button type="button" onClick={refreshLogs}>刷新日志</button>
                </div>
              </div>
            )}
          </div>
        </div>,
        document.body
      )}

      {selected && Boolean(qrFieldKey) && createPortal(
        <div
          className="modal-backdrop"
          role="dialog"
          aria-modal="true"
          aria-label="扫码自动配置"
          onClick={(e) => { if (e.target === e.currentTarget) setQrFieldKey('') }}
        >
          <div className="modal-dialog" style={{ width: 'min(420px, 100%)' }}>
            <div className="modal-header">
              <div>
                <h2 className="modal-title">扫码自动配置</h2>
              </div>
              <button type="button" className="modal-close" aria-label="关闭" onClick={() => setQrFieldKey('')}>×</button>
            </div>

            {isPan115Selected && (
              <div className="row" style={{ justifyContent: 'space-between' }}>
                <span className="muted" style={{ fontSize: 12 }}>登录端类型</span>
                <select
                  value={qrApp}
                  onChange={(e) => {
                    const nextApp = e.target.value
                    setQrApp(nextApp)
                    startQRLogin(qrFieldKey, nextApp)
                  }}
                  style={{ width: 170, minHeight: 34, height: 34 }}
                >
                  <option value="web">Web 网页端（推荐）</option>
                  <option value="tv">TV 端</option>
                  <option value="android">Android 端</option>
                  <option value="ios">iOS 端</option>
                  <option value="alipaymini">支付宝小程序</option>
                </select>
              </div>
            )}

            {qrErr && <div className="alert err" style={{ marginBottom: 0 }}>{qrErr}</div>}

            <div className="qr-auth-box">
              {qrLoading ? (
                <div className="muted" style={{ padding: '48px 0' }}>正在生成二维码...</div>
              ) : qrImage ? (
                <img src={qrImage} alt="登录二维码" className="qr-auth-img" />
              ) : (
                <div className="muted" style={{ padding: '48px 0' }}>二维码暂不可用</div>
              )}
              <span className={`tag ${qrState === 'confirmed' ? 'ok' : qrState === 'expired' || qrState === 'canceled' || qrState === 'failed' ? 'err' : qrState === 'scanned' ? 'warn' : ''}`}>
                {qrMessage || '等待扫码...'}
              </span>
            </div>

            <div className="modal-footer">
              <span className="muted" style={{ fontSize: 12 }}>每 2 秒自动检测</span>
              <button type="button" onClick={() => startQRLogin(qrFieldKey)}>刷新二维码</button>
            </div>
          </div>
        </div>,
        document.body
      )}

      {selected && (
        <DirPickerModal
          open={Boolean(cfgRemoteDirKey)}
          pluginId={selected.id}
          initialPath={cfgVals[cfgRemoteDirKey] || '/'}
          mode="plugin"
          title="选择云端目录"
          onSelect={(dir) => {
            if (cfgRemoteDirKey) {
              setCfgVals((prev) => ({ ...prev, [cfgRemoteDirKey]: dir }))
            }
          }}
          onClose={() => setCfgRemoteDirKey('')}
        />
      )}

      {selected && (
        <DirPickerModal
          open={Boolean(cfgLocalDirKey)}
          initialPath={cfgVals[cfgLocalDirKey] || '/'}
          mode="system"
          title="选择本地目录"
          onSelect={(dir) => {
            if (cfgLocalDirKey) {
              setCfgVals((prev) => ({ ...prev, [cfgLocalDirKey]: dir }))
            }
          }}
          onClose={() => setCfgLocalDirKey('')}
        />
      )}

      <DirPickerModal
        open={l2PickerOpen}
        initialPath={l2TargetDir}
        mode="system"
        title="选择下载保存目录"
        onSelect={(dir) => setL2TargetDir(dir)}
        onClose={() => setL2PickerOpen(false)}
      />
    </div>
  )
}
