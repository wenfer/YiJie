import React, { useEffect, useMemo, useState } from 'react'
import { api } from '../lib/api'
import { useToast } from '../hooks/useToast'
import { mediaTypeLabel, scrapeStatusLabel } from '../lib/labels'
import Modal from '../components/Modal'
import { IconLibrary } from '../components/icons'

interface Props {
  itemId: string
  onBack: () => void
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
  if (params.communityRating && parseFloat(params.communityRating) > 0) {
    pushTag('rating', String(parseFloat(params.communityRating)))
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

export default function MediaDetail({ itemId, onBack }: Props) {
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

  const [nfoTab, setNfoTab] = useState<'live' | 'disk'>('live')
  const [searchQ, setSearchQ] = useState('')
  const [searchProvider, setSearchProvider] = useState('auto')
  const [cands, setCands] = useState<any[]>([])
  const [deleteOpen, setDeleteOpen] = useState(false)
  const [deleteFolder, setDeleteFolder] = useState(false)
  const [deleting, setDeleting] = useState(false)
  const [err, setErr] = useState('')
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
    setCommunityRating(d.community_rating ? String(d.community_rating) : '')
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
    setErr('')
  }

  const load = () => {
    api(`/api/v1/items/${itemId}`)
      .then(applyItemState)
      .catch((e) => setErr(e.message))
  }

  useEffect(() => { load() }, [itemId])

  const parsedGenres = useMemo(() => splitTagInput(genresText), [genresText])
  const parsedStudios = useMemo(() => splitTagInput(studiosText), [studiosText])
  const parsedTags = useMemo(() => splitTagInput(tagsText), [tagsText])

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
      const parsedRating = communityRating.trim() === '' ? 0 : parseFloat(communityRating.trim())
      const payload: Record<string, any> = {
        title,
        original_title: originalTitle,
        sort_title: sortTitle,
        overview,
        year: Number.isNaN(parsedYear) ? 0 : parsedYear,
        premiere_date: premiereDate,
        runtime_minutes: Number.isNaN(parsedRuntime) ? 0 : parsedRuntime,
        community_rating: Number.isNaN(parsedRating) ? 0 : parsedRating,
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
      toast.ok(writeNFO ? '元数据已保存并同步写入 NFO' : '元数据保存成功')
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

  const doSearch = async () => {
    try {
      const mtype = item?.type === 'Series' || item?.type === 'Episode' ? 'tv' : 'movie'
      const res = await api(`/api/v1/scrape/search?q=${encodeURIComponent(searchQ)}&type=${mtype}&provider=${encodeURIComponent(searchProvider)}`)
      setCands(res || [])
    } catch (e: any) { toast.err(e.message) }
  }

  const bindAndScrape = async (externalId: string, provider = '') => {
    try {
      await api(`/api/v1/items/${itemId}/scrape`, {
        method: 'POST',
        body: JSON.stringify({ external_id: externalId, provider, force_remote: true, overwrite_locked: false })
      })
      toast.ok('已重新刮削并更新元数据')
      load()
    } catch (e: any) { toast.err(e.message) }
  }

  const generateThumbnails = async (kind: string) => {
    try {
      const list = await api(`/api/v1/items/${itemId}/thumbnails`, {
        method: 'POST',
        body: JSON.stringify({ kind, interval_sec: kind === 'chapter' ? 300 : 10 })
      })
      toast.ok(`已生成 ${Array.isArray(list) ? list.length : 0} 张${kind === 'chapter' ? '章节' : '预览'}缩略图`)
      load()
    } catch (e: any) { toast.err(e.message) }
  }

  const reprobeItem = async () => {
    try {
      const res = await api(`/api/v1/items/${itemId}/probe`, { method: 'POST' })
      toast.ok(`已完成媒体流探测（${res.probed ?? 0} 个源）`)
      load()
    } catch (e: any) { toast.err(e.message) }
  }

  const copyXml = async () => {
    const content = nfoTab === 'disk' ? (item?.nfo_disk_xml || '') : liveNFOXml
    if (!content) {
      toast.err('当前无可供复制的 XML 内容')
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
      toast.ok('已删除媒体条目')
      setDeleteOpen(false)
      onBack()
    } catch (e: any) {
      toast.err(e.message)
      setDeleting(false)
    }
  }

  if (!item) return <div className="card">{err ? <div className="alert err">{err}</div> : '正在加载...'}</div>

  const showSeason = item.type !== 'Movie' && item.type !== 'Video'
  const showEpisode = item.type === 'Episode'
  const displayedXml = nfoTab === 'disk' ? item.nfo_disk_xml : liveNFOXml

  return (
    <div>
      <div className="page-header">
        <div className="row">
          <button type="button" onClick={onBack}>← 返回媒体列表</button>
          <h1 style={{ margin: 0 }}>{item.title}</h1>
        </div>
        <button
          type="button"
          className="danger"
          onClick={() => {
            setDeleteFolder(false)
            setDeleteOpen(true)
          }}
        >
          删除媒体
        </button>
      </div>

      <div className="card media-detail-hero">
        {item.has_backdrop && (
          <div
            className="media-detail-backdrop"
            style={{ backgroundImage: `url(/Items/${encodeURIComponent(itemId)}/Images/Backdrop?maxWidth=1280)` }}
          />
        )}
        <div className="media-detail-hero-inner">
          {item.has_poster ? (
            <img
              src={`/Items/${encodeURIComponent(itemId)}/Images/Primary?maxWidth=360`}
              alt={item.title}
              className="media-detail-poster"
            />
          ) : (
            <div className="media-detail-poster" style={{ display: 'flex', flexDirection: 'column', alignItems: 'center', justifyContent: 'center', gap: 8, color: 'var(--text-secondary)', fontSize: 12 }}>
              <IconLibrary size={28} />
              <span>暂无海报</span>
            </div>
          )}

          <div style={{ flex: 1, minWidth: 240, display: 'flex', flexDirection: 'column', gap: 10 }}>
            <div>
              <h2 style={{ margin: 0 }}>{item.title}</h2>
              {item.original_title && item.original_title !== item.title && (
                <div className="muted" style={{ marginTop: 2 }}>{item.original_title}</div>
              )}
            </div>

            <div className="tag-group">
              <span className="tag">{mediaTypeLabel(item.type)}</span>
              {item.year ? <span className="tag">{item.year}</span> : null}
              {item.runtime_minutes ? <span className="tag">{item.runtime_minutes} 分钟</span> : null}
              {item.community_rating ? <span className="tag ok">★ {Number(item.community_rating).toFixed(1)}</span> : null}
              {item.official_rating ? <span className="tag">{item.official_rating}</span> : null}
              <span className={`tag ${item.scrape_status === 'completed' ? 'ok' : item.scrape_status === 'failed' ? 'err' : 'warn'}`}>
                {scrapeStatusLabel(item.scrape_status)}
              </span>
            </div>

            {Array.isArray(item.genres) && item.genres.length > 0 && (
              <div className="tag-group">
                {item.genres.map((g: string) => (
                  <span key={g} className="tag">{g}</span>
                ))}
              </div>
            )}

            <div className="tag-group">
              {item.tmdb_id && <span className="tag">TMDB: <code>{item.tmdb_id}</code></span>}
              {item.douban_id && <span className="tag ok">豆瓣: <code>{item.douban_id}</code></span>}
              {item.imdb_id && <span className="tag">IMDB: <code>{item.imdb_id}</code></span>}
              <span className={`tag ${item.nfo_exists ? 'ok' : 'warn'}`}>
                NFO: {item.nfo_exists ? '已落盘' : '未生成'}
              </span>
            </div>

            {item.overview && (
              <p style={{ margin: 0, color: 'var(--text-secondary)', fontSize: 'var(--text-sm)', lineHeight: 1.6 }}>
                {item.overview}
              </p>
            )}
          </div>
        </div>
      </div>

      <div className="card">
        <div className="card-header">
          <div>
            <h2>编辑 NFO 元信息</h2>
            <p className="page-subtitle">支持修改全部 Kodi/Jellyfin NFO 字段并同步落盘为 `.nfo` 文件。</p>
          </div>
          {lockedFields.length > 0 && (
            <div className="row" style={{ gap: 6 }}>
              <span className="tag warn">已锁定 {lockedFields.length} 项</span>
              <button type="button" onClick={clearLockedFields}>清空锁定</button>
            </div>
          )}
        </div>

        <form onSubmit={saveEdit} className="config-fields" style={{ gap: 16 }}>
          <div>
            <div className="nfo-section-title">基础信息</div>
            <div className="form-grid">
              <label>
                标题 *
                <input value={title} onChange={(e) => setTitle(e.target.value)} required />
              </label>
              <label>
                原标题 (originaltitle)
                <input value={originalTitle} onChange={(e) => setOriginalTitle(e.target.value)} placeholder="如 Inception" />
              </label>
              <label>
                排序标题 (sorttitle)
                <input value={sortTitle} onChange={(e) => setSortTitle(e.target.value)} placeholder="留空默认与标题相同" />
              </label>
              <label>
                年份 (year)
                <input type="number" value={year} onChange={(e) => setYear(e.target.value)} placeholder="如 2010" />
              </label>
              <label>
                首播/上映日期 (premiered)
                <input value={premiereDate} onChange={(e) => setPremiereDate(e.target.value)} placeholder="YYYY-MM-DD" />
              </label>
              <label>
                时长 / 分钟 (runtime)
                <input type="number" min={0} value={runtimeMinutes} onChange={(e) => setRuntimeMinutes(e.target.value)} placeholder="如 148" />
              </label>
              <label>
                评分 0–10 (rating)
                <input type="number" step="0.1" min={0} max={10} value={communityRating} onChange={(e) => setCommunityRating(e.target.value)} placeholder="如 8.8" />
              </label>
              <label>
                分级 (mpaa)
                <input value={officialRating} onChange={(e) => setOfficialRating(e.target.value)} placeholder="如 PG-13 / TV-MA" />
              </label>
              {showSeason && (
                <label>
                  季号 (season)
                  <input type="number" min={0} value={seasonNum} onChange={(e) => setSeasonNum(e.target.value)} placeholder="可选" />
                </label>
              )}
              {showEpisode && (
                <label>
                  集号 (episode)
                  <input type="number" min={0} value={episodeNum} onChange={(e) => setEpisodeNum(e.target.value)} placeholder="可选" />
                </label>
              )}
            </div>
            <div style={{ marginTop: 12 }}>
              <label>
                剧情简介 (plot)
                <textarea rows={4} value={overview} onChange={(e) => setOverview(e.target.value)} />
              </label>
            </div>
          </div>

          <div>
            <div className="nfo-section-title">外部标识与分类标签</div>
            <div className="form-grid">
              <label>
                TMDB ID (tmdbid)
                <input value={tmdbId} onChange={(e) => setTmdbId(e.target.value)} placeholder="如 27205" />
              </label>
              <label>
                豆瓣 ID (doubanid)
                <input value={doubanId} onChange={(e) => setDoubanId(e.target.value)} placeholder="如 3541415" />
              </label>
              <label>
                IMDB ID (imdbid)
                <input value={imdbId} onChange={(e) => setImdbId(e.target.value)} placeholder="如 tt1375666" />
              </label>
              <label>
                类型 / 流派 (genre)
                <input value={genresText} onChange={(e) => setGenresText(e.target.value)} placeholder="逗号分隔，如：科幻, 动作, 悬疑" />
              </label>
              <label>
                制片厂 / 发行商 (studio)
                <input value={studiosText} onChange={(e) => setStudiosText(e.target.value)} placeholder="逗号分隔，如：Warner Bros." />
              </label>
              <label>
                自定义标签 (tag)
                <input value={tagsText} onChange={(e) => setTagsText(e.target.value)} placeholder="逗号分隔，如：4K, Dolby Vision" />
              </label>
            </div>
            {(parsedGenres.length > 0 || parsedStudios.length > 0 || parsedTags.length > 0) && (
              <div className="tag-group" style={{ marginTop: 8 }}>
                {parsedGenres.map((g) => <span key={`g-${g}`} className="tag">类型: {g}</span>)}
                {parsedStudios.map((s) => <span key={`s-${s}`} className="tag">制片: {s}</span>)}
                {parsedTags.map((t) => <span key={`t-${t}`} className="tag ok">标签: {t}</span>)}
              </div>
            )}
          </div>

          <div>
            <div className="card-header" style={{ marginBottom: 8 }}>
              <div className="nfo-section-title" style={{ margin: 0 }}>演职员表 (actor · {actors.length})</div>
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
              <div className="empty-state" style={{ padding: 14 }}>暂无演职员记录，可点击右侧「+ 添加演员」手动录入。</div>
            ) : (
              <div className="nfo-actor-list">
                {actors.map((act, idx) => (
                  <div key={idx} className="nfo-actor-row">
                    <input
                      placeholder="姓名 (name)"
                      value={act.name}
                      onChange={(e) => {
                        const val = e.target.value
                        setActors((prev) => prev.map((x, i) => (i === idx ? { ...x, name: val } : x)))
                      }}
                    />
                    <input
                      placeholder="饰演角色 (role)"
                      value={act.character}
                      onChange={(e) => {
                        const val = e.target.value
                        setActors((prev) => prev.map((x, i) => (i === idx ? { ...x, character: val } : x)))
                      }}
                    />
                    <input
                      placeholder="头像 URL (thumb，可选)"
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

          <div className="row" style={{ justifyContent: 'space-between', paddingTop: 10, borderTop: '1px solid var(--glass-hairline)' }}>
            <div className="row" style={{ gap: 16 }}>
              <label className="row" style={{ gap: 6 }}>
                <input type="checkbox" checked={lockEdited} onChange={(e) => setLockEdited(e.target.checked)} style={{ width: 'auto' }} />
                锁定本次修改字段（自动重刮时不覆盖）
              </label>
              <label className="row" style={{ gap: 6 }}>
                <input type="checkbox" checked={writeNFO} onChange={(e) => setWriteNFO(e.target.checked)} style={{ width: 'auto' }} />
                保存后同步写入 `.nfo` 文件
              </label>
            </div>
            <button type="submit" className="primary" disabled={saving}>
              {saving ? '保存中...' : '保存 NFO 元信息'}
            </button>
          </div>
        </form>
      </div>

      <div className="card">
        <div className="card-header">
          <div className="row">
            <h2 style={{ margin: 0 }}>NFO XML 预览</h2>
            <span className="tag">&lt;{item.nfo_root || 'movie'}&gt;</span>
            <span className={`tag ${item.nfo_exists ? 'ok' : 'warn'}`}>
              {item.nfo_exists ? '磁盘已存在' : '尚未落盘'}
            </span>
          </div>
          <div className="row">
            <div className="segmented-inline" role="tablist" aria-label="NFO 预览模式">
              <button
                type="button"
                role="tab"
                aria-selected={nfoTab === 'live'}
                className={nfoTab === 'live' ? 'active' : ''}
                onClick={() => setNfoTab('live')}
              >
                编辑实时预览
              </button>
              <button
                type="button"
                role="tab"
                aria-selected={nfoTab === 'disk'}
                className={nfoTab === 'disk' ? 'active' : ''}
                onClick={() => setNfoTab('disk')}
              >
                磁盘当前 NFO
              </button>
            </div>
            <button type="button" onClick={copyXml}>复制 XML</button>
          </div>
        </div>

        {(item.nfo_path || item.nfo_target_path) && (
          <div className="muted" style={{ fontSize: 'var(--text-xs)', marginBottom: 10 }}>
            文件路径：<code>{item.nfo_path || item.nfo_target_path}</code>
          </div>
        )}

        {nfoTab === 'disk' && !item.nfo_exists ? (
          <div className="empty-state">
            磁盘尚未存在 `.nfo` 文件；点击上方「保存 NFO 元信息」（勾选同步写入）或执行刮削后将生成到目标目录。
          </div>
        ) : (
          <pre className="nfo-xml-box">{displayedXml || ''}</pre>
        )}
      </div>

      <div className="card">
        <div className="card-header">
          <h2>重新匹配与刮削</h2>
          <div className="tag-group">
            {item.tmdb_id && <span className="tag">TMDB: <code>{item.tmdb_id}</code></span>}
            {item.douban_id && <span className="tag ok">豆瓣: <code>{item.douban_id}</code></span>}
          </div>
        </div>
        <form
          className="row"
          style={{ marginBottom: 10 }}
          onSubmit={(e) => {
            e.preventDefault()
            doSearch()
          }}
        >
          <input value={searchQ} onChange={(e) => setSearchQ(e.target.value)} style={{ maxWidth: 320 }} />
          <select value={searchProvider} onChange={(e) => setSearchProvider(e.target.value)} style={{ maxWidth: 160 }}>
            <option value="auto">全部已启用源</option>
            <option value="tmdb">仅搜 TMDB</option>
            <option value="douban">仅搜豆瓣</option>
          </select>
          <button type="submit">搜索匹配</button>
          <button type="button" onClick={() => bindAndScrape('')}>按当前信息重刮</button>
        </form>
        {cands.length > 0 && (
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
                {cands.map((c) => (
                  <tr key={`${c.provider || 'tmdb'}-${c.external_id}`}>
                    <td data-label="来源" className="col-nowrap"><span className={`tag ${c.provider === 'douban' ? 'ok' : ''}`}>{c.provider === 'douban' ? '豆瓣' : 'TMDB'}</span></td>
                    <td data-label="标题" className="col-wide">{c.title}{c.original_title ? <span className="muted">（{c.original_title}）</span> : null}</td>
                    <td data-label="年份" className="col-nowrap">{c.year || '-'}</td>
                    <td data-label="外部 ID" className="col-nowrap"><code>{c.external_id}</code></td>
                    <td data-label="操作" className="col-actions">
                      <div className="table-actions">
                        <button type="button" className="tinted" onClick={() => bindAndScrape(c.external_id, c.provider || '')}>绑定并重刮</button>
                      </div>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </div>

      <div className="card">
        <div className="card-header">
          <h2 style={{ margin: 0 }}>媒体文件与探测信息</h2>
          <button type="button" onClick={reprobeItem}>重新探测媒体流</button>
        </div>
        <div className="table-scroll">
          <table>
            <thead>
              <tr>
                <th className="col-nowrap">类型</th>
                <th className="col-path">路径</th>
                <th className="col-nowrap">容器 / 编码</th>
                <th className="col-nowrap">分辨率</th>
                <th className="col-nowrap">探测状态</th>
              </tr>
            </thead>
            <tbody>
              {(item.sources || []).map((s: any) => (
                <tr key={s.id}>
                  <td data-label="类型" className="col-nowrap">{s.kind}</td>
                  <td data-label="路径" className="col-path"><code>{s.file_path}</code></td>
                  <td data-label="容器 / 编码" className="col-nowrap">{s.container} / {s.video_codec || '-'} / {s.audio_codec || '-'}</td>
                  <td data-label="分辨率" className="col-nowrap">{s.width ? `${s.width}x${s.height}` : '-'}</td>
                  <td data-label="探测状态" className="col-nowrap"><span className="tag">{s.probe_status}</span></td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </div>

      <div className="card">
        <div className="row" style={{ justifyContent: 'space-between', marginBottom: 8 }}>
          <h2 style={{ margin: 0 }}>外挂字幕与缩略图</h2>
          <div className="row">
            <button type="button" onClick={() => generateThumbnails('preview')}>生成预览图</button>
            <button type="button" onClick={() => generateThumbnails('chapter')}>生成章节图</button>
          </div>
        </div>
        <p style={{ margin: '4px 0 8px' }}>
          已缓存外挂字幕：<strong>{(item.subtitles || []).length}</strong> 个
          {(item.subtitles || []).map((sub: any) => (
            <span key={sub.id} className="tag" style={{ marginLeft: 6 }}>{sub.language} ({sub.codec})</span>
          ))}
        </p>
        <p style={{ margin: '4px 0 0' }}>
          已缓存预览/章节图：<strong>{(item.thumbnails || []).length}</strong> 张
        </p>
      </div>

      <Modal
        open={deleteOpen}
        title="确认删除媒体"
        subtitle={`「${item.title}」将从媒体库移除并删除对应磁盘文件`}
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
          <span>同时删除媒体所在文件夹（若与媒体库根目录或其他媒体共享则自动保留）</span>
        </label>
        <div className="modal-footer">
          <button type="button" onClick={() => setDeleteOpen(false)}>取消</button>
          <button type="button" className="danger-solid" disabled={deleting} onClick={confirmDeleteMedia}>
            {deleting ? '删除中...' : '确认删除'}
          </button>
        </div>
      </Modal>
    </div>
  )
}
