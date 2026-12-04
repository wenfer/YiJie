import React, { useEffect, useState } from 'react'
import { createPortal } from 'react-dom'
import { api } from '../lib/api'
import { useToast } from '../hooks/useToast'

interface Props {
  itemId: string
  onBack: () => void
}

export default function MediaDetail({ itemId, onBack }: Props) {
  const [item, setItem] = useState<any>(null)
  const [title, setTitle] = useState('')
  const [overview, setOverview] = useState('')
  const [year, setYear] = useState('')
  const [seasonNum, setSeasonNum] = useState('')
  const [episodeNum, setEpisodeNum] = useState('')
  const [lockEdited, setLockEdited] = useState(true)
  const [searchQ, setSearchQ] = useState('')
  const [searchProvider, setSearchProvider] = useState('auto')
  const [cands, setCands] = useState<any[]>([])
  const [deleteOpen, setDeleteOpen] = useState(false)
  const [deleteFolder, setDeleteFolder] = useState(false)
  const [deleting, setDeleting] = useState(false)
  const [err, setErr] = useState('')
  const toast = useToast()

  const load = () => {
    api(`/api/v1/items/${itemId}`)
      .then((d) => {
        setItem(d)
        setTitle(d.title || '')
        setOverview(d.overview || '')
        setYear(d.year ? String(d.year) : '')
        setSeasonNum(d.season_number ? String(d.season_number) : '')
        setEpisodeNum(d.episode_number ? String(d.episode_number) : '')
        setSearchQ(d.title || '')
        setErr('')
      })
      .catch((e) => setErr(e.message))
  }

  useEffect(() => { load() }, [itemId])

  useEffect(() => {
    if (!deleteOpen) return
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') setDeleteOpen(false)
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [deleteOpen])

  const saveEdit = async (e: React.FormEvent) => {
    e.preventDefault()
    try {
      await api(`/api/v1/items/${itemId}`, {
        method: 'PATCH',
        body: JSON.stringify({
          title,
          overview,
          year: year ? parseInt(year, 10) : undefined,
          season_number: seasonNum !== '' ? parseInt(seasonNum, 10) : undefined,
          episode_number: episodeNum !== '' ? parseInt(episodeNum, 10) : undefined,
          lock_edited: lockEdited
        })
      })
      toast.ok('元数据保存成功')
      load()
    } catch (e: any) { toast.err(e.message) }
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

  return (
    <div>
      <div className="row" style={{ marginBottom: 12, justifyContent: 'space-between' }}>
        <div className="row">
          <button type="button" onClick={onBack}>返回媒体库</button>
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

      <div className="card">
        <h2 style={{ marginTop: 0 }}>编辑元数据</h2>
        <div className="row" style={{ alignItems: 'flex-start', gap: 18, flexWrap: 'wrap' }}>
          {item.has_poster && (
            <img
              src={`/Items/${encodeURIComponent(itemId)}/Images/Primary?maxWidth=320`}
              alt={item.title}
              style={{ width: 132, aspectRatio: '2 / 3', objectFit: 'cover', borderRadius: 10, border: '1px solid var(--glass-hairline)', flexShrink: 0 }}
            />
          )}
          <form onSubmit={saveEdit} style={{ flex: 1, minWidth: 260 }}>
            <div className="form-grid">
              <label>标题<input value={title} onChange={(e) => setTitle(e.target.value)} required /></label>
              <label>年份<input type="number" value={year} onChange={(e) => setYear(e.target.value)} /></label>
              {showSeason && (
                <label>季号<input type="number" min={0} value={seasonNum} onChange={(e) => setSeasonNum(e.target.value)} placeholder="可选" /></label>
              )}
              {showEpisode && (
                <label>集号<input type="number" min={0} value={episodeNum} onChange={(e) => setEpisodeNum(e.target.value)} placeholder="可选" /></label>
              )}
            </div>
            <div style={{ marginTop: 10 }}>
              <label>简介<textarea rows={3} value={overview} onChange={(e) => setOverview(e.target.value)} /></label>
            </div>
            <div className="row" style={{ marginTop: 10, justifyContent: 'space-between' }}>
              <label className="row" style={{ gap: 6 }}>
                <input type="checkbox" checked={lockEdited} onChange={(e) => setLockEdited(e.target.checked)} style={{ width: 'auto' }} />
                锁定手工修改字段（重刮时不覆盖）
              </label>
              <button type="submit" className="primary">保存元数据</button>
            </div>
          </form>
        </div>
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
              <thead><tr><th>来源</th><th>标题</th><th>年份</th><th>外部 ID</th><th>操作</th></tr></thead>
              <tbody>
                {cands.map((c) => (
                  <tr key={`${c.provider || 'tmdb'}-${c.external_id}`}>
                    <td data-label="来源"><span className={`tag ${c.provider === 'douban' ? 'ok' : ''}`}>{c.provider === 'douban' ? '豆瓣' : 'TMDB'}</span></td>
                    <td data-label="标题">{c.title}{c.original_title ? <span className="muted">（{c.original_title}）</span> : null}</td>
                    <td data-label="年份">{c.year || '-'}</td>
                    <td data-label="外部 ID"><code>{c.external_id}</code></td>
                    <td data-label="操作"><button type="button" className="tinted" onClick={() => bindAndScrape(c.external_id, c.provider || '')}>绑定并重刮</button></td>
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
            <thead><tr><th>类型</th><th>路径</th><th>容器 / 编码</th><th>分辨率</th><th>探测状态</th></tr></thead>
            <tbody>
              {(item.sources || []).map((s: any) => (
                <tr key={s.id}>
                  <td data-label="类型">{s.kind}</td>
                  <td data-label="路径"><code>{s.file_path}</code></td>
                  <td data-label="容器 / 编码">{s.container} / {s.video_codec || '-'} / {s.audio_codec || '-'}</td>
                  <td data-label="分辨率">{s.width ? `${s.width}x${s.height}` : '-'}</td>
                  <td data-label="探测状态"><span className="tag">{s.probe_status}</span></td>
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

      {deleteOpen && createPortal(
        <div
          className="modal-backdrop"
          role="dialog"
          aria-modal="true"
          aria-label="删除媒体确认"
          onClick={(e) => { if (e.target === e.currentTarget) setDeleteOpen(false) }}
        >
          <div className="modal-dialog" style={{ width: 'min(480px, 100%)' }}>
            <div className="modal-header">
              <div>
                <h2 className="modal-title">确认删除媒体</h2>
                <p className="modal-subtitle">「{item.title}」将从媒体库移除并删除对应磁盘文件</p>
              </div>
              <button type="button" className="modal-close" aria-label="关闭" onClick={() => setDeleteOpen(false)}>×</button>
            </div>
            <label className="row" style={{ gap: 8 }}>
              <input
                type="checkbox"
                checked={deleteFolder}
                onChange={(e) => setDeleteFolder(e.target.checked)}
                style={{ width: 'auto' }}
              />
              <span>同时删除媒体所在文件夹（若与媒体库根目录或其他媒体共享则自动保留）</span>
            </label>
            <div className="modal-footer" style={{ justifyContent: 'flex-end' }}>
              <div className="row" style={{ gap: 8 }}>
                <button type="button" onClick={() => setDeleteOpen(false)}>取消</button>
                <button type="button" className="danger" disabled={deleting} onClick={confirmDeleteMedia}>
                  {deleting ? '删除中...' : '确认删除'}
                </button>
              </div>
            </div>
          </div>
        </div>,
        document.body
      )}
    </div>
  )
}
