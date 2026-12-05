import React, { useEffect, useState } from 'react'
import { api } from '../lib/api'
import { useToast } from '../hooks/useToast'
import { useConfirm } from '../hooks/useConfirm'
import DirPickerModal from '../components/DirPickerModal'
import Modal from '../components/Modal'

export default function StrmPage() {
  const [tab, setTab] = useState<'tasks' | 'cache'>('tasks')
  const [tasks, setTasks] = useState<any[]>([])
  const [cache, setCache] = useState<any[]>([])
  const [plugins, setPlugins] = useState<any[]>([])
  const [libs, setLibs] = useState<any[]>([])

  const [modalOpen, setModalOpen] = useState(false)
  const [editingTask, setEditingTask] = useState<any>(null)
  const [saving, setSaving] = useState(false)
  const [modalErr, setModalErr] = useState('')
  const [name, setName] = useState('')
  const [pluginId, setPluginId] = useState('')
  const [remotePath, setRemotePath] = useState('/')
  const [targetLibId, setTargetLibId] = useState('')
  const [targetDir, setTargetDir] = useState('')
  const [cronExpr, setCronExpr] = useState('')

  const [pickerOpen, setPickerOpen] = useState(false)
  const [remotePickerOpen, setRemotePickerOpen] = useState(false)
  const toast = useToast()
  const confirm = useConfirm()

  const load = async () => {
    try {
      const [t, c, p, l] = await Promise.all([
        api('/api/v1/strm/tasks'),
        api('/api/v1/strm/cache'),
        api('/api/v1/plugins'),
        api('/api/v1/libraries')
      ])
      setTasks(t || []); setCache(c || []); setPlugins(p || []); setLibs(l || [])
      if (!pluginId && p?.length) setPluginId(p[0].id)
      if (!targetLibId && l?.length) {
        setTargetLibId(l[0].id)
        if (l[0].paths?.length) setTargetDir(l[0].paths[0])
      }
    } catch (e: any) { toast.err(e.message) }
  }

  useEffect(() => { load() }, [])

  const openCreateModal = () => {
    setEditingTask(null)
    setName('')
    setRemotePath('/')
    setCronExpr('')
    if (plugins.length) setPluginId(plugins[0].id)
    if (libs.length) {
      setTargetLibId(libs[0].id)
      setTargetDir(libs[0].paths?.[0] || '')
    }
    setModalErr('')
    setModalOpen(true)
  }

  const openEditModal = (t: any) => {
    setEditingTask(t)
    setName(t.name || '')
    setPluginId(t.plugin_id || plugins[0]?.id || '')
    setRemotePath(t.remote_path || '/')
    setTargetLibId(t.target_library_id || '')
    setTargetDir(t.target_dir || '')
    setCronExpr(t.cron_expr || '')
    setModalErr('')
    setModalOpen(true)
  }

  const saveTask = async (e: React.FormEvent) => {
    e.preventDefault()
    setSaving(true)
    setModalErr('')
    const payload = {
      name: name.trim(),
      plugin_id: pluginId,
      remote_path: remotePath.trim() || '/',
      target_library_id: targetLibId,
      target_dir: targetDir.trim(),
      cron_expr: cronExpr.trim(),
      enabled: editingTask ? Boolean(editingTask.enabled ?? true) : true
    }
    try {
      if (editingTask) {
        await api(`/api/v1/strm/tasks/${editingTask.id}`, {
          method: 'PUT',
          body: JSON.stringify(payload)
        })
        toast.ok('strm 任务已更新')
      } else {
        await api('/api/v1/strm/tasks', {
          method: 'POST',
          body: JSON.stringify(payload)
        })
        toast.ok('strm 任务已创建')
      }
      setModalOpen(false)
      load()
    } catch (e: any) {
      setModalErr(e.message)
    } finally {
      setSaving(false)
    }
  }

  const deleteTask = async (t: any) => {
    const ok = await confirm({
      title: `删除 strm 任务「${t.name}」`,
      message: '不会删除已生成的本地 .strm 文件。',
      confirmLabel: '删除任务',
      destructive: true
    })
    if (!ok) return
    try {
      await api(`/api/v1/strm/tasks/${t.id}`, { method: 'DELETE' })
      toast.ok(`已删除任务「${t.name}」`)
      load()
    } catch (e: any) { toast.err(e.message) }
  }

  const clearCache = async () => {
    const ok = await confirm({
      title: '清空直链缓存',
      message: '清空后，下次播放将重新向对应存储插件请求播放直链。',
      confirmLabel: '清空缓存',
      destructive: true
    })
    if (!ok) return
    try {
      const r = await api('/api/v1/strm/cache', { method: 'DELETE' })
      toast.ok(`已清理 ${r.removed ?? 0} 条直链缓存`)
      load()
    } catch (e: any) { toast.err(e.message) }
  }

  return (
    <div>
      <div className="page-header has-tabs">
        <h1 style={{ margin: 0 }}>网盘与 strm</h1>
        <div className="segmented-inline page-header-tabs" role="tablist" aria-label="网盘视图">
          <button type="button" role="tab" aria-selected={tab === 'tasks'} className={tab === 'tasks' ? 'active' : ''} onClick={() => setTab('tasks')}>
            同步任务 ({tasks.length})
          </button>
          <button type="button" role="tab" aria-selected={tab === 'cache'} className={tab === 'cache' ? 'active' : ''} onClick={() => setTab('cache')}>
            直链缓存 ({cache.length})
          </button>
        </div>
        <div className="page-header-actions">
          <button type="button" onClick={load}>刷新</button>
          <button type="button" className="primary" onClick={openCreateModal}>+ 新建任务</button>
        </div>
      </div>

      {tab === 'tasks' && (
      <div className="card">
        <div className="card-header">
          <h2>strm 任务列表</h2>
          <span className="tag">{tasks.length} 个</span>
        </div>
        {tasks.length === 0 ? (
          <div className="empty-state">暂无同步任务</div>
        ) : (
          <div className="table-scroll">
            <table>
              <thead>
                <tr>
                  <th className="col-title">名称</th>
                  <th className="col-nowrap">插件</th>
                  <th className="col-path">远端目录</th>
                  <th className="col-path">目标目录</th>
                  <th className="col-nowrap">定时规则</th>
                  <th className="col-nowrap">最近状态</th>
                  <th className="col-actions">操作</th>
                </tr>
              </thead>
              <tbody>
                {tasks.map(t => (
                  <tr key={t.id}>
                    <td data-label="名称" className="col-title"><strong>{t.name}</strong></td>
                    <td data-label="插件" className="col-nowrap">{t.plugin_id}</td>
                    <td data-label="远端目录" className="col-path"><code>{t.remote_path}</code></td>
                    <td data-label="目标目录" className="col-path"><code>{t.target_dir}</code></td>
                    <td data-label="定时规则" className="col-nowrap"><code>{t.cron_expr || '仅手动'}</code></td>
                    <td data-label="最近状态" className="col-nowrap">{t.last_status || '未运行'} {t.last_generated_count ? `(${t.last_generated_count})` : ''}</td>
                    <td data-label="操作" className="col-actions">
                      <div className="table-actions">
                        <button type="button" className="tinted" onClick={async () => {
                          try {
                            const r = await api(`/api/v1/strm/tasks/${t.id}/run`, { method: 'POST' })
                            toast.ok(`生成 ${r.generated} 个 strm 文件`)
                            load()
                          } catch (e: any) { toast.err(e.message) }
                        }}>立即生成</button>
                        <button type="button" onClick={() => openEditModal(t)}>编辑</button>
                        <button type="button" className="danger" onClick={() => deleteTask(t)}>删除</button>
                      </div>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </div>
      )}

      {tab === 'cache' && (
      <div className="card">
        <div className="card-header">
          <div className="row" style={{ gap: 8 }}>
            <h2 style={{ margin: 0 }}>直链缓存</h2>
            <span className="tag">{cache.length} 条</span>
          </div>
          {cache.length > 0 && (
            <button type="button" onClick={clearCache}>清空缓存</button>
          )}
        </div>
        {cache.length === 0 ? <div className="empty-state">暂无缓存记录</div> : (
          <div className="table-scroll">
            <table>
              <thead>
                <tr>
                  <th className="col-nowrap">插件</th>
                  <th className="col-path">文件 ID</th>
                  <th className="col-nowrap">投递模式</th>
                  <th className="col-url">直链地址</th>
                  <th className="col-nowrap">状态</th>
                  <th className="col-nowrap">过期时间</th>
                </tr>
              </thead>
              <tbody>
                {cache.map(c => (
                  <tr key={c.cache_key}>
                    <td data-label="插件" className="col-nowrap">{c.plugin_id}</td>
                    <td data-label="文件 ID" className="col-path"><code>{c.file_id}</code></td>
                    <td data-label="投递模式" className="col-nowrap">{c.mode}</td>
                    <td data-label="直链地址" className="col-url"><code className="cell-ellipsis" title={c.url_masked || ''}>{c.url_masked || '-'}</code></td>
                    <td data-label="状态" className="col-nowrap"><span className={`tag ${c.status === 'valid' ? 'ok' : 'err'}`}>{c.status === 'valid' ? '有效' : '失效'}</span></td>
                    <td data-label="过期时间" className="col-nowrap">{c.expires_at}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </div>
      )}

      <Modal
        open={modalOpen}
        title={editingTask ? '编辑 strm 任务' : '新建 strm 任务'}
        width="min(620px, 100%)"
        dismissOnBackdrop={name.trim() === '' && !editingTask}
        onClose={() => setModalOpen(false)}
      >
        {modalErr && <div className="alert err" style={{ marginBottom: 0 }}>{modalErr}</div>}

        <form onSubmit={saveTask} className="config-fields" style={{ gap: 14 }}>
          <div className="settings-fields-2col">
            <label>
              任务名称
              <input
                value={name}
                onChange={(e) => setName(e.target.value)}
                placeholder="如：网盘电影同步"
                required
              />
            </label>
            <label>
              存储插件
              <select value={pluginId} onChange={(e) => setPluginId(e.target.value)}>
                {plugins.length === 0 && <option value="">暂无可用插件</option>}
                {plugins.map(p => <option key={p.id} value={p.id}>{p.name} ({p.id})</option>)}
              </select>
            </label>
          </div>

          <div className="settings-fields-2col">
            <label>
              网盘远端目录
              <div className="input-action-row">
                <input
                  value={remotePath}
                  onChange={(e) => setRemotePath(e.target.value)}
                  placeholder="/"
                />
                <button
                  type="button"
                  disabled={!pluginId}
                  onClick={() => setRemotePickerOpen(true)}
                >
                  浏览目录
                </button>
              </div>
            </label>
            <label>
              目标媒体库
              <select
                value={targetLibId}
                onChange={(e) => {
                  const nextId = e.target.value
                  setTargetLibId(nextId)
                  const found = libs.find((l) => l.id === nextId)
                  if (found?.paths?.length) {
                    setTargetDir(found.paths[0])
                  }
                }}
              >
                {libs.length === 0 && <option value="">请先创建媒体库</option>}
                {libs.map(l => <option key={l.id} value={l.id}>{l.name}</option>)}
              </select>
            </label>
          </div>

          <label>
            本地 strm 输出目录
            <div className="input-action-row">
              <input
                value={targetDir}
                onChange={(e) => setTargetDir(e.target.value)}
                placeholder="/media/strm"
                required
              />
              <button type="button" onClick={() => setPickerOpen(true)}>
                浏览目录
              </button>
            </div>
          </label>

          <label>
            定时调度（可选 Cron 表达式）
            <input
              value={cronExpr}
              onChange={(e) => setCronExpr(e.target.value)}
              placeholder="留空仅手动触发，如 */15 * * * * 或 @hourly"
            />
          </label>

          <div className="modal-footer">
            <button type="button" onClick={() => setModalOpen(false)}>取消</button>
            <button type="submit" className="primary" disabled={saving}>
              {saving ? '保存中...' : editingTask ? '保存修改' : '创建任务'}
            </button>
          </div>
        </form>
      </Modal>

      <DirPickerModal
        open={pickerOpen}
        initialPath={targetDir}
        mode="system"
        title="选择本地 strm 输出目录"
        onSelect={(dir) => setTargetDir(dir)}
        onClose={() => setPickerOpen(false)}
      />

      <DirPickerModal
        open={remotePickerOpen}
        pluginId={pluginId}
        initialPath={remotePath}
        mode="plugin"
        title="选择网盘远端目录"
        onSelect={(dir) => setRemotePath(dir)}
        onClose={() => setRemotePickerOpen(false)}
      />
    </div>
  )
}
