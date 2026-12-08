import React, { useEffect, useState } from 'react'
import { api } from '../lib/api'
import DirPickerModal from '../components/DirPickerModal'

interface Props {
  onDone: () => void
}

export default function SetupWizard({ onDone }: Props) {
  const [step, setStep] = useState(1)
  const [username, setUsername] = useState('admin')
  const [password, setPassword] = useState('')
  const [mediaDirs, setMediaDirs] = useState<string[]>([''])
  const [libraryName, setLibraryName] = useState('电影')
  const [libraryType, setLibraryType] = useState<'movie' | 'series' | 'other'>('movie')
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
    if (step === 3 && !probe && !probeDone && !probing) {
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
      setStep(3)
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
      setStep(3)
    } catch (e: any) {
      setErr(e.message)
      setDirChecked(false)
    }
  }

  const complete = async () => {
    setErr('')
    setSubmitting(true)
    try {
      const dirs = getBoundDirs()
      await api('/api/v1/setup/complete', {
        method: 'POST',
        body: JSON.stringify({
          language: 'zh-CN',
          username: username.trim(),
          password,
          media_dirs: dirs,
          ...(dirs.length > 0
            ? {
                media_path: dirs[0],
                library_name: libraryName.trim() || '电影',
                library_type: libraryType
              }
            : {})
        })
      })
      onDone()
    } catch (e: any) {
      setErr(e.message)
    } finally {
      setSubmitting(false)
    }
  }

  const loadSetupBundleFile = async (e: React.ChangeEvent<HTMLInputElement>) => {
    const f = e.target.files?.[0]
    if (!f) return
    const txt = await f.text()
    setBundleText(txt)
    setBundlePreflight(null)
    setBundleNotice('')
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
        setBundleNotice(`预检通过（${rep.libraries_count} 个媒体库 / ${rep.watch_dirs_count} 个监控目录），可导入后继续创建管理员`)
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
      setBundleNotice(`已导入配置包（${rep.libraries_applied} 个媒体库、覆盖 ${rep.refilled_count ?? 0} 项凭据），请继续完成管理员设置`)
    } catch (e: any) { setErr(e.message) }
  }

  const labels = ['1. 管理员', '2. 媒体目录', '3. 硬件探测', '4. 完成']
  const pendingCreds: any[] = bundlePreflight?.required_credentials ?? bundlePreflight?.pending_credentials ?? []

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

            <details style={{ marginTop: 14, paddingTop: 10, borderTop: '1px solid var(--glass-hairline)' }}>
              <summary style={{ cursor: 'pointer', fontWeight: 600, fontSize: 13 }}>
                从已有配置包迁移
              </summary>
              <div style={{ marginTop: 10 }}>
                <input type="file" accept=".json,application/json" onChange={loadSetupBundleFile} style={{ marginBottom: 8 }} />
                <textarea
                  rows={4}
                  value={bundleText}
                  onChange={(e) => setBundleText(e.target.value)}
                  placeholder="上传或粘贴 yijie-config-bundle.json 内容"
                  style={{ width: '100%', fontFamily: 'monospace', fontSize: 12 }}
                />
                {bundleNotice && <div className="alert ok" style={{ marginTop: 6 }}>{bundleNotice}</div>}
                {pendingCreds.length > 0 && (
                  <div className="form-grid" style={{ marginTop: 8 }}>
                    {pendingCreds.map((pc: any) => (
                      <label key={pc.key}>{pc.label}
                        <input
                          type="password"
                          value={bundleRefills[pc.key] || ''}
                          onChange={(e) => setBundleRefills({ ...bundleRefills, [pc.key]: e.target.value })}
                          placeholder="未随备份导出，留空将不配置"
                        />
                      </label>
                    ))}
                  </div>
                )}
                <div className="row" style={{ marginTop: 8 }}>
                  <button type="button" disabled={!bundleText.trim()} onClick={preflightSetupBundle}>预检配置包</button>
                  <button type="button" disabled={!bundleText.trim()} onClick={importSetupBundle}>导入配置包</button>
                </div>
              </div>
            </details>

            <div className="row" style={{ marginTop: 16, justifyContent: 'flex-end' }}>
              <button className="primary" onClick={() => {
                if (!username.trim() || password.length < 4) {
                  setErr('请输入用户名和至少 4 位密码')
                  return
                }
                setErr('')
                setStep(2)
              }}>下一步</button>
            </div>
          </div>
        )}

        {step === 2 && (
          <div>
            <div className="settings-fields-2col" style={{ marginBottom: 12 }}>
              <label>
                初始媒体库名称
                <input
                  value={libraryName}
                  onChange={(e) => setLibraryName(e.target.value)}
                  placeholder="电影"
                />
              </label>
              <label>
                媒体库类型
                <select
                  value={libraryType}
                  onChange={(e) => setLibraryType(e.target.value as 'movie' | 'series' | 'other')}
                >
                  <option value="movie">电影</option>
                  <option value="series">剧集</option>
                  <option value="other">其他视频</option>
                </select>
              </label>
            </div>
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
            <div className="row" style={{ marginTop: 16, justifyContent: 'space-between' }}>
              <button onClick={() => setStep(1)}>上一步</button>
              <button className="primary" onClick={validateDir}>校验并下一步</button>
            </div>
          </div>
        )}

        {step === 3 && (
          <div>
            {probing ? (
              <p>正在探测设备与 ffprobe...</p>
            ) : probe ? (
              <div>
                <div className="row" style={{ marginBottom: 10 }}>
                  <span className={`tag ${probe.ffprobe_found ? 'ok' : 'warn'}`}>
                    {probe.ffprobe_found ? 'ffprobe：已就绪' : 'ffprobe：未找到'}
                  </span>
                </div>
                <div className="table-scroll">
                  <table>
                    <thead>
                      <tr>
                        <th className="col-nowrap">后端</th>
                        <th className="col-nowrap">设备节点</th>
                        <th className="col-nowrap">状态</th>
                        <th className="col-wide">说明</th>
                      </tr>
                    </thead>
                    <tbody>
                      {(probe.hardware_results || []).map((h: any) => (
                        <tr key={h.backend}>
                          <td data-label="后端" className="col-nowrap"><strong>{h.backend}</strong></td>
                          <td data-label="设备节点" className="col-nowrap"><code>{h.device_path || '-'}</code></td>
                          <td data-label="状态" className="col-nowrap">
                            <span className={`tag ${h.usable_v02 ? 'ok' : 'warn'}`}>
                              {h.usable_v02 ? '实测可用' : h.detected ? '检测到节点（未就绪）' : '未可用'}
                            </span>
                          </td>
                          <td data-label="说明" className="col-wide">
                            <div>{h.reason}</div>
                            {h.test_output_excerpt && (
                              <details style={{ marginTop: 4 }}>
                                <summary className="muted" style={{ cursor: 'pointer', fontSize: 12 }}>查看诊断日志</summary>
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
              <button onClick={() => setStep(2)}>上一步</button>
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
                  onClick={() => setStep(4)}
                >
                  {probing || !probeDone ? '探测中...' : '下一步'}
                </button>
              </div>
            </div>
          </div>
        )}

        {step === 4 && (
          <div>
            <div className="inset-panel">
              <div>服务器地址：<code>{window.location.origin}</code></div>
              <div>管理员账号：<code>{username}</code></div>
              {getBoundDirs().length > 0 && (
                <div>
                  初始媒体库：<code>{libraryName.trim() || '电影'}</code>（
                  {libraryType === 'series' ? '剧集' : libraryType === 'other' ? '其他视频' : '电影'}）
                </div>
              )}
              <div>绑定媒体目录：<code>{getBoundDirs().length > 0 ? getBoundDirs().join('、') : '（稍后配置）'}</code></div>
            </div>
            <div className="row" style={{ marginTop: 16, justifyContent: 'space-between' }}>
              <button onClick={() => setStep(3)}>上一步</button>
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
