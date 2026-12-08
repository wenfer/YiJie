import React, { useEffect, useState } from 'react'
import { api } from '../lib/api'
import { useToast } from '../hooks/useToast'
import { useConfirm } from '../hooks/useConfirm'
import { pluginStatusLabel } from '../lib/labels'
import DirPickerModal from '../components/DirPickerModal'
import Modal from '../components/Modal'
import SegmentedControl from '../components/SegmentedControl'
import FileDropzone from '../components/FileDropzone'
import LoadingButton from '../components/LoadingButton'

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

interface CapabilityMeta {
  label: string
  title: string
  className: string
}

const V2_CAPABILITY_META: Record<string, CapabilityMeta> = {
  catalog: { label: 'Catalog', title: '片单与权威元数据', className: 'tag cap-catalog' },
  storage: { label: 'Storage', title: '云端虚拟存储与取流', className: 'tag cap-storage' },
  resolver: { label: 'Resolver', title: '外部资源候选解析', className: 'tag cap-resolver' },
  transfer: { label: 'Transfer', title: '转存与下载桥接', className: 'tag cap-transfer' },
  'auth.qrcode': { label: 'QRAuth', title: '扫码认证', className: 'tag cap-qrauth' }
}

function getV2Capabilities(raw?: unknown): string[] {
  if (!Array.isArray(raw)) return []
  return raw
    .map((c) => String(c || '').trim().toLowerCase())
    .filter((c) => Boolean(c) && !c.startsWith('l2.'))
}

function renderCapabilityBadge(cap: string) {
  const meta = V2_CAPABILITY_META[cap]
  if (meta) {
    return (
      <span key={cap} className={meta.className} title={meta.title}>
        {meta.label}
      </span>
    )
  }
  return (
    <span key={cap} className="tag">
      {cap}
    </span>
  )
}

function readPathsOf(perms: any): string[] {
  if (!perms) return []
  if (Array.isArray(perms.read_paths) && perms.read_paths.length > 0) return perms.read_paths
  if (Array.isArray(perms.read_dirs) && perms.read_dirs.length > 0) return perms.read_dirs
  return []
}

function writePathsOf(perms: any): string[] {
  if (!perms) return []
  if (Array.isArray(perms.write_paths) && perms.write_paths.length > 0) return perms.write_paths
  if (Array.isArray(perms.write_dirs) && perms.write_dirs.length > 0) return perms.write_dirs
  return []
}

export default function PluginsPage() {
  const [plugins, setPlugins] = useState<any[]>([])
  const [sandboxInfo, setSandboxInfo] = useState<any>(null)

  const [installOpen, setInstallOpen] = useState(false)
  const [installMode, setInstallMode] = useState<'upload' | 'path'>('upload')
  const [installFile, setInstallFile] = useState<File | null>(null)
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

  const toast = useToast()
  const confirm = useConfirm()

  const load = async () => {
    try {
      const [list, sb] = await Promise.all([
        api('/api/v1/plugins'),
        api('/api/v1/plugins/sandbox').catch(() => null)
      ])
      setPlugins(list || [])
      if (sb) setSandboxInfo(sb)
    } catch (e: any) { toast.err(e.message) }
  }

  useEffect(() => { load() }, [])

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

  const isPan115Selected = Boolean(selected && String(selected.id || '').toLowerCase().includes('115'))

  return (
    <div>
      <div className="page-header">
        <div>
          <h1 style={{ margin: 0 }}>插件管理</h1>
        </div>
        <div className="row" style={{ flexShrink: 0, gap: 8 }}>
          <button type="button" onClick={load}>刷新</button>
          <button type="button" className="primary" onClick={openInstallModal}>+ 安装插件</button>
        </div>
      </div>

      {sandboxInfo && (
        <div className="summary-strip" aria-label="插件运行环境">
          <span className="summary-strip-item">
            协议 <code>yijie.plugin.v2</code>
          </span>
          <span className="summary-strip-item">
            沙箱等级{' '}
            <span className={`tag ${sandboxInfo.level === 'strict' ? 'ok' : 'warn'}`}>
              {sandboxInfo.level === 'strict' ? '严格隔离' : sandboxInfo.level || '降级隔离'}
            </span>
          </span>
          <span className="summary-strip-item">
            已安装 <strong>{plugins.length}</strong>
          </span>
        </div>
      )}

      <div className="card">
        <div className="card-header">
          <h2>已安装插件</h2>
        </div>
        {plugins.length === 0 ? (
          <div className="empty-state">暂无插件</div>
        ) : (
          <div className="table-scroll">
            <table>
              <thead>
                <tr>
                  <th className="col-title">插件</th>
                  <th className="col-nowrap">版本</th>
                  <th className="col-tags">能力</th>
                  <th className="col-text">状态</th>
                  <th className="col-actions">操作</th>
                </tr>
              </thead>
              <tbody>
                {plugins.map((p) => (
                    <tr key={p.id}>
                      <td data-label="插件" className="col-title">
                        <div className="row" style={{ gap: 6 }}>
                          <strong>{p.name}</strong>
                          {p.contract_version && (
                            <span className="tag">v{p.contract_version}</span>
                          )}
                        </div>
                        <div className="muted" style={{ fontSize: 12 }}><code>{p.id}</code></div>
                      </td>
                      <td data-label="版本" className="col-nowrap">{p.version}</td>
                      <td data-label="能力" className="col-tags">
                        <div className="tag-group">
                          {getV2Capabilities(p.capabilities).map((c) => renderCapabilityBadge(c))}
                        </div>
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
                ))}
              </tbody>
            </table>
          </div>
        )}
      </div>

      <Modal
        open={installOpen}
        title="安装插件"
        width="min(540px, 100%)"
        onClose={() => setInstallOpen(false)}
      >
        {installErr && <div className="alert err" style={{ marginBottom: 0 }}>{installErr}</div>}

        <div>
          <SegmentedControl
            options={[
              { value: 'upload', label: '上传安装包' },
              { value: 'path', label: '服务端本地路径' }
            ]}
            value={installMode}
            onChange={(mode) => { setInstallMode(mode); setInstallErr('') }}
            ariaLabel="安装方式"
          />
        </div>

        <form onSubmit={installArchive} className="config-fields">
          {installMode === 'upload' ? (
            <FileDropzone
              accept=".tar.gz,.tgz,.zip"
              file={installFile}
              title="点击选择或拖拽插件包到此处"
              subtitle=".tar.gz / .tgz / .zip，最大 256 MB"
              formatSize={formatBytes}
              onFileSelect={onSelectInstallFile}
            />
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
              <LoadingButton type="submit" className="primary" loading={installing} loadingText="安装中...">
                开始安装
              </LoadingButton>
            </div>
          </div>
        </form>
      </Modal>

      <Modal
        open={Boolean(enableTarget)}
        title={enableTarget ? `启用插件：${enableTarget.name}` : '启用插件'}
        subtitle={enableTarget ? `${enableTarget.id} · ${enableTarget.version}` : undefined}
        width="min(560px, 100%)"
        onClose={() => setEnableTarget(null)}
      >
        {enableTarget && (
          <>
            <div className="plugin-perm-list">
              <div className="plugin-perm-row">
                <span className="plugin-perm-label">能力槽位</span>
                <div className="tag-group">
                  {getV2Capabilities(enableTarget.capabilities).length > 0
                    ? getV2Capabilities(enableTarget.capabilities).map((c) => renderCapabilityBadge(c))
                    : <span>无</span>}
                </div>
              </div>
              <div className="plugin-perm-row">
                <span className="plugin-perm-label">网络白名单</span>
                <span>{(enableTarget.permissions?.network_domains || []).join(', ') || '无'}</span>
              </div>
              {readPathsOf(enableTarget.permissions).length > 0 && (
                <div className="plugin-perm-row">
                  <span className="plugin-perm-label">读取目录</span>
                  <span>{readPathsOf(enableTarget.permissions).join(', ')}</span>
                </div>
              )}
              {writePathsOf(enableTarget.permissions).length > 0 && (
                <div className="plugin-perm-row">
                  <span className="plugin-perm-label">写入目录</span>
                  <span>{writePathsOf(enableTarget.permissions).join(', ')}</span>
                </div>
              )}
              {enableTarget.permissions?.resource_limits && (
                <div className="plugin-perm-row">
                  <span className="plugin-perm-label">资源配额</span>
                  <span>
                    {[
                      enableTarget.permissions.resource_limits.max_memory_mb
                        ? `内存 ${enableTarget.permissions.resource_limits.max_memory_mb} MB`
                        : '',
                      enableTarget.permissions.resource_limits.max_cpu_milli
                        ? `CPU ${enableTarget.permissions.resource_limits.max_cpu_milli}m`
                        : '',
                      enableTarget.permissions.resource_limits.max_pids
                        ? `进程 ${enableTarget.permissions.resource_limits.max_pids}`
                        : ''
                    ]
                      .filter(Boolean)
                      .join(' · ') || '默认'}
                  </span>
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
                <span>确认授权以上权限并承担插件风险</span>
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
                    当前环境隔离受限，确认继续运行
                  </span>
                </label>
              )}
            </div>

            <div className="modal-footer" style={{ justifyContent: 'flex-end' }}>
              <div className="row" style={{ gap: 8 }}>
                <button type="button" onClick={() => setEnableTarget(null)}>取消</button>
                <LoadingButton
                  type="button"
                  className="primary"
                  loading={enabling}
                  loadingText="启用中..."
                  disabled={!riskConfirm || (sandboxInfo && sandboxInfo.level !== 'strict' && !degradedConfirm)}
                  onClick={confirmEnable}
                >
                  确认启用
                </LoadingButton>
              </div>
            </div>
          </>
        )}
      </Modal>

      <Modal
        open={Boolean(selected)}
        title={selected?.name || '插件配置与详情'}
        subtitle={selected ? `${selected.id} · ${selected.version} · 域名白名单：${(selected.permissions?.network_domains || []).join(', ') || '无'}` : undefined}
        width="min(660px, 100%)"
        onClose={() => setSelected(null)}
      >
        {selected && (
          <>
            {detailErr && <div className="alert err" style={{ marginBottom: 0 }}>{detailErr}</div>}

            <div>
              <SegmentedControl
                options={[
                  { value: 'config', label: '参数配置' },
                  { value: 'upgrade', label: '插件升级' },
                  { value: 'logs', label: '运行日志' }
                ]}
                value={detailTab}
                onChange={(nextTab) => {
                  setDetailTab(nextTab)
                  if (nextTab === 'logs') refreshLogs()
                }}
                ariaLabel="插件详情模块"
              />
            </div>

            {detailTab === 'config' && (
              <form onSubmit={savePluginConfig} className="config-fields">
                {selected.status !== 'running' && (selected.config_schema || []).some((f: any) => f.type === 'remote_dir' || f.auth_method === 'qrcode') && (
                  <div className="row" style={{ justifyContent: 'space-between', padding: '8px 12px', borderRadius: 8, background: 'var(--surface-subtle)', border: '1px solid var(--glass-hairline)' }}>
                    <span className="muted" style={{ fontSize: 12 }}>插件未运行</span>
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
                      启用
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
                      <LoadingButton type="submit" className="primary" loading={savingCfg} loadingText="保存中...">
                        保存配置
                      </LoadingButton>
                    </div>
                  </div>
                )}
              </form>
            )}

            {detailTab === 'upgrade' && (
              <form onSubmit={upgradePlugin} className="config-fields">
                <div>
                  <SegmentedControl
                    options={[
                      { value: 'upload', label: '上传升级包' },
                      { value: 'path', label: '本地路径' }
                    ]}
                    value={upgradeMode}
                    onChange={(mode) => setUpgradeMode(mode)}
                    ariaLabel="升级方式"
                  />
                </div>
                {upgradeMode === 'upload' ? (
                  <FileDropzone
                    accept=".tar.gz,.tgz,.zip"
                    file={upgradeFile}
                    title="点击或拖拽选择新版本插件包"
                    formatSize={formatBytes}
                    onFileSelect={(f) => {
                      if (f && !isSupportedPluginArchive(f.name)) {
                        setDetailErr('仅支持 .tar.gz / .tgz / .zip 格式')
                        return
                      }
                      setDetailErr('')
                      setUpgradeFile(f)
                    }}
                  />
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
                    <LoadingButton type="submit" className="primary" loading={upgrading} loadingText="升级中...">
                      执行升级
                    </LoadingButton>
                  </div>
                </div>
              </form>
            )}

            {detailTab === 'logs' && (
              <div className="config-fields">
                <div className="log-box">{logs.length ? logs.join('\n') : '暂无运行日志'}</div>
                <div className="modal-footer" style={{ justifyContent: 'flex-end' }}>
                  <button type="button" onClick={refreshLogs}>刷新日志</button>
                </div>
              </div>
            )}
          </>
        )}
      </Modal>

      <Modal
        open={Boolean(selected && qrFieldKey)}
        title="扫码自动配置"
        width="min(420px, 100%)"
        onClose={() => setQrFieldKey('')}
      >
        {selected && Boolean(qrFieldKey) && (
          <>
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

            <div className="modal-footer" style={{ justifyContent: 'flex-end' }}>
              <button type="button" onClick={() => startQRLogin(qrFieldKey)}>刷新二维码</button>
            </div>
          </>
        )}
      </Modal>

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
    </div>
  )
}
