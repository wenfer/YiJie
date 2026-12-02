import React, { useEffect, useState } from 'react'
import { api } from '../lib/api'
import { Skeleton } from '../components/Skeleton'

interface Props {
  onSelectItem: (id: string) => void
}

export default function Libraries({ onSelectItem }: Props) {
  const [libs, setLibs] = useState<any[]>([])
  const [items, setItems] = useState<any[]>([])
  const [needsConfirmTasks, setNeedsConfirmTasks] = useState<any[]>([])
  const [search, setSearch] = useState('')
  const [onlyMissing, setOnlyMissing] = useState(false)
  const [onlyNeedsConfirm, setOnlyNeedsConfirm] = useState(false)
  const [libFilter, setLibFilter] = useState('')
  const [newName, setNewName] = useState('')
  const [newType, setNewType] = useState('movie')
  const [newPaths, setNewPaths] = useState('')
  const [err, setErr] = useState('')
  const [msg, setMsg] = useState('')
  const [loading, setLoading] = useState(true)

  const load = async () => {
    setLoading(true)
    try {
      const [l, it, nc] = await Promise.all([
        api('/api/v1/libraries'),
        api(`/api/v1/items?library_id=${encodeURIComponent(libFilter)}&missing=${onlyMissing ? '1' : ''}&q=${encodeURIComponent(search)}`),
        api('/api/v1/organize/tasks?status=needs_confirm')
      ])
      setLibs(l || [])
      setItems(it || [])
      setNeedsConfirmTasks(nc || [])
      setErr('')
    } catch (e: any) {
      setErr(e.message)
    } finally {
      setLoading(false)
    }
  }

  useEffect(() => { load() }, [libFilter, onlyMissing, onlyNeedsConfirm])

  useEffect(() => {
    if (!libs.some((l) => l.scan_status === 'scanning')) return
    const timer = setTimeout(load, 1000)
    return () => clearTimeout(timer)
  }, [libs])

  const createLib = async (e: React.FormEvent) => {
    e.preventDefault()
    setErr(''); setMsg('')
    try {
      const paths = newPaths.split('\n').map(s => s.trim()).filter(Boolean)
      await api('/api/v1/libraries', {
        method: 'POST',
        body: JSON.stringify({ name: newName, type: newType, paths })
      })
      setNewName(''); setNewPaths('')
      setMsg('媒体库创建成功')
      load()
    } catch (e: any) { setErr(e.message) }
  }

  const scanLib = async (id: string) => {
    try {
      await api(`/api/v1/libraries/${id}/scan`, { method: 'POST' })
      setMsg('已触发媒体库增量扫描')
      setTimeout(load, 800)
    } catch (e: any) { setErr(e.message) }
  }

  const cleanupMissing = async (id: string) => {
    try {
      const res = await api(`/api/v1/libraries/${id}/cleanup-missing`, { method: 'POST' })
      setMsg(`已清理 ${res.removed} 条缺失记录`)
      load()
    } catch (e: any) { setErr(e.message) }
  }

  const deleteLib = async (id: string) => {
    try {
      await api(`/api/v1/libraries/${id}`, { method: 'DELETE' })
      load()
    } catch (e: any) { setErr(e.message) }
  }

  return (
    <div>
      <h2 style={{ marginTop: 0 }}>媒体库</h2>
      {err && <div className="alert err">{err}</div>}
      {msg && <div className="alert ok">{msg}</div>}

      <div className="card">
        <h3 style={{ marginTop: 0 }}>新建媒体库</h3>
        <form onSubmit={createLib} className="form-grid">
          <label>名称<input value={newName} onChange={(e) => setNewName(e.target.value)} required /></label>
          <label>类型
            <select value={newType} onChange={(e) => setNewType(e.target.value)}>
              <option value="movie">电影</option>
              <option value="series">剧集</option>
              <option value="other">其他</option>
            </select>
          </label>
          <label>目录路径（每行一个绝对路径）
            <textarea rows={2} value={newPaths} onChange={(e) => setNewPaths(e.target.value)} placeholder="/media/movies" required />
          </label>
          <div style={{ display: 'flex', alignItems: 'flex-end' }}>
            <button type="submit" className="primary">创建媒体库</button>
          </div>
        </form>
      </div>

      <div className="card">
        <h3 style={{ marginTop: 0 }}>已配置媒体库</h3>
        {libs.length === 0 ? (
          <div className="empty-state">暂无媒体库，请先创建一个媒体库。</div>
        ) : (
          <table>
            <thead><tr><th>名称</th><th>类型</th><th>路径</th><th>条目数</th><th>扫描状态</th><th>操作</th></tr></thead>
            <tbody>
              {libs.map((l) => (
                <tr key={l.id}>
                  <td data-label="名称"><strong>{l.name}</strong></td>
                  <td data-label="类型">{l.type}</td>
                  <td data-label="路径">{(l.paths || []).join(', ')}</td>
                  <td data-label="条目数">{l.item_count}</td>
                  <td data-label="扫描状态"><span className="tag">{l.scan_status}</span></td>
                  <td data-label="操作" className="row">
                    <button onClick={() => scanLib(l.id)}>扫描</button>
                    <button onClick={() => cleanupMissing(l.id)}>清理缺失</button>
                    <button className="danger" onClick={() => deleteLib(l.id)}>删除</button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </div>

      <div className="card">
        <div className="row" style={{ justifyContent: 'space-between', marginBottom: 12 }}>
          <h3 style={{ margin: 0 }}>媒体条目</h3>
          <div className="row">
            <select value={libFilter} onChange={(e) => setLibFilter(e.target.value)} style={{ width: 150 }}>
              <option value="">全部媒体库</option>
              {libs.map(l => <option key={l.id} value={l.id}>{l.name}</option>)}
            </select>
            <input placeholder="按标题搜索..." value={search} onChange={(e) => setSearch(e.target.value)} style={{ width: 200 }} />
            <button onClick={load}>搜索</button>
            <label className="row" style={{ gap: 4 }}>
              <input type="checkbox" checked={onlyMissing} onChange={(e) => setOnlyMissing(e.target.checked)} style={{ width: 'auto' }} />
              仅看缺失
            </label>
            <label className="row" style={{ gap: 4 }}>
              <input type="checkbox" checked={onlyNeedsConfirm} onChange={(e) => setOnlyNeedsConfirm(e.target.checked)} style={{ width: 'auto' }} />
              待确认 ({needsConfirmTasks.length})
            </label>
          </div>
        </div>

        {onlyNeedsConfirm ? (
          needsConfirmTasks.length === 0 ? (
            <div className="empty-state">暂无待确认识别的整理条目</div>
          ) : (
            <table>
              <thead><tr><th>源文件</th><th>暂定标题</th><th>原因</th><th>状态</th></tr></thead>
              <tbody>
                {needsConfirmTasks.map((t) => (
                  <tr key={t.id}>
                    <td data-label="源文件"><code>{t.source_path}</code></td>
                    <td data-label="暂定标题">{t.parsed_title || '-'}</td>
                    <td data-label="原因">{t.reason}</td>
                    <td data-label="状态"><span className="tag warn">待确认（请前往“监控与整理”指定条目）</span></td>
                  </tr>
                ))}
              </tbody>
            </table>
          )
        ) : loading ? (
          <div role="status" aria-label="加载中">
            <Skeleton style={{ width: '90%' }} />
            <Skeleton style={{ width: '82%' }} />
            <Skeleton style={{ width: '88%' }} />
          </div>
        ) : items.length === 0 ? (
          <div className="empty-state">没有匹配的媒体条目</div>
        ) : (
          <table>
            <thead><tr><th>标题</th><th>类型</th><th>年份</th><th>刮削状态</th><th>状态</th><th>操作</th></tr></thead>
            <tbody>
              {items.map((it) => (
                <tr key={it.id}>
                  <td data-label="标题"><strong>{it.title}</strong></td>
                  <td data-label="类型">{it.type}</td>
                  <td data-label="年份">{it.year || '-'}</td>
                  <td data-label="刮削状态"><span className={`tag ${it.scrape_status === 'completed' ? 'ok' : it.scrape_status === 'failed' ? 'err' : 'warn'}`}>{it.scrape_status}</span></td>
                  <td data-label="状态">{it.missing ? <span className="tag err">缺失</span> : <span className="tag ok">正常</span>}</td>
                  <td data-label="操作"><button onClick={() => onSelectItem(it.id)}>详情与编辑</button></td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </div>
    </div>
  )
}
