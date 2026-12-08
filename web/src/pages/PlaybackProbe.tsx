import React, { useEffect, useState } from 'react'
import { api, listDeliveryTraces, type DeliveryTrace } from '../lib/api'
import { deliveryDecisionLabel, deliveryDecisionTagClass } from '../lib/labels'
import { useToast } from '../hooks/useToast'
import LoadingButton from '../components/LoadingButton'
import SegmentedControl from '../components/SegmentedControl'
import { SkeletonCard } from '../components/Skeleton'

interface GPUMetric {
  id: string
  vendor: string
  name: string
  device_path?: string
  gpu_util_pct?: number
  video_util_pct?: number
  encoder_util_pct?: number
  decoder_util_pct?: number
  memory_used_mb?: number
  memory_total_mb?: number
  temp_c?: number
  freq_mhz?: number
  freq_max_mhz?: number
  power_w?: number
}

interface GPUSnapshot {
  supported: boolean
  updated_at: string
  gpus: GPUMetric[]
}

function formatVRAM(mb: number): string {
  if (mb >= 1024) {
    return `${(mb / 1024).toFixed(1)} GB`
  }
  return `${Math.round(mb)} MB`
}

function utilBarClass(pct: number): string {
  if (pct >= 92) return 'gpu-bar-fill err'
  if (pct >= 80) return 'gpu-bar-fill warn'
  return 'gpu-bar-fill'
}

function effectiveModeLabel(mode?: string): string {
  if (mode === 'hw_full') return '全硬件'
  if (mode === 'hw_upload') return '硬件编码'
  return '软解'
}

function parseNonNegInt(raw: string, fallback: number): number {
  const n = parseInt(raw, 10)
  return Number.isFinite(n) && n >= 0 ? n : fallback
}

function shortToolVersion(raw?: string): string {
  if (!raw) return '未检测到'
  const m = raw.match(/version\s+([^\s]+)/i)
  if (m?.[1]) return m[1]
  return raw.replace(/\s*Copyright[\s\S]*$/i, '').trim() || raw
}

function formatTraceTime(raw?: string): string {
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

function upstreamStatusClass(status: number): string {
  if (!status) return 'tag'
  if (status >= 200 && status < 400) return 'tag ok'
  if (status >= 400) return 'tag err'
  return 'tag warn'
}

export default function PlaybackProbe() {
  const [tab, setTab] = useState<'live' | 'config'>('live')
  const [probe, setProbe] = useState<any>(null)
  const [settings, setSettings] = useState<any>(null)
  const [sessions, setSessions] = useState<any[]>([])
  const [traces, setTraces] = useState<DeliveryTrace[]>([])
  const [traceWorkFilter, setTraceWorkFilter] = useState('')
  const [tracesLoading, setTracesLoading] = useState(false)
  const [bench, setBench] = useState<any>(null)
  const [gpu, setGpu] = useState<GPUSnapshot | null>(null)
  const [benchLoading, setBenchLoading] = useState(false)
  const [loading, setLoading] = useState(true)
  const [saving, setSaving] = useState(false)
  const [err, setErr] = useState('')

  const [enableTranscoding, setEnableTranscoding] = useState(true)
  const [enableAdaptive, setEnableAdaptive] = useState(true)
  const [enableExperimentalHW, setEnableExperimentalHW] = useState(false)
  const [backend, setBackend] = useState('auto')
  const [devicePath, setDevicePath] = useState('')
  const [format, setFormat] = useState('ts')
  const [preset, setPreset] = useState('veryfast')
  const [maxConc, setMaxConc] = useState('2')
  const [throttleSecs, setThrottleSecs] = useState('30')
  const [minFreeMB, setMinFreeMB] = useState('1024')
  const toast = useToast()

  const loadGPU = async () => {
    try {
      const snap = await api<GPUSnapshot>('/api/v1/system/gpu')
      setGpu(snap)
    } catch {
      // ignore transient GPU polling errors
    }
  }

  const loadTraces = async (workIdOverride?: string) => {
    setTracesLoading(true)
    try {
      const workId = (workIdOverride ?? traceWorkFilter).trim()
      const list = await listDeliveryTraces({ work_id: workId || undefined, limit: 50 })
      setTraces(list)
    } catch (e: any) {
      toast.err(e.message)
    } finally {
      setTracesLoading(false)
    }
  }

  const loadAll = async (rescan = false) => {
    setLoading(true)
    try {
      const [p, s, sess, g, tr] = await Promise.all([
        api('/api/v1/system/probe', { method: rescan ? 'POST' : 'GET' }),
        api('/api/v1/system/settings'),
        api('/api/v1/transcode/sessions'),
        api<GPUSnapshot>('/api/v1/system/gpu').catch(() => null),
        listDeliveryTraces({ work_id: traceWorkFilter.trim() || undefined, limit: 50 }).catch(() => [] as DeliveryTrace[]),
      ])
      setProbe(p)
      setSettings(s)
      setSessions(Array.isArray(sess) ? sess : [])
      setTraces(tr)
      if (g) setGpu(g)
      if (s) {
        setEnableTranscoding(Boolean(s.enable_transcoding))
        setEnableAdaptive(s.enable_adaptive_transcoding !== false)
        setEnableExperimentalHW(Boolean(s.enable_experimental_hw_backends))
        setBackend(s.transcode_backend || 'auto')
        setDevicePath(s.transcode_device || '')
        setFormat(s.transcode_format || 'ts')
        setPreset(s.transcode_preset || 'veryfast')
        setMaxConc(String(s.transcode_max_concurrent || 2))
        setThrottleSecs(String(s.transcode_throttle_secs || 30))
        setMinFreeMB(String(s.transcode_min_free_mb || 1024))
      }
      setErr('')
    } catch (e: any) {
      setErr(e.message)
      toast.err(e.message)
    } finally {
      setLoading(false)
    }
  }

  const loadSessions = async () => {
    try {
      const sess = await api('/api/v1/transcode/sessions')
      setSessions(Array.isArray(sess) ? sess : [])
    } catch (e: any) { toast.err(e.message) }
  }

  useEffect(() => { loadAll(false) }, [])

  useEffect(() => {
    if (tab !== 'live') return
    let timer: number | undefined
    const schedule = () => {
      if (timer) window.clearInterval(timer)
      if (!document.hidden) {
        timer = window.setInterval(loadGPU, 3000)
      }
    }
    const onVisibility = () => {
      if (!document.hidden) {
        loadGPU()
      }
      schedule()
    }
    schedule()
    document.addEventListener('visibilitychange', onVisibility)
    return () => {
      if (timer) window.clearInterval(timer)
      document.removeEventListener('visibilitychange', onVisibility)
    }
  }, [tab])

  const runBenchmark = async () => {
    setBenchLoading(true)
    try {
      const r = await api('/api/v1/system/transcode/benchmark', {
        method: 'POST',
        body: JSON.stringify({ backend, device_path: devicePath, preset }),
      })
      setBench(r)
      toast.ok(`硬件转码测试完成（${r.backend} / ${effectiveModeLabel(r.effective_mode)}）`)
    } catch (e: any) {
      toast.err(e.message)
    } finally {
      setBenchLoading(false)
    }
  }

  const handleToggleExperimental = (checked: boolean) => {
    setEnableExperimentalHW(checked)
    if (!checked && (backend === 'qsv' || backend === 'nvenc' || backend === 'rkmpp' || backend === 'v4l2')) {
      setBackend('auto')
    }
  }

  const saveTranscodeCfg = async (e: React.FormEvent) => {
    e.preventDefault()
    setSaving(true)
    try {
      await api('/api/v1/system/settings', {
        method: 'PUT',
        body: JSON.stringify({
          enable_transcoding: enableTranscoding,
          enable_adaptive_transcoding: enableAdaptive,
          enable_experimental_hw_backends: enableExperimentalHW,
          transcode_backend: backend,
          transcode_device: devicePath,
          transcode_format: format,
          transcode_preset: preset,
          transcode_max_concurrent: parseNonNegInt(maxConc, 2),
          transcode_throttle_secs: parseNonNegInt(throttleSecs, 30),
          transcode_min_free_mb: parseNonNegInt(minFreeMB, 1024),
        }),
      })
      toast.ok('转码与硬件配置已保存')
    } catch (e: any) {
      toast.err(e.message)
    } finally {
      setSaving(false)
    }
  }

  const stopSession = async (id: string) => {
    try {
      await api(`/api/v1/transcode/sessions/${id}/stop`, { method: 'POST' })
      toast.ok(`已停止转码会话 ${id.slice(0, 12)}`)
      loadSessions()
    } catch (e: any) { toast.err(e.message) }
  }

  const hwResults: any[] = probe?.hardware_results || []
  const usableBackends = hwResults.filter((h) => h.usable_v02).map((h) => h.backend)

  return (
    <div>
      <div className="page-header has-tabs">
        <h1 style={{ margin: 0 }}>播放与诊断</h1>
        <SegmentedControl
          className="page-header-tabs"
          options={[
            { value: 'live', label: '诊断与硬件' },
            { value: 'config', label: '转码参数配置' }
          ]}
          value={tab}
          onChange={setTab}
          ariaLabel="播放与诊断视图"
        />
        <div className="page-header-actions">
          <button type="button" onClick={() => loadAll(true)} disabled={loading}>
            {loading ? '探测中...' : '重新探测'}
          </button>
          <button type="button" className="primary" onClick={runBenchmark} disabled={benchLoading}>
            {benchLoading ? '实测中...' : '硬解测试'}
          </button>
        </div>
      </div>

      {err && <div className="alert err">{err}</div>}

      {!loading && probe && (
        <div className="summary-strip" aria-label="环境摘要">
          <span className="summary-strip-item">
            平台 <code>{probe.os}/{probe.arch}</code>
          </span>
          <span className="summary-strip-item">
            模式 <span className={`tag ${probe.transcode_mode === 'on_demand_hls_v02' ? 'ok' : 'warn'}`}>{probe.transcode_mode === 'on_demand_hls_v02' ? '按需 HLS' : '仅直放'}</span>
          </span>
          <span className="summary-strip-item">
            硬解 <strong>{usableBackends.length > 0 ? usableBackends.join(' / ') : '仅软解'}</strong>
          </span>
          <span className="summary-strip-item">
            ffmpeg <span className={`tag ${probe.ffmpeg_found ? 'ok' : 'warn'}`} title={probe.ffmpeg_found ? probe.ffmpeg_version : probe.ffmpeg_error}>{probe.ffmpeg_found ? shortToolVersion(probe.ffmpeg_version) : '缺失'}</span>
          </span>
          <span className="summary-strip-item">
            ffprobe <span className={`tag ${probe.ffprobe_found ? 'ok' : 'warn'}`} title={probe.ffprobe_found ? probe.ffprobe_version : probe.ffprobe_error}>{probe.ffprobe_found ? shortToolVersion(probe.ffprobe_version) : '缺失'}</span>
          </span>
          {probe.av1_encoders?.length > 0 && (
            <span className="summary-strip-item">AV1 <strong>{probe.av1_encoders.join(', ')}</strong></span>
          )}
          {probe.hdr_tonemap_filters?.length > 0 && (
            <span className="summary-strip-item">HDR 色调映射 <strong>{probe.hdr_tonemap_filters.join(', ')}</strong></span>
          )}
        </div>
      )}

      {tab === 'live' ? (
        <>
          {gpu?.supported && gpu.gpus.length > 0 && (
            <div className="card">
              <div className="card-header">
                <h2>GPU 负载</h2>
              </div>
              <div className="gpu-card-grid">
                {gpu.gpus.map((g) => {
                  const hasTotal = typeof g.gpu_util_pct === 'number'
                  const hasVideo = typeof g.video_util_pct === 'number'
                  const hasMem = typeof g.memory_used_mb === 'number' && typeof g.memory_total_mb === 'number' && g.memory_total_mb > 0
                  const memPct = hasMem ? Math.min(100, Math.max(0, (g.memory_used_mb! * 100) / g.memory_total_mb!)) : 0
                  const hasFreq = typeof g.freq_mhz === 'number' && g.freq_mhz > 0
                  const hasTemp = typeof g.temp_c === 'number'
                  const hasPower = typeof g.power_w === 'number'
                  return (
                    <div key={g.id} className="gpu-item">
                      <div className="gpu-item-head">
                        <strong className="gpu-item-name">{g.name}</strong>
                        {g.device_path && <code>{g.device_path}</code>}
                      </div>
                      <div className="gpu-metrics-grid">
                        {hasTotal && (
                          <div className="gpu-metric">
                            <div className="gpu-metric-row">
                              <span className="gpu-metric-label">总负载</span>
                              <strong className="gpu-metric-val">{g.gpu_util_pct!.toFixed(0)}%</strong>
                            </div>
                            <div className="gpu-bar">
                              <div className={utilBarClass(g.gpu_util_pct!)} style={{ width: `${Math.min(100, Math.max(0, g.gpu_util_pct!))}%` }} />
                            </div>
                          </div>
                        )}
                        {hasVideo && (
                          <div className="gpu-metric">
                            <div className="gpu-metric-row">
                              <span className="gpu-metric-label">编解码</span>
                              <strong className="gpu-metric-val">{g.video_util_pct!.toFixed(0)}%</strong>
                            </div>
                            <div className="gpu-bar">
                              <div className={utilBarClass(g.video_util_pct!)} style={{ width: `${Math.min(100, Math.max(0, g.video_util_pct!))}%` }} />
                            </div>
                          </div>
                        )}
                        {hasMem && (
                          <div className="gpu-metric">
                            <div className="gpu-metric-row">
                              <span className="gpu-metric-label">显存</span>
                              <strong className="gpu-metric-val">{formatVRAM(g.memory_used_mb!)} / {formatVRAM(g.memory_total_mb!)}</strong>
                            </div>
                            <div className="gpu-bar">
                              <div className={utilBarClass(memPct)} style={{ width: `${memPct}%` }} />
                            </div>
                          </div>
                        )}
                        {hasFreq && (
                          <div className="gpu-metric">
                            <div className="gpu-metric-row">
                              <span className="gpu-metric-label">频率</span>
                              <strong className="gpu-metric-val">
                                {g.freq_max_mhz && g.freq_max_mhz > 0 ? `${g.freq_mhz} / ${g.freq_max_mhz} MHz` : `${g.freq_mhz} MHz`}
                              </strong>
                            </div>
                          </div>
                        )}
                        {hasTemp && (
                          <div className="gpu-metric">
                            <div className="gpu-metric-row">
                              <span className="gpu-metric-label">温度</span>
                              <strong className="gpu-metric-val">{g.temp_c!.toFixed(0)} °C</strong>
                            </div>
                          </div>
                        )}
                        {hasPower && (
                          <div className="gpu-metric">
                            <div className="gpu-metric-row">
                              <span className="gpu-metric-label">功耗</span>
                              <strong className="gpu-metric-val">{g.power_w!.toFixed(1)} W</strong>
                            </div>
                          </div>
                        )}
                      </div>
                    </div>
                  )
                })}
              </div>
            </div>
          )}

          <div className="card">
            <div className="card-header">
              <h2>取流诊断</h2>
              <form
                className="row"
                style={{ gap: 8 }}
                onSubmit={(e) => {
                  e.preventDefault()
                  loadTraces()
                }}
              >
                <input
                  value={traceWorkFilter}
                  onChange={(e) => setTraceWorkFilter(e.target.value)}
                  placeholder="按作品 ID 筛选"
                  aria-label="按作品 ID 筛选"
                  style={{ width: 180 }}
                />
                <button type="submit" disabled={tracesLoading}>
                  {tracesLoading ? '查询中...' : '刷新'}
                </button>
              </form>
            </div>
            {traces.length === 0 ? (
              <div className="empty-state">暂无取流路由记录</div>
            ) : (
              <div className="table-scroll" tabIndex={0} role="region" aria-label="取流诊断轨迹">
                <table>
                  <thead>
                    <tr>
                      <th className="col-nowrap">时间</th>
                      <th className="col-nowrap">客户端</th>
                      <th className="col-nowrap">路由决策</th>
                      <th className="col-nowrap">上游状态</th>
                      <th className="col-nowrap">耗时</th>
                      <th className="col-text">回退原因</th>
                      <th className="col-text">作品 / 片源</th>
                    </tr>
                  </thead>
                  <tbody>
                    {traces.map((tr) => (
                      <tr key={tr.id}>
                        <td data-label="时间" className="col-nowrap">{formatTraceTime(tr.created_at)}</td>
                        <td data-label="客户端" className="col-nowrap">{tr.client_name || '-'}</td>
                        <td data-label="路由决策" className="col-nowrap">
                          <span className={deliveryDecisionTagClass(tr.decision)}>
                            {deliveryDecisionLabel(tr.decision)}
                          </span>
                        </td>
                        <td data-label="上游状态" className="col-nowrap">
                          {tr.upstream_status > 0 ? (
                            <span className={upstreamStatusClass(tr.upstream_status)}>
                              {tr.upstream_status}
                            </span>
                          ) : (
                            '-'
                          )}
                        </td>
                        <td data-label="耗时" className="col-nowrap">
                          {tr.latency_ms} ms
                        </td>
                        <td data-label="回退原因" className="col-text">
                          {tr.fallback_reason || '-'}
                        </td>
                        <td data-label="作品 / 片源" className="col-text">
                          <div style={{ fontSize: 12 }}>
                            {tr.work_id ? <code>{tr.work_id.slice(0, 12)}</code> : '-'}
                            {tr.source_id ? (
                              <span className="muted"> / <code>{tr.source_id.slice(0, 12)}</code></span>
                            ) : null}
                          </div>
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
          </div>

          <div className="card">
            <div className="card-header">
              <h2>转码会话与回退记录</h2>
              <button type="button" onClick={loadSessions}>刷新</button>
            </div>
            {sessions.length === 0 ? <div className="empty-state">暂无转码记录</div> : (
              <div className="table-scroll">
                <table>
                  <thead>
                    <tr>
                      <th className="col-nowrap">会话 ID</th>
                      <th className="col-nowrap">格式</th>
                      <th className="col-nowrap">分辨率 / 码率</th>
                      <th className="col-nowrap">请求/实际后端</th>
                      <th className="col-nowrap">状态</th>
                      <th className="col-actions">操作</th>
                    </tr>
                  </thead>
                  <tbody>
                    {sessions.map((s: any) => {
                      const resLabel = s.target_width && s.target_height ? `${s.target_width}×${s.target_height}` : '原画'
                      const brMbps = s.bitrate ? `${(s.bitrate / 1_000_000).toFixed(2)} Mbps` : '-'
                      return (
                        <tr key={s.id}>
                          <td data-label="会话 ID" className="col-nowrap"><code>{String(s.id || '').slice(0, 12)}</code></td>
                          <td data-label="格式" className="col-nowrap">{s.format}</td>
                          <td data-label="分辨率 / 码率" className="col-nowrap">{resLabel} · {brMbps}</td>
                          <td data-label="请求/实际后端" className="col-nowrap">{s.requested_backend} → <strong>{s.actual_backend}</strong></td>
                          <td data-label="状态" className="col-nowrap"><span className={`tag ${s.status === 'running' ? (s.throttled ? 'warn' : 'ok') : s.status === 'failed' ? 'err' : 'warn'}`}>{s.throttled ? '节流中' : s.status === 'running' ? '运行中' : s.status}</span></td>
                          <td data-label="操作" className="col-actions">
                            <div className="table-actions">
                              {s.status === 'running' ? <button type="button" className="danger" onClick={() => stopSession(s.id)}>停止</button> : '-'}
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

          {bench && (
            <div className="card">
              <div className="card-header">
                <h2>硬件转码测试</h2>
                <button type="button" onClick={() => setBench(null)}>收起</button>
              </div>
              <div className="bench-grid">
                <div className="bench-metric">
                  <div className="bench-metric-label">目标后端</div>
                  <div className="bench-metric-val">{bench.backend}</div>
                </div>
                <div className="bench-metric">
                  <div className="bench-metric-label">实际路径</div>
                  <div className="bench-metric-val">
                    <span className={`tag ${bench.effective_mode === 'hw_full' || bench.effective_mode === 'hw_upload' ? 'ok' : 'warn'}`}>
                      {effectiveModeLabel(bench.effective_mode)}
                    </span>
                  </div>
                </div>
                <div className="bench-metric">
                  <div className="bench-metric-label">软解 CPU</div>
                  <div className="bench-metric-val">{bench.sw_cpu_ms} ms</div>
                </div>
                <div className="bench-metric">
                  <div className="bench-metric-label">硬解 CPU</div>
                  <div className="bench-metric-val">{bench.hw_cpu_ms} ms</div>
                </div>
                <div className="bench-metric">
                  <div className="bench-metric-label">CPU 降幅</div>
                  <div className="bench-metric-val">
                    <span className={`tag ${(bench.cpu_reduction_pct || 0) >= 50 ? 'ok' : 'warn'}`}>
                      {Number(bench.cpu_reduction_pct || 0).toFixed(1)}%
                    </span>
                  </div>
                </div>
              </div>
              <div className="inset-panel">
                <div>{bench.detail}</div>
                {bench.error && <div style={{ color: 'var(--warn-text)', marginTop: 6 }}>驱动输出：{bench.error}</div>}
              </div>
            </div>
          )}

          {loading || !probe ? (
            <SkeletonCard />
          ) : (
            <div className="card">
              <div className="card-header">
                <h2>硬件加速后端</h2>
              </div>
              <div className="table-scroll">
                <table>
                  <thead>
                    <tr>
                      <th className="col-nowrap">后端</th>
                      <th className="col-nowrap">设备节点</th>
                      <th className="col-nowrap">设备检测</th>
                      <th className="col-tags">实测能力</th>
                      <th className="col-wide">诊断说明</th>
                    </tr>
                  </thead>
                  <tbody>
                    {hwResults.map((h: any) => (
                      <tr key={h.backend}>
                        <td data-label="后端" className="col-nowrap">
                          <div className="tag-group">
                            <strong>{h.backend}</strong>
                            {h.deprecated && <span className="tag warn">已弃用</span>}
                          </div>
                        </td>
                        <td data-label="设备节点" className="col-nowrap"><code>{h.device_path || '-'}</code></td>
                        <td data-label="设备检测" className="col-nowrap">
                          <span className={`tag ${h.detected ? 'ok' : 'warn'}`}>
                            {h.detected ? '已检测' : '未可用'}
                          </span>
                        </td>
                        <td data-label="实测能力" className="col-tags">
                          <div className="tag-group">
                            <span className={`tag ${h.usable_v02 ? 'ok' : 'warn'}`}>
                              {h.usable_v02 ? (h.hevc10bit_hw_decode ? '全硬解可用' : '硬编可用') : '软解回退'}
                            </span>
                            {h.av1_hw_encode && <span className="tag ok">AV1</span>}
                            {h.hdr_tonemap_supported && <span className="tag">HDR 映射</span>}
                          </div>
                        </td>
                        <td data-label="诊断说明" className="col-wide">
                          <div>{h.capability_note ? `${h.capability_note}；` : ''}{h.reason}</div>
                          {h.test_output_excerpt && (
                            <details style={{ marginTop: 6 }}>
                              <summary className="muted" style={{ cursor: 'pointer', fontSize: 12 }}>查看诊断日志</summary>
                              <pre className="log-box" style={{ marginTop: 6, maxHeight: 140, padding: '8px 10px' }}>{h.test_output_excerpt}</pre>
                            </details>
                          )}
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            </div>
          )}
        </>
      ) : (
        settings && (
        <div className="card">
          <div className="card-header">
            <h2>转码参数配置</h2>
          </div>
          <form onSubmit={saveTranscodeCfg}>
            <div className="config-sections">
              <section className="config-group">
                <div className="config-group-header">
                  <h3 className="config-group-title">硬件加速</h3>
                </div>
                <div className="config-fields">
                  <label className="toggle-card">
                    <div>
                      <div className="toggle-card-title">按需转码</div>
                    </div>
                    <input
                      type="checkbox"
                      className="switch-input"
                      checked={enableTranscoding}
                      onChange={(e) => setEnableTranscoding(e.target.checked)}
                    />
                  </label>
                  <label>
                    优先加速后端
                    <select value={backend} onChange={(e) => setBackend(e.target.value)}>
                      <option value="auto">自动</option>
                      <option value="vaapi">VAAPI</option>
                      <option value="qsv" disabled={!enableExperimentalHW}>Intel QSV</option>
                      <option value="nvenc" disabled={!enableExperimentalHW}>NVIDIA NVENC</option>
                      <option value="rkmpp" disabled={!enableExperimentalHW}>Rockchip MPP</option>
                      <option value="v4l2" disabled={!enableExperimentalHW}>V4L2</option>
                      <option value="software">软解</option>
                    </select>
                  </label>
                  <label>
                    设备节点路径
                    <input
                      value={devicePath}
                      onChange={(e) => setDevicePath(e.target.value)}
                      placeholder="留空自动识别 /dev/dri/renderD128"
                    />
                  </label>
                  <label className="toggle-card">
                    <div>
                      <div className="toggle-card-title">允许其他硬件加速后端</div>
                    </div>
                    <input
                      type="checkbox"
                      className="switch-input"
                      checked={enableExperimentalHW}
                      onChange={(e) => handleToggleExperimental(e.target.checked)}
                    />
                  </label>
                </div>
              </section>

              <section className="config-group">
                <div className="config-group-header">
                  <h3 className="config-group-title">输出与编码</h3>
                </div>
                <div className="config-fields">
                  <label>
                    HLS 封装格式
                    <select value={format} onChange={(e) => setFormat(e.target.value)}>
                      <option value="ts">MPEG-TS (.ts)</option>
                      <option value="fmp4">fMP4 (init.mp4 + .m4s)</option>
                    </select>
                  </label>
                  <label>
                    编码预设（Preset）
                    <select value={preset} onChange={(e) => setPreset(e.target.value)}>
                      <option value="ultrafast">ultrafast（最快）</option>
                      <option value="superfast">superfast</option>
                      <option value="veryfast">veryfast（推荐）</option>
                      <option value="fast">fast</option>
                      <option value="medium">medium（高压缩）</option>
                    </select>
                  </label>
                  <label className="toggle-card">
                    <div>
                      <div className="toggle-card-title">自适应码率（ABR）</div>
                    </div>
                    <input
                      type="checkbox"
                      className="switch-input"
                      checked={enableAdaptive}
                      onChange={(e) => setEnableAdaptive(e.target.checked)}
                    />
                  </label>
                </div>
              </section>

              <section className="config-group">
                <div className="config-group-header">
                  <h3 className="config-group-title">并发与保护</h3>
                </div>
                <div className="config-fields">
                  <label>
                    最大并发转码路数
                    <input type="number" min={1} max={16} value={maxConc} onChange={(e) => setMaxConc(e.target.value)} />
                  </label>
                  <label>
                    节流缓冲（秒）
                    <input type="number" min={5} value={throttleSecs} onChange={(e) => setThrottleSecs(e.target.value)} />
                  </label>
                  <label>
                    低磁盘暂停阈值（MB）
                    <input type="number" min={100} value={minFreeMB} onChange={(e) => setMinFreeMB(e.target.value)} />
                  </label>
                </div>
              </section>
            </div>

            <div className="form-footer" style={{ justifyContent: 'flex-end' }}>
              <LoadingButton type="submit" className="primary" loading={saving} loadingText="保存中...">
                保存转码配置
              </LoadingButton>
            </div>
          </form>
        </div>
        )
      )}
    </div>
  )
}
