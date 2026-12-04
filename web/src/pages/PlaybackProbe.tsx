import React, { useEffect, useState } from 'react'
import { api } from '../lib/api'
import DirPickerModal from '../components/DirPickerModal'

const EXPERIMENTAL_BACKENDS = new Set(['qsv', 'nvenc', 'rkmpp', 'v4l2'])

function shortToolVersion(raw?: string): string {
  if (!raw) return '未检测到'
  const m = raw.match(/version\s+([^\s]+)/i)
  if (m?.[1]) return m[1]
  return raw.replace(/\s*Copyright[\s\S]*$/i, '').trim() || raw
}

export function PlaybackProbe() {
  const [probe, setProbe] = useState<any>(null)
  const [settings, setSettings] = useState<any>(null)
  const [sessions, setSessions] = useState<any[]>([])
  const [bench, setBench] = useState<any>(null)
  const [benchLoading, setBenchLoading] = useState(false)
  const [loading, setLoading] = useState(true)
  const [saving, setSaving] = useState(false)
  const [msg, setMsg] = useState('')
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
    } finally {
      setLoading(false)
    }
  }

  useEffect(() => { loadAll(false) }, [])

  const runBenchmark = async () => {
    setBenchLoading(true); setErr(''); setMsg('')
    try {
      const r = await api('/api/v1/system/transcode/benchmark', {
        method: 'POST',
        body: JSON.stringify({ backend, device_path: devicePath, preset }),
      })
      setBench(r)
      setMsg(`硬解实测完成（${r.backend} / ${r.effective_mode}）`)
    } catch (e: any) {
      setErr(e.message)
    } finally {
      setBenchLoading(false)
    }
  }

  const handleToggleExperimental = (checked: boolean) => {
    setEnableExperimentalHW(checked)
    if (!checked && EXPERIMENTAL_BACKENDS.has(backend)) {
      setBackend('auto')
    }
  }

  const saveTranscodeCfg = async (e: React.FormEvent) => {
    e.preventDefault()
    setSaving(true); setErr(''); setMsg('')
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
      setMsg('转码与硬件配置已保存')
      loadAll(false)
    } catch (e: any) {
      setErr(e.message)
    } finally {
      setSaving(false)
    }
  }

  const stopSession = async (id: string) => {
    await api(`/api/v1/transcode/sessions/${id}/stop`, { method: 'POST' })
    setMsg(`已停止转码会话 ${id}`)
    loadAll(false)
  }

  const hwResults: any[] = probe?.hardware_results || []
  const usableBackends = hwResults.filter((h) => h.usable_v02).map((h) => h.backend)

  return (
    <div>
      <div className="page-header">
        <div>
          <h1 style={{ margin: 0 }}>播放与转码</h1>
          <p className="page-subtitle">
            直放优先：客户端未限码率且支持直放时不拉起 ffmpeg；仅在禁用直放、码率超限或烧录字幕时按需生成 HLS（TS / fMP4），硬件阶段失败自动回退软解。
          </p>
        </div>
        <div className="row" style={{ flexShrink: 0 }}>
          <button type="button" onClick={() => loadAll(true)} disabled={loading}>
            {loading ? '探测中...' : '重新探测'}
          </button>
          <button type="button" className="primary" onClick={runBenchmark} disabled={benchLoading}>
            {benchLoading ? '正在实测 1080p HEVC...' : '一键硬解测试'}
          </button>
        </div>
      </div>

      {err && <div className="alert err">{err}</div>}
      {msg && <div className="alert ok">{msg}</div>}

      {/* 1. 运行环境与媒体能力总览 */}
      {loading || !probe ? (
        <div className="card">正在读取硬件与转码环境探测结果...</div>
      ) : (
        <div className="env-grid">
          <div className="env-box">
            <div className="env-box-title">运行环境与转码模式</div>
            <div className="kv-list">
              <div className="kv-item">
                <span className="kv-label">系统平台</span>
                <span className="kv-value"><code>{probe.os}/{probe.arch}</code></span>
              </div>
              <div className="kv-item">
                <span className="kv-label">当前模式</span>
                <span className={`tag ${probe.transcode_mode === 'on_demand_hls_v02' ? 'ok' : 'warn'}`}>
                  {probe.transcode_mode === 'on_demand_hls_v02' ? '按需 HLS' : '未启用（缺少 ffmpeg）'}
                </span>
              </div>
              <div className="kv-item">
                <span className="kv-label">可用硬解</span>
                <span className="kv-value">
                  {usableBackends.length > 0 ? usableBackends.join(' / ') : '仅软解'}
                </span>
              </div>
            </div>
          </div>

          <div className="env-box">
            <div className="env-box-title">媒体工具链</div>
            <div className="kv-list">
              <div className="kv-item">
                <span className="kv-label">ffmpeg</span>
                <span
                  className={`tag ${probe.ffmpeg_found ? 'ok' : 'warn'}`}
                  title={probe.ffmpeg_found ? probe.ffmpeg_version : probe.ffmpeg_error}
                >
                  {probe.ffmpeg_found ? shortToolVersion(probe.ffmpeg_version) : (probe.ffmpeg_error || '未找到')}
                </span>
              </div>
              <div className="kv-item">
                <span className="kv-label">ffprobe</span>
                <span
                  className={`tag ${probe.ffprobe_found ? 'ok' : 'warn'}`}
                  title={probe.ffprobe_found ? probe.ffprobe_version : probe.ffprobe_error}
                >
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
              <div className="muted">未检测到可用 AV1 编码器</div>
            )}
          </div>

          <div className="env-box">
            <div className="env-box-title">HDR / DV 色调映射</div>
            {probe.hdr_tonemap_filters?.length > 0 ? (
              <div className="tag-group">
                {probe.hdr_tonemap_filters.map((f: string) => (
                  <span key={f} className="tag"><code>{f}</code></span>
                ))}
              </div>
            ) : (
              <div className="muted">未检测到可用色调映射滤镜</div>
            )}
          </div>
        </div>
      )}

      {/* 2. 硬解基准实测报告 */}
      {bench && (
        <div className="card">
          <div className="card-header">
            <h2>1080p HEVC 10-bit 基准测试报告</h2>
            <button type="button" onClick={() => setBench(null)}>收起报告</button>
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
              <div className="bench-metric-label">硬解路径 CPU</div>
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

      {/* 3. 按作用分组的转码参数配置 */}
      {settings && (
        <div className="card">
          <div className="card-header">
            <div>
              <h2>转码参数配置</h2>
              <div className="muted">按功能划分为硬件加速策略、输出编码格式与并发资源保护</div>
            </div>
          </div>
          <form onSubmit={saveTranscodeCfg}>
            <div className="config-sections">
              <section className="config-group">
                <div className="config-group-header">
                  <h3 className="config-group-title">硬件与加速策略</h3>
                  <p className="config-group-desc">控制是否按需转码及硬件后端优先级</p>
                </div>
                <div className="config-fields">
                  <label>
                    启用按需 HLS 转码
                    <select
                      value={enableTranscoding ? 'true' : 'false'}
                      onChange={(e) => setEnableTranscoding(e.target.value === 'true')}
                    >
                      <option value="true">开启（按需转码）</option>
                      <option value="false">关闭（仅允许直放）</option>
                    </select>
                  </label>
                  <label>
                    优先加速后端
                    <select value={backend} onChange={(e) => setBackend(e.target.value)}>
                      <option value="auto">auto（优先已验证 VAAPI 并自动回退）</option>
                      <option value="vaapi">vaapi（已验证）</option>
                      <option value="qsv" disabled={!enableExperimentalHW}>qsv（实验通道）</option>
                      <option value="nvenc" disabled={!enableExperimentalHW}>nvenc（实验通道）</option>
                      <option value="rkmpp" disabled={!enableExperimentalHW}>rkmpp（实验通道）</option>
                      <option value="v4l2" disabled={!enableExperimentalHW}>v4l2（实验 · 官方已弃用）</option>
                      <option value="software">software（纯 libx264 软解）</option>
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
                  <h3 className="config-group-title">输出与编码质量</h3>
                  <p className="config-group-desc">决定 HLS 分片封装容器与转码速度预设</p>
                </div>
                <div className="config-fields">
                  <label>
                    HLS 封装格式
                    <select value={format} onChange={(e) => setFormat(e.target.value)}>
                      <option value="ts">MPEG-TS (.ts)</option>
                      <option value="fmp4">fMP4 (init.mp4 + .m4s)</option>
                    </select>
                    <span className="field-hint">TS 兼容性最佳；fMP4 更适合 HEVC / AV1 与低开销分片</span>
                  </label>
                  <label>
                    编码预设（Preset）
                    <select value={preset} onChange={(e) => setPreset(e.target.value)}>
                      <option value="ultrafast">ultrafast（最快 / CPU 最低）</option>
                      <option value="superfast">superfast</option>
                      <option value="veryfast">veryfast（默认推荐）</option>
                      <option value="fast">fast</option>
                      <option value="medium">medium（压缩率更高）</option>
                    </select>
                    <span className="field-hint">Preset 越快首帧越快、CPU 占用越低；越慢码率压缩更佳</span>
                  </label>
                  <label className="toggle-card">
                    <div>
                      <div className="toggle-card-title">网络自适应分辨率与码率（ABR）</div>
                      <div className="toggle-card-desc">根据客户端网络速度与带宽上限自动匹配分辨率阶梯并输出多码率 master.m3u8</div>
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
                  <h3 className="config-group-title">并发与资源保护</h3>
                  <p className="config-group-desc">限制同时转码数与磁盘/缓冲阈值</p>
                </div>
                <div className="config-fields">
                  <label>
                    最大并发转码路数
                    <input
                      type="number"
                      min={1}
                      max={16}
                      value={maxConc}
                      onChange={(e) => setMaxConc(e.target.value)}
                    />
                    <span className="field-hint">允许同时运行的转码任务上限（1 – 16 路）</span>
                  </label>
                  <label>
                    节流缓冲（秒）
                    <input
                      type="number"
                      min={5}
                      value={throttleSecs}
                      onChange={(e) => setThrottleSecs(e.target.value)}
                    />
                    <span className="field-hint">预转码领先当前播放进度达到该时长后自动节流暂停</span>
                  </label>
                  <label>
                    低磁盘暂停阈值（MB）
                    <input
                      type="number"
                      min={100}
                      value={minFreeMB}
                      onChange={(e) => setMinFreeMB(e.target.value)}
                    />
                    <span className="field-hint">缓存所在分区可用空间低于此值时拒绝新转码任务</span>
                  </label>
                </div>
              </section>
            </div>

            <div className="form-footer">
              <div className="muted">
                当前策略：{enableTranscoding ? '按需转码' : '仅直放'} · 后端 <code>{backend}</code> · 封装 <code>{format}</code> · 并发上限 {maxConc || 2} 路
              </div>
              <button type="submit" className="primary" disabled={saving}>
                {saving ? '保存中...' : '保存转码配置'}
              </button>
            </div>
          </form>
        </div>
      )}

      {/* 4. 硬件加速后端探测明细 */}
      {!loading && probe && (
        <div className="card">
          <div className="card-header">
            <div>
              <h2>硬件加速后端探测明细</h2>
              <div className="muted">基于真实 ffmpeg 管线检测各加速接口的解码、编码与色调映射支持情况</div>
            </div>
            <span className={`tag ${usableBackends.length > 0 ? 'ok' : 'warn'}`}>
              可用 {usableBackends.length} / {hwResults.length} 项
            </span>
          </div>
          <div className="table-scroll">
            <table>
              <thead>
                <tr>
                  <th className="nowrap-col">加速后端</th>
                  <th className="nowrap-col">分级 / 支持度</th>
                  <th className="nowrap-col">设备节点</th>
                  <th className="nowrap-col">设备检测</th>
                  <th>实测能力</th>
                  <th>能力说明与诊断</th>
                </tr>
              </thead>
              <tbody>
                {hwResults.map((h: any) => (
                  <tr key={h.backend}>
                    <td data-label="加速后端">
                      <div className="tag-group">
                        <strong>{h.backend}</strong>
                        {h.deprecated && <span className="tag warn">已弃用</span>}
                      </div>
                    </td>
                    <td data-label="分级 / 支持度" className="nowrap-col">
                      <div className="badge-stack">
                        <span className={`tag ${h.tier === 'verified' ? 'ok' : 'warn'}`}>
                          {h.tier_label || (h.tier === 'verified' ? '已验证' : '实验')}
                        </span>
                        <span className="muted" style={{ fontSize: 12 }}>
                          {h.requirement}{h.tier !== 'verified' ? ' · 默认关闭' : ''}
                        </span>
                      </div>
                    </td>
                    <td data-label="设备节点" className="nowrap-col">
                      <code>{h.device_path || '-'}</code>
                    </td>
                    <td data-label="设备检测" className="nowrap-col">
                      <span className={`tag ${h.detected ? 'ok' : 'warn'}`}>
                        {h.detected ? '检测到设备' : '未可用'}
                      </span>
                    </td>
                    <td data-label="实测能力" style={{ minWidth: 180 }}>
                      <div className="tag-group">
                        <span className={`tag ${h.usable_v02 ? 'ok' : 'warn'}`}>
                          {h.usable_v02 ? (h.hevc10bit_hw_decode ? '全硬解可用' : '硬编可用（软解回退）') : '不可用/软解回退'}
                        </span>
                        {h.av1_hw_encode && <span className="tag ok">AV1</span>}
                        {h.hdr_tonemap_supported && <span className="tag">ToneMap</span>}
                      </div>
                    </td>
                    <td data-label="能力说明与诊断" style={{ minWidth: 260 }}>
                      <div>{h.capability_note ? `${h.capability_note}；` : ''}{h.reason}</div>
                      {h.test_output_excerpt && (
                        <details style={{ marginTop: 6 }}>
                          <summary className="muted" style={{ cursor: 'pointer', fontSize: 12 }}>查看原始诊断日志</summary>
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

      {/* 5. 转码会话与硬件回退记录 */}
      <div className="card">
        <div className="card-header">
          <h2>转码会话与硬件回退记录</h2>
          <button type="button" onClick={() => loadAll(false)}>刷新会话</button>
        </div>
        {sessions.length === 0 ? <div className="empty-state">当前无活跃或历史转码会话</div> : (
          <div className="table-scroll">
            <table>
              <thead><tr><th>会话 ID</th><th>格式</th><th>分辨率 / 码率</th><th>请求/实际后端</th><th>回退原因</th><th>节流缓冲</th><th>状态</th><th>操作</th></tr></thead>
              <tbody>
                {sessions.map((s: any) => {
                  const resLabel = s.target_width && s.target_height ? `${s.target_width}×${s.target_height}` : '原画分辨率'
                  const brMbps = s.bitrate ? `${(s.bitrate / 1_000_000).toFixed(2)} Mbps` : '-'
                  return (
                  <tr key={s.id}>
                    <td data-label="会话 ID"><code>{String(s.id || '').slice(0, 12)}</code></td>
                    <td data-label="格式">{s.format}</td>
                    <td data-label="分辨率 / 码率">{resLabel} · {brMbps}</td>
                    <td data-label="请求/实际后端">{s.requested_backend} → <strong>{s.actual_backend}</strong></td>
                    <td data-label="回退原因">{s.fallback_reason || '-'}</td>
                    <td data-label="节流缓冲">{s.throttle_secs ? `${s.buffered_ahead_sec || 0}s / ${s.throttle_secs}s (${s.throttle_count || 0}次)` : '-'}</td>
                    <td data-label="状态"><span className={`tag ${s.status === 'running' ? (s.throttled ? 'warn' : 'ok') : s.status === 'failed' ? 'err' : 'warn'}`}>{s.throttled ? '节流暂停中' : s.status}</span></td>
                    <td data-label="操作">{s.status === 'running' ? <button type="button" className="danger" onClick={() => stopSession(s.id)}>停止</button> : '-'}</td>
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

export function UsersDevices() {
  const [users, setUsers] = useState<any[]>([])
  const [devices, setDevices] = useState<any[]>([])
  const [username, setUsername] = useState('')
  const [password, setPassword] = useState('')
  const [role, setRole] = useState('user')
  const [canDelete, setCanDelete] = useState(false)
  const [err, setErr] = useState('')
  const [msg, setMsg] = useState('')

  const load = async () => {
    try {
      const [u, d] = await Promise.all([api('/api/v1/users'), api('/api/v1/devices')])
      setUsers(u || []); setDevices(d || [])
      setErr('')
    } catch (e: any) { setErr(e.message) }
  }

  useEffect(() => { load() }, [])

  const createUser = async (e: React.FormEvent) => {
    e.preventDefault()
    setErr(''); setMsg('')
    try {
      await api('/api/v1/users', {
        method: 'POST',
        body: JSON.stringify({ username, password, role, can_delete: role === 'admin' ? true : canDelete })
      })
      setUsername(''); setPassword(''); setCanDelete(false)
      setMsg('用户创建成功')
      load()
    } catch (e: any) { setErr(e.message) }
  }

  return (
    <div>
      <h1 style={{ marginTop: 0 }}>用户与设备</h1>
      {err && <div className="alert err">{err}</div>}
      {msg && <div className="alert ok">{msg}</div>}

      <div className="card">
        <h2 style={{ marginTop: 0 }}>新增用户</h2>
        <form onSubmit={createUser} className="row">
          <input placeholder="用户名" value={username} onChange={(e) => setUsername(e.target.value)} style={{ maxWidth: 180 }} required />
          <input placeholder="密码" type="password" value={password} onChange={(e) => setPassword(e.target.value)} style={{ maxWidth: 180 }} required />
          <select value={role} onChange={(e) => setRole(e.target.value)} style={{ maxWidth: 140 }}>
            <option value="user">普通用户</option>
            <option value="admin">管理员</option>
          </select>
          <label className="row" style={{ gap: 6 }}>
            <input
              type="checkbox"
              checked={role === 'admin' ? true : canDelete}
              disabled={role === 'admin'}
              onChange={(e) => setCanDelete(e.target.checked)}
              style={{ width: 'auto' }}
            />
            允许删除媒体
          </label>
          <button type="submit" className="primary">创建用户</button>
        </form>
      </div>

      <div className="card">
        <h2 style={{ marginTop: 0 }}>用户列表</h2>
        <table>
          <thead><tr><th>用户名</th><th>角色</th><th>删除权限</th><th>状态</th><th>操作</th></tr></thead>
          <tbody>
            {users.map(u => {
              const allowsDel = u.role === 'admin' || !!u.can_delete
              return (
              <tr key={u.id}>
                <td data-label="用户名">{u.username}</td>
                <td data-label="角色">{u.role}</td>
                <td data-label="删除权限"><span className={`tag ${allowsDel ? 'ok' : ''}`}>{allowsDel ? '允许删除' : '仅只读'}</span></td>
                <td data-label="状态"><span className={`tag ${u.disabled ? 'err' : 'ok'}`}>{u.disabled ? '已禁用' : '正常'}</span></td>
                <td data-label="操作" className="row">
                  {u.role !== 'admin' && (
                    <button onClick={async () => { await api(`/api/v1/users/${u.id}/delete-permission`, { method: 'POST', body: JSON.stringify({ can_delete: !u.can_delete }) }); load() }}>
                      {u.can_delete ? '禁止删除' : '允许删除'}
                    </button>
                  )}
                  <button onClick={async () => { await api(`/api/v1/users/${u.id}/disable`, { method: 'POST', body: JSON.stringify({ disabled: !u.disabled }) }); load() }}>
                    {u.disabled ? '启用' : '禁用'}
                  </button>
                  <button className="danger" onClick={async () => { await api(`/api/v1/users/${u.id}`, { method: 'DELETE' }); load() }}>删除</button>
                </td>
              </tr>
              )
            })}
          </tbody>
        </table>
      </div>

      <div className="card">
        <h2 style={{ marginTop: 0 }}>已连接客户端与会话</h2>
        {devices.length === 0 ? <div className="empty-state">暂无已连接设备</div> : (
          <table>
            <thead><tr><th>用户</th><th>客户端</th><th>设备</th><th>IP</th><th>最近活跃</th><th>操作</th></tr></thead>
            <tbody>
              {devices.map(d => (
                <tr key={d.id}>
                  <td data-label="用户">{d.username}</td>
                  <td data-label="客户端">{d.client_name || d.token_kind} {d.client_version}</td>
                  <td data-label="设备">{d.device_name || '-'}</td>
                  <td data-label="IP">{d.remote_ip || '-'}</td>
                  <td data-label="最近活跃">{d.last_active_at}</td>
                  <td data-label="操作"><button className="danger" onClick={async () => { await api(`/api/v1/devices/${d.id}/revoke`, { method: 'POST' }); load() }}>强制下线</button></td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </div>
    </div>
  )
}

export function SettingsPage() {
  const [settings, setSettings] = useState<any>(null)
  const [serverName, setServerName] = useState('YiJie')
  const [logLevel, setLogLevel] = useState('info')
  const [enableThumbs, setEnableThumbs] = useState(true)
  const [mediaDirsText, setMediaDirsText] = useState('')
  const [dirPickerOpen, setDirPickerOpen] = useState(false)
  const [logs, setLogs] = useState<string[]>([])
  const [tasksList, setTasksList] = useState<any[]>([])
  const [backups, setBackups] = useState<any[]>([])
  const [bundleText, setBundleText] = useState('')
  const [unifiedBase64, setUnifiedBase64] = useState('')
  const [unifiedPreflight, setUnifiedPreflight] = useState<any>(null)
  const [unifiedRestoreRep, setUnifiedRestoreRep] = useState<any>(null)
  const [validateDirs, setValidateDirs] = useState(false)
  const [preflightRep, setPreflightRep] = useState<any>(null)
  const [refills, setRefills] = useState<Record<string, string>>({})
  const [importRep, setImportRep] = useState<any>(null)
  const [restoreTab, setRestoreTab] = useState<'unified' | 'json'>('unified')
  const [saving, setSaving] = useState(false)
  const [msg, setMsg] = useState('')
  const [err, setErr] = useState('')

  const load = async () => {
    try {
      const [s, l, t, b] = await Promise.all([
        api('/api/v1/system/settings'),
        api('/api/v1/system/logs'),
        api('/api/v1/system/tasks'),
        api('/api/v1/system/backups')
      ])
      setSettings(s)
      setServerName(s.server_name)
      setLogLevel(s.log_level)
      setEnableThumbs(Boolean(s.enable_preview_thumbnails))
      setMediaDirsText(Array.isArray(s.media_dirs) ? s.media_dirs.join('\n') : '')
      setLogs(l?.lines || [])
      setTasksList(t || [])
      setBackups(b || [])
    } catch (e: any) { setErr(e.message) }
  }

  useEffect(() => { load() }, [])

  const save = async (e: React.FormEvent) => {
    e.preventDefault()
    setSaving(true); setErr(''); setMsg('')
    try {
      const mediaDirs = mediaDirsText.split('\n').map(d => d.trim()).filter(Boolean)
      await api('/api/v1/system/settings', {
        method: 'PUT',
        body: JSON.stringify({ server_name: serverName, log_level: logLevel, enable_preview_thumbnails: enableThumbs, media_dirs: mediaDirs })
      })
      setMsg('系统设置已保存')
      load()
    } catch (e: any) { setErr(e.message) }
    finally { setSaving(false) }
  }

  const triggerBackup = async () => {
    setErr(''); setMsg('')
    try {
      const r = await api('/api/v1/system/backup', { method: 'POST' })
      setMsg(`一致性备份已完成：${r.backup_path}`)
      load()
    } catch (e: any) { setErr(e.message) }
  }

  const verifyRestoreBackup = async (name: string) => {
    setErr(''); setMsg('')
    try {
      const r = await api('/api/v1/system/backups/restore', {
        method: 'POST',
        body: JSON.stringify({ backup_name: name })
      })
      setMsg(r.message)
    } catch (e: any) { setErr(e.message) }
  }

  const exportConfigBundle = async () => {
    setErr(''); setMsg(''); setImportRep(null)
    try {
      const b = await api('/api/v1/system/config-bundle/export')
      const txt = JSON.stringify(b, null, 2)
      setBundleText(txt)
      setPreflightRep(null)
      setRestoreTab('json')
      try {
        const blob = new Blob([txt], { type: 'application/json' })
        const url = URL.createObjectURL(blob)
        const a = document.createElement('a')
        a.href = url
        a.download = 'yijie-config-bundle.json'
        a.click()
        URL.revokeObjectURL(url)
      } catch {}
      setMsg(`已导出完整配置包（包含全部系统与插件配置项）`)
    } catch (e: any) { setErr(e.message) }
  }

  const exportUnifiedBackup = async () => {
    setErr(''); setMsg(''); setUnifiedRestoreRep(null)
    try {
      const res = await api('/api/v1/system/unified-backup/export?format=json')
      setUnifiedBase64(res.archive_base64 || '')
      setUnifiedPreflight(null)
      setRestoreTab('unified')
      try {
        const bin = Uint8Array.from(atob(res.archive_base64), (c) => c.charCodeAt(0))
        const blob = new Blob([bin], { type: 'application/gzip' })
        const url = URL.createObjectURL(blob)
        const a = document.createElement('a')
        a.href = url
        a.download = res.filename || 'yijie-unified-backup.tar.gz'
        a.click()
        URL.revokeObjectURL(url)
      } catch {}
      setMsg(`统一备份包已生成（含 SQLite 快照 schema v${res.manifest?.schema_version} 与完整配置）`)
      load()
    } catch (e: any) { setErr(e.message) }
  }

  const preflightUnified = async () => {
    setErr(''); setMsg(''); setUnifiedRestoreRep(null)
    try {
      const rep = await api('/api/v1/system/unified-backup/preflight', {
        method: 'POST',
        body: JSON.stringify({ archive_base64: unifiedBase64, validate_dirs: validateDirs })
      })
      setUnifiedPreflight(rep)
      setPreflightRep(rep.config_preflight || null)
      if (!rep.valid) {
        setErr(`统一备份包预检未通过：${(rep.errors || []).join('；')}`)
      } else {
        setMsg(`统一备份包预检通过：SQLite integrity OK，schema v${rep.manifest?.schema_version}`)
      }
    } catch (e: any) { setErr(e.message) }
  }

  const restoreUnified = async () => {
    setErr(''); setMsg('')
    try {
      const rep = await api('/api/v1/system/unified-backup/restore', {
        method: 'POST',
        body: JSON.stringify({ archive_base64: unifiedBase64, validate_dirs: validateDirs, refills })
      })
      setUnifiedRestoreRep(rep)
      setMsg(rep.message || '统一备份包已导入')
      load()
    } catch (e: any) { setErr(e.message) }
  }

  const loadBundleFile = async (e: React.ChangeEvent<HTMLInputElement>) => {
    const f = e.target.files?.[0]
    if (!f) return
    if (f.name.endsWith('.json')) {
      const txt = await f.text()
      setBundleText(txt)
      setUnifiedBase64('')
      setRestoreTab('json')
    } else {
      const buf = new Uint8Array(await f.arrayBuffer())
      let b64 = ''
      for (let i = 0; i < buf.length; i += 8192) {
        b64 += String.fromCharCode(...buf.subarray(i, i + 8192))
      }
      setUnifiedBase64(btoa(b64))
      setRestoreTab('unified')
    }
    setPreflightRep(null)
    setUnifiedPreflight(null)
    setImportRep(null)
    setUnifiedRestoreRep(null)
  }

  const preflightBundle = async () => {
    setErr(''); setMsg(''); setImportRep(null)
    try {
      const bundle = JSON.parse(bundleText)
      const rep = await api('/api/v1/system/config-bundle/preflight', {
        method: 'POST',
        body: JSON.stringify({ bundle, validate_dirs: validateDirs })
      })
      setPreflightRep(rep)
      if (!rep.valid) {
        setErr(`预检未通过：${(rep.errors || []).join('；')}`)
      } else {
        setMsg(`预检通过：可迁移 ${rep.libraries_count} 个媒体库、${rep.watch_dirs_count} 个监控目录、${rep.strm_tasks_count} 个 .strm 任务`)
      }
    } catch (e: any) { setErr(e.message) }
  }

  const importBundle = async () => {
    setErr(''); setMsg('')
    try {
      const bundle = JSON.parse(bundleText)
      const rep = await api('/api/v1/system/config-bundle/import', {
        method: 'POST',
        body: JSON.stringify({ bundle, validate_dirs: validateDirs, refills })
      })
      setImportRep(rep)
      setMsg(`配置迁移导入完成：应用 ${rep.libraries_applied} 个媒体库、${rep.watch_dirs_applied} 个监控目录、补填凭据 ${rep.refilled_count} 项`)
      load()
    } catch (e: any) { setErr(e.message) }
  }

  if (!settings) return <div className="card">正在加载系统设置...</div>

  const mediaDirsCount = mediaDirsText.split('\n').map(d => d.trim()).filter(Boolean).length

  return (
    <div>
      <div className="page-header">
        <div>
          <h1 style={{ margin: 0 }}>系统设置</h1>
          <p className="page-subtitle">
            管理基础服务与媒体目录配置、统一备份恢复与迁移，以及后台任务和运行日志。
          </p>
        </div>
        <button type="button" onClick={load}>刷新状态</button>
      </div>

      {err && <div className="alert err">{err}</div>}
      {msg && <div className="alert ok">{msg}</div>}

      {/* 1. 基础服务与媒体目录配置（按作用分左右两栏，对齐整齐） */}
      <div className="card">
        <div className="card-header">
          <div>
            <h2>基础服务与媒体目录配置</h2>
            <div className="muted">配置服务名称、日志级别、缩略图生成及媒体目录访问白名单（刮削密钥请在「刮削配置」中管理）</div>
          </div>
        </div>
        <form onSubmit={save}>
          <div className="settings-form-split">
            <section className="config-group">
              <div className="config-group-header">
                <h3 className="config-group-title">基础服务与缩略图</h3>
                <p className="config-group-desc">服务端显示标识、日志输出与预览图生成选项</p>
              </div>
              <div className="config-fields">
                <label>
                  服务器显示名称
                  <input value={serverName} onChange={(e) => setServerName(e.target.value)} />
                </label>
                <div className="settings-fields-2col">
                  <label>
                    日志级别
                    <select value={logLevel} onChange={(e) => setLogLevel(e.target.value)}>
                      <option value="debug">debug</option>
                      <option value="info">info</option>
                      <option value="warn">warn</option>
                      <option value="error">error</option>
                    </select>
                  </label>
                  <label>
                    预览图 / 章节图
                    <select value={enableThumbs ? 'true' : 'false'} onChange={(e) => setEnableThumbs(e.target.value === 'true')}>
                      <option value="true">启用生成</option>
                      <option value="false">关闭</option>
                    </select>
                  </label>
                </div>
              </div>
            </section>

            <section className="config-group">
              <div className="config-group-header" style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 10 }}>
                <div>
                  <h3 className="config-group-title">绑定媒体目录白名单</h3>
                  <p className="config-group-desc">每行一个绝对路径，限制服务允许访问的根目录</p>
                </div>
                <button type="button" onClick={() => setDirPickerOpen(true)} style={{ flexShrink: 0 }}>
                  浏览添加目录
                </button>
              </div>
              <textarea
                rows={4}
                value={mediaDirsText}
                onChange={(e) => setMediaDirsText(e.target.value)}
                placeholder="/media"
                style={{ fontFamily: 'ui-monospace, SFMono-Regular, Menlo, Consolas, monospace', fontSize: 13 }}
              />
            </section>
          </div>

          <div className="form-footer">
            <div className="muted">
              当前配置：{serverName || 'YiJie'} · 日志级别 <code>{logLevel}</code> · 预览图 {enableThumbs ? '开启' : '关闭'} · 已绑定 {mediaDirsCount} 个目录
            </div>
            <button type="submit" className="primary" disabled={saving}>
              {saving ? '保存中...' : '保存设置'}
            </button>
          </div>
        </form>
        <DirPickerModal
          open={dirPickerOpen}
          initialPath={mediaDirsText.split('\n').map(d => d.trim()).filter(Boolean).slice(-1)[0] || ''}
          mode="system"
          title="添加绑定媒体目录"
          onSelect={(dir) => {
            const current = mediaDirsText.split('\n').map(d => d.trim()).filter(Boolean)
            if (!current.includes(dir)) {
              setMediaDirsText([...current, dir].join('\n'))
            }
          }}
          onClose={() => setDirPickerOpen(false)}
        />
      </div>

      {/* 3. 备份、恢复与迁移中心（统一整合一致性备份、自动备份记录与迁移包导入导出） */}
      <div className="card" data-testid="config-bundle-card">
        <div className="card-header">
          <div>
            <h2>备份、恢复与迁移中心</h2>
            <div className="muted">
              统一管理 <code>VACUUM INTO</code> 数据库快照与完整配置迁移包（保留密钥与插件凭据，不含 <code>.master.key</code>）
            </div>
          </div>
          <button type="button" onClick={triggerBackup}>执行数据库一致性备份</button>
        </div>

        <div className="backup-split">
          {/* 左侧：导出备份 */}
          <section className="config-group">
            <div className="config-group-header">
              <h3 className="config-group-title">导出备份与配置</h3>
              <p className="config-group-desc">按场景选择整包归档或纯配置 JSON 导出</p>
            </div>
            <div className="config-fields">
              <div className="inset-panel">
                <div style={{ fontWeight: 600, fontSize: 14, marginBottom: 4 }}>统一备份包（.tar.gz）</div>
                <div className="muted" style={{ fontSize: 12, marginBottom: 10 }}>
                  包含一致性 SQLite 快照、完整配置与 SHA-256 校验清单，适合整机迁移或灾备。
                </div>
                <button type="button" className="primary" onClick={exportUnifiedBackup}>
                  导出统一备份包 (.tar.gz)
                </button>
              </div>
              <div className="inset-panel">
                <div style={{ fontWeight: 600, fontSize: 14, marginBottom: 4 }}>完整配置包（JSON）</div>
                <div className="muted" style={{ fontSize: 12, marginBottom: 10 }}>
                  导出媒体库、监控目录、STRM、刮削密钥及插件完整配置，导入后直接生效。
                </div>
                <button type="button" onClick={exportConfigBundle}>
                  导出配置包 (JSON)
                </button>
              </div>
            </div>
          </section>

          {/* 右侧：导入与恢复 */}
          <section className="config-group">
            <div className="config-group-header">
              <h3 className="config-group-title">导入预检与恢复</h3>
              <p className="config-group-desc">支持上传 .tar.gz / .yijiebak 归档或 .json 配置包，导入前强制校验完整性</p>
            </div>

            <div className="row" style={{ justifyContent: 'space-between' }}>
              <input
                type="file"
                accept=".tar.gz,.tgz,.yijiebak,.json,application/json,application/gzip"
                onChange={loadBundleFile}
                style={{ maxWidth: 320 }}
              />
              <label className="row" style={{ gap: 8, cursor: 'pointer' }}>
                <input
                  type="checkbox"
                  checked={validateDirs}
                  onChange={(e) => setValidateDirs(e.target.checked)}
                  style={{ width: 'auto', minHeight: 'auto' }}
                />
                导入前校验目录路径存在
              </label>
            </div>

            <div>
              <div className="segmented-inline" role="tablist" aria-label="恢复方式切换">
                <button
                  type="button"
                  role="tab"
                  aria-selected={restoreTab === 'unified'}
                  className={restoreTab === 'unified' ? 'active' : ''}
                  onClick={() => setRestoreTab('unified')}
                >
                  统一归档包恢复 (.tar.gz)
                </button>
                <button
                  type="button"
                  role="tab"
                  aria-selected={restoreTab === 'json'}
                  className={restoreTab === 'json' ? 'active' : ''}
                  onClick={() => setRestoreTab('json')}
                >
                  JSON 配置包迁移
                </button>
              </div>

              {restoreTab === 'unified' ? (
                <div className="config-fields">
                  {unifiedBase64 ? (
                    <div className="row">
                      <span className="tag ok">已加载归档 ({Math.ceil(unifiedBase64.length * 0.75 / 1024)} KB)</span>
                      <button type="button" onClick={preflightUnified}>预检统一备份包</button>
                      <button type="button" className="primary" onClick={restoreUnified}>确认恢复统一备份包</button>
                    </div>
                  ) : (
                    <div className="inset-panel muted">
                      请在上方选择 <code>.tar.gz</code> / <code>.yijiebak</code> 备份归档，或点击左侧「导出统一备份包」生成后进行预检。
                    </div>
                  )}

                  {unifiedPreflight && (
                    <div className={`alert ${unifiedPreflight.valid ? 'ok' : 'err'}`} style={{ marginBottom: 0 }}>
                      <strong>统一备份包预检：{unifiedPreflight.valid ? '通过' : '已拦截'}</strong>
                      ｜DB 完整性：{unifiedPreflight.db_integrity_ok ? 'OK' : '异常'}｜Schema v{unifiedPreflight.manifest?.schema_version}
                    </div>
                  )}

                  {unifiedRestoreRep && (
                    <div className="alert ok" style={{ marginBottom: 0 }}>
                      {unifiedRestoreRep.message}（恢复前快照：<code>{unifiedRestoreRep.pre_restore_backup_path}</code>；暂存库：<code>{unifiedRestoreRep.staged_db_path}</code>）
                    </div>
                  )}
                </div>
              ) : (
                <div className="config-fields">
                  <textarea
                    rows={5}
                    value={bundleText}
                    onChange={(e) => setBundleText(e.target.value)}
                    placeholder="选择 .json 文件或粘贴 yijie-config-bundle.json 内容..."
                    style={{ width: '100%', fontFamily: 'monospace', fontSize: 12 }}
                  />
                  <div className="row">
                    <button type="button" disabled={!bundleText.trim()} onClick={preflightBundle}>执行配置包预检</button>
                    <button type="button" className="primary" disabled={!bundleText.trim()} onClick={importBundle}>确认导入配置包</button>
                  </div>
                </div>
              )}

              {preflightRep && (
                <div className={`alert ${preflightRep.valid ? 'ok' : 'err'}`} style={{ marginTop: 10, marginBottom: 0 }}>
                  <strong>预检结论：{preflightRep.valid ? '可导入' : '已拦截'}</strong>
                  ｜媒体库 {preflightRep.libraries_count}｜监控目录 {preflightRep.watch_dirs_count}｜STRM {preflightRep.strm_tasks_count}｜插件 {preflightRep.plugins_count}
                  {(preflightRep.warnings || []).length > 0 && (
                    <div>警告：{(preflightRep.warnings || []).join('；')}</div>
                  )}
                  {(preflightRep.errors || []).length > 0 && (
                    <div>错误：{(preflightRep.errors || []).join('；')}</div>
                  )}
                </div>
              )}

              {(preflightRep?.pending_credentials || []).length > 0 && (
                <div style={{ marginTop: 10 }}>
                  <div style={{ fontWeight: 600, fontSize: 13, marginBottom: 6 }}>待手动补填凭据（导入前可选填写）：</div>
                  <div className="form-grid">
                    {(preflightRep.pending_credentials || []).map((pc: any) => (
                      <label key={pc.key}>
                        {pc.label} (<code>{pc.key}</code>)
                        <input
                          type="password"
                          value={refills[pc.key] || ''}
                          onChange={(e) => setRefills({ ...refills, [pc.key]: e.target.value })}
                          placeholder={pc.hint || '请输入密钥'}
                        />
                      </label>
                    ))}
                  </div>
                </div>
              )}

              {importRep && (
                <div className="alert ok" style={{ marginTop: 10, marginBottom: 0 }}>
                  导入结果：媒体库 {importRep.libraries_applied}｜监控 {importRep.watch_dirs_applied}｜STRM {importRep.strm_tasks_applied}｜补填凭据 {importRep.refilled_count}
                  {(importRep.still_missing_credentials || []).length > 0 && (
                    <span>｜仍待补填：{importRep.still_missing_credentials.join(', ')}</span>
                  )}
                </div>
              )}
            </div>
          </section>
        </div>

        {/* 底部：数据库备份历史与升级回退 */}
        <div>
          <div className="card-header" style={{ marginBottom: 8 }}>
            <div>
              <h3 style={{ margin: 0 }}>数据库备份记录（含升级前自动备份）</h3>
              <div className="muted" style={{ fontSize: 12 }}>
                备份目录：<code>{settings.backups_dir}</code>（升级迁移前自动生成并校验完整性；镜像回退由外部运维执行）
              </div>
            </div>
          </div>
          {backups.length === 0 ? <div className="empty-state" style={{ padding: '20px 16px' }}>暂无数据库备份文件</div> : (
            <div className="table-scroll">
              <table>
                <thead><tr><th>备份文件名</th><th>大小</th><th>校验状态</th><th>修改时间</th><th>操作</th></tr></thead>
                <tbody>
                  {backups.map((b: any) => (
                    <tr key={b.name}>
                      <td data-label="备份文件名"><code>{b.name}</code></td>
                      <td data-label="大小">{(b.size_bytes / 1024).toFixed(1)} KB</td>
                      <td data-label="校验状态"><span className={`tag ${b.integrity_ok ? 'ok' : 'err'}`}>{b.integrity_ok ? 'integrity_check OK' : b.error || '异常'}</span></td>
                      <td data-label="修改时间">{b.modified_at}</td>
                      <td data-label="操作"><button type="button" onClick={() => verifyRestoreBackup(b.name)}>校验并获取回退步骤</button></td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </div>
      </div>

      {/* 4. 运维监控：后台任务与运行日志（宽屏双栏并排） */}
      <div className="settings-ops-grid">
        <div className="card">
          <div className="card-header">
            <h2>后台任务调度与执行状态</h2>
            <button type="button" onClick={load}>刷新任务</button>
          </div>
          {tasksList.length === 0 ? <div className="empty-state">暂无后台任务记录</div> : (
            <div className="table-scroll">
              <table>
                <thead><tr><th>类型</th><th>Key</th><th>状态</th><th>进度/消息</th><th>开始时间</th></tr></thead>
                <tbody>
                  {tasksList.map((t: any) => (
                    <tr key={t.id}>
                      <td data-label="类型">{t.kind}</td>
                      <td data-label="Key"><code>{t.key}</code></td>
                      <td data-label="状态"><span className={`tag ${t.status === 'completed' ? 'ok' : t.status === 'failed' ? 'err' : 'warn'}`}>{t.status}</span></td>
                      <td data-label="进度/消息">{t.error || t.message || '-'}</td>
                      <td data-label="开始时间">{t.started_at}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </div>

        <div className="card">
          <div className="card-header">
            <h2>运行日志</h2>
            <span className="tag">{logs.length} 行</span>
          </div>
          <div className="log-box" style={{ flex: 1 }}>{logs.length ? logs.join('\n') : '暂无日志'}</div>
        </div>
      </div>
    </div>
  )
}
