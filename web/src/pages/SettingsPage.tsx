import React, { useEffect, useState } from 'react'
import {
  api,
  createNotificationChannel,
  deleteNotificationChannel,
  listNotificationChannels,
  testNotificationChannel,
  updateNotificationChannel,
  type NotificationChannel,
  type NotificationChannelKind
} from '../lib/api'
import { useToast } from '../hooks/useToast'
import { useConfirm } from '../hooks/useConfirm'
import { taskStatusLabel } from '../lib/labels'
import DirPickerModal from '../components/DirPickerModal'
import Modal from '../components/Modal'
import SegmentedControl from '../components/SegmentedControl'
import SwitchCard from '../components/SwitchCard'
import LoadingButton from '../components/LoadingButton'
import { SkeletonCard } from '../components/Skeleton'

const CHANNEL_KIND_OPTIONS: ReadonlyArray<{ value: NotificationChannelKind; label: string; endpointPlaceholder: string }> = [
  { value: 'webhook', label: 'Webhook', endpointPlaceholder: 'https://example.com/webhook' },
  { value: 'telegram', label: 'Telegram', endpointPlaceholder: 'https://api.telegram.org/bot<token>/sendMessage?chat_id=<id>' },
  { value: 'feishu', label: '飞书', endpointPlaceholder: 'https://open.feishu.cn/open-apis/bot/v2/hook/...' },
  { value: 'wecom', label: '企业微信', endpointPlaceholder: 'https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=...' }
]

const NOTIFICATION_EVENTS: ReadonlyArray<{ key: string; label: string }> = [
  { key: 'intent.fulfilled', label: '入库完成' },
  { key: 'intent.awaiting_confirm', label: '待人工确认' },
  { key: 'intent.failed', label: '入库失败' },
  { key: 'source.mounted', label: '新片源挂载' }
]

function channelKindLabel(kind: string): string {
  return CHANNEL_KIND_OPTIONS.find((o) => o.value === kind)?.label || kind
}

function eventLabel(key: string): string {
  return NOTIFICATION_EVENTS.find((e) => e.key === key)?.label || key
}

function formatNotifyTime(raw?: string): string {
  if (!raw) return '-'
  const d = new Date(raw)
  if (Number.isNaN(d.getTime())) return raw
  return d.toLocaleString('zh-CN', {
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
    second: '2-digit',
    hour12: false
  })
}

function parseNumber(raw: string, fallback: number, float = false): number {
  const n = float ? parseFloat(raw) : parseInt(raw, 10)
  return Number.isFinite(n) ? n : fallback
}

export default function SettingsPage() {
  const [tab, setTab] = useState<'general' | 'notifications' | 'backup' | 'ops'>('general')
  const [settings, setSettings] = useState<any>(null)
  const [channels, setChannels] = useState<NotificationChannel[]>([])
  const [chModalOpen, setChModalOpen] = useState(false)
  const [editingChannel, setEditingChannel] = useState<NotificationChannel | null>(null)
  const [chName, setChName] = useState('')
  const [chKind, setChKind] = useState<NotificationChannelKind>('webhook')
  const [chEndpoint, setChEndpoint] = useState('')
  const [chSecret, setChSecret] = useState('')
  const [chEvents, setChEvents] = useState<string[]>([
    'intent.fulfilled',
    'intent.awaiting_confirm',
    'intent.failed'
  ])
  const [chEnabled, setChEnabled] = useState(true)
  const [chSaving, setChSaving] = useState(false)
  const [chErr, setChErr] = useState('')
  const [chBusyKey, setChBusyKey] = useState('')
  const [serverName, setServerName] = useState('YiJie')
  const [logLevel, setLogLevel] = useState('info')
  const [enableThumbs, setEnableThumbs] = useState(true)
  const [enableUdpDiscovery, setEnableUdpDiscovery] = useState(true)
  const [enableQuickConnect, setEnableQuickConnect] = useState(true)
  const [playedThresholdPct, setPlayedThresholdPct] = useState('90')
  const [resumeMinPct, setResumeMinPct] = useState('5')
  const [directLinkTTL, setDirectLinkTTL] = useState('3600')
  const [pluginTimeoutSec, setPluginTimeoutSec] = useState('10')
  const [trustedProxiesText, setTrustedProxiesText] = useState('')
  const [allowedLanHostsText, setAllowedLanHostsText] = useState('')
  const [mediaDirsText, setMediaDirsText] = useState('')
  const [dirPickerOpen, setDirPickerOpen] = useState(false)
  const [logs, setLogs] = useState<string[]>([])
  const [tasksList, setTasksList] = useState<any[]>([])
  const [backups, setBackups] = useState<any[]>([])
  const [bundleText, setBundleText] = useState('')
  const [unifiedBase64, setUnifiedBase64] = useState('')
  const [unifiedPreflight, setUnifiedPreflight] = useState<any>(null)
  const [unifiedRestoreRep, setUnifiedRestoreRep] = useState<any>(null)
  const [validateDirs, setValidateDirs] = useState(false)
  const [preflightRep, setPreflightRep] = useState<any>(null)
  const [refills, setRefills] = useState<Record<string, string>>({})
  const [importRep, setImportRep] = useState<any>(null)
  const [saving, setSaving] = useState(false)
  const [err, setErr] = useState('')
  const toast = useToast()
  const confirm = useConfirm()

  const loadChannels = async () => {
    try {
      const list = await listNotificationChannels()
      setChannels(list)
    } catch {
      // ignore if notifications endpoint is unavailable
    }
  }

  const load = async () => {
    try {
      const [s, l, t, b, ch] = await Promise.all([
        api('/api/v1/system/settings'),
        api('/api/v1/system/logs'),
        api('/api/v1/system/tasks'),
        api('/api/v1/system/backups'),
        listNotificationChannels().catch(() => [] as NotificationChannel[])
      ])
      setSettings(s)
      setChannels(ch)
      setServerName(s.server_name)
      setLogLevel(s.log_level)
      setEnableThumbs(Boolean(s.enable_preview_thumbnails))
      setEnableUdpDiscovery(s.enable_udp_discovery !== false)
      setEnableQuickConnect(s.enable_quick_connect !== false)
      setPlayedThresholdPct(String(s.played_threshold_pct ?? 90))
      setResumeMinPct(String(s.resume_min_pct ?? 5))
      setDirectLinkTTL(String(s.direct_link_max_ttl_sec ?? 3600))
      setPluginTimeoutSec(String(s.plugin_timeout_sec ?? 10))
      setTrustedProxiesText(Array.isArray(s.trusted_proxies) ? s.trusted_proxies.join(', ') : '')
      setAllowedLanHostsText(Array.isArray(s.allowed_lan_hosts) ? s.allowed_lan_hosts.join(', ') : '')
      setMediaDirsText(Array.isArray(s.media_dirs) ? s.media_dirs.join('\n') : '')
      setLogs(l?.lines || [])
      setTasksList(t || [])
      setBackups(b || [])
      setErr('')
    } catch (e: any) { setErr(e.message) }
  }

  const loadOps = async () => {
    try {
      const [l, t] = await Promise.all([
        api('/api/v1/system/logs'),
        api('/api/v1/system/tasks')
      ])
      setLogs(l?.lines || [])
      setTasksList(t || [])
    } catch (e: any) { toast.err(e.message) }
  }

  useEffect(() => { load() }, [])

  const openCreateChannelModal = () => {
    setEditingChannel(null)
    setChName('')
    setChKind('webhook')
    setChEndpoint('')
    setChSecret('')
    setChEvents(['intent.fulfilled', 'intent.awaiting_confirm', 'intent.failed'])
    setChEnabled(true)
    setChErr('')
    setChModalOpen(true)
  }

  const openEditChannelModal = (ch: NotificationChannel) => {
    setEditingChannel(ch)
    setChName(ch.name)
    setChKind(ch.kind)
    setChEndpoint('')
    setChSecret('')
    setChEvents(Array.isArray(ch.events) ? ch.events : [])
    setChEnabled(Boolean(ch.enabled))
    setChErr('')
    setChModalOpen(true)
  }

  const toggleChannelEvent = (evKey: string, checked: boolean) => {
    setChEvents((prev) => {
      if (checked) return prev.includes(evKey) ? prev : [...prev, evKey]
      return prev.filter((k) => k !== evKey)
    })
  }

  const saveChannel = async (e: React.FormEvent) => {
    e.preventDefault()
    if (!chName.trim()) {
      setChErr('请填写渠道名称')
      return
    }
    if (!editingChannel && !chEndpoint.trim()) {
      setChErr('请填写推送目标地址')
      return
    }
    setChSaving(true)
    setChErr('')
    try {
      const payload = {
        name: chName.trim(),
        kind: chKind,
        endpoint: chEndpoint.trim() || undefined,
        secret: chSecret.trim() || undefined,
        events: chEvents,
        enabled: chEnabled
      }
      if (editingChannel) {
        await updateNotificationChannel(editingChannel.id, payload)
        toast.ok(`通知渠道「${chName.trim()}」已更新`)
      } else {
        await createNotificationChannel(payload)
        toast.ok(`通知渠道「${chName.trim()}」已创建`)
      }
      setChModalOpen(false)
      await loadChannels()
    } catch (e: any) {
      setChErr(e?.message || '保存失败')
    } finally {
      setChSaving(false)
    }
  }

  const handleTestChannel = async (ch: NotificationChannel) => {
    setChBusyKey(`test:${ch.id}`)
    try {
      const res = await testNotificationChannel(ch.id)
      toast.ok(res?.message || `已向「${ch.name}」发送测试通知`)
      await loadChannels()
    } catch (e: any) {
      toast.err(e?.message || '测试发送失败')
      await loadChannels()
    } finally {
      setChBusyKey('')
    }
  }

  const handleDeleteChannel = async (ch: NotificationChannel) => {
    const ok = await confirm({
      title: `删除通知渠道「${ch.name}」？`,
      confirmLabel: '删除渠道',
      destructive: true
    })
    if (!ok) return
    setChBusyKey(`del:${ch.id}`)
    try {
      await deleteNotificationChannel(ch.id)
      toast.ok(`已删除通知渠道「${ch.name}」`)
      await loadChannels()
    } catch (e: any) {
      toast.err(e?.message || '删除失败')
    } finally {
      setChBusyKey('')
    }
  }

  const save = async (e: React.FormEvent) => {
    e.preventDefault()
    setSaving(true)
    try {
      const mediaDirs = mediaDirsText.split('\n').map(d => d.trim()).filter(Boolean)
      const splitList = (raw: string) => raw.split(/[,，\n]/).map(x => x.trim()).filter(Boolean)
      await api('/api/v1/system/settings', {
        method: 'PUT',
        body: JSON.stringify({
          server_name: serverName,
          log_level: logLevel,
          enable_preview_thumbnails: enableThumbs,
          enable_udp_discovery: enableUdpDiscovery,
          enable_quick_connect: enableQuickConnect,
          played_threshold_pct: parseNumber(playedThresholdPct, 90, true),
          resume_min_pct: parseNumber(resumeMinPct, 5, true),
          direct_link_max_ttl_sec: parseNumber(directLinkTTL, 3600),
          plugin_timeout_sec: parseNumber(pluginTimeoutSec, 10),
          trusted_proxies: splitList(trustedProxiesText),
          allowed_lan_hosts: splitList(allowedLanHostsText),
          media_dirs: mediaDirs
        })
      })
      toast.ok('系统设置已保存')
    } catch (e: any) { toast.err(e.message) }
    finally { setSaving(false) }
  }

  const triggerBackup = async () => {
    try {
      const r = await api('/api/v1/system/backup', { method: 'POST' })
      toast.ok(`数据库快照已创建：${r.backup_path}`)
      const b = await api('/api/v1/system/backups')
      setBackups(b || [])
    } catch (e: any) { toast.err(e.message) }
  }

  const verifyRestoreBackup = async (name: string) => {
    try {
      const r = await api('/api/v1/system/backups/restore', {
        method: 'POST',
        body: JSON.stringify({ backup_name: name })
      })
      toast.ok(r.message)
    } catch (e: any) { toast.err(e.message) }
  }

  const exportConfigBundle = async () => {
    setImportRep(null)
    try {
      const b = await api('/api/v1/system/config-bundle/export')
      const txt = JSON.stringify(b, null, 2)
      setBundleText(txt)
      setPreflightRep(null)
      try {
        const blob = new Blob([txt], { type: 'application/json' })
        const url = URL.createObjectURL(blob)
        const a = document.createElement('a')
        a.href = url
        a.download = 'yijie-config-bundle.json'
        a.click()
        URL.revokeObjectURL(url)
      } catch {}
      toast.ok('已导出配置包（yijie-config-bundle.json）')
    } catch (e: any) { toast.err(e.message) }
  }

  const exportUnifiedBackup = async () => {
    setUnifiedRestoreRep(null)
    try {
      const res = await api('/api/v1/system/unified-backup/export?format=json')
      setUnifiedBase64(res.archive_base64 || '')
      setUnifiedPreflight(null)
      try {
        const bin = Uint8Array.from(atob(res.archive_base64), (c) => c.charCodeAt(0))
        const blob = new Blob([bin], { type: 'application/gzip' })
        const url = URL.createObjectURL(blob)
        const a = document.createElement('a')
        a.href = url
        a.download = res.filename || 'yijie-unified-backup.tar.gz'
        a.click()
        URL.revokeObjectURL(url)
      } catch {}
      toast.ok(`统一备份包已生成（Schema v${res.manifest?.schema_version}）`)
      const b = await api('/api/v1/system/backups').catch(() => null)
      if (b) setBackups(b)
    } catch (e: any) { toast.err(e.message) }
  }

  const preflightUnified = async () => {
    setUnifiedRestoreRep(null)
    try {
      const rep = await api('/api/v1/system/unified-backup/preflight', {
        method: 'POST',
        body: JSON.stringify({ archive_base64: unifiedBase64, validate_dirs: validateDirs })
      })
      setUnifiedPreflight(rep)
      setPreflightRep(rep.config_preflight || null)
      if (!rep.valid) {
        toast.err(`预检未通过：${(rep.errors || []).join('；')}`)
      } else {
        toast.ok(`预检通过：数据库完整，Schema v${rep.manifest?.schema_version}`)
      }
    } catch (e: any) { toast.err(e.message) }
  }

  const restoreUnified = async () => {
    try {
      const rep = await api('/api/v1/system/unified-backup/restore', {
        method: 'POST',
        body: JSON.stringify({ archive_base64: unifiedBase64, validate_dirs: validateDirs, refills })
      })
      setUnifiedRestoreRep(rep)
      toast.ok(rep.message || '统一备份包已导入')
      load()
    } catch (e: any) { toast.err(e.message) }
  }

  const loadBundleFile = async (e: React.ChangeEvent<HTMLInputElement>) => {
    const f = e.target.files?.[0]
    if (!f) return
    if (f.name.endsWith('.json')) {
      const txt = await f.text()
      setBundleText(txt)
      setUnifiedBase64('')
    } else {
      const buf = new Uint8Array(await f.arrayBuffer())
      let b64 = ''
      for (let i = 0; i < buf.length; i += 8192) {
        b64 += String.fromCharCode(...buf.subarray(i, i + 8192))
      }
      setUnifiedBase64(btoa(b64))
    }
    setPreflightRep(null)
    setUnifiedPreflight(null)
    setImportRep(null)
    setUnifiedRestoreRep(null)
  }

  const preflightBundle = async () => {
    setImportRep(null)
    try {
      const bundle = JSON.parse(bundleText)
      const rep = await api('/api/v1/system/config-bundle/preflight', {
        method: 'POST',
        body: JSON.stringify({ bundle, validate_dirs: validateDirs })
      })
      setPreflightRep(rep)
      if (!rep.valid) {
        toast.err(`预检未通过：${(rep.errors || []).join('；')}`)
      } else {
        const extraParts = [
          typeof rep.quality_profiles_count === 'number' ? `${rep.quality_profiles_count} 个画质策略` : '',
          typeof rep.virtual_mounts_count === 'number' ? `${rep.virtual_mounts_count} 个虚拟挂载` : ''
        ].filter(Boolean)
        toast.ok(
          `预检通过：${rep.libraries_count} 个媒体库、${rep.watch_dirs_count} 个监控目录${extraParts.length ? `、${extraParts.join('、')}` : ''}`
        )
      }
    } catch (e: any) { toast.err(e.message) }
  }

  const importBundle = async () => {
    try {
      const bundle = JSON.parse(bundleText)
      const rep = await api('/api/v1/system/config-bundle/import', {
        method: 'POST',
        body: JSON.stringify({ bundle, validate_dirs: validateDirs, refills })
      })
      setImportRep(rep)
      const extraApplied = [
        typeof rep.quality_profiles_applied === 'number' ? `${rep.quality_profiles_applied} 个画质策略` : '',
        typeof rep.virtual_mounts_applied === 'number' ? `${rep.virtual_mounts_applied} 个虚拟挂载` : ''
      ].filter(Boolean)
      toast.ok(
        `导入完成：${rep.libraries_applied} 个媒体库、${rep.watch_dirs_applied} 个监控目录${extraApplied.length ? `、${extraApplied.join('、')}` : ''}`
      )
      load()
    } catch (e: any) { toast.err(e.message) }
  }

  if (!settings) return err ? <div className="card"><div className="alert err">{err}</div></div> : <SkeletonCard />

  const pendingCreds: any[] = preflightRep?.required_credentials ?? preflightRep?.pending_credentials ?? []

  return (
    <div>
      <div className="page-header has-tabs">
        <h1 style={{ margin: 0 }}>系统设置</h1>
        <SegmentedControl
          className="page-header-tabs"
          options={[
            { value: 'general', label: '基础设置' },
            { value: 'notifications', label: `事件通知 (${channels.length})` },
            { value: 'backup', label: '备份与迁移' },
            { value: 'ops', label: '任务与日志' }
          ]}
          value={tab}
          onChange={setTab}
          ariaLabel="系统设置模块"
        />
      </div>

      {tab === 'general' && (
      <div className="card">
        <div className="card-header">
          <h2>基础服务与媒体目录</h2>
        </div>
        <form onSubmit={save}>
          <div className="settings-form-split">
            <section className="config-group">
              <div className="config-group-header">
                <h3 className="config-group-title">基础服务</h3>
              </div>
              <div className="config-fields">
                <label>
                  服务器显示名称
                  <input value={serverName} onChange={(e) => setServerName(e.target.value)} />
                </label>
                <label>
                  日志级别
                  <select value={logLevel} onChange={(e) => setLogLevel(e.target.value)}>
                    <option value="debug">debug</option>
                    <option value="info">info</option>
                    <option value="warn">warn</option>
                    <option value="error">error</option>
                  </select>
                </label>
                <SwitchCard
                  title="自动生成预览/章节图"
                  checked={enableThumbs}
                  onChange={setEnableThumbs}
                />
              </div>
            </section>

            <section className="config-group">
              <div className="config-group-header" style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 10 }}>
                <h3 className="config-group-title">媒体目录白名单</h3>
                <button type="button" onClick={() => setDirPickerOpen(true)} style={{ flexShrink: 0 }}>
                  浏览添加
                </button>
              </div>
              <textarea
                rows={4}
                value={mediaDirsText}
                onChange={(e) => setMediaDirsText(e.target.value)}
                placeholder="/media"
                style={{ fontFamily: 'ui-monospace, SFMono-Regular, Menlo, Consolas, monospace', fontSize: 13 }}
              />
            </section>
          </div>

          <details style={{ marginTop: 14 }}>
            <summary style={{ cursor: 'pointer', fontWeight: 600, fontSize: 13 }}>
              高级网络与播放参数
            </summary>
            <div className="form-grid" style={{ marginTop: 12 }}>
              <SwitchCard
                title="局域网 UDP 发现 (7359)"
                checked={enableUdpDiscovery}
                onChange={setEnableUdpDiscovery}
              />
              <SwitchCard
                title="QuickConnect 快速连接"
                checked={enableQuickConnect}
                onChange={setEnableQuickConnect}
              />
              <label>
                已播完判定阈值 (%)
                <input type="number" min={1} max={100} value={playedThresholdPct} onChange={(e) => setPlayedThresholdPct(e.target.value)} />
              </label>
              <label>
                继续观看最小进度 (%)
                <input type="number" min={0} max={99} value={resumeMinPct} onChange={(e) => setResumeMinPct(e.target.value)} />
              </label>
              <label>
                直链最大缓存 TTL (秒)
                <input type="number" min={30} value={directLinkTTL} onChange={(e) => setDirectLinkTTL(e.target.value)} />
              </label>
              <label>
                插件调用超时 (秒)
                <input type="number" min={1} value={pluginTimeoutSec} onChange={(e) => setPluginTimeoutSec(e.target.value)} />
              </label>
              <label>
                受信反代 IP/CIDR（逗号分隔）
                <input value={trustedProxiesText} onChange={(e) => setTrustedProxiesText(e.target.value)} placeholder="127.0.0.1, 172.17.0.0/16" />
              </label>
              <label>
                允许访问的局域网主机（逗号分隔）
                <input value={allowedLanHostsText} onChange={(e) => setAllowedLanHostsText(e.target.value)} placeholder="192.168.1.10" />
              </label>
            </div>
          </details>

          <div className="form-footer" style={{ justifyContent: 'flex-end' }}>
            <LoadingButton type="submit" className="primary" loading={saving} loadingText="保存中...">
              保存设置
            </LoadingButton>
          </div>
        </form>
        <DirPickerModal
          open={dirPickerOpen}
          initialPath={mediaDirsText.split('\n').map(d => d.trim()).filter(Boolean).slice(-1)[0] || ''}
          mode="system"
          title="添加绑定媒体目录"
          onSelect={(dir) => {
            const current = mediaDirsText.split('\n').map(d => d.trim()).filter(Boolean)
            if (!current.includes(dir)) {
              setMediaDirsText([...current, dir].join('\n'))
            }
          }}
          onClose={() => setDirPickerOpen(false)}
        />
      </div>
      )}

      {tab === 'notifications' && (
        <div className="card">
          <div className="card-header">
            <h2>事件通知渠道</h2>
            <div className="row" style={{ gap: 8 }}>
              <button type="button" onClick={loadChannels}>刷新</button>
              <button type="button" className="primary" onClick={openCreateChannelModal}>
                + 新建渠道
              </button>
            </div>
          </div>

          {channels.length === 0 ? (
            <div className="empty-state">
              <div>暂无通知渠道</div>
              <div className="empty-state-actions">
                <button type="button" className="primary" onClick={openCreateChannelModal}>
                  + 新建渠道
                </button>
              </div>
            </div>
          ) : (
            <div className="table-scroll" tabIndex={0} role="region" aria-label="事件通知渠道">
              <table>
                <thead>
                  <tr>
                    <th className="col-title">渠道名称</th>
                    <th className="col-nowrap">类型</th>
                    <th className="col-url">目标地址</th>
                    <th className="col-tags">订阅事件</th>
                    <th className="col-text">最近发送</th>
                    <th className="col-actions">操作</th>
                  </tr>
                </thead>
                <tbody>
                  {channels.map((ch) => (
                    <tr key={ch.id}>
                      <td data-label="渠道名称" className="col-title">
                        <div className="row" style={{ gap: 6 }}>
                          <strong>{ch.name}</strong>
                          {!ch.enabled && <span className="tag warn">已停用</span>}
                        </div>
                      </td>
                      <td data-label="类型" className="col-nowrap">
                        <span className="tag">{channelKindLabel(ch.kind)}</span>
                      </td>
                      <td data-label="目标地址" className="col-url">
                        <code className="cell-ellipsis" title={ch.endpoint_masked}>
                          {ch.endpoint_masked || '-'}
                        </code>
                        {ch.has_secret && (
                          <div style={{ marginTop: 4 }}>
                            <span className="tag ok">已配置密钥</span>
                          </div>
                        )}
                      </td>
                      <td data-label="订阅事件" className="col-tags">
                        <div className="tag-group">
                          {(ch.events || []).length === 0 ? (
                            <span className="muted">全部事件</span>
                          ) : (
                            ch.events.map((ev) => (
                              <span key={ev} className="tag">{eventLabel(ev)}</span>
                            ))
                          )}
                        </div>
                      </td>
                      <td data-label="最近发送" className="col-text">
                        <div>{formatNotifyTime(ch.last_sent_at)}</div>
                        {ch.last_error && (
                          <div style={{ color: 'var(--danger-text)', fontSize: 12, marginTop: 4 }}>
                            {ch.last_error}
                          </div>
                        )}
                      </td>
                      <td data-label="操作" className="col-actions">
                        <div className="table-actions">
                          <LoadingButton
                            type="button"
                            className="tinted"
                            loading={chBusyKey === `test:${ch.id}`}
                            loadingText="发送中..."
                            onClick={() => handleTestChannel(ch)}
                          >
                            发送测试
                          </LoadingButton>
                          <button type="button" onClick={() => openEditChannelModal(ch)}>
                            编辑
                          </button>
                          <button
                            type="button"
                            className="danger"
                            disabled={chBusyKey === `del:${ch.id}`}
                            onClick={() => handleDeleteChannel(ch)}
                          >
                            删除
                          </button>
                        </div>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}

          <Modal
            open={chModalOpen}
            title={editingChannel ? '编辑通知渠道' : '新建通知渠道'}
            width="min(560px, 100%)"
            onClose={() => setChModalOpen(false)}
          >
            {chErr && <div className="alert err" style={{ marginBottom: 0 }}>{chErr}</div>}

            <form onSubmit={saveChannel} className="config-fields" style={{ gap: 14 }}>
              <div className="settings-fields-2col">
                <label>
                  渠道名称
                  <input
                    value={chName}
                    onChange={(e) => setChName(e.target.value)}
                    placeholder="如：家庭影院通知"
                    required
                  />
                </label>
                <label>
                  渠道类型
                  <select
                    value={chKind}
                    onChange={(e) => setChKind(e.target.value as NotificationChannelKind)}
                  >
                    {CHANNEL_KIND_OPTIONS.map((opt) => (
                      <option key={opt.value} value={opt.value}>
                        {opt.label}
                      </option>
                    ))}
                  </select>
                </label>
              </div>

              <label>
                目标地址 (Endpoint URL)
                <input
                  value={chEndpoint}
                  onChange={(e) => setChEndpoint(e.target.value)}
                  placeholder={
                    editingChannel
                      ? '留空保持原有加密地址'
                      : CHANNEL_KIND_OPTIONS.find((o) => o.value === chKind)?.endpointPlaceholder || 'https://...'
                  }
                  required={!editingChannel}
                />
              </label>

              <label>
                签名密钥 / Token（可选）
                <input
                  type="password"
                  value={chSecret}
                  onChange={(e) => setChSecret(e.target.value)}
                  placeholder={editingChannel ? '留空保持原有密钥' : '可选，用于 Webhook/飞书签名'}
                />
              </label>

              <div>
                <div style={{ fontSize: 'var(--text-sm)', fontWeight: 600, color: 'var(--text-secondary)', marginBottom: 8 }}>
                  订阅事件
                </div>
                <div className="settings-fields-2col" style={{ gap: 8 }}>
                  {NOTIFICATION_EVENTS.map((ev) => (
                    <label key={ev.key} className="row" style={{ gap: 8, margin: 0, cursor: 'pointer' }}>
                      <input
                        type="checkbox"
                        checked={chEvents.includes(ev.key)}
                        onChange={(e) => toggleChannelEvent(ev.key, e.target.checked)}
                      />
                      <span>{ev.label}</span>
                    </label>
                  ))}
                </div>
              </div>

              <SwitchCard
                title="启用通知渠道"
                checked={chEnabled}
                onChange={setChEnabled}
              />

              <div className="modal-footer" style={{ justifyContent: 'flex-end' }}>
                <div className="row" style={{ gap: 8 }}>
                  <button type="button" onClick={() => setChModalOpen(false)}>取消</button>
                  <LoadingButton type="submit" className="primary" loading={chSaving} loadingText="保存中...">
                    保存渠道
                  </LoadingButton>
                </div>
              </div>
            </form>
          </Modal>
        </div>
      )}

      {tab === 'backup' && (
      <div className="card" data-testid="config-bundle-card">
        <div className="card-header">
          <div>
            <h2>备份与迁移</h2>
            <div className="muted" style={{ fontSize: 12 }}>
              v2.0 配置包包含媒体库、监控整理、画质策略与虚拟挂载；通知渠道地址/密钥与插件凭据不随包导出，恢复后需重新填写。
            </div>
          </div>
          <button type="button" className="primary" onClick={exportUnifiedBackup}>导出统一备份包 (.tar.gz)</button>
        </div>

        <div className="config-fields">
          <div className="row" style={{ justifyContent: 'space-between', flexWrap: 'wrap', gap: 10 }}>
            <input
              type="file"
              accept=".tar.gz,.tgz,.yijiebak,.json,application/json,application/gzip"
              onChange={loadBundleFile}
              style={{ maxWidth: 320 }}
            />
            <label className="row" style={{ gap: 8, cursor: 'pointer' }}>
              <input
                type="checkbox"
                checked={validateDirs}
                onChange={(e) => setValidateDirs(e.target.checked)}
                style={{ width: 'auto', minHeight: 'auto' }}
              />
              导入前校验目录路径存在
            </label>
          </div>

          {unifiedBase64 && (
            <div className="row">
              <span className="tag ok">已加载归档 ({Math.ceil(unifiedBase64.length * 0.75 / 1024)} KB)</span>
              <button type="button" onClick={preflightUnified}>预检</button>
              <button type="button" className="primary" onClick={restoreUnified}>确认恢复</button>
            </div>
          )}

          {unifiedPreflight && (
            <div className={`alert ${unifiedPreflight.valid ? 'ok' : 'err'}`} style={{ marginBottom: 0 }}>
              <strong>预检：{unifiedPreflight.valid ? '通过' : '已拦截'}</strong>
              ｜数据库完整性：{unifiedPreflight.db_integrity_ok ? '正常' : '异常'}
            </div>
          )}

          {unifiedRestoreRep && (
            <div className="alert ok" style={{ marginBottom: 0 }}>
              {unifiedRestoreRep.message}
            </div>
          )}
        </div>

        <details style={{ marginTop: 14 }}>
          <summary style={{ cursor: 'pointer', fontWeight: 600, fontSize: 13 }}>
            高级选项
          </summary>

          <div className="config-fields" style={{ marginTop: 14, gap: 16 }}>
            <section className="config-group">
              <div className="config-group-header" style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between' }}>
                <h3 className="config-group-title">纯 JSON 配置包迁移</h3>
                <button type="button" onClick={exportConfigBundle}>导出配置包 (JSON)</button>
              </div>
              <div className="config-fields">
                <textarea
                  rows={4}
                  value={bundleText}
                  onChange={(e) => setBundleText(e.target.value)}
                  placeholder="粘贴或通过上方文件框选择 yijie-config-bundle.json..."
                  style={{ width: '100%', fontFamily: 'monospace', fontSize: 12 }}
                />
                <div className="row">
                  <button type="button" disabled={!bundleText.trim()} onClick={preflightBundle}>预检配置包</button>
                  <button type="button" className="primary" disabled={!bundleText.trim()} onClick={importBundle}>确认导入</button>
                </div>

                {preflightRep && (
                  <div className={`alert ${preflightRep.valid ? 'ok' : 'err'}`} style={{ marginBottom: 0 }}>
                    <strong>预检：{preflightRep.valid ? '可导入' : '已拦截'}</strong>
                    ｜媒体库 {preflightRep.libraries_count}｜监控 {preflightRep.watch_dirs_count}
                    {typeof preflightRep.quality_profiles_count === 'number' ? `｜画质策略 ${preflightRep.quality_profiles_count}` : ''}
                    {typeof preflightRep.virtual_mounts_count === 'number' ? `｜虚拟挂载 ${preflightRep.virtual_mounts_count}` : ''}
                    ｜插件 {preflightRep.plugins_count}
                    {(preflightRep.warnings || []).length > 0 && <div>警告：{(preflightRep.warnings || []).join('；')}</div>}
                    {(preflightRep.errors || []).length > 0 && <div>错误：{(preflightRep.errors || []).join('；')}</div>}
                  </div>
                )}

                {pendingCreds.length > 0 && (
                  <div>
                    <div style={{ fontWeight: 600, fontSize: 13, marginBottom: 6 }}>可选覆盖凭据：</div>
                    <div className="form-grid">
                      {pendingCreds.map((pc: any) => (
                        <label key={pc.key}>
                          {pc.label} (<code>{pc.key}</code>)
                          <input
                            type="password"
                            value={refills[pc.key] || ''}
                            onChange={(e) => setRefills({ ...refills, [pc.key]: e.target.value })}
                            placeholder={pc.hint || '未随备份导出，留空将不配置'}
                          />
                        </label>
                      ))}
                    </div>
                  </div>
                )}

                {importRep && (
                  <div className="alert ok" style={{ marginBottom: 0 }}>
                    导入完成：媒体库 {importRep.libraries_applied}｜监控 {importRep.watch_dirs_applied}
                    {typeof importRep.quality_profiles_applied === 'number' ? `｜画质策略 ${importRep.quality_profiles_applied}` : ''}
                    {typeof importRep.virtual_mounts_applied === 'number' ? `｜虚拟挂载 ${importRep.virtual_mounts_applied}` : ''}
                    ｜覆盖凭据 {importRep.refilled_count ?? 0}
                  </div>
                )}
              </div>
            </section>

            <section className="config-group">
              <div className="config-group-header" style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between' }}>
                <div>
                  <h3 className="config-group-title">本地数据库快照</h3>
                  <p className="config-group-desc">目录：<code>{settings.backups_dir}</code></p>
                </div>
                <button type="button" onClick={triggerBackup}>立即创建快照</button>
              </div>
              {backups.length === 0 ? <div className="empty-state" style={{ padding: '16px' }}>暂无本地数据库快照</div> : (
                <div className="table-scroll">
                  <table>
                    <thead>
                      <tr>
                        <th className="col-path">文件名</th>
                        <th className="col-nowrap">大小</th>
                        <th className="col-nowrap">完整性</th>
                        <th className="col-nowrap">修改时间</th>
                        <th className="col-actions">操作</th>
                      </tr>
                    </thead>
                    <tbody>
                      {backups.map((b: any) => (
                        <tr key={b.name}>
                          <td data-label="文件名" className="col-path"><code>{b.name}</code></td>
                          <td data-label="大小" className="col-nowrap">{(b.size_bytes / 1024).toFixed(1)} KB</td>
                          <td data-label="完整性" className="col-nowrap"><span className={`tag ${b.integrity_ok ? 'ok' : 'err tag-wrap'}`}>{b.integrity_ok ? '正常' : b.error || '异常'}</span></td>
                          <td data-label="修改时间" className="col-nowrap">{b.modified_at}</td>
                          <td data-label="操作" className="col-actions">
                            <div className="table-actions">
                              <button type="button" onClick={() => verifyRestoreBackup(b.name)}>标记重启恢复</button>
                            </div>
                          </td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              )}
            </section>
          </div>
        </details>
      </div>
      )}

      {tab === 'ops' && (
      <div className="settings-ops-grid">
        <div className="card">
          <div className="card-header">
            <h2>后台任务</h2>
            <button type="button" onClick={loadOps}>刷新</button>
          </div>
          {tasksList.length === 0 ? <div className="empty-state">暂无后台任务</div> : (
            <div className="table-scroll">
              <table>
                <thead>
                  <tr>
                    <th className="col-nowrap">类型</th>
                    <th className="col-nowrap">状态</th>
                    <th className="col-text">消息</th>
                    <th className="col-nowrap">开始时间</th>
                  </tr>
                </thead>
                <tbody>
                  {tasksList.map((t: any) => (
                    <tr key={t.id}>
                      <td data-label="类型" className="col-nowrap">{t.kind}</td>
                      <td data-label="状态" className="col-nowrap"><span className={`tag ${t.status === 'completed' ? 'ok' : t.status === 'failed' ? 'err' : 'warn'}`}>{taskStatusLabel(t.status)}</span></td>
                      <td data-label="消息" className="col-text">{t.error || t.message || '-'}</td>
                      <td data-label="开始时间" className="col-nowrap">{t.started_at}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </div>

        <div className="card">
          <div className="card-header">
            <h2>运行日志</h2>
          </div>
          <div className="log-box" style={{ flex: 1 }}>{logs.length ? logs.join('\n') : '暂无日志'}</div>
        </div>
      </div>
      )}
    </div>
  )
}
