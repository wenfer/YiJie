import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { api, isAbortError, listCollections, type SmartCollection } from '../lib/api'
import { useToast } from '../hooks/useToast'
import { useConfirm } from '../hooks/useConfirm'
import { mediaTypeLabel, scanStatusLabel, scrapeStatusLabel } from '../lib/labels'
import { hasUserPerm, type AdminUserInfo, type NavKey } from '../layout/nav'
import { Skeleton } from '../components/Skeleton'
import DirPickerModal from '../components/DirPickerModal'
import Modal from '../components/Modal'
import SegmentedControl from '../components/SegmentedControl'
import Pagination from '../components/Pagination'
import LoadingButton from '../components/LoadingButton'
import { IconLibrary, IconPlayTriangle } from '../components/icons'

export interface LibrariesBrowseState {
  viewMode: 'libraries' | 'items'
  libFilter: string
  page: number
  pageSize: number
  search: string
  searchApplied: string
  onlyMissing: boolean
  itemsDisplayMode: 'poster' | 'table'
}

interface Props {
  currentUser?: AdminUserInfo | null
  onSelectItem: (id: string) => void
  onPlayItem?: (id: string) => void
  onNavigate?: (key: NavKey) => void
  initialBrowseState?: Partial<LibrariesBrowseState>
  onBrowseStateChange?: (state: LibrariesBrowseState) => void
  resetNonce?: number
}

type ViewMode = 'libraries' | 'items'
type ItemsDisplayMode = 'poster' | 'table'

const PAGE_SIZE_OPTIONS = [24, 48, 96]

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

export default function Libraries({ currentUser, onSelectItem, onPlayItem, onNavigate, initialBrowseState, onBrowseStateChange, resetNonce }: Props) {
  const canManageLibraries = hasUserPerm(currentUser, 'admin.libraries')
  const canManageOrganize = hasUserPerm(currentUser, 'admin.organize')
  const canReadSettings = hasUserPerm(currentUser, 'admin.settings')
  const [viewMode, setViewMode] = useState<ViewMode>(initialBrowseState?.viewMode || 'libraries')
  const [libs, setLibs] = useState<any[]>([])
  const [libsLoading, setLibsLoading] = useState(true)
  const [collections, setCollections] = useState<SmartCollection[]>([])
  const [activeCollectionId, setActiveCollectionId] = useState('')
  const [needsConfirmCount, setNeedsConfirmCount] = useState(0)
  const [boundDirs, setBoundDirs] = useState<string[]>([])

  const [items, setItems] = useState<any[]>([])
  const [itemsDisplayMode, setItemsDisplayMode] = useState<ItemsDisplayMode>(initialBrowseState?.itemsDisplayMode || 'poster')
  const [itemsLoading, setItemsLoading] = useState(false)
  const [totalItems, setTotalItems] = useState(0)
  const [page, setPage] = useState(initialBrowseState?.page || 1)
  const [pageSize, setPageSize] = useState(initialBrowseState?.pageSize || 24)

  const [search, setSearch] = useState(initialBrowseState?.search || '')
  const [searchApplied, setSearchApplied] = useState(initialBrowseState?.searchApplied || '')
  const [onlyMissing, setOnlyMissing] = useState(Boolean(initialBrowseState?.onlyMissing))
  const [libFilter, setLibFilter] = useState(initialBrowseState?.libFilter || '')

  const [modalOpen, setModalOpen] = useState(false)
  const [editingLib, setEditingLib] = useState<any>(null)
  const [libName, setLibName] = useState('')
  const [libType, setLibType] = useState('movie')
  const [scanIntervalMins, setScanIntervalMins] = useState(0)
  const [libPaths, setLibPaths] = useState<string[]>([])
  const [pathDraft, setPathDraft] = useState('')
  const [coverFile, setCoverFile] = useState<File | null>(null)
  const [coverObjectUrl, setCoverObjectUrl] = useState('')
  const [removeCover, setRemoveCover] = useState(false)
  const [generatingCover, setGeneratingCover] = useState(false)
  const [saving, setSaving] = useState(false)
  const [modalErr, setModalErr] = useState('')
  const coverInputRef = useRef<HTMLInputElement | null>(null)

  const [pickerOpen, setPickerOpen] = useState(false)
  const [scrapeSubmitting, setScrapeSubmitting] = useState<Record<string, boolean>>({})
  const [scrapeTasks, setScrapeTasks] = useState<Record<string, { message: string }>>({})
  const prevScrapingIdsRef = useRef<string[]>([])
  const scanPollBusyRef = useRef(false)
  const itemsAbortRef = useRef<AbortController | null>(null)
  const libsSnapshotRef = useRef<any[]>([])
  const browseParamsRef = useRef({ viewMode, page, pageSize, libFilter, onlyMissing, searchApplied })
  browseParamsRef.current = { viewMode, page, pageSize, libFilter, onlyMissing, searchApplied }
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

  const loadAuxMeta = async () => {
    const [nc, sys, cols] = await Promise.all([
      canManageOrganize ? api('/api/v1/organize/tasks?status=needs_confirm').catch(() => null) : Promise.resolve(null),
      canReadSettings ? api('/api/v1/system/settings').catch(() => null) : Promise.resolve(null),
      listCollections().catch(() => [] as SmartCollection[])
    ])
    if (Array.isArray(nc)) setNeedsConfirmCount(nc.length)
    if (Array.isArray(sys?.media_dirs)) setBoundDirs(sys.media_dirs)
    setCollections(cols)
  }

  const loadLibraries = async (silent = false) => {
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
  }

  const loadItems = async (
    nextPage = page,
    nextSize = pageSize,
    nextLib = libFilter,
    nextMissing = onlyMissing,
    nextSearch = searchApplied,
    silent = false
  ) => {
    itemsAbortRef.current?.abort()
    const controller = new AbortController()
    itemsAbortRef.current = controller
    if (!silent) setItemsLoading(true)
    try {
      const safePage = Math.max(1, nextPage)
      const off = (safePage - 1) * nextSize
      const itRes = await api(
        `/api/v1/items?paged=1&limit=${nextSize}&offset=${off}&library_id=${encodeURIComponent(nextLib)}&missing=${nextMissing ? '1' : ''}&q=${encodeURIComponent(nextSearch)}`,
        { signal: controller.signal }
      )
      if (controller.signal.aborted) return
      if (Array.isArray(itRes)) {
        setItems(itRes)
        setTotalItems(itRes.length)
      } else {
        setItems(itRes?.items || [])
        setTotalItems(itRes?.total ?? 0)
      }
    } catch (e: any) {
      if (isAbortError(e)) return
      if (!silent) toast.err(e.message)
    } finally {
      if (!silent && itemsAbortRef.current === controller) setItemsLoading(false)
    }
  }

  useEffect(() => {
    return () => itemsAbortRef.current?.abort()
  }, [])

  useEffect(() => {
    if (!resetNonce) return
    setViewMode('libraries')
  }, [resetNonce])

  useEffect(() => {
    onBrowseStateChange?.({
      viewMode,
      libFilter,
      page,
      pageSize,
      search,
      searchApplied,
      onlyMissing,
      itemsDisplayMode
    })
  }, [viewMode, libFilter, page, pageSize, search, searchApplied, onlyMissing, itemsDisplayMode, onBrowseStateChange])

  const refreshScrapeTasks = useCallback(async () => {
    const list = await api('/api/v1/system/tasks').catch(() => null)
    if (!Array.isArray(list)) return
    const next: Record<string, { message: string }> = {}
    for (const t of list) {
      if (
        t &&
        t.kind === 'library_scrape' &&
        t.status === 'running' &&
        typeof t.key === 'string' &&
        t.key.startsWith('scrape:')
      ) {
        const libId = t.key.slice('scrape:'.length)
        next[libId] = { message: t.message || '正在批量刮削...' }
      }
    }
    const nextIds = Object.keys(next)
    const finished = prevScrapingIdsRef.current.some((id) => !next[id])
    prevScrapingIdsRef.current = nextIds
    setScrapeTasks(next)
    if (finished) {
      const cur = browseParamsRef.current
      loadLibraries(true)
      if (cur.viewMode === 'items') {
        loadItems(cur.page, cur.pageSize, cur.libFilter, cur.onlyMissing, cur.searchApplied, true)
      }
      toast.ok('全库批量刮削已完成')
    }
  }, [])

  useEffect(() => {
    loadLibraries()
    loadAuxMeta()
    refreshScrapeTasks()
  }, [refreshScrapeTasks])

  const hasRunningScrape = Object.keys(scrapeTasks).length > 0
  const hasScanningLib = libs.some((l) => l.scan_status === 'scanning')

  useEffect(() => {
    if (!hasRunningScrape) return
    const timer = setInterval(() => {
      refreshScrapeTasks()
    }, 1500)
    return () => clearInterval(timer)
  }, [hasRunningScrape, refreshScrapeTasks])

  useEffect(() => {
    if (viewMode !== 'items') return
    loadItems(page, pageSize, libFilter, onlyMissing, searchApplied)
  }, [viewMode])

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
        let countsChanged = next.length !== libsSnapshotRef.current.length
        let scanFinished = false
        for (const item of next) {
          const prev = prevMap.get(item.id)
          if (!prev) {
            changed = true
            countsChanged = true
            continue
          }
          if (prev.scan_status === 'scanning' && item.scan_status !== 'scanning') {
            scanFinished = true
          }
          if (prev.item_count !== item.item_count) {
            countsChanged = true
          }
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

        const cur = browseParamsRef.current
        if (cur.viewMode === 'items' && (countsChanged || scanFinished)) {
          loadItems(cur.page, cur.pageSize, cur.libFilter, cur.onlyMissing, cur.searchApplied, true)
        }
        if (scanFinished) {
          api('/api/v1/organize/tasks?status=needs_confirm')
            .then((nc) => {
              if (Array.isArray(nc)) setNeedsConfirmCount(nc.length)
            })
            .catch(() => {})
        }
      } catch {
        // silent background poll
      } finally {
        scanPollBusyRef.current = false
      }
    }, 2500)
    return () => clearInterval(timer)
  }, [hasScanningLib])

  const openLibraryItems = (libraryId = '') => {
    setLibFilter(libraryId)
    setPage(1)
    if (viewMode === 'items') {
      loadItems(1, pageSize, libraryId, onlyMissing, searchApplied)
    } else {
      setViewMode('items')
    }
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

  const openCreateModal = () => {
    setEditingLib(null)
    setLibName('')
    setLibType('movie')
    setScanIntervalMins(0)
    setLibPaths([])
    setPathDraft('')
    resetCoverDraft()
    setModalErr('')
    setModalOpen(true)
  }

  const openEditModal = (lib: any) => {
    setEditingLib(lib)
    setLibName(lib.name || '')
    setLibType(lib.type || 'movie')
    setScanIntervalMins(Number(lib.scan_interval_mins || 0))
    setLibPaths(Array.isArray(lib.paths) ? [...lib.paths] : [])
    setPathDraft('')
    resetCoverDraft()
    setModalErr('')
    setModalOpen(true)
  }

  const onSelectCoverFile = (e: React.ChangeEvent<HTMLInputElement>) => {
    const f = e.target.files?.[0]
    if (!f) return
    if (f.size > 10 * 1024 * 1024) {
      setModalErr('封面图片大小不能超过 10MB')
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
              cover_tag: res?.cover_tag || prev.cover_tag,
            }
          : prev
      )
      toast.ok('已根据库内海报自动生成封面')
      await loadLibraries(true)
    } catch (e: any) {
      toast.err(e.message)
    } finally {
      setGeneratingCover(false)
    }
  }

  const saveLib = async (e: React.FormEvent) => {
    e.preventDefault()
    const pendingDraft = pathDraft.trim()
    const paths = pendingDraft && !libPaths.includes(pendingDraft)
      ? [...libPaths, pendingDraft]
      : libPaths
    if (paths.length === 0) {
      setModalErr('请至少添加一个媒体库目录路径')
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
          body: JSON.stringify({ name: libName.trim(), type: libType, paths, scan_interval_mins: scanIntervalMins })
        })
        targetId = created?.id || ''
      }

      if (targetId && coverFile) {
        const fd = new FormData()
        fd.append('file', coverFile)
        await api(`/api/v1/libraries/${targetId}/cover`, { method: 'POST', body: fd })
      } else if (editingLib && removeCover && editingLib.has_cover) {
        await api(`/api/v1/libraries/${editingLib.id}/cover`, { method: 'DELETE' })
      }

      toast.ok(editingLib ? '媒体库已更新' : '媒体库创建成功')
      setModalOpen(false)
      resetCoverDraft()
      await loadLibraries(true)
      if (viewMode === 'items') {
        loadItems(page, pageSize, libFilter, onlyMissing, searchApplied)
      }
    } catch (e: any) {
      setModalErr(e.message)
    } finally {
      setSaving(false)
    }
  }

  const scanLib = async (id: string) => {
    try {
      await api(`/api/v1/libraries/${id}/scan`, { method: 'POST' })
      toast.ok('已触发增量扫描')
      setTimeout(() => loadLibraries(true), 600)
    } catch (e: any) { toast.err(e.message) }
  }

  const isLibScraping = (id: string) => Boolean(scrapeSubmitting[id] || scrapeTasks[id])

  const scrapeLib = async (id: string) => {
    if (isLibScraping(id)) return
    setScrapeSubmitting((prev) => ({ ...prev, [id]: true }))
    try {
      await api(`/api/v1/libraries/${id}/scrape`, { method: 'POST' })
      setScrapeTasks((prev) => ({ ...prev, [id]: { message: '正在准备批量刮削...' } }))
      if (!prevScrapingIdsRef.current.includes(id)) {
        prevScrapingIdsRef.current = [...prevScrapingIdsRef.current, id]
      }
      toast.ok('已提交全库批量刮削任务')
      refreshScrapeTasks()
    } catch (e: any) {
      toast.err(e.message)
      refreshScrapeTasks()
    } finally {
      setScrapeSubmitting((prev) => {
        const next = { ...prev }
        delete next[id]
        return next
      })
    }
  }

  const cleanupMissing = async (id: string) => {
    try {
      const res = await api(`/api/v1/libraries/${id}/cleanup-missing`, { method: 'POST' })
      toast.ok(`已清理 ${res.removed} 条缺失记录`)
      loadLibraries(true)
      if (viewMode === 'items') {
        loadItems(page, pageSize, libFilter, onlyMissing, searchApplied, true)
      }
    } catch (e: any) { toast.err(e.message) }
  }

  const deleteLib = async (l: any) => {
    const ok = await confirm({
      title: `确认删除媒体库「${l.name}」？`,
      confirmLabel: '删除媒体库',
      destructive: true
    })
    if (!ok) return
    try {
      await api(`/api/v1/libraries/${l.id}`, { method: 'DELETE' })
      toast.ok(`已删除媒体库「${l.name}」`)
      const nextLib = libFilter === l.id ? '' : libFilter
      if (nextLib !== libFilter) setLibFilter(nextLib)
      loadLibraries(true)
      if (viewMode === 'items') {
        setPage(1)
        loadItems(1, pageSize, nextLib, onlyMissing, searchApplied)
      }
    } catch (e: any) { toast.err(e.message) }
  }

  const totalPages = Math.max(1, Math.ceil(totalItems / pageSize))
  const safePage = Math.min(page, totalPages)
  const activeLib = useMemo(() => libs.find((l) => l.id === libFilter) || null, [libs, libFilter])
  const nonEmptyCollections = useMemo(
    () => collections.filter((c) => Array.isArray(c.items) && c.items.length > 0),
    [collections]
  )
  const activeCollection = useMemo(
    () =>
      nonEmptyCollections.find((c) => c.id === activeCollectionId) ||
      nonEmptyCollections[0] ||
      null,
    [nonEmptyCollections, activeCollectionId]
  )

  const goToPage = (targetPage: number) => {
    const clamped = Math.min(Math.max(1, targetPage), totalPages)
    setPage(clamped)
    loadItems(clamped, pageSize, libFilter, onlyMissing, searchApplied)
  }

  const modalPreviewUrl = coverObjectUrl || (!removeCover ? libraryCoverUrl(editingLib) : '')
  const hasModalCover = Boolean(modalPreviewUrl)

  return (
    <div>
      <div className="page-header has-tabs">
        <h1 style={{ margin: 0 }}>媒体库</h1>
        <SegmentedControl
          className="page-header-tabs"
          options={[
            { value: 'libraries', label: `媒体库 (${libs.length})` },
            { value: 'items', label: '媒体列表' }
          ]}
          value={viewMode}
          onChange={(nextMode) => {
            if (nextMode === 'items') openLibraryItems(libFilter)
            else setViewMode('libraries')
          }}
          ariaLabel="视图切换"
        />
        <div className="page-header-actions">
          {canManageLibraries && (
            <button type="button" className="primary" onClick={openCreateModal}>+ 新建媒体库</button>
          )}
        </div>
      </div>

      {canManageOrganize && needsConfirmCount > 0 && (
        <div className="alert warn row" style={{ justifyContent: 'space-between' }}>
          <span><strong>{needsConfirmCount}</strong> 条整理任务待确认</span>
          {onNavigate && (
            <button type="button" onClick={() => onNavigate('organize')}>去处理</button>
          )}
        </div>
      )}

      {viewMode === 'libraries' ? (
        <>
          {nonEmptyCollections.length > 0 && activeCollection && (
            <section className="card smart-collections-card" aria-label="精选片单">
              <div className="card-header" style={{ marginBottom: 10 }}>
                <h2 style={{ margin: 0 }}>精选片单</h2>
                <div className="smart-collections-tabs" role="tablist" aria-label="精选片单分类">
                  {nonEmptyCollections.map((col) => {
                    const isActive = col.id === activeCollection.id
                    return (
                      <button
                        key={col.id}
                        type="button"
                        role="tab"
                        aria-selected={isActive}
                        className={isActive ? 'primary' : 'tinted'}
                        onClick={() => setActiveCollectionId(col.id)}
                      >
                        {col.name} ({col.item_count || col.items.length})
                      </button>
                    )
                  })}
                </div>
              </div>

              <div className="discover-rail">
                {activeCollection.items.map((it) => {
                  const posterSrc =
                    it.poster_url || `/Items/${encodeURIComponent(it.id)}/Images/Primary?maxWidth=360`
                  const ratingVal = Number(it.community_rating || 0)
                  const subParts = [it.year ? String(it.year) : '', mediaTypeLabel(it.type)].filter(Boolean)
                  return (
                    <article key={it.id} className="poster-card discover-card discover-card-compact">
                      <div className="poster-card-art">
                        <img
                          src={posterSrc}
                          alt={it.title}
                          loading="lazy"
                          onError={(e) => {
                            e.currentTarget.style.display = 'none'
                          }}
                        />
                        {Number.isFinite(ratingVal) && ratingVal > 0 && (
                          <span className="poster-card-rating">★ {ratingVal.toFixed(1)}</span>
                        )}
                        {onPlayItem && it.type !== 'Series' && (
                          <div className="discover-card-actions">
                            <button
                              type="button"
                              className="discover-card-action discover-card-play"
                              aria-label={`播放 ${it.title}`}
                              title="立即播放"
                              onClick={(e) => {
                                e.stopPropagation()
                                onPlayItem(it.id)
                              }}
                            >
                              <IconPlayTriangle size={13} />
                            </button>
                          </div>
                        )}
                      </div>
                      <div className="poster-card-info">
                        <button
                          type="button"
                          className="discover-card-title-btn"
                          onClick={() => onSelectItem(it.id)}
                          aria-label={`查看 ${it.title}`}
                        >
                          <span className="poster-card-title">{it.title}</span>
                        </button>
                        <div className="poster-card-sub">{subParts.join(' · ') || '-'}</div>
                      </div>
                    </article>
                  )
                })}
              </div>
            </section>
          )}

          {libsLoading ? (
            <div className="card" role="status" aria-label="加载中">
              <Skeleton style={{ width: '90%' }} />
              <Skeleton style={{ width: '82%' }} />
              <Skeleton style={{ width: '88%' }} />
            </div>
          ) : libs.length === 0 ? (
            <div className="card">
              <div className="empty-state">暂无媒体库</div>
            </div>
          ) : (
            <div className="library-card-grid">
            {libs.map((l) => {
              const coverSrc = libraryCoverUrl(l)
              return (
                <article key={l.id} className="library-card">
                  <button
                    type="button"
                    className="library-cover"
                    onClick={() => openLibraryItems(l.id)}
                    aria-label={`进入媒体库 ${l.name} 查看媒体列表`}
                  >
                    {coverSrc ? (
                      <img src={coverSrc} alt={`${l.name} 封面`} loading="lazy" />
                    ) : (
                      <div className="library-cover-placeholder">
                        <IconLibrary size={30} />
                        <span>{mediaTypeLabel(l.type)}</span>
                      </div>
                    )}
                    <span className="library-cover-count">{l.item_count} 条媒体</span>
                  </button>

                  <div className="library-card-body">
                    <div className="library-card-head">
                      <button
                        type="button"
                        className="library-card-title-btn"
                        onClick={() => openLibraryItems(l.id)}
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
                      <span className="tag">{scanIntervalLabel(l.scan_interval_mins)}</span>
                    </div>

                    {isLibScraping(l.id) && (
                      <div className="loading-banner loading-banner-compact" role="status" aria-live="polite">
                        <span className="spinner spinner-sm" aria-hidden="true" />
                        <span>{scrapeTasks[l.id]?.message || '正在提交刮削任务...'}</span>
                      </div>
                    )}

                    {canManageLibraries && (
                      <details className="cinema-admin-details">
                        <summary>库管理操作</summary>
                        <div className="cinema-admin-details-body">
                          {(l.paths || []).length > 0 && (
                            <ul className="path-list-compact">
                              {(l.paths || []).map((p: string) => (
                                <li key={p}><code>{p}</code></li>
                              ))}
                            </ul>
                          )}
                          <div className="library-card-actions">
                            <button type="button" onClick={() => scanLib(l.id)}>扫描</button>
                            <button type="button" disabled={isLibScraping(l.id)} onClick={() => scrapeLib(l.id)}>
                              <span className="btn-content">
                                {isLibScraping(l.id) && <span className="spinner spinner-sm" aria-hidden="true" />}
                                {isLibScraping(l.id) ? '刮削中...' : '刮削'}
                              </span>
                            </button>
                            <button type="button" onClick={() => openEditModal(l)}>编辑</button>
                            <button type="button" onClick={() => cleanupMissing(l.id)}>清理缺失</button>
                            <button type="button" className="danger" onClick={() => deleteLib(l)}>删除</button>
                          </div>
                        </div>
                      </details>
                    )}
                  </div>
                </article>
              )
            })}
            </div>
          )}
        </>
      ) : (
        <div className="card">
          <div className="card-header">
            <h2 style={{ margin: 0 }}>
              {activeLib ? `媒体库「${activeLib.name}」` : '全部媒体'}
            </h2>
            <div className="row">
              <SegmentedControl
                options={[
                  { value: 'poster', label: '海报墙' },
                  { value: 'table', label: '列表' }
                ]}
                value={itemsDisplayMode}
                onChange={setItemsDisplayMode}
                ariaLabel="媒体展示形式"
              />
              {canManageLibraries && activeLib && (
                <>
                  <button type="button" onClick={() => scanLib(activeLib.id)}>扫描</button>
                  <button type="button" disabled={isLibScraping(activeLib.id)} onClick={() => scrapeLib(activeLib.id)}>
                    <span className="btn-content">
                      {isLibScraping(activeLib.id) && <span className="spinner spinner-sm" aria-hidden="true" />}
                      {isLibScraping(activeLib.id) ? '刮削中...' : '刮削'}
                    </span>
                  </button>
                  <button type="button" onClick={() => openEditModal(activeLib)}>编辑媒体库</button>
                </>
              )}
            </div>
          </div>

          {activeLib && isLibScraping(activeLib.id) && (
            <div className="loading-banner" role="status" aria-live="polite">
              <span className="spinner" aria-hidden="true" />
              <span>媒体库「{activeLib.name}」{scrapeTasks[activeLib.id]?.message || '正在提交刮削任务...'}</span>
            </div>
          )}

          <form
            className="row"
            style={{ justifyContent: 'space-between', marginBottom: 14 }}
            onSubmit={(e) => {
              e.preventDefault()
              const nextQ = search.trim()
              setSearchApplied(nextQ)
              setPage(1)
              loadItems(1, pageSize, libFilter, onlyMissing, nextQ)
            }}
          >
            <div className="row">
              <select
                aria-label="筛选媒体库"
                value={libFilter}
                onChange={(e) => {
                  const nextLib = e.target.value
                  setLibFilter(nextLib)
                  setPage(1)
                  loadItems(1, pageSize, nextLib, onlyMissing, searchApplied)
                }}
                style={{ width: 170 }}
              >
                <option value="">全部媒体库</option>
                {libs.map((l) => <option key={l.id} value={l.id}>{l.name}</option>)}
              </select>
              <input
                placeholder="按标题搜索..."
                value={search}
                onChange={(e) => setSearch(e.target.value)}
                style={{ width: 220 }}
              />
              <button type="submit">搜索</button>
              {(libFilter || searchApplied || onlyMissing) && (
                <button
                  type="button"
                  onClick={() => {
                    setLibFilter('')
                    setSearch('')
                    setSearchApplied('')
                    setOnlyMissing(false)
                    setPage(1)
                    loadItems(1, pageSize, '', false, '')
                  }}
                >
                  重置
                </button>
              )}
              <label className="row" style={{ gap: 6 }}>
                <input
                  type="checkbox"
                  checked={onlyMissing}
                  onChange={(e) => {
                    const nextMissing = e.target.checked
                    setOnlyMissing(nextMissing)
                    setPage(1)
                    loadItems(1, pageSize, libFilter, nextMissing, searchApplied)
                  }}
                  style={{ width: 'auto' }}
                />
                仅看缺失
              </label>
            </div>
            <label className="row" style={{ gap: 6, fontSize: 'var(--text-xs)', color: 'var(--text-secondary)' }}>
              每页
              <select
                aria-label="每页显示数量"
                value={pageSize}
                onChange={(e) => {
                  const nextSize = parseInt(e.target.value, 10) || 24
                  setPageSize(nextSize)
                  setPage(1)
                  loadItems(1, nextSize, libFilter, onlyMissing, searchApplied)
                }}
                style={{ width: 88 }}
              >
                {PAGE_SIZE_OPTIONS.map((sz) => (
                  <option key={sz} value={sz}>{sz} 条</option>
                ))}
              </select>
            </label>
          </form>

          {itemsLoading && items.length === 0 ? (
            <div role="status" aria-label="加载中">
              <Skeleton style={{ width: '90%' }} />
              <Skeleton style={{ width: '82%' }} />
              <Skeleton style={{ width: '88%' }} />
            </div>
          ) : items.length === 0 ? (
            <div className="empty-state">
              <div>没有匹配的媒体条目</div>
              <div className="empty-state-actions">
                <button type="button" onClick={() => setViewMode('libraries')}>返回媒体库列表</button>
              </div>
            </div>
          ) : (
            <>
              {itemsDisplayMode === 'poster' ? (
                <div className="poster-wall-grid" style={{ opacity: itemsLoading ? 0.65 : 1, transition: 'opacity 0.15s ease' }}>
                  {items.map((it) => {
                    const posterSrc = it.has_poster
                      ? `/Items/${it.id}/Images/Primary?maxWidth=360&t=${encodeURIComponent(it.updated_at || '')}`
                      : ''
                    const firstGenre = Array.isArray(it.genres) && it.genres.length > 0 ? it.genres[0] : ''
                    const subParts = [it.year || '', mediaTypeLabel(it.type), firstGenre].filter(Boolean)
                    return (
                      <div key={it.id} className="poster-card">
                        <button
                          type="button"
                          className="poster-card-main"
                          onClick={() => onSelectItem(it.id)}
                          aria-label={`查看 ${it.title} 详情`}
                        >
                          <div className="poster-card-art">
                            {posterSrc ? (
                              <img src={posterSrc} alt={it.title} loading="lazy" />
                            ) : (
                              <div className="poster-card-placeholder">
                                <IconLibrary size={28} />
                                <span>{it.title}</span>
                              </div>
                            )}
                            <div className="poster-card-badges">
                              {it.missing ? (
                                <span className="tag err">缺失</span>
                              ) : it.scrape_status !== 'completed' ? (
                                <span className={`tag ${it.scrape_status === 'failed' ? 'err' : 'warn'}`}>
                                  {scrapeStatusLabel(it.scrape_status)}
                                </span>
                              ) : null}
                            </div>
                            {Number(it.community_rating) > 0 && (
                              <span className="poster-card-rating">★ {Number(it.community_rating).toFixed(1)}</span>
                            )}
                          </div>
                          <div className="poster-card-info">
                            <div className="poster-card-title">{it.title}</div>
                            <div className="poster-card-sub">{subParts.join(' · ') || '-'}</div>
                          </div>
                        </button>
                        {onPlayItem && !it.missing && (
                          <button
                            type="button"
                            className="poster-card-play"
                            onClick={() => onPlayItem(it.id)}
                            aria-label={`播放 ${it.title}`}
                          >
                            <IconPlayTriangle size={16} />
                          </button>
                        )}
                      </div>
                    )
                  })}
                </div>
              ) : (
                <div className="table-scroll" style={{ opacity: itemsLoading ? 0.65 : 1, transition: 'opacity 0.15s ease' }}>
                  <table>
                    <thead>
                      <tr>
                        <th className="col-wide">标题</th>
                        <th className="col-nowrap">类型</th>
                        <th className="col-nowrap">年份</th>
                        <th className="col-nowrap">刮削状态</th>
                        <th className="col-nowrap">状态</th>
                        <th className="col-actions">操作</th>
                      </tr>
                    </thead>
                    <tbody>
                      {items.map((it) => (
                        <tr key={it.id}>
                          <td data-label="标题" className="col-wide">
                            <div className="media-row-title">
                              {it.has_poster && (
                                <img
                                  src={`/Items/${it.id}/Images/Primary?maxWidth=120`}
                                  alt=""
                                  loading="lazy"
                                  className="media-mini-poster"
                                />
                              )}
                              <strong>{it.title}</strong>
                            </div>
                          </td>
                          <td data-label="类型" className="col-nowrap">{mediaTypeLabel(it.type)}</td>
                          <td data-label="年份" className="col-nowrap">{it.year || '-'}</td>
                          <td data-label="刮削状态" className="col-nowrap">
                            <span className={`tag ${it.scrape_status === 'completed' ? 'ok' : it.scrape_status === 'failed' ? 'err' : 'warn'}`}>
                              {scrapeStatusLabel(it.scrape_status)}
                            </span>
                          </td>
                          <td data-label="状态" className="col-nowrap">{it.missing ? <span className="tag err">缺失</span> : <span className="tag ok">正常</span>}</td>
                          <td data-label="操作" className="col-actions">
                            <div className="table-actions">
                              {onPlayItem && !it.missing && (
                                <button type="button" className="primary" onClick={() => onPlayItem(it.id)}>播放</button>
                              )}
                              <button type="button" className="tinted" onClick={() => onSelectItem(it.id)}>详情与编辑</button>
                            </div>
                          </td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              )}

              <Pagination
                page={safePage}
                totalPages={totalPages}
                totalItems={totalItems}
                pageSize={pageSize}
                onPageChange={goToPage}
              />
            </>
          )}
        </div>
      )}

      <Modal
        open={modalOpen}
        title={editingLib ? '编辑媒体库' : '新建媒体库'}
        width="min(600px, 100%)"
        dismissOnBackdrop={libName.trim() === '' && libPaths.length === 0 && !coverFile && !removeCover && !editingLib}
        onClose={() => setModalOpen(false)}
      >
        {modalErr && <div className="alert err" style={{ marginBottom: 0 }}>{modalErr}</div>}

        <form onSubmit={saveLib} className="config-fields" style={{ gap: 16 }}>
          <div className="settings-fields-2col">
            <label>
              媒体库名称
              <input
                value={libName}
                onChange={(e) => setLibName(e.target.value)}
                placeholder="如：电影库 / 剧集库"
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
                  { value: 'other', label: '其他' },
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
                      loadingText="生成中..."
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
                <span className="field-hint">
                  JPG / PNG / WebP / GIF，最大 10 MB
                </span>
              </div>
            </div>
          </div>

          <label>
            自动增量扫描周期
            <select value={scanIntervalMins} onChange={(e) => setScanIntervalMins(parseInt(e.target.value, 10) || 0)}>
              <option value={0}>仅手动触发</option>
              <option value={30}>每 30 分钟</option>
              <option value={60}>每 1 小时</option>
              <option value={360}>每 6 小时</option>
              <option value={1440}>每天（24 小时）</option>
            </select>
          </label>

          <div>
            <label>
              添加目录路径
              <div className="input-action-row">
                <input
                  value={pathDraft}
                  onChange={(e) => setPathDraft(e.target.value)}
                  onKeyDown={(e) => {
                    if (e.key === 'Enter') {
                      e.preventDefault()
                      if (e.nativeEvent.isComposing || e.keyCode === 229) return
                      addPath(pathDraft)
                      setPathDraft('')
                    }
                  }}
                  placeholder="/media/movies"
                />
                <button
                  type="button"
                  onClick={() => {
                    addPath(pathDraft)
                    setPathDraft('')
                  }}
                >
                  添加
                </button>
                <button type="button" onClick={() => setPickerOpen(true)}>
                  浏览目录
                </button>
              </div>
            </label>
          </div>

          {boundDirs.length > 0 && (
            <div className="row" style={{ gap: 6, flexWrap: 'wrap' }}>
              <span className="muted" style={{ fontSize: 12 }}>快捷选择：</span>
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
                      background: added ? 'var(--primary-soft)' : undefined,
                    }}
                  >
                    {added ? `✓ ${dir}` : `+ ${dir}`}
                  </button>
                )
              })}
            </div>
          )}

          <div>
            <div className="row" style={{ justifyContent: 'space-between', marginBottom: 6 }}>
              <span style={{ fontSize: 13, fontWeight: 600, color: 'var(--text-secondary)' }}>
                已选目录列表
              </span>
              <span className="muted" style={{ fontSize: 12 }}>
                {libPaths.length} 个路径
              </span>
            </div>
            {libPaths.length === 0 ? (
              <div className="path-list-empty">
                尚未添加目录
              </div>
            ) : (
              <ul className="path-list" style={{ maxHeight: 200, overflowY: 'auto' }}>
                {libPaths.map((p) => (
                  <li key={p} className="path-list-item">
                    <div className="path-list-main">
                      <IconLibrary size={14} />
                      <code>{p}</code>
                    </div>
                    <button
                      type="button"
                      className="path-remove-btn"
                      onClick={() => removePath(p)}
                    >
                      移除
                    </button>
                  </li>
                ))}
              </ul>
            )}
          </div>

          <div className="modal-footer">
            <button type="button" onClick={() => setModalOpen(false)}>取消</button>
            <button type="submit" className="primary" disabled={saving}>
              {saving ? '保存中...' : editingLib ? '保存修改' : '创建媒体库'}
            </button>
          </div>
        </form>
      </Modal>

      <DirPickerModal
        open={pickerOpen}
        initialPath={libPaths[libPaths.length - 1] || boundDirs[0] || ''}
        mode="system"
        title="选择媒体库目录"
        onSelect={(dir) => addPath(dir)}
        onClose={() => setPickerOpen(false)}
      />
    </div>
  )
}
