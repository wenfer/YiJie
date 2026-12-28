import React, { useEffect, useState } from 'react'
import {
  api,
  createIMBindCode,
  createIMBot,
  createNotificationChannel,
  deleteIMBinding,
  deleteIMBot,
  deleteNotificationChannel,
  listIMBindings,
  listIMBots,
  listNotificationChannels,
  listQualityProfiles,
  testIMBot,
  testNotificationChannel,
  updateIMBot,
  updateNotificationChannel,
  type IMBindCode,
  type IMBinding,
  type IMBot,
  type IMBotCredentials,
  type IMBotPlatform,
  type IMBotTransport,
  type NotificationChannel,
  type NotificationChannelKind,
  type QualityProfile
} from '../lib/api'
import { type AdminUserInfo } from '../layout/nav'
import { useToast } from '../hooks/useToast'
import { useConfirm } from '../hooks/useConfirm'
import { formatAppVersion, formatShortDateTime } from '../lib/format'
import { opsTaskKindLabel, taskStatusLabel } from '../lib/labels'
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
  { value: 'dingtalk', label: '钉钉', endpointPlaceholder: 'https://oapi.dingtalk.com/robot/send?access_token=...' },
  { value: 'wecom', label: '企业微信', endpointPlaceholder: 'https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=...' }
]

const BOT_PLATFORM_OPTIONS: ReadonlyArray<{
  value: IMBotPlatform
  label: string
  transports: ReadonlyArray<{ value: IMBotTransport; label: string }>
}> = [
  {
    value: 'telegram',
    label: 'Telegram',
    transports: [
      { value: 'long_poll', label: '长轮询' },
      { value: 'webhook', label: 'Webhook 回调' }
    ]
  },
  {
    value: 'feishu',
    label: '飞书',
    transports: [
      { value: 'stream', label: '长连接' },
      { value: 'webhook', label: 'Webhook 回调' }
    ]
  },
  {
    value: 'dingtalk',
    label: '钉钉',
    transports: [
      { value: 'stream', label: 'Stream 长连接' },
      { value: 'webhook', label: 'Webhook 回调' }
    ]
  },
  {
    value: 'wecom',
    label: '企业微信',
    transports: [{ value: 'webhook', label: 'HTTP 回调' }]
  }
]

function botPlatformLabel(platform: string): string {
  return BOT_PLATFORM_OPTIONS.find((o) => o.value === platform)?.label || platform
}

function botTransportLabel(transport: string): string {
  switch (transport) {
    case 'long_poll':
      return '长轮询'
    case 'stream':
      return '长连接'
    case 'webhook':
      return 'HTTP 回调'
    default:
      return transport
  }
}

function botStatusTag(status: string, enabled: boolean): { text: string; cls: string } {
  if (!enabled) return { text: '已停用', cls: 'tag warn' }
  switch (status) {
    case 'connected':
      return { text: '已连接', cls: 'tag ok' }
    case 'connecting':
      return { text: '连接中', cls: 'tag warn' }
    case 'error':
      return { text: '异常', cls: 'tag err' }
    default:
      return { text: '未启动', cls: 'tag' }
  }
}

const NOTIFICATION_EVENTS: ReadonlyArray<{ key: string; label: string }> = [
  { key: 'intent.fulfilled', label: '入库完成' },
  { key: 'intent.awaiting_confirm', label: '待确认' },
  { key: 'intent.failed', label: '入库失败' },
  { key: 'source.mounted', label: '新影片入库' },
  { key: 'provider.rate_limited', label: '网盘风控暂停' }
]

const ALL_NOTIFICATION_EVENT_KEYS = NOTIFICATION_EVENTS.map((e) => e.key)

function channelStatusTag(ch: NotificationChannel): { text: string; cls: string } {
  if (!ch.enabled) return { text: '已停用', cls: 'tag warn' }
  if (ch.last_error) return { text: '异常', cls: 'tag err' }
  return { text: '已启用', cls: 'tag ok' }
}

function channelKindLabel(kind: string): string {
  return CHANNEL_KIND_OPTIONS.find((o) => o.value === kind)?.label || kind
}

function eventLabel(key: string): string {
  return NOTIFICATION_EVENTS.find((e) => e.key === key)?.label || key
}

function parseNumber(raw: string, fallback: number, float = false): number {
  const n = float ? parseFloat(raw) : parseInt(raw, 10)
  return Number.isFinite(n) ? n : fallback
}

export default function SettingsPage({ currentUser }: { currentUser?: AdminUserInfo | null }) {
  const [tab, setTab] = useState<'general' | 'notifications' | 'backup' | 'ops'>('general')
  const [settings, setSettings] = useState<any>(null)
  const [channels, setChannels] = useState<NotificationChannel[]>([])
  const [entryModalOpen, setEntryModalOpen] = useState(false)
  const [entryMode, setEntryMode] = useState<'channel' | 'bot'>('channel')
  const [editingChannel, setEditingChannel] = useState<NotificationChannel | null>(null)
  const [chName, setChName] = useState('')
  const [chKind, setChKind] = useState<NotificationChannelKind>('webhook')
  const [chEndpoint, setChEndpoint] = useState('')
  const [chSecret, setChSecret] = useState('')
  const [chEvents, setChEvents] = useState<string[]>([
    'intent.fulfilled',
    'intent.awaiting_confirm',
    'intent.failed',
    'provider.rate_limited'
  ])
  const [chEnabled, setChEnabled] = useState(true)
  const [chSaving, setChSaving] = useState(false)
  const [chErr, setChErr] = useState('')
  const [chBusyKey, setChBusyKey] = useState('')
  const [bots, setBots] = useState<IMBot[]>([])
  const [bindings, setBindings] = useState<IMBinding[]>([])
  const [bindUsers, setBindUsers] = useState<Array<{ id: string; username: string; disabled?: boolean }>>([])
  const [bindTargetUserId, setBindTargetUserId] = useState(currentUser?.id || '')
  const [bindCode, setBindCode] = useState<IMBindCode | null>(null)
  const [bindCodeUserLabel, setBindCodeUserLabel] = useState('')
  const [bindBusy, setBindBusy] = useState(false)
  const [copiedBindCmd, setCopiedBindCmd] = useState(false)
  const [qualityProfiles, setQualityProfiles] = useState<QualityProfile[]>([])
  const [editingBot, setEditingBot] = useState<IMBot | null>(null)
  const [botName, setBotName] = useState('')
  const [botPlatform, setBotPlatform] = useState<IMBotPlatform>('telegram')
  const [botTransport, setBotTransport] = useState<IMBotTransport>('long_poll')
  const [botCreds, setBotCreds] = useState<IMBotCredentials>({})
  const [botEnableEventPush, setBotEnableEventPush] = useState(true)
  const [botPushEvents, setBotPushEvents] = useState<string[]>(ALL_NOTIFICATION_EVENT_KEYS)
  const [botPushTarget, setBotPushTarget] = useState('')
  const [botEnableInteractive, setBotEnableInteractive] = useState(true)
  const [botAutoMode, setBotAutoMode] = useState<'auto' | 'manual'>('auto')
  const [botProfileID, setBotProfileID] = useState('')
  const [botProviderID, setBotProviderID] = useState('')
  const [botEnabled, setBotEnabled] = useState(true)
  const [botSaving, setBotSaving] = useState(false)
  const [botErr, setBotErr] = useState('')
  const [botBusyKey, setBotBusyKey] = useState('')
  const [serverName, setServerName] = useState('yijie')
  const [logLevel, setLogLevel] = useState('info')
  const [enableThumbs, setEnableThumbs] = useState(true)
  const [enableUdpDiscovery, setEnableUdpDiscovery] = useState(true)
  const [enableQuickConnect, setEnableQuickConnect] = useState(true)
  const [playedThresholdPct, setPlayedThresholdPct] = useState('90')
  const [resumeMinPct, setResumeMinPct] = useState('5')
  const [trustedProxiesText, setTrustedProxiesText] = useState('')
  const [allowedLanHostsText, setAllowedLanHostsText] = useState('')
  const [mediaDirsText, setMediaDirsText] = useState('')
  const [dirPickerOpen, setDirPickerOpen] = useState(false)
  const [logs, setLogs] = useState<string[]>([])
  const [tasksList, setTasksList] = useState<any[]>([])
  const [unifiedFile, setUnifiedFile] = useState<File | null>(null)
  const [unifiedToken, setUnifiedToken] = useState('')
  const [unifiedSHA, setUnifiedSHA] = useState('')
  const [unifiedPreflight, setUnifiedPreflight] = useState<any>(null)
  const [unifiedRestoreRep, setUnifiedRestoreRep] = useState<any>(null)
  const [validateDirs, setValidateDirs] = useState(false)
  const [refills, setRefills] = useState<Record<string, string>>({})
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

  const applyBindUsers = (rawUsers: any) => {
    const active = (Array.isArray(rawUsers) ? rawUsers : [])
      .filter((u: any) => u && !u.disabled)
      .map((u: any) => ({ id: String(u.id), username: String(u.username || u.id), disabled: Boolean(u.disabled) }))
    const list =
      active.length > 0
        ? active
        : currentUser?.id
          ? [{ id: currentUser.id, username: currentUser.username || currentUser.id }]
          : []
    setBindUsers(list)
    setBindTargetUserId((prev) => {
      if (prev && list.some((u) => u.id === prev)) return prev
      if (currentUser?.id && list.some((u) => u.id === currentUser.id)) return currentUser.id
      return list[0]?.id || ''
    })
  }

  const loadBotsAndBindings = async () => {
    try {
      const [bList, bindList, qpList, usersList] = await Promise.all([
        listIMBots().catch(() => [] as IMBot[]),
        listIMBindings().catch(() => [] as IMBinding[]),
        listQualityProfiles().catch(() => [] as QualityProfile[]),
        api<Array<{ id: string; username: string; disabled?: boolean }>>('/api/v1/users').catch(() => [])
      ])
      setBots(bList)
      setBindings(bindList)
      setQualityProfiles(qpList)
      applyBindUsers(usersList)
    } catch {
      // ignore
    }
  }

  const load = async () => {
    try {
      const [s, l, t, ch, imBots, imBindings, qpList, usersList] = await Promise.all([
        api('/api/v1/system/settings'),
        api('/api/v1/system/logs'),
        api('/api/v1/system/tasks'),
        listNotificationChannels().catch(() => [] as NotificationChannel[]),
        listIMBots().catch(() => [] as IMBot[]),
        listIMBindings().catch(() => [] as IMBinding[]),
        listQualityProfiles().catch(() => [] as QualityProfile[]),
        api<Array<{ id: string; username: string; disabled?: boolean }>>('/api/v1/users').catch(() => [])
      ])
      setSettings(s)
      setChannels(ch)
      setBots(imBots)
      setBindings(imBindings)
      setQualityProfiles(qpList)
      applyBindUsers(usersList)
      setServerName(s.server_name)
      setLogLevel(s.log_level)
      setEnableThumbs(Boolean(s.enable_preview_thumbnails))
      setEnableUdpDiscovery(s.enable_udp_discovery !== false)
      setEnableQuickConnect(s.enable_quick_connect !== false)
      setPlayedThresholdPct(String(s.played_threshold_pct ?? 90))
      setResumeMinPct(String(s.resume_min_pct ?? 5))
      setTrustedProxiesText(Array.isArray(s.trusted_proxies) ? s.trusted_proxies.join(', ') : '')
      setAllowedLanHostsText(Array.isArray(s.allowed_lan_hosts) ? s.allowed_lan_hosts.join(', ') : '')
      setMediaDirsText(Array.isArray(s.media_dirs) ? s.media_dirs.join('\n') : '')
      setLogs(l?.lines || [])
      setTasksList(t || [])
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

  const loadNotificationSection = async () => {
    await Promise.all([loadChannels(), loadBotsAndBindings()])
  }

  const resetChannelForm = () => {
    setEditingChannel(null)
    setChName('')
    setChKind('webhook')
    setChEndpoint('')
    setChSecret('')
    setChEvents(['intent.fulfilled', 'intent.awaiting_confirm', 'intent.failed', 'provider.rate_limited'])
    setChEnabled(true)
    setChErr('')
  }

  const resetBotForm = () => {
    setEditingBot(null)
    setBotName('')
    setBotPlatform('telegram')
    setBotTransport('long_poll')
    setBotCreds({})
    setBotEnableEventPush(true)
    setBotPushEvents(ALL_NOTIFICATION_EVENT_KEYS)
    setBotPushTarget('')
    setBotEnableInteractive(true)
    setBotAutoMode('auto')
    setBotProfileID('')
    setBotProviderID('')
    setBotEnabled(true)
    setBotErr('')
  }

  const openCreateEntryModal = () => {
    resetChannelForm()
    resetBotForm()
    setChKind('telegram')
    setEntryMode('bot')
    setEntryModalOpen(true)
  }

  const openEditChannelModal = (ch: NotificationChannel) => {
    setEditingBot(null)
    setEditingChannel(ch)
    setEntryMode('channel')
    setChName(ch.name)
    setChKind(ch.kind)
    setChEndpoint('')
    setChSecret('')
    setChEvents(Array.isArray(ch.events) ? ch.events : [])
    setChEnabled(Boolean(ch.enabled))
    setChErr('')
    setEntryModalOpen(true)
  }

  const toggleChannelEvent = (evKey: string, checked: boolean) => {
    setChEvents((prev) => {
      if (checked) return prev.includes(evKey) ? prev : [...prev, evKey]
      return prev.filter((k) => k !== evKey)
    })
  }

  const toggleBotPushEvent = (evKey: string, checked: boolean) => {
    setBotPushEvents((prev) => {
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
      setEntryModalOpen(false)
      await loadChannels()
    } catch (e: any) {
      setChErr(e?.message || '保存失败')
    } finally {
      setChSaving(false)
    }
  }

  const openEditBotModal = (b: IMBot) => {
    setEditingChannel(null)
    setEditingBot(b)
    setEntryMode('bot')
    setBotName(b.name)
    setBotPlatform(b.platform)
    setBotTransport(b.transport)
    setBotCreds({})
    setBotEnableEventPush(b.settings?.enable_event_push !== false)
    setBotPushEvents(
      Array.isArray(b.settings?.push_events) && b.settings.push_events.length > 0
        ? b.settings.push_events
        : ALL_NOTIFICATION_EVENT_KEYS
    )
    setBotPushTarget(b.settings?.push_target || '')
    setBotEnableInteractive(b.settings?.enable_interactive !== false)
    setBotAutoMode(b.settings?.default_autonomy_mode === 'manual' ? 'manual' : 'auto')
    setBotProfileID(b.settings?.default_quality_profile_id || '')
    setBotProviderID(b.settings?.default_target_provider_id || '')
    setBotEnabled(Boolean(b.enabled))
    setBotErr('')
    setEntryModalOpen(true)
  }

  const changeBotPlatform = (next: IMBotPlatform) => {
    setBotPlatform(next)
    const def = BOT_PLATFORM_OPTIONS.find((o) => o.value === next)?.transports[0]?.value || 'webhook'
    setBotTransport(def)
    setBotCreds({})
  }

  const handleModalPlatformChange = (next: NotificationChannelKind) => {
    setChErr('')
    setBotErr('')
    if (next === 'webhook') {
      setChKind('webhook')
      setEntryMode('channel')
      return
    }
    setChKind(next)
    changeBotPlatform(next)
    if (next === 'telegram') {
      setEntryMode('bot')
    }
  }

  const saveBot = async (e: React.FormEvent) => {
    e.preventDefault()
    if (!botName.trim()) {
      setBotErr('请填写渠道名称')
      return
    }
    if (!botEnableEventPush && !botEnableInteractive) {
      setBotErr('请至少开启「事件推送」或「消息机器人」中的一项')
      return
    }
    setBotSaving(true)
    setBotErr('')
    try {
      const payload = {
        name: botName.trim(),
        platform: editingBot ? undefined : botPlatform,
        transport: botTransport,
        credentials: botCreds,
        settings: {
          enable_event_push: botEnableEventPush,
          push_events: botEnableEventPush ? botPushEvents : [],
          push_target: botPushTarget.trim() || undefined,
          enable_interactive: botEnableInteractive,
          default_autonomy_mode: botAutoMode,
          default_quality_profile_id: botProfileID || undefined,
          default_target_provider_id: botProviderID.trim() || undefined
        },
        enabled: botEnabled
      }
      if (editingBot) {
        await updateIMBot(editingBot.id, payload)
        toast.ok(`消息渠道「${botName.trim()}」已更新`)
      } else {
        await createIMBot(payload)
        toast.ok(`消息渠道「${botName.trim()}」已创建`)
      }
      setEntryModalOpen(false)
      await loadBotsAndBindings()
    } catch (e: any) {
      setBotErr(e?.message || '保存失败')
    } finally {
      setBotSaving(false)
    }
  }

  const handleTestBot = async (b: IMBot) => {
    setBotBusyKey(`test:${b.id}`)
    try {
      const res = await testIMBot(b.id)
      toast.ok(res?.message || `消息渠道「${b.name}」连通性正常`)
      await loadBotsAndBindings()
    } catch (e: any) {
      toast.err(e?.message || '测试失败')
      await loadBotsAndBindings()
    } finally {
      setBotBusyKey('')
    }
  }

  const handleDeleteBot = async (b: IMBot) => {
    const ok = await confirm({
      title: `删除消息渠道「${b.name}」`,
      confirmLabel: '删除',
      destructive: true
    })
    if (!ok) return
    setBotBusyKey(`del:${b.id}`)
    try {
      await deleteIMBot(b.id)
      toast.ok(`已删除消息渠道「${b.name}」`)
      await loadBotsAndBindings()
    } catch (e: any) {
      toast.err(e?.message || '删除失败')
    } finally {
      setBotBusyKey('')
    }
  }

  const handleDeleteBinding = async (binding: IMBinding) => {
    const ok = await confirm({
      title: `解绑成员「${binding.yijie_username || binding.yijie_user_id}」`,
      confirmLabel: '解绑',
      destructive: true
    })
    if (!ok) return
    setBotBusyKey(`unbind:${binding.id}`)
    try {
      await deleteIMBinding(binding.id)
      toast.ok('已解除成员绑定')
      await loadBotsAndBindings()
    } catch (e: any) {
      toast.err(e?.message || '解绑失败')
    } finally {
      setBotBusyKey('')
    }
  }

  const handleGenerateBindCode = async () => {
    setBindBusy(true)
    setCopiedBindCmd(false)
    try {
      const targetId = bindTargetUserId || undefined
      const bc = await createIMBindCode(targetId)
      const targetUser = bindUsers.find((u) => u.id === bindTargetUserId)
      setBindCode(bc)
      setBindCodeUserLabel(targetUser?.username || currentUser?.username || '')
    } catch (e: any) {
      toast.err(e?.message || '生成绑定码失败')
    } finally {
      setBindBusy(false)
    }
  }

  const handleCopyBindCmd = async () => {
    if (!bindCode) return
    try {
      await navigator.clipboard.writeText(`/bind ${bindCode.code}`)
      setCopiedBindCmd(true)
      toast.ok('已复制绑定指令')
    } catch {
      setCopiedBindCmd(false)
      toast.err('复制失败')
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
      title: `删除通知渠道「${ch.name}」`,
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
          trusted_proxies: splitList(trustedProxiesText),
          allowed_lan_hosts: splitList(allowedLanHostsText),
          media_dirs: mediaDirs
        })
      })
      toast.ok('系统设置已保存')
    } catch (e: any) { toast.err(e.message) }
    finally { setSaving(false) }
  }

  const exportUnifiedBackup = async () => {
    setUnifiedRestoreRep(null)
    const exportUrl = '/api/v1/system/unified-backup/export'
    const filename = 'yijie-unified-backup.tar.gz'
    try {
      const savePicker = (
        window as Window & {
          showSaveFilePicker?: (opts?: {
            suggestedName?: string
            types?: Array<{ description?: string; accept: Record<string, string[]> }>
          }) => Promise<{ createWritable: () => Promise<WritableStream<Uint8Array>> }>
        }
      ).showSaveFilePicker

      // Stream directly to disk via File System Access API when available in a secure context
      // (avoids buffering multi-hundred-MB backup archives in browser RAM via res.blob()).
      if (window.isSecureContext && typeof savePicker === 'function') {
        let handle: { createWritable: () => Promise<WritableStream<Uint8Array>> }
        try {
          handle = await savePicker({
            suggestedName: filename,
            types: [{ description: 'yijie 统一备份 (.tar.gz)', accept: { 'application/gzip': ['.tar.gz', '.tgz'] } }]
          })
        } catch (pickerErr: any) {
          if (pickerErr?.name === 'AbortError') return
          throw pickerErr
        }
        const writable = await handle.createWritable()
        const res = await fetch(exportUrl, { credentials: 'include' })
        if (!res.ok) {
          await writable.abort().catch(() => {})
          const txt = await res.text()
          throw new Error(txt || `HTTP ${res.status}`)
        }
        if (res.body) {
          await res.body.pipeTo(writable)
          toast.ok('完整备份已流式保存（服务端亦已保存至备份目录）')
          return
        }
        await writable.abort().catch(() => {})
      }

      // Fallback for HTTP LAN or browsers without File System Access API:
      // rely on browser-native streaming download (same-origin cookie auth + Content-Disposition: attachment)
      // so the response streams straight to disk without buffering in JS memory.
      const a = document.createElement('a')
      a.href = exportUrl
      a.download = filename
      a.rel = 'noopener'
      document.body.appendChild(a)
      a.click()
      a.remove()
      toast.ok('完整备份已开始流式下载（服务端亦已保存至备份目录）')
    } catch (e: any) { toast.err(e?.message || '导出备份失败') }
  }

  const preflightUnified = async () => {
    if (!unifiedFile) return
    setUnifiedRestoreRep(null)
    try {
      const fd = new FormData()
      fd.append('file', unifiedFile)
      fd.append('validate_dirs', String(validateDirs))
      const rep = await api('/api/v1/system/unified-backup/preflight', {
        method: 'POST',
        body: fd,
        timeoutMs: 30 * 60 * 1000
      })
      setUnifiedPreflight(rep)
      setUnifiedToken(rep.preflight_token || '')
      setUnifiedSHA(rep.archive_sha256 || '')
      if (!rep.valid) {
        toast.err(`校验未通过：${(rep.errors || []).join('；')}`)
      } else {
        toast.ok('校验通过，备份文件完整；恢复将在重启后生效')
      }
    } catch (e: any) { toast.err(e.message) }
  }

  const restoreUnified = async () => {
    if (!unifiedToken) {
      toast.err('请先点击「校验」完成备份预检')
      return
    }
    try {
      const rep = await api('/api/v1/system/unified-backup/restore', {
        method: 'POST',
        body: JSON.stringify({ preflight_token: unifiedToken, archive_sha256: unifiedSHA, validate_dirs: validateDirs, refills }),
        timeoutMs: 10 * 60 * 1000
      })
      setUnifiedRestoreRep(rep)
      toast.ok(rep.message || '备份已暂存，重启后生效')
      load()
    } catch (e: any) { toast.err(e.message) }
  }

  const loadBundleFile = async (e: React.ChangeEvent<HTMLInputElement>) => {
    const f = e.target.files?.[0] || null
    setUnifiedFile(f)
    setUnifiedToken('')
    setUnifiedSHA('')
    setUnifiedPreflight(null)
    setUnifiedRestoreRep(null)
    setRefills({})
  }

  if (!settings) return err ? <div className="card"><div className="alert err">{err}</div></div> : <SkeletonCard />

  const pendingCreds: any[] =
    unifiedPreflight?.config_preflight?.required_credentials ??
    unifiedPreflight?.config_preflight?.pending_credentials ??
    []

  return (
    <div>
      <div className="page-header has-tabs">
        <h1 style={{ margin: 0 }}>系统设置</h1>
        <SegmentedControl
          className="page-header-tabs"
          options={[
            { value: 'general', label: '基础设置' },
            { value: 'notifications', label: `通知渠道 (${channels.length + bots.length})` },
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
                <h3 className="config-group-title">授权媒体根目录</h3>
                <button type="button" onClick={() => setDirPickerOpen(true)} style={{ flexShrink: 0 }}>
                  浏览目录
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
                title="快速连接码（QuickConnect）"
                checked={enableQuickConnect}
                onChange={setEnableQuickConnect}
              />
              <label>
                标记已看进度（%）
                <input type="number" min={1} max={100} value={playedThresholdPct} onChange={(e) => setPlayedThresholdPct(e.target.value)} />
              </label>
              <label>
                记录续播起点（%）
                <input type="number" min={0} max={99} value={resumeMinPct} onChange={(e) => setResumeMinPct(e.target.value)} />
              </label>
              <label>
                可信反向代理 IP（逗号分隔）
                <input value={trustedProxiesText} onChange={(e) => setTrustedProxiesText(e.target.value)} placeholder="127.0.0.1, 172.17.0.0/16" />
              </label>
              <label>
                允许访问的内网服务地址（逗号分隔）
                <input value={allowedLanHostsText} onChange={(e) => setAllowedLanHostsText(e.target.value)} placeholder="192.168.1.10" />
              </label>
            </div>
          </details>

          <div className="form-footer" style={{ justifyContent: 'flex-end' }}>
            <LoadingButton type="submit" className="primary" loading={saving} loadingText="保存中…">
              保存设置
            </LoadingButton>
          </div>
        </form>
        {(settings.app_version || settings.git_commit || settings.build_time) && (
          <div
            className="inset-panel row muted"
            style={{ marginTop: 14, fontSize: 'var(--text-xs)', flexWrap: 'wrap', gap: '6px 16px' }}
          >
            <span>版本：<code>{formatAppVersion(settings.app_version) || 'dev'}</code></span>
            {settings.git_commit && <span>提交：<code>{settings.git_commit}</code></span>}
            {settings.build_time && settings.build_time !== 'unknown' && (
              <span>构建时间：<code>{formatShortDateTime(settings.build_time)}</code></span>
            )}
          </div>
        )}
        <DirPickerModal
          open={dirPickerOpen}
          initialPath={mediaDirsText.split('\n').map(d => d.trim()).filter(Boolean).slice(-1)[0] || ''}
          mode="system"
          title="添加媒体目录"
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
            <h2>通知渠道</h2>
            <div className="row" style={{ gap: 8 }}>
              <button type="button" onClick={loadNotificationSection}>刷新</button>
              <button type="button" className="primary" onClick={openCreateEntryModal}>
                + 新建渠道
              </button>
            </div>
          </div>

          {channels.length === 0 && bots.length === 0 ? (
            <div className="empty-state">
              <div>暂无通知渠道</div>
            </div>
          ) : (
            <div className="table-scroll" tabIndex={0} role="region" aria-label="通知渠道">
              <table>
                <thead>
                  <tr>
                    <th className="col-title">名称</th>
                    <th className="col-nowrap">平台与能力</th>
                    <th className="col-wide">配置</th>
                    <th className="col-text">状态</th>
                    <th className="col-actions">操作</th>
                  </tr>
                </thead>
                <tbody>
                  {channels.map((ch) => {
                    const st = channelStatusTag(ch)
                    return (
                      <tr key={`ch:${ch.id}`}>
                        <td data-label="名称" className="col-title">
                          <strong>{ch.name}</strong>
                        </td>
                        <td data-label="平台与能力" className="col-nowrap">
                          <div className="tag-group">
                            <span className="tag">{channelKindLabel(ch.kind)}</span>
                            <span className="tag">事件推送</span>
                          </div>
                        </td>
                        <td data-label="配置" className="col-wide">
                          <code className="cell-ellipsis" title={ch.endpoint_masked}>
                            {ch.endpoint_masked || '-'}
                          </code>
                          <div className="tag-group" style={{ marginTop: 6 }}>
                            {ch.has_secret && <span className="tag ok">已加签</span>}
                            {(ch.events || []).length === 0 ? (
                              <span className="muted">全部事件</span>
                            ) : (
                              ch.events.map((ev) => (
                                <span key={ev} className="tag">{eventLabel(ev)}</span>
                              ))
                            )}
                          </div>
                        </td>
                        <td data-label="状态" className="col-text">
                          <div>
                            <span className={st.cls}>{st.text}</span>
                          </div>
                          {ch.last_sent_at && (
                            <div className="muted" style={{ fontSize: 12, marginTop: 4 }}>
                              {formatShortDateTime(ch.last_sent_at)}
                            </div>
                          )}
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
                              loadingText="测试中…"
                              onClick={() => handleTestChannel(ch)}
                            >
                              测试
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
                    )
                  })}
                  {bots.map((b) => {
                    const st = botStatusTag(b.status, b.enabled)
                    const pushOn = b.settings?.enable_event_push !== false
                    const botOn = b.settings?.enable_interactive !== false
                    const pushEvents = b.settings?.push_events || []
                    return (
                      <tr key={`bot:${b.id}`}>
                        <td data-label="名称" className="col-title">
                          <strong>{b.name}</strong>
                        </td>
                        <td data-label="平台与能力" className="col-nowrap">
                          <div className="tag-group">
                            <span className="tag">{botPlatformLabel(b.platform)}</span>
                            {pushOn && <span className="tag">事件推送</span>}
                            {botOn && <span className="tag">消息机器人</span>}
                          </div>
                        </td>
                        <td data-label="配置" className="col-wide">
                          <div className="row" style={{ gap: 6 }}>
                            {botOn && <span>{botTransportLabel(b.transport)}</span>}
                            <code className="cell-ellipsis" title={b.credential_summary}>
                              {b.credential_summary || (b.has_credentials ? '已配置' : '-')}
                            </code>
                          </div>
                          {b.settings?.push_target && (
                            <div className="muted" style={{ fontSize: 12, marginTop: 4 }}>
                              接收：{b.settings.push_target}
                            </div>
                          )}
                          {pushOn && (
                            <div className="tag-group" style={{ marginTop: 6 }}>
                              {pushEvents.length === 0 ? (
                                <span className="muted">全部事件</span>
                              ) : (
                                pushEvents.map((ev) => (
                                  <span key={ev} className="tag">{eventLabel(ev)}</span>
                                ))
                              )}
                            </div>
                          )}
                          {b.webhook_path && (
                            <div className="muted" style={{ fontSize: 12, marginTop: 4 }}>
                              回调：{b.webhook_path}
                            </div>
                          )}
                          {(b.binding_count > 0 || botOn) && (
                            <div className="muted" style={{ fontSize: 12, marginTop: 4 }}>
                              已绑定 {b.binding_count} 人
                            </div>
                          )}
                        </td>
                        <td data-label="状态" className="col-text">
                          <div>
                            <span className={st.cls}>{st.text}</span>
                          </div>
                          {b.last_error && (
                            <div style={{ color: 'var(--danger-text)', fontSize: 12, marginTop: 4 }}>
                              {b.last_error}
                            </div>
                          )}
                        </td>
                        <td data-label="操作" className="col-actions">
                          <div className="table-actions">
                            <LoadingButton
                              type="button"
                              className="tinted"
                              loading={botBusyKey === `test:${b.id}`}
                              loadingText="测试中…"
                              onClick={() => handleTestBot(b)}
                            >
                              测试
                            </LoadingButton>
                            <button type="button" onClick={() => openEditBotModal(b)}>
                              编辑
                            </button>
                            <button
                              type="button"
                              className="danger"
                              disabled={botBusyKey === `del:${b.id}`}
                              onClick={() => handleDeleteBot(b)}
                            >
                              删除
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

          {(bindings.length > 0 || bots.some((b) => b.settings?.enable_interactive !== false || !b.settings?.push_target)) && (
            <div style={{ borderTop: '1px solid var(--glass-hairline)', marginTop: 18, paddingTop: 16 }}>
              <div className="card-header">
                <h3 style={{ margin: 0, fontSize: 'var(--text-base)' }}>已绑定成员</h3>
                <div className="row" style={{ gap: 8, flexWrap: 'wrap' }}>
                  {bindUsers.length > 0 && (
                    <select
                      aria-label="选择成员"
                      value={bindTargetUserId}
                      onChange={(e) => setBindTargetUserId(e.target.value)}
                      style={{ width: 'auto', minWidth: 132 }}
                    >
                      {bindUsers.map((u) => (
                        <option key={u.id} value={u.id}>
                          {u.username}
                        </option>
                      ))}
                    </select>
                  )}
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
              </div>

              {bindCode && (
                <div
                  className="alert row"
                  style={{
                    justifyContent: 'space-between',
                    alignItems: 'center',
                    gap: 12,
                    flexWrap: 'wrap',
                    marginBottom: 14
                  }}
                >
                  <div>
                    <div style={{ fontSize: 12, color: 'var(--text-secondary)' }}>
                      绑定码（5 分钟内有效）{bindCodeUserLabel ? ` · 成员 ${bindCodeUserLabel}` : ''}
                    </div>
                    <div className="row" style={{ gap: 10, alignItems: 'baseline', flexWrap: 'wrap' }}>
                      <strong style={{ fontSize: 20, letterSpacing: 2 }}>{bindCode.code}</strong>
                      <span className="muted" style={{ fontSize: 13 }}>
                        发送 <code>/bind {bindCode.code}</code>
                      </span>
                    </div>
                  </div>
                  <button type="button" onClick={handleCopyBindCmd}>
                    {copiedBindCmd ? '已复制' : '复制指令'}
                  </button>
                </div>
              )}

              {bindings.length === 0 ? (
                <div className="empty-state">
                  <div>暂无已绑定成员</div>
                </div>
              ) : (
                <div className="table-scroll" tabIndex={0} role="region" aria-label="已绑定成员">
                  <table>
                    <thead>
                      <tr>
                        <th className="col-title">成员账号</th>
                        <th className="col-nowrap">平台</th>
                        <th className="col-title">机器人</th>
                        <th className="col-text">外部用户</th>
                        <th className="col-nowrap">绑定时间</th>
                        <th className="col-actions">操作</th>
                      </tr>
                    </thead>
                    <tbody>
                      {bindings.map((bd) => (
                        <tr key={bd.id}>
                          <td data-label="成员账号" className="col-title">
                            <strong>{bd.yijie_username || bd.yijie_user_id}</strong>
                          </td>
                          <td data-label="平台" className="col-nowrap">
                            <span className="tag">{botPlatformLabel(bd.platform)}</span>
                          </td>
                          <td data-label="机器人" className="col-title">{bd.bot_name || bd.bot_id}</td>
                          <td data-label="外部用户" className="col-text">
                            <span>{bd.external_name ? `${bd.external_name} (${bd.external_user_id})` : bd.external_user_id}</span>
                          </td>
                          <td data-label="绑定时间" className="col-nowrap">{formatShortDateTime(bd.created_at)}</td>
                          <td data-label="操作" className="col-actions">
                            <div className="table-actions">
                              <button
                                type="button"
                                className="danger"
                                disabled={botBusyKey === `unbind:${bd.id}`}
                                onClick={() => handleDeleteBinding(bd)}
                              >
                                解绑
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
          )}

          <Modal
            open={entryModalOpen}
            title={editingChannel || editingBot ? '编辑通知渠道' : '新建通知渠道'}
            width="min(560px, 100%)"
            onClose={() => setEntryModalOpen(false)}
            footer={
              <>
                <button type="button" onClick={() => setEntryModalOpen(false)}>取消</button>
                <LoadingButton
                  type="submit"
                  form={entryMode === 'channel' ? 'settings-channel-form' : 'settings-bot-form'}
                  className="primary"
                  loading={entryMode === 'channel' ? chSaving : botSaving}
                  loadingText="保存中…"
                >
                  保存
                </LoadingButton>
              </>
            }
          >
            {entryMode === 'channel' ? (
              <>
                {chErr && <div className="alert err" style={{ marginBottom: 0 }}>{chErr}</div>}

                <form id="settings-channel-form" onSubmit={saveChannel} className="config-fields" style={{ gap: 14 }}>
                  <div className="settings-fields-2col">
                    <label>
                      名称
                      <input
                        value={chName}
                        onChange={(e) => {
                          setChName(e.target.value)
                          if (!editingChannel && !editingBot) setBotName(e.target.value)
                        }}
                        placeholder="如：家庭影院通知"
                        required
                      />
                    </label>
                    <label>
                      平台
                      <select
                        value={chKind}
                        disabled={Boolean(editingChannel)}
                        onChange={(e) => handleModalPlatformChange(e.target.value as NotificationChannelKind)}
                      >
                        {CHANNEL_KIND_OPTIONS.map((opt) => (
                          <option key={opt.value} value={opt.value}>
                            {opt.label}
                          </option>
                        ))}
                      </select>
                    </label>
                  </div>

                  {!editingChannel && (chKind === 'feishu' || chKind === 'dingtalk' || chKind === 'wecom') && (
                    <SegmentedControl
                      variant="radio"
                      size="full"
                      ariaLabel="接入方式"
                      options={[
                        { value: 'bot', label: '应用凭据' },
                        { value: 'channel', label: 'Webhook 地址' }
                      ]}
                      value={entryMode}
                      onChange={(next) => {
                        setEntryMode(next)
                        setChErr('')
                        setBotErr('')
                      }}
                    />
                  )}

                  <label>
                    推送地址
                    <input
                      value={chEndpoint}
                      onChange={(e) => setChEndpoint(e.target.value)}
                      placeholder={
                        editingChannel
                          ? '留空则保持不变'
                          : CHANNEL_KIND_OPTIONS.find((o) => o.value === chKind)?.endpointPlaceholder || 'https://...'
                      }
                      required={!editingChannel}
                    />
                  </label>

                  {chKind !== 'wecom' && (
                    <label>
                      签名密钥（可选）
                      <input
                        type="password"
                        value={chSecret}
                        onChange={(e) => setChSecret(e.target.value)}
                        placeholder={editingChannel ? '留空则保持不变' : '可选，用于 Webhook / 飞书 / 钉钉加签'}
                      />
                    </label>
                  )}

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
                    title="启用"
                    checked={chEnabled}
                    onChange={setChEnabled}
                  />
                </form>
              </>
            ) : (
              <>
                {botErr && <div className="alert err" style={{ marginBottom: 0 }}>{botErr}</div>}

                <form id="settings-bot-form" onSubmit={saveBot} className="config-fields" style={{ gap: 14 }}>
                  <div className="settings-fields-2col">
                    <label>
                      名称
                      <input
                        value={botName}
                        onChange={(e) => {
                          setBotName(e.target.value)
                          if (!editingChannel && !editingBot) setChName(e.target.value)
                        }}
                        placeholder="如：家庭 Telegram"
                        required
                      />
                    </label>
                    <label>
                      平台
                      <select
                        value={botPlatform}
                        disabled={Boolean(editingBot)}
                        onChange={(e) => handleModalPlatformChange(e.target.value as NotificationChannelKind)}
                      >
                        {(editingBot ? BOT_PLATFORM_OPTIONS : CHANNEL_KIND_OPTIONS).map((opt) => (
                          <option key={opt.value} value={opt.value}>{opt.label}</option>
                        ))}
                      </select>
                    </label>
                  </div>

                  {!editingBot && (botPlatform === 'feishu' || botPlatform === 'dingtalk' || botPlatform === 'wecom') && (
                    <SegmentedControl
                      variant="radio"
                      size="full"
                      ariaLabel="接入方式"
                      options={[
                        { value: 'bot', label: '应用凭据' },
                        { value: 'channel', label: 'Webhook 地址' }
                      ]}
                      value={entryMode}
                      onChange={(next) => {
                        setEntryMode(next)
                        setChErr('')
                        setBotErr('')
                      }}
                    />
                  )}

                  {botPlatform === 'telegram' && (
                    <>
                      <label>
                        Bot Token
                        <input
                          type="password"
                          value={botCreds.bot_token || ''}
                          onChange={(e) => setBotCreds({ ...botCreds, bot_token: e.target.value })}
                          placeholder={editingBot ? '留空保持不变' : '从 @BotFather 获取'}
                          required={!editingBot}
                        />
                      </label>
                      <label>
                        Chat ID（可选）
                        <input
                          value={botPushTarget}
                          onChange={(e) => setBotPushTarget(e.target.value)}
                          placeholder="如：123456789 或 -100...，免绑定接收推送"
                        />
                      </label>
                    </>
                  )}

                  {botPlatform === 'feishu' && (
                    <>
                      <div className="settings-fields-2col">
                        <label>
                          App ID
                          <input
                            value={botCreds.app_id || ''}
                            onChange={(e) => setBotCreds({ ...botCreds, app_id: e.target.value })}
                            placeholder={editingBot ? '留空保持不变' : 'cli_...'}
                            required={!editingBot}
                          />
                        </label>
                        <label>
                          App Secret
                          <input
                            type="password"
                            value={botCreds.app_secret || ''}
                            onChange={(e) => setBotCreds({ ...botCreds, app_secret: e.target.value })}
                            placeholder={editingBot ? '留空保持不变' : '应用密钥'}
                            required={!editingBot}
                          />
                        </label>
                      </div>
                      <label>
                        接收 ID（可选）
                        <input
                          value={botPushTarget}
                          onChange={(e) => setBotPushTarget(e.target.value)}
                          placeholder="ou_... 或群聊 oc_...，留空需绑定成员"
                        />
                      </label>
                    </>
                  )}

                  {botPlatform === 'dingtalk' && (
                    <>
                      <div className="settings-fields-2col">
                        <label>
                          Client ID (AppKey)
                          <input
                            value={botCreds.client_id || ''}
                            onChange={(e) => setBotCreds({ ...botCreds, client_id: e.target.value })}
                            placeholder={editingBot ? '留空保持不变' : 'ding...'}
                            required={!editingBot}
                          />
                        </label>
                        <label>
                          Client Secret (AppSecret)
                          <input
                            type="password"
                            value={botCreds.client_secret || ''}
                            onChange={(e) => setBotCreds({ ...botCreds, client_secret: e.target.value })}
                            placeholder={editingBot ? '留空保持不变' : '应用密钥'}
                            required={!editingBot}
                          />
                        </label>
                      </div>
                      <label>
                        接收用户 ID（可选）
                        <input
                          value={botPushTarget}
                          onChange={(e) => setBotPushTarget(e.target.value)}
                          placeholder="staffId / unionId，留空需绑定成员"
                        />
                      </label>
                    </>
                  )}

                  {botPlatform === 'wecom' && (
                    <>
                      <div className="settings-fields-2col">
                        <label>
                          企业 ID (CorpID)
                          <input
                            value={botCreds.corp_id || ''}
                            onChange={(e) => setBotCreds({ ...botCreds, corp_id: e.target.value })}
                            placeholder={editingBot ? '留空保持不变' : 'ww...'}
                            required={!editingBot}
                          />
                        </label>
                        <label>
                          应用 AgentID
                          <input
                            value={botCreds.agent_id || ''}
                            onChange={(e) => setBotCreds({ ...botCreds, agent_id: e.target.value })}
                            placeholder={editingBot ? '留空保持不变' : '如：1000002'}
                            required={!editingBot}
                          />
                        </label>
                      </div>
                      <div className="settings-fields-2col">
                        <label>
                          应用 Secret
                          <input
                            type="password"
                            value={botCreds.corp_secret || ''}
                            onChange={(e) => setBotCreds({ ...botCreds, corp_secret: e.target.value })}
                            placeholder={editingBot ? '留空保持不变' : '自建应用 Secret'}
                            required={!editingBot}
                          />
                        </label>
                        <label>
                          接收成员（可选）
                          <input
                            value={botPushTarget}
                            onChange={(e) => setBotPushTarget(e.target.value)}
                            placeholder="成员 UserID 或 @all"
                          />
                        </label>
                      </div>
                    </>
                  )}

                  <SwitchCard
                    title="事件推送"
                    checked={botEnableEventPush}
                    onChange={setBotEnableEventPush}
                  />

                  {botEnableEventPush && (
                    <div>
                      <div style={{ fontSize: 'var(--text-sm)', fontWeight: 600, color: 'var(--text-secondary)', marginBottom: 8 }}>
                        订阅事件
                      </div>
                      <div className="settings-fields-2col" style={{ gap: 8 }}>
                        {NOTIFICATION_EVENTS.map((ev) => (
                          <label key={ev.key} className="row" style={{ gap: 8, margin: 0, cursor: 'pointer' }}>
                            <input
                              type="checkbox"
                              checked={botPushEvents.includes(ev.key)}
                              onChange={(e) => toggleBotPushEvent(ev.key, e.target.checked)}
                            />
                            <span>{ev.label}</span>
                          </label>
                        ))}
                      </div>
                    </div>
                  )}

                  <SwitchCard
                    title="消息机器人"
                    checked={botEnableInteractive}
                    onChange={setBotEnableInteractive}
                  />

                  {botPlatform === 'wecom' && botEnableInteractive && (
                    <>
                      <div className="settings-fields-2col">
                        <label>
                          接收消息 Token
                          <input
                            type="password"
                            value={botCreds.token || ''}
                            onChange={(e) => setBotCreds({ ...botCreds, token: e.target.value })}
                            placeholder={editingBot ? '留空保持不变' : '回调配置 Token'}
                            required={!editingBot}
                          />
                        </label>
                        <label>
                          EncodingAESKey（43 位）
                          <input
                            type="password"
                            value={botCreds.encoding_aes_key || ''}
                            onChange={(e) => setBotCreds({ ...botCreds, encoding_aes_key: e.target.value })}
                            placeholder={editingBot ? '留空保持不变' : '43 位回调密钥'}
                            required={!editingBot}
                          />
                        </label>
                      </div>
                      <div className="alert row" style={{ fontSize: 12, justifyContent: 'space-between', alignItems: 'center', gap: 10, marginBottom: 0 }}>
                        <div style={{ flex: 1, minWidth: 0, overflow: 'hidden', textOverflow: 'ellipsis' }}>
                          回调地址：
                          <code>
                            {editingBot?.webhook_path
                              ? `${window.location.origin}${editingBot.webhook_path}`
                              : `${window.location.origin}/api/v1/im/webhook/<创建后生成>`}
                          </code>
                        </div>
                        {editingBot?.webhook_path && (
                          <button
                            type="button"
                            onClick={() => {
                              navigator.clipboard.writeText(`${window.location.origin}${editingBot.webhook_path}`).then(
                                () => toast.ok('已复制回调地址'),
                                () => toast.err('复制失败')
                              )
                            }}
                          >
                            复制
                          </button>
                        )}
                      </div>
                    </>
                  )}

                  {(botEnableInteractive || botPlatform === 'dingtalk') && (
                    <details>
                      <summary style={{ cursor: 'pointer', fontWeight: 600, fontSize: 13 }}>
                        高级选项
                      </summary>
                      <div className="config-fields" style={{ gap: 12, marginTop: 10 }}>
                        {botEnableInteractive && botPlatform !== 'wecom' && (
                          <>
                            <label>
                              连接方式
                              <select
                                value={botTransport}
                                onChange={(e) => setBotTransport(e.target.value as IMBotTransport)}
                              >
                                {(BOT_PLATFORM_OPTIONS.find((o) => o.value === botPlatform)?.transports || []).map((t) => (
                                  <option key={t.value} value={t.value}>{t.label}</option>
                                ))}
                              </select>
                            </label>

                            {botPlatform === 'telegram' && botTransport === 'webhook' && (
                              <label>
                                {botEnableInteractive ? 'Webhook Secret Token' : 'Webhook Secret Token（可选）'}
                                <input
                                  type="password"
                                  value={botCreds.webhook_secret || ''}
                                  onChange={(e) => setBotCreds({ ...botCreds, webhook_secret: e.target.value })}
                                  placeholder={editingBot ? '留空保持不变' : (botEnableInteractive ? '交互模式必填，用于校验 Webhook 回调请求' : 'Webhook 回调校验密钥')}
                                />
                              </label>
                            )}

                            {botPlatform === 'feishu' && botTransport === 'webhook' && (
                              <div className="settings-fields-2col">
                                <label>
                                  {botEnableInteractive ? 'Verification Token' : 'Verification Token（可选）'}
                                  <input
                                    type="password"
                                    value={botCreds.verification_token || ''}
                                    onChange={(e) => setBotCreds({ ...botCreds, verification_token: e.target.value })}
                                    placeholder={editingBot ? '留空保持不变' : (botEnableInteractive ? '交互模式需填写此项或 Encrypt Key' : '事件回调校验 Token')}
                                  />
                                </label>
                                <label>
                                  Encrypt Key（可选）
                                  <input
                                    type="password"
                                    value={botCreds.encrypt_key || ''}
                                    onChange={(e) => setBotCreds({ ...botCreds, encrypt_key: e.target.value })}
                                    placeholder={editingBot ? '留空保持不变' : '事件解密密钥'}
                                  />
                                </label>
                              </div>
                            )}

                            {botTransport === 'webhook' && (
                              <div className="alert row" style={{ fontSize: 12, justifyContent: 'space-between', alignItems: 'center', gap: 10, marginBottom: 0 }}>
                                <div style={{ flex: 1, minWidth: 0, overflow: 'hidden', textOverflow: 'ellipsis' }}>
                                  回调地址：
                                  <code>
                                    {editingBot?.webhook_path
                                      ? `${window.location.origin}${editingBot.webhook_path}`
                                      : `${window.location.origin}/api/v1/im/webhook/<创建后生成>`}
                                  </code>
                                </div>
                                {editingBot?.webhook_path && (
                                  <button
                                    type="button"
                                    onClick={() => {
                                      navigator.clipboard.writeText(`${window.location.origin}${editingBot.webhook_path}`).then(
                                        () => toast.ok('已复制回调地址'),
                                        () => toast.err('复制失败')
                                      )
                                    }}
                                  >
                                    复制
                                  </button>
                                )}
                              </div>
                            )}
                          </>
                        )}

                        {botPlatform === 'dingtalk' && (
                          <label>
                            Robot Code（可选）
                            <input
                              value={botCreds.robot_code || ''}
                              onChange={(e) => setBotCreds({ ...botCreds, robot_code: e.target.value })}
                              placeholder="留空默认同 Client ID"
                            />
                          </label>
                        )}

                        {botEnableInteractive && (
                          <>
                            <div className="settings-fields-2col">
                              <label>
                                默认入库方式
                                <select
                                  value={botAutoMode}
                                  onChange={(e) => setBotAutoMode(e.target.value === 'manual' ? 'manual' : 'auto')}
                                >
                                  <option value="auto">自动入库（匹配不准时确认）</option>
                                  <option value="manual">始终手动选源</option>
                                </select>
                              </label>
                              <label>
                                默认画质策略
                                <select
                                  value={botProfileID}
                                  onChange={(e) => setBotProfileID(e.target.value)}
                                >
                                  <option value="">跟随系统默认</option>
                                  {qualityProfiles.map((qp) => (
                                    <option key={qp.id} value={qp.id}>{qp.name}</option>
                                  ))}
                                </select>
                              </label>
                            </div>

                            <label>
                              默认保存位置（可选）
                              <input
                                value={botProviderID}
                                onChange={(e) => setBotProviderID(e.target.value)}
                                placeholder="留空自动选择"
                              />
                            </label>
                          </>
                        )}
                      </div>
                    </details>
                  )}

                  <SwitchCard
                    title="启用"
                    checked={botEnabled}
                    onChange={setBotEnabled}
                  />
                </form>
              </>
            )}
          </Modal>
        </div>
      )}

      {tab === 'backup' && (
      <div className="card" data-testid="config-bundle-card">
        <div className="card-header">
          <div>
            <h2>备份与迁移</h2>
            <div className="muted" style={{ fontSize: 12 }}>
              不含密钥与凭据，恢复后需重新填写
            </div>
          </div>
          <button type="button" className="primary" onClick={exportUnifiedBackup}>导出完整备份 (.tar.gz)</button>
        </div>

        <div className="config-fields">
          <div className="row" style={{ justifyContent: 'space-between', flexWrap: 'wrap', gap: 10 }}>
            <input
              type="file"
              accept=".tar.gz,.tgz,.yijiebak,application/gzip"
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
              校验目录是否存在
            </label>
          </div>

          {unifiedFile && (
            <div className="row">
              <span className="tag ok">已选择备份 {unifiedFile.name} ({Math.ceil(unifiedFile.size / 1024)} KB)</span>
              <button type="button" onClick={preflightUnified}>校验</button>
              <button type="button" className="primary" onClick={restoreUnified} disabled={!unifiedToken}>确认恢复（需重启生效）</button>
            </div>
          )}

          {unifiedPreflight && (
            <div className={`alert ${unifiedPreflight.valid ? 'ok' : 'err'}`} style={{ marginBottom: 0 }}>
              <strong>校验：{unifiedPreflight.valid ? '通过' : '未通过'}</strong>
              ｜数据库完整性：{unifiedPreflight.db_integrity_ok ? '正常' : '异常'}
            </div>
          )}

          {pendingCreds.length > 0 && (
            <div>
              <div style={{ fontWeight: 600, fontSize: 13, marginBottom: 6 }}>补填密钥（可选）</div>
              <div className="form-grid">
                {pendingCreds.map((pc: any) => (
                  <label key={pc.key}>
                    {pc.label} (<code>{pc.key}</code>)
                    <input
                      type="password"
                      value={refills[pc.key] || ''}
                      onChange={(e) => setRefills({ ...refills, [pc.key]: e.target.value })}
                      placeholder={pc.hint || '留空则不填写'}
                    />
                  </label>
                ))}
              </div>
            </div>
          )}

          {unifiedRestoreRep && (
            <div className="alert ok" style={{ marginBottom: 0 }}>
              {unifiedRestoreRep.message}
            </div>
          )}
        </div>
      </div>
      )}

      {tab === 'ops' && (
      <div className="settings-ops-grid">
        <div className="card">
          <div className="card-header">
            <h2>近期异步任务</h2>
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
                      <td data-label="类型" className="col-nowrap">{opsTaskKindLabel(t.kind)}</td>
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

        <div className="card" style={{ display: 'flex', flexDirection: 'column' }}>
          <div className="card-header">
            <h2>运行日志</h2>
          </div>
          <div className="log-box" style={{ flex: 1, minHeight: 280, maxHeight: 'none' }}>{logs.length ? logs.join('\n') : '暂无日志'}</div>
        </div>
      </div>
      )}
    </div>
  )
}
