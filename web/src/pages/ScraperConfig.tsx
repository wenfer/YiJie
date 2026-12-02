import React, { useEffect, useState } from 'react'
import { api } from '../lib/api'

export default function ScraperConfig() {
  const [loading, setLoading] = useState(true)
  const [saving, setSaving] = useState(false)
  const [testing, setTesting] = useState<'' | 'tmdb' | 'douban'>('')
  const [err, setErr] = useState('')
  const [msg, setMsg] = useState('')

  const [primaryProvider, setPrimaryProvider] = useState('tmdb')
  const [fallbackEnabled, setFallbackEnabled] = useState(true)
  const [langsText, setLangsText] = useState('zh-CN, en-US')

  const [enableTmdb, setEnableTmdb] = useState(true)
  const [hasTmdbKey, setHasTmdbKey] = useState(false)
  const [tmdbKey, setTmdbKey] = useState('')
  const [tmdbBaseUrl, setTmdbBaseUrl] = useState('')
  const [tmdbImgBaseUrl, setTmdbImgBaseUrl] = useState('')

  const [enableDouban, setEnableDouban] = useState(true)
  const [hasDoubanCookie, setHasDoubanCookie] = useState(false)
  const [doubanCookie, setDoubanCookie] = useState('')
  const [doubanBaseUrl, setDoubanBaseUrl] = useState('')

  const [testQuery, setTestQuery] = useState('盗梦空间')
  const [testResult, setTestResult] = useState<any>(null)

  const load = async () => {
    setLoading(true)
    try {
      const s = await api('/api/v1/system/settings')
      setPrimaryProvider(s.scrape_primary_provider || 'tmdb')
      setFallbackEnabled(s.scrape_fallback_enabled !== false)
      setLangsText(
        Array.isArray(s.metadata_languages) && s.metadata_languages.length > 0
          ? s.metadata_languages.join(', ')
          : 'zh-CN, en-US'
      )
      setEnableTmdb(s.enable_tmdb !== false)
      setHasTmdbKey(Boolean(s.has_tmdb_api_key))
      setTmdbKey(s.tmdb_api_key_masked || '')
      setTmdbBaseUrl(s.tmdb_base_url || '')
      setTmdbImgBaseUrl(s.tmdb_image_base_url || '')

      setEnableDouban(s.enable_douban !== false)
      setHasDoubanCookie(Boolean(s.has_douban_cookie))
      setDoubanCookie(s.douban_cookie_masked || '')
      setDoubanBaseUrl(s.douban_base_url || '')
      setErr('')
    } catch (e: any) {
      setErr(e.message)
    } finally {
      setLoading(false)
    }
  }

  useEffect(() => { load() }, [])

  const save = async (e: React.FormEvent) => {
    e.preventDefault()
    setSaving(true); setErr(''); setMsg('')
    try {
      const langs = langsText
        .split(/[,，\n]/)
        .map((x) => x.trim())
        .filter(Boolean)
      await api('/api/v1/system/settings', {
        method: 'PUT',
        body: JSON.stringify({
          scrape_primary_provider: primaryProvider,
          scrape_fallback_enabled: fallbackEnabled,
          metadata_languages: langs.length > 0 ? langs : ['zh-CN', 'en-US'],
          enable_tmdb: enableTmdb,
          tmdb_api_key: tmdbKey,
          tmdb_base_url: tmdbBaseUrl,
          tmdb_image_base_url: tmdbImgBaseUrl,
          enable_douban: enableDouban,
          douban_cookie: doubanCookie,
          douban_base_url: doubanBaseUrl,
        }),
      })
      setMsg('刮削配置已保存')
      load()
    } catch (e: any) {
      setErr(e.message)
    } finally {
      setSaving(false)
    }
  }

  const testSource = async (provider: 'tmdb' | 'douban') => {
    setTesting(provider); setErr(''); setMsg(''); setTestResult(null)
    try {
      const r = await api('/api/v1/scrape/test', {
        method: 'POST',
        body: JSON.stringify({
          provider,
          query: testQuery.trim() || '盗梦空间',
          tmdb_api_key: tmdbKey,
          tmdb_base_url: tmdbBaseUrl,
          douban_cookie: doubanCookie,
          douban_base_url: doubanBaseUrl,
        }),
      })
      setTestResult(r)
      setMsg(
        `${provider === 'tmdb' ? 'TMDB' : '豆瓣'} 连通性正常（耗时 ${r.latency_ms} ms，命中 ${r.count} 条${
          r.sample_title ? `：${r.sample_title}` : ''
        }）`
      )
    } catch (e: any) {
      setErr(`${provider === 'tmdb' ? 'TMDB' : '豆瓣'} 测试失败：${e.message}`)
    } finally {
      setTesting('')
    }
  }

  if (loading) {
    return <div className="card">正在加载刮削配置...</div>
  }

  const enabledList = [enableTmdb && 'TMDB', enableDouban && '豆瓣'].filter(Boolean)

  return (
    <div>
      <div className="page-header">
        <div>
          <h1 style={{ margin: 0 }}>刮削配置</h1>
          <p className="page-subtitle">
            集中管理元数据源优先级、TMDB 密钥与反代地址、豆瓣数据源与 Cookie 凭据，并支持实时连通性验证。
          </p>
        </div>
        <button type="button" onClick={load} disabled={loading}>重新加载</button>
      </div>

      {err && <div className="alert err">{err}</div>}
      {msg && <div className="alert ok">{msg}</div>}

      <div className="card">
        <div className="card-header">
          <div>
            <h2>元数据源与刮削策略</h2>
            <div className="muted">自动刮削优先读取本地 NFO；无 NFO 时按此处配置的主源与回退顺序匹配远程元数据</div>
          </div>
          <div className="row">
            <input
              value={testQuery}
              onChange={(e) => setTestQuery(e.target.value)}
              placeholder="测试片名（如 盗梦空间）"
              style={{ maxWidth: 200 }}
            />
          </div>
        </div>

        <form onSubmit={save}>
          <div className="config-sections">
            {/* 1. 刮削策略与语言 */}
            <section className="config-group">
              <div className="config-group-header">
                <h3 className="config-group-title">刮削策略与语言</h3>
                <p className="config-group-desc">决定默认优先数据源与多源回退机制</p>
              </div>
              <div className="config-fields">
                <label>
                  主刮削源
                  <select value={primaryProvider} onChange={(e) => setPrimaryProvider(e.target.value)}>
                    <option value="tmdb">TMDB 优先（信息最完整）</option>
                    <option value="douban">豆瓣优先（中文影视匹配更佳）</option>
                  </select>
                </label>

                <label>
                  元数据语言偏好
                  <input
                    value={langsText}
                    onChange={(e) => setLangsText(e.target.value)}
                    placeholder="zh-CN, en-US"
                  />
                  <span className="field-hint">逗号分隔，TMDB 按顺序抓取中文与英文补全字段</span>
                </label>

                <label className="toggle-card">
                  <div>
                    <div className="toggle-card-title">多源自动回退</div>
                    <div className="toggle-card-desc">主源无结果或 Key 未配置时自动尝试备用已启用源</div>
                  </div>
                  <input
                    type="checkbox"
                    className="switch-input"
                    checked={fallbackEnabled}
                    onChange={(e) => setFallbackEnabled(e.target.checked)}
                  />
                </label>
              </div>
            </section>

            {/* 2. TMDB 配置 */}
            <section className="config-group">
              <div className="config-group-header" style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 8 }}>
                <div>
                  <h3 className="config-group-title">TMDB 元数据源</h3>
                  <p className="config-group-desc">支持官方 API 与自定义反向代理</p>
                </div>
                <span className={`tag ${hasTmdbKey ? 'ok' : 'warn'}`}>
                  {hasTmdbKey ? 'Key 已配置' : '未配置 Key'}
                </span>
              </div>
              <div className="config-fields">
                <label className="toggle-card">
                  <div>
                    <div className="toggle-card-title">启用 TMDB</div>
                    <div className="toggle-card-desc">用于电影、剧集及分集结构化元数据抓取</div>
                  </div>
                  <input
                    type="checkbox"
                    className="switch-input"
                    checked={enableTmdb}
                    onChange={(e) => setEnableTmdb(e.target.checked)}
                  />
                </label>

                <label>
                  TMDB API Key (v3)
                  <input
                    type="password"
                    value={tmdbKey}
                    onChange={(e) => setTmdbKey(e.target.value)}
                    placeholder="填入个人 TMDB API Key"
                  />
                </label>

                <label>
                  API 代理地址（可选）
                  <input
                    value={tmdbBaseUrl}
                    onChange={(e) => setTmdbBaseUrl(e.target.value)}
                    placeholder="默认 https://api.themoviedb.org/3"
                  />
                </label>

                <label>
                  图片 CDN 地址（可选）
                  <input
                    value={tmdbImgBaseUrl}
                    onChange={(e) => setTmdbImgBaseUrl(e.target.value)}
                    placeholder="默认 https://image.tmdb.org/t/p/w500"
                  />
                </label>

                <div>
                  <button
                    type="button"
                    onClick={() => testSource('tmdb')}
                    disabled={testing !== ''}
                    style={{ width: '100%' }}
                  >
                    {testing === 'tmdb' ? '正在测试 TMDB...' : '测试 TMDB 连通性'}
                  </button>
                </div>
              </div>
            </section>

            {/* 3. 豆瓣（Douban）配置 */}
            <section className="config-group">
              <div className="config-group-header" style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 8 }}>
                <div>
                  <h3 className="config-group-title">豆瓣（Douban）元数据源</h3>
                  <p className="config-group-desc">免 API Key 接入，适合中文片名与评分抓取</p>
                </div>
                <span className={`tag ${enableDouban ? 'ok' : 'warn'}`}>
                  {hasDoubanCookie ? 'Cookie 已配置' : (enableDouban ? '免密就绪' : '已停用')}
                </span>
              </div>
              <div className="config-fields">
                <label className="toggle-card">
                  <div>
                    <div className="toggle-card-title">启用豆瓣刮削</div>
                    <div className="toggle-card-desc">内置 Rexxar 移动端接口与 subject_suggest 联想兜底</div>
                  </div>
                  <input
                    type="checkbox"
                    className="switch-input"
                    checked={enableDouban}
                    onChange={(e) => setEnableDouban(e.target.checked)}
                  />
                </label>

                <label>
                  豆瓣 Cookie（可选）
                  <input
                    type="password"
                    value={doubanCookie}
                    onChange={(e) => setDoubanCookie(e.target.value)}
                    placeholder="可选：填入 dbcl2=...; bid=... 降低频控"
                  />
                  <span className="field-hint">遇到 403/418 频控拦截时补充浏览器 Cookie 可提升稳定性</span>
                </label>

                <label>
                  豆瓣接口地址（可选）
                  <input
                    value={doubanBaseUrl}
                    onChange={(e) => setDoubanBaseUrl(e.target.value)}
                    placeholder="默认 https://m.douban.com/rexxar/api/v2"
                  />
                </label>

                <div style={{ marginTop: 'auto' }}>
                  <button
                    type="button"
                    onClick={() => testSource('douban')}
                    disabled={testing !== ''}
                    style={{ width: '100%' }}
                  >
                    {testing === 'douban' ? '正在测试豆瓣...' : '测试豆瓣连通性'}
                  </button>
                </div>
              </div>
            </section>
          </div>

          <div className="form-footer">
            <div className="muted">
              当前策略：{primaryProvider === 'douban' ? '豆瓣优先' : 'TMDB 优先'}
              {fallbackEnabled ? '（自动回退）' : '（不回退）'}
              {' · '}已启用：{enabledList.length ? enabledList.join(' / ') : '无'}
            </div>
            <button type="submit" className="primary" disabled={saving}>
              {saving ? '保存中...' : '保存刮削配置'}
            </button>
          </div>
        </form>
      </div>

      {testResult && (
        <div className="card">
          <div className="card-header">
            <h2>连通性测试结果</h2>
            <button type="button" onClick={() => setTestResult(null)}>关闭</button>
          </div>
          <div className="tag-group">
            <span className="tag ok">源：{testResult.provider === 'douban' ? '豆瓣' : 'TMDB'}</span>
            <span className="tag">耗时：{testResult.latency_ms} ms</span>
            <span className="tag">返回候选：{testResult.count} 条</span>
            {testResult.sample_title && (
              <span className="tag">首条匹配：{testResult.sample_title} ({testResult.sample_id})</span>
            )}
          </div>
        </div>
      )}
    </div>
  )
}
