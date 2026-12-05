import React, { useEffect, useState } from 'react'
import { api } from '../lib/api'
import { useToast } from '../hooks/useToast'
import { organizeModeLabel, organizeStatusLabel } from '../lib/labels'
import { Skeleton, SkeletonStats } from '../components/Skeleton'

export default function Dashboard() {
  const [data, setData] = useState<any>(null)
  const [err, setErr] = useState('')
  const toast = useToast()

  const load = () => {
    api('/api/v1/dashboard')
      .then((d) => { setData(d); setErr('') })
      .catch((e) => setErr(e.message))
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

  const { stats, metrics, plugin_stats, active_sessions, recent_organizes, alerts } = data
  const pStats = plugin_stats || { installed_count: 0, running_count: 0, total_calls: 0, total_errors: 0 }
  const pendingCount = (stats.missing || 0) + (stats.needs_confirm || 0) + (alerts?.length || 0) + (stats.plugin_alerts || 0)

  return (
    <div>
      <div className="page-header">
        <div>
          <h1 style={{ margin: 0 }}>仪表盘</h1>
        </div>
        <span className="muted" style={{ fontSize: 'var(--text-xs)' }}>每 5 秒自动更新</span>
      </div>
      {err && <div className="alert err">刷新失败：{err}</div>}

      <div className="grid-4">
        <div className="stat-box">
          <div className="stat-label">电影</div>
          <div className="stat-val">{stats.movies}</div>
          <div className="stat-sub">已入库电影条目</div>
        </div>
        <div className="stat-box">
          <div className="stat-label">剧集</div>
          <div className="stat-val">{stats.series}</div>
          <div className="stat-sub">含 {stats.episodes} 个分集</div>
        </div>
        <div className="stat-box">
          <div className="stat-label">活跃播放</div>
          <div className="stat-val">{active_sessions.length}</div>
          <div className="stat-sub">当前在线客户端会话</div>
        </div>
        <div className="stat-box">
          <div className="stat-label">待处理事项</div>
          <div className="stat-val">{pendingCount}</div>
          <div className="stat-sub">
            缺失 {stats.missing} · 待确认 {stats.needs_confirm} · 告警 {alerts.length + (stats.plugin_alerts || 0)}
          </div>
        </div>
      </div>

      <div className="dashboard-health-grid" aria-label="系统运行状态">
        <div className="env-box">
          <div className="env-box-title">媒体转码</div>
          <div className="kv-list">
            <div className="kv-item">
              <span className="kv-label">模式</span>
              <span className="kv-value">{metrics.transcode_status === 'enabled_v02' ? '按需转码' : '仅直放'}</span>
            </div>
            <div className="kv-item">
              <span className="kv-label">活跃 / 回退</span>
              <span className="kv-value">{metrics.active_transcodes || 0} / {metrics.transcode_fallbacks || 0}</span>
            </div>
          </div>
        </div>

        <div className="env-box">
          <div className="env-box-title">整理与刮削</div>
          <div className="kv-list">
            <div className="kv-item">
              <span className="kv-label">整理成功率</span>
              <span className="kv-value">{metrics.organize_success_rate.toFixed(0)}%</span>
            </div>
            <div className="kv-item">
              <span className="kv-label">刮削完整率</span>
              <span className="kv-value">{metrics.scrape_complete_rate.toFixed(0)}%</span>
            </div>
          </div>
        </div>

        <div className="env-box">
          <div className="env-box-title">播放响应</div>
          <div className="kv-list">
            <div className="kv-item">
              <span className="kv-label">首帧响应中位数</span>
              <span className="kv-value">{metrics.first_byte_p50_ms} ms</span>
            </div>
            <div className="kv-item">
              <span className="kv-label">插件告警</span>
              <span className="kv-value">{stats.plugin_alerts || 0} 条</span>
            </div>
          </div>
        </div>

        <div className="env-box">
          <div className="env-box-title">插件运行时</div>
          <div className="kv-list">
            <div className="kv-item">
              <span className="kv-label">运行中 / 已安装</span>
              <span className="kv-value">{pStats.running_count ?? 0} / {pStats.installed_count ?? 0}</span>
            </div>
            <div className="kv-item">
              <span className="kv-label">调用失败</span>
              <span className="kv-value">{pStats.total_errors ?? 0} 次</span>
            </div>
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

      <div className="card">
        <h2 style={{ marginTop: 0 }}>活动播放会话</h2>
        {active_sessions.length === 0 ? (
          <div className="empty-state">当前无活动播放会话</div>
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

      <div className="card">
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
  )
}
