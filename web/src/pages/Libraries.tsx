import React, { useEffect, useState } from 'react'
import { createPortal } from 'react-dom'
import { api } from '../lib/api'
import { Skeleton } from '../components/Skeleton'
import DirPickerModal from '../components/DirPickerModal'

interface Props {
  onSelectItem: (id: string) => void
}

const LIB_TYPE_LABELS: Record<string, string> = {
  movie: '电影',
  series: '剧集',
  other: '其他',
}

export default function Libraries({ onSelectItem }: Props) {
  const [libs, setLibs] = useState<any[]>([])
  const [items, setItems] = useState<any[]>([])
  const [needsConfirmTasks, setNeedsConfirmTasks] = useState<any[]>([])
  const [search, setSearch] = useState('')
  const [onlyMissing, setOnlyMissing] = useState(false)
  const [onlyNeedsConfirm, setOnlyNeedsConfirm] = useState(false)
  const [libFilter, setLibFilter] = useState('')

  const [createOpen, setCreateOpen] = useState(false)
  const [newName, setNewName] = useState('')
  const [newType, setNewType] = useState('movie')
  const [newPaths, setNewPaths] = useState<string[]>([])
  const [pathDraft, setPathDraft] = useState('')
  const [creating, setCreating] = useState(false)
  const [modalErr, setModalErr] = useState('')

  const [boundDirs, setBoundDirs] = useState<string[]>([])
  const [pickerOpen, setPickerOpen] = useState(false)
  const [err, setErr] = useState('')
  const [msg, setMsg] = useState('')
  const [loading, setLoading] = useState(true)

  const load = async () => {
    setLoading(true)
    try {
      const [l, it, nc, sys] = await Promise.all([
        api('/api/v1/libraries'),
        api(`/api/v1/items?library_id=${encodeURIComponent(libFilter)}&missing=${onlyMissing ? '1' : ''}&q=${encodeURIComponent(search)}`),
        api('/api/v1/organize/tasks?status=needs_confirm'),
        api('/api/v1/system/settings').catch(() => null)
      ])
      setLibs(l || [])
      setItems(it || [])
      setNeedsConfirmTasks(nc || [])
      setBoundDirs(Array.isArray(sys?.media_dirs) ? sys.media_dirs : [])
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

  useEffect(() => {
    if (!createOpen || pickerOpen) return
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') setCreateOpen(false)
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [createOpen, pickerOpen])

  const addPath = (raw: string) => {
    const clean = raw.trim()
    if (!clean) return
    setNewPaths((prev) => (prev.includes(clean) ? prev : [...prev, clean]))
  }

  const removePath = (target: string) => {
    setNewPaths((prev) => prev.filter((p) => p !== target))
  }

  const openCreateModal = () => {
    setModalErr('')
    setCreateOpen(true)
  }

  const createLib = async (e: React.FormEvent) => {
    e.preventDefault()
    const pendingDraft = pathDraft.trim()
    const paths = pendingDraft && !newPaths.includes(pendingDraft)
      ? [...newPaths, pendingDraft]
      : newPaths
    if (paths.length === 0) {
      setModalErr('请至少添加一个媒体库目录路径')
      return
    }
    setCreating(true); setModalErr(''); setErr(''); setMsg('')
    try {
      await api('/api/v1/libraries', {
        method: 'POST',
        body: JSON.stringify({ name: newName.trim(), type: newType, paths })
      })
      setNewName(''); setNewPaths([]); setPathDraft(''); setCreateOpen(false)
      setMsg('媒体库创建成功')
      load()
    } catch (e: any) {
      setModalErr(e.message)
    } finally {
      setCreating(false)
    }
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
      <div className="page-header">
        <div>
          <h1 style={{ margin: 0 }}>媒体库</h1>
          <p className="page-subtitle">配置电影、剧集等媒体库目录与浏览条目，目录归属将同时用于「监控与整理」自动归类。</p>
        </div>
        <button type="button" className="primary" onClick={openCreateModal}>+ 新建媒体库</button>
      </div>
      {err && <div className="alert err">{err}</div>}
      {msg && <div className="alert ok">{msg}</div>}

      <div className="card">
        <div className="card-header">
          <h2>已配置媒体库</h2>
          <span className="tag">{libs.length} 个媒体库</span>
        </div>
        {libs.length === 0 ? (
          <div className="empty-state">
            <div>暂无媒体库，点击右上角「+ 新建媒体库」开始添加。</div>
          </div>
        ) : (
          <div className="table-scroll">
            <table>
              <thead><tr><th>名称</th><th>类型</th><th>目录路径</th><th>条目数</th><th>扫描状态</th><th>操作</th></tr></thead>
              <tbody>
                {libs.map((l) => (
                  <tr key={l.id}>
                    <td data-label="名称"><strong>{l.name}</strong></td>
                    <td data-label="类型"><span className="tag">{LIB_TYPE_LABELS[l.type] || l.type}</span></td>
                    <td data-label="目录路径">
                      {(l.paths || []).length > 0 ? (
                        <ul className="path-list-compact">
                          {(l.paths || []).map((p: string) => (
                            <li key={p}><code>{p}</code></li>
                          ))}
                        </ul>
                      ) : (
                        <span className="muted">-</span>
                      )}
                    </td>
                    <td data-label="条目数">{l.item_count}</td>
                    <td data-label="扫描状态"><span className={`tag ${l.scan_status === 'scanning' ? 'warn' : 'ok'}`}>{l.scan_status}</span></td>
                    <td data-label="操作" className="row">
                      <button onClick={() => scanLib(l.id)}>扫描</button>
                      <button onClick={() => cleanupMissing(l.id)}>清理缺失</button>
                      <button className="danger" onClick={() => deleteLib(l.id)}>删除</button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </div>

      <div className="card">
        <div className="row" style={{ justifyContent: 'space-between', marginBottom: 12 }}>
          <h2 style={{ margin: 0 }}>媒体条目</h2>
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
            <div className="table-scroll">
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
            </div>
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
          <div className="table-scroll">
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
          </div>
        )}
      </div>

      {createOpen && createPortal(
        <div
          className="modal-backdrop"
          role="dialog"
          aria-modal="true"
          aria-label="新建媒体库"
          onClick={(e) => {
            if (e.target === e.currentTarget) setCreateOpen(false)
          }}
        >
          <div className="modal-dialog" style={{ width: 'min(600px, 100%)' }}>
            <div className="modal-header">
              <div>
                <h2 className="modal-title">新建媒体库</h2>
                <p className="modal-subtitle">设置名称、媒体分类并添加包含影音文件的目录</p>
              </div>
              <button type="button" className="modal-close" aria-label="关闭" onClick={() => setCreateOpen(false)}>
                ×
              </button>
            </div>

            {modalErr && <div className="alert err" style={{ marginBottom: 0 }}>{modalErr}</div>}

            <form onSubmit={createLib} className="config-fields" style={{ gap: 16 }}>
              <div className="settings-fields-2col">
                <label>
                  媒体库名称
                  <input
                    value={newName}
                    onChange={(e) => setNewName(e.target.value)}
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
                        aria-checked={newType === opt.value}
                        className={newType === opt.value ? 'active' : ''}
                        onClick={() => setNewType(opt.value)}
                      >
                        {opt.label}
                      </button>
                    ))}
                  </div>
                </div>
              </div>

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
                          addPath(pathDraft)
                          setPathDraft('')
                        }
                      }}
                      placeholder="输入绝对路径如 /media/movies"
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
                    const added = newPaths.includes(dir)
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
                          color: added ? 'var(--primary)' : undefined,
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
                    {newPaths.length} 个路径
                  </span>
                </div>
                {newPaths.length === 0 ? (
                  <div className="path-list-empty">
                    尚未添加目录，请在上方输入路径或点击「浏览目录」添加
                  </div>
                ) : (
                  <ul className="path-list" style={{ maxHeight: 200, overflowY: 'auto' }}>
                    {newPaths.map((p) => (
                      <li key={p} className="path-list-item">
                        <div className="path-list-main">
                          <span aria-hidden="true">📁</span>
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
                <span className="muted" style={{ fontSize: 12 }}>
                  创建后可随时在媒体库列表触发扫描
                </span>
                <div className="row" style={{ gap: 8 }}>
                  <button type="button" onClick={() => setCreateOpen(false)}>取消</button>
                  <button type="submit" className="primary" disabled={creating}>
                    {creating ? '创建中...' : '创建媒体库'}
                  </button>
                </div>
              </div>
            </form>
          </div>
        </div>,
        document.body
      )}

      <DirPickerModal
        open={pickerOpen}
        initialPath={newPaths[newPaths.length - 1] || boundDirs[0] || ''}
        mode="system"
        title="选择媒体库目录"
        onSelect={(dir) => addPath(dir)}
        onClose={() => setPickerOpen(false)}
      />
    </div>
  )
}
