import React, { useEffect, useState } from 'react'
import { api } from '../lib/api'
import { useToast } from '../hooks/useToast'
import { taskStatusLabel } from '../lib/labels'
import DirPickerModal from '../components/DirPickerModal'

export default function SettingsPage() {
  const [tab, setTab] = useState<'general' | 'backup' | 'ops'>('general')
  const [settings, setSettings] = useState<any>(null)
  const [serverName, setServerName] = useState('YiJie')
  const [logLevel, setLogLevel] = useState('info')
  const [enableThumbs, setEnableThumbs] = useState(true)
  const [enableUdpDiscovery, setEnableUdpDiscovery] = useState(true)
  const [enableQuickConnect, setEnableQuickConnect] = useState(true)
  const [playedThresholdPct, setPlayedThresholdPct] = useState('90')
  const [resumeMinPct, setResumeMinPct] = useState('5')
  const [directLinkTTL, setDirectLinkTTL] = useState('3600')
  const [pluginTimeoutSec, setPluginTimeoutSec] = useState('10')
  const [trustedProxiesText, setTrustedProxiesText] = useState('')
  const [allowedLanHostsText, setAllowedLanHostsText] = useState('')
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
  const [saving, setSaving] = useState(false)
  const [err, setErr] = useState('')
  const toast = useToast()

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
      setEnableUdpDiscovery(s.enable_udp_discovery !== false)
      setEnableQuickConnect(s.enable_quick_connect !== false)
      setPlayedThresholdPct(String(s.played_threshold_pct ?? 90))
      setResumeMinPct(String(s.resume_min_pct ?? 5))
      setDirectLinkTTL(String(s.direct_link_max_ttl_sec ?? 3600))
      setPluginTimeoutSec(String(s.plugin_timeout_sec ?? 10))
      setTrustedProxiesText(Array.isArray(s.trusted_proxies) ? s.trusted_proxies.join(', ') : '')
      setAllowedLanHostsText(Array.isArray(s.allowed_lan_hosts) ? s.allowed_lan_hosts.join(', ') : '')
      setMediaDirsText(Array.isArray(s.media_dirs) ? s.media_dirs.join('\n') : '')
      setLogs(l?.lines || [])
      setTasksList(t || [])
      setBackups(b || [])
      setErr('')
    } catch (e: any) { setErr(e.message) }
  }

  const loadOps = async () => {
    try {
      const [l, t] = await Promise.all([
        api('/api/v1/system/logs'),
        api('/api/v1/system/tasks')
      ])
      setLogs(l?.lines || [])
      setTasksList(t || [])
    } catch (e: any) { toast.err(e.message) }
  }

  useEffect(() => { load() }, [])

  const save = async (e: React.FormEvent) => {
    e.preventDefault()
    setSaving(true)
    try {
      const mediaDirs = mediaDirsText.split('\n').map(d => d.trim()).filter(Boolean)
      const splitList = (raw: string) => raw.split(/[,，\n]/).map(x => x.trim()).filter(Boolean)
      await api('/api/v1/system/settings', {
        method: 'PUT',
        body: JSON.stringify({
          server_name: serverName,
          log_level: logLevel,
          enable_preview_thumbnails: enableThumbs,
          enable_udp_discovery: enableUdpDiscovery,
          enable_quick_connect: enableQuickConnect,
          played_threshold_pct: parseFloat(playedThresholdPct) || 90,
          resume_min_pct: parseFloat(resumeMinPct) || 5,
          direct_link_max_ttl_sec: parseInt(directLinkTTL, 10) || 3600,
          plugin_timeout_sec: parseInt(pluginTimeoutSec, 10) || 10,
          trusted_proxies: splitList(trustedProxiesText),
          allowed_lan_hosts: splitList(allowedLanHostsText),
          media_dirs: mediaDirs
        })
      })
      toast.ok('系统设置已保存')
    } catch (e: any) { toast.err(e.message) }
    finally { setSaving(false) }
  }

  const triggerBackup = async () => {
    try {
      const r = await api('/api/v1/system/backup', { method: 'POST' })
      toast.ok(`数据库快照已创建：${r.backup_path}`)
      const b = await api('/api/v1/system/backups')
      setBackups(b || [])
    } catch (e: any) { toast.err(e.message) }
  }

  const verifyRestoreBackup = async (name: string) => {
    try {
      const r = await api('/api/v1/system/backups/restore', {
        method: 'POST',
        body: JSON.stringify({ backup_name: name })
      })
      toast.ok(r.message)
    } catch (e: any) { toast.err(e.message) }
  }

  const exportConfigBundle = async () => {
    setImportRep(null)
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
      toast.ok('已导出配置包（yijie-config-bundle.json）')
    } catch (e: any) { toast.err(e.message) }
  }

  const exportUnifiedBackup = async () => {
    setUnifiedRestoreRep(null)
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
      toast.ok(`统一备份包已生成（Schema v${res.manifest?.schema_version}）`)
      const b = await api('/api/v1/system/backups').catch(() => null)
      if (b) setBackups(b)
    } catch (e: any) { toast.err(e.message) }
  }

  const preflightUnified = async () => {
    setUnifiedRestoreRep(null)
    try {
      const rep = await api('/api/v1/system/unified-backup/preflight', {
        method: 'POST',
        body: JSON.stringify({ archive_base64: unifiedBase64, validate_dirs: validateDirs })
      })
      setUnifiedPreflight(rep)
      setPreflightRep(rep.config_preflight || null)
      if (!rep.valid) {
        toast.err(`预检未通过：${(rep.errors || []).join('；')}`)
      } else {
        toast.ok(`预检通过：数据库完整，Schema v${rep.manifest?.schema_version}`)
      }
    } catch (e: any) { toast.err(e.message) }
  }

  const restoreUnified = async () => {
    try {
      const rep = await api('/api/v1/system/unified-backup/restore', {
        method: 'POST',
        body: JSON.stringify({ archive_base64: unifiedBase64, validate_dirs: validateDirs, refills })
      })
      setUnifiedRestoreRep(rep)
      toast.ok(rep.message || '统一备份包已导入')
      load()
    } catch (e: any) { toast.err(e.message) }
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
    setImportRep(null)
    try {
      const bundle = JSON.parse(bundleText)
      const rep = await api('/api/v1/system/config-bundle/preflight', {
        method: 'POST',
        body: JSON.stringify({ bundle, validate_dirs: validateDirs })
      })
      setPreflightRep(rep)
      if (!rep.valid) {
        toast.err(`预检未通过：${(rep.errors || []).join('；')}`)
      } else {
        toast.ok(`预检通过：${rep.libraries_count} 个媒体库、${rep.watch_dirs_count} 个监控目录、${rep.strm_tasks_count} 个 strm 任务`)
      }
    } catch (e: any) { toast.err(e.message) }
  }

  const importBundle = async () => {
    try {
      const bundle = JSON.parse(bundleText)
      const rep = await api('/api/v1/system/config-bundle/import', {
        method: 'POST',
        body: JSON.stringify({ bundle, validate_dirs: validateDirs, refills })
      })
      setImportRep(rep)
      toast.ok(`导入完成：${rep.libraries_applied} 个媒体库、${rep.watch_dirs_applied} 个监控目录`)
      load()
    } catch (e: any) { toast.err(e.message) }
  }

  if (!settings) return <div className="card">{err ? <div className="alert err">{err}</div> : '正在加载系统设置...'}</div>

  const pendingCreds: any[] = preflightRep?.required_credentials ?? preflightRep?.pending_credentials ?? []

  return (
    <div>
      <div className="page-header has-tabs">
        <h1 style={{ margin: 0 }}>系统设置</h1>
        <div className="segmented-inline page-header-tabs" role="tablist" aria-label="系统设置模块">
          <button type="button" role="tab" aria-selected={tab === 'general'} className={tab === 'general' ? 'active' : ''} onClick={() => setTab('general')}>
            基础设置
          </button>
          <button type="button" role="tab" aria-selected={tab === 'backup'} className={tab === 'backup' ? 'active' : ''} onClick={() => setTab('backup')}>
            备份与迁移
          </button>
          <button type="button" role="tab" aria-selected={tab === 'ops'} className={tab === 'ops' ? 'active' : ''} onClick={() => setTab('ops')}>
            任务与日志
          </button>
        </div>
      </div>

      {tab === 'general' && (
      <div className="card">
        <div className="card-header">
          <h2>基础服务与媒体目录</h2>
        </div>
        <form onSubmit={save}>
          <div className="settings-form-split">
            <section className="config-group">
              <div className="config-group-header">
                <h3 className="config-group-title">基础服务</h3>
              </div>
              <div className="config-fields">
                <label>
                  服务器显示名称
                  <input value={serverName} onChange={(e) => setServerName(e.target.value)} />
                </label>
                <label>
                  日志级别
                  <select value={logLevel} onChange={(e) => setLogLevel(e.target.value)}>
                    <option value="debug">debug</option>
                    <option value="info">info</option>
                    <option value="warn">warn</option>
                    <option value="error">error</option>
                  </select>
                </label>
                <label className="toggle-card">
                  <div>
                    <div className="toggle-card-title">自动生成预览/章节图</div>
                  </div>
                  <input
                    type="checkbox"
                    className="switch-input"
                    checked={enableThumbs}
                    onChange={(e) => setEnableThumbs(e.target.checked)}
                  />
                </label>
              </div>
            </section>

            <section className="config-group">
              <div className="config-group-header" style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 10 }}>
                <div>
                  <h3 className="config-group-title">媒体目录白名单</h3>
                  <p className="config-group-desc">每行一个绝对路径</p>
                </div>
                <button type="button" onClick={() => setDirPickerOpen(true)} style={{ flexShrink: 0 }}>
                  浏览添加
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

          <details style={{ marginTop: 14 }}>
            <summary style={{ cursor: 'pointer', fontWeight: 600, fontSize: 13 }}>
              高级网络与播放参数
            </summary>
            <div className="form-grid" style={{ marginTop: 12 }}>
              <label className="toggle-card">
                <div><div className="toggle-card-title">局域网 UDP 发现 (7359)</div></div>
                <input type="checkbox" className="switch-input" checked={enableUdpDiscovery} onChange={(e) => setEnableUdpDiscovery(e.target.checked)} />
              </label>
              <label className="toggle-card">
                <div><div className="toggle-card-title">QuickConnect 快速连接</div></div>
                <input type="checkbox" className="switch-input" checked={enableQuickConnect} onChange={(e) => setEnableQuickConnect(e.target.checked)} />
              </label>
              <label>
                已播完判定阈值 (%)
                <input type="number" min={1} max={100} value={playedThresholdPct} onChange={(e) => setPlayedThresholdPct(e.target.value)} />
              </label>
              <label>
                继续观看最小进度 (%)
                <input type="number" min={0} max={99} value={resumeMinPct} onChange={(e) => setResumeMinPct(e.target.value)} />
              </label>
              <label>
                直链最大缓存 TTL (秒)
                <input type="number" min={30} value={directLinkTTL} onChange={(e) => setDirectLinkTTL(e.target.value)} />
              </label>
              <label>
                插件调用超时 (秒)
                <input type="number" min={1} value={pluginTimeoutSec} onChange={(e) => setPluginTimeoutSec(e.target.value)} />
              </label>
              <label>
                受信反代 IP/CIDR（逗号分隔）
                <input value={trustedProxiesText} onChange={(e) => setTrustedProxiesText(e.target.value)} placeholder="127.0.0.1, 172.17.0.0/16" />
              </label>
              <label>
                允许访问的局域网主机（逗号分隔）
                <input value={allowedLanHostsText} onChange={(e) => setAllowedLanHostsText(e.target.value)} placeholder="192.168.1.10" />
              </label>
            </div>
          </details>

          <div className="form-footer" style={{ justifyContent: 'flex-end' }}>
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
      )}

      {tab === 'backup' && (
      <div className="card" data-testid="config-bundle-card">
        <div className="card-header">
          <div>
            <h2>备份与迁移</h2>
            <div className="muted" style={{ fontSize: 12 }}>
              统一备份包包含数据库快照及已保存的 API 密钥与插件凭据（不含 <code>.master.key</code>），请妥善保管。
            </div>
          </div>
          <button type="button" className="primary" onClick={exportUnifiedBackup}>导出统一备份包 (.tar.gz)</button>
        </div>

        <div className="config-fields">
          <div className="row" style={{ justifyContent: 'space-between', flexWrap: 'wrap', gap: 10 }}>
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

          {unifiedBase64 && (
            <div className="row">
              <span className="tag ok">已加载归档 ({Math.ceil(unifiedBase64.length * 0.75 / 1024)} KB)</span>
              <button type="button" onClick={preflightUnified}>预检</button>
              <button type="button" className="primary" onClick={restoreUnified}>确认恢复</button>
            </div>
          )}

          {unifiedPreflight && (
            <div className={`alert ${unifiedPreflight.valid ? 'ok' : 'err'}`} style={{ marginBottom: 0 }}>
              <strong>预检：{unifiedPreflight.valid ? '通过' : '已拦截'}</strong>
              ｜数据库完整性：{unifiedPreflight.db_integrity_ok ? '正常' : '异常'}｜Schema v{unifiedPreflight.manifest?.schema_version}
            </div>
          )}

          {unifiedRestoreRep && (
            <div className="alert ok" style={{ marginBottom: 0 }}>
              {unifiedRestoreRep.message}（恢复前快照：<code>{unifiedRestoreRep.pre_restore_backup_path}</code>；暂存库：<code>{unifiedRestoreRep.staged_db_path}</code>）
            </div>
          )}
        </div>

        <details style={{ marginTop: 14 }}>
          <summary style={{ cursor: 'pointer', fontWeight: 600, fontSize: 13 }}>
            高级选项：JSON 配置迁移与本地数据库快照
          </summary>

          <div className="config-fields" style={{ marginTop: 14, gap: 16 }}>
            <section className="config-group">
              <div className="config-group-header" style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between' }}>
                <h3 className="config-group-title">纯 JSON 配置包迁移</h3>
                <button type="button" onClick={exportConfigBundle}>导出配置包 (JSON)</button>
              </div>
              <div className="config-fields">
                <textarea
                  rows={4}
                  value={bundleText}
                  onChange={(e) => setBundleText(e.target.value)}
                  placeholder="粘贴或通过上方文件框选择 yijie-config-bundle.json..."
                  style={{ width: '100%', fontFamily: 'monospace', fontSize: 12 }}
                />
                <div className="row">
                  <button type="button" disabled={!bundleText.trim()} onClick={preflightBundle}>预检配置包</button>
                  <button type="button" className="primary" disabled={!bundleText.trim()} onClick={importBundle}>确认导入</button>
                </div>

                {preflightRep && (
                  <div className={`alert ${preflightRep.valid ? 'ok' : 'err'}`} style={{ marginBottom: 0 }}>
                    <strong>预检：{preflightRep.valid ? '可导入' : '已拦截'}</strong>
                    ｜媒体库 {preflightRep.libraries_count}｜监控 {preflightRep.watch_dirs_count}｜strm {preflightRep.strm_tasks_count}｜插件 {preflightRep.plugins_count}
                    {(preflightRep.warnings || []).length > 0 && <div>警告：{(preflightRep.warnings || []).join('；')}</div>}
                    {(preflightRep.errors || []).length > 0 && <div>错误：{(preflightRep.errors || []).join('；')}</div>}
                  </div>
                )}

                {pendingCreds.length > 0 && (
                  <div>
                    <div style={{ fontWeight: 600, fontSize: 13, marginBottom: 6 }}>可选覆盖凭据：</div>
                    <div className="form-grid">
                      {pendingCreds.map((pc: any) => (
                        <label key={pc.key}>
                          {pc.label} (<code>{pc.key}</code>)
                          <input
                            type="password"
                            value={refills[pc.key] || ''}
                            onChange={(e) => setRefills({ ...refills, [pc.key]: e.target.value })}
                            placeholder={pc.hint || '留空则沿用包内值'}
                          />
                        </label>
                      ))}
                    </div>
                  </div>
                )}

                {importRep && (
                  <div className="alert ok" style={{ marginBottom: 0 }}>
                    导入完成：媒体库 {importRep.libraries_applied}｜监控 {importRep.watch_dirs_applied}｜strm {importRep.strm_tasks_applied}｜覆盖凭据 {importRep.refilled_count ?? 0}
                  </div>
                )}
              </div>
            </section>

            <section className="config-group">
              <div className="config-group-header" style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between' }}>
                <div>
                  <h3 className="config-group-title">本地数据库快照</h3>
                  <p className="config-group-desc">目录：<code>{settings.backups_dir}</code></p>
                </div>
                <button type="button" onClick={triggerBackup}>立即创建快照</button>
              </div>
              {backups.length === 0 ? <div className="empty-state" style={{ padding: '16px' }}>暂无本地数据库快照</div> : (
                <div className="table-scroll">
                  <table>
                    <thead>
                      <tr>
                        <th className="col-path">文件名</th>
                        <th className="col-nowrap">大小</th>
                        <th className="col-nowrap">完整性</th>
                        <th className="col-nowrap">修改时间</th>
                        <th className="col-actions">操作</th>
                      </tr>
                    </thead>
                    <tbody>
                      {backups.map((b: any) => (
                        <tr key={b.name}>
                          <td data-label="文件名" className="col-path"><code>{b.name}</code></td>
                          <td data-label="大小" className="col-nowrap">{(b.size_bytes / 1024).toFixed(1)} KB</td>
                          <td data-label="完整性" className="col-nowrap"><span className={`tag ${b.integrity_ok ? 'ok' : 'err tag-wrap'}`}>{b.integrity_ok ? '正常' : b.error || '异常'}</span></td>
                          <td data-label="修改时间" className="col-nowrap">{b.modified_at}</td>
                          <td data-label="操作" className="col-actions">
                            <div className="table-actions">
                              <button type="button" onClick={() => verifyRestoreBackup(b.name)}>标记重启恢复</button>
                            </div>
                          </td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              )}
            </section>
          </div>
        </details>
      </div>
      )}

      {tab === 'ops' && (
      <div className="settings-ops-grid">
        <div className="card">
          <div className="card-header">
            <h2>后台任务</h2>
            <button type="button" onClick={loadOps}>刷新</button>
          </div>
          {tasksList.length === 0 ? <div className="empty-state">暂无后台任务</div> : (
            <div className="table-scroll">
              <table>
                <thead>
                  <tr>
                    <th className="col-nowrap">类型</th>
                    <th className="col-path">Key</th>
                    <th className="col-nowrap">状态</th>
                    <th className="col-text">消息</th>
                    <th className="col-nowrap">开始时间</th>
                  </tr>
                </thead>
                <tbody>
                  {tasksList.map((t: any) => (
                    <tr key={t.id}>
                      <td data-label="类型" className="col-nowrap">{t.kind}</td>
                      <td data-label="Key" className="col-path"><code>{t.key}</code></td>
                      <td data-label="状态" className="col-nowrap"><span className={`tag ${t.status === 'completed' ? 'ok' : t.status === 'failed' ? 'err' : 'warn'}`}>{taskStatusLabel(t.status)}</span></td>
                      <td data-label="消息" className="col-text">{t.error || t.message || '-'}</td>
                      <td data-label="开始时间" className="col-nowrap">{t.started_at}</td>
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
      )}
    </div>
  )
}
