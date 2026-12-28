import React, { useEffect, useState } from 'react'
import { api } from '../lib/api'
import { formatBytes } from '../lib/format'
import { useToast } from '../hooks/useToast'
import { useConfirm } from '../hooks/useConfirm'
import { usePluginTask } from '../hooks/usePluginTask'
import { pluginStatusLabel } from '../lib/labels'
import DirPickerModal from '../components/DirPickerModal'
import Modal from '../components/Modal'
import PluginInstallProgressModal, {
  type PluginInstallTaskState
} from '../components/PluginInstallProgressModal'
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
  catalog: { label: '片单刮削', title: '提供片单推荐与元数据', className: 'tag cap-catalog' },
  storage: { label: '网盘存储', title: '连接网盘目录并获取播放地址', className: 'tag cap-storage' },
  resolver: { label: '资源搜索', title: '按影片检索可用资源', className: 'tag cap-resolver' },
  transfer: { label: '下载转存', title: '执行离线下载或转存入库', className: 'tag cap-transfer' },
  'auth.qrcode': { label: '扫码登录', title: '支持二维码授权登录', className: 'tag cap-qrauth' }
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
  const [pluginTimeoutSec, setPluginTimeoutSec] = useState('10')
  const [pluginMaxMemoryMB, setPluginMaxMemoryMB] = useState('0')
  const [pluginUpdateCheckIntervalHours, setPluginUpdateCheckIntervalHours] = useState('24')
  const [togglingAutoUpdateId, setTogglingAutoUpdateId] = useState('')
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
  const [enablingPluginId, setEnablingPluginId] = useState('')
  const [enableErr, setEnableErr] = useState('')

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

  const {
    task: installTask,
    setTask: setInstallTask,
    open: installProgressOpen,
    setOpen: setInstallProgressOpen,
    openRef: installProgressOpenRef,
    retryTarget: installRetryTarget,
    setRetryTarget: setInstallRetryTarget,
    failTask,
    subscribeTask,
    uploadArchiveWithProgress
  } = usePluginTask({
    onRefreshPlugins: load,
    onRefreshMarketplace: () => loadMarketplace(false, true)
  })

  const clearTaskFlags = () => {
    setInstalling(false)
    setInstallingMarketId('')
    setEnabling(false)
    setEnablingPluginId('')
  }

  const hasRunningTask = Boolean(installing || installingMarketId || enabling || enablingPluginId)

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
    try {
      const cfg = await api('/api/v1/plugins/settings')
      setSourceRegistryUrl(cfg?.plugin_registry_url || market?.source?.custom_registry_url || '')
      setSourceMirrorPrefix(cfg?.plugin_mirror_prefix || market?.source?.mirror_prefix || '')
      setPluginTimeoutSec(String(cfg?.plugin_timeout_sec ?? 10))
      setPluginMaxMemoryMB(String(cfg?.plugin_max_memory_mb ?? 0))
      setPluginUpdateCheckIntervalHours(String(cfg?.plugin_update_check_interval_hours ?? 24))
    } catch {
      setSourceRegistryUrl(market?.source?.custom_registry_url || '')
      setSourceMirrorPrefix(market?.source?.mirror_prefix || '')
      setPluginTimeoutSec('10')
      setPluginMaxMemoryMB('0')
      setPluginUpdateCheckIntervalHours('24')
    }
    setSourceOpen(true)
  }

  const saveMarketplaceSource = async (e: React.FormEvent) => {
    e.preventDefault()
    setSourceErr('')
    const timeoutVal = Math.max(1, Number.parseInt(pluginTimeoutSec, 10) || 10)
    const memVal = Number.parseInt(pluginMaxMemoryMB, 10) || 0
    if (memVal !== 0 && (memVal < 64 || memVal > 2048)) {
      setSourceErr('单插件内存上限需为 0（按插件声明）或 64–2048 MB')
      return
    }
    const parsedInterval = Number.parseInt(pluginUpdateCheckIntervalHours, 10)
    const intervalVal = Number.isNaN(parsedInterval) ? 24 : parsedInterval
    setSavingSource(true)
    try {
      await api('/api/v1/plugins/settings', {
        method: 'PUT',
        body: JSON.stringify({
          plugin_registry_url: sourceRegistryUrl.trim(),
          plugin_mirror_prefix: sourceMirrorPrefix.trim(),
          plugin_timeout_sec: timeoutVal,
          plugin_max_memory_mb: memVal,
          plugin_update_check_interval_hours: intervalVal
        })
      })
      setSourceOpen(false)
      toast.ok('插件设置已保存')
      loadMarketplace(true)
    } catch (e: any) {
      setSourceErr(e?.message || '保存插件设置失败')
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
    if (installingMarketId === item.id && installTask?.plugin_id === item.id) {
      setInstallProgressOpen(true)
      return
    }
    if (hasRunningTask) {
      toast.show('已有插件任务正在进行中，请稍候', 'info')
      return
    }
    const isUpgrade = item.state === 'update_available'
    const nowIso = new Date().toISOString()
    setInstallingMarketId(item.id)
    setInstallRetryTarget({ kind: 'marketplace', item })
    setInstallTask({
      plugin_id: item.id,
      plugin_name: item.name,
      version: item.version,
      source: 'marketplace',
      action: isUpgrade ? 'upgrade' : 'install',
      status: 'running',
      stage: 'preparing',
      stage_label: '正在提交安装任务…',
      progress: 0,
      started_at: nowIso,
      updated_at: nowIso,
      logs: [
        {
          seq: 1,
          timestamp: nowIso,
          level: 'info',
          message: `发起${isUpgrade ? '升级' : '安装'}请求: ${item.name} (${item.id})`
        }
      ]
    })
    setInstallProgressOpen(true)

    try {
      let confirmToken = ''
      if (isUpgrade) {
        const preview = await api<{
          requires_confirmation?: boolean
          added_permissions?: string[]
          confirm_token?: string
        }>(`/api/v1/plugins/marketplace/${encodeURIComponent(item.id)}/upgrade-preview`, {
          timeoutMs: 60_000
        })
        if (preview?.requires_confirmation) {
          const delta = (preview.added_permissions || []).map((p) => `• ${p}`).join('\n')
          const ok = window.confirm(
            `插件 ${item.name} 新版本请求扩张沙箱权限：\n${delta}\n\n请核验来源与权限后确认升级。`
          )
          if (!ok) {
            setInstallingMarketId('')
            setInstallRetryTarget(null)
            setInstallTask(null)
            return
          }
          confirmToken = preview.confirm_token || ''
        }
      }
      const st = await api<PluginInstallTaskState>(
        `/api/v1/plugins/marketplace/${encodeURIComponent(item.id)}/install?async=1`,
        {
          method: 'POST',
          body: JSON.stringify({ confirm_token: confirmToken }),
          timeoutMs: 30_000
        }
      )
      if (!st?.task_id) {
        throw new Error('服务端未返回安装任务 ID')
      }
      setInstallTask(st)
      subscribeTask(st.task_id, { isUpgrade, onFinished: clearTaskFlags })
    } catch (e: any) {
      if (e?.status === 409) {
        try {
          const cur = await api<PluginInstallTaskState>(
            `/api/v1/plugins/marketplace/${encodeURIComponent(item.id)}/install-status`,
            { timeoutMs: 15_000 }
          )
          if (cur?.task_id) {
            setInstallTask(cur)
            subscribeTask(cur.task_id, { isUpgrade, onFinished: clearTaskFlags })
            return
          }
        } catch {
          // Fall through to error display
        }
      }
      setInstallingMarketId('')
      failTask('启动安装失败', e?.message || '操作失败')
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
    if (hasRunningTask) {
      setInstallErr('已有插件任务正在进行中，请稍候')
      return
    }

    if (installMode === 'upload') {
      if (!installFile) {
        setInstallErr('请选择插件包')
        return
      }
      setInstallOpen(false)
      setInstalling(true)
      uploadArchiveWithProgress(installFile, {
        onUploaded: () => setInstallFile(null),
        onFinished: clearTaskFlags
      })
      return
    }

    const trimmed = archivePath.trim()
    if (!trimmed) {
      setInstallErr('请输入插件包路径')
      return
    }
    const startedAt = new Date().toISOString()
    setInstallOpen(false)
    setInstalling(true)
    setInstallRetryTarget({ kind: 'local', mode: 'path' })
    setInstallTask({
      plugin_id: '',
      plugin_name: trimmed.split('/').pop() || trimmed,
      source: 'path',
      action: 'install',
      status: 'running',
      stage: 'preparing',
      stage_label: '正在提交安装任务…',
      progress: 0,
      started_at: startedAt,
      updated_at: startedAt,
      logs: [
        {
          seq: 1,
          timestamp: startedAt,
          level: 'info',
          message: `发起服务器路径安装: ${trimmed}`
        }
      ]
    })
    setInstallProgressOpen(true)

    try {
      const st = await api<PluginInstallTaskState>('/api/v1/plugins/install?async=1', {
        method: 'POST',
        body: JSON.stringify({ archive_path: trimmed })
      })
      if (!st?.task_id) {
        throw new Error('服务端未返回安装任务 ID')
      }
      setArchivePath('')
      setInstallTask(st)
      subscribeTask(st.task_id, { onFinished: clearTaskFlags })
    } catch (e: any) {
      setInstalling(false)
      failTask('安装失败', e?.message || '安装失败')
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

  const startEnablePlugin = async (target: any, riskConfirmedVal: boolean, degradedConfirmedVal: boolean) => {
    if (hasRunningTask && enablingPluginId !== target.id) {
      toast.show('已有插件任务正在进行中，请稍候', 'info')
      return
    }
    setEnableErr('')
    setEnabling(true)
    setEnablingPluginId(target.id)
    setInstallRetryTarget({
      kind: 'enable',
      plugin: target,
      riskConfirmed: riskConfirmedVal,
      degradedConfirmed: degradedConfirmedVal
    })
    try {
      const st = await api<PluginInstallTaskState>(
        `/api/v1/plugins/${encodeURIComponent(target.id)}/enable?async=1`,
        {
          method: 'POST',
          timeoutMs: 30_000,
          body: JSON.stringify({
            risk_confirmed: riskConfirmedVal,
            degraded_confirmed: degradedConfirmedVal
          })
        }
      )
      if (!st?.task_id) {
        throw new Error('服务端未返回启用任务 ID')
      }
      setEnableTarget(null)
      setInstallTask(st)
      setInstallProgressOpen(true)
      subscribeTask(st.task_id, { onFinished: clearTaskFlags })
    } catch (e: any) {
      const msg = e?.message || '启用插件失败'
      setEnableErr(msg)
      setEnabling(false)
      setEnablingPluginId('')
      if (installProgressOpenRef.current) {
        failTask('启用失败', msg)
      }
      toast.err(msg)
      void load()
    }
  }

  const confirmEnable = async () => {
    if (!enableTarget || !riskConfirm) return
    if (sandboxInfo && sandboxInfo.level !== 'strict' && !degradedConfirm) return
    await startEnablePlugin(enableTarget, true, degradedConfirm)
  }

  const togglePluginAutoUpdate = async (p: any, next: boolean) => {
    setTogglingAutoUpdateId(p.id)
    try {
      await api(`/api/v1/plugins/${encodeURIComponent(p.id)}/auto-update`, {
        method: 'PUT',
        body: JSON.stringify({ auto_update: next })
      })
      setPlugins((prev) => prev.map((item) => (item.id === p.id ? { ...item, auto_update: next } : item)))
      toast.ok(next ? `已开启 ${p.name} 自动更新` : `已关闭 ${p.name} 自动更新`)
    } catch (e: any) {
      toast.err(e?.message || '更新自动更新设置失败')
    } finally {
      setTogglingAutoUpdateId('')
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
          <button type="button" onClick={openSourceModal}>插件设置</button>
          <button type="button" onClick={() => (activeTab === 'market' ? loadMarketplace(true) : load())}>刷新</button>
          <button type="button" className="primary" disabled={hasRunningTask} onClick={openInstallModal}>+ 本地安装</button>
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
                  <th className="col-nowrap">自动更新</th>
                  <th className="col-actions">操作</th>
                </tr>
              </thead>
              <tbody>
                {plugins.map((p) => (
                    <tr key={p.id}>
                      <td data-label="插件" className="col-title">
                        <strong>{p.name}</strong>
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
                      <td data-label="自动更新" className="col-nowrap">
                        <input
                          type="checkbox"
                          role="switch"
                          aria-checked={Boolean(p.auto_update)}
                          aria-label={`自动更新 ${p.name}`}
                          className="switch-input"
                          checked={Boolean(p.auto_update)}
                          disabled={togglingAutoUpdateId === p.id}
                          onChange={(e) => togglePluginAutoUpdate(p, e.target.checked)}
                        />
                      </td>
                      <td data-label="操作" className="col-actions">
                        <div className="table-actions">
                          <button type="button" onClick={() => inspectPlugin(p)}>管理</button>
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
                          ) : enablingPluginId === p.id ? (
                            <button
                              type="button"
                              className="tinted"
                              onClick={() => setInstallProgressOpen(true)}
                            >
                              <span className="btn-content">
                                <span className="spinner" aria-hidden="true" />
                                查看进度
                              </span>
                            </button>
                          ) : (
                            <button
                              type="button"
                              className="tinted"
                              disabled={hasRunningTask}
                              onClick={() => {
                                setEnableErr('')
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
                        ) : installingMarketId === item.id ? (
                          <button
                            type="button"
                            className="tinted"
                            onClick={() => setInstallProgressOpen(true)}
                          >
                            <span className="btn-content">
                              <span className="spinner" aria-hidden="true" />
                              查看进度
                            </span>
                          </button>
                        ) : item.state === 'update_available' ? (
                          <button
                            type="button"
                            className="tinted"
                            disabled={hasRunningTask}
                            onClick={() => installMarketPlugin(item)}
                          >
                            升级
                          </button>
                        ) : (
                          <button
                            type="button"
                            className="primary"
                            disabled={hasRunningTask}
                            onClick={() => installMarketPlugin(item)}
                          >
                            安装
                          </button>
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
        title="插件与市场源设置"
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
          <div className="settings-fields-2col">
            <label>
              插件调用超时（秒）
              <input
                type="number"
                min={1}
                value={pluginTimeoutSec}
                onChange={(e) => setPluginTimeoutSec(e.target.value)}
              />
            </label>
            <label>
              单插件内存上限（MB）
              <input
                type="number"
                min={0}
                max={2048}
                value={pluginMaxMemoryMB}
                onChange={(e) => setPluginMaxMemoryMB(e.target.value)}
              />
              <span className="field-hint">0 表示沿用插件默认值（256 MB），修改后重启插件生效</span>
            </label>
          </div>
          <label>
            市场索引地址（留空使用官方源）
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
          <label>
            更新检查周期
            <select
              value={pluginUpdateCheckIntervalHours}
              onChange={(e) => setPluginUpdateCheckIntervalHours(e.target.value)}
            >
              <option value="0">关闭</option>
              <option value="6">每 6 小时</option>
              <option value="12">每 12 小时</option>
              <option value="24">每 24 小时</option>
              <option value="168">每 7 天</option>
              {!['0', '6', '12', '24', '168'].includes(pluginUpdateCheckIntervalHours) &&
                Number.parseInt(pluginUpdateCheckIntervalHours, 10) > 0 && (
                  <option value={pluginUpdateCheckIntervalHours}>
                    每 {pluginUpdateCheckIntervalHours} 小时
                  </option>
                )}
            </select>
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
        dismissOnBackdrop={!enabling}
        onClose={() => !enabling && setEnableTarget(null)}
        footer={
          enableTarget ? (
            <>
              <button type="button" disabled={enabling} onClick={() => setEnableTarget(null)}>取消</button>
              <LoadingButton
                type="button"
                className="primary"
                loading={enabling}
                loadingText="提交中…"
                disabled={!riskConfirm}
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
            {enableErr && <div className="alert err" style={{ marginBottom: 0 }}>{enableErr}</div>}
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
                  <span className="plugin-perm-label">资源上限</span>
                  <div>
                    {(() => {
                      const rl = enableTarget.permissions.resource_limits
                      const declaredMem = Number(rl.max_memory_mb || 0)
                      const globalCap = Number(sandboxInfo?.plugin_max_memory_mb || 0)
                      let memText = ''
                      if (declaredMem > 0) {
                        if (globalCap >= 64 && globalCap < declaredMem) {
                          memText = `内存 ${globalCap} MB（全局收紧，插件声明 ${declaredMem} MB）`
                        } else {
                          memText = `内存 ${declaredMem} MB`
                        }
                      } else if (globalCap >= 64 && globalCap < 256) {
                        memText = `内存 ${globalCap} MB（全局上限）`
                      }
                      return (
                        [
                          memText,
                          rl.max_cpu_milli ? `CPU ${rl.max_cpu_milli}m` : '',
                          rl.max_pids ? `进程 ${rl.max_pids}` : ''
                        ]
                          .filter(Boolean)
                          .join(' · ') || '默认'
                      )
                    })()}
                  </div>
                </div>
              )}
            </div>

            <div className="config-fields" style={{ gap: 10 }}>
              <label className="row" style={{ gap: 8, margin: 0 }}>
                <input
                  type="checkbox"
                  checked={riskConfirm}
                  onChange={(e) => {
                    setRiskConfirm(e.target.checked)
                    setDegradedConfirm(e.target.checked)
                  }}
                  style={{ width: 'auto' }}
                />
                <span>
                  已知悉上述权限并确认启用
                  {sandboxInfo && sandboxInfo.level !== 'strict' ? '（当前环境仅基础隔离）' : ''}
                </span>
              </label>
            </div>

          </>
        )}
      </Modal>

      <Modal
        open={Boolean(selected)}
        title={selected?.name || '插件管理'}
        subtitle={selected ? `${selected.id} · ${selected.version}` : undefined}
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
                                    title={selected.status !== 'running' ? '请先启用插件' : '浏览网盘目录'}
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
          title="选择网盘目录"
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

      <PluginInstallProgressModal
        open={installProgressOpen}
        task={installTask}
        onClose={() => setInstallProgressOpen(false)}
        onRetry={
          installRetryTarget
            ? () => {
                if (installRetryTarget.kind === 'marketplace') {
                  void installMarketPlugin(installRetryTarget.item)
                } else if (installRetryTarget.kind === 'enable') {
                  void startEnablePlugin(
                    installRetryTarget.plugin,
                    installRetryTarget.riskConfirmed,
                    installRetryTarget.degradedConfirmed
                  )
                } else {
                  setInstallProgressOpen(false)
                  setInstallMode(installRetryTarget.mode)
                  setInstallErr('')
                  setInstallOpen(true)
                }
              }
            : undefined
        }
        onConfigure={async (pluginId) => {
          setInstallProgressOpen(false)
          setActiveTab('installed')
          try {
            const list = await api<any[]>('/api/v1/plugins')
            const items = list || []
            setPlugins(items)
            const target = items.find((p) => p.id === pluginId)
            if (target) {
              void inspectPlugin(target)
            }
          } catch (e: any) {
            toast.err(e?.message || '刷新插件列表失败')
          }
        }}
      />
    </div>
  )
}
