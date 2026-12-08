import React, { useEffect, useMemo, useState } from 'react'
import {
  api,
  createVirtualMount,
  deleteVirtualMount,
  listVirtualMounts,
  syncVirtualMount,
  type VirtualMount
} from '../lib/api'
import { useToast } from '../hooks/useToast'
import { useConfirm } from '../hooks/useConfirm'
import DirPickerModal from '../components/DirPickerModal'
import Modal from '../components/Modal'
import SegmentedControl from '../components/SegmentedControl'
import LoadingButton from '../components/LoadingButton'

function hasStorageCapability(p: any): boolean {
  return (
    Array.isArray(p?.capabilities) &&
    p.capabilities.some((c: unknown) => String(c || '').trim().toLowerCase() === 'storage')
  )
}

export default function StrmPage() {
  const [tab, setTab] = useState<'mounts' | 'cache' | 'strm'>('mounts')
  const [mounts, setMounts] = useState<VirtualMount[]>([])
  const [tasks, setTasks] = useState<any[]>([])
  const [cache, setCache] = useState<any[]>([])
  const [plugins, setPlugins] = useState<any[]>([])
  const [libs, setLibs] = useState<any[]>([])
  const [busyKey, setBusyKey] = useState('')

  // Virtual mount modal state
  const [mountModalOpen, setMountModalOpen] = useState(false)
  const [mountName, setMountName] = useState('')
  const [mountPluginId, setMountPluginId] = useState('')
  const [mountRemotePath, setMountRemotePath] = useState('/')
  const [mountLibId, setMountLibId] = useState('')
  const [mountEnabled, setMountEnabled] = useState(true)
  const [mountSaving, setMountSaving] = useState(false)
  const [mountErr, setMountErr] = useState('')
  const [mountRemotePickerOpen, setMountRemotePickerOpen] = useState(false)

  // Legacy .strm compatibility export modal state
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

  const storagePlugins = useMemo(() => {
    const runningStorage = plugins.filter((p) => p.status === 'running' && hasStorageCapability(p))
    if (runningStorage.length > 0) return runningStorage
    const allStorage = plugins.filter((p) => hasStorageCapability(p))
    return allStorage.length > 0 ? allStorage : plugins
  }, [plugins])

  const libraryNameMap = useMemo(() => {
    const map = new Map<string, string>()
    for (const l of libs) map.set(l.id, l.name)
    return map
  }, [libs])

  const load = async () => {
    try {
      const [m, t, c, p, l] = await Promise.all([
        listVirtualMounts().catch(() => [] as VirtualMount[]),
        api('/api/v1/strm/tasks').catch(() => []),
        api('/api/v1/strm/cache').catch(() => []),
        api('/api/v1/plugins').catch(() => []),
        api('/api/v1/libraries').catch(() => [])
      ])
      setMounts(m)
      setTasks(Array.isArray(t) ? t : [])
      setCache(Array.isArray(c) ? c : [])
      const pluginList = Array.isArray(p) ? p : []
      const libList = Array.isArray(l) ? l : []
      setPlugins(pluginList)
      setLibs(libList)
      if (!pluginId && pluginList.length) setPluginId(pluginList[0].id)
      if (!targetLibId && libList.length) {
        setTargetLibId(libList[0].id)
        if (libList[0].paths?.length) setTargetDir(libList[0].paths[0])
      }
    } catch (e: any) {
      toast.err(e.message)
    }
  }

  useEffect(() => {
    load()
  }, [])

  const openCreateMountModal = () => {
    setMountName('')
    setMountRemotePath('/')
    setMountPluginId(storagePlugins[0]?.id || '')
    setMountLibId(libs[0]?.id || '')
    setMountEnabled(true)
    setMountErr('')
    setMountModalOpen(true)
  }

  const saveMount = async (e: React.FormEvent) => {
    e.preventDefault()
    if (!mountName.trim() || !mountPluginId || !mountLibId) {
      setMountErr('请填写挂载名称并选择存储插件与目标媒体库')
      return
    }
    setMountSaving(true)
    setMountErr('')
    try {
      await createVirtualMount({
        name: mountName.trim(),
        plugin_id: mountPluginId,
        remote_path: mountRemotePath.trim() || '/',
        library_id: mountLibId,
        enabled: mountEnabled
      })
      toast.ok(`虚拟挂载「${mountName.trim()}」已创建`)
      setMountModalOpen(false)
      await load()
    } catch (e: any) {
      setMountErr(e?.message || '创建失败')
    } finally {
      setMountSaving(false)
    }
  }

  const triggerSyncMount = async (m: VirtualMount) => {
    setBusyKey(`sync:${m.id}`)
    try {
      const r = await syncVirtualMount(m.id)
      toast.ok(`同步完成：挂载 ${r.mounted} · 更新 ${r.updated} · 移除 ${r.removed}`)
      await load()
    } catch (e: any) {
      toast.err(e?.message || '同步失败')
    } finally {
      setBusyKey('')
    }
  }

  const removeMount = async (m: VirtualMount) => {
    const ok = await confirm({
      title: `删除虚拟挂载「${m.name}」？`,
      message: '仅移除挂载配置，不会删除云端原始文件。',
      confirmLabel: '删除挂载',
      destructive: true
    })
    if (!ok) return
    setBusyKey(`del-mount:${m.id}`)
    try {
      await deleteVirtualMount(m.id)
      toast.ok(`已删除虚拟挂载「${m.name}」`)
      await load()
    } catch (e: any) {
      toast.err(e?.message || '删除失败')
    } finally {
      setBusyKey('')
    }
  }

  const openCreateModal = () => {
    setEditingTask(null)
    setName('')
    setRemotePath('/')
    setCronExpr('')
    if (storagePlugins.length) setPluginId(storagePlugins[0].id)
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
    setPluginId(t.plugin_id || storagePlugins[0]?.id || '')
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
        toast.ok('导出任务已更新')
      } else {
        await api('/api/v1/strm/tasks', {
          method: 'POST',
          body: JSON.stringify(payload)
        })
        toast.ok('导出任务已创建')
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
      title: `确认删除导出任务「${t.name}」？`,
      confirmLabel: '删除任务',
      destructive: true
    })
    if (!ok) return
    try {
      await api(`/api/v1/strm/tasks/${t.id}`, { method: 'DELETE' })
      toast.ok(`已删除任务「${t.name}」`)
      load()
    } catch (e: any) {
      toast.err(e.message)
    }
  }

  const clearCache = async () => {
    const ok = await confirm({
      title: '确认清空所有直链缓存？',
      confirmLabel: '清空缓存',
      destructive: true
    })
    if (!ok) return
    try {
      const r = await api('/api/v1/strm/cache', { method: 'DELETE' })
      toast.ok(`已清理 ${r.removed ?? 0} 条直链缓存`)
      load()
    } catch (e: any) {
      toast.err(e.message)
    }
  }

  return (
    <div>
      <div className="page-header has-tabs">
        <h1 style={{ margin: 0 }}>虚拟挂载与网盘</h1>
        <SegmentedControl
          className="page-header-tabs"
          options={[
            { value: 'mounts', label: `虚拟挂载（原生直入） (${mounts.length})` },
            { value: 'cache', label: `直链缓存 (${cache.length})` },
            { value: 'strm', label: `.strm 兼容导出 (${tasks.length})` }
          ]}
          value={tab}
          onChange={setTab}
          ariaLabel="虚拟挂载与网盘视图"
        />
        <div className="page-header-actions">
          <button type="button" onClick={load}>刷新</button>
          {tab === 'mounts' && (
            <button type="button" className="primary" onClick={openCreateMountModal}>
              + 新建虚拟挂载
            </button>
          )}
          {tab === 'strm' && (
            <button type="button" className="primary" onClick={openCreateModal}>
              + 新建导出任务
            </button>
          )}
        </div>
      </div>

      {tab === 'mounts' && (
        <div className="card">
          <div className="card-header">
            <h2>虚拟挂载（原生直入）</h2>
          </div>
          {mounts.length === 0 ? (
            <div className="empty-state">
              <div>暂无虚拟挂载</div>
              <div className="empty-state-actions">
                <button type="button" className="primary" onClick={openCreateMountModal}>
                  + 新建虚拟挂载
                </button>
              </div>
            </div>
          ) : (
            <div className="table-scroll" tabIndex={0} role="region" aria-label="虚拟挂载列表">
              <table>
                <thead>
                  <tr>
                    <th className="col-title">挂载名称</th>
                    <th className="col-nowrap">存储插件</th>
                    <th className="col-path">远端目录</th>
                    <th className="col-nowrap">目标媒体库</th>
                    <th className="col-text">同步状态</th>
                    <th className="col-actions">操作</th>
                  </tr>
                </thead>
                <tbody>
                  {mounts.map((m) => {
                    const libId = m.library_id || m.target_library_id || ''
                    return (
                      <tr key={m.id}>
                        <td data-label="挂载名称" className="col-title">
                          <strong>{m.name}</strong>
                          {!m.enabled && (
                            <span className="tag warn" style={{ marginLeft: 6 }}>已停用</span>
                          )}
                        </td>
                        <td data-label="存储插件" className="col-nowrap"><code>{m.plugin_id}</code></td>
                        <td data-label="远端目录" className="col-path"><code>{m.remote_path}</code></td>
                        <td data-label="目标媒体库" className="col-nowrap">
                          {libraryNameMap.get(libId) || libId || '-'}
                        </td>
                        <td data-label="同步状态" className="col-text">
                          <div className="tag-group">
                            <span
                              className={`tag ${
                                m.last_status === 'ok' || m.last_status === 'synced'
                                  ? 'ok'
                                  : m.last_status === 'error' || m.last_status === 'failed'
                                    ? 'err'
                                    : ''
                              }`}
                            >
                              {m.last_status || 'idle'}
                            </span>
                            {typeof m.mounted_count === 'number' && (
                              <span className="muted" style={{ fontSize: 12 }}>
                                {m.mounted_count} 项
                              </span>
                            )}
                          </div>
                          {m.last_error && (
                            <div style={{ color: 'var(--danger-text)', fontSize: 12, marginTop: 4 }}>
                              {m.last_error}
                            </div>
                          )}
                        </td>
                        <td data-label="操作" className="col-actions">
                          <div className="table-actions">
                            <LoadingButton
                              type="button"
                              className="tinted"
                              loading={busyKey === `sync:${m.id}`}
                              loadingText="同步中..."
                              onClick={() => triggerSyncMount(m)}
                            >
                              立即同步
                            </LoadingButton>
                            <button
                              type="button"
                              className="danger"
                              disabled={busyKey === `del-mount:${m.id}`}
                              onClick={() => removeMount(m)}
                            >
                              删除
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
        </div>
      )}

      {tab === 'cache' && (
        <div className="card">
          <div className="card-header">
            <h2 style={{ margin: 0 }}>直链缓存</h2>
            {cache.length > 0 && (
              <button type="button" onClick={clearCache}>清空缓存</button>
            )}
          </div>
          {cache.length === 0 ? (
            <div className="empty-state">暂无缓存记录</div>
          ) : (
            <div className="table-scroll" tabIndex={0} role="region" aria-label="直链缓存">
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
                  {cache.map((c) => (
                    <tr key={c.cache_key}>
                      <td data-label="插件" className="col-nowrap">{c.plugin_id}</td>
                      <td data-label="文件 ID" className="col-path"><code>{c.file_id}</code></td>
                      <td data-label="投递模式" className="col-nowrap">
                        {c.mode === 'proxy' ? '服务端代理' : c.mode === 'redirect' ? '302 重定向' : c.mode}
                      </td>
                      <td data-label="直链地址" className="col-url">
                        <code className="cell-ellipsis" title={c.url_masked || ''}>
                          {c.url_masked || '-'}
                        </code>
                      </td>
                      <td data-label="状态" className="col-nowrap">
                        <span className={`tag ${c.status === 'valid' ? 'ok' : 'err'}`}>
                          {c.status === 'valid' ? '有效' : '失效'}
                        </span>
                      </td>
                      <td data-label="过期时间" className="col-nowrap">{c.expires_at}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </div>
      )}

      {tab === 'strm' && (
        <div className="card">
          <div className="card-header">
            <h2>.strm 兼容导出</h2>
          </div>
          {tasks.length === 0 ? (
            <div className="empty-state">暂无 .strm 兼容导出任务</div>
          ) : (
            <div className="table-scroll" tabIndex={0} role="region" aria-label=".strm 兼容导出列表">
              <table>
                <thead>
                  <tr>
                    <th className="col-title">名称</th>
                    <th className="col-nowrap">插件</th>
                    <th className="col-path">远端目录</th>
                    <th className="col-path">输出目录</th>
                    <th className="col-nowrap">定时规则</th>
                    <th className="col-nowrap">最近状态</th>
                    <th className="col-actions">操作</th>
                  </tr>
                </thead>
                <tbody>
                  {tasks.map((t) => (
                    <tr key={t.id}>
                      <td data-label="名称" className="col-title"><strong>{t.name}</strong></td>
                      <td data-label="插件" className="col-nowrap">{t.plugin_id}</td>
                      <td data-label="远端目录" className="col-path"><code>{t.remote_path}</code></td>
                      <td data-label="输出目录" className="col-path"><code>{t.target_dir}</code></td>
                      <td data-label="定时规则" className="col-nowrap"><code>{t.cron_expr || '仅手动'}</code></td>
                      <td data-label="最近状态" className="col-nowrap">
                        {t.last_status || '未运行'} {t.last_generated_count ? `(${t.last_generated_count})` : ''}
                      </td>
                      <td data-label="操作" className="col-actions">
                        <div className="table-actions">
                          <button
                            type="button"
                            className="tinted"
                            onClick={async () => {
                              try {
                                const r = await api(`/api/v1/strm/tasks/${t.id}/run`, { method: 'POST' })
                                toast.ok(`已导出 ${r.generated} 个 .strm 文件`)
                                load()
                              } catch (e: any) {
                                toast.err(e.message)
                              }
                            }}
                          >
                            立即导出
                          </button>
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

      <Modal
        open={mountModalOpen}
        title="新建虚拟挂载"
        width="min(560px, 100%)"
        onClose={() => setMountModalOpen(false)}
      >
        {mountErr && <div className="alert err" style={{ marginBottom: 0 }}>{mountErr}</div>}

        <form onSubmit={saveMount} className="config-fields" style={{ gap: 14 }}>
          <label>
            挂载名称
            <input
              value={mountName}
              onChange={(e) => setMountName(e.target.value)}
              placeholder="如：115 电影库"
              required
            />
          </label>

          <div className="settings-fields-2col">
            <label>
              存储插件
              <select
                value={mountPluginId}
                onChange={(e) => setMountPluginId(e.target.value)}
                required
              >
                {storagePlugins.length === 0 && <option value="">暂无可用存储插件</option>}
                {storagePlugins.map((p) => (
                  <option key={p.id} value={p.id}>
                    {p.name} ({p.id})
                  </option>
                ))}
              </select>
            </label>

            <label>
              目标媒体库
              <select
                value={mountLibId}
                onChange={(e) => setMountLibId(e.target.value)}
                required
              >
                {libs.length === 0 && <option value="">请先创建媒体库</option>}
                {libs.map((l) => (
                  <option key={l.id} value={l.id}>
                    {l.name}
                  </option>
                ))}
              </select>
            </label>
          </div>

          <label>
            远端目录
            <div className="input-action-row">
              <input
                value={mountRemotePath}
                onChange={(e) => setMountRemotePath(e.target.value)}
                placeholder="/"
                required
              />
              <button
                type="button"
                disabled={!mountPluginId}
                onClick={() => setMountRemotePickerOpen(true)}
              >
                浏览目录
              </button>
            </div>
          </label>

          <label className="toggle-card">
            <div>
              <div className="toggle-card-title">启用虚拟挂载</div>
            </div>
            <input
              type="checkbox"
              className="switch-input"
              checked={mountEnabled}
              onChange={(e) => setMountEnabled(e.target.checked)}
            />
          </label>

          <div className="modal-footer" style={{ justifyContent: 'flex-end' }}>
            <div className="row" style={{ gap: 8 }}>
              <button type="button" onClick={() => setMountModalOpen(false)}>取消</button>
              <LoadingButton type="submit" className="primary" loading={mountSaving} loadingText="创建中...">
                创建挂载
              </LoadingButton>
            </div>
          </div>
        </form>
      </Modal>

      <DirPickerModal
        open={mountRemotePickerOpen}
        pluginId={mountPluginId}
        initialPath={mountRemotePath}
        mode="plugin"
        title="选择云端远端目录"
        onSelect={(dir) => setMountRemotePath(dir)}
        onClose={() => setMountRemotePickerOpen(false)}
      />

      <Modal
        open={modalOpen}
        title={editingTask ? '编辑导出任务' : '新建 .strm 导出任务'}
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
                placeholder="如：外部播放器兼容导出"
                required
              />
            </label>
            <label>
              存储插件
              <select value={pluginId} onChange={(e) => setPluginId(e.target.value)}>
                {storagePlugins.length === 0 && <option value="">暂无可用插件</option>}
                {storagePlugins.map((p) => (
                  <option key={p.id} value={p.id}>{p.name} ({p.id})</option>
                ))}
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
                {libs.map((l) => (
                  <option key={l.id} value={l.id}>{l.name}</option>
                ))}
              </select>
            </label>
          </div>

          <label>
            本地 .strm 输出目录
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
            定时调度
            <input
              value={cronExpr}
              onChange={(e) => setCronExpr(e.target.value)}
              placeholder="如 */15 * * * *（留空仅手动运行）"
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
        title="选择本地 .strm 输出目录"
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
