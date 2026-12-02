import React, { useEffect, useState } from 'react'
import { api } from '../lib/api'
import DirPickerModal from '../components/DirPickerModal'

interface Props {
  onDone: () => void
}

export default function SetupWizard({ onDone }: Props) {
  const [step, setStep] = useState(1)
  const [language, setLanguage] = useState('zh-CN')
  const [username, setUsername] = useState('admin')
  const [password, setPassword] = useState('')
  const [mediaDirs, setMediaDirs] = useState<string[]>([''])
  const [pickerIdx, setPickerIdx] = useState<number | null>(null)
  const [dirChecked, setDirChecked] = useState(false)
  const [probe, setProbe] = useState<any>(null)
  const [probing, setProbing] = useState(false)
  const [probeDone, setProbeDone] = useState(false)
  const [bundleText, setBundleText] = useState('')
  const [bundlePreflight, setBundlePreflight] = useState<any>(null)
  const [bundleRefills, setBundleRefills] = useState<Record<string, string>>({})
  const [bundleNotice, setBundleNotice] = useState('')
  const [err, setErr] = useState('')
  const [submitting, setSubmitting] = useState(false)

  const runProbe = () => {
    setProbing(true)
    setProbeDone(false)
    setErr('')
    api('/api/v1/setup/probe')
      .then(setProbe)
      .catch((e) => setErr(e.message))
      .finally(() => {
        setProbing(false)
        setProbeDone(true)
      })
  }

  useEffect(() => {
    if (step === 4 && !probe && !probeDone && !probing) {
      runProbe()
    }
  }, [step, probe, probeDone, probing])

  const getBoundDirs = () => {
    const seen = new Set<string>()
    const out: string[] = []
    for (const d of mediaDirs) {
      const trimmed = d.trim()
      if (trimmed && !seen.has(trimmed)) {
        seen.add(trimmed)
        out.push(trimmed)
      }
    }
    return out
  }

  const validateDir = async () => {
    setErr('')
    const dirs = getBoundDirs()
    if (dirs.length === 0) {
      setDirChecked(true)
      setStep(4)
      return
    }
    try {
      for (const dir of dirs) {
        await api('/api/v1/setup/validate-dir', {
          method: 'POST',
          body: JSON.stringify({ path: dir, require_write: false })
        })
      }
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
          media_dirs: getBoundDirs()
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
    <div className="auth-wrap wizard-wrap">
      <div className="card">
        <h1 style={{ marginTop: 0 }}>YiJie 初始化向导</h1>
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
              </select>
            </label>
            <div style={{ marginTop: 14, paddingTop: 12, borderTop: '1px solid var(--glass-hairline)' }}>
              <strong>从已有配置包迁移导入（可选）</strong>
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
            <p style={{ color: 'var(--text-secondary)', marginTop: 0 }}>可选：绑定一个或多个媒体目录（留空则跳过，稍后可在“媒体库”或“系统设置”中配置）。</p>
            <div style={{ display: 'flex', flexDirection: 'column', gap: 10 }}>
              {mediaDirs.map((dir, idx) => (
                <div key={idx} className="row" style={{ alignItems: 'flex-end', gap: 8 }}>
                  <label style={{ flex: 1 }}>
                    {idx === 0 ? '媒体目录绝对路径（如 /media）' : `附加媒体目录 #${idx + 1}`}
                    <div className="row" style={{ marginTop: 4, gap: 8, flexWrap: 'nowrap' }}>
                      <input
                        value={dir}
                        onChange={(e) => {
                          const next = [...mediaDirs]
                          next[idx] = e.target.value
                          setMediaDirs(next)
                          setDirChecked(false)
                          setErr('')
                        }}
                        placeholder="留空跳过"
                        style={{ flex: 1, marginTop: 0 }}
                      />
                      <button type="button" onClick={() => setPickerIdx(idx)} style={{ flexShrink: 0 }}>
                        浏览目录
                      </button>
                    </div>
                  </label>
                  {mediaDirs.length > 1 && (
                    <button
                      type="button"
                      onClick={() => {
                        setMediaDirs(mediaDirs.filter((_, i) => i !== idx))
                        setDirChecked(false)
                        setErr('')
                      }}
                    >
                      移除
                    </button>
                  )}
                </div>
              ))}
            </div>
            <div className="row" style={{ marginTop: 10 }}>
              <button
                type="button"
                onClick={() => {
                  setMediaDirs([...mediaDirs, ''])
                  setDirChecked(false)
                }}
              >
                + 添加目录
              </button>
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
            <p style={{ color: 'var(--text-secondary)', marginTop: 0 }}>将执行真实 1080p HEVC 10-bit 硬件与媒体工具探测，硬解不可用仍支持软解回退与客户端直放。</p>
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
                <div className="table-scroll">
                  <table>
                    <thead>
                      <tr>
                        <th className="nowrap-col">后端</th>
                        <th className="nowrap-col">设备节点</th>
                        <th className="nowrap-col">状态</th>
                        <th>说明</th>
                      </tr>
                    </thead>
                    <tbody>
                      {(probe.hardware_results || []).map((h: any) => (
                        <tr key={h.backend}>
                          <td data-label="后端" className="nowrap-col"><strong>{h.backend}</strong></td>
                          <td data-label="设备节点" className="nowrap-col"><code>{h.device_path || '-'}</code></td>
                          <td data-label="状态" className="nowrap-col">
                            <span className={`tag ${h.usable_v02 ? 'ok' : 'warn'}`} style={{ whiteSpace: 'nowrap' }}>
                              {h.usable_v02 ? '实测可用' : h.detected ? '检测到节点（未就绪）' : '未可用'}
                            </span>
                          </td>
                          <td data-label="说明" style={{ minWidth: 280 }}>
                            <div>{h.reason}</div>
                            {h.test_output_excerpt && (
                              <details style={{ marginTop: 4 }}>
                                <summary className="muted" style={{ cursor: 'pointer', fontSize: 12 }}>查看原始诊断日志</summary>
                                <pre className="log-box" style={{ marginTop: 6, maxHeight: 120, padding: '8px 10px' }}>{h.test_output_excerpt}</pre>
                              </details>
                            )}
                          </td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              </div>
            ) : null}
            <div className="row" style={{ marginTop: 16, justifyContent: 'space-between' }}>
              <button onClick={() => setStep(3)}>上一步</button>
              <div className="row">
                {probeDone && (
                  <button type="button" onClick={runProbe} disabled={probing}>
                    重新探测
                  </button>
                )}
                <button
                  className="primary"
                  disabled={probing || !probeDone}
                  aria-busy={probing || !probeDone}
                  onClick={() => setStep(5)}
                >
                  {probing || !probeDone ? '探测中...' : '下一步'}
                </button>
              </div>
            </div>
          </div>
        )}

        {step === 5 && (
          <div>
            <p>确认配置后完成初始化。客户端请务必选择 <strong>Jellyfin</strong> 服务器类型连接（不承诺 Emby 兼容；容器内局域网 UDP 自动发现需使用 host 网络）：</p>
            <div className="inset-panel">
              <div>服务器地址：<code>{window.location.origin}</code></div>
              <div>管理员账号：<code>{username}</code></div>
              <div>绑定媒体目录：<code>{getBoundDirs().length > 0 ? getBoundDirs().join('、') : '（稍后配置）'}</code></div>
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
      <DirPickerModal
        open={pickerIdx !== null}
        initialPath={pickerIdx !== null ? mediaDirs[pickerIdx] || '' : ''}
        mode="setup"
        title="选择媒体目录"
        onSelect={(selected) => {
          if (pickerIdx === null) return
          const next = [...mediaDirs]
          next[pickerIdx] = selected
          setMediaDirs(next)
          setDirChecked(false)
          setErr('')
        }}
        onClose={() => setPickerIdx(null)}
      />
    </div>
  )
}
