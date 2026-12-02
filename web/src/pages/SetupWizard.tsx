import React, { useEffect, useState } from 'react'
import { api } from '../lib/api'

interface Props {
  onDone: () => void
}

export default function SetupWizard({ onDone }: Props) {
  const [step, setStep] = useState(1)
  const [language, setLanguage] = useState('zh-CN')
  const [username, setUsername] = useState('admin')
  const [password, setPassword] = useState('')
  const [libraryName, setLibraryName] = useState('电影')
  const [libraryType, setLibraryType] = useState('movie')
  const [mediaPath, setMediaPath] = useState('')
  const [dirChecked, setDirChecked] = useState(false)
  const [probe, setProbe] = useState<any>(null)
  const [probing, setProbing] = useState(false)
  const [bundleText, setBundleText] = useState('')
  const [bundlePreflight, setBundlePreflight] = useState<any>(null)
  const [bundleRefills, setBundleRefills] = useState<Record<string, string>>({})
  const [bundleNotice, setBundleNotice] = useState('')
  const [err, setErr] = useState('')
  const [submitting, setSubmitting] = useState(false)

  useEffect(() => {
    if (step === 4 && !probe) {
      setProbing(true)
      api('/api/v1/setup/probe')
        .then(setProbe)
        .catch((e) => setErr(e.message))
        .finally(() => setProbing(false))
    }
  }, [step, probe])

  const validateDir = async () => {
    setErr('')
    if (!mediaPath.trim()) {
      setDirChecked(true)
      setStep(4)
      return
    }
    try {
      await api('/api/v1/setup/validate-dir', {
        method: 'POST',
        body: JSON.stringify({ path: mediaPath.trim(), require_write: false })
      })
      setDirChecked(true)
      setStep(4)
    } catch (e: any) {
      setErr(e.message)
      setDirChecked(false)
    }
  }

  const complete = async () => {
    setErr('')
    setSubmitting(true)
    try {
      await api('/api/v1/setup/complete', {
        method: 'POST',
        body: JSON.stringify({
          language,
          username: username.trim(),
          password,
          library_name: libraryName.trim(),
          library_type: libraryType,
          media_path: mediaPath.trim()
        })
      })
      onDone()
    } catch (e: any) {
      setErr(e.message)
    } finally {
      setSubmitting(false)
    }
  }

  const preflightSetupBundle = async () => {
    setErr(''); setBundleNotice('')
    try {
      const bundle = JSON.parse(bundleText)
      const rep = await api('/api/v1/setup/config-preflight', {
        method: 'POST',
        body: JSON.stringify({ bundle, validate_dirs: false })
      })
      setBundlePreflight(rep)
      if (!rep.valid) {
        setErr(`配置包预检失败：${(rep.errors || []).join('；')}`)
      } else {
        setBundleNotice(`预检通过（${rep.libraries_count} 个媒体库 / ${rep.watch_dirs_count} 个监控目录），可导入后继续创建初始管理员`)
      }
    } catch (e: any) { setErr(e.message) }
  }

  const importSetupBundle = async () => {
    setErr(''); setBundleNotice('')
    try {
      const bundle = JSON.parse(bundleText)
      const rep = await api('/api/v1/setup/config-import', {
        method: 'POST',
        body: JSON.stringify({ bundle, validate_dirs: false, refills: bundleRefills })
      })
      setBundleNotice(`已导入配置包（${rep.libraries_applied} 个媒体库、补填 ${rep.refilled_count} 项凭据），请继续完成管理员设置`)
    } catch (e: any) { setErr(e.message) }
  }

  const labels = ['1. 语言', '2. 管理员', '3. 媒体目录', '4. 硬件探测', '5. 完成']

  return (
    <div className="auth-wrap">
      <div className="card">
        <h2 style={{ marginTop: 0 }}>yijie 初始化向导</h2>
        <div className="steps" aria-label="初始化步骤">
          {labels.map((l, idx) => (
            <div key={l} className={`step-pill ${step === idx + 1 ? 'active' : ''}`}>{l}</div>
          ))}
        </div>

        {err && <div className="alert err" role="alert">{err}</div>}

        {step === 1 && (
          <div>
            <label>界面语言
              <select value={language} onChange={(e) => setLanguage(e.target.value)} style={{ marginTop: 6 }}>
                <option value="zh-CN">简体中文</option>
                <option value="en-US">English</option>
              </select>
            </label>
            <div style={{ marginTop: 14, paddingTop: 12, borderTop: '1px solid var(--border, #2d3748)' }}>
              <strong>从已有脱敏配置包迁移导入（可选）</strong>
              <textarea
                rows={4}
                value={bundleText}
                onChange={(e) => setBundleText(e.target.value)}
                placeholder="可粘贴 yijie-config-bundle.json 内容在初始化阶段预检并恢复库与规则"
                style={{ width: '100%', fontFamily: 'monospace', fontSize: 12, marginTop: 6 }}
              />
              {bundleNotice && <div className="alert ok" style={{ marginTop: 6 }}>{bundleNotice}</div>}
              {(bundlePreflight?.pending_credentials || []).length > 0 && (
                <div className="form-grid" style={{ marginTop: 8 }}>
                  {(bundlePreflight.pending_credentials || []).map((pc: any) => (
                    <label key={pc.key}>{pc.label}
                      <input type="password" value={bundleRefills[pc.key] || ''} onChange={(e) => setBundleRefills({ ...bundleRefills, [pc.key]: e.target.value })} />
                    </label>
                  ))}
                </div>
              )}
              <div className="row" style={{ marginTop: 8 }}>
                <button type="button" disabled={!bundleText.trim()} onClick={preflightSetupBundle}>预检配置包</button>
                <button type="button" disabled={!bundleText.trim()} onClick={importSetupBundle}>导入配置包</button>
              </div>
            </div>
            <div className="row" style={{ marginTop: 16, justifyContent: 'flex-end' }}>
              <button className="primary" onClick={() => setStep(2)}>下一步</button>
            </div>
          </div>
        )}

        {step === 2 && (
          <div>
            <div style={{ marginBottom: 12 }}>
              <label>管理员用户名
                <input value={username} onChange={(e) => setUsername(e.target.value)} style={{ marginTop: 4 }} />
              </label>
            </div>
            <div style={{ marginBottom: 12 }}>
              <label>管理员密码（至少 4 位）
                <input type="password" value={password} onChange={(e) => setPassword(e.target.value)} style={{ marginTop: 4 }} />
              </label>
            </div>
            <div className="row" style={{ marginTop: 16, justifyContent: 'space-between' }}>
              <button onClick={() => setStep(1)}>上一步</button>
              <button className="primary" onClick={() => {
                if (!username.trim() || password.length < 4) {
                  setErr('请输入用户名和至少 4 位密码')
                  return
                }
                setErr('')
                setStep(3)
              }}>下一步</button>
            </div>
          </div>
        )}

        {step === 3 && (
          <div>
            <p style={{ color: 'var(--text-muted)', marginTop: 0 }}>可选：立即指定一个已有媒体目录（留空则稍后在“媒体库”中添加）。</p>
            <div className="form-grid">
              <label>媒体库名称
                <input value={libraryName} onChange={(e) => setLibraryName(e.target.value)} style={{ marginTop: 4 }} />
              </label>
              <label>媒体库类型
                <select value={libraryType} onChange={(e) => setLibraryType(e.target.value)} style={{ marginTop: 4 }}>
                  <option value="movie">电影</option>
                  <option value="series">剧集</option>
                  <option value="other">其他</option>
                </select>
              </label>
            </div>
            <div style={{ marginTop: 12 }}>
              <label>媒体目录绝对路径（如 /media/movies）
                <input value={mediaPath} onChange={(e) => { setMediaPath(e.target.value); setDirChecked(false) }} placeholder="留空跳过" style={{ marginTop: 4 }} />
              </label>
            </div>
            {dirChecked && <div className="tag ok" style={{ marginTop: 8 }}>目录校验通过</div>}
            <div className="row" style={{ marginTop: 16, justifyContent: 'space-between' }}>
              <button onClick={() => setStep(2)}>上一步</button>
              <button className="primary" onClick={validateDir}>校验并下一步</button>
            </div>
          </div>
        )}

        {step === 4 && (
          <div>
            <p style={{ color: 'var(--text-muted)', marginTop: 0 }}>V0.2 执行真实 1080p HEVC 10-bit 硬件与媒体工具探测，硬解不可用仍支持软解回退与客户端直放。</p>
            {probing ? (
              <p>正在探测设备与 ffprobe...</p>
            ) : probe ? (
              <div>
                <div className="row" style={{ marginBottom: 10 }}>
                  <span className={`tag ${probe.ffprobe_found ? 'ok' : 'warn'}`}>
                    ffprobe: {probe.ffprobe_found ? '已就绪' : '未找到（将跳过时长探测）'}
                  </span>
                  <span className="tag">{probe.os}/{probe.arch}</span>
                </div>
                <table>
                  <thead>
                    <tr><th>后端</th><th>设备节点</th><th>状态</th><th>说明</th></tr>
                  </thead>
                  <tbody>
                    {(probe.hardware_results || []).map((h: any) => (
                      <tr key={h.backend}>
                        <td data-label="后端">{h.backend}</td>
                        <td data-label="设备节点">{h.device_path || '-'}</td>
                        <td data-label="状态"><span className={`tag ${h.detected ? 'ok' : 'warn'}`}>{h.detected ? '检测到设备' : '未可用'}</span></td>
                        <td data-label="说明">{h.reason}</td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            ) : null}
            <div className="row" style={{ marginTop: 16, justifyContent: 'space-between' }}>
              <button onClick={() => setStep(3)}>上一步</button>
              <button className="primary" onClick={() => setStep(5)}>下一步</button>
            </div>
          </div>
        )}

        {step === 5 && (
          <div>
            <p>确认配置后完成初始化。客户端请务必选择 <strong>Jellyfin</strong> 服务器类型连接（不承诺 Emby 兼容；容器内局域网 UDP 自动发现需使用 host 网络，DEC-18）：</p>
            <div className="card" style={{ background: 'var(--surface-muted)' }}>
              <div>服务器地址：<code>{window.location.origin}</code></div>
              <div>管理员账号：<code>{username}</code></div>
              <div>默认媒体目录：<code>{mediaPath || '（稍后配置）'}</code></div>
            </div>
            <div className="row" style={{ marginTop: 16, justifyContent: 'space-between' }}>
              <button onClick={() => setStep(4)}>上一步</button>
              <button className="primary" disabled={submitting} onClick={complete}>
                {submitting ? '正在提交...' : '完成初始化'}
              </button>
            </div>
          </div>
        )}
      </div>
    </div>
  )
}
