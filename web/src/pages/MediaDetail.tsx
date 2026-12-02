import React, { useEffect, useState } from 'react'
import { api } from '../lib/api'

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
  const [cands, setCands] = useState<any[]>([])
  const [err, setErr] = useState('')
  const [msg, setMsg] = useState('')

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
      })
      .catch((e) => setErr(e.message))
  }

  useEffect(() => { load() }, [itemId])

  const saveEdit = async (e: React.FormEvent) => {
    e.preventDefault()
    setErr(''); setMsg('')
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
      setMsg('元数据保存成功')
      load()
    } catch (e: any) { setErr(e.message) }
  }

  const doSearch = async () => {
    setErr('')
    try {
      const mtype = item?.type === 'Series' || item?.type === 'Episode' ? 'tv' : 'movie'
      const res = await api(`/api/v1/scrape/search?q=${encodeURIComponent(searchQ)}&type=${mtype}`)
      setCands(res || [])
    } catch (e: any) { setErr(e.message) }
  }

  const bindAndScrape = async (externalId: string) => {
    setErr(''); setMsg('')
    try {
      await api(`/api/v1/items/${itemId}/scrape`, {
        method: 'POST',
        body: JSON.stringify({ external_id: externalId, force_remote: true, overwrite_locked: false })
      })
      setMsg('已重新刮削并更新元数据')
      load()
    } catch (e: any) { setErr(e.message) }
  }

  const generateThumbnails = async (kind: string) => {
    setErr(''); setMsg('')
    try {
      const list = await api(`/api/v1/items/${itemId}/thumbnails`, {
        method: 'POST',
        body: JSON.stringify({ kind, interval_sec: kind === 'chapter' ? 300 : 10 })
      })
      setMsg(`已生成 ${Array.isArray(list) ? list.length : 0} 张${kind === 'chapter' ? '章节' : '预览'}缩略图`)
      load()
    } catch (e: any) { setErr(e.message) }
  }

  if (!item) return <div className="card">{err ? <div className="alert err">{err}</div> : '正在加载...'}</div>

  return (
    <div>
      <div className="row" style={{ marginBottom: 12 }}>
        <button onClick={onBack}>返回媒体库</button>
        <h2 style={{ margin: 0 }}>{item.title}</h2>
      </div>
      {err && <div className="alert err">{err}</div>}
      {msg && <div className="alert ok">{msg}</div>}

      <div className="card">
        <h3 style={{ marginTop: 0 }}>直接编辑元数据</h3>
        <form onSubmit={saveEdit}>
          <div className="form-grid">
            <label>标题<input value={title} onChange={(e) => setTitle(e.target.value)} required /></label>
            <label>年份<input type="number" value={year} onChange={(e) => setYear(e.target.value)} /></label>
            <label>季号（剧集/季/分集适用）<input type="number" min={0} value={seasonNum} onChange={(e) => setSeasonNum(e.target.value)} placeholder="可选" /></label>
            <label>集号（分集适用）<input type="number" min={0} value={episodeNum} onChange={(e) => setEpisodeNum(e.target.value)} placeholder="可选" /></label>
          </div>
          <div style={{ marginTop: 10 }}>
            <label>简介<textarea rows={3} value={overview} onChange={(e) => setOverview(e.target.value)} /></label>
          </div>
          <div className="row" style={{ marginTop: 10, justifyContent: 'space-between' }}>
            <label className="row" style={{ gap: 6 }}>
              <input type="checkbox" checked={lockEdited} onChange={(e) => setLockEdited(e.target.checked)} style={{ width: 'auto' }} />
              锁定手工修改字段（重刮时不自动覆盖）
            </label>
            <button type="submit" className="primary">保存元数据</button>
          </div>
        </form>
      </div>

      <div className="card">
        <h3 style={{ marginTop: 0 }}>修正识别与重新刮削</h3>
        <div className="row" style={{ marginBottom: 10 }}>
          <input value={searchQ} onChange={(e) => setSearchQ(e.target.value)} style={{ maxWidth: 320 }} />
          <button onClick={doSearch}>搜索 TMDB</button>
          <button onClick={() => bindAndScrape('')}>按当前信息重刮</button>
        </div>
        {cands.length > 0 && (
          <table>
            <thead><tr><th>标题</th><th>年份</th><th>TMDB ID</th><th>操作</th></tr></thead>
            <tbody>
              {cands.map((c) => (
                <tr key={c.external_id}>
                  <td data-label="标题">{c.title}</td>
                  <td data-label="年份">{c.year || '-'}</td>
                  <td data-label="TMDB ID">{c.external_id}</td>
                  <td data-label="操作"><button className="primary" onClick={() => bindAndScrape(c.external_id)}>绑定并重刮</button></td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </div>

      <div className="card">
        <h3 style={{ marginTop: 0 }}>媒体来源与探测信息</h3>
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

      <div className="card">
        <div className="row" style={{ justifyContent: 'space-between', marginBottom: 8 }}>
          <h3 style={{ margin: 0 }}>外挂字幕与预览缩略图（V0.2）</h3>
          <div className="row">
            <button onClick={() => generateThumbnails('preview')}>生成预览图</button>
            <button onClick={() => generateThumbnails('chapter')}>生成章节图</button>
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
    </div>
  )
}
