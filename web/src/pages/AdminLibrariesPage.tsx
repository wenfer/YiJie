import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import {
  api,
  cancelVirtualMountSync,
  createVirtualMount,
  deleteVirtualMount,
  listVirtualMounts,
  syncVirtualMount,
  updateVirtualMount,
  type VirtualMount
} from '../lib/api'
import { useToast } from '../hooks/useToast'
import { useConfirm } from '../hooks/useConfirm'
import { mediaTypeLabel, scrapeStatusLabel, scanStatusLabel } from '../lib/labels'
import Modal from '../components/Modal'
import DirPickerModal from '../components/DirPickerModal'
import LoadingButton from '../components/LoadingButton'
import SegmentedControl from '../components/SegmentedControl'
import Pagination from '../components/Pagination'
import AdminMediaItemModal from '../components/AdminMediaItemModal'
import ScraperConfig from './ScraperConfig'
import { SkeletonCard } from '../components/Skeleton'
import { IconCloud, IconLibrary } from '../components/icons'

interface Props {
  inspectItemId?: string
  onClearInspectItem?: () => void
}

interface BgTask {
  id: string
  key: string
  kind: string
  status: 'running' | 'completed' | 'failed' | 'cancelled'
  message?: string
  error?: string
  started_at: string
  finished_at?: string
}

interface CloudMountEdit {
  sync_mode: 'strm' | 'virtual'
  local_strm_dir: string
  sync_interval_mins: number
}

interface PendingCloudMount extends CloudMountEdit {
  plugin_id: string
  remote_path: string
}

interface StoragePluginInfo {
  id: string
  name: string
  status: string
  configured: boolean
}

function libraryCoverUrl(lib: any): string {
  if (!lib?.id || !lib?.has_cover) return ''
  const tag = lib.cover_tag ? `&tag=${encodeURIComponent(lib.cover_tag)}` : ''
  return `/Items/${lib.id}/Images/Primary?maxWidth=720${tag}`
}

function scanIntervalLabel(mins?: number): string {
  if (!mins) return '手动扫描'
  if (mins >= 60 && mins % 60 === 0) return `每 ${mins / 60} 小时`
  return `每 ${mins} 分钟`
}

function taskStatusTag(status: BgTask['status']) {
  if (status === 'running') return <span className="tag warn">运行中</span>
  if (status === 'completed') return <span className="tag ok">已完成</span>
  if (status === 'cancelled') return <span className="tag warn">已取消</span>
  return <span className="tag err">失败</span>
}

function taskKindLabel(kind: string): string {
  if (kind === 'library_scrape') return '批量刮削'
  if (kind === 'library_scan') return '媒体库扫描'
  if (kind === 'cloud_sync') return '网盘同步'
  if (kind === 'auto_scrape') return '自动刮削'
  return kind
}

function normalizeSyncModeValue(raw?: string): 'strm' | 'virtual' {
  return raw === 'strm' ? 'strm' : 'virtual'
}

function mountSyncIntervalLabel(mins?: number): string {
  if (!mins || mins <= 0) return '仅手动'
  if (mins === 30) return '每 30 分钟'
  if (mins === 60) return '每 1 小时'
  if (mins === 360) return '每 6 小时'
  if (mins === 1440) return '每 24 小时'
  if (mins >= 60 && mins % 60 === 0) return `每 ${mins / 60} 小时`
  return `每 ${mins} 分钟`
}

function formatCooldownTime(iso?: string): string {
  if (!iso) return ''
  const d = new Date(iso)
  if (Number.isNaN(d.getTime()) || d.getTime() <= Date.now()) return ''
  const hh = String(d.getHours()).padStart(2, '0')
  const mm = String(d.getMinutes()).padStart(2, '0')
  return `${hh}:${mm}`
}

function formatDateTime(iso?: string): string {
  if (!iso) return '—'
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return iso
  return d.toLocaleString('zh-CN', { hour12: false })
}

export default function AdminLibrariesPage({
  inspectItemId,
  onClearInspectItem
}: Props) {
  const [tab, setTab] = useState<'libraries' | 'items' | 'scraper'>('libraries')
  const [libs, setLibs] = useState<any[]>([])
  const [libsLoading, setLibsLoading] = useState(true)
  const [tasks, setTasks] = useState<BgTask[]>([])
  const [boundDirs, setBoundDirs] = useState<string[]>([])
  const [virtualMounts, setVirtualMounts] = useState<VirtualMount[]>([])
  const [storagePlugins, setStoragePlugins] = useState<StoragePluginInfo[]>([])
  const [scanningAll, setScanningAll] = useState(false)

  // Item catalog tab state (Console item operations)
  const [items, setItems] = useState<any[]>([])
  const [itemsTotal, setItemsTotal] = useState(0)
  const [itemsLoading, setItemsLoading] = useState(false)
  const [itemLibFilter, setItemLibFilter] = useState('')
  const [itemQuery, setItemQuery] = useState('')
  const [itemQueryApplied, setItemQueryApplied] = useState('')
  const [itemOnlyMissing, setItemOnlyMissing] = useState(false)
  const [itemPage, setItemPage] = useState(1)
  const [editingItemId, setEditingItemId] = useState('')

  // Create / Edit Modal
  const [modalOpen, setModalOpen] = useState(false)
  const [editingLib, setEditingLib] = useState<any>(null)
  const [libName, setLibName] = useState('')
  const [libType, setLibType] = useState('movie')
  const [scanIntervalMins, setScanIntervalMins] = useState(0)
  const [storageSource, setStorageSource] = useState('local')
  const [dirDraft, setDirDraft] = useState('')
  const [cloudSyncMode, setCloudSyncMode] = useState<'strm' | 'virtual'>('strm')
  const [cloudLocalStrmDir, setCloudLocalStrmDir] = useState('')
  const [cloudSyncIntervalMins, setCloudSyncIntervalMins] = useState(0)
  const [libPaths, setLibPaths] = useState<string[]>([])
  const [pendingCloudMounts, setPendingCloudMounts] = useState<PendingCloudMount[]>([])
  const [mountEdits, setMountEdits] = useState<Record<string, CloudMountEdit>>({})
  const [expandedMountIds, setExpandedMountIds] = useState<Record<string, boolean>>({})
  const [removedMountIds, setRemovedMountIds] = useState<string[]>([])
  const [purgeRemovedStrm, setPurgeRemovedStrm] = useState(false)
  const [coverFile, setCoverFile] = useState<File | null>(null)
  const [coverObjectUrl, setCoverObjectUrl] = useState('')
  const [removeCover, setRemoveCover] = useState(false)
  const [generatingCover, setGeneratingCover] = useState(false)
  const [saving, setSaving] = useState(false)
  const [modalErr, setModalErr] = useState('')
  const coverInputRef = useRef<HTMLInputElement | null>(null)
  const [pickerTarget, setPickerTarget] = useState<null | 'main' | 'cloud_strm_dir' | { mountId: string }>(null)

  // Task polling & submission state
  const [scrapeSubmitting, setScrapeSubmitting] = useState<Record<string, boolean>>({})
  const [scrapeTasks, setScrapeTasks] = useState<Record<string, { message: string }>>({})
  const [runningMountIds, setRunningMountIds] = useState<Set<string>>(() => new Set())
  const [mountSubmitting, setMountSubmitting] = useState<Record<string, boolean>>({})
  const prevScrapingIdsRef = useRef<string[]>([])
  const prevRunningMountIdsRef = useRef<string[]>([])
  const scanPollBusyRef = useRef(false)
  const libsSnapshotRef = useRef<any[]>([])

  const toast = useToast()
  const confirm = useConfirm()

  useEffect(() => {
    if (!coverFile) {
      setCoverObjectUrl('')
      return
    }
    const url = URL.createObjectURL(coverFile)
    setCoverObjectUrl(url)
    return () => URL.revokeObjectURL(url)
  }, [coverFile])

  const loadAuxMeta = useCallback(async () => {
    const [dirsRes, mountList, pluginList] = await Promise.all([
      api('/api/v1/system/media-dirs').catch(() => null),
      listVirtualMounts().catch(() => [] as VirtualMount[]),
      api<any[]>('/api/v1/plugins').catch(() => [] as any[])
    ])
    if (Array.isArray(dirsRes?.media_dirs)) setBoundDirs(dirsRes.media_dirs)
    setVirtualMounts(Array.isArray(mountList) ? mountList : [])
    const rawPlugins = Array.isArray(pluginList) ? pluginList : []
    const storageList: StoragePluginInfo[] = rawPlugins
      .filter((p) => Array.isArray(p?.capabilities) && p.capabilities.some((c: unknown) => String(c || '').toLowerCase() === 'storage'))
      .map((p) => ({
        id: String(p.id),
        name: String(p.name || p.id),
        status: String(p.status || ''),
        configured: p.configured !== false
      }))
    setStoragePlugins(storageList)
  }, [])

  const loadItems = useCallback(async () => {
    setItemsLoading(true)
    try {
      const limit = 30
      const offset = (itemPage - 1) * limit
      const qs = new URLSearchParams({
        paged: '1',
        limit: String(limit),
        offset: String(offset)
      })
      if (itemLibFilter) qs.set('library_id', itemLibFilter)
      if (itemQueryApplied) qs.set('q', itemQueryApplied)
      if (itemOnlyMissing) qs.set('missing', '1')
      const res = await api(`/api/v1/items?${qs.toString()}`)
      setItems(Array.isArray(res?.items) ? res.items : [])
      setItemsTotal(Number(res?.total || 0))
    } catch (e: any) {
      toast.err(e?.message || '加载条目失败')
    } finally {
      setItemsLoading(false)
    }
  }, [itemLibFilter, itemOnlyMissing, itemPage, itemQueryApplied, toast])

  useEffect(() => {
    if (tab === 'items') {
      loadItems()
    }
  }, [tab, loadItems])

  useEffect(() => {
    if (!inspectItemId) return
    setTab('items')
    setEditingItemId(inspectItemId)
    onClearInspectItem?.()
  }, [inspectItemId, onClearInspectItem])

  const loadLibraries = useCallback(
    async (silent = false) => {
      if (!silent) setLibsLoading(true)
      try {
        const l = await api('/api/v1/libraries')
        const next = Array.isArray(l) ? l : []
        libsSnapshotRef.current = next
        setLibs(next)
      } catch (e: any) {
        if (!silent) toast.err(e.message)
      } finally {
        if (!silent) setLibsLoading(false)
      }
    },
    [toast]
  )

  const loadTasks = useCallback(async () => {
    const list = await api('/api/v1/system/tasks').catch(() => null)
    if (!Array.isArray(list)) return
    const libTasks = (list as BgTask[])
      .filter((t) =>
        t && (t.kind === 'library_scrape' || t.kind === 'library_scan' || t.kind === 'cloud_sync' || t.kind === 'auto_scrape')
      )
      .sort((a, b) => new Date(b.started_at).getTime() - new Date(a.started_at).getTime())
    setTasks(libTasks)

    const runningScrape: Record<string, { message: string }> = {}
    const nextMountIds = new Set<string>()
    for (const t of libTasks) {
      if (
        t.kind === 'library_scrape' &&
        t.status === 'running' &&
        typeof t.key === 'string' &&
        t.key.startsWith('scrape:')
      ) {
        runningScrape[t.key.slice('scrape:'.length)] = { message: t.message || '刮削中…' }
      }
      if (
        t.kind === 'cloud_sync' &&
        t.status === 'running' &&
        typeof t.key === 'string' &&
        t.key.startsWith('vmount:')
      ) {
        nextMountIds.add(t.key.slice('vmount:'.length))
      }
    }
    const nextIds = Object.keys(runningScrape)
    const finished = prevScrapingIdsRef.current.some((id) => !runningScrape[id])
    prevScrapingIdsRef.current = nextIds
    setScrapeTasks(runningScrape)

    const nextMountArr = Array.from(nextMountIds)
    const mountSyncFinished = prevRunningMountIdsRef.current.some((id) => !nextMountIds.has(id))
    prevRunningMountIdsRef.current = nextMountArr
    setRunningMountIds(nextMountIds)

    if (finished) {
      loadLibraries(true)
      toast.ok('批量刮削完成')
    }
    if (mountSyncFinished) {
      void loadLibraries(true)
      void loadAuxMeta()
    }
  }, [loadAuxMeta, loadLibraries, toast])

  useEffect(() => {
    loadLibraries()
    loadAuxMeta()
    loadTasks()
  }, [loadAuxMeta, loadLibraries, loadTasks])

  const hasRunningScrape = Object.keys(scrapeTasks).length > 0
  const hasRunningMountSync = runningMountIds.size > 0
  const hasRunningTask = tasks.some((t) => t.status === 'running')
  const hasScanningLib = libs.some((l) => l.scan_status === 'scanning')

  useEffect(() => {
    if (!hasRunningScrape && !hasRunningTask && !hasRunningMountSync) return
    const timer = setInterval(() => {
      loadTasks()
    }, 1500)
    return () => clearInterval(timer)
  }, [hasRunningMountSync, hasRunningScrape, hasRunningTask, loadTasks])

  useEffect(() => {
    if (!hasScanningLib) return
    const timer = setInterval(async () => {
      if (scanPollBusyRef.current) return
      scanPollBusyRef.current = true
      try {
        const l = await api('/api/v1/libraries')
        const next = Array.isArray(l) ? l : []
        const prevMap = new Map(libsSnapshotRef.current.map((item) => [item.id, item]))
        let changed = next.length !== libsSnapshotRef.current.length
        let scanFinished = false
        for (const item of next) {
          const prev = prevMap.get(item.id)
          if (!prev) {
            changed = true
            continue
          }
          if (prev.scan_status === 'scanning' && item.scan_status !== 'scanning') scanFinished = true
          if (
            prev.scan_status !== item.scan_status ||
            prev.item_count !== item.item_count ||
            prev.name !== item.name ||
            prev.cover_tag !== item.cover_tag
          ) {
            changed = true
          }
        }
        libsSnapshotRef.current = next
        if (changed) setLibs(next)
        if (scanFinished) {
          loadTasks()
          loadAuxMeta()
        }
      } catch {
        // silent poll failure
      } finally {
        scanPollBusyRef.current = false
      }
    }, 2500)
    return () => clearInterval(timer)
  }, [hasScanningLib, loadAuxMeta, loadTasks])

  const totalItems = useMemo(
    () => libs.reduce((sum, l) => sum + Number(l.item_count || 0), 0),
    [libs]
  )

  const libNameMap = useMemo(() => {
    const m = new Map<string, string>()
    for (const l of libs) {
      if (l?.id) m.set(l.id, l.name || l.id)
    }
    return m
  }, [libs])

  const pluginNameMap = useMemo(() => {
    const map = new Map<string, string>()
    for (const p of storagePlugins) {
      map.set(p.id, p.name || p.id)
    }
    return map
  }, [storagePlugins])

  const configuredStoragePlugins = useMemo(
    () => storagePlugins.filter((p) => p.status === 'running' && p.configured),
    [storagePlugins]
  )

  useEffect(() => {
    if (storageSource !== 'local' && !configuredStoragePlugins.some((p) => p.id === storageSource)) {
      setStorageSource('local')
      setDirDraft('')
    }
  }, [storageSource, configuredStoragePlugins])

  const pluginOptionLabels = useMemo(() => {
    const counts = new Map<string, number>()
    for (const p of configuredStoragePlugins) {
      counts.set(p.name, (counts.get(p.name) || 0) + 1)
    }
    const labels = new Map<string, string>()
    for (const p of configuredStoragePlugins) {
      labels.set(p.id, (counts.get(p.name) || 0) > 1 ? `${p.name} (${p.id})` : p.name)
    }
    return labels
  }, [configuredStoragePlugins])

  const mountsByLibraryId = useMemo(() => {
    const map = new Map<string, VirtualMount[]>()
    for (const m of virtualMounts) {
      const lid = m.library_id || m.target_library_id || ''
      if (!lid) continue
      const arr = map.get(lid) || []
      arr.push(m)
      map.set(lid, arr)
    }
    return map
  }, [virtualMounts])

  const resolveTaskTarget = (t: BgTask): string => {
    if (t.key.startsWith('scrape:')) {
      const id = t.key.slice('scrape:'.length)
      return libNameMap.get(id) || id
    }
    if (t.key.startsWith('autoscrape:')) {
      const id = t.key.slice('autoscrape:'.length)
      return libNameMap.get(id) || id
    }
    if (t.key.startsWith('scan:')) {
      const id = t.key.slice('scan:'.length)
      return libNameMap.get(id) || id
    }
    if (t.key.startsWith('vmount:')) {
      const id = t.key.slice('vmount:'.length)
      const mount = virtualMounts.find((m) => m.id === id)
      if (mount) {
        return mount.name || `${pluginNameMap.get(mount.plugin_id) || mount.plugin_id}:${mount.remote_path}`
      }
      return id
    }
    return t.key
  }

  const addPath = (raw: string) => {
    const clean = raw.trim()
    if (!clean) return
    setLibPaths((prev) => (prev.includes(clean) ? prev : [...prev, clean]))
  }

  const removePath = (target: string) => {
    setLibPaths((prev) => prev.filter((p) => p !== target))
  }

  const resetCoverDraft = () => {
    setCoverFile(null)
    setRemoveCover(false)
    if (coverInputRef.current) coverInputRef.current.value = ''
  }

  const addPendingCloudMount = (pluginIdRaw: string, rawPath: string) => {
    const pluginId = pluginIdRaw.trim()
    const cleanPath = rawPath.trim() || '/'
    if (!pluginId || pluginId === 'local') return
    const existing = editingLib ? (mountsByLibraryId.get(editingLib.id) || []).filter((m) => !removedMountIds.includes(m.id)) : []
    if (
      existing.some((m) => m.plugin_id === pluginId && m.remote_path === cleanPath) ||
      pendingCloudMounts.some((m) => m.plugin_id === pluginId && m.remote_path === cleanPath)
    ) {
      return
    }
    setModalErr('')
    setPendingCloudMounts((prev) => [
      ...prev,
      {
        plugin_id: pluginId,
        remote_path: cleanPath,
        sync_mode: cloudSyncMode,
        local_strm_dir: cloudSyncMode === 'strm' ? cloudLocalStrmDir.trim() : '',
        sync_interval_mins: cloudSyncIntervalMins
      }
    ])
    setCloudLocalStrmDir('')
  }

  const commitDirDraft = () => {
    if (storageSource === 'local') {
      if (!dirDraft.trim()) return
      addPath(dirDraft)
      setDirDraft('')
      return
    }
    addPendingCloudMount(storageSource, dirDraft)
    setDirDraft('')
  }

  const openCreateModal = () => {
    void loadAuxMeta()
    setEditingLib(null)
    setLibName('')
    setLibType('movie')
    setScanIntervalMins(0)
    setStorageSource('local')
    setDirDraft('')
    setCloudSyncMode('strm')
    setCloudLocalStrmDir('')
    setCloudSyncIntervalMins(0)
    setLibPaths([])
    setPendingCloudMounts([])
    setMountEdits({})
    setExpandedMountIds({})
    setRemovedMountIds([])
    setPurgeRemovedStrm(false)
    resetCoverDraft()
    setModalErr('')
    setModalOpen(true)
  }

  const openEditModal = (lib: any) => {
    void loadAuxMeta()
    setEditingLib(lib)
    setLibName(lib.name || '')
    setLibType(lib.type || 'movie')
    setScanIntervalMins(Number(lib.scan_interval_mins || 0))
    setStorageSource('local')
    setDirDraft('')
    setCloudSyncMode('strm')
    setCloudLocalStrmDir('')
    setCloudSyncIntervalMins(0)
    setLibPaths(Array.isArray(lib.paths) ? [...lib.paths] : [])
    setPendingCloudMounts([])
    const initialEdits: Record<string, CloudMountEdit> = {}
    for (const m of mountsByLibraryId.get(lib.id) || []) {
      initialEdits[m.id] = {
        sync_mode: normalizeSyncModeValue(m.sync_mode),
        local_strm_dir: m.local_strm_dir || '',
        sync_interval_mins: Number(m.sync_interval_mins || 0)
      }
    }
    setMountEdits(initialEdits)
    setExpandedMountIds({})
    setRemovedMountIds([])
    setPurgeRemovedStrm(false)
    resetCoverDraft()
    setModalErr('')
    setModalOpen(true)
  }

  const onSelectCoverFile = (e: React.ChangeEvent<HTMLInputElement>) => {
    const f = e.target.files?.[0]
    if (!f) return
    if (f.size > 10 * 1024 * 1024) {
      setModalErr('封面图片不能超过 10 MB')
      e.target.value = ''
      return
    }
    setModalErr('')
    setCoverFile(f)
    setRemoveCover(false)
  }

  const generateAutoCover = async () => {
    if (!editingLib?.id || generatingCover) return
    setGeneratingCover(true)
    setModalErr('')
    try {
      const res = await api<{ cover_tag?: string; cover_auto?: boolean }>(
        `/api/v1/libraries/${editingLib.id}/cover/generate`,
        { method: 'POST' }
      )
      setCoverFile(null)
      setRemoveCover(false)
      if (coverInputRef.current) coverInputRef.current.value = ''
      setEditingLib((prev: any) =>
        prev
          ? {
              ...prev,
              has_cover: true,
              cover_auto: res?.cover_auto ?? true,
              cover_tag: res?.cover_tag || prev.cover_tag
            }
          : prev
      )
      toast.ok('已生成封面')
      await loadLibraries(true)
    } catch (e: any) {
      toast.err(e.message)
    } finally {
      setGeneratingCover(false)
    }
  }

  const saveLib = async (e: React.FormEvent) => {
    e.preventDefault()
    const pendingDraft = dirDraft.trim()
    const paths =
      storageSource === 'local' && pendingDraft && !libPaths.includes(pendingDraft)
        ? [...libPaths, pendingDraft]
        : libPaths
    const keptExistingMounts = editingLib
      ? (mountsByLibraryId.get(editingLib.id) || []).filter((m) => !removedMountIds.includes(m.id))
      : []

    const mountsToCreate = [...pendingCloudMounts]
    if (storageSource !== 'local' && pendingDraft) {
      const pid = storageSource
      const alreadyExists =
        keptExistingMounts.some((m) => m.plugin_id === pid && m.remote_path === pendingDraft) ||
        mountsToCreate.some((m) => m.plugin_id === pid && m.remote_path === pendingDraft)
      if (!alreadyExists) {
        mountsToCreate.push({
          plugin_id: pid,
          remote_path: pendingDraft,
          sync_mode: cloudSyncMode,
          local_strm_dir: cloudSyncMode === 'strm' ? cloudLocalStrmDir.trim() : '',
          sync_interval_mins: cloudSyncIntervalMins
        })
      }
    }

    if (paths.length === 0 && keptExistingMounts.length === 0 && mountsToCreate.length === 0) {
      setModalErr('请至少添加一个目录')
      return
    }
    setSaving(true)
    setModalErr('')
    try {
      let targetId = editingLib?.id || ''
      if (editingLib) {
        await api(`/api/v1/libraries/${editingLib.id}`, {
          method: 'PUT',
          body: JSON.stringify({ name: libName.trim(), paths, scan_interval_mins: scanIntervalMins })
        })
      } else {
        const created = await api('/api/v1/libraries', {
          method: 'POST',
          body: JSON.stringify({
            name: libName.trim(),
            type: libType,
            paths,
            scan_interval_mins: scanIntervalMins
          })
        })
        targetId = created?.id || ''
        if (created?.id) {
          // Switch modal into edit mode immediately so a mount error on retry won't create duplicate libraries.
          setEditingLib(created)
        }
      }

      if (removedMountIds.length > 0) {
        const remainingRemovals = [...removedMountIds]
        for (const rmId of removedMountIds) {
          await deleteVirtualMount(rmId, { purgeStrm: purgeRemovedStrm })
          remainingRemovals.shift()
          setRemovedMountIds([...remainingRemovals])
        }
      }
      for (const m of keptExistingMounts) {
        const edited = mountEdits[m.id]
        if (!edited) continue
        const origMode = normalizeSyncModeValue(m.sync_mode)
        const origDir = (m.local_strm_dir || '').trim()
        const origInterval = Number(m.sync_interval_mins || 0)
        const nextDir = edited.sync_mode === 'strm' ? edited.local_strm_dir.trim() : ''
        if (
          edited.sync_mode !== origMode ||
          nextDir !== origDir ||
          edited.sync_interval_mins !== origInterval
        ) {
          await updateVirtualMount(m.id, {
            sync_mode: edited.sync_mode,
            local_strm_dir: nextDir,
            sync_interval_mins: edited.sync_interval_mins
          })
        }
      }
      if (mountsToCreate.length > 0) {
        const remainingMounts = [...mountsToCreate]
        for (const pm of mountsToCreate) {
          if (!targetId) continue
          await createVirtualMount({
            name: `${libName.trim()} (${pm.plugin_id})`,
            plugin_id: pm.plugin_id,
            remote_path: pm.remote_path,
            library_id: targetId,
            sync_mode: pm.sync_mode,
            local_strm_dir: pm.sync_mode === 'strm' ? pm.local_strm_dir : '',
            sync_interval_mins: pm.sync_interval_mins,
            enabled: true
          })
          remainingMounts.shift()
          setPendingCloudMounts([...remainingMounts])
        }
        setDirDraft('')
        setCloudLocalStrmDir('')
      }

      if (targetId && coverFile) {
        const fd = new FormData()
        fd.append('file', coverFile)
        await api(`/api/v1/libraries/${targetId}/cover`, { method: 'POST', body: fd })
      } else if (editingLib && removeCover && editingLib.has_cover) {
        await api(`/api/v1/libraries/${editingLib.id}/cover`, { method: 'DELETE' })
      }

      toast.ok(
        mountsToCreate.length > 0
          ? (editingLib ? '媒体库已更新并开始同步网盘目录' : '媒体库创建成功并开始同步网盘目录')
          : (editingLib ? '媒体库已更新' : '媒体库创建成功')
      )
      setModalOpen(false)
      resetCoverDraft()
      await Promise.all([loadLibraries(true), loadAuxMeta(), loadTasks()])
    } catch (e: any) {
      setModalErr(e.message)
      await Promise.all([loadLibraries(true), loadAuxMeta()]).catch(() => {})
    } finally {
      setSaving(false)
    }
  }

  const scanLib = async (id: string) => {
    try {
      await api(`/api/v1/libraries/${id}/scan`, { method: 'POST' })
      toast.ok('已开始本地扫描')
      setTimeout(() => {
        loadLibraries(true)
        loadTasks()
      }, 600)
    } catch (e: any) {
      toast.err(e.message)
    }
  }

  const triggerMountSync = async (mountId: string, mode: 'incremental' | 'full') => {
    setMountSubmitting((prev) => ({ ...prev, [mountId]: true }))
    try {
      await syncVirtualMount(mountId, { mode, async: true })
      toast.ok(mode === 'full' ? '已开始全部重扫' : '已开始同步更新')
      await Promise.all([loadTasks(), loadAuxMeta()])
    } catch (e: any) {
      toast.err(e.message)
    } finally {
      setMountSubmitting((prev) => {
        const next = { ...prev }
        delete next[mountId]
        return next
      })
    }
  }

  const cancelMountSync = async (mountId: string) => {
    setMountSubmitting((prev) => ({ ...prev, [mountId]: true }))
    try {
      await cancelVirtualMountSync(mountId)
      toast.ok('已发送取消请求')
      await Promise.all([loadTasks(), loadAuxMeta()])
    } catch (e: any) {
      toast.err(e.message)
    } finally {
      setMountSubmitting((prev) => {
        const next = { ...prev }
        delete next[mountId]
        return next
      })
    }
  }

  const scanAllLibs = async () => {
    if (libs.length === 0 || scanningAll) return
    setScanningAll(true)
    try {
      const results = await Promise.allSettled(
        libs.map((l) => api(`/api/v1/libraries/${l.id}/scan`, { method: 'POST' }))
      )
      const okCount = results.filter((r) => r.status === 'fulfilled').length
      const failCount = results.length - okCount
      if (failCount === 0) {
        toast.ok(`已开始扫描全部 ${okCount} 个媒体库`)
      } else {
        toast.err(`已触发 ${okCount} 个，${failCount} 个扫描请求失败`)
      }
      setTimeout(() => {
        loadLibraries(true)
        loadTasks()
      }, 600)
    } finally {
      setScanningAll(false)
    }
  }

  const isLibScraping = (id: string) => Boolean(scrapeSubmitting[id] || scrapeTasks[id])

  const scrapeLib = async (id: string) => {
    if (isLibScraping(id)) return
    setScrapeSubmitting((prev) => ({ ...prev, [id]: true }))
    try {
      await api(`/api/v1/libraries/${id}/scrape`, { method: 'POST' })
      setScrapeTasks((prev) => ({ ...prev, [id]: { message: '准备刮削…' } }))
      if (!prevScrapingIdsRef.current.includes(id)) {
        prevScrapingIdsRef.current = [...prevScrapingIdsRef.current, id]
      }
      toast.ok('已开始批量刮削')
      loadTasks()
    } catch (e: any) {
      toast.err(e.message)
      loadTasks()
    } finally {
      setScrapeSubmitting((prev) => {
        const next = { ...prev }
        delete next[id]
        return next
      })
    }
  }

  const cleanupMissing = async (l: any) => {
    const ok = await confirm({
      title: `清理「${l.name}」的缺失记录`,
      message: '清理已找不到源文件的条目记录。',
      confirmLabel: '清理缺失'
    })
    if (!ok) return
    try {
      const res = await api(`/api/v1/libraries/${l.id}/cleanup-missing`, { method: 'POST' })
      toast.ok(`已清理 ${res.removed} 条缺失记录`)
      loadLibraries(true)
    } catch (e: any) {
      toast.err(e.message)
    }
  }

  const deleteLib = async (l: any) => {
    const ok = await confirm({
      title: `删除媒体库「${l.name}」`,
      confirmLabel: '删除媒体库',
      destructive: true
    })
    if (!ok) return
    try {
      await api(`/api/v1/libraries/${l.id}`, { method: 'DELETE' })
      if (editingLib?.id === l.id) setModalOpen(false)
      toast.ok(`已删除媒体库「${l.name}」`)
      await Promise.all([loadLibraries(true), loadAuxMeta()])
    } catch (e: any) {
      toast.err(e.message)
    }
  }

  const modalPreviewUrl = coverObjectUrl || (!removeCover ? libraryCoverUrl(editingLib) : '')
  const hasModalCover = Boolean(modalPreviewUrl)

  return (
    <div>
      <div className="page-header has-tabs">
        <div>
          <h1 style={{ margin: 0 }}>媒体库</h1>
          <p className="muted" style={{ margin: '4px 0 0' }}>
            共 {libs.length} 个媒体库 · {totalItems} 条媒体
          </p>
        </div>
        <SegmentedControl
          className="page-header-tabs"
          options={[
            { value: 'libraries', label: `媒体库 (${libs.length})` },
            { value: 'items', label: '媒体列表' },
            { value: 'scraper', label: '刮削设置' }
          ]}
          value={tab}
          onChange={setTab}
          ariaLabel="媒体库功能切换"
        />
        <div className="row" style={{ gap: 8, flexWrap: 'wrap' }}>
          {tab === 'libraries' && (
            <>
              {libs.length > 0 && (
                <LoadingButton
                  type="button"
                  loading={scanningAll}
                  loadingText="扫描中…"
                  onClick={scanAllLibs}
                >
                  全部扫描
                </LoadingButton>
              )}
              <button type="button" className="primary" onClick={openCreateModal}>
                + 新建媒体库
              </button>
            </>
          )}
        </div>
      </div>

      {tab === 'scraper' && <ScraperConfig embedded />}

      {tab === 'items' && (
        <div className="card">
          <div className="card-header" style={{ flexWrap: 'wrap', gap: 10 }}>
            <h2 style={{ margin: 0 }}>媒体列表</h2>
            <form
              className="row"
              style={{ flexWrap: 'wrap', gap: 8 }}
              onSubmit={(e) => {
                e.preventDefault()
                setItemPage(1)
                setItemQueryApplied(itemQuery.trim())
              }}
            >
              <select
                aria-label="筛选媒体库"
                value={itemLibFilter}
                onChange={(e) => {
                  setItemLibFilter(e.target.value)
                  setItemPage(1)
                }}
                style={{ width: 150 }}
              >
                <option value="">全部媒体库</option>
                {libs.map((l) => (
                  <option key={l.id} value={l.id}>{l.name}</option>
                ))}
              </select>
              <input
                value={itemQuery}
                onChange={(e) => setItemQuery(e.target.value)}
                placeholder="搜索片名 / 原标题"
                style={{ width: 200 }}
              />
              <label className="row" style={{ gap: 6, fontSize: 13 }}>
                <input
                  type="checkbox"
                  checked={itemOnlyMissing}
                  onChange={(e) => {
                    setItemOnlyMissing(e.target.checked)
                    setItemPage(1)
                  }}
                  style={{ width: 'auto' }}
                />
                <span>仅看缺失</span>
              </label>
              <button type="submit" className="primary">筛选</button>
            </form>
          </div>

          {itemsLoading && items.length === 0 ? (
            <SkeletonCard />
          ) : items.length === 0 ? (
            <div className="empty-state">暂无匹配条目</div>
          ) : (
            <>
              <div className="table-scroll">
                <table>
                  <thead>
                    <tr>
                      <th className="col-title">标题</th>
                      <th className="col-nowrap">类型 / 年份</th>
                      <th className="col-nowrap">所属媒体库</th>
                      <th className="col-nowrap">刮削状态</th>
                      <th className="col-actions">操作</th>
                    </tr>
                  </thead>
                  <tbody>
                    {items.map((it) => (
                      <tr key={it.id}>
                        <td data-label="标题" className="col-title">
                          <strong>{it.title}</strong>
                          {it.original_title && it.original_title !== it.title && (
                            <div className="muted" style={{ fontSize: 12 }}>{it.original_title}</div>
                          )}
                        </td>
                        <td data-label="类型 / 年份" className="col-nowrap">
                          {mediaTypeLabel(it.type)}{it.year ? ` · ${it.year}` : ''}
                        </td>
                        <td data-label="所属媒体库" className="col-nowrap">
                          {libNameMap.get(it.library_id) || '—'}
                        </td>
                        <td data-label="刮削状态" className="col-nowrap">
                          <span className={`tag ${it.missing ? 'err' : it.scrape_status === 'completed' ? 'ok' : it.scrape_status === 'failed' ? 'err' : 'warn'}`}>
                            {it.missing ? '源文件缺失' : scrapeStatusLabel(it.scrape_status)}
                          </span>
                        </td>
                        <td data-label="操作" className="col-actions">
                          <div className="table-actions">
                            <button type="button" className="tinted" onClick={() => setEditingItemId(it.id)}>
                              管理
                            </button>
                          </div>
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
              <Pagination
                page={itemPage}
                totalPages={Math.max(1, Math.ceil(itemsTotal / 30))}
                totalItems={itemsTotal}
                pageSize={30}
                onPageChange={setItemPage}
              />
            </>
          )}
        </div>
      )}

      {tab === 'libraries' && (libsLoading ? (
        <SkeletonCard />
      ) : libs.length === 0 ? (
        <div className="card" style={{ textAlign: 'center', padding: '40px 20px' }}>
          <h2 style={{ marginBottom: 8 }}>暂无媒体库</h2>
          <p className="muted" style={{ marginBottom: 16 }}>
            添加媒体库并选择目录即可开始扫描
          </p>
          <button type="button" className="primary" onClick={openCreateModal}>
            + 新建媒体库
          </button>
        </div>
      ) : (
        <div className="library-card-grid">
          {libs.map((l) => {
            const coverSrc = libraryCoverUrl(l)
            const scraping = isLibScraping(l.id)
            const libMounts = mountsByLibraryId.get(l.id) || []
            return (
              <article key={l.id} className="library-card">
                <button
                  type="button"
                  className="library-cover"
                  aria-label={`编辑 ${l.name}`}
                  onClick={() => openEditModal(l)}
                >
                  {coverSrc ? (
                    <img src={coverSrc} alt={l.name} loading="lazy" decoding="async" />
                  ) : (
                    <div className="library-cover-placeholder">
                      <IconLibrary size={26} />
                      <span>{mediaTypeLabel(l.type)}</span>
                    </div>
                  )}
                  <span className="library-cover-count">{l.item_count} 条</span>
                </button>

                <div className="library-card-body">
                  <div className="library-card-head">
                    <button
                      type="button"
                      className="library-card-title-btn"
                      onClick={() => openEditModal(l)}
                    >
                      {l.name}
                    </button>
                    {(l.scan_status === 'scanning' || l.scan_status === 'failed') && (
                      <span className={`tag ${l.scan_status === 'scanning' ? 'warn' : 'err'}`}>
                        {scanStatusLabel(l.scan_status)}
                      </span>
                    )}
                  </div>

                  <div className="library-card-meta">
                    <span className="tag">{mediaTypeLabel(l.type)}</span>
                    <span className="muted" style={{ fontSize: 12 }}>{scanIntervalLabel(l.scan_interval_mins)}</span>
                    {scraping && <span className="tag warn">刮削中</span>}
                  </div>

                  {(l.paths || []).length > 0 && (
                    <div className="muted" style={{ fontSize: 12, wordBreak: 'break-all' }}>
                      本地：<code>{(l.paths || []).join(' , ')}</code>
                    </div>
                  )}

                  {libMounts.length > 0 && (
                    <div style={{ display: 'flex', flexDirection: 'column', gap: 6 }}>
                      {libMounts.map((m) => {
                        const mode = normalizeSyncModeValue(m.sync_mode)
                        const syncing = runningMountIds.has(m.id) || Boolean(mountSubmitting[m.id])
                        const cooldownHHMM = formatCooldownTime(m.next_retry_at)
                        const inCooldown = Boolean(cooldownHHMM) || m.last_status === 'rate_limited'
                        const hasCheckpoint = m.last_status === 'paused' || Boolean(m.has_checkpoint)
                        const showError = Boolean(
                          m.last_error &&
                          (m.last_status === 'failed' || m.last_status === 'error' || m.last_status === 'rate_limited' || m.last_status === 'paused')
                        )
                        return (
                          <div key={m.id} className="muted" style={{ fontSize: 12, wordBreak: 'break-all', display: 'flex', flexDirection: 'column', gap: 4 }}>
                            <div style={{ display: 'flex', alignItems: 'center', flexWrap: 'wrap', gap: 6 }}>
                              <span className="tag">{pluginNameMap.get(m.plugin_id) || m.plugin_id}</span>
                              <code>{m.remote_path}</code>
                              <span>· {mode === 'strm' ? '本地 STRM' : '在线直连'}</span>
                              {typeof m.mounted_count === 'number' && <span>· {m.mounted_count} 项</span>}
                              {syncing ? (
                                <span className="tag warn">同步中</span>
                              ) : inCooldown ? (
                                <span className="tag err">
                                  {cooldownHHMM ? `冷却至 ${cooldownHHMM}` : '冷却中'}
                                </span>
                              ) : hasCheckpoint ? (
                                <span className="tag warn">未完成</span>
                              ) : !m.enabled ? (
                                <span className="tag warn">已停用</span>
                              ) : null}
                            </div>
                            {m.enabled && (
                              <div className="row" style={{ gap: 6, flexWrap: 'wrap' }}>
                                {runningMountIds.has(m.id) ? (
                                  <button
                                    type="button"
                                    style={{ minHeight: 28, padding: '2px 10px', fontSize: 12 }}
                                    disabled={Boolean(mountSubmitting[m.id])}
                                    onClick={() => cancelMountSync(m.id)}
                                  >
                                    取消
                                  </button>
                                ) : (
                                  <>
                                    <button
                                      type="button"
                                      style={{ minHeight: 28, padding: '2px 10px', fontSize: 12 }}
                                      disabled={syncing || inCooldown}
                                      onClick={() => triggerMountSync(m.id, 'incremental')}
                                    >
                                      {hasCheckpoint ? '继续同步' : '同步更新'}
                                    </button>
                                    <button
                                      type="button"
                                      style={{ minHeight: 28, padding: '2px 10px', fontSize: 12 }}
                                      disabled={syncing || inCooldown}
                                      onClick={() => triggerMountSync(m.id, 'full')}
                                    >
                                      全部重扫
                                    </button>
                                  </>
                                )}
                              </div>
                            )}
                            {showError && (
                              <div style={{ color: 'var(--danger-text)' }}>
                                {m.last_error}
                              </div>
                            )}
                          </div>
                        )
                      })}
                    </div>
                  )}

                  {scraping && (
                    <div className="muted" style={{ fontSize: 12 }}>
                      {scrapeTasks[l.id]?.message || '正在刮削…'}
                    </div>
                  )}

                  <div className="library-card-actions">
                    <button
                      type="button"
                      disabled={l.scan_status === 'scanning'}
                      onClick={() => scanLib(l.id)}
                    >
                      {l.scan_status === 'scanning' ? '扫描中…' : '扫描本地'}
                    </button>
                    <button type="button" disabled={scraping} onClick={() => scrapeLib(l.id)}>
                      {scraping ? '刮削中…' : '刮削'}
                    </button>
                    <button type="button" onClick={() => openEditModal(l)}>
                      编辑
                    </button>
                  </div>
                </div>
              </article>
            )
          })}
        </div>
      ))}

      {/* 扫描与批量刮削任务历史 */}
      {tab === 'libraries' && (
      <section className="card" style={{ marginTop: 18 }}>
        <div className="row" style={{ justifyContent: 'space-between', flexWrap: 'wrap', gap: 8, marginBottom: 10 }}>
          <h2 style={{ margin: 0 }}>扫描与刮削任务</h2>
          <span className="muted" style={{ fontSize: 13 }}>
            {hasRunningTask ? `运行中 ${tasks.filter((t) => t.status === 'running').length} 项 · ` : ''}
            近期记录 {tasks.length} 项
          </span>
        </div>

        {tasks.length === 0 ? (
          <p className="muted" style={{ margin: 0, fontSize: 13 }}>
            暂无任务记录
          </p>
        ) : (
          <div className="table-scroll">
            <table>
              <thead>
                <tr>
                  <th>媒体库</th>
                  <th>任务类型</th>
                  <th>状态</th>
                  <th className="col-text">进度 / 结果</th>
                  <th className="col-nowrap">开始时间</th>
                </tr>
              </thead>
              <tbody>
                {tasks.map((t) => (
                  <tr key={t.id}>
                    <td data-label="媒体库"><strong>{resolveTaskTarget(t)}</strong></td>
                    <td data-label="任务类型">{taskKindLabel(t.kind)}</td>
                    <td data-label="状态">{taskStatusTag(t.status)}</td>
                    <td data-label="进度 / 结果" className="col-text" style={{ wordBreak: 'break-word' }}>
                      {t.error ? (
                        <span style={{ color: 'var(--danger-text)' }}>{t.error}</span>
                      ) : (
                        t.message || '—'
                      )}
                    </td>
                    <td data-label="开始时间" className="muted col-nowrap">
                      {formatDateTime(t.started_at)}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </section>
      )}

      {editingItemId && (
        <AdminMediaItemModal
          itemId={editingItemId}
          onClose={() => setEditingItemId('')}
          onUpdated={() => {
            loadLibraries(true)
            if (tab === 'items') loadItems()
          }}
          onDeleted={() => {
            loadLibraries(true)
            if (tab === 'items') loadItems()
          }}
        />
      )}

      {/* 新建 / 编辑媒体库弹窗 */}
      <Modal
        open={modalOpen}
        title={editingLib ? '编辑媒体库' : '新建媒体库'}
        width="min(600px, 100%)"
        dismissOnBackdrop={
          libName.trim() === '' &&
          libPaths.length === 0 &&
          pendingCloudMounts.length === 0 &&
          dirDraft.trim() === '' &&
          !coverFile &&
          !removeCover &&
          !editingLib
        }
        onClose={() => setModalOpen(false)}
        footer={
          <>
            {editingLib && (
              <>
                <button type="button" onClick={() => cleanupMissing(editingLib)}>
                  清理缺失
                </button>
                <button type="button" className="danger" onClick={() => deleteLib(editingLib)}>
                  删除
                </button>
                <div style={{ flex: 1 }} />
              </>
            )}
            <button type="button" onClick={() => setModalOpen(false)}>取消</button>
            <button type="submit" form="admin-lib-form" className="primary" disabled={saving}>
              {saving ? '保存中…' : editingLib ? '保存修改' : '创建媒体库'}
            </button>
          </>
        }
      >
        {modalErr && <div className="alert err" style={{ marginBottom: 0 }}>{modalErr}</div>}

        <form id="admin-lib-form" onSubmit={saveLib} className="config-fields" style={{ gap: 16 }}>
          <div className="settings-fields-2col">
            <label>
              媒体库名称
              <input
                value={libName}
                onChange={(e) => setLibName(e.target.value)}
                placeholder="如：电影 / 剧集"
                required
              />
            </label>
            <div>
              <span style={{ display: 'block', fontSize: 13, color: 'var(--text-secondary)', fontWeight: 600 }}>
                媒体类型
              </span>
              <div className="segmented-full" role="radiogroup" aria-label="媒体类型">
                {[
                  { value: 'movie', label: '电影' },
                  { value: 'series', label: '剧集' },
                  { value: 'other', label: '其他' }
                ].map((opt) => (
                  <button
                    key={opt.value}
                    type="button"
                    role="radio"
                    disabled={Boolean(editingLib)}
                    aria-checked={libType === opt.value}
                    className={libType === opt.value ? 'active' : ''}
                    onClick={() => setLibType(opt.value)}
                  >
                    {opt.label}
                  </button>
                ))}
              </div>
            </div>
          </div>

          <div>
            <span style={{ display: 'block', fontSize: 13, color: 'var(--text-secondary)', fontWeight: 600, marginBottom: 4 }}>
              媒体库封面
            </span>
            <div className="library-cover-editor">
              <div className="library-cover-preview">
                {hasModalCover ? (
                  <img src={modalPreviewUrl} alt="媒体库封面预览" />
                ) : (
                  <span>未设置封面</span>
                )}
              </div>
              <div style={{ display: 'flex', flexDirection: 'column', gap: 8, flex: '1 1 200px' }}>
                <div className="row" style={{ flexWrap: 'wrap' }}>
                  <input
                    ref={coverInputRef}
                    type="file"
                    accept="image/jpeg,image/png,image/webp,image/gif"
                    onChange={onSelectCoverFile}
                    style={{ display: 'none' }}
                  />
                  <button type="button" onClick={() => coverInputRef.current?.click()}>
                    {hasModalCover ? '更换封面' : '选择封面图片'}
                  </button>
                  {editingLib && (
                    <LoadingButton
                      type="button"
                      className="tinted"
                      loading={generatingCover}
                      loadingText="生成中…"
                      onClick={generateAutoCover}
                    >
                      {hasModalCover ? '重新生成封面' : '自动生成封面'}
                    </LoadingButton>
                  )}
                  {hasModalCover && (
                    <button
                      type="button"
                      className="danger"
                      onClick={() => {
                        setCoverFile(null)
                        setRemoveCover(true)
                        if (coverInputRef.current) coverInputRef.current.value = ''
                      }}
                    >
                      移除封面
                    </button>
                  )}
                </div>
                <span className="field-hint">JPG / PNG / WebP / GIF，最大 10 MB</span>
              </div>
            </div>
          </div>

          <label>
            定时扫描
            <select value={scanIntervalMins} onChange={(e) => setScanIntervalMins(parseInt(e.target.value, 10) || 0)}>
              <option value={0}>仅手动</option>
              <option value={30}>每 30 分钟</option>
              <option value={60}>每 1 小时</option>
              <option value={360}>每 6 小时</option>
              <option value={1440}>每天</option>
            </select>
          </label>

          <label>
            存储源
            <select
              aria-label="存储源"
              value={storageSource}
              onChange={(e) => {
                setStorageSource(e.target.value)
                setDirDraft('')
              }}
            >
              <option value="local">本地</option>
              {configuredStoragePlugins.map((p) => (
                <option key={p.id} value={p.id}>
                  {pluginOptionLabels.get(p.id) || p.name}
                </option>
              ))}
            </select>
          </label>

          <div>
            <label>
              目录
              <div className="input-action-row">
                <input
                  value={dirDraft}
                  onChange={(e) => setDirDraft(e.target.value)}
                  onKeyDown={(e) => {
                    if (e.key === 'Enter') {
                      e.preventDefault()
                      if (e.nativeEvent.isComposing || e.keyCode === 229) return
                      commitDirDraft()
                    }
                  }}
                  placeholder={storageSource === 'local' ? '/media/movies' : '/'}
                />
                <button type="button" onClick={() => setPickerTarget('main')}>
                  浏览目录
                </button>
                <button type="button" onClick={commitDirDraft}>
                  添加
                </button>
              </div>
            </label>
          </div>

          {storageSource !== 'local' && (
            <div className="config-fields" style={{ gap: 12 }}>
              <div className="settings-fields-2col">
                <div>
                  <span style={{ display: 'block', fontSize: 13, color: 'var(--text-secondary)', fontWeight: 600 }}>
                    同步模式
                  </span>
                  <div className="segmented-full" role="radiogroup" aria-label="同步模式">
                    {[
                      { value: 'strm' as const, label: '本地 STRM' },
                      { value: 'virtual' as const, label: '在线直连' }
                    ].map((opt) => (
                      <button
                        key={opt.value}
                        type="button"
                        role="radio"
                        aria-checked={cloudSyncMode === opt.value}
                        className={cloudSyncMode === opt.value ? 'active' : ''}
                        onClick={() => setCloudSyncMode(opt.value)}
                      >
                        {opt.label}
                      </button>
                    ))}
                  </div>
                </div>
                <label>
                  自动同步
                  <select
                    value={cloudSyncIntervalMins}
                    onChange={(e) => setCloudSyncIntervalMins(parseInt(e.target.value, 10) || 0)}
                  >
                    <option value={0}>仅手动</option>
                    <option value={30}>每 30 分钟</option>
                    <option value={60}>每 1 小时</option>
                    <option value={360}>每 6 小时</option>
                    <option value={1440}>每 24 小时</option>
                  </select>
                </label>
              </div>

              {cloudSyncMode === 'strm' && (
                <label>
                  本地 STRM 目录
                  <div className="input-action-row">
                    <input
                      value={cloudLocalStrmDir}
                      onChange={(e) => setCloudLocalStrmDir(e.target.value)}
                      placeholder="留空则由系统自动管理"
                    />
                    <button type="button" onClick={() => setPickerTarget('cloud_strm_dir')}>
                      浏览目录
                    </button>
                  </div>
                </label>
              )}
            </div>
          )}

          {storageSource === 'local' && boundDirs.length > 0 && (
            <div className="row" style={{ gap: 6, flexWrap: 'wrap' }}>
              <span className="muted" style={{ fontSize: 12 }}>常用目录：</span>
              {boundDirs.map((dir) => {
                const added = libPaths.includes(dir)
                return (
                  <button
                    key={dir}
                    type="button"
                    onClick={() => (added ? removePath(dir) : addPath(dir))}
                    style={{
                      minHeight: 30,
                      padding: '4px 10px',
                      fontSize: 12,
                      borderColor: added ? 'var(--primary)' : undefined,
                      color: added ? 'var(--primary-text)' : undefined,
                      background: added ? 'var(--primary-soft)' : undefined
                    }}
                  >
                    {added ? `✓ ${dir}` : `+ ${dir}`}
                  </button>
                )
              })}
            </div>
          )}

          <div>
            {(() => {
              const existingMounts = editingLib
                ? (mountsByLibraryId.get(editingLib.id) || []).filter((m) => !removedMountIds.includes(m.id))
                : []
              const totalCount = libPaths.length + existingMounts.length + pendingCloudMounts.length
              return (
                <>
                  <div className="row" style={{ justifyContent: 'space-between', marginBottom: 6 }}>
                    <span style={{ fontSize: 13, fontWeight: 600, color: 'var(--text-secondary)' }}>
                      已选目录
                    </span>
                    <span className="muted" style={{ fontSize: 12 }}>
                      {totalCount} 个
                    </span>
                  </div>
                  {totalCount === 0 ? (
                    <div className="path-list-empty">未添加</div>
                  ) : (
                    <ul className="path-list">
                      {libPaths.map((p) => (
                        <li key={`local:${p}`} className="path-list-item">
                          <div className="path-list-main">
                            <IconLibrary size={14} />
                            <span className="tag">本地</span>
                            <code>{p}</code>
                          </div>
                          <button type="button" className="path-remove-btn" onClick={() => removePath(p)}>
                            移除
                          </button>
                        </li>
                      ))}
                      {existingMounts.map((m) => {
                        const edit = mountEdits[m.id] || {
                          sync_mode: normalizeSyncModeValue(m.sync_mode),
                          local_strm_dir: m.local_strm_dir || '',
                          sync_interval_mins: Number(m.sync_interval_mins || 0)
                        }
                        const expanded = Boolean(expandedMountIds[m.id])
                        const updateEdit = (patch: Partial<CloudMountEdit>) =>
                          setMountEdits((prev) => ({
                            ...prev,
                            [m.id]: { ...edit, ...patch }
                          }))
                        return (
                          <li key={`mount:${m.id}`} className="path-list-item" style={{ flexDirection: 'column', alignItems: 'stretch', gap: 8 }}>
                            <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 8 }}>
                              <div className="path-list-main" style={{ flexWrap: 'wrap' }}>
                                <IconCloud size={14} />
                                <span className="tag">{pluginNameMap.get(m.plugin_id) || m.plugin_id}</span>
                                <code>{m.remote_path}</code>
                                <span className="muted" style={{ fontSize: 12 }}>
                                  · {edit.sync_mode === 'strm' ? '本地 STRM' : '在线直连'} · {mountSyncIntervalLabel(edit.sync_interval_mins)}
                                </span>
                              </div>
                              <div className="row" style={{ gap: 6, flexShrink: 0 }}>
                                <button
                                  type="button"
                                  className="btn-inline"
                                  aria-expanded={expanded}
                                  onClick={() => setExpandedMountIds((prev) => ({ ...prev, [m.id]: !prev[m.id] }))}
                                >
                                  {expanded ? '收起' : '设置'}
                                </button>
                                <button
                                  type="button"
                                  className="path-remove-btn"
                                  onClick={() => setRemovedMountIds((prev) => [...prev, m.id])}
                                >
                                  移除
                                </button>
                              </div>
                            </div>
                            {expanded && (
                              <>
                                <div className="settings-fields-2col" style={{ gap: 8 }}>
                                  <div className="segmented-full" role="radiogroup" aria-label={`${m.remote_path} 同步模式`}>
                                    {[
                                      { value: 'strm' as const, label: '本地 STRM' },
                                      { value: 'virtual' as const, label: '在线直连' }
                                    ].map((opt) => (
                                      <button
                                        key={opt.value}
                                        type="button"
                                        role="radio"
                                        aria-checked={edit.sync_mode === opt.value}
                                        className={edit.sync_mode === opt.value ? 'active' : ''}
                                        onClick={() => updateEdit({ sync_mode: opt.value })}
                                      >
                                        {opt.label}
                                      </button>
                                    ))}
                                  </div>
                                  <select
                                    aria-label={`${m.remote_path} 自动同步`}
                                    value={edit.sync_interval_mins}
                                    onChange={(e) => updateEdit({ sync_interval_mins: parseInt(e.target.value, 10) || 0 })}
                                  >
                                    <option value={0}>仅手动</option>
                                    <option value={30}>每 30 分钟</option>
                                    <option value={60}>每 1 小时</option>
                                    <option value={360}>每 6 小时</option>
                                    <option value={1440}>每 24 小时</option>
                                  </select>
                                </div>
                                {edit.sync_mode === 'strm' && (
                                  <div className="input-action-row">
                                    <input
                                      aria-label={`${m.remote_path} 本地 STRM 目录`}
                                      value={edit.local_strm_dir}
                                      onChange={(e) => updateEdit({ local_strm_dir: e.target.value })}
                                      placeholder="留空则由系统自动管理"
                                    />
                                    <button type="button" onClick={() => setPickerTarget({ mountId: m.id })}>
                                      浏览目录
                                    </button>
                                  </div>
                                )}
                              </>
                            )}
                          </li>
                        )
                      })}
                      {pendingCloudMounts.map((pm, idx) => (
                        <li key={`pending:${pm.plugin_id}:${pm.remote_path}:${idx}`} className="path-list-item">
                          <div className="path-list-main" style={{ flexWrap: 'wrap' }}>
                            <IconCloud size={14} />
                            <span className="tag">{pluginNameMap.get(pm.plugin_id) || pm.plugin_id}</span>
                            <code>{pm.remote_path}</code>
                            <span className="muted" style={{ fontSize: 12 }}>
                              · {pm.sync_mode === 'strm' ? '本地 STRM' : '在线直连'} · {mountSyncIntervalLabel(pm.sync_interval_mins)}
                            </span>
                            {pm.sync_mode === 'strm' && pm.local_strm_dir && (
                              <code className="muted" style={{ fontSize: 12 }}>{pm.local_strm_dir}</code>
                            )}
                          </div>
                          <button
                            type="button"
                            className="path-remove-btn"
                            onClick={() => setPendingCloudMounts((prev) => prev.filter((_, i) => i !== idx))}
                          >
                            移除
                          </button>
                        </li>
                      ))}
                    </ul>
                  )}
                  {editingLib && removedMountIds.some((rmId) => {
                    const found = (mountsByLibraryId.get(editingLib.id) || []).find((m) => m.id === rmId)
                    return found && normalizeSyncModeValue(found.sync_mode) === 'strm'
                  }) && (
                    <label className="row" style={{ gap: 6, fontSize: 13, marginTop: 8 }}>
                      <input
                        type="checkbox"
                        checked={purgeRemovedStrm}
                        onChange={(e) => setPurgeRemovedStrm(e.target.checked)}
                        style={{ width: 'auto' }}
                      />
                      <span>同时删除本地 STRM 文件</span>
                    </label>
                  )}
                </>
              )
            })()}
          </div>

        </form>
      </Modal>

      <DirPickerModal
        open={pickerTarget !== null}
        mode={pickerTarget === 'main' && storageSource !== 'local' ? 'plugin' : 'system'}
        pluginId={pickerTarget === 'main' && storageSource !== 'local' ? storageSource : ''}
        title={
          pickerTarget === 'cloud_strm_dir' || (typeof pickerTarget === 'object' && pickerTarget !== null)
            ? '选择本地 STRM 目录'
            : storageSource === 'local'
              ? '选择本地目录'
              : `选择${pluginNameMap.get(storageSource) || storageSource}目录`
        }
        subtitle={
          pickerTarget === 'main' && storageSource !== 'local'
            ? `存储源：${pluginNameMap.get(storageSource) || storageSource}`
            : undefined
        }
        initialPath={
          pickerTarget === 'cloud_strm_dir'
            ? (cloudLocalStrmDir.trim() || boundDirs[0] || '')
            : typeof pickerTarget === 'object' && pickerTarget !== null
              ? (mountEdits[pickerTarget.mountId]?.local_strm_dir.trim() || boundDirs[0] || '')
              : storageSource === 'local'
                ? (dirDraft.trim() || libPaths[libPaths.length - 1] || boundDirs[0] || '')
                : (dirDraft.trim() || '/')
        }
        onSelect={(dir) => {
          if (pickerTarget === 'cloud_strm_dir') {
            setCloudLocalStrmDir(dir)
          } else if (typeof pickerTarget === 'object' && pickerTarget !== null) {
            const mid = pickerTarget.mountId
            const targetMount = virtualMounts.find((m) => m.id === mid)
            setMountEdits((prev) => ({
              ...prev,
              [mid]: {
                sync_mode: prev[mid]?.sync_mode || normalizeSyncModeValue(targetMount?.sync_mode),
                local_strm_dir: dir,
                sync_interval_mins: prev[mid]?.sync_interval_mins ?? Number(targetMount?.sync_interval_mins || 0)
              }
            }))
          } else if (storageSource === 'local') {
            addPath(dir)
          } else {
            addPendingCloudMount(storageSource, dir)
            setDirDraft('')
          }
        }}
        onClose={() => setPickerTarget(null)}
      />
    </div>
  )
}
