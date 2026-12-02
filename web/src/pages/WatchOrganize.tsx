import React, { useEffect, useState } from 'react'
import { createPortal } from 'react-dom'
import { api } from '../lib/api'
import DirPickerModal from '../components/DirPickerModal'

export default function WatchOrganize() {
  const [dirs, setDirs] = useState<any[]>([])
  const [libs, setLibs] = useState<any[]>([])
  const [tasks, setTasks] = useState<any[]>([])
  const [previews, setPreviews] = useState<any[]>([])

  const [createOpen, setCreateOpen] = useState(false)
  const [creating, setCreating] = useState(false)
  const [modalErr, setModalErr] = useState('')
  const [name, setName] = useState('')
  const [sourcePath, setSourcePath] = useState('')
  const [targetRoot, setTargetRoot] = useState('')
  const [mode, setMode] = useState('hardlink')
  const [autoExec, setAutoExec] = useState(false)

  const [confirmTask, setConfirmTask] = useState<any>(null)
  const [confirmTitle, setConfirmTitle] = useState('')
  const [confirmYear, setConfirmYear] = useState('')
  const [confirmType, setConfirmType] = useState('Movie')
  const [confirmSaving, setConfirmSaving] = useState(false)

  const [err, setErr] = useState('')
  const [msg, setMsg] = useState('')
  const [pickerTarget, setPickerTarget] = useState<'source' | 'target' | null>(null)

  const load = async () => {
    try {
      const [d, l, t] = await Promise.all([
        api('/api/v1/watch-dirs'),
        api('/api/v1/libraries'),
        api('/api/v1/organize/tasks')
      ])
      setDirs(d || [])
      setLibs(l || [])
      setTasks(t || [])
      setErr('')
    } catch (e: any) { setErr(e.message) }
  }

  useEffect(() => { load() }, [])

  useEffect(() => {
    if (pickerTarget !== null) return
    if (!createOpen && !confirmTask) return
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        if (confirmTask) setConfirmTask(null)
        else if (createOpen) setCreateOpen(false)
      }
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [createOpen, confirmTask, pickerTarget])

  const findLibraryForPath = (targetPath?: string) => {
    if (!targetPath) return null
    const clean = targetPath.replace(/\/+$/, '')
    let bestLib: any = null
    let bestLen = -1
    for (const l of libs) {
      for (const p of (l.paths || [])) {
        const root = String(p || '').replace(/\/+$/, '')
        if (!root) continue
        if ((clean === root || clean.startsWith(root + '/')) && root.length > bestLen) {
          bestLib = l
          bestLen = root.length
        }
      }
    }
    return bestLib
  }

  const openCreateModal = () => {
    setModalErr('')
    setCreateOpen(true)
  }

  const createDir = async (e: React.FormEvent) => {
    e.preventDefault()
    setCreating(true); setModalErr(''); setErr(''); setMsg('')
    try {
      await api('/api/v1/watch-dirs', {
        method: 'POST',
        body: JSON.stringify({
          name: name.trim(),
          source_path: sourcePath.trim(),
          target_root_path: targetRoot.trim(),
          mode,
          auto_execute: autoExec
        })
      })
      setName(''); setSourcePath(''); setTargetRoot(''); setAutoExec(false); setCreateOpen(false)
      setMsg('监控目录已保存')
      load()
    } catch (e: any) {
      setModalErr(e.message)
    } finally {
      setCreating(false)
    }
  }

  const previewDir = async (id: string) => {
    setErr(''); setMsg('')
    try {
      const p = await api(`/api/v1/watch-dirs/${id}/preview`)
      setPreviews(p || [])
      setMsg(`预览完成，共发现 ${(p || []).length} 个待整理文件（未改动磁盘）`)
    } catch (e: any) { setErr(e.message) }
  }

  const pollNow = async () => {
    setErr(''); setMsg('')
    try {
      const r = await api('/api/v1/watch-dirs/poll', { method: 'POST' })
      setMsg(`触发检查完成，新建 ${r.created} 个整理任务`)
      load()
    } catch (e: any) { setErr(e.message) }
  }

  const runAction = async (id: string, action: 'execute' | 'rollback') => {
    setErr(''); setMsg('')
    try {
      await api(`/api/v1/organize/tasks/${id}/${action}`, { method: 'POST' })
      setMsg(action === 'execute' ? '整理执行成功' : '已安全回滚')
      load()
    } catch (e: any) { setErr(e.message) }
  }

  const submitConfirm = async (e: React.FormEvent) => {
    e.preventDefault()
    if (!confirmTask) return
    setConfirmSaving(true); setErr(''); setMsg('')
    try {
      await api(`/api/v1/organize/tasks/${confirmTask.id}/confirm`, {
        method: 'POST',
        body: JSON.stringify({
          title: confirmTitle.trim(),
          year: confirmYear ? parseInt(confirmYear, 10) : 0,
          type: confirmType,
          season: confirmTask.parsed_season || 0,
          episode: confirmTask.parsed_episode || 0
        })
      })
      setConfirmTask(null)
      setMsg('已人工确认，可执行整理')
      load()
    } catch (e: any) {
      setErr(e.message)
    } finally {
      setConfirmSaving(false)
    }
  }

  const movieLib = libs.find((l) => l.type === 'movie' && l.paths?.length) || libs.find((l) => l.type === 'other' && l.paths?.length)
  const seriesLib = libs.find((l) => l.type === 'series' && l.paths?.length) || libs.find((l) => l.type === 'other' && l.paths?.length)

  return (
    <div>
      <div className="page-header">
        <div>
          <h1 style={{ margin: 0 }}>监控与整理</h1>
          <p className="page-subtitle">
            整理无需绑定媒体库，系统会根据片源类型自动归类到「媒体库」中配置好的对应目录并自动触发扫描入库。
          </p>
        </div>
        <div className="row" style={{ flexShrink: 0 }}>
          <button type="button" onClick={pollNow}>立即检查监控目录</button>
          <button type="button" className="primary" onClick={openCreateModal}>+ 新增监控目录</button>
        </div>
      </div>
      {err && <div className="alert err">{err}</div>}
      {msg && <div className="alert ok">{msg}</div>}

      <div className="card">
        <div className="card-header">
          <div>
            <h2>监控目录列表</h2>
            <div className="muted">
              当前自动归类去向：电影 → {movieLib ? <code>{movieLib.paths[0]}</code> : <span className="tag warn">未配置电影库目录</span>}
              {' · '}剧集 → {seriesLib ? <code>{seriesLib.paths[0]}</code> : <span className="tag warn">未配置剧集库目录</span>}
            </div>
          </div>
          <span className="tag">{dirs.length} 个监控目录</span>
        </div>
        {dirs.length === 0 ? (
          <div className="empty-state">暂无监控目录，点击右上角「+ 新增监控目录」开始配置。</div>
        ) : (
          <div className="table-scroll">
            <table>
              <thead><tr><th>名称</th><th>源路径</th><th>归类目标 / 归属媒体库</th><th>方式</th><th>状态</th><th>操作</th></tr></thead>
              <tbody>
                {dirs.map((d) => {
                  const matchedLib = d.target_root_path ? findLibraryForPath(d.target_root_path) : null
                  return (
                    <tr key={d.id}>
                      <td data-label="名称"><strong>{d.name}</strong></td>
                      <td data-label="源路径"><code>{d.source_path}</code></td>
                      <td data-label="归类目标 / 归属媒体库">
                        {d.target_root_path ? (
                          <div className="tag-group">
                            <code>{d.target_root_path}</code>
                            {matchedLib && <span className="tag ok">{matchedLib.name}</span>}
                          </div>
                        ) : (
                          <span className="tag ok">自动按媒体库配置归类</span>
                        )}
                      </td>
                      <td data-label="方式">{d.mode}</td>
                      <td data-label="状态"><span className={`tag ${d.status === 'active' ? 'ok' : 'err'}`}>{d.status}</span></td>
                      <td data-label="操作" className="row">
                        <button onClick={() => previewDir(d.id)}>只读预览</button>
                        <button className="danger" onClick={async () => { await api(`/api/v1/watch-dirs/${d.id}`, { method: 'DELETE' }); load() }}>删除</button>
                      </td>
                    </tr>
                  )
                })}
              </tbody>
            </table>
          </div>
        )}
      </div>

      {previews.length > 0 && (
        <div className="card">
          <div className="card-header">
            <h2>预览结果（只读，未修改磁盘）</h2>
            <button type="button" onClick={() => setPreviews([])}>收起预览</button>
          </div>
          <div className="table-scroll">
            <table>
              <thead><tr><th>源文件</th><th>识别结果</th><th>归属媒体库</th><th>目标路径</th><th>状态</th></tr></thead>
              <tbody>
                {previews.map((p, idx) => {
                  const libName = p.target_library_name || findLibraryForPath(p.target_path)?.name || ''
                  return (
                    <tr key={idx}>
                      <td data-label="源文件"><code>{p.source_path}</code></td>
                      <td data-label="识别结果">{p.parsed_title} {p.parsed_year ? `(${p.parsed_year})` : ''}</td>
                      <td data-label="归属媒体库">{libName ? <span className="tag ok">{libName}</span> : <span className="muted">未关联媒体库</span>}</td>
                      <td data-label="目标路径"><code>{p.target_path || '-'}</code></td>
                      <td data-label="状态">{p.conflict ? <span className="tag warn">冲突跳过</span> : p.needs_confirm ? <span className="tag warn">待确认</span> : p.target_path ? <span className="tag ok">可执行</span> : <span className="tag err">{p.reason || '不可用'}</span>}</td>
                    </tr>
                  )
                })}
              </tbody>
            </table>
          </div>
        </div>
      )}

      <div className="card">
        <div className="card-header">
          <h2>整理任务与回滚日志</h2>
          <span className="tag">{tasks.length} 条记录</span>
        </div>
        {tasks.length === 0 ? <div className="empty-state">暂无整理任务</div> : (
          <div className="table-scroll">
            <table>
              <thead><tr><th>标题</th><th>归属媒体库</th><th>方式</th><th>目标路径</th><th>状态 / 说明</th><th>操作</th></tr></thead>
              <tbody>
                {tasks.map((t) => {
                  const libName = t.target_library_name || findLibraryForPath(t.target_path)?.name || ''
                  return (
                    <tr key={t.id}>
                      <td data-label="标题">{t.parsed_title}</td>
                      <td data-label="归属媒体库">{libName ? <span className="tag ok">{libName}</span> : <span className="muted">-</span>}</td>
                      <td data-label="方式">{t.actual_mode || t.planned_mode}</td>
                      <td data-label="目标路径"><code>{t.target_path || '-'}</code></td>
                      <td data-label="状态 / 说明"><span className={`tag ${t.status === 'completed' ? 'ok' : t.status === 'failed' ? 'err' : 'warn'}`}>{t.status}</span> {t.reason}</td>
                      <td data-label="操作" className="row">
                        {t.status === 'needs_confirm' && <button onClick={() => { setConfirmTask(t); setConfirmTitle(t.parsed_title); setConfirmYear(t.parsed_year ? String(t.parsed_year) : ''); setConfirmType(t.parsed_type === 'Episode' ? 'Episode' : 'Movie') }}>指定条目</button>}
                        {(t.status === 'pending' || t.status === 'failed') && <button className="primary" onClick={() => runAction(t.id, 'execute')}>执行</button>}
                        {t.status === 'completed' && t.actual_mode !== 'copy' && <button className="danger" onClick={() => runAction(t.id, 'rollback')}>单条回滚</button>}
                        {t.status === 'completed' && t.actual_mode === 'copy' && <span className="muted">copy 不可回滚</span>}
                      </td>
                    </tr>
                  )
                })}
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
          aria-label="新增监控目录"
          onClick={(e) => {
            if (e.target === e.currentTarget) setCreateOpen(false)
          }}
        >
          <div className="modal-dialog" style={{ width: 'min(600px, 100%)' }}>
            <div className="modal-header">
              <div>
                <h2 className="modal-title">新增监控目录</h2>
                <p className="modal-subtitle">无需绑定媒体库，文件将按类型自动归类到对应媒体库目录</p>
              </div>
              <button type="button" className="modal-close" aria-label="关闭" onClick={() => setCreateOpen(false)}>
                ×
              </button>
            </div>

            {modalErr && <div className="alert err" style={{ marginBottom: 0 }}>{modalErr}</div>}

            <form onSubmit={createDir} className="config-fields" style={{ gap: 16 }}>
              <label>
                规则名称
                <input
                  value={name}
                  onChange={(e) => setName(e.target.value)}
                  placeholder="如：统一下载目录"
                  required
                />
              </label>

              <div>
                <label>
                  监控源路径
                  <div className="input-action-row">
                    <input
                      value={sourcePath}
                      onChange={(e) => setSourcePath(e.target.value)}
                      placeholder="输入或浏览下载目录，如 /downloads"
                      required
                    />
                    <button type="button" onClick={() => setPickerTarget('source')}>
                      浏览目录
                    </button>
                  </div>
                </label>
              </div>

              <div>
                <label>
                  指定输出目录（可选，留空自动归类）
                  <div className="input-action-row">
                    <input
                      value={targetRoot}
                      onChange={(e) => setTargetRoot(e.target.value)}
                      placeholder="留空按电影/剧集自动归类到媒体库"
                    />
                    {targetRoot && (
                      <button type="button" onClick={() => setTargetRoot('')}>
                        清空
                      </button>
                    )}
                    <button type="button" onClick={() => setPickerTarget('target')}>
                      浏览目录
                    </button>
                  </div>
                </label>
              </div>

              <div>
                <span style={{ display: 'block', fontSize: 13, color: 'var(--text-secondary)', fontWeight: 600 }}>
                  整理方式
                </span>
                <div className="segmented-full" role="radiogroup" aria-label="整理方式">
                  {[
                    { value: 'hardlink', label: '硬链接（默认）' },
                    { value: 'move', label: '移动' },
                    { value: 'copy', label: '复制' },
                  ].map((opt) => (
                    <button
                      key={opt.value}
                      type="button"
                      role="radio"
                      aria-checked={mode === opt.value}
                      className={mode === opt.value ? 'active' : ''}
                      onClick={() => setMode(opt.value)}
                    >
                      {opt.label}
                    </button>
                  ))}
                </div>
              </div>

              <label className="toggle-card">
                <div>
                  <div className="toggle-card-title">文件稳定后自动执行整理</div>
                  <div className="toggle-card-desc">检测到下载完成且文件大小在稳定窗口内无变化后自动归类入库</div>
                </div>
                <input
                  type="checkbox"
                  className="switch-input"
                  checked={autoExec}
                  onChange={(e) => setAutoExec(e.target.checked)}
                />
              </label>

              <div className="modal-footer">
                <span className="muted" style={{ fontSize: 12 }}>
                  {targetRoot.trim() ? '使用指定输出目录' : '自动按媒体库配置归类'}
                </span>
                <div className="row" style={{ gap: 8 }}>
                  <button type="button" onClick={() => setCreateOpen(false)}>取消</button>
                  <button type="submit" className="primary" disabled={creating}>
                    {creating ? '保存中...' : '保存目录'}
                  </button>
                </div>
              </div>
            </form>
          </div>
        </div>,
        document.body
      )}

      {confirmTask && createPortal(
        <div
          className="modal-backdrop"
          role="dialog"
          aria-modal="true"
          aria-label="人工确认识别"
          onClick={(e) => {
            if (e.target === e.currentTarget) setConfirmTask(null)
          }}
        >
          <div className="modal-dialog" style={{ width: 'min(540px, 100%)' }}>
            <div className="modal-header">
              <div>
                <h2 className="modal-title">人工确认识别</h2>
                <p className="modal-subtitle">修正片源类型与标题后将重新计算归类目录</p>
              </div>
              <button type="button" className="modal-close" aria-label="关闭" onClick={() => setConfirmTask(null)}>
                ×
              </button>
            </div>

            <div className="inset-panel" style={{ fontSize: 12 }}>
              源文件：<code>{confirmTask.source_path}</code>
            </div>

            <form onSubmit={submitConfirm} className="config-fields" style={{ gap: 14 }}>
              <div>
                <span style={{ display: 'block', fontSize: 13, color: 'var(--text-secondary)', fontWeight: 600 }}>
                  片源类型
                </span>
                <div className="segmented-full" role="radiogroup" aria-label="片源类型">
                  {[
                    { value: 'Movie', label: '电影' },
                    { value: 'Episode', label: '剧集' },
                  ].map((opt) => (
                    <button
                      key={opt.value}
                      type="button"
                      role="radio"
                      aria-checked={confirmType === opt.value}
                      className={confirmType === opt.value ? 'active' : ''}
                      onClick={() => setConfirmType(opt.value)}
                    >
                      {opt.label}
                    </button>
                  ))}
                </div>
              </div>

              <div className="settings-fields-2col">
                <label>
                  标题
                  <input value={confirmTitle} onChange={(e) => setConfirmTitle(e.target.value)} placeholder="片名" required />
                </label>
                <label>
                  年份
                  <input type="number" value={confirmYear} onChange={(e) => setConfirmYear(e.target.value)} placeholder="如 2024" />
                </label>
              </div>

              <div className="modal-footer">
                <span className="muted" style={{ fontSize: 12 }}>确认后任务将进入待执行状态</span>
                <div className="row" style={{ gap: 8 }}>
                  <button type="button" onClick={() => setConfirmTask(null)}>取消</button>
                  <button type="submit" className="primary" disabled={confirmSaving}>
                    {confirmSaving ? '确认中...' : '确认'}
                  </button>
                </div>
              </div>
            </form>
          </div>
        </div>,
        document.body
      )}

      <DirPickerModal
        open={pickerTarget !== null}
        initialPath={pickerTarget === 'source' ? sourcePath : targetRoot}
        mode="system"
        title={pickerTarget === 'source' ? '选择监控源目录' : '选择整理目标根目录'}
        onSelect={(dir) => {
          if (pickerTarget === 'source') setSourcePath(dir)
          else if (pickerTarget === 'target') setTargetRoot(dir)
        }}
        onClose={() => setPickerTarget(null)}
      />
    </div>
  )
}
