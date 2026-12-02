import React, { useEffect, useState } from 'react'
import { api } from '../lib/api'
import { Skeleton, SkeletonStats } from '../components/Skeleton'

export default function Dashboard() {
  const [data, setData] = useState<any>(null)
  const [err, setErr] = useState('')

  const load = () => {
    api('/api/v1/dashboard')
      .then((d) => { setData(d); setErr('') })
      .catch((e) => setErr(e.message))
  }

  useEffect(() => {
    load()
    const timer = setInterval(load, 5000) // FR-40: <= 5s refresh
    return () => clearInterval(timer)
  }, [])

  const ackAlert = async (id: string) => {
    await api(`/api/v1/alerts/${id}/ack`, { method: 'POST' })
    load()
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
  const pStats = plugin_stats || { installed_count: 0, running_count: 0, total_calls: 0, total_errors: 0, plugins: [] }

  return (
    <div>
      <div className="row" style={{ justifyContent: 'space-between', marginBottom: 12 }}>
        <h1 style={{ margin: 0 }}>仪表盘</h1>
        <button onClick={load}>刷新</button>
      </div>
      {err && <div className="alert err">刷新失败：{err}</div>}

      <div className="grid-4">
        <div className="stat-box"><div className="stat-label">电影</div><div className="stat-val">{stats.movies}</div></div>
        <div className="stat-box"><div className="stat-label">剧集 / 分集</div><div className="stat-val">{stats.series} / {stats.episodes}</div></div>
        <div className="stat-box"><div className="stat-label">缺失 / 待确认</div><div className="stat-val">{stats.missing} / {stats.needs_confirm}</div></div>
        <div className="stat-box"><div className="stat-label">插件告警</div><div className="stat-val">{stats.plugin_alerts}</div></div>
      </div>

      <div className="grid-4">
        <div className="stat-box"><div className="stat-label">插件安装 / 运行</div><div className="stat-val">{pStats.installed_count ?? 0} / {pStats.running_count ?? 0}</div></div>
        <div className="stat-box"><div className="stat-label">插件本地调用次数</div><div className="stat-val">{pStats.total_calls ?? 0}</div></div>
        <div className="stat-box"><div className="stat-label">插件调用异常</div><div className="stat-val">{pStats.total_errors ?? 0}</div></div>
        <div className="stat-box"><div className="stat-label">插件统计上报</div><div className="stat-val" style={{ fontSize: 15 }}>仅本地 SQLite（0 外部上报）</div></div>
      </div>

      <div className="grid-4">
        <div className="stat-box"><div className="stat-label">取流首字节 P50</div><div className="stat-val">{metrics.first_byte_p50_ms} ms</div></div>
        <div className="stat-box"><div className="stat-label">整理成功率</div><div className="stat-val">{metrics.organize_success_rate.toFixed(1)}%</div></div>
        <div className="stat-box"><div className="stat-label">刮削完整率</div><div className="stat-val">{metrics.scrape_complete_rate.toFixed(1)}%</div></div>
        <div className="stat-box">
          <div className="stat-label">转码引擎</div>
          <div className="stat-val" style={{ fontSize: 15 }}>
            {metrics.transcode_status === 'enabled_v02'
              ? `按需 HLS（活跃 ${metrics.active_transcodes || 0} / 回退 ${metrics.transcode_fallbacks || 0}）`
              : '已关闭（直放模式）'}
          </div>
        </div>
      </div>

      {alerts.length > 0 && (
        <div className="card">
          <h2 style={{ marginTop: 0 }}>系统告警</h2>
          {alerts.map((a: any) => (
            <div key={a.id} className={`alert ${a.level === 'error' ? 'err' : 'warn'} row`} style={{ justifyContent: 'space-between' }}>
              <div><strong>[{a.module}]</strong> {a.message}</div>
              <button onClick={() => ackAlert(a.id)}>已读</button>
            </div>
          ))}
        </div>
      )}

      <div className="card">
        <h2 style={{ marginTop: 0 }}>活动播放会话</h2>
        {active_sessions.length === 0 ? (
          <div className="empty-state">当前无活动播放会话</div>
        ) : (
          <table>
            <thead><tr><th>用户</th><th>条目</th><th>客户端 / 设备</th><th>IP</th><th>方式</th><th>最近活跃</th></tr></thead>
            <tbody>
              {active_sessions.map((s: any) => (
                <tr key={s.play_session_id}>
                  <td data-label="用户">{s.username}</td>
                  <td data-label="条目">{s.title}</td>
                  <td data-label="客户端 / 设备">{s.client_name} / {s.device_name}</td>
                  <td data-label="IP">{s.remote_ip}</td>
                  <td data-label="方式">{s.play_method}</td>
                  <td data-label="最近活跃">{s.last_activity_at}</td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </div>

      <div className="card">
        <h2 style={{ marginTop: 0 }}>最近整理记录</h2>
        {(!recent_organizes || recent_organizes.length === 0) ? (
          <div className="empty-state">暂无整理记录</div>
        ) : (
          <table>
            <thead><tr><th>标题</th><th>方式</th><th>状态</th><th>目标路径</th></tr></thead>
            <tbody>
              {recent_organizes.map((t: any) => (
                <tr key={t.id}>
                  <td data-label="标题">{t.parsed_title}</td>
                  <td data-label="方式">{t.actual_mode || t.planned_mode}</td>
                  <td data-label="状态"><span className={`tag ${t.status === 'completed' ? 'ok' : t.status === 'failed' ? 'err' : 'warn'}`}>{t.status}</span></td>
                  <td data-label="目标路径">{t.target_path}</td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </div>
    </div>
  )
}
