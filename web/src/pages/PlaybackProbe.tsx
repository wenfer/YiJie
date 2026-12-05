import React, { useEffect, useState } from 'react'
import { api } from '../lib/api'
import { useToast } from '../hooks/useToast'

function shortToolVersion(raw?: string): string {
  if (!raw) return '未检测到'
  const m = raw.match(/version\s+([^\s]+)/i)
  if (m?.[1]) return m[1]
  return raw.replace(/\s*Copyright[\s\S]*$/i, '').trim() || raw
}

export default function PlaybackProbe() {
  const [probe, setProbe] = useState<any>(null)
  const [settings, setSettings] = useState<any>(null)
  const [sessions, setSessions] = useState<any[]>([])
  const [bench, setBench] = useState<any>(null)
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

  const loadAll = async (rescan = false) => {
    setLoading(true)
    try {
      const [p, s, sess] = await Promise.all([
        api('/api/v1/system/probe', { method: rescan ? 'POST' : 'GET' }),
        api('/api/v1/system/settings'),
        api('/api/v1/transcode/sessions'),
      ])
      setProbe(p)
      setSettings(s)
      setSessions(Array.isArray(sess) ? sess : [])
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

  const runBenchmark = async () => {
    setBenchLoading(true)
    try {
      const r = await api('/api/v1/system/transcode/benchmark', {
        method: 'POST',
        body: JSON.stringify({ backend, device_path: devicePath, preset }),
      })
      setBench(r)
      toast.ok(`硬解实测完成（${r.backend} / ${r.effective_mode}）`)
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
          transcode_max_concurrent: parseInt(maxConc, 10) || 2,
          transcode_throttle_secs: parseInt(throttleSecs, 10) || 30,
          transcode_min_free_mb: parseInt(minFreeMB, 10) || 1024,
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
      <div className="page-header">
        <div>
          <h1 style={{ margin: 0 }}>播放与转码</h1>
          <p className="page-subtitle">直放优先；仅在超限、不兼容或烧录字幕时按需生成 HLS，硬解异常自动回退软解。</p>
        </div>
        <div className="row" style={{ flexShrink: 0 }}>
          <button type="button" onClick={() => loadAll(true)} disabled={loading}>
            {loading ? '探测中...' : '重新探测'}
          </button>
          <button type="button" className="primary" onClick={runBenchmark} disabled={benchLoading}>
            {benchLoading ? '实测中...' : '一键硬解测试'}
          </button>
        </div>
      </div>

      {err && <div className="alert err">{err}</div>}

      {loading || !probe ? (
        <div className="card">正在读取硬件与转码环境探测结果...</div>
      ) : (
        <div className="env-grid">
          <div className="env-box">
            <div className="env-box-title">运行环境</div>
            <div className="kv-list">
              <div className="kv-item">
                <span className="kv-label">系统平台</span>
                <span className="kv-value"><code>{probe.os}/{probe.arch}</code></span>
              </div>
              <div className="kv-item">
                <span className="kv-label">转码模式</span>
                <span className={`tag ${probe.transcode_mode === 'on_demand_hls_v02' ? 'ok' : 'warn'}`}>
                  {probe.transcode_mode === 'on_demand_hls_v02' ? '按需 HLS' : '未启用（缺 ffmpeg）'}
                </span>
              </div>
              <div className="kv-item">
                <span className="kv-label">可用硬解</span>
                <span className="kv-value">{usableBackends.length > 0 ? usableBackends.join(' / ') : '仅软解'}</span>
              </div>
            </div>
          </div>

          <div className="env-box">
            <div className="env-box-title">媒体工具链</div>
            <div className="kv-list">
              <div className="kv-item">
                <span className="kv-label">ffmpeg</span>
                <span className={`tag ${probe.ffmpeg_found ? 'ok' : 'warn'}`} title={probe.ffmpeg_found ? probe.ffmpeg_version : probe.ffmpeg_error}>
                  {probe.ffmpeg_found ? shortToolVersion(probe.ffmpeg_version) : (probe.ffmpeg_error || '未找到')}
                </span>
              </div>
              <div className="kv-item">
                <span className="kv-label">ffprobe</span>
                <span className={`tag ${probe.ffprobe_found ? 'ok' : 'warn'}`} title={probe.ffprobe_found ? probe.ffprobe_version : probe.ffprobe_error}>
                  {probe.ffprobe_found ? shortToolVersion(probe.ffprobe_version) : (probe.ffprobe_error || '未找到')}
                </span>
              </div>
            </div>
          </div>

          <div className="env-box">
            <div className="env-box-title">AV1 编码能力</div>
            {probe.av1_encoders?.length > 0 ? (
              <div className="tag-group">
                {probe.av1_encoders.map((enc: string) => (
                  <span key={enc} className="tag"><code>{enc}</code></span>
                ))}
              </div>
            ) : (
              <div className="muted">无可用 AV1 编码器</div>
            )}
          </div>

          <div className="env-box">
            <div className="env-box-title">HDR 色调映射</div>
            {probe.hdr_tonemap_filters?.length > 0 ? (
              <div className="tag-group">
                {probe.hdr_tonemap_filters.map((f: string) => (
                  <span key={f} className="tag"><code>{f}</code></span>
                ))}
              </div>
            ) : (
              <div className="muted">无可用色调映射滤镜</div>
            )}
          </div>
        </div>
      )}

      {bench && (
        <div className="card">
          <div className="card-header">
            <h2>1080p HEVC 10-bit 基准测试报告</h2>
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
                  {bench.effective_mode}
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

      {settings && (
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
                      <div className="toggle-card-title">启用按需 HLS 转码</div>
                      <div className="toggle-card-desc">关闭后仅允许客户端直放</div>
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
                      <option value="auto">auto（优先 VAAPI 并自动回退）</option>
                      <option value="vaapi">vaapi（已验证）</option>
                      <option value="qsv" disabled={!enableExperimentalHW}>qsv（实验）</option>
                      <option value="nvenc" disabled={!enableExperimentalHW}>nvenc（实验）</option>
                      <option value="rkmpp" disabled={!enableExperimentalHW}>rkmpp（实验）</option>
                      <option value="v4l2" disabled={!enableExperimentalHW}>v4l2（实验 · 已弃用）</option>
                      <option value="software">software（纯软解）</option>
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
                      <div className="toggle-card-title">开启实验级硬解后端</div>
                      <div className="toggle-card-desc">允许选用 QSV / NVENC / RKMPP / V4L2</div>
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
                    <span className="field-hint">TS 兼容性最佳；fMP4 适合 HEVC / AV1</span>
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
                      <div className="toggle-card-desc">按客户端带宽自动输出多码率阶梯</div>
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
                    <span className="field-hint">超前播放进度达到该时长后暂停预转码</span>
                  </label>
                  <label>
                    低磁盘暂停阈值（MB）
                    <input type="number" min={100} value={minFreeMB} onChange={(e) => setMinFreeMB(e.target.value)} />
                  </label>
                </div>
              </section>
            </div>

            <div className="form-footer" style={{ justifyContent: 'flex-end' }}>
              <button type="submit" className="primary" disabled={saving}>
                {saving ? '保存中...' : '保存转码配置'}
              </button>
            </div>
          </form>
        </div>
      )}

      {!loading && probe && (
        <div className="card">
          <div className="card-header">
            <h2>硬件加速后端探测明细</h2>
            <span className={`tag ${usableBackends.length > 0 ? 'ok' : 'warn'}`}>
              可用 {usableBackends.length} / {hwResults.length} 项
            </span>
          </div>
          <div className="table-scroll">
            <table>
              <thead>
                <tr>
                  <th className="col-nowrap">后端</th>
                  <th className="col-nowrap">分级</th>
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
                    <td data-label="分级" className="col-nowrap">
                      <div className="badge-stack">
                        <span className={`tag ${h.tier === 'verified' ? 'ok' : 'warn'}`}>
                          {h.tier_label || (h.tier === 'verified' ? '已验证' : '实验')}
                        </span>
                        <span className="muted" style={{ fontSize: 12 }}>
                          {h.requirement}
                        </span>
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
                        {h.hdr_tonemap_supported && <span className="tag">ToneMap</span>}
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

      <div className="card">
        <div className="card-header">
          <h2>转码会话与回退记录</h2>
          <button type="button" onClick={loadSessions}>刷新</button>
        </div>
        {sessions.length === 0 ? <div className="empty-state">当前无活跃或历史转码会话</div> : (
          <div className="table-scroll">
            <table>
              <thead>
                <tr>
                  <th className="col-nowrap">会话 ID</th>
                  <th className="col-nowrap">格式</th>
                  <th className="col-nowrap">分辨率 / 码率</th>
                  <th className="col-nowrap">请求/实际后端</th>
                  <th className="col-text">回退原因</th>
                  <th className="col-nowrap">节流缓冲</th>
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
                      <td data-label="回退原因" className="col-text">{s.fallback_reason || '-'}</td>
                      <td data-label="节流缓冲" className="col-nowrap">{s.throttle_secs ? `${s.buffered_ahead_sec || 0}s / ${s.throttle_secs}s (${s.throttle_count || 0}次)` : '-'}</td>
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
    </div>
  )
}
