import React, { useEffect, useState } from 'react'
import { api } from '../lib/api'

export default function WatchOrganize() {
  const [dirs, setDirs] = useState<any[]>([])
  const [libs, setLibs] = useState<any[]>([])
  const [tasks, setTasks] = useState<any[]>([])
  const [previews, setPreviews] = useState<any[]>([])
  const [name, setName] = useState('')
  const [sourcePath, setSourcePath] = useState('')
  const [targetLibId, setTargetLibId] = useState('')
  const [targetRoot, setTargetRoot] = useState('')
  const [mode, setMode] = useState('hardlink')
  const [autoExec, setAutoExec] = useState(false)
  const [confirmTask, setConfirmTask] = useState<any>(null)
  const [confirmTitle, setConfirmTitle] = useState('')
  const [confirmYear, setConfirmYear] = useState('')
  const [err, setErr] = useState('')
  const [msg, setMsg] = useState('')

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
      if (!targetLibId && l && l.length > 0) {
        setTargetLibId(l[0].id)
        setTargetRoot((l[0].paths || [])[0] || '')
      }
      setErr('')
    } catch (e: any) { setErr(e.message) }
  }

  useEffect(() => { load() }, [])

  const createDir = async (e: React.FormEvent) => {
    e.preventDefault()
    setErr(''); setMsg('')
    try {
      await api('/api/v1/watch-dirs', {
        method: 'POST',
        body: JSON.stringify({
          name, source_path: sourcePath, target_library_id: targetLibId,
          target_root_path: targetRoot, mode, auto_execute: autoExec
        })
      })
      setName(''); setSourcePath('')
      setMsg('监控目录已保存')
      load()
    } catch (e: any) { setErr(e.message) }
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
    try {
      await api(`/api/v1/organize/tasks/${confirmTask.id}/confirm`, {
        method: 'POST',
        body: JSON.stringify({
          title: confirmTitle,
          year: confirmYear ? parseInt(confirmYear, 10) : 0,
          type: confirmTask.parsed_type || 'Movie',
          season: confirmTask.parsed_season || 0,
          episode: confirmTask.parsed_episode || 0
        })
      })
      setConfirmTask(null)
      setMsg('已人工确认，可执行整理')
      load()
    } catch (e: any) { setErr(e.message) }
  }

  return (
    <div>
      <div className="row" style={{ justifyContent: 'space-between', marginBottom: 12 }}>
        <h1 style={{ margin: 0 }}>监控与整理</h1>
        <button onClick={pollNow}>立即检查监控目录</button>
      </div>
      {err && <div className="alert err">{err}</div>}
      {msg && <div className="alert ok">{msg}</div>}

      <div className="card">
        <h2 style={{ marginTop: 0 }}>新增监控目录</h2>
        <form onSubmit={createDir} className="form-grid">
          <label>名称<input value={name} onChange={(e) => setName(e.target.value)} required /></label>
          <label>监控源路径<input value={sourcePath} onChange={(e) => setSourcePath(e.target.value)} placeholder="/downloads" required /></label>
          <label>目标媒体库
            <select value={targetLibId} onChange={(e) => {
              setTargetLibId(e.target.value)
              const found = libs.find(l => l.id === e.target.value)
              if (found && found.paths?.length) setTargetRoot(found.paths[0])
            }}>
              {libs.map(l => <option key={l.id} value={l.id}>{l.name}</option>)}
            </select>
          </label>
          <label>目标根目录<input value={targetRoot} onChange={(e) => setTargetRoot(e.target.value)} required /></label>
          <label>整理方式
            <select value={mode} onChange={(e) => setMode(e.target.value)}>
              <option value="hardlink">硬链接（默认）</option>
              <option value="move">移动</option>
              <option value="copy">复制</option>
            </select>
          </label>
          <div className="row" style={{ alignItems: 'flex-end' }}>
            <label className="row" style={{ gap: 6 }}>
              <input type="checkbox" checked={autoExec} onChange={(e) => setAutoExec(e.target.checked)} style={{ width: 'auto' }} />
              稳定后自动整理
            </label>
            <button type="submit" className="primary">保存目录</button>
          </div>
        </form>
      </div>

      <div className="card">
        <h2 style={{ marginTop: 0 }}>监控目录列表</h2>
        {dirs.length === 0 ? <div className="empty-state">暂无监控目录</div> : (
          <table>
            <thead><tr><th>名称</th><th>源路径</th><th>目标目录</th><th>方式</th><th>状态</th><th>操作</th></tr></thead>
            <tbody>
              {dirs.map((d) => (
                <tr key={d.id}>
                  <td data-label="名称">{d.name}</td>
                  <td data-label="源路径"><code>{d.source_path}</code></td>
                  <td data-label="目标目录"><code>{d.target_root_path}</code></td>
                  <td data-label="方式">{d.mode}</td>
                  <td data-label="状态"><span className={`tag ${d.status === 'active' ? 'ok' : 'err'}`}>{d.status}</span></td>
                  <td data-label="操作" className="row">
                    <button onClick={() => previewDir(d.id)}>只读预览</button>
                    <button className="danger" onClick={async () => { await api(`/api/v1/watch-dirs/${d.id}`, { method: 'DELETE' }); load() }}>删除</button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </div>

      {previews.length > 0 && (
        <div className="card">
          <h2 style={{ marginTop: 0 }}>预览结果（只读，未修改磁盘）</h2>
          <table>
            <thead><tr><th>源文件</th><th>识别结果</th><th>目标路径</th><th>状态</th></tr></thead>
            <tbody>
              {previews.map((p, idx) => (
                <tr key={idx}>
                  <td data-label="源文件"><code>{p.source_path}</code></td>
                  <td data-label="识别结果">{p.parsed_title} {p.parsed_year ? `(${p.parsed_year})` : ''}</td>
                  <td data-label="目标路径"><code>{p.target_path}</code></td>
                  <td data-label="状态">{p.conflict ? <span className="tag warn">冲突跳过</span> : p.needs_confirm ? <span className="tag warn">待确认</span> : <span className="tag ok">可执行</span>}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}

      {confirmTask && (
        <div className="card">
          <h2 style={{ marginTop: 0 }}>人工确认识别：{confirmTask.source_path}</h2>
          <form onSubmit={submitConfirm} className="row">
            <input placeholder="标题" value={confirmTitle} onChange={(e) => setConfirmTitle(e.target.value)} style={{ maxWidth: 260 }} required />
            <input placeholder="年份" type="number" value={confirmYear} onChange={(e) => setConfirmYear(e.target.value)} style={{ maxWidth: 120 }} />
            <button type="submit" className="primary">确认</button>
            <button type="button" onClick={() => setConfirmTask(null)}>取消</button>
          </form>
        </div>
      )}

      <div className="card">
        <h2 style={{ marginTop: 0 }}>整理任务与回滚日志</h2>
        {tasks.length === 0 ? <div className="empty-state">暂无整理任务</div> : (
          <table>
            <thead><tr><th>标题</th><th>方式</th><th>目标路径</th><th>状态 / 说明</th><th>操作</th></tr></thead>
            <tbody>
              {tasks.map((t) => (
                <tr key={t.id}>
                  <td data-label="标题">{t.parsed_title}</td>
                  <td data-label="方式">{t.actual_mode || t.planned_mode}</td>
                  <td data-label="目标路径"><code>{t.target_path}</code></td>
                  <td data-label="状态 / 说明"><span className={`tag ${t.status === 'completed' ? 'ok' : t.status === 'failed' ? 'err' : 'warn'}`}>{t.status}</span> {t.reason}</td>
                  <td data-label="操作" className="row">
                    {t.status === 'needs_confirm' && <button onClick={() => { setConfirmTask(t); setConfirmTitle(t.parsed_title); setConfirmYear(t.parsed_year ? String(t.parsed_year) : '') }}>指定条目</button>}
                    {(t.status === 'pending' || t.status === 'failed') && <button className="primary" onClick={() => runAction(t.id, 'execute')}>执行</button>}
                    {t.status === 'completed' && t.actual_mode !== 'copy' && <button className="danger" onClick={() => runAction(t.id, 'rollback')}>单条回滚</button>}
                    {t.status === 'completed' && t.actual_mode === 'copy' && <span className="muted">copy 不可回滚</span>}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </div>
    </div>
  )
}
