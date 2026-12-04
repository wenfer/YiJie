import React, { useEffect, useState } from 'react'
import { api } from '../lib/api'
import { useToast } from '../hooks/useToast'

export default function ScraperConfig() {
  const [loading, setLoading] = useState(true)
  const [saving, setSaving] = useState(false)
  const [testing, setTesting] = useState<'' | 'tmdb' | 'douban'>('')
  const [err, setErr] = useState('')

  const [primaryProvider, setPrimaryProvider] = useState('tmdb')
  const [fallbackEnabled, setFallbackEnabled] = useState(true)
  const [langsText, setLangsText] = useState('zh-CN, en-US')
  const [proxyUrl, setProxyUrl] = useState('')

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
  const toast = useToast()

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
      setProxyUrl(s.scrape_proxy_url || '')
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
    setSaving(true)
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
          scrape_proxy_url: proxyUrl,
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
      toast.ok('刮削配置已保存')
      load()
    } catch (e: any) {
      toast.err(e.message)
    } finally {
      setSaving(false)
    }
  }

  const testSource = async (provider: 'tmdb' | 'douban') => {
    setTesting(provider)
    try {
      const r = await api('/api/v1/scrape/test', {
        method: 'POST',
        body: JSON.stringify({
          provider,
          query: testQuery.trim() || '盗梦空间',
          scrape_proxy_url: proxyUrl,
          tmdb_api_key: tmdbKey,
          tmdb_base_url: tmdbBaseUrl,
          douban_cookie: doubanCookie,
          douban_base_url: doubanBaseUrl,
        }),
      })
      toast.ok(
        `${provider === 'tmdb' ? 'TMDB' : '豆瓣'} 连通正常（${r.latency_ms} ms，命中 ${r.count} 条${
          r.sample_title ? `：${r.sample_title}` : ''
        }）`
      )
    } catch (e: any) {
      toast.err(`${provider === 'tmdb' ? 'TMDB' : '豆瓣'} 测试失败：${e.message}`)
    } finally {
      setTesting('')
    }
  }

  if (loading) {
    return <div className="card">正在加载刮削配置...</div>
  }

  return (
    <div>
      <div className="page-header">
        <div>
          <h1 style={{ margin: 0 }}>刮削配置</h1>
          <p className="page-subtitle">配置元数据源优先级、TMDB 与豆瓣凭据及连通性测试。</p>
        </div>
      </div>

      {err && <div className="alert err">{err}</div>}

      <div className="card">
        <form onSubmit={save}>
          <div className="config-sections">
            <section className="config-group">
              <div className="config-group-header">
                <h3 className="config-group-title">策略与语言</h3>
              </div>
              <div className="config-fields">
                <label>
                  主刮削源
                  <select value={primaryProvider} onChange={(e) => setPrimaryProvider(e.target.value)}>
                    <option value="tmdb">TMDB 优先</option>
                    <option value="douban">豆瓣优先</option>
                  </select>
                </label>

                <label>
                  元数据语言偏好
                  <input
                    value={langsText}
                    onChange={(e) => setLangsText(e.target.value)}
                    placeholder="zh-CN, en-US"
                  />
                  <span className="field-hint">逗号分隔，按优先级依次抓取</span>
                </label>

                <label>
                  网络代理（可选）
                  <input
                    value={proxyUrl}
                    onChange={(e) => setProxyUrl(e.target.value)}
                    placeholder="http://127.0.0.1:7890 或 socks5://127.0.0.1:1080"
                  />
                  <span className="field-hint">支持 HTTP / SOCKS5 代理，留空则直连或沿用环境变量</span>
                </label>

                <label className="toggle-card">
                  <div>
                    <div className="toggle-card-title">多源自动回退</div>
                    <div className="toggle-card-desc">主源无结果时尝试备用已启用源</div>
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

            <section className="config-group">
              <div className="config-group-header" style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 8 }}>
                <h3 className="config-group-title">TMDB</h3>
                <span className={`tag ${hasTmdbKey ? 'ok' : 'warn'}`}>
                  {hasTmdbKey ? '已配置 Key' : '未配置 Key'}
                </span>
              </div>
              <div className="config-fields">
                <label>
                  网络代理（可选）
                  <input
                    value={proxyUrl}
                    onChange={(e) => setProxyUrl(e.target.value)}
                    placeholder="http://127.0.0.1:7890 或 socks5://127.0.0.1:1080"
                  />
                  <span className="field-hint">支持 HTTP / SOCKS5 代理，留空则直连或沿用环境变量</span>
                </label>

                <label className="toggle-card">
                  <div>
                    <div className="toggle-card-title">启用 TMDB</div>
                  </div>
                  <input
                    type="checkbox"
                    className="switch-input"
                    checked={enableTmdb}
                    onChange={(e) => setEnableTmdb(e.target.checked)}
                  />
                </label>

                <label>
                  API Key (v3)
                  <input
                    type="password"
                    value={tmdbKey}
                    onChange={(e) => setTmdbKey(e.target.value)}
                    placeholder="填入 TMDB API Key"
                  />
                </label>

                <label>
                  API 代理地址（可选）
                  <input
                    value={tmdbBaseUrl}
                    onChange={(e) => setTmdbBaseUrl(e.target.value)}
                    placeholder="https://api.themoviedb.org/3"
                  />
                </label>

                <label>
                  图片 CDN 地址（可选）
                  <input
                    value={tmdbImgBaseUrl}
                    onChange={(e) => setTmdbImgBaseUrl(e.target.value)}
                    placeholder="https://image.tmdb.org/t/p/w500"
                  />
                </label>
              </div>
            </section>

            <section className="config-group">
              <div className="config-group-header" style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 8 }}>
                <h3 className="config-group-title">豆瓣（Douban）</h3>
                <span className={`tag ${enableDouban ? 'ok' : 'warn'}`}>
                  {hasDoubanCookie ? '已配置 Cookie' : (enableDouban ? '免密就绪' : '已停用')}
                </span>
              </div>
              <div className="config-fields">
                <label>
                  网络代理（可选）
                  <input
                    value={proxyUrl}
                    onChange={(e) => setProxyUrl(e.target.value)}
                    placeholder="http://127.0.0.1:7890 或 socks5://127.0.0.1:1080"
                  />
                  <span className="field-hint">支持 HTTP / SOCKS5 代理，留空则直连或沿用环境变量</span>
                </label>

                <label className="toggle-card">
                  <div>
                    <div className="toggle-card-title">启用豆瓣刮削</div>
                  </div>
                  <input
                    type="checkbox"
                    className="switch-input"
                    checked={enableDouban}
                    onChange={(e) => setEnableDouban(e.target.checked)}
                  />
                </label>

                <label>
                  Cookie（可选）
                  <input
                    type="password"
                    value={doubanCookie}
                    onChange={(e) => setDoubanCookie(e.target.value)}
                    placeholder="dbcl2=...; bid=..."
                  />
                  <span className="field-hint">遇到 403/418 频控时可补充浏览器 Cookie</span>
                </label>

                <label>
                  接口地址（可选）
                  <input
                    value={doubanBaseUrl}
                    onChange={(e) => setDoubanBaseUrl(e.target.value)}
                    placeholder="https://m.douban.com/rexxar/api/v2"
                  />
                </label>
              </div>
            </section>
          </div>

          <div className="form-footer" style={{ flexWrap: 'wrap', gap: 10 }}>
            <div className="row" style={{ gap: 8 }}>
              <input
                value={testQuery}
                onChange={(e) => setTestQuery(e.target.value)}
                placeholder="测试片名"
                style={{ width: 160 }}
              />
              <button type="button" onClick={() => testSource('tmdb')} disabled={testing !== ''}>
                {testing === 'tmdb' ? '测试中...' : '测试 TMDB'}
              </button>
              <button type="button" onClick={() => testSource('douban')} disabled={testing !== ''}>
                {testing === 'douban' ? '测试中...' : '测试豆瓣'}
              </button>
            </div>
            <button type="submit" className="primary" disabled={saving}>
              {saving ? '保存中...' : '保存配置'}
            </button>
          </div>
        </form>
      </div>
    </div>
  )
}
