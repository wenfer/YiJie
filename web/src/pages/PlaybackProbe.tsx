import React, { useEffect, useState } from 'react'
import { api } from '../lib/api'

export function PlaybackProbe() {
  const [probe, setProbe] = useState<any>(null)
  const [settings, setSettings] = useState<any>(null)
  const [sessions, setSessions] = useState<any[]>([])
  const [bench, setBench] = useState<any>(null)
  const [benchLoading, setBenchLoading] = useState(false)
  const [loading, setLoading] = useState(true)
  const [msg, setMsg] = useState('')
  const [err, setErr] = useState('')

  const [enableTranscoding, setEnableTranscoding] = useState(true)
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
      setSessions(sess || [])
      if (s) {
        setEnableTranscoding(Boolean(s.enable_transcoding))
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

  const saveTranscodeCfg = async (e: React.FormEvent) => {
    e.preventDefault()
    setErr(''); setMsg('')
    try {
      await api('/api/v1/system/settings', {
        method: 'PUT',
        body: JSON.stringify({
          enable_transcoding: enableTranscoding,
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
    }
  }

  const stopSession = async (id: string) => {
    await api(`/api/v1/transcode/sessions/${id}/stop`, { method: 'POST' })
    setMsg(`已停止转码会话 ${id}`)
    loadAll(false)
  }

  return (
    <div>
      <div className="row" style={{ justifyContent: 'space-between', marginBottom: 12 }}>
        <h2 style={{ margin: 0 }}>播放与转码</h2>
        <div className="row">
          <button className="primary" onClick={runBenchmark} disabled={benchLoading}>
            {benchLoading ? '正在执行 1080p HEVC 10-bit 实测...' : '一键硬解测试'}
          </button>
          <button onClick={() => loadAll(true)} disabled={loading}>重新探测</button>
        </div>
      </div>

      {err && <div className="alert err">{err}</div>}
      {msg && <div className="alert ok">{msg}</div>}

      <div className="alert warn">
        <strong>V0.2 转码策略说明：</strong>继续遵循“直放优先”，客户端未限码率且支持直放时绝不拉起 ffmpeg；仅在客户端明确禁用直放、限制码率低于源码率或请求烧录字幕时按需生成 HLS（TS / fMP4），任一硬件阶段失败将自动分阶段回退软解并记录告警。
      </div>

      {bench && (
        <div className="card">
          <h3 style={{ marginTop: 0 }}>1080p HEVC 10-bit 基准测试报告（FR-48）</h3>
          <div className="row" style={{ marginBottom: 8 }}>
            <span className="tag">目标后端：{bench.backend}</span>
            <span className={`tag ${bench.effective_mode === 'hw_full' || bench.effective_mode === 'hw_upload' ? 'ok' : 'warn'}`}>
              实际路径：{bench.effective_mode}
            </span>
            <span className="tag">软解 CPU：{bench.sw_cpu_ms} ms</span>
            <span className="tag">硬解路径 CPU：{bench.hw_cpu_ms} ms</span>
            <span className={`tag ${bench.cpu_reduction_pct >= 50 ? 'ok' : 'warn'}`}>
              CPU 降幅：{bench.cpu_reduction_pct.toFixed(1)}%
            </span>
          </div>
          <div>{bench.detail}</div>
          {bench.error && <div style={{ color: '#b45309', marginTop: 4 }}>驱动输出：{bench.error}</div>}
        </div>
      )}

      {loading || !probe ? <div className="card">正在读取探测结果...</div> : (
        <div className="card">
          <div className="row" style={{ marginBottom: 12 }}>
            <span className="tag">平台: {probe.os}/{probe.arch}</span>
            <span className="tag">模式: {probe.transcode_mode}</span>
            <span className={`tag ${probe.ffprobe_found ? 'ok' : 'warn'}`}>ffprobe: {probe.ffprobe_found ? probe.ffprobe_version : probe.ffprobe_error}</span>
            <span className={`tag ${probe.ffmpeg_found ? 'ok' : 'warn'}`}>ffmpeg: {probe.ffmpeg_found ? probe.ffmpeg_version : probe.ffmpeg_error}</span>
            {probe.av1_encoders?.length > 0 && <span className="tag">AV1 编码器: {probe.av1_encoders.join(', ')}</span>}
            {probe.hdr_tonemap_filters?.length > 0 && <span className="tag">HDR/DV 色调映射: {probe.hdr_tonemap_filters.join(', ')}</span>}
          </div>
          <table>
            <thead><tr><th>加速后端</th><th>分级 (FR-57)</th><th>版本要求</th><th>设备节点</th><th>检测状态</th><th>V0.2/V0.4 实测</th><th>说明</th></tr></thead>
            <tbody>
              {(probe.hardware_results || []).map((h: any) => (
                <tr key={h.backend}>
                  <td data-label="加速后端"><strong>{h.backend}</strong>{h.deprecated && <span className="tag warn" style={{ marginLeft: 6 }}>官方已弃用</span>}</td>
                  <td data-label="分级 (FR-57)">
                    <span className={`tag ${h.tier === 'verified' ? 'ok' : 'warn'}`}>
                      {h.tier_label || (h.tier === 'verified' ? '已验证' : '实验')}
                      {h.tier !== 'verified' ? '（默认关闭）' : ''}
                    </span>
                  </td>
                  <td data-label="版本要求">{h.requirement}</td>
                  <td data-label="设备节点"><code>{h.device_path || '-'}</code></td>
                  <td data-label="检测状态"><span className={`tag ${h.detected ? 'ok' : 'warn'}`}>{h.detected ? '检测到设备' : '未可用'}</span></td>
                  <td data-label="V0.2/V0.4 实测">
                    <span className={`tag ${h.usable_v02 ? 'ok' : 'warn'}`}>
                      {h.usable_v02 ? (h.hevc10bit_hw_decode ? '全硬解可用' : '硬编可用（软解回退）') : '不可用/软解回退'}
                    </span>
                    {h.av1_hw_encode && <span className="tag ok" style={{ marginLeft: 4 }}>AV1</span>}
                    {h.hdr_tonemap_supported && <span className="tag" style={{ marginLeft: 4 }}>ToneMap</span>}
                  </td>
                  <td data-label="说明">{h.capability_note ? `${h.capability_note}；` : ''}{h.reason}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}

      {settings && (
        <div className="card">
          <h3 style={{ marginTop: 0 }}>按需转码参数与并发限额</h3>
          <form onSubmit={saveTranscodeCfg} className="form-grid">
            <label>启用按需 HLS 转码
              <select value={enableTranscoding ? 'true' : 'false'} onChange={(e) => setEnableTranscoding(e.target.value === 'true')}>
                <option value="true">开启（V0.2 按需）</option>
                <option value="false">关闭（仅直放）</option>
              </select>
            </label>
            <label>优先加速后端
              <select value={backend} onChange={(e) => setBackend(e.target.value)}>
                <option value="auto">auto（优先已验证 VAAPI 并自动回退）</option>
                <option value="vaapi">vaapi（已验证）</option>
                <option value="qsv" disabled={!enableExperimentalHW}>qsv（实验 - 默认关闭）</option>
                <option value="nvenc" disabled={!enableExperimentalHW}>nvenc（实验 - 默认关闭）</option>
                <option value="rkmpp" disabled={!enableExperimentalHW}>rkmpp（实验 - 默认关闭）</option>
                <option value="v4l2" disabled={!enableExperimentalHW}>v4l2（实验 - 部分加速、官方已弃用）</option>
                <option value="software">software（纯 libx264）</option>
              </select>
            </label>
            <label>实验级硬解后端（FR-57）
              <span className="row" style={{ gap: 6, paddingTop: 6 }}>
                <input type="checkbox" checked={enableExperimentalHW} onChange={(e) => setEnableExperimentalHW(e.target.checked)} style={{ width: 'auto' }} />
                手动开启实验级后端（QSV / NVENC / RKMPP / V4L2）
              </span>
            </label>
            <label>设备节点路径<input value={devicePath} onChange={(e) => setDevicePath(e.target.value)} placeholder="留空自动识别 /dev/dri/renderD128" /></label>
            <label>HLS 封装格式
              <select value={format} onChange={(e) => setFormat(e.target.value)}>
                <option value="ts">MPEG-TS (.ts)</option>
                <option value="fmp4">fMP4 (init.mp4 + .m4s)</option>
              </select>
            </label>
            <label>编码预设（Preset）
              <select value={preset} onChange={(e) => setPreset(e.target.value)}>
                <option value="ultrafast">ultrafast</option>
                <option value="superfast">superfast</option>
                <option value="veryfast">veryfast</option>
                <option value="fast">fast</option>
                <option value="medium">medium</option>
              </select>
            </label>
            <label>最大并发转码路数<input type="number" min={1} max={16} value={maxConc} onChange={(e) => setMaxConc(e.target.value)} /></label>
            <label>节流缓冲（秒）<input type="number" min={5} value={throttleSecs} onChange={(e) => setThrottleSecs(e.target.value)} /></label>
            <label>低磁盘暂停阈值（MB）<input type="number" min={100} value={minFreeMB} onChange={(e) => setMinFreeMB(e.target.value)} /></label>
            <div style={{ display: 'flex', alignItems: 'flex-end' }}>
              <button type="submit" className="primary">保存转码配置</button>
            </div>
          </form>
        </div>
      )}

      <div className="card">
        <div className="row" style={{ justifyContent: 'space-between', marginBottom: 8 }}>
          <h3 style={{ margin: 0 }}>转码会话与硬件回退记录</h3>
          <button onClick={() => loadAll(false)}>刷新会话</button>
        </div>
        {sessions.length === 0 ? <div className="empty-state">当前无活跃或历史转码会话</div> : (
          <table>
            <thead><tr><th>会话 ID</th><th>格式</th><th>请求/实际后端</th><th>回退原因</th><th>节流缓冲</th><th>状态</th><th>操作</th></tr></thead>
            <tbody>
              {sessions.map((s: any) => (
                <tr key={s.id}>
                  <td data-label="会话 ID"><code>{s.id.slice(0, 12)}</code></td>
                  <td data-label="格式">{s.format}</td>
                  <td data-label="请求/实际后端">{s.requested_backend} → <strong>{s.actual_backend}</strong></td>
                  <td data-label="回退原因">{s.fallback_reason || '-'}</td>
                  <td data-label="节流缓冲">{s.throttle_secs ? `${s.buffered_ahead_sec || 0}s / ${s.throttle_secs}s (${s.throttle_count || 0}次)` : '-'}</td>
                  <td data-label="状态"><span className={`tag ${s.status === 'running' ? (s.throttled ? 'warn' : 'ok') : s.status === 'failed' ? 'err' : 'warn'}`}>{s.throttled ? '节流暂停中' : s.status}</span></td>
                  <td data-label="操作">{s.status === 'running' ? <button className="danger" onClick={() => stopSession(s.id)}>停止</button> : '-'}</td>
                </tr>
              ))}
            </tbody>
          </table>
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
      await api('/api/v1/users', { method: 'POST', body: JSON.stringify({ username, password, role }) })
      setUsername(''); setPassword('')
      setMsg('用户创建成功')
      load()
    } catch (e: any) { setErr(e.message) }
  }

  return (
    <div>
      <h2 style={{ marginTop: 0 }}>用户与设备</h2>
      {err && <div className="alert err">{err}</div>}
      {msg && <div className="alert ok">{msg}</div>}

      <div className="card">
        <h3 style={{ marginTop: 0 }}>新增用户</h3>
        <form onSubmit={createUser} className="row">
          <input placeholder="用户名" value={username} onChange={(e) => setUsername(e.target.value)} style={{ maxWidth: 180 }} required />
          <input placeholder="密码" type="password" value={password} onChange={(e) => setPassword(e.target.value)} style={{ maxWidth: 180 }} required />
          <select value={role} onChange={(e) => setRole(e.target.value)} style={{ maxWidth: 140 }}>
            <option value="user">普通用户</option>
            <option value="admin">管理员</option>
          </select>
          <button type="submit" className="primary">创建用户</button>
        </form>
      </div>

      <div className="card">
        <h3 style={{ marginTop: 0 }}>用户列表</h3>
        <table>
          <thead><tr><th>用户名</th><th>角色</th><th>状态</th><th>操作</th></tr></thead>
          <tbody>
            {users.map(u => (
              <tr key={u.id}>
                <td data-label="用户名">{u.username}</td>
                <td data-label="角色">{u.role}</td>
                <td data-label="状态"><span className={`tag ${u.disabled ? 'err' : 'ok'}`}>{u.disabled ? '已禁用' : '正常'}</span></td>
                <td data-label="操作" className="row">
                  <button onClick={async () => { await api(`/api/v1/users/${u.id}/disable`, { method: 'POST', body: JSON.stringify({ disabled: !u.disabled }) }); load() }}>
                    {u.disabled ? '启用' : '禁用'}
                  </button>
                  <button className="danger" onClick={async () => { await api(`/api/v1/users/${u.id}`, { method: 'DELETE' }); load() }}>删除</button>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>

      <div className="card">
        <h3 style={{ marginTop: 0 }}>已连接客户端与会话</h3>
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
  const [tmdbKey, setTmdbKey] = useState('')
  const [serverName, setServerName] = useState('yijie')
  const [logLevel, setLogLevel] = useState('info')
  const [enableThumbs, setEnableThumbs] = useState(true)
  const [logs, setLogs] = useState<string[]>([])
  const [tasksList, setTasksList] = useState<any[]>([])
  const [backups, setBackups] = useState<any[]>([])
  const [contractRep, setContractRep] = useState<any>(null)
  const [bundleText, setBundleText] = useState('')
  const [unifiedBase64, setUnifiedBase64] = useState('')
  const [unifiedPreflight, setUnifiedPreflight] = useState<any>(null)
  const [unifiedRestoreRep, setUnifiedRestoreRep] = useState<any>(null)
  const [validateDirs, setValidateDirs] = useState(false)
  const [preflightRep, setPreflightRep] = useState<any>(null)
  const [refills, setRefills] = useState<Record<string, string>>({})
  const [importRep, setImportRep] = useState<any>(null)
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
      setTmdbKey(s.tmdb_api_key_masked || '')
      setLogs(l?.lines || [])
      setTasksList(t || [])
      setBackups(b || [])
    } catch (e: any) { setErr(e.message) }
  }

  useEffect(() => { load() }, [])

  const save = async (e: React.FormEvent) => {
    e.preventDefault()
    setErr(''); setMsg('')
    try {
      await api('/api/v1/system/settings', {
        method: 'PUT',
        body: JSON.stringify({ server_name: serverName, tmdb_api_key: tmdbKey, log_level: logLevel, enable_preview_thumbnails: enableThumbs })
      })
      setMsg('系统设置已保存')
      load()
    } catch (e: any) { setErr(e.message) }
  }

  const triggerBackup = async () => {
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

  const runContractTest = async () => {
    try {
      const r = await api('/api/v1/system/contract-test', { method: 'POST' })
      setContractRep(r)
    } catch (e: any) { setErr(e.message) }
  }

  const exportConfigBundle = async () => {
    setErr(''); setMsg(''); setImportRep(null)
    try {
      const b = await api('/api/v1/system/config-bundle/export')
      const txt = JSON.stringify(b, null, 2)
      setBundleText(txt)
      setPreflightRep(null)
      try {
        const blob = new Blob([txt], { type: 'application/json' })
        const url = URL.createObjectURL(blob)
        const a = document.createElement('a')
        a.href = url
        a.download = 'yijie-config-bundle.json'
        a.click()
        URL.revokeObjectURL(url)
      } catch {}
      setMsg(`已导出脱敏配置包（已自动剥离 ${(b?.pending_credentials || []).length} 项敏感凭据，绝不包含明文密钥或 .master.key）`)
    } catch (e: any) { setErr(e.message) }
  }

  const exportUnifiedBackup = async () => {
    setErr(''); setMsg(''); setUnifiedRestoreRep(null)
    try {
      const res = await api('/api/v1/system/unified-backup/export?format=json')
      setUnifiedBase64(res.archive_base64 || '')
      setUnifiedPreflight(null)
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
      setMsg(`统一备份包已生成（含 SQLite 快照 schema v${res.manifest?.schema_version} + 脱敏配置，无明文密钥）`)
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
    } else {
      const buf = new Uint8Array(await f.arrayBuffer())
      let b64 = ''
      for (let i = 0; i < buf.length; i += 8192) {
        b64 += String.fromCharCode(...buf.subarray(i, i + 8192))
      }
      setUnifiedBase64(btoa(b64))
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

  return (
    <div>
      <h2 style={{ marginTop: 0 }}>系统设置</h2>
      {err && <div className="alert err">{err}</div>}
      {msg && <div className="alert ok">{msg}</div>}

      <div className="card">
        <h3 style={{ marginTop: 0 }}>基础与元数据源配置</h3>
        <form onSubmit={save} className="form-grid">
          <label>服务器显示名称<input value={serverName} onChange={(e) => setServerName(e.target.value)} /></label>
          <label>TMDB API Key<input type="password" value={tmdbKey} onChange={(e) => setTmdbKey(e.target.value)} placeholder="填入个人 TMDB API Key" /></label>
          <label>日志级别
            <select value={logLevel} onChange={(e) => setLogLevel(e.target.value)}>
              <option value="debug">debug</option>
              <option value="info">info</option>
              <option value="warn">warn</option>
              <option value="error">error</option>
            </select>
          </label>
          <label>预览图/章节图（Should）
            <select value={enableThumbs ? 'true' : 'false'} onChange={(e) => setEnableThumbs(e.target.value === 'true')}>
              <option value="true">启用生成</option>
              <option value="false">关闭</option>
            </select>
          </label>
          <div style={{ display: 'flex', alignItems: 'flex-end' }}>
            <button type="submit" className="primary">保存设置</button>
          </div>
        </form>
      </div>

      <div className="card">
        <h3 style={{ marginTop: 0 }}>关于 {settings.app_name} 与持久化说明</h3>
        <p>产品名：<strong>{settings.app_name}</strong>｜版本：{settings.app_version}｜Jellyfin 协议基线：{settings.jellyfin_version}｜ServerId：<code>{settings.server_id}</code></p>
        <p>配置目录：<code>{settings.config_dir}</code>｜数据目录：<code>{settings.data_dir}</code></p>
        {settings.sandbox_status && (
          <p>
            Linux 插件沙箱能力（DEC-12）：
            <span className={`tag ${settings.sandbox_status.level === 'strict' ? 'ok' : 'err'}`}>
              {settings.sandbox_status.level}
            </span>{' '}
            内核 <code>{settings.sandbox_status.kernel_version}</code> / Landlock ABI <code>v{settings.sandbox_status.landlock_abi || 0}</code>
            {(settings.sandbox_status.missing_layers || []).length > 0 && (
              <span className="muted">（缺失：{settings.sandbox_status.missing_layers.join('、')}）</span>
            )}
          </p>
        )}
        <div className="row">
          <button onClick={triggerBackup}>执行数据库一致性备份</button>
          <button onClick={runContractTest}>运行内置 Jellyfin 契约测试</button>
        </div>
        {contractRep && (
          <div style={{ marginTop: 12 }}>
            <span className={`tag ${contractRep.p0_pass_rate === 100 ? 'ok' : 'err'}`}>
              P0: {contractRep.p0_passed}/{contractRep.p0_total} ({contractRep.p0_pass_rate}%)
            </span>{' '}
            <span className="tag">
              P1: {contractRep.p1_passed}/{contractRep.p1_total} ({contractRep.p1_pass_rate}%)
            </span>{' '}
            <span className="tag">
              P2: {contractRep.p2_passed}/{contractRep.p2_total}
            </span>
          </div>
        )}
      </div>

      <div className="card">
        <h3 style={{ marginTop: 0 }}>升级前自动备份与恢复指引（FR-55 / DEC-07）</h3>
        <p style={{ marginTop: 0 }}>
          升级检测到新数据库迁移时，服务会在修改表结构前自动通过 <code>VACUUM INTO</code> 在 <code>{settings.backups_dir}</code> 生成并校验完整性备份；若迁移失败将自动回滚旧库副本。按 DEC-07 原则，应用不直接映射 Docker socket，升级镜像回退由外部运维执行。
        </p>
        {backups.length === 0 ? <div className="empty-state">暂无数据库备份文件</div> : (
          <table>
            <thead><tr><th>备份文件名</th><th>大小</th><th>校验状态</th><th>修改时间</th><th>操作</th></tr></thead>
            <tbody>
              {backups.map((b: any) => (
                <tr key={b.name}>
                  <td data-label="备份文件名"><code>{b.name}</code></td>
                  <td data-label="大小">{(b.size_bytes / 1024).toFixed(1)} KB</td>
                  <td data-label="校验状态"><span className={`tag ${b.integrity_ok ? 'ok' : 'err'}`}>{b.integrity_ok ? 'integrity_check OK' : b.error || '异常'}</span></td>
                  <td data-label="修改时间">{b.modified_at}</td>
                  <td data-label="操作"><button onClick={() => verifyRestoreBackup(b.name)}>校验并获取回退步骤</button></td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </div>

      <div className="card">
        <div className="row" style={{ justifyContent: 'space-between', marginBottom: 8 }}>
          <h3 style={{ margin: 0 }}>后台任务调度与执行状态</h3>
          <button onClick={load}>刷新任务</button>
        </div>
        {tasksList.length === 0 ? <div className="empty-state">暂无后台任务记录</div> : (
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
        )}
      </div>

      <div className="card" data-testid="config-bundle-card">
        <h3 style={{ marginTop: 0 }}>统一备份包与迁移中心（V0.4 D53 / DEC-17 / FR-54 + FR-55）</h3>
        <p style={{ marginTop: 0 }}>
          单一统一备份入口：导出的 <code>.tar.gz</code> 备份包同时包含 <code>VACUUM INTO</code> 一致性数据库快照、脱敏配置包与版本/SHA-256 清单；TMDB Key、插件凭据与 <code>.master.key</code> 均不以明文导出，导入前强制校检版本与完整性并提示补填凭据。
        </p>
        <div className="row" style={{ marginBottom: 12, flexWrap: 'wrap' }}>
          <button type="button" className="primary" onClick={exportUnifiedBackup}>导出统一备份包 (.tar.gz)</button>
          <button type="button" onClick={exportConfigBundle}>导出脱敏配置包 (JSON)</button>
          <input type="file" accept=".tar.gz,.tgz,.yijiebak,.json,application/json,application/gzip" onChange={loadBundleFile} style={{ maxWidth: 260 }} />
          <label className="row" style={{ gap: 6 }}>
            <input type="checkbox" checked={validateDirs} onChange={(e) => setValidateDirs(e.target.checked)} style={{ width: 'auto' }} />
            导入前校验目录路径存在
          </label>
        </div>
        {unifiedBase64 && (
          <div className="row" style={{ marginBottom: 12 }}>
            <span className="tag ok">已加载统一备份归档 ({Math.ceil(unifiedBase64.length * 0.75 / 1024)} KB)</span>
            <button type="button" onClick={preflightUnified}>预检统一备份包</button>
            <button type="button" className="primary" onClick={restoreUnified}>确认恢复统一备份包</button>
          </div>
        )}
        {unifiedPreflight && (
          <div className={`alert ${unifiedPreflight.valid ? 'ok' : 'err'}`} style={{ marginBottom: 10 }}>
            <strong>统一备份包预检：{unifiedPreflight.valid ? '通过' : '已拦截'}</strong>
            ｜DB 完整性：{unifiedPreflight.db_integrity_ok ? 'OK' : '异常'}｜Schema v{unifiedPreflight.manifest?.schema_version}
          </div>
        )}
        {unifiedRestoreRep && (
          <div className="alert ok" style={{ marginBottom: 10 }}>
            {unifiedRestoreRep.message}（恢复前快照：<code>{unifiedRestoreRep.pre_restore_backup_path}</code>；暂存库：<code>{unifiedRestoreRep.staged_db_path}</code>）
          </div>
        )}
        <textarea
          rows={7}
          value={bundleText}
          onChange={(e) => setBundleText(e.target.value)}
          placeholder="点击“导出脱敏配置包”或粘贴/选择 yijie-config-bundle.json 内容..."
          style={{ width: '100%', fontFamily: 'monospace', fontSize: 12, marginBottom: 10 }}
        />
        <div className="row" style={{ marginBottom: 12 }}>
          <button type="button" disabled={!bundleText.trim()} onClick={preflightBundle}>执行配置包预检</button>
          <button type="button" className="primary" disabled={!bundleText.trim()} onClick={importBundle}>确认导入配置包</button>
        </div>
        {preflightRep && (
          <div className={`alert ${preflightRep.valid ? 'ok' : 'err'}`} style={{ marginBottom: 10 }}>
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
          <div style={{ marginBottom: 10 }}>
            <strong>待手动补填凭据（导入前可选填写）：</strong>
            <div className="form-grid" style={{ marginTop: 8 }}>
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
          <div className="alert ok">
            导入结果：媒体库 {importRep.libraries_applied}｜监控 {importRep.watch_dirs_applied}｜STRM {importRep.strm_tasks_applied}｜补填凭据 {importRep.refilled_count}
            {(importRep.still_missing_credentials || []).length > 0 && (
              <span>｜仍待补填：{importRep.still_missing_credentials.join(', ')}</span>
            )}
          </div>
        )}
      </div>

      <div className="card">
        <h3 style={{ marginTop: 0 }}>脱敏运行日志</h3>
        <div className="log-box">{logs.length ? logs.join('\n') : '暂无日志'}</div>
      </div>
    </div>
  )
}
