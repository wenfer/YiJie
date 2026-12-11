import React, { useEffect, useMemo, useRef, useState } from 'react'
import {
  api,
  listDeliveryTraces,
  probeHardwareTarget,
  type DeliveryTrace,
  type HardwareCandidate,
  type HardwareProbeResult
} from '../lib/api'
import { formatShortDateTime } from '../lib/format'
import { deliveryDecisionLabel, deliveryDecisionTagClass, transcodeSessionStatusLabel } from '../lib/labels'
import { useToast } from '../hooks/useToast'
import LoadingButton from '../components/LoadingButton'
import Modal from '../components/Modal'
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

function formatTicksHMS(ticks?: number): string {
  const sec = Math.max(0, Math.floor(Number(ticks || 0) / 10_000_000))
  const h = Math.floor(sec / 3600)
  const m = Math.floor((sec % 3600) / 60)
  const s = sec % 60
  return [h, m, s].map((v) => String(v).padStart(2, '0')).join(':')
}

function formatKbpsOrMbps(bps?: number): string {
  const val = Number(bps || 0)
  if (val <= 0) return '-'
  if (val >= 1_000_000) return `${(val / 1_000_000).toFixed(2)} Mbps`
  return `${Math.round(val / 1000)} kbps`
}

function subtitleMethodLabel(method?: string): string {
  if (!method) return '无 / 外挂'
  if (method.toLowerCase() === 'encode') return '烧录 (Encode)'
  return method
}

function stageAttemptLabel(status?: string): string {
  switch (status) {
    case 'succeeded':
      return '成功'
    case 'running':
      return '运行中'
    case 'timed_out':
      return '超时'
    case 'canceled':
      return '已取消'
    case 'failed':
      return '失败'
    default:
      return status || '-'
  }
}

function stageAttemptTagClass(status?: string): string {
  switch (status) {
    case 'succeeded':
    case 'running':
      return 'tag ok'
    case 'canceled':
      return 'tag warn'
    case 'failed':
    case 'timed_out':
      return 'tag err'
    default:
      return 'tag'
  }
}

function utilBarClass(pct: number): string {
  if (pct >= 92) return 'gpu-bar-fill err'
  if (pct >= 80) return 'gpu-bar-fill warn'
  return 'gpu-bar-fill'
}

function effectiveModeLabel(mode?: string): string {
  if (mode === 'hw_full') return '硬件编解码'
  if (mode === 'hw_upload') return '硬件编码'
  if (mode === 'hw_decode') return '硬件解码'
  return '软件转码'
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

function upstreamStatusClass(status: number): string {
  if (!status) return 'tag'
  if (status >= 200 && status < 400) return 'tag ok'
  if (status >= 400) return 'tag err'
  return 'tag warn'
}

function isHardwareBackend(raw?: string): boolean {
  const b = (raw || '').trim().toLowerCase()
  return b === 'vaapi' || b === 'qsv' || b === 'nvenc' || b === 'rkmpp' || b === 'v4l2' || b === 'omx'
}

export default function PlaybackProbe() {
  const [tab, setTab] = useState<'live' | 'config'>('live')
  const [probe, setProbe] = useState<any>(null)
  const [settings, setSettings] = useState<any>(null)
  const [sessions, setSessions] = useState<any[]>([])
  const [selectedSession, setSelectedSession] = useState<any | null>(null)
  const [traces, setTraces] = useState<DeliveryTrace[]>([])
  const [traceWorkFilter, setTraceWorkFilter] = useState('')
  const [tracesLoading, setTracesLoading] = useState(false)
  const [bench, setBench] = useState<any>(null)
  const [gpu, setGpu] = useState<GPUSnapshot | null>(null)
  const [benchLoading, setBenchLoading] = useState(false)
  const [loading, setLoading] = useState(true)
  const [saving, setSaving] = useState(false)
  const [err, setErr] = useState('')

  // Explicit Hardware Decode card state
  const [hwEnabled, setHwEnabled] = useState(false)
  const [selectedCandidateId, setSelectedCandidateId] = useState('')
  const [hwProfile, setHwProfile] = useState<HardwareProbeResult | null>(null)
  const [hwProbing, setHwProbing] = useState(false)
  const [hwSaving, setHwSaving] = useState(false)
  const autoHydratedRef = useRef(false)

  // Transcode parameters & mode state
  const [enableTranscoding, setEnableTranscoding] = useState(false)
  const [transcodeSaving, setTranscodeSaving] = useState(false)
  const [enableAdaptive, setEnableAdaptive] = useState(true)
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
      const list = await listDeliveryTraces({ work_id: workId || undefined, limit: 5 })
      setTraces(list)
    } catch (e: any) {
      toast.err(e.message)
    } finally {
      setTracesLoading(false)
    }
  }

  const candidates: HardwareCandidate[] = useMemo(() => {
    const raw: HardwareCandidate[] = Array.isArray(probe?.hardware_candidates) ? probe.hardware_candidates : []
    const savedBk = String(settings?.transcode_backend || '').toLowerCase()
    const savedDev = String(settings?.transcode_device || '')
    if (!isHardwareBackend(savedBk)) return raw
    const targetId = `${savedBk}:${savedDev}`
    if (raw.some((c) => c.id === targetId || (c.backend === savedBk && !savedDev))) {
      return raw
    }
    const labelDev = savedDev ? ` (${savedDev})` : ''
    return [
      {
        id: targetId,
        backend: savedBk,
        device_path: savedDev,
        device_name: savedDev || savedBk.toUpperCase(),
        label: `${savedBk.toUpperCase()}${labelDev}`
      },
      ...raw
    ]
  }, [probe?.hardware_candidates, settings?.transcode_backend, settings?.transcode_device])

  const selectedCandidate = useMemo(() => {
    if (!selectedCandidateId) return null
    return candidates.find((c) => c.id === selectedCandidateId) || null
  }, [candidates, selectedCandidateId])

  const probeCandidate = async (cand: HardwareCandidate) => {
    setHwProbing(true)
    try {
      const res = await probeHardwareTarget(cand.backend, cand.device_path)
      setHwProfile(res)
    } catch (e: any) {
      toast.err(e?.message || '硬件能力探测失败')
    } finally {
      setHwProbing(false)
    }
  }

  const loadAll = async () => {
    setLoading(true)
    try {
      const [p, s, sess, g, tr] = await Promise.all([
        api('/api/v1/system/probe'),
        api('/api/v1/system/settings'),
        api('/api/v1/transcode/sessions'),
        api<GPUSnapshot>('/api/v1/system/gpu').catch(() => null),
        listDeliveryTraces({ work_id: traceWorkFilter.trim() || undefined, limit: 5 }).catch(() => [] as DeliveryTrace[]),
      ])
      setProbe(p)
      setSettings(s)
      const nextSess = Array.isArray(sess) ? sess : []
      setSessions(nextSess)
      setSelectedSession((prev: any) => (prev ? nextSess.find((x: any) => x.id === prev.id) || prev : null))
      setTraces(tr)
      if (g) setGpu(g)
      if (s) {
        setEnableTranscoding(Boolean(s.enable_transcoding))
        setEnableAdaptive(s.enable_adaptive_transcoding !== false)
        setFormat(s.transcode_format || 'ts')
        setPreset(s.transcode_preset || 'veryfast')
        setMaxConc(String(s.transcode_max_concurrent || 2))
        setThrottleSecs(String(s.transcode_throttle_secs || 30))
        setMinFreeMB(String(s.transcode_min_free_mb || 1024))

        const activeBk = String(s.transcode_backend || '').toLowerCase()
        const enabled = isHardwareBackend(activeBk)
        setHwEnabled(enabled)
        const cands: HardwareCandidate[] = Array.isArray(p?.hardware_candidates) ? p.hardware_candidates : []
        if (enabled) {
          const dev = String(s.transcode_device || '')
          const matched =
            cands.find((c) => c.backend === activeBk && (dev === '' || c.device_path === dev)) ||
            { id: `${activeBk}:${dev}`, backend: activeBk, device_path: dev, device_name: dev, label: activeBk.toUpperCase() }
          setSelectedCandidateId(matched.id)
          if (s.transcode_hw_profile && typeof s.transcode_hw_profile === 'object') {
            setHwProfile(s.transcode_hw_profile)
          } else if (!autoHydratedRef.current) {
            autoHydratedRef.current = true
            void probeCandidate(matched)
          }
        } else {
          setSelectedCandidateId('')
          setHwProfile(null)
        }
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
      const nextSess = Array.isArray(sess) ? sess : []
      setSessions(nextSess)
      setSelectedSession((prev: any) => (prev ? nextSess.find((x: any) => x.id === prev.id) || prev : null))
    } catch (e: any) { toast.err(e.message) }
  }

  useEffect(() => { loadAll() }, [])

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
    const benchBackend = hwEnabled && selectedCandidate ? selectedCandidate.backend : 'software'
    const benchDevice = hwEnabled && selectedCandidate ? selectedCandidate.device_path : ''
    try {
      const r = await api('/api/v1/system/transcode/benchmark', {
        method: 'POST',
        body: JSON.stringify({ backend: benchBackend, device_path: benchDevice, preset }),
      })
      setBench(r)
      toast.ok(`硬件转码测试完成（${r.backend} / ${effectiveModeLabel(r.effective_mode)}）`)
    } catch (e: any) {
      toast.err(e.message)
    } finally {
      setBenchLoading(false)
    }
  }

  const handleToggleHWDecode = async (next: boolean) => {
    setHwEnabled(next)
    if (!next) {
      setSelectedCandidateId('')
      setHwProfile(null)
      if (isHardwareBackend(settings?.transcode_backend)) {
        setHwSaving(true)
        try {
          await api('/api/v1/system/settings', {
            method: 'PUT',
            body: JSON.stringify({
              transcode_backend: 'software',
              transcode_device: '',
              transcode_hw_profile: null
            })
          })
          setSettings((prev: any) => prev ? { ...prev, transcode_backend: 'software', transcode_device: '', transcode_hw_profile: null } : prev)
          toast.ok('已关闭硬件解码')
        } catch (e: any) {
          toast.err(e?.message || '关闭硬件解码失败')
        } finally {
          setHwSaving(false)
        }
      }
      return
    }
    if (!selectedCandidateId && candidates.length > 0) {
      const first = candidates[0]
      setSelectedCandidateId(first.id)
      void probeCandidate(first)
    }
  }

  const handleSelectCandidate = (nextId: string) => {
    setSelectedCandidateId(nextId)
    const cand = candidates.find((c) => c.id === nextId)
    if (cand) {
      void probeCandidate(cand)
    }
  }

  const handleSaveHWDecode = async () => {
    if (!selectedCandidate) {
      toast.err('请先选择解码设备')
      return
    }
    setHwSaving(true)
    try {
      const needExp = selectedCandidate.backend !== 'vaapi'
      await api('/api/v1/system/settings', {
        method: 'PUT',
        body: JSON.stringify({
          enable_experimental_hw_backends: needExp,
          transcode_backend: selectedCandidate.backend,
          transcode_device: selectedCandidate.device_path,
          transcode_hw_profile: hwProfile
        })
      })
      setSettings((prev: any) =>
        prev
          ? {
              ...prev,
              enable_experimental_hw_backends: needExp,
              transcode_backend: selectedCandidate.backend,
              transcode_device: selectedCandidate.device_path,
              transcode_hw_profile: hwProfile
            }
          : prev
      )
      toast.ok('硬件解码配置已保存')
    } catch (e: any) {
      toast.err(e?.message || '保存失败')
    } finally {
      setHwSaving(false)
    }
  }

  const handleToggleTranscoding = async (next: boolean) => {
    const prevVal = enableTranscoding
    setEnableTranscoding(next)
    setTranscodeSaving(true)
    try {
      const payload: Record<string, any> = { enable_transcoding: next }
      const curBackend = String(settings?.transcode_backend || '').trim().toLowerCase()
      if (next && (curBackend === '' || curBackend === 'auto')) {
        payload.transcode_backend = 'software'
      }
      await api('/api/v1/system/settings', {
        method: 'PUT',
        body: JSON.stringify(payload)
      })
      setSettings((prev: any) => (prev ? { ...prev, ...payload } : prev))
      toast.ok(next ? '已开启按需转码' : '已切换为直接串流')
    } catch (e: any) {
      setEnableTranscoding(prevVal)
      toast.err(e?.message || '切换失败')
    } finally {
      setTranscodeSaving(false)
    }
  }

  const saveTranscodeCfg = async (e: React.FormEvent) => {
    e.preventDefault()
    setSaving(true)
    try {
      await api('/api/v1/system/settings', {
        method: 'PUT',
        body: JSON.stringify({
          enable_adaptive_transcoding: enableAdaptive,
          transcode_format: format,
          transcode_preset: preset,
          transcode_max_concurrent: parseNonNegInt(maxConc, 2),
          transcode_throttle_secs: parseNonNegInt(throttleSecs, 30),
          transcode_min_free_mb: parseNonNegInt(minFreeMB, 1024),
        }),
      })
      toast.ok('转码参数配置已保存')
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

  const savedHWActive = isHardwareBackend(settings?.transcode_backend)
  const savedHWLabel = !enableTranscoding
    ? '不转码'
    : savedHWActive
      ? `${String(settings.transcode_backend).toUpperCase()}${settings.transcode_device ? ` (${settings.transcode_device})` : ''}`
      : '软件解码'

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
          <button type="button" className="primary" onClick={runBenchmark} disabled={benchLoading}>
            {benchLoading ? '测试中…' : '转码测试'}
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
            模式{' '}
            {!enableTranscoding ? (
              <span className="tag">直接串流</span>
            ) : probe.ffmpeg_found ? (
              <span className="tag ok">按需转码</span>
            ) : (
              <span className="tag warn">缺少 ffmpeg</span>
            )}
          </span>
          <span className="summary-strip-item">
            解码 <strong className={enableTranscoding && savedHWActive ? undefined : 'muted'}>{savedHWLabel}</strong>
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
          {loading || !probe ? (
            <SkeletonCard />
          ) : (
            <div className="card">
              <div
                className="card-header"
                style={{ marginBottom: enableTranscoding && hwEnabled ? undefined : 0 }}
              >
                <h2>转码与硬件加速</h2>
                <div className="row" style={{ gap: 18 }}>
                  <label className="row" style={{ gap: 8, cursor: 'pointer', margin: 0 }}>
                    <span style={{ fontSize: 'var(--text-sm)', fontWeight: 500 }}>按需转码</span>
                    <input
                      type="checkbox"
                      className="switch-input"
                      checked={enableTranscoding}
                      disabled={transcodeSaving}
                      onChange={(e) => handleToggleTranscoding(e.target.checked)}
                    />
                  </label>
                  {enableTranscoding && (
                    <label className="row" style={{ gap: 8, cursor: 'pointer', margin: 0 }}>
                      <span style={{ fontSize: 'var(--text-sm)', fontWeight: 500 }}>硬件加速</span>
                      <input
                        type="checkbox"
                        className="switch-input"
                        checked={hwEnabled}
                        disabled={hwSaving}
                        onChange={(e) => handleToggleHWDecode(e.target.checked)}
                      />
                    </label>
                  )}
                </div>
              </div>

              {enableTranscoding && hwEnabled && (
                <div className="config-fields" style={{ gap: 14 }}>
                  {candidates.length === 0 ? (
                    <div className="empty-state">
                      <div>未找到支持的硬件</div>
                    </div>
                  ) : (
                    <div style={{ display: 'flex', alignItems: 'center', flexWrap: 'wrap', gap: 10 }}>
                      <label
                        className="row"
                        style={{
                          gap: 10,
                          margin: 0,
                          alignItems: 'center',
                          flexWrap: 'wrap',
                          flex: '1 1 260px',
                          minWidth: 0,
                          fontSize: 'var(--text-base)',
                          fontWeight: 600,
                          color: 'var(--text)'
                        }}
                      >
                        <span style={{ whiteSpace: 'nowrap' }}>解码设备</span>
                        <select
                          aria-label="解码设备"
                          value={selectedCandidateId}
                          disabled={hwProbing}
                          onChange={(e) => handleSelectCandidate(e.target.value)}
                          style={{
                            flex: '1 1 220px',
                            minWidth: 0,
                            width: '100%',
                            maxWidth: 380,
                            minHeight: 36,
                            fontSize: 'var(--text-base)'
                          }}
                        >
                          {candidates.map((c) => (
                            <option key={c.id} value={c.id}>
                              {c.label}
                            </option>
                          ))}
                        </select>
                      </label>
                      <div className="row" style={{ gap: 8 }}>
                        <LoadingButton
                          type="button"
                          loading={hwProbing}
                          loadingText="检测中…"
                          disabled={!selectedCandidate}
                          onClick={() => selectedCandidate && probeCandidate(selectedCandidate)}
                        >
                          重新检测
                        </LoadingButton>
                        <LoadingButton
                          type="button"
                          className="primary"
                          loading={hwSaving}
                          loadingText="保存中…"
                          disabled={!selectedCandidate || hwProbing}
                          onClick={handleSaveHWDecode}
                        >
                          保存
                        </LoadingButton>
                      </div>
                    </div>
                  )}

                  {hwProbing && !hwProfile && (
                    <div className="muted" style={{ fontSize: 'var(--text-sm)' }}>正在检测编解码能力…</div>
                  )}

                  {hwProfile && (
                    <>
                      {Array.isArray(hwProfile.codec_capabilities) && hwProfile.codec_capabilities.length > 0 && (
                        <div className="table-scroll">
                          <table>
                            <thead>
                              <tr>
                                <th className="col-nowrap">格式</th>
                                <th className="col-nowrap">解码</th>
                                <th className="col-nowrap">编码</th>
                              </tr>
                            </thead>
                            <tbody>
                              {hwProfile.codec_capabilities.map((row) => (
                                <tr key={row.codec}>
                                  <td data-label="格式" className="col-nowrap">
                                    <strong>{row.codec}</strong>
                                  </td>
                                  <td data-label="解码" className="col-nowrap">
                                    <span className={`tag ${row.decode ? 'ok' : ''}`}>
                                      {row.decode ? '支持' : '不支持'}
                                    </span>
                                  </td>
                                  <td data-label="编码" className="col-nowrap">
                                    <span className={`tag ${row.encode ? 'ok' : ''}`}>
                                      {row.encode ? '支持' : '不支持'}
                                    </span>
                                  </td>
                                </tr>
                              ))}
                            </tbody>
                          </table>
                        </div>
                      )}

                      {!hwProfile.usable_v02 && hwProfile.reason && (
                        <div className="inset-panel">
                          <div>{hwProfile.reason}</div>
                          {hwProfile.test_output_excerpt && (
                            <details style={{ marginTop: 6 }}>
                              <summary className="muted" style={{ cursor: 'pointer', fontSize: 'var(--text-xs)' }}>查看诊断日志</summary>
                              <pre className="log-box" style={{ marginTop: 6, maxHeight: 140, padding: '8px 10px' }}>{hwProfile.test_output_excerpt}</pre>
                            </details>
                          )}
                        </div>
                      )}
                    </>
                  )}
                </div>
              )}
            </div>
          )}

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
                    <span className={`tag ${bench.effective_mode === 'hw_full' || bench.effective_mode === 'hw_upload' || bench.effective_mode === 'hw_decode' ? 'ok' : 'warn'}`}>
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
              <div>
                <h2>转码会话</h2>
                <div className="muted" style={{ fontSize: 'var(--text-xs)' }}>仅保留最近 5 条</div>
              </div>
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
                      <th className="col-nowrap">转码方式</th>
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
                          <td data-label="转码方式" className="col-nowrap">{s.requested_backend} → <strong>{s.actual_backend}</strong></td>
                          <td data-label="状态" className="col-nowrap"><span className={`tag ${s.status === 'running' ? (s.throttled ? 'warn' : 'ok') : s.status === 'failed' ? 'err' : 'warn'}`}>{s.throttled ? '节流中' : transcodeSessionStatusLabel(s.status)}</span></td>
                          <td data-label="操作" className="col-actions">
                            <div className="table-actions">
                              <button type="button" onClick={() => setSelectedSession(s)}>详情</button>
                              {s.status === 'running' && (
                                <button type="button" className="danger" onClick={() => stopSession(s.id)}>停止</button>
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

          <div className="card">
            <div className="card-header">
              <div>
                <h2>播放链路</h2>
                <div className="muted" style={{ fontSize: 'var(--text-xs)' }}>仅显示最近 5 条</div>
              </div>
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
                  {tracesLoading ? '查询中…' : '刷新'}
                </button>
              </form>
            </div>
            {traces.length === 0 ? (
              <div className="empty-state">暂无记录</div>
            ) : (
              <div className="table-scroll" tabIndex={0} role="region" aria-label="播放链路记录">
                <table>
                  <thead>
                    <tr>
                      <th className="col-nowrap">时间</th>
                      <th className="col-text">客户端 / 设备</th>
                      <th className="col-nowrap">方式 / 编码</th>
                      <th className="col-nowrap">状态 / 耗时</th>
                      <th className="col-text">回退原因</th>
                      <th className="col-nowrap">影片</th>
                    </tr>
                  </thead>
                  <tbody>
                    {traces.map((tr) => (
                      <tr key={tr.id}>
                        <td data-label="时间" className="col-nowrap">{formatShortDateTime(tr.created_at)}</td>
                        <td data-label="客户端 / 设备" className="col-text">
                          <div>{tr.client_name || '-'}</div>
                          {tr.device && (
                            <div className="muted" style={{ fontSize: 'var(--text-xs)' }}>
                              {tr.device}
                            </div>
                          )}
                        </td>
                        <td data-label="方式 / 编码" className="col-nowrap">
                          <div className="tag-group">
                            <span className={deliveryDecisionTagClass(tr.decision)}>
                              {deliveryDecisionLabel(tr.decision)}
                            </span>
                            {tr.codec && <code>{tr.codec}</code>}
                          </div>
                        </td>
                        <td data-label="状态 / 耗时" className="col-nowrap">
                          <div className="tag-group">
                            {tr.upstream_status > 0 && (
                              <span className={upstreamStatusClass(tr.upstream_status)}>
                                {tr.upstream_status}
                              </span>
                            )}
                            <span className="muted">{tr.latency_ms} ms</span>
                          </div>
                        </td>
                        <td
                          data-label="回退原因"
                          className="col-text"
                          style={{ maxWidth: 220, overflowWrap: 'anywhere' }}
                        >
                          {tr.fallback_reason || '-'}
                        </td>
                        <td data-label="影片" className="col-nowrap">
                          <div style={{ fontSize: 'var(--text-xs)' }}>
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
                    编码速度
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
                      <div className="toggle-card-title">自动清晰度切换</div>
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
                    同时转码上限
                    <input type="number" min={1} max={16} value={maxConc} onChange={(e) => setMaxConc(e.target.value)} />
                  </label>
                  <label>
                    转码缓冲（秒）
                    <input type="number" min={5} value={throttleSecs} onChange={(e) => setThrottleSecs(e.target.value)} />
                  </label>
                  <label>
                    磁盘剩余保护（MB）
                    <input type="number" min={100} value={minFreeMB} onChange={(e) => setMinFreeMB(e.target.value)} />
                  </label>
                </div>
              </section>
            </div>

            <div className="form-footer" style={{ justifyContent: 'flex-end' }}>
              <LoadingButton type="submit" className="primary" loading={saving} loadingText="保存中…">
                保存转码配置
              </LoadingButton>
            </div>
          </form>
        </div>
        )
      )}

      <Modal
        open={Boolean(selectedSession)}
        title="转码会话详情"
        subtitle={selectedSession ? `会话 ID: ${String(selectedSession.id || '').slice(0, 12)} · ${formatShortDateTime(selectedSession.started_at)}` : undefined}
        width="min(760px, 100%)"
        onClose={() => setSelectedSession(null)}
        footer={
          <button type="button" onClick={() => setSelectedSession(null)}>关闭</button>
        }
      >
        {selectedSession && (
          <div className="config-fields" style={{ gap: 14 }}>
            <div className="inset-panel" style={{ display: 'flex', flexDirection: 'column', gap: 8 }}>
              <div className="row" style={{ flexWrap: 'wrap', gap: 10 }}>
                <span className={`tag ${selectedSession.status === 'running' ? (selectedSession.throttled ? 'warn' : 'ok') : selectedSession.status === 'failed' ? 'err' : 'warn'}`}>
                  {selectedSession.throttled ? '节流中' : transcodeSessionStatusLabel(selectedSession.status)}
                </span>
                <span className="muted" style={{ fontSize: 'var(--text-xs)' }}>
                  退出码：<code>{typeof selectedSession.exit_code === 'number' ? selectedSession.exit_code : '-'}</code>
                </span>
                <span className="muted" style={{ fontSize: 'var(--text-xs)' }}>
                  后端：{selectedSession.requested_backend || '-'} → <strong>{selectedSession.actual_backend || '-'}</strong>
                </span>
                {selectedSession.device_path && (
                  <span className="muted" style={{ fontSize: 'var(--text-xs)' }}>
                    设备：<code>{selectedSession.device_path}</code>
                  </span>
                )}
              </div>
              {(selectedSession.exit_error || selectedSession.fallback_reason) && (
                <div style={{ fontSize: 'var(--text-xs)', color: selectedSession.status === 'failed' ? 'var(--danger-text)' : 'var(--warn-text)', overflowWrap: 'anywhere' }}>
                  {selectedSession.exit_error || selectedSession.fallback_reason}
                </div>
              )}
            </div>

            <div>
              <div style={{ fontSize: 'var(--text-sm)', fontWeight: 600, marginBottom: 8 }}>转码参数</div>
              <div className="settings-fields-2col" style={{ gap: 8, fontSize: 'var(--text-xs)' }}>
                <div className="inset-panel">输出格式：<strong>{selectedSession.format || '-'}</strong></div>
                <div className="inset-panel">
                  分辨率：<strong>{selectedSession.target_width && selectedSession.target_height ? `${selectedSession.target_width}×${selectedSession.target_height}` : '原画'}</strong>
                </div>
                <div className="inset-panel">
                  视频编码：<strong>{selectedSession.source_video_codec ? `${selectedSession.source_video_codec} → ${selectedSession.target_video_codec || 'h264'}` : (selectedSession.target_video_codec || '-')}</strong>
                </div>
                <div className="inset-panel">
                  视频码率：<strong>{formatKbpsOrMbps(selectedSession.video_bitrate || selectedSession.bitrate)}</strong>
                </div>
                <div className="inset-panel">
                  音频码率：<strong>{formatKbpsOrMbps(selectedSession.audio_bitrate)}</strong>
                </div>
                <div className="inset-panel">
                  字幕处理：<strong>{subtitleMethodLabel(selectedSession.subtitle_method)}</strong>
                </div>
                <div className="inset-panel">
                  起始位置：<strong><code>{formatTicksHMS(selectedSession.start_ticks)}</code></strong>
                </div>
                <div className="inset-panel">
                  节流缓冲：<strong>{selectedSession.throttle_secs ? `${selectedSession.throttle_secs} 秒` : '关闭'}</strong>
                </div>
              </div>
            </div>

            {Array.isArray(selectedSession.stage_history) && selectedSession.stage_history.length > 0 && (
              <div>
                <div style={{ fontSize: 'var(--text-sm)', fontWeight: 600, marginBottom: 8 }}>阶段执行记录</div>
                <div style={{ display: 'flex', flexDirection: 'column', gap: 6 }}>
                  {selectedSession.stage_history.map((st: any, idx: number) => (
                    <div key={`${st.stage}-${idx}`} className="inset-panel" style={{ display: 'flex', flexDirection: 'column', gap: 4, fontSize: 'var(--text-xs)' }}>
                      <div className="row" style={{ flexWrap: 'wrap', gap: 8 }}>
                        <strong>{idx + 1}. {st.stage}</strong>
                        <span className={stageAttemptTagClass(st.status)}>{stageAttemptLabel(st.status)}</span>
                        {st.device_path && <code>{st.device_path}</code>}
                        <span className="muted">{st.duration_ms ?? 0} ms</span>
                        {typeof st.exit_code === 'number' && <span className="muted">退出码 {st.exit_code}</span>}
                      </div>
                      {st.error && (
                        <div style={{ color: 'var(--danger-text)', overflowWrap: 'anywhere' }}>{st.error}</div>
                      )}
                    </div>
                  ))}
                </div>
              </div>
            )}

            <div>
              <div className="row" style={{ justifyContent: 'space-between', marginBottom: 6 }}>
                <span style={{ fontSize: 'var(--text-sm)', fontWeight: 600 }}>FFmpeg 命令</span>
                {selectedSession.ffmpeg_command && (
                  <button
                    type="button"
                    onClick={() => {
                      navigator.clipboard?.writeText(selectedSession.ffmpeg_command).then(
                        () => toast.ok('已复制 FFmpeg 命令'),
                        () => toast.err('复制失败')
                      )
                    }}
                  >
                    复制命令
                  </button>
                )}
              </div>
              <pre className="log-box" style={{ minHeight: 64, maxHeight: 160, whiteSpace: 'pre-wrap', wordBreak: 'break-all' }}>
                {selectedSession.ffmpeg_command || '暂无记录'}
              </pre>
            </div>

            <div>
              <div style={{ fontSize: 'var(--text-sm)', fontWeight: 600, marginBottom: 6 }}>命令输出（stderr）</div>
              <pre className="log-box" style={{ minHeight: 80, maxHeight: 220, whiteSpace: 'pre-wrap', wordBreak: 'break-all' }}>
                {selectedSession.stderr_tail || '暂无输出'}
              </pre>
            </div>
          </div>
        )}
      </Modal>
    </div>
  )
}
