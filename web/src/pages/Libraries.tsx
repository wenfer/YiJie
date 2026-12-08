import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import {
  api,
  getCinemaResume,
  isAbortError,
  listCollections,
  type CinemaSpotlightItem,
  type SmartCollection
} from '../lib/api'
import { useToast } from '../hooks/useToast'
import { useConfirm } from '../hooks/useConfirm'
import { mediaTypeLabel, scanStatusLabel } from '../lib/labels'
import { hasUserPerm, navigateWithTransition, type AdminUserInfo, type NavKey } from '../layout/nav'
import { Skeleton } from '../components/Skeleton'
import DirPickerModal from '../components/DirPickerModal'
import Modal from '../components/Modal'
import Pagination from '../components/Pagination'
import LoadingButton from '../components/LoadingButton'
import CinemaHero from '../components/cinema/CinemaHero'
import CinemaRail from '../components/cinema/CinemaRail'
import CinemaPosterCard from '../components/cinema/CinemaPosterCard'
import { IconLibrary, IconMore } from '../components/icons'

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

function formatResumeSubtitle(it: CinemaSpotlightItem): string {
  const parts: string[] = []
  if (it.series_name && it.season_number && it.episode_number) {
    parts.push(`S${String(it.season_number).padStart(2, '0')}E${String(it.episode_number).padStart(2, '0')}`)
  }
  const remTicks = Math.max(0, (it.runtime_ticks || 0) - (it.position_ticks || 0))
  const remMins = Math.ceil(remTicks / 600_000_000)
  if (remMins > 0 && it.runtime_ticks) {
    parts.push(`剩 ${remMins} 分钟`)
  } else if (typeof it.progress_pct === 'number' && it.progress_pct > 0) {
    parts.push(`已看 ${Math.round(it.progress_pct)}%`)
  }
  return parts.join('  ') || mediaTypeLabel(it.type)
}

export default function Libraries({
  currentUser,
  onSelectItem,
  onPlayItem,
  onNavigate,
  initialBrowseState,
  onBrowseStateChange,
  resetNonce
}: Props) {
  const canManageLibraries = hasUserPerm(currentUser, 'admin.libraries')
  const canManageOrganize = hasUserPerm(currentUser, 'admin.organize')
  const canReadSettings = hasUserPerm(currentUser, 'admin.settings')

  const [libs, setLibs] = useState<any[]>([])
  const [libsLoading, setLibsLoading] = useState(true)
  const [spotlight, setSpotlight] = useState<CinemaSpotlightItem[]>([])
  const [resumeItems, setResumeItems] = useState<CinemaSpotlightItem[]>([])
  const [collections, setCollections] = useState<SmartCollection[]>([])
  const [activeCollectionId, setActiveCollectionId] = useState('')
  const [needsConfirmCount, setNeedsConfirmCount] = useState(0)
  const [boundDirs, setBoundDirs] = useState<string[]>([])

  const [items, setItems] = useState<any[]>([])
  const [itemsLoading, setItemsLoading] = useState(true)
  const [totalItems, setTotalItems] = useState(0)
  const [page, setPage] = useState(initialBrowseState?.page || 1)
  const [pageSize, setPageSize] = useState(initialBrowseState?.pageSize || 24)

  const [search, setSearch] = useState(initialBrowseState?.search || '')
  const [searchApplied, setSearchApplied] = useState(initialBrowseState?.searchApplied || '')
  const [onlyMissing, setOnlyMissing] = useState(Boolean(initialBrowseState?.onlyMissing))
  const [libFilter, setLibFilter] = useState(initialBrowseState?.libFilter || '')

  // Admin library management modal & create/edit modal
  const [manageModalOpen, setManageModalOpen] = useState(false)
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
  const wallRef = useRef<HTMLElement | null>(null)
  const libsSnapshotRef = useRef<any[]>([])
  const browseParamsRef = useRef({ page, pageSize, libFilter, onlyMissing, searchApplied })
  browseParamsRef.current = { page, pageSize, libFilter, onlyMissing, searchApplied }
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

  const openDetailSmooth = useCallback(
    (itemId: string, posterEl?: HTMLElement | null) => {
      navigateWithTransition(() => onSelectItem(itemId), {
        sourceEl: posterEl,
        transitionName: posterEl ? 'cinema-poster' : undefined
      })
    },
    [onSelectItem]
  )

  const loadAuxMeta = useCallback(async () => {
    const [nc, sys, cols, resumeRes] = await Promise.all([
      canManageOrganize ? api('/api/v1/organize/tasks?status=needs_confirm').catch(() => null) : Promise.resolve(null),
      canReadSettings ? api('/api/v1/system/settings').catch(() => null) : Promise.resolve(null),
      listCollections().catch(() => [] as SmartCollection[]),
      getCinemaResume().catch(() => ({ spotlight: [], resume: [] }))
    ])
    if (Array.isArray(nc)) setNeedsConfirmCount(nc.length)
    if (Array.isArray(sys?.media_dirs)) setBoundDirs(sys.media_dirs)
    setCollections(cols)
    setSpotlight(resumeRes.spotlight)
    setResumeItems(resumeRes.resume)
  }, [canManageOrganize, canReadSettings])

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

  const loadItems = useCallback(
    async (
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
    },
    [libFilter, onlyMissing, page, pageSize, searchApplied, toast]
  )

  useEffect(() => {
    return () => itemsAbortRef.current?.abort()
  }, [])

  useEffect(() => {
    if (!resetNonce) return
    setLibFilter('')
    setSearch('')
    setSearchApplied('')
    setOnlyMissing(false)
    setPage(1)
    loadItems(1, pageSize, '', false, '')
  }, [resetNonce])

  useEffect(() => {
    onBrowseStateChange?.({
      viewMode: 'libraries',
      libFilter,
      page,
      pageSize,
      search,
      searchApplied,
      onlyMissing,
      itemsDisplayMode: 'poster'
    })
  }, [libFilter, page, pageSize, search, searchApplied, onlyMissing, onBrowseStateChange])

  const refreshScrapeTasks = useCallback(async () => {
    if (!canManageLibraries) return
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
        next[libId] = { message: t.message || '正在批量刮削…' }
      }
    }
    const nextIds = Object.keys(next)
    const finished = prevScrapingIdsRef.current.some((id) => !next[id])
    prevScrapingIdsRef.current = nextIds
    setScrapeTasks(next)
    if (finished) {
      const cur = browseParamsRef.current
      loadLibraries(true)
      loadAuxMeta()
      loadItems(cur.page, cur.pageSize, cur.libFilter, cur.onlyMissing, cur.searchApplied, true)
      toast.ok('批量刮削完成')
    }
  }, [canManageLibraries, loadAuxMeta, loadItems, loadLibraries, toast])

  useEffect(() => {
    loadLibraries()
    loadAuxMeta()
    loadItems(page, pageSize, libFilter, onlyMissing, searchApplied)
    refreshScrapeTasks()
  }, [])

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
          if (prev.scan_status === 'scanning' && item.scan_status !== 'scanning') scanFinished = true
          if (prev.item_count !== item.item_count) countsChanged = true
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
        if (countsChanged || scanFinished) {
          loadItems(cur.page, cur.pageSize, cur.libFilter, cur.onlyMissing, cur.searchApplied, true)
          loadAuxMeta()
        }
      } catch {
        // silent background poll
      } finally {
        scanPollBusyRef.current = false
      }
    }, 2500)
    return () => clearInterval(timer)
  }, [hasScanningLib, loadAuxMeta, loadItems])

  const selectLibraryFilter = (libraryId: string, scrollToWall = false) => {
    setLibFilter(libraryId)
    setPage(1)
    loadItems(1, pageSize, libraryId, onlyMissing, searchApplied)
    if (scrollToWall && wallRef.current) {
      wallRef.current.scrollIntoView({
        behavior: window.matchMedia?.('(prefers-reduced-motion: reduce)').matches ? 'auto' : 'smooth',
        block: 'start'
      })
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
    const pendingDraft = pathDraft.trim()
    const paths =
      pendingDraft && !libPaths.includes(pendingDraft) ? [...libPaths, pendingDraft] : libPaths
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
          body: JSON.stringify({
            name: libName.trim(),
            type: libType,
            paths,
            scan_interval_mins: scanIntervalMins
          })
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
      loadAuxMeta()
      loadItems(page, pageSize, libFilter, onlyMissing, searchApplied)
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
    } catch (e: any) {
      toast.err(e.message)
    }
  }

  const isLibScraping = (id: string) => Boolean(scrapeSubmitting[id] || scrapeTasks[id])

  const scrapeLib = async (id: string) => {
    if (isLibScraping(id)) return
    setScrapeSubmitting((prev) => ({ ...prev, [id]: true }))
    try {
      await api(`/api/v1/libraries/${id}/scrape`, { method: 'POST' })
      setScrapeTasks((prev) => ({ ...prev, [id]: { message: '正在准备批量刮削…' } }))
      if (!prevScrapingIdsRef.current.includes(id)) {
        prevScrapingIdsRef.current = [...prevScrapingIdsRef.current, id]
      }
      toast.ok('已开始批量刮削')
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
      loadItems(page, pageSize, libFilter, onlyMissing, searchApplied, true)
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
      toast.ok(`已删除媒体库「${l.name}」`)
      const nextLib = libFilter === l.id ? '' : libFilter
      if (nextLib !== libFilter) setLibFilter(nextLib)
      loadLibraries(true)
      loadAuxMeta()
      setPage(1)
      loadItems(1, pageSize, nextLib, onlyMissing, searchApplied)
    } catch (e: any) {
      toast.err(e.message)
    }
  }

  const totalPages = Math.max(1, Math.ceil(totalItems / pageSize))
  const safePage = Math.min(page, totalPages)
  const activeLib = useMemo(() => libs.find((l) => l.id === libFilter) || null, [libs, libFilter])
  const totalLibItemCount = useMemo(
    () => libs.reduce((sum, l) => sum + Number(l.item_count || 0), 0),
    [libs]
  )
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
  const showHero = spotlight.length > 0 && !searchApplied
  const isCompletelyEmpty =
    !libsLoading && !itemsLoading && totalItems === 0 && !searchApplied && !libFilter && !onlyMissing

  return (
    <div className="cinema-home-page">
      {showHero && (
        <CinemaHero
          items={spotlight}
          onPlay={(it) => onPlayItem?.(it.id)}
          onOpenDetail={(it) => openDetailSmooth(it.series_id || it.id)}
        />
      )}

      {isCompletelyEmpty ? (
        <div className="cinema-empty-theater">
          <IconLibrary size={40} />
          <h1 className="cinema-empty-title" tabIndex={-1}>
            片库暂无影片
          </h1>
          <p className="cinema-empty-desc">
            {canManageLibraries
              ? '前往发现页追更新片，或新建媒体库导入本地与网盘影片'
              : '前往发现页浏览热门影视并添加想看清单'}
          </p>
          <div className="row" style={{ gap: 10, justifyContent: 'center', marginTop: 8 }}>
            {onNavigate && (
              <button type="button" className="primary" onClick={() => onNavigate('discover')}>
                浏览发现
              </button>
            )}
            {canManageLibraries && (
              <button type="button" onClick={openCreateModal}>
                新建媒体库
              </button>
            )}
          </div>
        </div>
      ) : (
        <div className="cinema-section-stack">
          {/* 1. 继续观看横轨 */}
          {resumeItems.length > 0 && !searchApplied && (
            <CinemaRail title="继续观看">
              {resumeItems.map((it) => {
                const imgUrl = it.has_backdrop
                  ? `/Items/${encodeURIComponent(it.id)}/Images/Backdrop?maxWidth=640`
                  : it.has_poster
                    ? `/Items/${encodeURIComponent(it.id)}/Images/Primary?maxWidth=480`
                    : ''
                const cardTitle = it.series_name ? `${it.series_name} · ${it.title}` : it.title
                return (
                  <CinemaPosterCard
                    key={it.id}
                    title={cardTitle}
                    subtitle={formatResumeSubtitle(it)}
                    imageUrl={imgUrl}
                    variant="resume"
                    inRail
                    progressPct={it.progress_pct}
                    badgeText={it.source_summary}
                    onOpen={() => (onPlayItem ? onPlayItem(it.id) : openDetailSmooth(it.series_id || it.id))}
                    onPlay={onPlayItem ? () => onPlayItem(it.id) : undefined}
                  />
                )
              })}
            </CinemaRail>
          )}

          {/* 2. 媒体库入口横轨 */}
          {libs.length > 0 && (
            <CinemaRail
              title="媒体库"
              actions={
                canManageLibraries ? (
                  <div className="row" style={{ gap: 8 }}>
                    {canManageOrganize && needsConfirmCount > 0 && onNavigate && (
                      <button
                        type="button"
                        className="cinema-pill"
                        onClick={() => onNavigate('organize')}
                      >
                        {needsConfirmCount} 条待整理
                      </button>
                    )}
                    <button
                      type="button"
                      className="cinema-overflow-btn"
                      aria-label="管理媒体库"
                      onClick={() => setManageModalOpen(true)}
                    >
                      <IconMore size={16} />
                      <span>管理</span>
                    </button>
                  </div>
                ) : undefined
              }
            >
              <button
                type="button"
                className={`cinema-lib-card is-all${libFilter === '' ? ' is-active' : ''}`}
                aria-pressed={libFilter === ''}
                onClick={() => selectLibraryFilter('', true)}
              >
                <div className="cinema-lib-card-scrim">
                  <span className="cinema-lib-card-name">全部片库</span>
                  <span className="cinema-lib-card-count">{totalLibItemCount} 部影片</span>
                </div>
              </button>

              {libs.map((l) => {
                const coverSrc = libraryCoverUrl(l)
                const isActive = libFilter === l.id
                return (
                  <button
                    key={l.id}
                    type="button"
                    className={`cinema-lib-card${isActive ? ' is-active' : ''}`}
                    aria-pressed={isActive}
                    onClick={() => selectLibraryFilter(l.id, true)}
                  >
                    {coverSrc && (
                      <img
                        src={coverSrc}
                        alt=""
                        width={400}
                        height={225}
                        loading="lazy"
                        decoding="async"
                        className="cinema-lib-card-img"
                      />
                    )}
                    <div className="cinema-lib-card-scrim">
                      <span className="cinema-lib-card-name">{l.name}</span>
                      <span className="cinema-lib-card-count">
                        {l.item_count} 部 · {mediaTypeLabel(l.type)}
                      </span>
                    </div>
                  </button>
                )
              })}
            </CinemaRail>
          )}

          {/* 3. 精选片单横轨 */}
          {nonEmptyCollections.length > 0 && activeCollection && !searchApplied && (
            <CinemaRail
              title="精选片单"
              belowFold
              actions={
                <div className="cinema-pill-row" role="tablist" aria-label="精选片单分类">
                  {nonEmptyCollections.map((col) => {
                    const isActive = col.id === activeCollection.id
                    return (
                      <button
                        key={col.id}
                        type="button"
                        role="tab"
                        aria-selected={isActive}
                        className={`cinema-pill${isActive ? ' is-active' : ''}`}
                        onClick={() => setActiveCollectionId(col.id)}
                      >
                        {col.name} ({col.item_count || col.items.length})
                      </button>
                    )
                  })}
                </div>
              }
            >
              {activeCollection.items.map((it) => {
                const posterSrc =
                  it.poster_url || `/Items/${encodeURIComponent(it.id)}/Images/Primary?maxWidth=360`
                const subParts = [it.year ? String(it.year) : '', mediaTypeLabel(it.type)].filter(Boolean)
                return (
                  <CinemaPosterCard
                    key={it.id}
                    title={it.title}
                    subtitle={subParts.join('  ')}
                    imageUrl={posterSrc}
                    inRail
                    rating={Number(it.community_rating || 0)}
                    onOpen={(el) => openDetailSmooth(it.id, el)}
                    onPlay={onPlayItem && it.type !== 'Series' ? () => onPlayItem(it.id) : undefined}
                  />
                )
              })}
            </CinemaRail>
          )}

          {/* 4. 全部影片 6-7 列无边框海报墙 */}
          <section ref={wallRef} className="cinema-rail-section" aria-label="全部影片">
            <div className="cinema-wall-header">
              <div className="row" style={{ gap: 10 }}>
                <h2 className="cinema-rail-title">
                  {activeLib ? activeLib.name : '全部影片'}
                </h2>
                <span className="muted" style={{ fontSize: 'var(--c-text-meta)', fontVariantNumeric: 'tabular-nums' }}>
                  {totalItems} 部
                </span>
                {activeLib && (
                  <button
                    type="button"
                    className="cinema-pill"
                    onClick={() => selectLibraryFilter('')}
                  >
                    清除筛选 ×
                  </button>
                )}
              </div>

              <form
                className="cinema-wall-filters"
                onSubmit={(e) => {
                  e.preventDefault()
                  const nextQ = search.trim()
                  setSearchApplied(nextQ)
                  setPage(1)
                  loadItems(1, pageSize, libFilter, onlyMissing, nextQ)
                }}
              >
                <input
                  type="search"
                  className="cinema-wall-search"
                  placeholder="在片库中筛选…"
                  aria-label="在片库中筛选"
                  value={search}
                  onChange={(e) => setSearch(e.target.value)}
                />
                {searchApplied && (
                  <button
                    type="button"
                    className="cinema-pill"
                    onClick={() => {
                      setSearch('')
                      setSearchApplied('')
                      setPage(1)
                      loadItems(1, pageSize, libFilter, onlyMissing, '')
                    }}
                  >
                    重置
                  </button>
                )}
                {canManageLibraries && (
                  <label className="row" style={{ gap: 6, fontSize: 'var(--c-text-meta)' }}>
                    <input
                      type="checkbox"
                      checked={onlyMissing}
                      onChange={(e) => {
                        const nextMissing = e.target.checked
                        setOnlyMissing(nextMissing)
                        setPage(1)
                        loadItems(1, pageSize, libFilter, nextMissing, searchApplied)
                      }}
                    />
                    仅看缺失
                  </label>
                )}
                <select
                  aria-label="每页显示数量"
                  value={pageSize}
                  onChange={(e) => {
                    const nextSize = parseInt(e.target.value, 10) || 24
                    setPageSize(nextSize)
                    setPage(1)
                    loadItems(1, nextSize, libFilter, onlyMissing, searchApplied)
                  }}
                  style={{ width: 92 }}
                >
                  {PAGE_SIZE_OPTIONS.map((sz) => (
                    <option key={sz} value={sz}>
                      {sz} 部/页
                    </option>
                  ))}
                </select>
              </form>
            </div>

            {itemsLoading && items.length === 0 ? (
              <div role="status" aria-label="加载中" style={{ display: 'flex', flexDirection: 'column', gap: 10 }}>
                <Skeleton style={{ width: '90%' }} />
                <Skeleton style={{ width: '82%' }} />
              </div>
            ) : items.length === 0 ? (
              <div className="cinema-empty-theater" style={{ margin: '24px auto' }}>
                <div className="cinema-empty-title">没有匹配的影片</div>
                {(libFilter || searchApplied || onlyMissing) && (
                  <button
                    type="button"
                    className="cinema-pill"
                    onClick={() => {
                      setLibFilter('')
                      setSearch('')
                      setSearchApplied('')
                      setOnlyMissing(false)
                      setPage(1)
                      loadItems(1, pageSize, '', false, '')
                    }}
                  >
                    查看全部影片
                  </button>
                )}
              </div>
            ) : (
              <>
                <div
                  className="cinema-poster-wall"
                  style={{ opacity: itemsLoading ? 0.6 : 1, transition: 'opacity 160ms ease' }}
                >
                  {items.map((it) => {
                    const posterSrc = it.has_poster
                      ? `/Items/${it.id}/Images/Primary?maxWidth=360&t=${encodeURIComponent(it.updated_at || '')}`
                      : ''
                    const firstGenre = Array.isArray(it.genres) && it.genres.length > 0 ? it.genres[0] : ''
                    const subParts = [it.year ? String(it.year) : '', firstGenre || mediaTypeLabel(it.type)].filter(Boolean)
                    const statusBadge = it.missing ? '缺失' : undefined
                    return (
                      <CinemaPosterCard
                        key={it.id}
                        title={it.title}
                        subtitle={subParts.join('  ')}
                        imageUrl={posterSrc}
                        rating={Number(it.community_rating || 0)}
                        badgeText={statusBadge}
                        onOpen={(el) => openDetailSmooth(it.id, el)}
                        onPlay={onPlayItem && !it.missing ? () => onPlayItem(it.id) : undefined}
                      />
                    )
                  })}
                </div>

                <Pagination
                  page={safePage}
                  totalPages={totalPages}
                  totalItems={totalItems}
                  pageSize={pageSize}
                  onPageChange={goToPage}
                />
              </>
            )}
          </section>
        </div>
      )}

      {/* 管理员专属：媒体库管理抽屉弹窗 */}
      {canManageLibraries && (
        <Modal
          open={manageModalOpen}
          title="管理媒体库"
          width="min(700px, 100%)"
          onClose={() => setManageModalOpen(false)}
        >
          <div className="row" style={{ justifyContent: 'space-between', flexWrap: 'wrap', gap: 10 }}>
            <span className="muted" style={{ fontSize: 13 }}>
              共 {libs.length} 个媒体库 · {totalLibItemCount} 条媒体
            </span>
            <button
              type="button"
              className="primary"
              onClick={() => {
                setManageModalOpen(false)
                openCreateModal()
              }}
            >
              + 新建媒体库
            </button>
          </div>

          <div style={{ display: 'flex', flexDirection: 'column', gap: 10 }}>
            {libs.map((l) => (
              <div key={l.id} className="cinema-manage-lib-row">
                <div style={{ minWidth: 0 }}>
                  <div className="row" style={{ gap: 8 }}>
                    <strong>{l.name}</strong>
                    <span className="tag">{mediaTypeLabel(l.type)}</span>
                    <span className="tag">{scanIntervalLabel(l.scan_interval_mins)}</span>
                    {(l.scan_status === 'scanning' || l.scan_status === 'failed') && (
                      <span className={`tag ${l.scan_status === 'scanning' ? 'warn' : 'err'}`}>
                        {scanStatusLabel(l.scan_status)}
                      </span>
                    )}
                  </div>
                  {(l.paths || []).length > 0 && (
                    <div className="muted" style={{ fontSize: 12, marginTop: 4 }}>
                      <code>{(l.paths || []).join(' , ')}</code>
                    </div>
                  )}
                  {isLibScraping(l.id) && (
                    <div className="muted" style={{ fontSize: 12, marginTop: 4 }}>
                      {scrapeTasks[l.id]?.message || '正在刮削…'}
                    </div>
                  )}
                </div>

                <div className="row" style={{ gap: 6, flexWrap: 'wrap' }}>
                  <button type="button" onClick={() => scanLib(l.id)}>扫描</button>
                  <button type="button" disabled={isLibScraping(l.id)} onClick={() => scrapeLib(l.id)}>
                    {isLibScraping(l.id) ? '刮削中…' : '刮削'}
                  </button>
                  <button
                    type="button"
                    onClick={() => {
                      setManageModalOpen(false)
                      openEditModal(l)
                    }}
                  >
                    编辑
                  </button>
                  <button type="button" onClick={() => cleanupMissing(l.id)}>清理缺失</button>
                  <button type="button" className="danger" onClick={() => deleteLib(l)}>删除</button>
                </div>
              </div>
            ))}
          </div>

          <div className="modal-footer">
            <button type="button" onClick={() => setManageModalOpen(false)}>关闭</button>
          </div>
        </Modal>
      )}

      {/* 新建 / 编辑媒体库弹窗 */}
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
            <div className="row" style={{ justifyContent: 'space-between', marginBottom: 6 }}>
              <span style={{ fontSize: 13, fontWeight: 600, color: 'var(--text-secondary)' }}>
                已选目录
              </span>
              <span className="muted" style={{ fontSize: 12 }}>
                {libPaths.length} 个路径
              </span>
            </div>
            {libPaths.length === 0 ? (
              <div className="path-list-empty">尚未添加目录</div>
            ) : (
              <ul className="path-list" style={{ maxHeight: 200, overflowY: 'auto' }}>
                {libPaths.map((p) => (
                  <li key={p} className="path-list-item">
                    <div className="path-list-main">
                      <IconLibrary size={14} />
                      <code>{p}</code>
                    </div>
                    <button type="button" className="path-remove-btn" onClick={() => removePath(p)}>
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
              {saving ? '保存中…' : editingLib ? '保存修改' : '创建媒体库'}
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
