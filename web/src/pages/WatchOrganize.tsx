import React, { useEffect, useState } from 'react'
import { api } from '../lib/api'
import { useToast } from '../hooks/useToast'
import { useConfirm } from '../hooks/useConfirm'
import { organizeModeLabel, organizeStatusLabel, watchStatusLabel } from '../lib/labels'
import DirPickerModal from '../components/DirPickerModal'
import Modal from '../components/Modal'
import LoadingButton from '../components/LoadingButton'

export default function WatchOrganize() {
  const [tab, setTab] = useState<'tasks' | 'dirs'>('tasks')
  const [dirs, setDirs] = useState<any[]>([])
  const [libs, setLibs] = useState<any[]>([])
  const [tasks, setTasks] = useState<any[]>([])
  const [previews, setPreviews] = useState<any[]>([])
  const [taskStatusFilter, setTaskStatusFilter] = useState('')

  const [modalOpen, setModalOpen] = useState(false)
  const [editingDir, setEditingDir] = useState<any>(null)
  const [saving, setSaving] = useState(false)
  const [modalErr, setModalErr] = useState('')
  const [name, setName] = useState('')
  const [sourcePath, setSourcePath] = useState('')
  const [targetRoot, setTargetRoot] = useState('')
  const [mode, setMode] = useState('hardlink')
  const [minSizeMB, setMinSizeMB] = useState('50')
  const [stableSeconds, setStableSeconds] = useState('15')
  const [autoExec, setAutoExec] = useState(false)

  const [confirmTask, setConfirmTask] = useState<any>(null)
  const [confirmTitle, setConfirmTitle] = useState('')
  const [confirmYear, setConfirmYear] = useState('')
  const [confirmType, setConfirmType] = useState('Movie')
  const [confirmSaving, setConfirmSaving] = useState(false)

  const [pickerTarget, setPickerTarget] = useState<'source' | 'target' | null>(null)
  const toast = useToast()
  const confirm = useConfirm()

  const load = async (statusFilter = taskStatusFilter) => {
    try {
      const taskUrl = statusFilter
        ? `/api/v1/organize/tasks?status=${encodeURIComponent(statusFilter)}`
        : '/api/v1/organize/tasks'
      const [d, l, t] = await Promise.all([
        api('/api/v1/watch-dirs'),
        api('/api/v1/libraries'),
        api(taskUrl)
      ])
      setDirs(d || [])
      setLibs(l || [])
      setTasks(t || [])
    } catch (e: any) { toast.err(e.message) }
  }

  useEffect(() => { load(taskStatusFilter) }, [taskStatusFilter])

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
    setEditingDir(null)
    setName('')
    setSourcePath('')
    setTargetRoot('')
    setMode('hardlink')
    setMinSizeMB('50')
    setStableSeconds('15')
    setAutoExec(false)
    setModalErr('')
    setModalOpen(true)
  }

  const openEditModal = (d: any) => {
    setEditingDir(d)
    setName(d.name || '')
    setSourcePath(d.source_path || '')
    setTargetRoot(d.target_root_path || '')
    setMode(d.mode || 'hardlink')
    setMinSizeMB(String(d.min_size_mb ?? 50))
    setStableSeconds(String(d.stable_seconds ?? 15))
    setAutoExec(Boolean(d.auto_execute))
    setModalErr('')
    setModalOpen(true)
  }

  const saveWatchDir = async (e: React.FormEvent) => {
    e.preventDefault()
    setSaving(true)
    setModalErr('')
    const parsedMinSize = parseInt(minSizeMB, 10)
    const parsedStable = parseInt(stableSeconds, 10)
    const payload = {
      name: name.trim(),
      source_path: sourcePath.trim(),
      target_root_path: targetRoot.trim(),
      mode,
      min_size_mb: Number.isFinite(parsedMinSize) && parsedMinSize >= 0 ? parsedMinSize : 50,
      stable_seconds: Number.isFinite(parsedStable) && parsedStable >= 0 ? parsedStable : 15,
      auto_execute: autoExec,
      enabled: editingDir ? Boolean(editingDir.enabled ?? true) : true
    }
    try {
      if (editingDir) {
        await api(`/api/v1/watch-dirs/${editingDir.id}`, {
          method: 'PUT',
          body: JSON.stringify(payload)
        })
        toast.ok('监控目录已更新')
      } else {
        await api('/api/v1/watch-dirs', {
          method: 'POST',
          body: JSON.stringify(payload)
        })
        toast.ok('监控目录已保存')
      }
      setModalOpen(false)
      load()
    } catch (e: any) {
      setModalErr(e.message)
    } finally {
      setSaving(false)
    }
  }

  const deleteDir = async (d: any) => {
    const ok = await confirm({
      title: `删除监控目录「${d.name}」`,
      message: '移除后将停止对该目录的新增文件扫描。',
      confirmLabel: '删除目录',
      destructive: true
    })
    if (!ok) return
    try {
      await api(`/api/v1/watch-dirs/${d.id}`, { method: 'DELETE' })
      toast.ok(`已删除监控目录「${d.name}」`)
      load()
    } catch (e: any) { toast.err(e.message) }
  }

  const previewDir = async (id: string) => {
    try {
      const p = await api(`/api/v1/watch-dirs/${id}/preview`)
      setPreviews(p || [])
      setTab('dirs')
      toast.ok(`预览完成，发现 ${(p || []).length} 个待整理文件`)
    } catch (e: any) { toast.err(e.message) }
  }

  const pollNow = async () => {
    try {
      const r = await api('/api/v1/watch-dirs/poll', { method: 'POST' })
      toast.ok(`检查完成，新建 ${r.created} 个整理任务`)
      load()
    } catch (e: any) { toast.err(e.message) }
  }

  const runAction = async (id: string, action: 'execute' | 'rollback') => {
    try {
      await api(`/api/v1/organize/tasks/${id}/${action}`, { method: 'POST' })
      toast.ok(action === 'execute' ? '整理执行成功' : '已安全回滚')
      load()
    } catch (e: any) { toast.err(e.message) }
  }

  const executeAllPending = async () => {
    try {
      const r = await api('/api/v1/organize/tasks/execute-pending', { method: 'POST' })
      toast.ok(`批量执行完成：成功 ${r.executed} 条${r.failed ? `，失败 ${r.failed} 条` : ''}`)
      load()
    } catch (e: any) { toast.err(e.message) }
  }

  const submitConfirm = async (e: React.FormEvent) => {
    e.preventDefault()
    if (!confirmTask) return
    setConfirmSaving(true)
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
      toast.ok('已人工确认，可执行整理')
      load()
    } catch (e: any) {
      toast.err(e.message)
    } finally {
      setConfirmSaving(false)
    }
  }

  const movieLib = libs.find((l) => l.type === 'movie' && l.paths?.length) || libs.find((l) => l.type === 'other' && l.paths?.length)
  const seriesLib = libs.find((l) => l.type === 'series' && l.paths?.length) || libs.find((l) => l.type === 'other' && l.paths?.length)
  const pendingCount = tasks.filter((t) => t.status === 'pending').length

  return (
    <div>
      <div className="page-header has-tabs">
        <h1 style={{ margin: 0 }}>监控与整理</h1>
        <div className="segmented-inline page-header-tabs" role="tablist" aria-label="监控与整理视图">
          <button type="button" role="tab" aria-selected={tab === 'tasks'} className={tab === 'tasks' ? 'active' : ''} onClick={() => setTab('tasks')}>
            整理任务 ({tasks.length})
          </button>
          <button type="button" role="tab" aria-selected={tab === 'dirs'} className={tab === 'dirs' ? 'active' : ''} onClick={() => setTab('dirs')}>
            监控目录 ({dirs.length})
          </button>
        </div>
        <div className="page-header-actions">
          <button type="button" onClick={pollNow}>立即检查</button>
          <button type="button" className="primary" onClick={openCreateModal}>+ 新增监控目录</button>
        </div>
      </div>

      {tab === 'dirs' && (
      <>
      <div className="card">
        <div className="card-header">
          <div>
            <h2>监控目录</h2>
            <div className="muted" style={{ fontSize: 12 }}>
              默认归类：电影 → {movieLib ? <code>{movieLib.paths[0]}</code> : <span className="tag warn">未配置电影库</span>}
              {' · '}剧集 → {seriesLib ? <code>{seriesLib.paths[0]}</code> : <span className="tag warn">未配置剧集库</span>}
            </div>
          </div>
          <span className="tag">{dirs.length} 个</span>
        </div>
        {dirs.length === 0 ? (
          <div className="empty-state">暂无监控目录</div>
        ) : (
          <div className="table-scroll">
            <table>
              <thead>
                <tr>
                  <th className="col-title">名称</th>
                  <th className="col-path">源路径</th>
                  <th className="col-path">目标目录</th>
                  <th className="col-nowrap">方式</th>
                  <th className="col-nowrap">状态</th>
                  <th className="col-actions">操作</th>
                </tr>
              </thead>
              <tbody>
                {dirs.map((d) => {
                  const matchedLib = d.target_root_path ? findLibraryForPath(d.target_root_path) : null
                  return (
                    <tr key={d.id}>
                      <td data-label="名称" className="col-title"><strong>{d.name}</strong></td>
                      <td data-label="源路径" className="col-path"><code>{d.source_path}</code></td>
                      <td data-label="目标目录" className="col-path">
                        {d.target_root_path ? (
                          <div className="tag-group">
                            <code>{d.target_root_path}</code>
                            {matchedLib && <span className="tag ok">{matchedLib.name}</span>}
                          </div>
                        ) : (
                          <span className="tag ok">自动归类</span>
                        )}
                      </td>
                      <td data-label="方式" className="col-nowrap">{organizeModeLabel(d.mode)}</td>
                      <td data-label="状态" className="col-nowrap">
                        <span className={`tag ${d.status === 'active' ? 'ok' : 'err'}`}>{watchStatusLabel(d.status)}</span>
                      </td>
                      <td data-label="操作" className="col-actions">
                        <div className="table-actions">
                          <button type="button" onClick={() => previewDir(d.id)}>预览</button>
                          <button type="button" onClick={() => openEditModal(d)}>编辑</button>
                          <button type="button" className="danger" onClick={() => deleteDir(d)}>删除</button>
                        </div>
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
            <h2>预览结果（只读）</h2>
            <button type="button" onClick={() => setPreviews([])}>收起</button>
          </div>
          <div className="table-scroll">
            <table>
              <thead>
                <tr>
                  <th className="col-path">源文件</th>
                  <th className="col-title">识别结果</th>
                  <th className="col-nowrap">归属媒体库</th>
                  <th className="col-path">目标路径</th>
                  <th className="col-nowrap">状态</th>
                </tr>
              </thead>
              <tbody>
                {previews.map((p, idx) => {
                  const libName = p.target_library_name || findLibraryForPath(p.target_path)?.name || ''
                  return (
                    <tr key={idx}>
                      <td data-label="源文件" className="col-path"><code>{p.source_path}</code></td>
                      <td data-label="识别结果" className="col-title">{p.parsed_title} {p.parsed_year ? `(${p.parsed_year})` : ''}</td>
                      <td data-label="归属媒体库" className="col-nowrap">{libName ? <span className="tag ok">{libName}</span> : <span className="muted">未关联</span>}</td>
                      <td data-label="目标路径" className="col-path"><code>{p.target_path || '-'}</code></td>
                      <td data-label="状态" className="col-nowrap">{p.conflict ? <span className="tag warn">冲突跳过</span> : p.needs_confirm ? <span className="tag warn">待确认</span> : p.target_path ? <span className="tag ok">可执行</span> : <span className="tag err tag-wrap">{p.reason || '不可用'}</span>}</td>
                    </tr>
                  )
                })}
              </tbody>
            </table>
          </div>
        </div>
      )}
      </>
      )}

      {tab === 'tasks' && (
      <div className="card">
        <div className="card-header">
          <div className="row" style={{ gap: 10 }}>
            <h2 style={{ margin: 0 }}>整理任务</h2>
            <span className="tag">{tasks.length} 条</span>
          </div>
          <div className="row" style={{ gap: 8 }}>
            <select
              value={taskStatusFilter}
              onChange={(e) => setTaskStatusFilter(e.target.value)}
              style={{ width: 130, minHeight: 34, height: 34 }}
            >
              <option value="">全部状态</option>
              <option value="needs_confirm">待确认</option>
              <option value="pending">待执行</option>
              <option value="completed">已完成</option>
              <option value="failed">失败</option>
              <option value="rolled_back">已回滚</option>
            </select>
            {pendingCount > 0 && (
              <button type="button" className="primary" onClick={executeAllPending}>
                执行全部待处理 ({pendingCount})
              </button>
            )}
          </div>
        </div>
        {tasks.length === 0 ? <div className="empty-state">暂无整理任务</div> : (
          <div className="table-scroll">
            <table>
              <thead>
                <tr>
                  <th className="col-title">标题</th>
                  <th className="col-nowrap">归属媒体库</th>
                  <th className="col-nowrap">方式</th>
                  <th className="col-path">目标路径</th>
                  <th className="col-text">状态</th>
                  <th className="col-actions">操作</th>
                </tr>
              </thead>
              <tbody>
                {tasks.map((t) => {
                  const libName = t.target_library_name || findLibraryForPath(t.target_path)?.name || ''
                  return (
                    <tr key={t.id}>
                      <td data-label="标题" className="col-title">{t.parsed_title}</td>
                      <td data-label="归属媒体库" className="col-nowrap">{libName ? <span className="tag ok">{libName}</span> : <span className="muted">-</span>}</td>
                      <td data-label="方式" className="col-nowrap">{organizeModeLabel(t.actual_mode || t.planned_mode)}</td>
                      <td data-label="目标路径" className="col-path"><code>{t.target_path || '-'}</code></td>
                      <td data-label="状态" className="col-text">
                        <span className={`tag ${t.status === 'completed' ? 'ok' : t.status === 'failed' ? 'err' : 'warn'}`}>
                          {organizeStatusLabel(t.status)}
                        </span>
                        {t.reason ? <span className="muted" style={{ marginLeft: 6, fontSize: 12 }}>{t.reason}</span> : null}
                      </td>
                      <td data-label="操作" className="col-actions">
                        <div className="table-actions">
                          {t.status === 'needs_confirm' && (
                            <button type="button" onClick={() => { setConfirmTask(t); setConfirmTitle(t.parsed_title); setConfirmYear(t.parsed_year ? String(t.parsed_year) : ''); setConfirmType(t.parsed_type === 'Episode' ? 'Episode' : 'Movie') }}>
                              指定条目
                            </button>
                          )}
                          {(t.status === 'pending' || t.status === 'failed') && (
                            <button type="button" className="tinted" onClick={() => runAction(t.id, 'execute')}>执行</button>
                          )}
                          {t.status === 'completed' && t.actual_mode !== 'copy' && (
                            <button type="button" className="danger" onClick={() => runAction(t.id, 'rollback')}>回滚</button>
                          )}
                          {t.status === 'completed' && t.actual_mode === 'copy' && (
                            <span className="muted" style={{ fontSize: 12 }}>复制不可回滚</span>
                          )}
                        </div>
                      </td>
                    </tr>
                  )
                })}
              </tbody>
            </table>
          </div>
        )}
      </div>
      )}

      <Modal
        open={modalOpen}
        title={editingDir ? '编辑监控目录' : '新增监控目录'}
        width="min(600px, 100%)"
        dismissOnBackdrop={name.trim() === '' && sourcePath.trim() === '' && !editingDir}
        onClose={() => setModalOpen(false)}
      >
        {modalErr && <div className="alert err" style={{ marginBottom: 0 }}>{modalErr}</div>}

        <form onSubmit={saveWatchDir} className="config-fields" style={{ gap: 14 }}>
          <label>
            规则名称
            <input
              value={name}
              onChange={(e) => setName(e.target.value)}
              placeholder="如：统一下载目录"
              required
            />
          </label>

          <label>
            监控源路径
            <div className="input-action-row">
              <input
                value={sourcePath}
                onChange={(e) => setSourcePath(e.target.value)}
                placeholder="/downloads"
                required
              />
              <button type="button" onClick={() => setPickerTarget('source')}>浏览目录</button>
            </div>
          </label>

          <label>
            输出目录
            <div className="input-action-row">
              <input
                value={targetRoot}
                onChange={(e) => setTargetRoot(e.target.value)}
                placeholder="留空按媒体库配置归类"
              />
              {targetRoot && (
                <button type="button" onClick={() => setTargetRoot('')}>清空</button>
              )}
              <button type="button" onClick={() => setPickerTarget('target')}>浏览目录</button>
            </div>
          </label>

          <div>
            <span style={{ display: 'block', fontSize: 13, color: 'var(--text-secondary)', fontWeight: 600 }}>
              整理方式
            </span>
            <div className="segmented-full" role="radiogroup" aria-label="整理方式">
              {[
                { value: 'hardlink', label: '硬链接' },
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

          <div className="settings-fields-2col">
            <label>
              最小文件体积（MB）
              <input type="number" min={0} value={minSizeMB} onChange={(e) => setMinSizeMB(e.target.value)} />
            </label>
            <label>
              写入稳定等待（秒）
              <input type="number" min={1} value={stableSeconds} onChange={(e) => setStableSeconds(e.target.value)} />
            </label>
          </div>

          <label className="toggle-card">
            <div>
              <div className="toggle-card-title">文件稳定后自动执行</div>
            </div>
            <input
              type="checkbox"
              className="switch-input"
              checked={autoExec}
              onChange={(e) => setAutoExec(e.target.checked)}
            />
          </label>

          <div className="modal-footer">
            <button type="button" onClick={() => setModalOpen(false)}>取消</button>
            <LoadingButton type="submit" className="primary" loading={saving} loadingText="保存中...">
              保存
            </LoadingButton>
          </div>
        </form>
      </Modal>

      <Modal
        open={Boolean(confirmTask)}
        title="人工确认识别"
        width="min(540px, 100%)"
        onClose={() => setConfirmTask(null)}
      >
        {confirmTask && (
          <>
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
                <button type="button" onClick={() => setConfirmTask(null)}>取消</button>
                <button type="submit" className="primary" disabled={confirmSaving}>
                  {confirmSaving ? '确认中...' : '确认'}
                </button>
              </div>
            </form>
          </>
        )}
      </Modal>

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
