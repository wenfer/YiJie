import React, { useEffect, useState } from 'react'
import { api } from '../lib/api'
import { useToast } from '../hooks/useToast'
import { useConfirm } from '../hooks/useConfirm'
import { mediaTypeLabel, scanStatusLabel, scrapeStatusLabel } from '../lib/labels'
import type { NavKey } from '../layout/nav'
import { Skeleton } from '../components/Skeleton'
import DirPickerModal from '../components/DirPickerModal'
import Modal from '../components/Modal'

interface Props {
  onSelectItem: (id: string) => void
  onNavigate?: (key: NavKey) => void
}

const PAGE_LIMIT = 50

export default function Libraries({ onSelectItem, onNavigate }: Props) {
  const [libs, setLibs] = useState<any[]>([])
  const [items, setItems] = useState<any[]>([])
  const [totalItems, setTotalItems] = useState(0)
  const [offset, setOffset] = useState(0)
  const [needsConfirmCount, setNeedsConfirmCount] = useState(0)

  const [search, setSearch] = useState('')
  const [searchApplied, setSearchApplied] = useState('')
  const [onlyMissing, setOnlyMissing] = useState(false)
  const [libFilter, setLibFilter] = useState('')

  const [modalOpen, setModalOpen] = useState(false)
  const [editingLib, setEditingLib] = useState<any>(null)
  const [libName, setLibName] = useState('')
  const [libType, setLibType] = useState('movie')
  const [scanIntervalMins, setScanIntervalMins] = useState(0)
  const [libPaths, setLibPaths] = useState<string[]>([])
  const [pathDraft, setPathDraft] = useState('')
  const [saving, setSaving] = useState(false)
  const [modalErr, setModalErr] = useState('')

  const [boundDirs, setBoundDirs] = useState<string[]>([])
  const [pickerOpen, setPickerOpen] = useState(false)
  const [loading, setLoading] = useState(true)
  const toast = useToast()
  const confirm = useConfirm()

  const load = async (nextOffset = offset, nextSearch = searchApplied) => {
    setLoading(true)
    try {
      const [l, itRes, nc, sys] = await Promise.all([
        api('/api/v1/libraries'),
        api(
          `/api/v1/items?paged=1&limit=${PAGE_LIMIT}&offset=${nextOffset}&library_id=${encodeURIComponent(libFilter)}&missing=${onlyMissing ? '1' : ''}&q=${encodeURIComponent(nextSearch)}`
        ),
        api('/api/v1/organize/tasks?status=needs_confirm'),
        api('/api/v1/system/settings').catch(() => null)
      ])
      setLibs(l || [])
      if (Array.isArray(itRes)) {
        setItems(itRes)
        setTotalItems(itRes.length)
      } else {
        setItems(itRes?.items || [])
        setTotalItems(itRes?.total ?? 0)
      }
      setNeedsConfirmCount(Array.isArray(nc) ? nc.length : 0)
      setBoundDirs(Array.isArray(sys?.media_dirs) ? sys.media_dirs : [])
    } catch (e: any) {
      toast.err(e.message)
    } finally {
      setLoading(false)
    }
  }

  useEffect(() => {
    setOffset(0)
    load(0, searchApplied)
  }, [libFilter, onlyMissing, searchApplied])

  useEffect(() => {
    if (!libs.some((l) => l.scan_status === 'scanning')) return
    const timer = setTimeout(() => load(offset, searchApplied), 1000)
    return () => clearTimeout(timer)
  }, [libs])

  const addPath = (raw: string) => {
    const clean = raw.trim()
    if (!clean) return
    setLibPaths((prev) => (prev.includes(clean) ? prev : [...prev, clean]))
  }

  const removePath = (target: string) => {
    setLibPaths((prev) => prev.filter((p) => p !== target))
  }

  const openCreateModal = () => {
    setEditingLib(null)
    setLibName('')
    setLibType('movie')
    setScanIntervalMins(0)
    setLibPaths([])
    setPathDraft('')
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
    setModalErr('')
    setModalOpen(true)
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
      if (editingLib) {
        await api(`/api/v1/libraries/${editingLib.id}`, {
          method: 'PUT',
          body: JSON.stringify({ name: libName.trim(), paths, scan_interval_mins: scanIntervalMins })
        })
        toast.ok('媒体库已更新')
      } else {
        await api('/api/v1/libraries', {
          method: 'POST',
          body: JSON.stringify({ name: libName.trim(), type: libType, paths, scan_interval_mins: scanIntervalMins })
        })
        toast.ok('媒体库创建成功')
      }
      setModalOpen(false)
      load(offset, searchApplied)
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
      setTimeout(() => load(offset, searchApplied), 800)
    } catch (e: any) { toast.err(e.message) }
  }

  const scrapeLib = async (id: string) => {
    try {
      await api(`/api/v1/libraries/${id}/scrape`, { method: 'POST' })
      toast.ok('已提交全库批量刮削任务')
    } catch (e: any) { toast.err(e.message) }
  }

  const cleanupMissing = async (id: string) => {
    try {
      const res = await api(`/api/v1/libraries/${id}/cleanup-missing`, { method: 'POST' })
      toast.ok(`已清理 ${res.removed} 条缺失记录`)
      load(offset, searchApplied)
    } catch (e: any) { toast.err(e.message) }
  }

  const deleteLib = async (l: any) => {
    const ok = await confirm({
      title: `删除媒体库「${l.name}」`,
      message: '仅移除媒体库索引记录，不会删除磁盘上的媒体文件。',
      confirmLabel: '删除媒体库',
      destructive: true
    })
    if (!ok) return
    try {
      await api(`/api/v1/libraries/${l.id}`, { method: 'DELETE' })
      toast.ok(`已删除媒体库「${l.name}」`)
      load(0, searchApplied)
    } catch (e: any) { toast.err(e.message) }
  }

  const currentPage = Math.floor(offset / PAGE_LIMIT) + 1
  const totalPages = Math.max(1, Math.ceil(totalItems / PAGE_LIMIT))

  return (
    <div>
      <div className="page-header">
        <div>
          <h1 style={{ margin: 0 }}>媒体库</h1>
          <p className="page-subtitle">管理媒体库目录、触发扫描与批量刮削，并浏览媒体条目。</p>
        </div>
        <button type="button" className="primary" onClick={openCreateModal}>+ 新建媒体库</button>
      </div>

      {needsConfirmCount > 0 && (
        <div className="alert warn row" style={{ justifyContent: 'space-between' }}>
          <span>有 <strong>{needsConfirmCount}</strong> 条待确认的自动整理任务，确认后即可入库。</span>
          {onNavigate && (
            <button type="button" onClick={() => onNavigate('organize')}>前往处理</button>
          )}
        </div>
      )}

      <div className="card">
        <div className="card-header">
          <h2>已配置媒体库</h2>
          <span className="tag">{libs.length} 个</span>
        </div>
        {libs.length === 0 ? (
          <div className="empty-state">
            暂无媒体库，点击右上角「+ 新建媒体库」开始添加。
          </div>
        ) : (
          <div className="table-scroll">
            <table>
              <thead><tr><th>名称</th><th>类型</th><th>目录路径</th><th>自动扫描</th><th>条目数</th><th>扫描状态</th><th>操作</th></tr></thead>
              <tbody>
                {libs.map((l) => (
                  <tr key={l.id}>
                    <td data-label="名称"><strong>{l.name}</strong></td>
                    <td data-label="类型"><span className="tag">{mediaTypeLabel(l.type)}</span></td>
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
                    <td data-label="自动扫描">
                      <span className="tag">
                        {!l.scan_interval_mins ? '手动' : l.scan_interval_mins >= 60 && l.scan_interval_mins % 60 === 0 ? `每 ${l.scan_interval_mins / 60} 小时` : `每 ${l.scan_interval_mins} 分钟`}
                      </span>
                    </td>
                    <td data-label="条目数">{l.item_count}</td>
                    <td data-label="扫描状态">
                      <span className={`tag ${l.scan_status === 'scanning' ? 'warn' : 'ok'}`}>
                        {scanStatusLabel(l.scan_status)}
                      </span>
                    </td>
                    <td data-label="操作" className="row">
                      <button type="button" onClick={() => scanLib(l.id)}>扫描</button>
                      <button type="button" onClick={() => scrapeLib(l.id)}>刮削</button>
                      <button type="button" onClick={() => openEditModal(l)}>编辑</button>
                      <button type="button" onClick={() => cleanupMissing(l.id)}>清理缺失</button>
                      <button type="button" className="danger" onClick={() => deleteLib(l)}>删除</button>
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
          <h2 style={{ margin: 0 }}>媒体条目 <span className="muted" style={{ fontSize: 13, fontWeight: 400 }}>({totalItems})</span></h2>
          <form
            className="row"
            onSubmit={(e) => {
              e.preventDefault()
              setOffset(0)
              setSearchApplied(search.trim())
            }}
          >
            <select value={libFilter} onChange={(e) => setLibFilter(e.target.value)} style={{ width: 150 }}>
              <option value="">全部媒体库</option>
              {libs.map(l => <option key={l.id} value={l.id}>{l.name}</option>)}
            </select>
            <input
              placeholder="按标题搜索..."
              value={search}
              onChange={(e) => setSearch(e.target.value)}
              style={{ width: 200 }}
            />
            <button type="submit">搜索</button>
            <label className="row" style={{ gap: 4 }}>
              <input
                type="checkbox"
                checked={onlyMissing}
                onChange={(e) => setOnlyMissing(e.target.checked)}
                style={{ width: 'auto' }}
              />
              仅看缺失
            </label>
          </form>
        </div>

        {loading ? (
          <div role="status" aria-label="加载中">
            <Skeleton style={{ width: '90%' }} />
            <Skeleton style={{ width: '82%' }} />
            <Skeleton style={{ width: '88%' }} />
          </div>
        ) : items.length === 0 ? (
          <div className="empty-state">没有匹配的媒体条目</div>
        ) : (
          <>
            <div className="table-scroll">
              <table>
                <thead><tr><th>标题</th><th>类型</th><th>年份</th><th>刮削状态</th><th>状态</th><th>操作</th></tr></thead>
                <tbody>
                  {items.map((it) => (
                    <tr key={it.id}>
                      <td data-label="标题"><strong>{it.title}</strong></td>
                      <td data-label="类型">{mediaTypeLabel(it.type)}</td>
                      <td data-label="年份">{it.year || '-'}</td>
                      <td data-label="刮削状态">
                        <span className={`tag ${it.scrape_status === 'completed' ? 'ok' : it.scrape_status === 'failed' ? 'err' : 'warn'}`}>
                          {scrapeStatusLabel(it.scrape_status)}
                        </span>
                      </td>
                      <td data-label="状态">{it.missing ? <span className="tag err">缺失</span> : <span className="tag ok">正常</span>}</td>
                      <td data-label="操作"><button type="button" onClick={() => onSelectItem(it.id)}>详情与编辑</button></td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>

            {totalItems > PAGE_LIMIT && (
              <div className="row" style={{ justifyContent: 'space-between', marginTop: 12 }}>
                <span className="muted" style={{ fontSize: 12 }}>
                  第 {currentPage} / {totalPages} 页（共 {totalItems} 条）
                </span>
                <div className="row" style={{ gap: 8 }}>
                  <button
                    type="button"
                    disabled={offset === 0}
                    onClick={() => {
                      const prev = Math.max(0, offset - PAGE_LIMIT)
                      setOffset(prev)
                      load(prev, searchApplied)
                    }}
                  >
                    上一页
                  </button>
                  <button
                    type="button"
                    disabled={offset + PAGE_LIMIT >= totalItems}
                    onClick={() => {
                      const next = offset + PAGE_LIMIT
                      setOffset(next)
                      load(next, searchApplied)
                    }}
                  >
                    下一页
                  </button>
                </div>
              </div>
            )}
          </>
        )}
      </div>

      <Modal
        open={modalOpen}
        title={editingLib ? '编辑媒体库' : '新建媒体库'}
        width="min(600px, 100%)"
        dismissOnBackdrop={libName.trim() === '' && libPaths.length === 0 && !editingLib}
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
