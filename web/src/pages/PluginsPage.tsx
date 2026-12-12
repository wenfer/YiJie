import React, { useEffect, useState } from 'react'
import { api } from '../lib/api'
import { formatBytes } from '../lib/format'
import { useToast } from '../hooks/useToast'
import { useConfirm } from '../hooks/useConfirm'
import { pluginStatusLabel } from '../lib/labels'
import DirPickerModal from '../components/DirPickerModal'
import Modal from '../components/Modal'
import SegmentedControl from '../components/SegmentedControl'
import FileDropzone from '../components/FileDropzone'
import LoadingButton from '../components/LoadingButton'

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
  catalog: { label: 'Catalog', title: '片单与元数据', className: 'tag cap-catalog' },
  storage: { label: 'Storage', title: '云端存储与播放', className: 'tag cap-storage' },
  resolver: { label: 'Resolver', title: '资源检索与解析', className: 'tag cap-resolver' },
  transfer: { label: 'Transfer', title: '转存与下载', className: 'tag cap-transfer' },
  'auth.qrcode': { label: 'QRAuth', title: '扫码认证', className: 'tag cap-qrauth' }
}

function getV2Capabilities(raw?: unknown): string[] {
  if (!Array.isArray(raw)) return []
  return raw
    .map((c) => String(c || '').trim().toLowerCase())
    .filter(Boolean)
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

const MARKET_CATEGORY_LABELS: Record<string, string> = {
  datasource: '数据源',
  downloader: '下载器'
}

const MARKET_CATEGORY_ORDER = ['datasource', 'downloader']

function marketCategoryLabel(cat: string): string {
  return MARKET_CATEGORY_LABELS[cat] || cat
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
  const [activeTab, setActiveTab] = useState<'installed' | 'market'>('installed')

  const [market, setMarket] = useState<any>(null)
  const [marketCategory, setMarketCategory] = useState<string>('all')
  const [marketLoading, setMarketLoading] = useState(false)
  const [marketErr, setMarketErr] = useState('')
  const [installingMarketId, setInstallingMarketId] = useState('')

  const [sourceOpen, setSourceOpen] = useState(false)
  const [sourceRegistryUrl, setSourceRegistryUrl] = useState('')
  const [sourceMirrorPrefix, setSourceMirrorPrefix] = useState('')
  const [savingSource, setSavingSource] = useState(false)
  const [sourceErr, setSourceErr] = useState('')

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

  const loadMarketplace = async (forceRefresh = false, silent = false) => {
    setMarketLoading(true)
    setMarketErr('')
    try {
      const res = await api(`/api/v1/plugins/marketplace${forceRefresh ? '?refresh=1' : ''}`, { timeoutMs: 30_000 })
      setMarket(res)
    } catch (e: any) {
      const msg = e?.message || '加载插件市场失败'
      setMarketErr(msg)
      if (!silent) toast.err(msg)
    } finally {
      setMarketLoading(false)
    }
  }

  useEffect(() => {
    load()
    loadMarketplace(false, true)
  }, [])

  const marketItems: any[] = Array.isArray(market?.items) ? market.items : []
  const marketCategoryCounts = new Map<string, number>()
  for (const item of marketItems) {
    const cat = String(item?.category || '').trim().toLowerCase()
    if (!cat) continue
    marketCategoryCounts.set(cat, (marketCategoryCounts.get(cat) || 0) + 1)
  }
  const marketCategories = Array.from(marketCategoryCounts.entries())
    .sort(([a], [b]) => {
      const ia = MARKET_CATEGORY_ORDER.indexOf(a)
      const ib = MARKET_CATEGORY_ORDER.indexOf(b)
      if (ia !== -1 || ib !== -1) {
        if (ia === -1) return 1
        if (ib === -1) return -1
        return ia - ib
      }
      return a.localeCompare(b)
    })
    .map(([key, count]) => ({ key, count, label: marketCategoryLabel(key) }))

  useEffect(() => {
    if (marketCategory !== 'all' && !marketCategoryCounts.has(marketCategory)) {
      setMarketCategory('all')
    }
  }, [market, marketCategory])

  const filteredMarketItems =
    marketCategory === 'all'
      ? marketItems
      : marketItems.filter((item) => String(item?.category || '').trim().toLowerCase() === marketCategory)

  const openSourceModal = async () => {
    setSourceErr('')
    if (market?.source) {
      setSourceRegistryUrl(market.source.custom_registry_url || '')
      setSourceMirrorPrefix(market.source.mirror_prefix || '')
      setSourceOpen(true)
      return
    }
    try {
      const sys = await api('/api/v1/system/settings')
      setSourceRegistryUrl(sys?.plugin_registry_url || '')
      setSourceMirrorPrefix(sys?.plugin_mirror_prefix || '')
    } catch {
      setSourceRegistryUrl('')
      setSourceMirrorPrefix('')
    }
    setSourceOpen(true)
  }

  const saveMarketplaceSource = async (e: React.FormEvent) => {
    e.preventDefault()
    setSourceErr('')
    setSavingSource(true)
    try {
      await api('/api/v1/plugins/marketplace/source', {
        method: 'PUT',
        body: JSON.stringify({
          registry_url: sourceRegistryUrl.trim(),
          mirror_prefix: sourceMirrorPrefix.trim()
        })
      })
      setSourceOpen(false)
      toast.ok('市场源设置已保存')
      setActiveTab('market')
      loadMarketplace(true)
    } catch (e: any) {
      setSourceErr(e?.message || '保存市场源设置失败')
    } finally {
      setSavingSource(false)
    }
  }

  const resetMarketplaceSource = async () => {
    setSourceErr('')
    setSavingSource(true)
    try {
      await api('/api/v1/plugins/marketplace/source', {
        method: 'PUT',
        body: JSON.stringify({ registry_url: '', mirror_prefix: '' })
      })
      setSourceRegistryUrl('')
      setSourceMirrorPrefix('')
      setSourceOpen(false)
      toast.ok('已恢复官方默认源')
      setActiveTab('market')
      loadMarketplace(true)
    } catch (e: any) {
      setSourceErr(e?.message || '恢复默认源失败')
    } finally {
      setSavingSource(false)
    }
  }

  const installMarketPlugin = async (item: any) => {
    setInstallingMarketId(item.id)
    try {
      await api(`/api/v1/plugins/marketplace/${encodeURIComponent(item.id)}/install?async=1`, {
        method: 'POST',
        timeoutMs: 30_000
      })

      const deadline = Date.now() + 210_000
      while (Date.now() < deadline) {
        await new Promise((r) => window.setTimeout(r, 1200))
        const st = await api<{ status: string; error?: string }>(
          `/api/v1/plugins/marketplace/${encodeURIComponent(item.id)}/install-status`,
          { timeoutMs: 15_000 }
        )
        if (st?.status === 'succeeded') {
          toast.ok(item.state === 'update_available' ? `插件 ${item.name} 升级成功` : '安装成功，配置后即可启用')
          await Promise.all([load(), loadMarketplace(false, true)])
          return
        }
        if (st?.status === 'failed') {
          throw new Error(st.error || '安装失败')
        }
      }
      throw new Error('安装超时，请稍后刷新查看或配置加速镜像/网络代理')
    } catch (e: any) {
      toast.err(e?.message || '操作失败')
    } finally {
      setInstallingMarketId('')
    }
  }

  const startQRLogin = async (fieldKey: string, appOverride?: string) => {
    if (!selected) return
    const targetApp = appOverride ?? qrApp
    setQrFieldKey(fieldKey)
    setQrLoading(true)
    setQrErr('')
    setQrSessionId('')
    setQrImage('')
    setQrState('loading')
    setQrMessage('正在获取二维码…')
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
          toast.ok(`「${selected.name}」扫码登录成功`)
          load()
          window.setTimeout(() => {
            setQrFieldKey('')
          }, 800)
        } else if (st === 'expired' || st === 'canceled' || st === 'failed') {
          window.clearInterval(timer)
        }
      } catch (e: any) {
        if (!stopped) {
          setQrErr(e.message || '获取扫码状态失败')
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
      setInstallErr('仅支持 .tar.gz、.tgz、.zip 格式')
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
          setInstallErr('请选择插件包')
          return
        }
        const form = new FormData()
        form.append('file', installFile)
        await api('/api/v1/plugins/install', { method: 'POST', body: form, timeoutMs: 120_000 })
      } else {
        const trimmed = archivePath.trim()
        if (!trimmed) {
          setInstallErr('请输入插件包路径')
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
      toast.ok('安装成功，配置后即可启用')
      load()
      loadMarketplace(false, true)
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
      toast.ok(`已保存「${selected.name}」配置`)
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
      loadMarketplace(false, true)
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
          <button type="button" onClick={openSourceModal}>市场源</button>
          <button type="button" onClick={() => (activeTab === 'market' ? loadMarketplace(true) : load())}>刷新</button>
          <button type="button" className="primary" onClick={openInstallModal}>+ 本地安装</button>
        </div>
      </div>

      <div className="row" style={{ justifyContent: 'space-between', alignItems: 'center', flexWrap: 'wrap', gap: 10, marginBottom: 12 }}>
        <SegmentedControl
          options={[
            { value: 'installed', label: `已安装 (${plugins.length})` },
            { value: 'market', label: `插件市场${market ? ` (${market.items?.length ?? 0})` : ''}` }
          ]}
          value={activeTab}
          onChange={(tab) => {
            setActiveTab(tab)
            if (tab === 'market' && !market && !marketLoading) {
              loadMarketplace(false)
            }
          }}
          ariaLabel="插件管理视图"
        />
        {sandboxInfo && (
          <div className="summary-strip" aria-label="插件运行环境" style={{ marginBottom: 0 }}>
            <span className="summary-strip-item">
              协议 <code>yijie.plugin.v2</code>
            </span>
            <span className="summary-strip-item">
              安全隔离{' '}
              <span className={`tag ${sandboxInfo.level === 'strict' ? 'ok' : 'warn'}`}>
                {sandboxInfo.level === 'strict' ? '严格隔离' : sandboxInfo.level || '基础隔离'}
              </span>
            </span>
          </div>
        )}
      </div>

      {activeTab === 'installed' ? (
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
                                message: '卸载后将停止并移除该插件。',
                                confirmLabel: '卸载插件',
                                destructive: true
                              })
                              if (!ok) return
                              try {
                                await api(`/api/v1/plugins/${p.id}`, { method: 'DELETE' })
                                if (selected?.id === p.id) setSelected(null)
                                toast.ok(`插件 ${p.name} 已卸载`)
                                load()
                                loadMarketplace(false, true)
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
      ) : (
      <div className="card">
        <div className="card-header">
          <div className="row" style={{ gap: 12, flexWrap: 'wrap', alignItems: 'center' }}>
            <h2>插件市场</h2>
            {marketCategories.length > 0 && (
              <SegmentedControl
                options={[
                  { value: 'all', label: `全部 (${marketItems.length})` },
                  ...marketCategories.map((c) => ({ value: c.key, label: `${c.label} (${c.count})` }))
                ]}
                value={marketCategory}
                onChange={setMarketCategory}
                ariaLabel="插件分类"
              />
            )}
          </div>
          {market?.platform && (
            <span className="muted" style={{ fontSize: 12 }}>
              当前平台 <code>{market.platform}</code>
            </span>
          )}
        </div>
        {marketErr && (
          <div className="alert err" style={{ marginBottom: 12 }}>{marketErr}</div>
        )}
        {marketLoading && !market ? (
          <div className="empty-state">加载中…</div>
        ) : filteredMarketItems.length === 0 ? (
          <div className="empty-state">暂无可用插件</div>
        ) : (
          <div className="table-scroll">
            <table>
              <thead>
                <tr>
                  <th className="col-title">插件</th>
                  <th className="col-nowrap">版本</th>
                  <th className="col-tags">能力</th>
                  <th className="col-actions">操作</th>
                </tr>
              </thead>
              <tbody>
                {filteredMarketItems.map((item: any) => (
                  <tr key={item.id}>
                    <td data-label="插件" className="col-title">
                      <div><strong>{item.name}</strong></div>
                      {item.description && (
                        <div className="muted" style={{ fontSize: 12, marginTop: 2 }}>{item.description}</div>
                      )}
                    </td>
                    <td data-label="版本" className="col-nowrap">
                      <div>{item.version}</div>
                      {item.state === 'update_available' && item.installed_version && (
                        <div className="muted" style={{ fontSize: 12 }}>已装 {item.installed_version}</div>
                      )}
                    </td>
                    <td data-label="能力" className="col-tags">
                      <div className="tag-group">
                        {getV2Capabilities(item.capabilities).map((c) => renderCapabilityBadge(c))}
                      </div>
                    </td>
                    <td data-label="操作" className="col-actions">
                      <div className="table-actions">
                        {!item.compatible ? (
                          <span className="muted">不支持当前平台</span>
                        ) : item.state === 'installed' ? (
                          <span className="tag ok">已是最新</span>
                        ) : item.state === 'update_available' ? (
                          <LoadingButton
                            type="button"
                            className="tinted"
                            loading={installingMarketId === item.id}
                            loadingText="升级中…"
                            disabled={Boolean(installingMarketId && installingMarketId !== item.id)}
                            onClick={() => installMarketPlugin(item)}
                          >
                            升级
                          </LoadingButton>
                        ) : (
                          <LoadingButton
                            type="button"
                            className="primary"
                            loading={installingMarketId === item.id}
                            loadingText="安装中…"
                            disabled={Boolean(installingMarketId && installingMarketId !== item.id)}
                            onClick={() => installMarketPlugin(item)}
                          >
                            安装
                          </LoadingButton>
                        )}
                      </div>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </div>
      )}

      <Modal
        open={sourceOpen}
        title="市场源设置"
        width="min(540px, 100%)"
        onClose={() => !savingSource && setSourceOpen(false)}
        footer={
          <>
            <button type="button" disabled={savingSource} onClick={resetMarketplaceSource}>恢复默认</button>
            <button type="button" disabled={savingSource} onClick={() => setSourceOpen(false)}>取消</button>
            <LoadingButton type="submit" form="plugins-source-form" className="primary" loading={savingSource} loadingText="保存中…">
              保存
            </LoadingButton>
          </>
        }
      >
        {sourceErr && <div className="alert err" style={{ marginBottom: 0 }}>{sourceErr}</div>}
        <form id="plugins-source-form" onSubmit={saveMarketplaceSource} className="config-fields">
          <label>
            索引地址（留空使用官方源）
            <input
              type="url"
              value={sourceRegistryUrl}
              onChange={(e) => setSourceRegistryUrl(e.target.value)}
              placeholder={market?.source?.default_registry_url || 'https://github.com/wenfer/YiJie-plugins/releases/latest/download/registry.json'}
            />
          </label>
          <label>
            下载加速前缀（可选）
            <input
              type="url"
              value={sourceMirrorPrefix}
              onChange={(e) => setSourceMirrorPrefix(e.target.value)}
              placeholder="https://gh-proxy.com/"
            />
          </label>
        </form>
      </Modal>

      <Modal
        open={installOpen}
        title="安装插件"
        width="min(540px, 100%)"
        onClose={() => setInstallOpen(false)}
        footer={
          <>
            <button type="button" onClick={() => setInstallOpen(false)}>取消</button>
            <LoadingButton type="submit" form="plugins-install-form" className="primary" loading={installing} loadingText="安装中…">
              安装
            </LoadingButton>
          </>
        }
      >
        {installErr && <div className="alert err" style={{ marginBottom: 0 }}>{installErr}</div>}

        <div>
          <SegmentedControl
            options={[
              { value: 'upload', label: '上传安装包' },
              { value: 'path', label: '服务器路径' }
            ]}
            value={installMode}
            onChange={(mode) => { setInstallMode(mode); setInstallErr('') }}
            ariaLabel="安装方式"
          />
        </div>

        <form id="plugins-install-form" onSubmit={installArchive} className="config-fields">
          {installMode === 'upload' ? (
            <FileDropzone
              accept=".tar.gz,.tgz,.zip"
              file={installFile}
              title="点击或拖拽上传插件包"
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

        </form>
      </Modal>

      <Modal
        open={Boolean(enableTarget)}
        title={enableTarget ? `启用插件：${enableTarget.name}` : '启用插件'}
        subtitle={enableTarget ? `${enableTarget.id} · ${enableTarget.version}` : undefined}
        width="min(560px, 100%)"
        onClose={() => setEnableTarget(null)}
        footer={
          enableTarget ? (
            <>
              <button type="button" onClick={() => setEnableTarget(null)}>取消</button>
              <LoadingButton
                type="button"
                className="primary"
                loading={enabling}
                loadingText="启用中…"
                disabled={!riskConfirm || (sandboxInfo && sandboxInfo.level !== 'strict' && !degradedConfirm)}
                onClick={confirmEnable}
              >
                确认启用
              </LoadingButton>
            </>
          ) : undefined
        }
      >
        {enableTarget && (
          <>
            <div className="plugin-perm-list">
              <div className="plugin-perm-row">
                <span className="plugin-perm-label">插件能力</span>
                <div className="tag-group">
                  {getV2Capabilities(enableTarget.capabilities).length > 0
                    ? getV2Capabilities(enableTarget.capabilities).map((c) => renderCapabilityBadge(c))
                    : <span>无</span>}
                </div>
              </div>
              <div className="plugin-perm-row">
                <span className="plugin-perm-label">允许联网域名</span>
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
                <span>已知悉上述权限并确认启用</span>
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
                    当前仅基础隔离，确认继续
                  </span>
                </label>
              )}
            </div>

          </>
        )}
      </Modal>

      <Modal
        open={Boolean(selected)}
        title={selected?.name || '插件配置与详情'}
        subtitle={selected ? `${selected.id} · ${selected.version} · 联网域名：${(selected.permissions?.network_domains || []).join(', ') || '无'}` : undefined}
        width="min(660px, 100%)"
        onClose={() => setSelected(null)}
        footer={
          selected ? (
            detailTab === 'config' && (selected.config_schema || []).length > 0 ? (
              <>
                <button type="button" onClick={() => setSelected(null)}>取消</button>
                <LoadingButton type="submit" form="plugins-config-form" className="primary" loading={savingCfg} loadingText="保存中…">
                  保存配置
                </LoadingButton>
              </>
            ) : detailTab === 'upgrade' ? (
              <>
                <button type="button" onClick={() => setSelected(null)}>取消</button>
                <LoadingButton type="submit" form="plugins-upgrade-form" className="primary" loading={upgrading} loadingText="升级中…">
                  升级
                </LoadingButton>
              </>
            ) : detailTab === 'logs' ? (
              <button type="button" onClick={refreshLogs}>刷新日志</button>
            ) : undefined
          ) : undefined
        }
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
              <form id="plugins-config-form" onSubmit={savePluginConfig} className="config-fields">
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
                  <div className="empty-state">无需配置</div>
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
                                    title={selected.status !== 'running' ? '请先启用插件' : '扫码获取'}
                                    onClick={() => startQRLogin(f.key)}
                                  >
                                    扫码获取
                                  </button>
                                )}
                                {isRemoteDir && (
                                  <button
                                    type="button"
                                    disabled={selected.status !== 'running'}
                                    title={selected.status !== 'running' ? '请先启用插件' : '浏览云端目录'}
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
              </form>
            )}

            {detailTab === 'upgrade' && (
              <form id="plugins-upgrade-form" onSubmit={upgradePlugin} className="config-fields">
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
                    title="点击或拖拽上传升级包"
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
              </form>
            )}

            {detailTab === 'logs' && (
              <div className="config-fields">
                <div className="log-box">{logs.length ? logs.join('\n') : '暂无运行日志'}</div>
              </div>
            )}
          </>
        )}
      </Modal>

      <Modal
        open={Boolean(selected && qrFieldKey)}
        title="扫码登录"
        width="min(420px, 100%)"
        onClose={() => setQrFieldKey('')}
        footer={
          selected && Boolean(qrFieldKey) ? (
            <button type="button" onClick={() => startQRLogin(qrFieldKey)}>刷新二维码</button>
          ) : undefined
        }
      >
        {selected && Boolean(qrFieldKey) && (
          <>
            {isPan115Selected && (
              <div className="row" style={{ justifyContent: 'space-between' }}>
                <span className="muted" style={{ fontSize: 12 }}>登录设备</span>
                <select
                  value={qrApp}
                  onChange={(e) => {
                    const nextApp = e.target.value
                    setQrApp(nextApp)
                    startQRLogin(qrFieldKey, nextApp)
                  }}
                  style={{ width: 170, minHeight: 34, height: 34 }}
                >
                  <option value="web">网页端（推荐）</option>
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
                <div className="muted" style={{ padding: '48px 0' }}>正在生成二维码…</div>
              ) : qrImage ? (
                <img src={qrImage} alt="登录二维码" className="qr-auth-img" />
              ) : (
                <div className="muted" style={{ padding: '48px 0' }}>二维码暂不可用</div>
              )}
              <span className={`tag ${qrState === 'confirmed' ? 'ok' : qrState === 'expired' || qrState === 'canceled' || qrState === 'failed' ? 'err' : qrState === 'scanned' ? 'warn' : ''}`}>
                {qrMessage || '等待扫码…'}
              </span>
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
