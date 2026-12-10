import React, { useEffect, useMemo, useRef, useState } from 'react'
import { api, getWorkDetail, isAbortError, type WorkSource } from '../lib/api'
import { formatBytes } from '../lib/format'
import { hasUserPerm, type AdminUserInfo } from '../layout/nav'
import { useToast } from '../hooks/useToast'
import { mediaTypeLabel, probeStatusLabel, scrapeStatusLabel, sourceKindLabel } from '../lib/labels'
import Modal from '../components/Modal'
import SegmentedControl from '../components/SegmentedControl'
import { SkeletonCard } from '../components/Skeleton'
import { IconHeart, IconLibrary, IconMore, IconPlayTriangle } from '../components/icons'
import { formatTime } from '../components/player/playerPrefs'
import CinemaRail from '../components/cinema/CinemaRail'
import CinemaPosterCard from '../components/cinema/CinemaPosterCard'

function StarIcon() {
  return (
    <svg width="13" height="13" viewBox="0 0 24 24" fill="currentColor" aria-hidden="true">
      <polygon points="12 2.5 14.9 8.6 21.5 9.5 16.7 14.1 17.9 20.7 12 17.5 6.1 20.7 7.3 14.1 2.5 9.5 9.1 8.6 12 2.5" />
    </svg>
  )
}

interface Props {
  currentUser?: AdminUserInfo | null
  itemId: string
  onBack: (libraryId?: string) => void
  onPlayItem?: (itemId: string, opts?: { startFromZero?: boolean; sourceId?: string }) => void
  onSelectItem?: (itemId: string) => void
  refreshNonce?: number
  backLabel?: string
}

interface NormalizedSourceOption {
  id: string
  originLabel: string
  isLocal: boolean
  specLabel: string
  sizeBytes?: number
  degraded?: boolean
}

function normalizeSourceOption(src: any): NormalizedSourceOption {
  const sk = src.source_kind || (src.kind === 'local' ? 'local' : src.kind === 'live' ? 'live' : 'virtual')
  const isLocal = sk === 'local'
  let originLabel = isLocal ? '本地' : sk === 'live' ? '直播' : '云端'
  if (!isLocal && sk === 'virtual' && src.provider_id && src.provider_id !== 'virtual' && src.provider_id !== 'http') {
    originLabel = `云端 · ${src.provider_id}`
  }
  const rawRes = typeof src.resolution === 'string' ? src.resolution.trim() : ''
  const res =
    rawRes === '2160p'
      ? '4K'
      : rawRes ||
        (src.width >= 3600 || src.height >= 1800
          ? '4K'
          : src.height >= 1440
            ? '1440p'
            : src.width >= 1800 || src.height >= 900
              ? '1080p'
              : src.width >= 1200 || src.height >= 600
                ? '720p'
                : src.height > 0
                  ? `${src.height}p`
                  : '')
  const codec = src.video_codec ? String(src.video_codec).toUpperCase() : ''
  const parts = [res, src.hdr ? 'HDR' : '', codec].filter(Boolean)
  const rawLabel = typeof src.label === 'string' ? src.label.trim() : ''
  const labelDuplicatesOrigin =
    !rawLabel ||
    rawLabel.toLowerCase() === originLabel.toLowerCase() ||
    rawLabel === '本地' ||
    rawLabel === '云端' ||
    rawLabel === '直播'
  const specLabel =
    parts.join(' ') ||
    (!labelDuplicatesOrigin ? rawLabel : '') ||
    (src.container ? String(src.container).toUpperCase() : '')
  return {
    id: src.id,
    originLabel,
    isLocal,
    specLabel,
    sizeBytes: src.size_bytes,
    degraded: src.health_state === 'degraded'
  }
}

function formatSourceFilament(src: NormalizedSourceOption): string {
  const tokens: string[] = []
  const seen = new Set<string>()
  for (const raw of [src.specLabel, src.originLabel]) {
    if (!raw) continue
    for (const part of raw.split(/\s*[/·]\s*/)) {
      const clean = part.trim()
      if (!clean) continue
      const key = clean.toLowerCase()
      if (seen.has(key)) continue
      seen.add(key)
      tokens.push(clean)
    }
  }
  return tokens.join(' / ')
}

interface ActorDraft {
  name: string
  character: string
  thumb: string
  order: number
}

function splitTagInput(raw: string): string[] {
  const seen = new Set<string>()
  const out: string[] = []
  for (const part of raw.split(/[,，、\n]+/)) {
    const v = part.trim()
    if (!v || seen.has(v)) continue
    seen.add(v)
    out.push(v)
  }
  return out
}

function joinTagInput(arr?: string[]): string {
  return Array.isArray(arr) ? arr.join(', ') : ''
}

function normalizeRatingNumber(raw: string | number | null | undefined): number | null {
  if (raw === null || raw === undefined) return null
  const text = typeof raw === 'number' ? String(raw) : raw.trim()
  if (text === '') return null
  const n = typeof raw === 'number' ? raw : parseFloat(text)
  if (!Number.isFinite(n)) return null
  const clamped = Math.min(10, Math.max(0, n))
  return Math.round(clamped * 10) / 10
}

function formatRatingInput(raw: string | number | null | undefined, treatZeroAsEmpty = false): string {
  const n = normalizeRatingNumber(raw)
  if (n === null || (treatZeroAsEmpty && n === 0)) return ''
  return String(n)
}

function baseNameOfPath(p?: string): string {
  if (!p) return ''
  const parts = p.split(/[/\\]/)
  return parts[parts.length - 1] || p
}

function deriveSearchStem(sourcePath?: string, kind?: string, fallbackTitle?: string): string {
  if (kind === 'local' && sourcePath) {
    const base = baseNameOfPath(sourcePath)
    const dot = base.lastIndexOf('.')
    if (dot > 0) return base.slice(0, dot)
    if (base) return base
  }
  return fallbackTitle || ''
}

function escapeXml(raw: string): string {
  return raw
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;')
    .replace(/'/g, '&#39;')
}

function buildLiveNFOXml(params: {
  root: string
  title: string
  originalTitle: string
  sortTitle: string
  overview: string
  year: string
  premiereDate: string
  runtimeMinutes: string
  communityRating: string
  officialRating: string
  tmdbId: string
  doubanId: string
  imdbId: string
  genres: string[]
  studios: string[]
  tags: string[]
  seasonNum: string
  episodeNum: string
  actors: ActorDraft[]
}): string {
  const root = params.root || 'movie'
  const lines: string[] = ['<?xml version="1.0" encoding="UTF-8"?>', `<${root}>`]
  const pushTag = (tag: string, val: string, allowEmpty = false) => {
    const trimmed = val.trim()
    if (!trimmed && !allowEmpty) return
    lines.push(`  <${tag}>${escapeXml(trimmed)}</${tag}>`)
  }

  pushTag('title', params.title, true)
  pushTag('originaltitle', params.originalTitle)
  pushTag('sorttitle', params.sortTitle)
  pushTag('plot', params.overview)
  if (params.year && parseInt(params.year, 10) > 0) pushTag('year', String(parseInt(params.year, 10)))
  pushTag('premiered', params.premiereDate)
  if (params.runtimeMinutes && parseInt(params.runtimeMinutes, 10) > 0) {
    pushTag('runtime', String(parseInt(params.runtimeMinutes, 10)))
  }
  const normalizedRating = normalizeRatingNumber(params.communityRating)
  if (normalizedRating !== null && normalizedRating > 0) {
    pushTag('rating', String(normalizedRating))
  }
  pushTag('mpaa', params.officialRating)
  pushTag('tmdbid', params.tmdbId)
  pushTag('doubanid', params.doubanId)
  pushTag('imdbid', params.imdbId)
  for (const g of params.genres) pushTag('genre', g)
  for (const s of params.studios) pushTag('studio', s)
  for (const t of params.tags) pushTag('tag', t)
  if (params.seasonNum && parseInt(params.seasonNum, 10) > 0) pushTag('season', String(parseInt(params.seasonNum, 10)))
  if (params.episodeNum && parseInt(params.episodeNum, 10) > 0) pushTag('episode', String(parseInt(params.episodeNum, 10)))
  params.actors.forEach((a, idx) => {
    const name = a.name.trim()
    if (!name) return
    lines.push('  <actor>')
    lines.push(`    <name>${escapeXml(name)}</name>`)
    if (a.character.trim()) lines.push(`    <role>${escapeXml(a.character.trim())}</role>`)
    if (a.thumb.trim()) lines.push(`    <thumb>${escapeXml(a.thumb.trim())}</thumb>`)
    const ord = a.order > 0 ? a.order : idx
    if (ord > 0) lines.push(`    <order>${ord}</order>`)
    lines.push('  </actor>')
  })
  lines.push(`</${root}>`)
  return lines.join('\n')
}

export default function MediaDetail({ currentUser, itemId, onBack, onPlayItem, onSelectItem, refreshNonce = 0, backLabel = '← 返回媒体库' }: Props) {
  const canManageLibraries = hasUserPerm(currentUser, 'admin.libraries')
  const [item, setItem] = useState<any>(null)
  const [title, setTitle] = useState('')
  const [originalTitle, setOriginalTitle] = useState('')
  const [sortTitle, setSortTitle] = useState('')
  const [overview, setOverview] = useState('')
  const [year, setYear] = useState('')
  const [premiereDate, setPremiereDate] = useState('')
  const [runtimeMinutes, setRuntimeMinutes] = useState('')
  const [communityRating, setCommunityRating] = useState('')
  const [officialRating, setOfficialRating] = useState('')
  const [seasonNum, setSeasonNum] = useState('')
  const [episodeNum, setEpisodeNum] = useState('')
  const [tmdbId, setTmdbId] = useState('')
  const [doubanId, setDoubanId] = useState('')
  const [imdbId, setImdbId] = useState('')
  const [genresText, setGenresText] = useState('')
  const [studiosText, setStudiosText] = useState('')
  const [tagsText, setTagsText] = useState('')
  const [actors, setActors] = useState<ActorDraft[]>([])
  const [lockedFields, setLockedFields] = useState<string[]>([])
  const [lockEdited, setLockEdited] = useState(true)
  const [writeNFO, setWriteNFO] = useState(true)
  const [saving, setSaving] = useState(false)

  const [nfoModalOpen, setNfoModalOpen] = useState(false)
  const [nfoModalTab, setNfoModalTab] = useState<'edit' | 'live' | 'disk'>('edit')
  const [scrapeModalOpen, setScrapeModalOpen] = useState(false)
  const [searchQ, setSearchQ] = useState('')
  const [searchProvider, setSearchProvider] = useState('auto')
  const [cands, setCands] = useState<any[]>([])
  const [searching, setSearching] = useState(false)
  const [hasSearched, setHasSearched] = useState(false)
  const [scrapingKey, setScrapingKey] = useState('')

  const [subModalOpen, setSubModalOpen] = useState(false)
  const [subQuery, setSubQuery] = useState('')
  const [subProvider, setSubProvider] = useState('auto')
  const [subLang, setSubLang] = useState('zh')
  const [subSourceId, setSubSourceId] = useState('')
  const [subResults, setSubResults] = useState<any[]>([])
  const [subWarnings, setSubWarnings] = useState<string[]>([])
  const [subHasLocal, setSubHasLocal] = useState(false)
  const [subSearching, setSubSearching] = useState(false)
  const [subHasSearched, setSubHasSearched] = useState(false)
  const [subDownloadingKey, setSubDownloadingKey] = useState('')
  const [subMatchedUrls, setSubMatchedUrls] = useState<Record<string, boolean>>({})
  const [subDeletingId, setSubDeletingId] = useState('')

  const [probing, setProbing] = useState(false)
  const [thumbGenerating, setThumbGenerating] = useState<'preview' | 'chapter' | ''>('')
  const [deleteOpen, setDeleteOpen] = useState(false)
  const [deleteFolder, setDeleteFolder] = useState(false)
  const [deleting, setDeleting] = useState(false)
  const [activeSeasonNum, setActiveSeasonNum] = useState<number>(1)
  const [workSources, setWorkSources] = useState<WorkSource[]>([])
  const [selectedSourceId, setSelectedSourceId] = useState('')
  const [isFavorite, setIsFavorite] = useState(false)
  const [favBusy, setFavBusy] = useState(false)
  const [adminMenuOpen, setAdminMenuOpen] = useState(false)
  const [adminDrawerOpen, setAdminDrawerOpen] = useState(false)
  const [err, setErr] = useState('')
  const loadAbortRef = useRef<AbortController | null>(null)
  const adminMenuRef = useRef<HTMLDivElement | null>(null)
  const titleRef = useRef<HTMLHeadingElement | null>(null)
  const toast = useToast()

  const applyItemState = (d: any) => {
    setItem(d)
    setTitle(d.title || '')
    setOriginalTitle(d.original_title || '')
    setSortTitle(d.sort_title || '')
    setOverview(d.overview || '')
    setYear(d.year ? String(d.year) : '')
    setPremiereDate(d.premiere_date || '')
    setRuntimeMinutes(d.runtime_minutes ? String(d.runtime_minutes) : '')
    setCommunityRating(formatRatingInput(d.community_rating, true))
    setOfficialRating(d.official_rating || '')
    setSeasonNum(d.season_number ? String(d.season_number) : '')
    setEpisodeNum(d.episode_number ? String(d.episode_number) : '')
    setTmdbId(d.tmdb_id || '')
    setDoubanId(d.douban_id || '')
    setImdbId(d.imdb_id || '')
    setGenresText(joinTagInput(d.genres))
    setStudiosText(joinTagInput(d.studios))
    setTagsText(joinTagInput(d.tags))
    setActors(
      Array.isArray(d.actors)
        ? d.actors.map((a: any, idx: number) => ({
            name: a.name || '',
            character: a.character || '',
            thumb: a.thumb || '',
            order: typeof a.order === 'number' ? a.order : idx,
          }))
        : []
    )
    setLockedFields(Array.isArray(d.locked_fields) ? d.locked_fields : [])
    setSearchQ(d.title || '')
    if (Array.isArray(d.seasons) && d.seasons.length > 0) {
      const resSeason = d.resume_episode?.season_number
      setActiveSeasonNum(typeof resSeason === 'number' ? resSeason : d.seasons[0].season_number)
    }
    setIsFavorite(Boolean(d.user_data?.is_favorite))
    setErr('')
  }

  const load = async () => {
    loadAbortRef.current?.abort()
    const controller = new AbortController()
    loadAbortRef.current = controller
    try {
      const d = await api(`/api/v1/items/${itemId}`, { signal: controller.signal })
      if (controller.signal.aborted) return
      applyItemState(d)
      if (d?.work_id) {
        getWorkDetail(d.work_id, controller.signal)
          .then((wd) => {
            if (!controller.signal.aborted) {
              setWorkSources(Array.isArray(wd?.sources) ? wd.sources : [])
            }
          })
          .catch(() => {
            if (!controller.signal.aborted) setWorkSources([])
          })
      } else {
        setWorkSources([])
      }
    } catch (e: any) {
      if (isAbortError(e)) return
      setErr(e.message)
    }
  }

  useEffect(() => {
    setCands([])
    setHasSearched(false)
    setSearching(false)
    setScrapingKey('')
    setSubResults([])
    setSubWarnings([])
    setSubHasSearched(false)
    setSubSearching(false)
    setSubDownloadingKey('')
    setSubMatchedUrls({})
    setSubDeletingId('')
    setNfoModalOpen(false)
    setScrapeModalOpen(false)
    setSubModalOpen(false)
    setAdminMenuOpen(false)
    setAdminDrawerOpen(false)
    setWorkSources([])
    setSelectedSourceId('')
    load()
    return () => loadAbortRef.current?.abort()
  }, [itemId, refreshNonce])

  // Focus detail H1 when item finishes loading for accessible View Transition routing
  useEffect(() => {
    if (!item?.id) return
    const raf = window.requestAnimationFrame(() => {
      titleRef.current?.focus({ preventScroll: true })
    })
    return () => window.cancelAnimationFrame(raf)
  }, [item?.id])

  // Close admin overflow popover on outside click / Escape
  useEffect(() => {
    if (!adminMenuOpen) return
    const onDown = (e: MouseEvent) => {
      if (adminMenuRef.current && !adminMenuRef.current.contains(e.target as Node)) {
        setAdminMenuOpen(false)
      }
    }
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') setAdminMenuOpen(false)
    }
    document.addEventListener('mousedown', onDown)
    window.addEventListener('keydown', onKey)
    return () => {
      document.removeEventListener('mousedown', onDown)
      window.removeEventListener('keydown', onKey)
    }
  }, [adminMenuOpen])

  const parsedGenres = useMemo(() => splitTagInput(genresText), [genresText])
  const parsedStudios = useMemo(() => splitTagInput(studiosText), [studiosText])
  const parsedTags = useMemo(() => splitTagInput(tagsText), [tagsText])

  const playableSourceOptions = useMemo<NormalizedSourceOption[]>(() => {
    const seen = new Set<string>()
    const out: NormalizedSourceOption[] = []
    for (const s of workSources) {
      if (!s?.id || s.health_state === 'unavailable' || seen.has(s.id)) continue
      seen.add(s.id)
      out.push(normalizeSourceOption(s))
    }
    const itemSources = Array.isArray(item?.sources) ? item.sources : []
    for (const s of itemSources) {
      if (!s?.id || s.missing || s.health_state === 'unavailable' || seen.has(s.id)) continue
      seen.add(s.id)
      out.push(normalizeSourceOption(s))
    }
    return out
  }, [workSources, item?.sources])

  useEffect(() => {
    if (playableSourceOptions.length === 0) {
      if (selectedSourceId) setSelectedSourceId('')
      return
    }
    if (!selectedSourceId || !playableSourceOptions.some((s) => s.id === selectedSourceId)) {
      setSelectedSourceId(playableSourceOptions[0].id)
    }
  }, [playableSourceOptions, selectedSourceId])

  const liveNFOXml = useMemo(
    () =>
      buildLiveNFOXml({
        root: item?.nfo_root || (item?.type === 'Series' ? 'tvshow' : item?.type === 'Episode' ? 'episodedetails' : 'movie'),
        title,
        originalTitle,
        sortTitle,
        overview,
        year,
        premiereDate,
        runtimeMinutes,
        communityRating,
        officialRating,
        tmdbId,
        doubanId,
        imdbId,
        genres: parsedGenres,
        studios: parsedStudios,
        tags: parsedTags,
        seasonNum,
        episodeNum,
        actors,
      }),
    [
      item?.nfo_root,
      item?.type,
      title,
      originalTitle,
      sortTitle,
      overview,
      year,
      premiereDate,
      runtimeMinutes,
      communityRating,
      officialRating,
      tmdbId,
      doubanId,
      imdbId,
      parsedGenres,
      parsedStudios,
      parsedTags,
      seasonNum,
      episodeNum,
      actors,
    ]
  )

  const saveEdit = async (e: React.FormEvent) => {
    e.preventDefault()
    setSaving(true)
    try {
      const parsedYear = year.trim() === '' ? 0 : parseInt(year.trim(), 10)
      const parsedRuntime = runtimeMinutes.trim() === '' ? 0 : parseInt(runtimeMinutes.trim(), 10)
      const normalizedRating = normalizeRatingNumber(communityRating)
      const formattedRating = normalizedRating === null || normalizedRating === 0 ? '' : String(normalizedRating)
      if (formattedRating !== communityRating) {
        setCommunityRating(formattedRating)
      }
      const payload: Record<string, any> = {
        title,
        original_title: originalTitle,
        sort_title: sortTitle,
        overview,
        year: Number.isNaN(parsedYear) ? 0 : parsedYear,
        premiere_date: premiereDate,
        runtime_minutes: Number.isNaN(parsedRuntime) ? 0 : parsedRuntime,
        community_rating: normalizedRating ?? 0,
        official_rating: officialRating,
        tmdb_id: tmdbId,
        douban_id: doubanId,
        imdb_id: imdbId,
        genres: parsedGenres,
        studios: parsedStudios,
        tags: parsedTags,
        actors: actors
          .filter((a) => a.name.trim() !== '')
          .map((a, idx) => ({
            name: a.name.trim(),
            character: a.character.trim(),
            thumb: a.thumb.trim(),
            order: idx,
          })),
        locked_fields: lockedFields,
        lock_edited: lockEdited,
        write_nfo: writeNFO,
      }
      if (item?.type !== 'Movie' && item?.type !== 'Video') {
        payload.season_number = seasonNum.trim() === '' ? 0 : parseInt(seasonNum.trim(), 10) || 0
      }
      if (item?.type === 'Episode') {
        payload.episode_number = episodeNum.trim() === '' ? 0 : parseInt(episodeNum.trim(), 10) || 0
      }

      await api(`/api/v1/items/${itemId}`, {
        method: 'PATCH',
        body: JSON.stringify(payload),
      })
      toast.ok(writeNFO ? '已保存并写入 NFO' : '已保存')
      load()
    } catch (e: any) {
      toast.err(e.message)
    } finally {
      setSaving(false)
    }
  }

  const clearLockedFields = async () => {
    try {
      await api(`/api/v1/items/${itemId}`, {
        method: 'PATCH',
        body: JSON.stringify({ locked_fields: [], lock_edited: false, write_nfo: false }),
      })
      setLockedFields([])
      toast.ok('已清空锁定字段')
      load()
    } catch (e: any) {
      toast.err(e.message)
    }
  }

  const isScraping = scrapingKey !== ''
  const scrapeBusy = searching || isScraping

  const doSearch = async () => {
    const q = searchQ.trim()
    if (!q) {
      toast.err('请输入搜索关键词')
      return
    }
    if (scrapeBusy) return
    setSearching(true)
    setHasSearched(true)
    try {
      const mtype = item?.type === 'Series' || item?.type === 'Episode' ? 'tv' : 'movie'
      const res = await api(`/api/v1/scrape/search?q=${encodeURIComponent(q)}&type=${mtype}&provider=${encodeURIComponent(searchProvider)}`)
      setCands(res || [])
    } catch (e: any) {
      toast.err(e.message)
    } finally {
      setSearching(false)
    }
  }

  const bindAndScrape = async (externalId: string, provider = '') => {
    if (scrapeBusy) return
    const key = externalId ? `${provider || 'auto'}:${externalId}` : 'current'
    setScrapingKey(key)
    try {
      await api(`/api/v1/items/${itemId}/scrape`, {
        method: 'POST',
        body: JSON.stringify({ external_id: externalId, provider, force_remote: true, overwrite_locked: false })
      })
      toast.ok('刮削完成')
      await load()
      setScrapeModalOpen(false)
    } catch (e: any) {
      toast.err(e.message)
    } finally {
      setScrapingKey('')
    }
  }

  const subBusy = subSearching || subDownloadingKey !== ''

  const searchSubtitles = async (
    qOverride?: string,
    srcOverride?: string,
    provOverride?: string,
    langOverride?: string
  ) => {
    if (subBusy) return
    const q = (qOverride !== undefined ? qOverride : subQuery).trim()
    const prov = provOverride ?? subProvider
    const lang = langOverride ?? subLang
    const srcId = srcOverride !== undefined ? srcOverride : subSourceId
    setSubSearching(true)
    setSubHasSearched(true)
    try {
      const qs = new URLSearchParams({
        q,
        provider: prov,
        lang,
      })
      if (srcId) qs.set('source_id', srcId)
      const res = await api(`/api/v1/items/${itemId}/subtitles/search?${qs.toString()}`)
      setSubResults(Array.isArray(res?.results) ? res.results : [])
      setSubWarnings(Array.isArray(res?.warnings) ? res.warnings : [])
      setSubHasLocal(Boolean(res?.has_local_file))
      if (typeof res?.query === 'string' && res.query && !q) {
        setSubQuery(res.query)
      }
    } catch (e: any) {
      toast.err(e.message)
    } finally {
      setSubSearching(false)
    }
  }

  const openSubModal = () => {
    const sources: any[] = Array.isArray(item?.sources) ? item.sources : []
    const primary = sources.find((s) => s.kind === 'local') || sources[0]
    const defaultQ = deriveSearchStem(primary?.file_path, primary?.kind, item?.title)
    const defaultSrcId = primary?.id || ''
    setSubQuery(defaultQ)
    setSubSourceId(defaultSrcId)
    setSubWarnings([])
    setSubResults([])
    setSubMatchedUrls({})
    setSubModalOpen(true)
    searchSubtitles(defaultQ, defaultSrcId, subProvider, subLang)
  }

  const downloadSubtitle = async (cand: any) => {
    if (subBusy || !cand?.url) return
    const key = cand.id || cand.url
    setSubDownloadingKey(key)
    try {
      const res = await api(`/api/v1/items/${itemId}/subtitles/download`, {
        method: 'POST',
        body: JSON.stringify({
          url: cand.url,
          ext: cand.ext,
          language: cand.language || 'zh',
          source_id: subSourceId,
        }),
      })
      setSubMatchedUrls((prev) => ({ ...prev, [cand.url]: true }))
      toast.ok(`已下载字幕：${res?.file_name || cand.name}`)
      await load()
    } catch (e: any) {
      toast.err(e.message)
    } finally {
      setSubDownloadingKey('')
    }
  }

  const deleteSubtitle = async (sub: any) => {
    if (!sub?.id || subDeletingId) return
    setSubDeletingId(sub.id)
    try {
      await api(`/api/v1/items/${itemId}/subtitles/${encodeURIComponent(sub.id)}`, {
        method: 'DELETE',
      })
      toast.ok('已删除外挂字幕')
      await load()
    } catch (e: any) {
      toast.err(e.message)
    } finally {
      setSubDeletingId('')
    }
  }

  const generateThumbnails = async (kind: 'preview' | 'chapter') => {
    if (thumbGenerating) return
    setThumbGenerating(kind)
    try {
      const list = await api(`/api/v1/items/${itemId}/thumbnails`, {
        method: 'POST',
        body: JSON.stringify({ kind, interval_sec: kind === 'chapter' ? 300 : 10 })
      })
      toast.ok(`已生成 ${Array.isArray(list) ? list.length : 0} 张${kind === 'chapter' ? '章节' : '预览'}缩略图`)
      await load()
    } catch (e: any) {
      toast.err(e.message)
    } finally {
      setThumbGenerating('')
    }
  }

  const reprobeItem = async () => {
    if (probing) return
    setProbing(true)
    try {
      const res = await api(`/api/v1/items/${itemId}/probe`, { method: 'POST' })
      toast.ok(`探测完成（${res.probed ?? 0} 个片源）`)
      await load()
    } catch (e: any) {
      toast.err(e.message)
    } finally {
      setProbing(false)
    }
  }

  const copyXml = async () => {
    const content = nfoModalTab === 'disk' ? (item?.nfo_disk_xml || '') : liveNFOXml
    if (!content) {
      toast.err('暂无可复制内容')
      return
    }
    try {
      await navigator.clipboard.writeText(content)
      toast.ok('已复制 NFO XML 到剪贴板')
    } catch {
      toast.err('复制失败，请手动选中复制')
    }
  }

  const confirmDeleteMedia = async () => {
    setDeleting(true)
    try {
      await api(`/api/v1/items/${itemId}?delete_files=true&delete_folder=${deleteFolder}`, {
        method: 'DELETE'
      })
      toast.ok('已删除')
      setDeleteOpen(false)
      onBack(item?.library_id || '')
    } catch (e: any) {
      toast.err(e.message)
      setDeleting(false)
    }
  }

  const favTarget = useMemo(() => {
    if (!item) return null
    const mediaType = item.type === 'Series' || item.type === 'Episode' ? 'tv' : 'movie'
    if (item.tmdb_id) {
      return {
        provider: 'tmdb',
        external_id: String(item.tmdb_id),
        media_type: mediaType,
        canonical_key: `tmdb:${mediaType}:${item.tmdb_id}`
      }
    }
    if (item.douban_id) {
      return {
        provider: 'douban',
        external_id: String(item.douban_id),
        media_type: mediaType,
        canonical_key: `douban:${mediaType}:${item.douban_id}`
      }
    }
    return null
  }, [item])

  const toggleFavorite = async () => {
    if (!favTarget || favBusy || !item) return
    setFavBusy(true)
    try {
      if (isFavorite) {
        await api(`/api/v1/discover/favorites?canonical_key=${encodeURIComponent(favTarget.canonical_key)}`, {
          method: 'DELETE'
        })
        setIsFavorite(false)
        toast.ok('已取消收藏')
      } else {
        await api('/api/v1/discover/favorites', {
          method: 'POST',
          body: JSON.stringify({
            provider: favTarget.provider,
            external_id: favTarget.external_id,
            media_type: favTarget.media_type,
            title: item.title,
            original_title: item.original_title || '',
            year: item.year || 0,
            overview: item.overview || '',
            rating: Number(item.community_rating || 0)
          })
        })
        setIsFavorite(true)
        toast.ok('已加入收藏')
      }
    } catch (e: any) {
      toast.err(e?.message || '操作失败')
    } finally {
      setFavBusy(false)
    }
  }

  if (!item) return err ? <div className="card"><div className="alert err">{err}</div></div> : <SkeletonCard />

  const showSeason = item.type !== 'Movie' && item.type !== 'Video'
  const showEpisode = item.type === 'Episode'
  const seriesSeasons: any[] = Array.isArray(item.seasons) ? item.seasons : []
  const isSeriesPlayable = item.type === 'Series' && seriesSeasons.some((s: any) => Array.isArray(s.episodes) && s.episodes.length > 0)
  const isSinglePlayable = item.type !== 'Series' && !item.missing && Array.isArray(item.sources) && item.sources.some((s: any) => !s.missing)
  const canPlay = Boolean(onPlayItem) && !item.missing && (isSeriesPlayable || isSinglePlayable)
  const playTargetId = item.type === 'Series' ? (item.resume_episode?.id || item.id) : item.id
  const resumePosSec = item.type === 'Series' ? Number(item.resume_episode?.position_sec || 0) : Number(item.user_data?.position_sec || 0)
  const hasResumableProgress = resumePosSec >= 5
  const displayedXml = nfoModalTab === 'disk' ? item.nfo_disk_xml : liveNFOXml
  const itemActors: any[] = Array.isArray(item.actors) ? item.actors : []
  const previewThumbs = (item.thumbnails || []).filter((t: any) => t.kind === 'preview').length
  const chapterThumbs = (item.thumbnails || []).filter((t: any) => t.kind === 'chapter').length
  const backdropBase = `/Items/${encodeURIComponent(itemId)}/Images/Backdrop`
  const pageBgUrl = item.has_backdrop
    ? `${backdropBase}?maxWidth=1920`
    : item.has_poster
      ? `/Items/${encodeURIComponent(itemId)}/Images/Primary?maxWidth=720`
      : ''
  const pageBgSrcSet = item.has_backdrop
    ? `${backdropBase}?maxWidth=1280 1280w, ${backdropBase}?maxWidth=1920 1920w, ${backdropBase}?maxWidth=2560 2560w`
    : undefined
  const isPosterFallback = !item.has_backdrop && Boolean(item.has_poster)
  const genreText = Array.isArray(item.genres) ? item.genres.slice(0, 3).join(' / ') : ''
  const ratingVal = Number(item.community_rating || 0)
  const activeSeasonEpisodes: any[] =
    seriesSeasons.find((s: any) => s.season_number === activeSeasonNum)?.episodes ||
    seriesSeasons[0]?.episodes ||
    []
  const hasViewerFacts =
    (Array.isArray(item.studios) && item.studios.length > 0) ||
    Boolean(item.premiere_date) ||
    (Array.isArray(item.tags) && item.tags.length > 0)

  return (
    <div className="cinema-detail-page">
      {/* 全宽出血沉浸式剧照 Hero */}
      <section className="cinema-detail-hero" aria-label={item.title}>
        <div className="cinema-hero-media" aria-hidden="true">
          {pageBgUrl && (
            <img
              src={pageBgUrl}
              srcSet={pageBgSrcSet}
              sizes={item.has_backdrop ? '100vw' : undefined}
              alt=""
              width={1920}
              height={1080}
              decoding="async"
              fetchPriority="high"
              className={`cinema-hero-img${isPosterFallback ? ' is-poster-fallback' : ''}`}
            />
          )}
        </div>

        <div className="cinema-detail-hero-inner">
          <div className="cinema-detail-poster-wrap" style={{ viewTransitionName: 'cinema-poster' }}>
            {item.has_poster ? (
              <img
                src={`/Items/${encodeURIComponent(itemId)}/Images/Primary?maxWidth=480`}
                alt={item.title}
                width={300}
                height={450}
                decoding="async"
                className="cinema-detail-poster-img"
              />
            ) : (
              <div className="cinema-poster-placeholder">
                <IconLibrary size={28} />
                <span>{item.title}</span>
              </div>
            )}
          </div>

          <div className="cinema-detail-info">
            <div className="cinema-detail-top-row">
              <div style={{ minWidth: 0 }}>
                <h1 ref={titleRef} className="cinema-hero-title" tabIndex={-1}>
                  {item.title}
                </h1>
                {item.original_title && item.original_title !== item.title && (
                  <div className="cinema-detail-orig">{item.original_title}</div>
                )}
              </div>

              {canManageLibraries && (
                <div ref={adminMenuRef} className="cinema-admin-wrap">
                  <button
                    type="button"
                    className="cinema-overflow-btn on-hero"
                    aria-label="管理操作"
                    aria-expanded={adminMenuOpen}
                    aria-haspopup="true"
                    onClick={() => setAdminMenuOpen((v) => !v)}
                  >
                    <IconMore size={18} />
                  </button>
                  {adminMenuOpen && (
                    <div className="cinema-admin-menu" role="menu" aria-label="管理员操作">
                      <button
                        type="button"
                        className="cinema-menu-item"
                        onClick={() => {
                          setAdminMenuOpen(false)
                          setScrapeModalOpen(true)
                        }}
                      >
                        重新刮削
                      </button>
                      <button
                        type="button"
                        className="cinema-menu-item"
                        onClick={() => {
                          setAdminMenuOpen(false)
                          setNfoModalTab('edit')
                          setNfoModalOpen(true)
                        }}
                      >
                        编辑元数据 / NFO
                      </button>
                      <button
                        type="button"
                        className="cinema-menu-item"
                        disabled={probing}
                        onClick={() => {
                          setAdminMenuOpen(false)
                          reprobeItem()
                        }}
                      >
                        {probing ? '探测中…' : '重新探测媒体流'}
                      </button>
                      <button
                        type="button"
                        className="cinema-menu-item"
                        onClick={() => {
                          setAdminMenuOpen(false)
                          setAdminDrawerOpen(true)
                        }}
                      >
                        文件、字幕与缩略图…
                      </button>
                      <div className="cinema-admin-menu-sep" />
                      <button
                        type="button"
                        className="cinema-menu-item danger"
                        onClick={() => {
                          setAdminMenuOpen(false)
                          setDeleteFolder(false)
                          setDeleteOpen(true)
                        }}
                      >
                        删除媒体
                      </button>
                    </div>
                  )}
                </div>
              )}
            </div>

            <div className="cinema-hero-meta">
              {item.year ? <span>{item.year}</span> : null}
              {genreText ? <span>{genreText}</span> : null}
              {Number.isFinite(ratingVal) && ratingVal > 0 ? (
                <span className="cinema-rating-val">
                  <StarIcon />
                  <span>{ratingVal.toFixed(1)}</span>
                </span>
              ) : null}
              {item.runtime_minutes ? <span>{item.runtime_minutes} 分钟</span> : null}
              {item.official_rating ? <span>{item.official_rating}</span> : null}
              {showSeason && item.season_number ? <span>第 {item.season_number} 季</span> : null}
              {showEpisode && item.episode_number ? <span>第 {item.episode_number} 集</span> : null}
              {playableSourceOptions.length === 1 && (
                <span className="cinema-source-filament">
                  {formatSourceFilament(playableSourceOptions[0])}
                </span>
              )}
            </div>

            {item.overview && <p className="cinema-detail-plot">{item.overview}</p>}

            {/* 主操作行：立即播放 / 继续播放 + 从头播放 + 收藏 */}
            <div className="cinema-hero-actions" style={{ marginTop: 4 }}>
              {canPlay && (
                <button
                  type="button"
                  className="cinema-hero-cta"
                  onClick={() =>
                    onPlayItem?.(
                      playTargetId,
                      item.type !== 'Series' && selectedSourceId ? { sourceId: selectedSourceId } : undefined
                    )
                  }
                >
                  <IconPlayTriangle size={16} />
                  <span>{hasResumableProgress ? `继续播放 ${formatTime(resumePosSec)}` : '立即播放'}</span>
                </button>
              )}

              {canPlay && hasResumableProgress && (
                <button
                  type="button"
                  className="cinema-hero-secondary"
                  onClick={() =>
                    onPlayItem?.(playTargetId, {
                      startFromZero: true,
                      ...(item.type !== 'Series' && selectedSourceId ? { sourceId: selectedSourceId } : {})
                    })
                  }
                >
                  从头播放
                </button>
              )}

              {favTarget && (
                <button
                  type="button"
                  className="cinema-hero-secondary"
                  aria-pressed={isFavorite}
                  disabled={favBusy}
                  onClick={toggleFavorite}
                >
                  <IconHeart size={16} filled={isFavorite} />
                  <span>{isFavorite ? '已收藏' : '收藏'}</span>
                </button>
              )}
            </div>

            {/* 多源内联切换（Hybrid Source Filament） */}
            {item.type !== 'Series' && playableSourceOptions.length > 1 && (
              <div className="cinema-version-bar" role="radiogroup" aria-label="切换片源版本">
                {playableSourceOptions.map((src) => {
                  const active = selectedSourceId === src.id
                  return (
                    <button
                      key={src.id}
                      type="button"
                      role="radio"
                      aria-checked={active}
                      className={`cinema-version-chip${active ? ' is-active' : ''}`}
                      onClick={() => setSelectedSourceId(src.id)}
                    >
                      <span className="cinema-version-origin">{src.originLabel}</span>
                      {src.specLabel && src.specLabel.toLowerCase() !== src.originLabel.toLowerCase() ? (
                        <span>{src.specLabel}</span>
                      ) : null}
                      {src.sizeBytes ? (
                        <span style={{ opacity: 0.7 }}>{formatBytes(src.sizeBytes)}</span>
                      ) : null}
                    </button>
                  )
                })}
              </div>
            )}
          </div>
        </div>
      </section>

      <div className="cinema-section-stack">
        {/* 分季选集 16:9 横轨 */}
        {item.type === 'Series' && seriesSeasons.length > 0 && (
          <CinemaRail
            title="分季选集"
            actions={
              <div className="cinema-pill-row" role="tablist" aria-label="选择季数">
                {seriesSeasons.map((s: any) => {
                  const isAct = activeSeasonNum === s.season_number
                  return (
                    <button
                      key={s.season_number}
                      type="button"
                      role="tab"
                      aria-selected={isAct}
                      className={`cinema-pill${isAct ? ' is-active' : ''}`}
                      onClick={() => setActiveSeasonNum(s.season_number)}
                    >
                      第 {s.season_number} 季
                    </button>
                  )
                })}
              </div>
            }
          >
            {activeSeasonEpisodes.map((ep: any) => {
              const durSec = Number(ep.runtime_ticks || 0) / 10_000_000
              const posSec = Number(ep.position_sec || 0)
              const pct = durSec > 0 && posSec > 0 ? Math.min(100, Math.round((posSec / durSec) * 100)) : 0
              const thumbUrl = ep.has_poster
                ? `/Items/${encodeURIComponent(ep.id)}/Images/Primary?maxWidth=480`
                : ''
              return (
                <CinemaPosterCard
                  key={ep.id}
                  title={`第 ${ep.episode_number} 集 · ${ep.title}`}
                  subtitle={ep.runtime_minutes ? `${ep.runtime_minutes} 分钟` : undefined}
                  imageUrl={thumbUrl}
                  variant="resume"
                  inRail
                  badgeText={ep.played ? '已看' : undefined}
                  badgeTone={ep.played ? 'ok' : 'default'}
                  progressPct={pct}
                  onOpen={() => (onPlayItem ? onPlayItem(ep.id) : onSelectItem?.(ep.id))}
                  onPlay={onPlayItem ? () => onPlayItem(ep.id) : undefined}
                />
              )
            })}
          </CinemaRail>
        )}

        {/* 演职员横轨 */}
        {itemActors.length > 0 && (
          <CinemaRail title="演职员" belowFold>
            {itemActors.slice(0, 18).map((a: any, idx: number) => (
              <div key={`${a.name}-${idx}`} className="cinema-cast-card">
                <div className="cinema-cast-avatar" aria-hidden="true">
                  {a.thumb ? (
                    <img
                      src={a.thumb}
                      alt=""
                      width={84}
                      height={84}
                      loading="lazy"
                      decoding="async"
                      onError={(e) => {
                        e.currentTarget.style.display = 'none'
                      }}
                    />
                  ) : (
                    <span>{(a.name || '?').trim().charAt(0)}</span>
                  )}
                </div>
                <div className="cinema-cast-name" title={a.name}>
                  {a.name}
                </div>
                {a.character && (
                  <div className="cinema-cast-role" title={a.character}>
                    {a.character}
                  </div>
                )}
              </div>
            ))}
          </CinemaRail>
        )}

        {/* 简洁发行信息 */}
        {hasViewerFacts && (
          <div className="cinema-facts-strip">
            {item.premiere_date && (
              <div className="cinema-fact-item">
                <span className="cinema-fact-label">上映日期</span>
                <span className="cinema-fact-value">{item.premiere_date}</span>
              </div>
            )}
            {Array.isArray(item.studios) && item.studios.length > 0 && (
              <div className="cinema-fact-item">
                <span className="cinema-fact-label">制片厂</span>
                <span className="cinema-fact-value">{item.studios.join(' / ')}</span>
              </div>
            )}
            {Array.isArray(item.tags) && item.tags.length > 0 && (
              <div className="cinema-fact-item">
                <span className="cinema-fact-label">标签</span>
                <span className="cinema-fact-value">{item.tags.join(' / ')}</span>
              </div>
            )}
          </div>
        )}
      </div>

      {/* 管理员专属：媒体文件、探测、字幕与缩略图弹窗 */}
      {canManageLibraries && (
        <Modal
          open={adminDrawerOpen}
          title="文件、字幕与缩略图"
          subtitle={item.title}
          width="min(880px, 100%)"
          onClose={() => setAdminDrawerOpen(false)}
        >
          <div style={{ display: 'flex', flexDirection: 'column', gap: 16 }}>
            <div className="row" style={{ gap: 8, flexWrap: 'wrap' }}>
              <span className="tag">{mediaTypeLabel(item.type)}</span>
              {item.scrape_status !== 'completed' && (
                <span className={`tag ${item.scrape_status === 'failed' ? 'err' : 'warn'}`}>
                  {scrapeStatusLabel(item.scrape_status)}
                </span>
              )}
              {!item.nfo_exists && <span className="tag warn">无 NFO</span>}
              {item.tmdb_id && <span className="tag">TMDB: <code>{item.tmdb_id}</code></span>}
              {item.douban_id && <span className="tag ok">豆瓣: <code>{item.douban_id}</code></span>}
              {item.imdb_id && <span className="tag">IMDb: <code>{item.imdb_id}</code></span>}
              {lockedFields.length > 0 && <span className="tag warn">已锁 {lockedFields.length} 项</span>}
            </div>

            {(item.nfo_path || item.nfo_target_path) && (
              <div className="inset-panel" style={{ fontSize: 12 }}>
                <span className="muted">NFO 目标路径：</span>
                <code>{item.nfo_path || item.nfo_target_path}</code>
              </div>
            )}

            <div>
              <div className="row" style={{ justifyContent: 'space-between', marginBottom: 8 }}>
                <strong>媒体文件与探测信息</strong>
                <button type="button" disabled={probing} onClick={reprobeItem}>
                  <span className="btn-content">
                    {probing && <span className="spinner" aria-hidden="true" />}
                    {probing ? '探测中…' : '重新探测媒体流'}
                  </span>
                </button>
              </div>
              <div className="table-scroll">
                <table>
                  <thead>
                    <tr>
                      <th className="col-nowrap">类型</th>
                      <th className="col-path">路径</th>
                      <th className="col-nowrap">容器 / 编码</th>
                      <th className="col-nowrap">分辨率</th>
                      <th className="col-nowrap">大小</th>
                      <th className="col-nowrap">探测状态</th>
                    </tr>
                  </thead>
                  <tbody>
                    {(item.sources || []).map((s: any) => (
                      <tr key={s.id}>
                        <td data-label="类型" className="col-nowrap">{sourceKindLabel(s.kind)}</td>
                        <td data-label="路径" className="col-path"><code>{s.file_path}</code></td>
                        <td data-label="容器 / 编码" className="col-nowrap">{s.container} / {s.video_codec || '-'} / {s.audio_codec || '-'}</td>
                        <td data-label="分辨率" className="col-nowrap">{s.width ? `${s.width}x${s.height}` : '-'}</td>
                        <td data-label="大小" className="col-nowrap">{formatBytes(s.size_bytes)}</td>
                        <td data-label="探测状态" className="col-nowrap"><span className="tag">{probeStatusLabel(s.probe_status)}</span></td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            </div>

            <div className="media-aux-grid">
              <div className="inset-panel">
                <div className="row" style={{ justifyContent: 'space-between', marginBottom: 10 }}>
                  <strong>外挂字幕</strong>
                  <button type="button" className="tinted" onClick={openSubModal}>搜索字幕</button>
                </div>
                {(item.subtitles || []).length === 0 ? (
                  <div className="muted" style={{ fontSize: 13 }}>暂无外挂字幕</div>
                ) : (
                  <div className="media-sub-list">
                    {(item.subtitles || []).map((sub: any) => (
                      <div key={sub.id} className="media-sub-item">
                        <div className="media-sub-item-info">
                          <div className="media-sub-filename" title={sub.file_path}>
                            {baseNameOfPath(sub.file_path) || sub.title}
                          </div>
                          <div className="tag-group">
                            <span className="tag ok">{sub.language || 'und'}</span>
                            <span className="tag">{String(sub.codec || '').toUpperCase()}</span>
                          </div>
                        </div>
                        <button
                          type="button"
                          className="danger"
                          style={{ minHeight: 34, padding: '4px 10px' }}
                          disabled={subDeletingId !== ''}
                          onClick={() => deleteSubtitle(sub)}
                        >
                          <span className="btn-content">
                            {subDeletingId === sub.id && <span className="spinner spinner-sm" aria-hidden="true" />}
                            {subDeletingId === sub.id ? '删除中' : '删除'}
                          </span>
                        </button>
                      </div>
                    ))}
                  </div>
                )}
              </div>

              <div className="inset-panel">
                <div style={{ marginBottom: 10 }}><strong>预览与章节缩略图</strong></div>
                <div className="row" style={{ gap: 16, marginBottom: 12, fontSize: 13 }}>
                  <span>进度预览图：<strong>{previewThumbs}</strong> 张</span>
                  <span>章节缩略图：<strong>{chapterThumbs}</strong> 张</span>
                </div>
                <div className="row" style={{ gap: 8 }}>
                  <button type="button" disabled={thumbGenerating !== ''} onClick={() => generateThumbnails('preview')}>
                    <span className="btn-content">
                      {thumbGenerating === 'preview' && <span className="spinner" aria-hidden="true" />}
                      {thumbGenerating === 'preview' ? '生成中…' : '生成预览图'}
                    </span>
                  </button>
                  <button type="button" disabled={thumbGenerating !== ''} onClick={() => generateThumbnails('chapter')}>
                    <span className="btn-content">
                      {thumbGenerating === 'chapter' && <span className="spinner" aria-hidden="true" />}
                      {thumbGenerating === 'chapter' ? '生成中…' : '生成章节图'}
                    </span>
                  </button>
                </div>
              </div>
            </div>
          </div>

          <div className="modal-footer">
            <button type="button" onClick={() => setAdminDrawerOpen(false)}>关闭</button>
          </div>
        </Modal>
      )}

      <Modal
        open={nfoModalOpen}
        title="编辑 NFO"
        width="min(920px, 100%)"
        onClose={() => setNfoModalOpen(false)}
      >
        <div className="row" style={{ justifyContent: 'space-between', flexWrap: 'wrap', gap: 10 }}>
          <SegmentedControl
            options={[
              { value: 'edit', label: '编辑' },
              { value: 'live', label: 'XML 预览' },
              { value: 'disk', label: '磁盘 NFO' }
            ]}
            value={nfoModalTab}
            onChange={setNfoModalTab}
            ariaLabel="NFO 模式切换"
          />
          <div className="row" style={{ gap: 8 }}>
            {lockedFields.length > 0 && (
              <button type="button" onClick={clearLockedFields}>清空锁定 ({lockedFields.length})</button>
            )}
            {nfoModalTab !== 'edit' && (
              <button type="button" onClick={copyXml}>复制 XML</button>
            )}
          </div>
        </div>

        {nfoModalTab === 'edit' ? (
          <form onSubmit={saveEdit} className="config-fields" style={{ gap: 14 }}>
            <div>
              <div className="nfo-section-title">基础信息</div>
              <div className="nfo-form-grid">
                <label>
                  标题 *
                  <input value={title} onChange={(e) => setTitle(e.target.value)} required />
                </label>
                <label>
                  原标题
                  <input value={originalTitle} onChange={(e) => setOriginalTitle(e.target.value)} placeholder="如 Inception" />
                </label>
                <label>
                  排序标题
                  <input value={sortTitle} onChange={(e) => setSortTitle(e.target.value)} placeholder="留空默认与标题相同" />
                </label>
                <label>
                  年份
                  <input type="number" value={year} onChange={(e) => setYear(e.target.value)} placeholder="如 2010" />
                </label>
                <label>
                  首播 / 上映日期
                  <input value={premiereDate} onChange={(e) => setPremiereDate(e.target.value)} placeholder="YYYY-MM-DD" />
                </label>
                <label>
                  时长（分钟）
                  <input type="number" min={0} value={runtimeMinutes} onChange={(e) => setRuntimeMinutes(e.target.value)} placeholder="如 148" />
                </label>
                <label>
                  评分
                  <input
                    type="number"
                    step="any"
                    min={0}
                    max={10}
                    value={communityRating}
                    onChange={(e) => setCommunityRating(e.target.value)}
                    onBlur={() => setCommunityRating((prev) => formatRatingInput(prev, false))}
                    placeholder="0–10，如 8.8"
                  />
                </label>
                <label>
                  分级
                  <input value={officialRating} onChange={(e) => setOfficialRating(e.target.value)} placeholder="如 PG-13 / TV-MA" />
                </label>
                {showSeason && (
                  <label>
                    季号
                    <input type="number" min={0} value={seasonNum} onChange={(e) => setSeasonNum(e.target.value)} />
                  </label>
                )}
                {showEpisode && (
                  <label>
                    集号
                    <input type="number" min={0} value={episodeNum} onChange={(e) => setEpisodeNum(e.target.value)} />
                  </label>
                )}
              </div>
              <div style={{ marginTop: 10 }}>
                <label style={{ fontSize: 'var(--text-xs)' }}>
                  剧情简介
                  <textarea rows={3} value={overview} onChange={(e) => setOverview(e.target.value)} />
                </label>
              </div>
            </div>

            <div>
              <div className="nfo-section-title">外部标识与分类</div>
              <div className="nfo-form-grid">
                <label>
                  TMDB ID
                  <input value={tmdbId} onChange={(e) => setTmdbId(e.target.value)} placeholder="如 27205" />
                </label>
                <label>
                  豆瓣 ID
                  <input value={doubanId} onChange={(e) => setDoubanId(e.target.value)} placeholder="如 3541415" />
                </label>
                <label>
                  IMDb ID
                  <input value={imdbId} onChange={(e) => setImdbId(e.target.value)} placeholder="如 tt1375666" />
                </label>
                <label>
                  类型
                  <input value={genresText} onChange={(e) => setGenresText(e.target.value)} placeholder="逗号分隔，如：科幻, 动作" />
                </label>
                <label>
                  制片厂
                  <input value={studiosText} onChange={(e) => setStudiosText(e.target.value)} placeholder="逗号分隔，如：Warner Bros." />
                </label>
                <label>
                  标签
                  <input value={tagsText} onChange={(e) => setTagsText(e.target.value)} placeholder="逗号分隔，如：4K, HDR" />
                </label>
              </div>
            </div>

            <div>
              <div className="card-header" style={{ marginBottom: 8 }}>
                <div className="nfo-section-title" style={{ margin: 0 }}>演职员 · {actors.length}</div>
                <button
                  type="button"
                  onClick={() =>
                    setActors((prev) => [...prev, { name: '', character: '', thumb: '', order: prev.length }])
                  }
                >
                  + 添加演员
                </button>
              </div>
              {actors.length === 0 ? (
                <div className="empty-state" style={{ padding: 12 }}>暂无演职员</div>
              ) : (
                <div className="nfo-actor-list">
                  {actors.map((act, idx) => (
                    <div key={idx} className="nfo-actor-row">
                      <input
                        placeholder="姓名"
                        value={act.name}
                        onChange={(e) => {
                          const val = e.target.value
                          setActors((prev) => prev.map((x, i) => (i === idx ? { ...x, name: val } : x)))
                        }}
                      />
                      <input
                        placeholder="角色"
                        value={act.character}
                        onChange={(e) => {
                          const val = e.target.value
                          setActors((prev) => prev.map((x, i) => (i === idx ? { ...x, character: val } : x)))
                        }}
                      />
                      <input
                        placeholder="头像 URL"
                        value={act.thumb}
                        onChange={(e) => {
                          const val = e.target.value
                          setActors((prev) => prev.map((x, i) => (i === idx ? { ...x, thumb: val } : x)))
                        }}
                      />
                      <button
                        type="button"
                        className="danger"
                        onClick={() => setActors((prev) => prev.filter((_, i) => i !== idx))}
                      >
                        移除
                      </button>
                    </div>
                  ))}
                </div>
              )}
            </div>

            <div className="row" style={{ justifyContent: 'space-between', flexWrap: 'wrap', gap: 10, paddingTop: 10, borderTop: '1px solid var(--glass-hairline)' }}>
              <div className="row" style={{ flexWrap: 'wrap', gap: 14, fontSize: 'var(--text-xs)' }}>
                <label className="row" style={{ gap: 6 }}>
                  <input type="checkbox" checked={lockEdited} onChange={(e) => setLockEdited(e.target.checked)} style={{ width: 'auto' }} />
                  锁定已改字段
                </label>
                <label className="row" style={{ gap: 6 }}>
                  <input type="checkbox" checked={writeNFO} onChange={(e) => setWriteNFO(e.target.checked)} style={{ width: 'auto' }} />
                  写入 .nfo 文件
                </label>
              </div>
              <div className="row" style={{ gap: 8 }}>
                <button type="button" onClick={() => setNfoModalOpen(false)}>关闭</button>
                <button type="submit" className="primary" disabled={saving}>
                  <span className="btn-content">
                    {saving && <span className="spinner" aria-hidden="true" />}
                    {saving ? '保存中…' : '保存'}
                  </span>
                </button>
              </div>
            </div>
          </form>
        ) : (
          <div>
            {(item.nfo_path || item.nfo_target_path) && (
              <div className="muted" style={{ fontSize: 'var(--text-xs)', marginBottom: 8 }}>
                路径：<code>{item.nfo_path || item.nfo_target_path}</code>
              </div>
            )}
            {nfoModalTab === 'disk' && !item.nfo_exists ? (
              <div className="empty-state">
                暂无 NFO 文件
              </div>
            ) : (
              <pre className="nfo-xml-box">{displayedXml || ''}</pre>
            )}
          </div>
        )}
      </Modal>

      <Modal
        open={scrapeModalOpen}
        title="重新刮削"
        width="min(820px, 100%)"
        dismissOnBackdrop={!scrapeBusy}
        onClose={() => {
          if (!scrapeBusy) setScrapeModalOpen(false)
        }}
      >
        <form
          className="row"
          style={{ flexWrap: 'wrap', gap: 8 }}
          onSubmit={(e) => {
            e.preventDefault()
            doSearch()
          }}
        >
          <input value={searchQ} onChange={(e) => setSearchQ(e.target.value)} disabled={scrapeBusy} placeholder="输入片名或关键词" style={{ flex: '1 1 200px', minWidth: 160 }} />
          <select value={searchProvider} onChange={(e) => setSearchProvider(e.target.value)} disabled={scrapeBusy} style={{ width: 150 }}>
            <option value="auto">全部源</option>
            <option value="tmdb">TMDB</option>
            <option value="douban">豆瓣</option>
          </select>
          <button type="submit" className="primary" disabled={scrapeBusy}>
            <span className="btn-content">
              {searching && <span className="spinner" aria-hidden="true" />}
              {searching ? '搜索中…' : '搜索'}
            </span>
          </button>
          <button type="button" disabled={scrapeBusy} onClick={() => bindAndScrape('')}>
            <span className="btn-content">
              {scrapingKey === 'current' && <span className="spinner" aria-hidden="true" />}
              {scrapingKey === 'current' ? '刮削中…' : '直接重刮'}
            </span>
          </button>
        </form>

        {searching ? (
          <div className="loading-banner" role="status" aria-live="polite">
            <span className="spinner" aria-hidden="true" />
            <span>搜索中…</span>
            <span className="loading-banner-sub">{searchProvider === 'tmdb' ? 'TMDB' : searchProvider === 'douban' ? '豆瓣' : '全部源'}</span>
          </div>
        ) : isScraping ? (
          <div className="loading-banner" role="status" aria-live="polite">
            <span className="spinner" aria-hidden="true" />
            <span>刮削中…</span>
          </div>
        ) : null}

        {hasSearched && !searching && cands.length === 0 ? (
          <div className="empty-state" style={{ padding: '18px 12px' }}>
            无匹配结果
          </div>
        ) : cands.length > 0 && (
          <div className="table-scroll">
            <table>
              <thead>
                <tr>
                  <th className="col-nowrap">来源</th>
                  <th className="col-wide">标题</th>
                  <th className="col-nowrap">年份</th>
                  <th className="col-nowrap">外部 ID</th>
                  <th className="col-actions">操作</th>
                </tr>
              </thead>
              <tbody>
                {cands.map((c) => {
                  const rowKey = `${c.provider || 'auto'}:${c.external_id}`
                  const rowScraping = scrapingKey === rowKey
                  return (
                    <tr key={`${c.provider || 'tmdb'}-${c.external_id}`}>
                      <td data-label="来源" className="col-nowrap"><span className={`tag ${c.provider === 'douban' ? 'ok' : ''}`}>{c.provider === 'douban' ? '豆瓣' : 'TMDB'}</span></td>
                      <td data-label="标题" className="col-wide">{c.title}{c.original_title ? <span className="muted">（{c.original_title}）</span> : null}</td>
                      <td data-label="年份" className="col-nowrap">{c.year || '-'}</td>
                      <td data-label="外部 ID" className="col-nowrap"><code>{c.external_id}</code></td>
                      <td data-label="操作" className="col-actions">
                        <div className="table-actions">
                          <button type="button" className="tinted" disabled={scrapeBusy} onClick={() => bindAndScrape(c.external_id, c.provider || '')}>
                            <span className="btn-content">
                              {rowScraping && <span className="spinner" aria-hidden="true" />}
                              {rowScraping ? '刮削中…' : '绑定并重刮'}
                            </span>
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
      </Modal>

      <Modal
        open={subModalOpen}
        title="搜索字幕"
        width="min(860px, 100%)"
        dismissOnBackdrop={!subBusy}
        onClose={() => {
          if (!subBusy) setSubModalOpen(false)
        }}
      >
        <form
          className="row"
          style={{ flexWrap: 'wrap', gap: 8 }}
          onSubmit={(e) => {
            e.preventDefault()
            searchSubtitles()
          }}
        >
          <input
            value={subQuery}
            onChange={(e) => setSubQuery(e.target.value)}
            disabled={subBusy}
            placeholder="输入片名、发布组文件名或关键词"
            style={{ flex: '1 1 200px', minWidth: 160 }}
          />
          <select value={subProvider} onChange={(e) => setSubProvider(e.target.value)} disabled={subBusy} style={{ width: 130 }}>
            <option value="auto">全部字幕源</option>
            <option value="xunlei">迅雷字幕</option>
            <option value="shooter">射手网</option>
          </select>
          <select value={subLang} onChange={(e) => setSubLang(e.target.value)} disabled={subBusy} style={{ width: 118 }}>
            <option value="zh">中文优先</option>
            <option value="all">全部语言</option>
            <option value="en">英文优先</option>
          </select>
          {(item.sources || []).length > 1 && (
            <select value={subSourceId} onChange={(e) => setSubSourceId(e.target.value)} disabled={subBusy} style={{ maxWidth: 190 }}>
              {(item.sources || []).map((s: any) => (
                <option key={s.id} value={s.id}>{baseNameOfPath(s.file_path)}</option>
              ))}
            </select>
          )}
          <button type="submit" className="primary" disabled={subBusy}>
            <span className="btn-content">
              {subSearching && <span className="spinner" aria-hidden="true" />}
              {subSearching ? '搜索中…' : '搜索字幕'}
            </span>
          </button>
        </form>

        {subSearching ? (
          <div className="loading-banner" role="status" aria-live="polite">
            <span className="spinner" aria-hidden="true" />
            <span>正在搜索字幕…</span>
          </div>
        ) : subDownloadingKey !== '' ? (
          <div className="loading-banner" role="status" aria-live="polite">
            <span className="spinner" aria-hidden="true" />
            <span>正在下载字幕…</span>
          </div>
        ) : null}

        {subWarnings.length > 0 && (
          <div className="alert warn" style={{ margin: 0, fontSize: 'var(--text-xs)' }}>
            {subWarnings.join('；')}
          </div>
        )}

        {subHasSearched && !subSearching && subResults.length === 0 ? (
          <div className="empty-state" style={{ padding: '18px 12px' }}>
            无匹配字幕
          </div>
        ) : subResults.length > 0 && (
          <div className="table-scroll">
            <table>
              <thead>
                <tr>
                  <th className="col-nowrap">来源 / 匹配</th>
                  <th className="col-wide">字幕名称</th>
                  <th className="col-nowrap">语言 / 格式</th>
                  <th className="col-actions">操作</th>
                </tr>
              </thead>
              <tbody>
                {subResults.map((c) => {
                  const rowKey = c.id || c.url
                  const downloading = subDownloadingKey === rowKey
                  const matched = Boolean(subMatchedUrls[c.url])
                  return (
                    <tr key={rowKey}>
                      <td data-label="来源 / 匹配" className="col-nowrap">
                        <div className="tag-group">
                          <span className={`tag ${c.provider === 'shooter' ? 'ok' : ''}`}>
                            {c.provider === 'shooter' ? '射手' : '迅雷'}
                          </span>
                          <span className={`tag ${c.match_type === 'hash' ? 'ok' : ''}`}>
                            {c.match_type === 'hash' ? '哈希匹配' : '片名'}
                          </span>
                        </div>
                      </td>
                      <td data-label="字幕名称" className="col-wide">{c.name}</td>
                      <td data-label="语言 / 格式" className="col-nowrap">
                        <div className="tag-group">
                          <span className="tag">{c.language === 'zh' ? '中文' : c.language === 'en' ? '英文' : '未标注'}</span>
                          <span className="tag">{String(c.ext || '').toUpperCase()}</span>
                        </div>
                      </td>
                      <td data-label="操作" className="col-actions">
                        <div className="table-actions">
                          <button
                            type="button"
                            className={matched ? 'ok' : 'tinted'}
                            disabled={subBusy}
                            onClick={() => downloadSubtitle(c)}
                          >
                            <span className="btn-content">
                              {downloading && <span className="spinner" aria-hidden="true" />}
                              {downloading ? '下载中…' : matched ? '已下载' : '下载'}
                            </span>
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
      </Modal>

      <Modal
        open={deleteOpen}
        title={`删除「${item.title}」`}
        subtitle="将同时删除磁盘上的媒体文件"
        width="min(480px, 100%)"
        onClose={() => setDeleteOpen(false)}
      >
        <label className="row" style={{ gap: 8 }}>
          <input
            type="checkbox"
            checked={deleteFolder}
            onChange={(e) => setDeleteFolder(e.target.checked)}
            style={{ width: 'auto' }}
          />
          <span>同时删除所在文件夹</span>
        </label>
        <div className="modal-footer">
          <button type="button" onClick={() => setDeleteOpen(false)}>取消</button>
          <button type="button" className="danger-solid" disabled={deleting} onClick={confirmDeleteMedia}>
            {deleting ? '删除中…' : '确认删除'}
          </button>
        </div>
      </Modal>
    </div>
  )
}
