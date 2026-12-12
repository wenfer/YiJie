import React, { useEffect, useMemo, useRef, useState } from 'react'
import { api, isAbortError } from '../lib/api'
import { useToast } from '../hooks/useToast'
import { useConfirm } from '../hooks/useConfirm'
import Modal from '../components/Modal'
import SegmentedControl from '../components/SegmentedControl'
import Pagination from '../components/Pagination'
import { Skeleton, SkeletonCard } from '../components/Skeleton'

interface LiveSource {
  id: string
  name: string
  source_type: 'url' | 'file' | 'inline'
  url?: string
  content?: string
  epg_url?: string
  user_agent?: string
  refresh_interval_mins: number
  proxy_mode: 'redirect' | 'proxy'
  enabled: boolean
  channel_count: number
  last_sync_at?: string
  last_status: string
  last_error?: string
  created_at: string
  updated_at: string
}

interface LiveChannel {
  id: string
  source_id: string
  source_name?: string
  name: string
  group_title: string
  channel_number?: string
  tvg_id?: string
  tvg_name?: string
  logo_url?: string
  stream_url: string
  sort_order: number
  enabled: boolean
  check_status?: string
  check_latency_ms?: number
  check_error?: string
  checked_at?: string
}

interface ChannelCheckStatus {
  running: boolean
  source_id?: string
  total: number
  checked: number
  ok: number
  dead: number
  last_error?: string
}

interface ChannelListResponse {
  items: LiveChannel[]
  total: number
  limit: number
  offset: number
  groups: string[]
}

const PAGE_SIZE = 50

const SOURCE_TYPE_LABELS: Record<string, string> = {
  url: 'URL 订阅',
  inline: '文本 / 文件导入',
  file: '本地路径'
}

const REFRESH_OPTIONS = [
  { value: 0, label: '仅手动拉取' },
  { value: 30, label: '每 30 分钟' },
  { value: 60, label: '每 1 小时' },
  { value: 360, label: '每 6 小时' },
  { value: 720, label: '每 12 小时' },
  { value: 1440, label: '每 24 小时' }
]

function formatRefreshLabel(mins: number): string {
  if (!mins || mins <= 0) return '仅手动'
  if (mins < 60) return `每 ${mins} 分钟`
  if (mins % 60 === 0) return `每 ${mins / 60} 小时`
  return `每 ${mins} 分钟`
}

function formatSyncBadge(src: LiveSource, syncing: boolean) {
  if (syncing) return <span className="tag">拉取中…</span>
  if (src.last_status === 'ok') return <span className="tag ok">正常</span>
  if (src.last_status === 'error') return <span className="tag err">失败</span>
  return <span className="tag">未同步</span>
}

export default function LiveTVPage() {
  const toast = useToast()
  const confirm = useConfirm()

  const [liveTab, setLiveTab] = useState<'channels' | 'sources'>('channels')
  const [sources, setSources] = useState<LiveSource[]>([])
  const [channels, setChannels] = useState<LiveChannel[]>([])
  const [groups, setGroups] = useState<string[]>([])
  const [totalChannels, setTotalChannels] = useState(0)
  const [syncingId, setSyncingId] = useState<string | null>(null)
  const [loadingChannels, setLoadingChannels] = useState(false)

  // Channel filters & pagination
  const [sourceFilter, setSourceFilter] = useState('')
  const [groupFilter, setGroupFilter] = useState('')
  const [statusFilter, setStatusFilter] = useState<'' | 'ok' | 'dead'>('')
  const [searchInput, setSearchInput] = useState('')
  const [searchQuery, setSearchQuery] = useState('')
  const [onlyEnabled, setOnlyEnabled] = useState(false)
  const [page, setPage] = useState(0)
  const [selectedIds, setSelectedIds] = useState<Set<string>>(new Set())
  const [checkStatus, setCheckStatus] = useState<ChannelCheckStatus | null>(null)
  const lastCheckedRef = useRef<number>(-1)

  // Source modal state
  const [sourceModalOpen, setSourceModalOpen] = useState(false)
  const [editingSource, setEditingSource] = useState<LiveSource | null>(null)
  const [srcName, setSrcName] = useState('')
  const [srcType, setSrcType] = useState<'url' | 'inline' | 'file'>('url')
  const [srcUrl, setSrcUrl] = useState('')
  const [srcContent, setSrcContent] = useState('')
  const [srcRefreshMins, setSrcRefreshMins] = useState(360)
  const [srcProxyMode, setSrcProxyMode] = useState<'redirect' | 'proxy'>('redirect')
  const [srcEpgUrl, setSrcEpgUrl] = useState('')
  const [srcUserAgent, setSrcUserAgent] = useState('')
  const [srcEnabled, setSrcEnabled] = useState(true)
  const [srcSaving, setSrcSaving] = useState(false)
  const fileInputRef = useRef<HTMLInputElement | null>(null)

  // Channel edit modal state
  const [editingChannel, setEditingChannel] = useState<LiveChannel | null>(null)
  const [chName, setChName] = useState('')
  const [chGroup, setChGroup] = useState('')
  const [chNumber, setChNumber] = useState('')
  const [chLogoUrl, setChLogoUrl] = useState('')
  const [chStreamUrl, setChStreamUrl] = useState('')
  const [chEnabled, setChEnabled] = useState(true)
  const [chSaving, setChSaving] = useState(false)

  const loadSources = async () => {
    try {
      const list = await api<LiveSource[]>('/api/v1/livetv/sources')
      setSources(list || [])
    } catch (e: any) {
      toast.err(e.message)
    }
  }

  const loadChannelsAbortRef = useRef<AbortController | null>(null)

  const loadChannels = async (targetPage = page) => {
    loadChannelsAbortRef.current?.abort()
    const controller = new AbortController()
    loadChannelsAbortRef.current = controller
    setLoadingChannels(true)
    try {
      const params = new URLSearchParams()
      if (sourceFilter) params.set('source_id', sourceFilter)
      if (groupFilter) params.set('group', groupFilter)
      if (statusFilter) params.set('status', statusFilter)
      if (searchQuery) params.set('q', searchQuery)
      if (onlyEnabled) params.set('enabled', '1')
      params.set('limit', String(PAGE_SIZE))
      params.set('offset', String(targetPage * PAGE_SIZE))

      const res = await api<ChannelListResponse>(`/api/v1/livetv/channels?${params.toString()}`, {
        signal: controller.signal
      })
      if (controller.signal.aborted) return
      setChannels(res?.items || [])
      setTotalChannels(res?.total || 0)
      setGroups(res?.groups || [])
      setSelectedIds(new Set())
    } catch (e: any) {
      if (isAbortError(e)) return
      toast.err(e.message)
    } finally {
      if (loadChannelsAbortRef.current === controller) {
        setLoadingChannels(false)
      }
    }
  }

  useEffect(() => {
    return () => loadChannelsAbortRef.current?.abort()
  }, [])

  const reloadAll = async () => {
    await Promise.all([loadSources(), loadChannels(page)])
  }

  useEffect(() => {
    loadSources()
    api<ChannelCheckStatus>('/api/v1/livetv/channels/check/status')
      .then((st) => {
        if (st?.running) {
          lastCheckedRef.current = st.checked
          setCheckStatus(st)
        }
      })
      .catch(() => {})
  }, [])

  useEffect(() => {
    if (!checkStatus?.running) return
    let stopped = false
    const timer = window.setInterval(async () => {
      if (stopped) return
      try {
        const st = await api<ChannelCheckStatus>('/api/v1/livetv/channels/check/status')
        if (stopped || !st) return
        setCheckStatus(st)
        if (st.checked !== lastCheckedRef.current || !st.running) {
          lastCheckedRef.current = st.checked
          void loadChannels(page)
        }
        if (!st.running) {
          window.clearInterval(timer)
          toast.ok(`检测完成：可用 ${st.ok} 个，失效 ${st.dead} 个`)
        }
      } catch {
        // ignore transient poll error
      }
    }, 1500)
    return () => {
      stopped = true
      window.clearInterval(timer)
    }
  }, [checkStatus?.running, page])

  useEffect(() => {
    const timer = window.setTimeout(() => {
      setPage(0)
      setSearchQuery(searchInput.trim())
    }, 250)
    return () => window.clearTimeout(timer)
  }, [searchInput])

  useEffect(() => {
    loadChannels(page)
  }, [sourceFilter, groupFilter, statusFilter, searchQuery, onlyEnabled, page])

  const openCreateSource = () => {
    setEditingSource(null)
    setSrcName('')
    setSrcType('url')
    setSrcUrl('')
    setSrcContent('')
    setSrcRefreshMins(360)
    setSrcProxyMode('redirect')
    setSrcEpgUrl('')
    setSrcUserAgent('')
    setSrcEnabled(true)
    setSourceModalOpen(true)
  }

  const openEditSource = (src: LiveSource) => {
    setEditingSource(src)
    setSrcName(src.name || '')
    setSrcType(src.source_type || 'url')
    setSrcUrl(src.url || '')
    setSrcContent(src.content || '')
    setSrcRefreshMins(src.refresh_interval_mins ?? 0)
    setSrcProxyMode(src.proxy_mode || 'redirect')
    setSrcEpgUrl(src.epg_url || '')
    setSrcUserAgent(src.user_agent || '')
    setSrcEnabled(Boolean(src.enabled))
    setSourceModalOpen(true)
  }

  const handleFilePicked = async (e: React.ChangeEvent<HTMLInputElement>) => {
    const file = e.target.files?.[0]
    if (!file) return
    try {
      const text = await file.text()
      setSrcContent(text)
      if (!srcName.trim()) {
        setSrcName(file.name.replace(/\.(m3u8?|txt)$/i, ''))
      }
      toast.ok(`已读取文件「${file.name}」`)
    } catch (err: any) {
      toast.err(err?.message || '读取文件失败')
    } finally {
      e.target.value = ''
    }
  }

  const saveSource = async (e: React.FormEvent) => {
    e.preventDefault()
    if (!srcName.trim()) {
      toast.err('请输入直播源名称')
      return
    }
    if ((srcType === 'url' || srcType === 'file') && !srcUrl.trim()) {
      toast.err(srcType === 'url' ? '请输入订阅 URL' : '请输入服务器文件路径')
      return
    }
    if (srcType === 'inline' && !srcContent.trim()) {
      toast.err('请粘贴或上传 M3U / TXT 频道内容')
      return
    }

    setSrcSaving(true)
    const payload = {
      name: srcName.trim(),
      source_type: srcType,
      url: srcType === 'inline' ? '' : srcUrl.trim(),
      content: srcType === 'inline' ? srcContent : '',
      epg_url: srcEpgUrl.trim(),
      user_agent: srcUserAgent.trim(),
      refresh_interval_mins: srcType === 'inline' ? 0 : srcRefreshMins,
      proxy_mode: srcProxyMode,
      enabled: srcEnabled,
      auto_sync: !editingSource
    }

    try {
      if (editingSource) {
        await api(`/api/v1/livetv/sources/${editingSource.id}`, {
          method: 'PUT',
          body: JSON.stringify(payload)
        })
        toast.ok('直播源已更新')
      } else {
        const res = await api<{ source: LiveSource; sync?: { total?: number } | null; sync_error?: string }>(
          '/api/v1/livetv/sources',
          {
            method: 'POST',
            body: JSON.stringify(payload)
          }
        )
        if (res?.sync_error) {
          toast.err(`直播源已保存，但拉取频道失败：${res.sync_error}`)
        } else {
          toast.ok(`已导入直播源，拉取 ${res?.sync?.total ?? 0} 个频道`)
        }
      }
      setSourceModalOpen(false)
      setPage(0)
      await Promise.all([loadSources(), loadChannels(0)])
    } catch (err: any) {
      toast.err(err.message)
    } finally {
      setSrcSaving(false)
    }
  }

  const syncSource = async (src: LiveSource) => {
    setSyncingId(src.id)
    try {
      const res = await api<{ total: number; added: number; updated: number; removed: number }>(
        `/api/v1/livetv/sources/${src.id}/sync`,
        { method: 'POST' }
      )
      toast.ok(`同步完成：共 ${res.total} 个频道（新增 ${res.added} / 更新 ${res.updated} / 移除 ${res.removed}）`)
      await reloadAll()
    } catch (err: any) {
      toast.err(err.message)
      loadSources()
    } finally {
      setSyncingId(null)
    }
  }

  const deleteSource = async (src: LiveSource) => {
    const ok = await confirm({
      title: `删除直播源「${src.name}」`,
      message: '其名下所有电视频道也会一并移除。',
      confirmLabel: '删除直播源',
      destructive: true
    })
    if (!ok) return
    try {
      await api(`/api/v1/livetv/sources/${src.id}`, { method: 'DELETE' })
      toast.ok('直播源已删除')
      if (sourceFilter === src.id) {
        setSourceFilter('')
        setGroupFilter('')
      }
      setPage(0)
      await Promise.all([loadSources(), loadChannels(0)])
    } catch (err: any) {
      toast.err(err.message)
    }
  }

  const toggleChannelEnabled = async (ch: LiveChannel, nextEnabled: boolean) => {
    try {
      const updated = await api<LiveChannel>(`/api/v1/livetv/channels/${ch.id}`, {
        method: 'PATCH',
        body: JSON.stringify({ enabled: nextEnabled })
      })
      setChannels((prev) => prev.map((item) => (item.id === ch.id ? { ...item, enabled: updated.enabled } : item)))
    } catch (err: any) {
      toast.err(err.message)
    }
  }

  const openEditChannel = (ch: LiveChannel) => {
    setEditingChannel(ch)
    setChName(ch.name || '')
    setChGroup(ch.group_title || '')
    setChNumber(ch.channel_number || '')
    setChLogoUrl(ch.logo_url || '')
    setChStreamUrl(ch.stream_url || '')
    setChEnabled(Boolean(ch.enabled))
  }

  const saveChannel = async (e: React.FormEvent) => {
    e.preventDefault()
    if (!editingChannel) return
    if (!chName.trim() || !chStreamUrl.trim()) {
      toast.err('频道名称和播放地址不能为空')
      return
    }
    setChSaving(true)
    try {
      await api(`/api/v1/livetv/channels/${editingChannel.id}`, {
        method: 'PATCH',
        body: JSON.stringify({
          name: chName.trim(),
          group_title: chGroup.trim() || '默认分组',
          channel_number: chNumber.trim(),
          logo_url: chLogoUrl.trim(),
          stream_url: chStreamUrl.trim(),
          enabled: chEnabled
        })
      })
      toast.ok('频道信息已保存')
      setEditingChannel(null)
      await loadChannels(page)
    } catch (err: any) {
      toast.err(err.message)
    } finally {
      setChSaving(false)
    }
  }

  const deleteChannel = async (ch: LiveChannel) => {
    const ok = await confirm({
      title: `删除电视频道「${ch.name}」`,
      confirmLabel: '删除频道',
      destructive: true
    })
    if (!ok) return
    try {
      await api(`/api/v1/livetv/channels/${ch.id}`, { method: 'DELETE' })
      toast.ok('频道已删除')
      await reloadAll()
    } catch (err: any) {
      toast.err(err.message)
    }
  }

  const batchEnable = async (enabled: boolean) => {
    const ids = Array.from(selectedIds)
    if (ids.length === 0) return
    try {
      const res = await api<{ updated: number }>('/api/v1/livetv/channels/batch-enable', {
        method: 'POST',
        body: JSON.stringify({ ids, enabled })
      })
      toast.ok(`已${enabled ? '启用' : '停用'} ${res?.updated ?? ids.length} 个频道`)
      await loadChannels(page)
    } catch (err: any) {
      toast.err(err.message)
    }
  }

  const exportM3U = async () => {
    try {
      const params = new URLSearchParams()
      if (sourceFilter) params.set('source_id', sourceFilter)
      if (groupFilter) params.set('group', groupFilter)
      const qs = params.toString()
      const resp = await fetch(`/api/v1/livetv/playlist.m3u${qs ? `?${qs}` : ''}`, {
        credentials: 'include'
      })
      if (!resp.ok) {
        const body = await resp.json().catch(() => ({}))
        throw new Error(body.error || `导出失败 (${resp.status})`)
      }
      const blob = await resp.blob()
      const url = URL.createObjectURL(blob)
      const a = document.createElement('a')
      a.href = url
      a.download = 'yijie-livetv.m3u'
      document.body.appendChild(a)
      a.click()
      a.remove()
      URL.revokeObjectURL(url)
      toast.ok('已导出 M3U 播放列表')
    } catch (err: any) {
      toast.err(err?.message || '导出 M3U 失败')
    }
  }

  const startCheck = async (opts?: { source_id?: string; group_title?: string; query?: string }) => {
    try {
      const st = await api<ChannelCheckStatus>('/api/v1/livetv/channels/check', {
        method: 'POST',
        body: JSON.stringify({
          source_id: opts?.source_id || '',
          group_title: opts?.group_title || '',
          query: opts?.query || ''
        })
      })
      lastCheckedRef.current = st?.checked ?? 0
      setCheckStatus(st)
      if (!st?.running) {
        toast.ok('没有需要检测的频道')
      }
    } catch (err: any) {
      toast.err(err?.message || '启动频道检测失败')
    }
  }

  const cancelCheck = async () => {
    try {
      const st = await api<ChannelCheckStatus>('/api/v1/livetv/channels/check/cancel', { method: 'POST' })
      if (st) setCheckStatus(st)
    } catch (err: any) {
      toast.err(err?.message || '停止检测失败')
    }
  }

  const allSelectedOnPage = useMemo(
    () => channels.length > 0 && channels.every((c) => selectedIds.has(c.id)),
    [channels, selectedIds]
  )

  const toggleSelectAll = () => {
    if (allSelectedOnPage) {
      setSelectedIds(new Set())
    } else {
      setSelectedIds(new Set(channels.map((c) => c.id)))
    }
  }

  const toggleSelectOne = (id: string) => {
    setSelectedIds((prev) => {
      const next = new Set(prev)
      if (next.has(id)) next.delete(id)
      else next.add(id)
      return next
    })
  }

  const totalPages = Math.max(1, Math.ceil(totalChannels / PAGE_SIZE))

  return (
    <div>
      <div className="page-header has-tabs">
        <h1 style={{ margin: 0 }}>电视直播源</h1>
        <SegmentedControl
          className="page-header-tabs"
          options={[
            { value: 'channels', label: `电视频道 (${totalChannels})` },
            { value: 'sources', label: `直播源 (${sources.length})` }
          ]}
          value={liveTab}
          onChange={setLiveTab}
          ariaLabel="电视直播源视图"
        />
        <div className="page-header-actions">
          <button type="button" onClick={exportM3U}>导出 M3U</button>
          <button type="button" onClick={reloadAll}>刷新</button>
          <button type="button" className="primary" onClick={openCreateSource}>+ 导入直播源</button>
        </div>
      </div>

      {liveTab === 'sources' && (
      <div className="card">
        <div className="card-header">
          <h2 style={{ margin: 0 }}>直播源列表</h2>
        </div>
        {sources.length === 0 ? (
          <div className="empty-state">暂无直播源</div>
        ) : (
          <div className="table-scroll">
            <table>
              <thead>
                <tr>
                  <th className="col-title">名称</th>
                  <th className="col-nowrap">导入方式</th>
                  <th className="col-nowrap">频道数</th>
                  <th className="col-nowrap">自动拉取</th>
                  <th className="col-nowrap">播放方式</th>
                  <th className="col-nowrap">状态</th>
                  <th className="col-actions">操作</th>
                </tr>
              </thead>
              <tbody>
                {sources.map((src) => (
                  <tr key={src.id}>
                    <td data-label="名称" className="col-title">
                      <strong>{src.name}</strong>
                      {!src.enabled && <span className="tag" style={{ marginLeft: 6 }}>已停用</span>}
                      {src.last_error && (
                        <div style={{ fontSize: 'var(--text-xs)', color: 'var(--danger-text)', marginTop: 2 }}>
                          {src.last_error}
                        </div>
                      )}
                    </td>
                    <td data-label="导入方式" className="col-nowrap">{SOURCE_TYPE_LABELS[src.source_type] || src.source_type}</td>
                    <td data-label="频道数" className="col-nowrap">{src.channel_count}</td>
                    <td data-label="自动拉取" className="col-nowrap">{src.source_type === 'inline' ? '不自动更新' : formatRefreshLabel(src.refresh_interval_mins)}</td>
                    <td data-label="播放方式" className="col-nowrap">{src.proxy_mode === 'proxy' ? '服务器转发' : '直连播放'}</td>
                    <td data-label="状态" className="col-nowrap">
                      {formatSyncBadge(src, syncingId === src.id)}
                      {src.last_sync_at && (
                        <div style={{ fontSize: 12, color: 'var(--text-secondary)', marginTop: 2 }}>{src.last_sync_at}</div>
                      )}
                    </td>
                    <td data-label="操作" className="col-actions">
                      <div className="table-actions">
                        <button
                          type="button"
                          className="tinted"
                          disabled={syncingId === src.id}
                          onClick={() => syncSource(src)}
                        >
                          {syncingId === src.id ? '拉取中…' : '拉取频道'}
                        </button>
                        {checkStatus?.running && checkStatus.source_id === src.id ? (
                          <button type="button" className="danger" onClick={cancelCheck}>
                            停止检测
                          </button>
                        ) : (
                          <button
                            type="button"
                            disabled={Boolean(checkStatus?.running)}
                            onClick={() => startCheck({ source_id: src.id })}
                          >
                            检测可用性
                          </button>
                        )}
                        <button type="button" onClick={() => openEditSource(src)}>编辑</button>
                        <button type="button" className="danger" onClick={() => deleteSource(src)}>删除</button>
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

      {liveTab === 'channels' && (
      <div className="card">
        <div className="card-header" style={{ flexWrap: 'wrap', gap: 10 }}>
          <h2 style={{ margin: 0 }}>电视频道列表</h2>
          <div className="row" style={{ flexWrap: 'wrap', gap: 8 }}>
            {selectedIds.size > 0 && (
              <>
                <button type="button" onClick={() => batchEnable(true)}>批量启用 ({selectedIds.size})</button>
                <button type="button" onClick={() => batchEnable(false)}>批量停用 ({selectedIds.size})</button>
              </>
            )}
            {checkStatus?.running ? (
              <button type="button" className="tinted" onClick={cancelCheck}>
                {`检测中 ${checkStatus.checked}/${checkStatus.total} · 停止`}
              </button>
            ) : (
              <button
                type="button"
                className="tinted"
                disabled={totalChannels === 0}
                onClick={() =>
                  startCheck({
                    source_id: sourceFilter,
                    group_title: groupFilter,
                    query: searchQuery
                  })
                }
              >
                检测当前列表
              </button>
            )}
            <select
              value={sourceFilter}
              onChange={(e) => {
                setSourceFilter(e.target.value)
                setGroupFilter('')
                setPage(0)
              }}
              aria-label="按直播源筛选"
              style={{ width: 148 }}
            >
              <option value="">全部直播源</option>
              {sources.map((s) => (
                <option key={s.id} value={s.id}>{s.name}</option>
              ))}
            </select>
            <select
              value={groupFilter}
              onChange={(e) => {
                setGroupFilter(e.target.value)
                setPage(0)
              }}
              aria-label="按分组筛选"
              style={{ width: 128 }}
            >
              <option value="">全部分组</option>
              {groups.map((g) => (
                <option key={g} value={g}>{g}</option>
              ))}
            </select>
            <select
              value={statusFilter}
              onChange={(e) => {
                setStatusFilter(e.target.value as '' | 'ok' | 'dead')
                setPage(0)
              }}
              aria-label="按检测状态筛选"
              style={{ width: 120 }}
            >
              <option value="">全部状态</option>
              <option value="ok">仅看可用</option>
              <option value="dead">仅看失效</option>
            </select>
            <input
              type="search"
              value={searchInput}
              onChange={(e) => setSearchInput(e.target.value)}
              placeholder="搜索频道名称 / 台号"
              style={{ width: 180 }}
            />
            <label className="row" style={{ gap: 6, fontSize: 13, cursor: 'pointer', whiteSpace: 'nowrap' }}>
              <input
                type="checkbox"
                checked={onlyEnabled}
                onChange={(e) => {
                  setOnlyEnabled(e.target.checked)
                  setPage(0)
                }}
              />
              仅看已启用
            </label>
          </div>
        </div>

        {loadingChannels && channels.length === 0 ? (
          <div style={{ display: 'flex', flexDirection: 'column', gap: 10, padding: '12px 0' }} role="status" aria-label="加载中">
            <Skeleton style={{ width: '92%' }} />
            <Skeleton style={{ width: '78%' }} />
            <Skeleton style={{ width: '85%' }} />
          </div>
        ) : channels.length === 0 ? (
          <div className="empty-state">暂无频道</div>
        ) : (
          <>
            <div className="table-scroll">
              <table>
                <thead>
                  <tr>
                    <th className="col-check">
                      <input
                        type="checkbox"
                        checked={allSelectedOnPage}
                        onChange={toggleSelectAll}
                        aria-label="全选本页频道"
                      />
                    </th>
                    <th className="col-nowrap">台号</th>
                    <th className="col-nowrap">台标</th>
                    <th className="col-title">频道名称</th>
                    <th className="col-nowrap">分组</th>
                    <th className="col-nowrap">所属源</th>
                    <th className="col-url">播放地址</th>
                    <th className="col-nowrap">状态</th>
                    <th className="col-nowrap">启用</th>
                    <th className="col-actions">操作</th>
                  </tr>
                </thead>
                <tbody>
                  {channels.map((ch) => (
                    <tr key={ch.id}>
                      <td data-label="选择" className="col-check">
                        <input
                          type="checkbox"
                          checked={selectedIds.has(ch.id)}
                          onChange={() => toggleSelectOne(ch.id)}
                          aria-label={`选择 ${ch.name}`}
                        />
                      </td>
                      <td data-label="台号" className="col-nowrap">{ch.channel_number || '-'}</td>
                      <td data-label="台标" className="col-nowrap">
                        {ch.logo_url ? (
                          <img
                            src={ch.logo_url}
                            alt={ch.name}
                            style={{ width: 32, height: 22, objectFit: 'contain', borderRadius: 4, background: 'var(--media-thumb-bg)' }}
                            onError={(e) => {
                              e.currentTarget.style.display = 'none'
                            }}
                          />
                        ) : (
                          <span style={{ color: 'var(--text-secondary)', fontSize: 12 }}>-</span>
                        )}
                      </td>
                      <td data-label="频道名称" className="col-title"><strong>{ch.name}</strong></td>
                      <td data-label="分组" className="col-nowrap"><span className="tag">{ch.group_title || '默认分组'}</span></td>
                      <td data-label="所属源" className="col-nowrap">{ch.source_name || '-'}</td>
                      <td data-label="播放地址" className="col-url">
                        <code className="cell-ellipsis" title={ch.stream_url}>{ch.stream_url}</code>
                      </td>
                      <td data-label="状态" className="col-nowrap">
                        {ch.check_status === 'ok' ? (
                          <span className="tag ok">
                            {ch.check_latency_ms ? `可用 ${ch.check_latency_ms}ms` : '可用'}
                          </span>
                        ) : ch.check_status === 'dead' ? (
                          <span className="tag err" title={ch.check_error || '不可用'}>
                            失效
                          </span>
                        ) : (
                          <span style={{ color: 'var(--text-secondary)', fontSize: 12 }}>-</span>
                        )}
                      </td>
                      <td data-label="启用" className="col-nowrap">
                        <input
                          type="checkbox"
                          className="switch-input"
                          checked={ch.enabled}
                          onChange={(e) => toggleChannelEnabled(ch, e.target.checked)}
                          aria-label={`启用 ${ch.name}`}
                        />
                      </td>
                      <td data-label="操作" className="col-actions">
                        <div className="table-actions">
                          <button type="button" onClick={() => openEditChannel(ch)}>编辑</button>
                          <button type="button" className="danger" onClick={() => deleteChannel(ch)}>删除</button>
                        </div>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>

            <Pagination
              page={page + 1}
              totalPages={totalPages}
              totalItems={totalChannels}
              pageSize={PAGE_SIZE}
              itemUnit="个频道"
              onPageChange={(p) => setPage(p - 1)}
            />
          </>
        )}
      </div>
      )}

      <Modal
        open={sourceModalOpen}
        title={editingSource ? '编辑直播源' : '导入直播源'}
        width="min(640px, 100%)"
        dismissOnBackdrop={srcName.trim() === '' && srcUrl.trim() === '' && srcContent.trim() === '' && !editingSource}
        onClose={() => setSourceModalOpen(false)}
        footer={
          <>
            <button type="button" onClick={() => setSourceModalOpen(false)}>取消</button>
            <button type="submit" form="livetv-source-form" className="primary" disabled={srcSaving}>
              {srcSaving ? '保存并拉取中…' : (editingSource ? '保存修改' : '导入并拉取频道')}
            </button>
          </>
        }
      >
        <form id="livetv-source-form" onSubmit={saveSource} className="config-fields" style={{ gap: 14 }}>
          <div className="settings-fields-2col">
            <label>
              直播源名称
              <input
                value={srcName}
                onChange={(e) => setSrcName(e.target.value)}
                placeholder="如：IPTV 央视卫视"
                required
              />
            </label>
            <div>
              <span style={{ display: 'block', fontSize: 13, marginBottom: 6 }}>导入方式</span>
              <SegmentedControl
                variant="radio"
                options={[
                  { value: 'url', label: 'URL 订阅' },
                  { value: 'inline', label: '文本 / 文件' },
                  { value: 'file', label: '本地路径' }
                ]}
                value={srcType}
                onChange={setSrcType}
                ariaLabel="导入方式"
              />
            </div>
          </div>

          {srcType === 'url' && (
            <label>
              订阅地址
              <input
                value={srcUrl}
                onChange={(e) => setSrcUrl(e.target.value)}
                placeholder="https://example.com/iptv.m3u"
                required
              />
            </label>
          )}

          {srcType === 'file' && (
            <label>
              服务器文件路径
              <input
                value={srcUrl}
                onChange={(e) => setSrcUrl(e.target.value)}
                placeholder="/config/iptv.m3u"
                required
              />
            </label>
          )}

          {srcType === 'inline' && (
            <div>
              <div className="row" style={{ justifyContent: 'space-between', marginBottom: 6 }}>
                <span style={{ fontSize: 13 }}>M3U / TXT 频道内容</span>
                <div>
                  <input
                    ref={fileInputRef}
                    type="file"
                    accept=".m3u,.m3u8,.txt"
                    style={{ display: 'none' }}
                    onChange={handleFilePicked}
                  />
                  <button type="button" onClick={() => fileInputRef.current?.click()}>
                    选择文件
                  </button>
                </div>
              </div>
              <textarea
                rows={6}
                value={srcContent}
                onChange={(e) => setSrcContent(e.target.value)}
                placeholder={'#EXTM3U\n#EXTINF:-1 group-title="央视",CCTV-1\nhttp://example.com/cctv1.m3u8'}
                style={{ width: '100%', fontFamily: 'monospace', fontSize: 12 }}
                required
              />
            </div>
          )}

          <div className="settings-fields-2col">
            <label>
              自动更新周期
              <select
                value={srcRefreshMins}
                onChange={(e) => setSrcRefreshMins(Number(e.target.value))}
                disabled={srcType === 'inline'}
              >
                {REFRESH_OPTIONS.map((opt) => (
                  <option key={opt.value} value={opt.value}>{opt.label}</option>
                ))}
              </select>
            </label>
            <label>
              播放方式
              <select
                value={srcProxyMode}
                onChange={(e) => setSrcProxyMode(e.target.value as 'redirect' | 'proxy')}
              >
                <option value="redirect">直连播放</option>
                <option value="proxy">服务器转发</option>
              </select>
            </label>
          </div>

          <div className="settings-fields-2col">
            <label>
              EPG 节目单地址
              <input
                value={srcEpgUrl}
                onChange={(e) => setSrcEpgUrl(e.target.value)}
                placeholder="https://example.com/epg.xml.gz"
              />
            </label>
            <label>
              自定义 User-Agent
              <input
                value={srcUserAgent}
                onChange={(e) => setSrcUserAgent(e.target.value)}
                placeholder="留空使用默认 UA"
              />
            </label>
          </div>

          <label className="toggle-card" style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', padding: '10px 12px' }}>
            <span>启用直播源</span>
            <input
              type="checkbox"
              className="switch-input"
              checked={srcEnabled}
              onChange={(e) => setSrcEnabled(e.target.checked)}
            />
          </label>

        </form>
      </Modal>

      <Modal
        open={Boolean(editingChannel)}
        title="编辑电视频道"
        width="min(520px, 100%)"
        dismissOnBackdrop={false}
        onClose={() => setEditingChannel(null)}
        footer={
          editingChannel ? (
            <>
              <button type="button" onClick={() => setEditingChannel(null)}>取消</button>
              <button type="submit" form="livetv-channel-form" className="primary" disabled={chSaving}>
                {chSaving ? '保存中…' : '保存'}
              </button>
            </>
          ) : undefined
        }
      >
        {editingChannel && (
          <form id="livetv-channel-form" onSubmit={saveChannel} className="config-fields" style={{ gap: 14 }}>
            <div className="settings-fields-2col">
              <label>
                频道名称
                <input
                  value={chName}
                  onChange={(e) => setChName(e.target.value)}
                  required
                />
              </label>
              <label>
                台号
                <input
                  value={chNumber}
                  onChange={(e) => setChNumber(e.target.value)}
                  placeholder="如：1"
                />
              </label>
            </div>

            <div className="settings-fields-2col">
              <label>
                频道分组
                <input
                  value={chGroup}
                  onChange={(e) => setChGroup(e.target.value)}
                  placeholder="默认分组"
                />
              </label>
              <label>
                台标地址
                <input
                  value={chLogoUrl}
                  onChange={(e) => setChLogoUrl(e.target.value)}
                  placeholder="https://..."
                />
              </label>
            </div>

            <label>
              播放地址
              <input
                value={chStreamUrl}
                onChange={(e) => setChStreamUrl(e.target.value)}
                required
              />
            </label>

            <label className="toggle-card" style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', padding: '10px 12px' }}>
              <span>启用频道</span>
              <input
                type="checkbox"
                className="switch-input"
                checked={chEnabled}
                onChange={(e) => setChEnabled(e.target.checked)}
              />
            </label>

          </form>
        )}
      </Modal>
    </div>
  )
}
