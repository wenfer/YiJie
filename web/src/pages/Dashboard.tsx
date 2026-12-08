import React, { useEffect, useState } from 'react'
import {
  api,
  getSchedulerStatus,
  runSchedulerJob,
  type SchedulerStatusResponse
} from '../lib/api'
import { useToast } from '../hooks/useToast'
import { organizeModeLabel, organizeStatusLabel } from '../lib/labels'
import { Skeleton, SkeletonStats } from '../components/Skeleton'
import LoadingButton from '../components/LoadingButton'

function formatInterval(sec: number): string {
  if (!sec || sec <= 0) return '事件触发'
  if (sec % 3600 === 0) return `每 ${sec / 3600} 小时`
  if (sec % 60 === 0) return `每 ${sec / 60} 分钟`
  return `每 ${sec} 秒`
}

function formatShortTime(raw?: string): string {
  if (!raw) return '-'
  const d = new Date(raw)
  if (Number.isNaN(d.getTime())) return raw
  return d.toLocaleString('zh-CN', {
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
    second: '2-digit',
    hour12: false
  })
}

export default function Dashboard() {
  const [data, setData] = useState<any>(null)
  const [scheduler, setScheduler] = useState<SchedulerStatusResponse | null>(null)
  const [runningJobId, setRunningJobId] = useState('')
  const [err, setErr] = useState('')
  const toast = useToast()

  const load = () => {
    api('/api/v1/dashboard')
      .then((d) => { setData(d); setErr('') })
      .catch((e) => setErr(e.message))
    getSchedulerStatus()
      .then((s) => setScheduler(s))
      .catch(() => {})
  }

  useEffect(() => {
    load()
    const timer = setInterval(load, 5000)
    return () => clearInterval(timer)
  }, [])

  const ackAlert = async (id: string) => {
    try {
      await api(`/api/v1/alerts/${id}/ack`, { method: 'POST' })
      toast.ok('告警已确认')
      load()
    } catch (e: any) {
      toast.err(e.message)
    }
  }

  const triggerJob = async (id: string, name: string) => {
    setRunningJobId(id)
    try {
      await runSchedulerJob(id)
      toast.ok(`已触发「${name}」`)
      load()
    } catch (e: any) {
      toast.err(e?.message || '触发失败')
    } finally {
      setRunningJobId('')
    }
  }

  if (err && !data) return <div className="alert err">{err}</div>
  if (!data) {
    return (
      <div role="status" aria-label="仪表盘加载中">
        <Skeleton variant="title" />
        <SkeletonStats />
        <SkeletonStats />
        <div className="card"><Skeleton variant="block" /></div>
      </div>
    )
  }

  const { stats, active_sessions, recent_organizes, alerts } = data
  const pendingCount = (stats.missing || 0) + (stats.needs_confirm || 0) + (alerts?.length || 0) + (stats.plugin_alerts || 0)

  return (
    <div>
      <div className="page-header">
        <div>
          <h1 style={{ margin: 0 }}>仪表盘</h1>
        </div>
      </div>
      {err && <div className="alert err">刷新失败：{err}</div>}

      <div className="grid-4">
        <div className="stat-box">
          <div className="stat-label">电影</div>
          <div className="stat-val">{stats.movies}</div>
        </div>
        <div className="stat-box">
          <div className="stat-label">剧集</div>
          <div className="stat-val">{stats.series}</div>
          <div className="stat-sub">含 {stats.episodes} 个分集</div>
        </div>
        <div className="stat-box">
          <div className="stat-label">活跃播放</div>
          <div className="stat-val">{active_sessions.length}</div>
        </div>
        <div className="stat-box">
          <div className="stat-label">待处理事项</div>
          <div className="stat-val">{pendingCount}</div>
          <div className="stat-sub">
            缺失 {stats.missing} · 待确认 {stats.needs_confirm} · 告警 {alerts.length + (stats.plugin_alerts || 0)}
          </div>
        </div>
      </div>

      {alerts.length > 0 && (
        <div className="card">
          <h2 style={{ marginTop: 0 }}>系统告警</h2>
          {alerts.map((a: any) => (
            <div key={a.id} className={`alert ${a.level === 'error' ? 'err' : 'warn'} row`} style={{ justifyContent: 'space-between' }}>
              <div><strong>[{a.module}]</strong> {a.message}</div>
              <button type="button" onClick={() => ackAlert(a.id)}>已读</button>
            </div>
          ))}
        </div>
      )}

      <div className="dashboard-main-grid">
      <div className="card" style={{ marginBottom: 0 }}>
        <h2 style={{ marginTop: 0 }}>正在播放</h2>
        {active_sessions.length === 0 ? (
          <div className="empty-state">当前无播放</div>
        ) : (
          <div className="table-scroll">
            <table>
              <thead>
                <tr>
                  <th className="col-nowrap">用户</th>
                  <th className="col-title">条目</th>
                  <th className="col-title">客户端 / 设备</th>
                  <th className="col-nowrap">IP</th>
                  <th className="col-nowrap">方式</th>
                  <th className="col-nowrap">最近活跃</th>
                </tr>
              </thead>
              <tbody>
                {active_sessions.map((s: any) => (
                  <tr key={s.play_session_id}>
                    <td data-label="用户" className="col-nowrap">{s.username}</td>
                    <td data-label="条目" className="col-title">{s.title}</td>
                    <td data-label="客户端 / 设备" className="col-title">{s.client_name} / {s.device_name}</td>
                    <td data-label="IP" className="col-nowrap">{s.remote_ip}</td>
                    <td data-label="方式" className="col-nowrap">{s.play_method}</td>
                    <td data-label="最近活跃" className="col-nowrap">{s.last_activity_at}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </div>

      <div className="card" style={{ marginBottom: 0 }}>
        <h2 style={{ marginTop: 0 }}>最近整理记录</h2>
        {(!recent_organizes || recent_organizes.length === 0) ? (
          <div className="empty-state">暂无整理记录</div>
        ) : (
          <div className="table-scroll">
            <table>
              <thead>
                <tr>
                  <th className="col-title">标题</th>
                  <th className="col-nowrap">方式</th>
                  <th className="col-nowrap">状态</th>
                  <th className="col-path">目标路径</th>
                </tr>
              </thead>
              <tbody>
                {recent_organizes.map((t: any) => (
                  <tr key={t.id}>
                    <td data-label="标题" className="col-title">{t.parsed_title}</td>
                    <td data-label="方式" className="col-nowrap">{organizeModeLabel(t.actual_mode || t.planned_mode)}</td>
                    <td data-label="状态" className="col-nowrap">
                      <span className={`tag ${t.status === 'completed' ? 'ok' : t.status === 'failed' ? 'err' : 'warn'}`}>
                        {organizeStatusLabel(t.status)}
                      </span>
                    </td>
                    <td data-label="目标路径" className="col-path"><code>{t.target_path}</code></td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </div>
      </div>

      {scheduler && (scheduler.jobs.length > 0 || scheduler.rate_budgets.length > 0) && (
        <div className="card" style={{ marginTop: 12 }}>
          <div className="card-header">
            <h2 style={{ margin: 0 }}>内核调度与风控预算</h2>
          </div>

          {scheduler.rate_budgets.length > 0 && (
            <div className="summary-strip" aria-label="网盘风控预算" style={{ marginBottom: 12 }}>
              {scheduler.rate_budgets.map((rb) => {
                const inBackoff = Boolean(rb.backoff_until && new Date(rb.backoff_until).getTime() > Date.now())
                return (
                  <span key={rb.provider_id} className="summary-strip-item">
                    <code>{rb.provider_id}</code>
                    <span className={`tag ${inBackoff || rb.tokens_remaining <= 0 ? 'err' : rb.consecutive_429 > 0 ? 'warn' : 'ok'}`}>
                      令牌 {rb.tokens_remaining}/{rb.capacity}
                    </span>
                    {inBackoff && (
                      <span className="tag warn">退避至 {formatShortTime(rb.backoff_until)}</span>
                    )}
                    {rb.consecutive_429 > 0 && (
                      <span className="tag err">429 × {rb.consecutive_429}</span>
                    )}
                  </span>
                )
              })}
            </div>
          )}

          {scheduler.jobs.length > 0 && (
            <div className="table-scroll" tabIndex={0} role="region" aria-label="内核调度任务">
              <table>
                <thead>
                  <tr>
                    <th className="col-title">任务</th>
                    <th className="col-nowrap">周期</th>
                    <th className="col-text">最近状态</th>
                    <th className="col-nowrap">最近执行</th>
                    <th className="col-nowrap">耗时 / 次数</th>
                    <th className="col-actions">操作</th>
                  </tr>
                </thead>
                <tbody>
                  {scheduler.jobs.map((job) => (
                    <tr key={job.id}>
                      <td data-label="任务" className="col-title">
                        <div><strong>{job.name}</strong></div>
                        <div className="muted" style={{ fontSize: 12 }}><code>{job.id}</code></div>
                      </td>
                      <td data-label="周期" className="col-nowrap">{formatInterval(job.interval_sec)}</td>
                      <td data-label="最近状态" className="col-text">
                        <span className={`tag ${job.running ? 'warn' : job.last_error ? 'err' : 'ok'}`}>
                          {job.running ? '运行中' : job.last_error ? '异常' : '正常'}
                        </span>
                        {job.last_error && (
                          <div style={{ color: 'var(--danger-text)', fontSize: 12, marginTop: 4 }}>
                            {job.last_error}
                          </div>
                        )}
                      </td>
                      <td data-label="最近执行" className="col-nowrap">
                        {formatShortTime(job.last_run_at)}
                      </td>
                      <td data-label="耗时 / 次数" className="col-nowrap">
                        {job.last_duration_ms} ms · {job.run_count} 次
                      </td>
                      <td data-label="操作" className="col-actions">
                        <div className="table-actions">
                          <LoadingButton
                            type="button"
                            className="tinted"
                            disabled={job.running}
                            loading={runningJobId === job.id}
                            loadingText="运行中..."
                            onClick={() => triggerJob(job.id, job.name)}
                          >
                            立即运行
                          </LoadingButton>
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
    </div>
  )
}
