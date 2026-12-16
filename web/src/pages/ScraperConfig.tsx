import React, { useEffect, useState } from 'react'
import { api, runEnrichmentBatch } from '../lib/api'
import { useToast } from '../hooks/useToast'
import LoadingButton from '../components/LoadingButton'
import { SkeletonCard } from '../components/Skeleton'

export default function ScraperConfig({ embedded = false }: { embedded?: boolean }) {
  const [loading, setLoading] = useState(true)
  const [saving, setSaving] = useState(false)
  const [enriching, setEnriching] = useState(false)
  const [testing, setTesting] = useState<'' | 'tmdb' | 'douban'>('')
  const [err, setErr] = useState('')

  const [primaryProvider, setPrimaryProvider] = useState('tmdb')
  const [fallbackEnabled, setFallbackEnabled] = useState(true)
  const [langsText, setLangsText] = useState('zh-CN, en-US')
  const [proxyUrl, setProxyUrl] = useState('')

  const [enableTmdb, setEnableTmdb] = useState(true)
  const [tmdbKey, setTmdbKey] = useState('')
  const [tmdbBaseUrl, setTmdbBaseUrl] = useState('')
  const [tmdbImgBaseUrl, setTmdbImgBaseUrl] = useState('')

  const [enableDouban, setEnableDouban] = useState(true)
  const [doubanCookie, setDoubanCookie] = useState('')
  const [doubanBaseUrl, setDoubanBaseUrl] = useState('')

  const [testQuery, setTestQuery] = useState('盗梦空间')
  const toast = useToast()

  const load = async () => {
    setLoading(true)
    try {
      const s = await api('/api/v1/scrape/settings')
      setPrimaryProvider(s.scrape_primary_provider || 'tmdb')
      setFallbackEnabled(s.scrape_fallback_enabled !== false)
      setLangsText(
        Array.isArray(s.metadata_languages) && s.metadata_languages.length > 0
          ? s.metadata_languages.join(', ')
          : 'zh-CN, en-US'
      )
      setEnableTmdb(s.enable_tmdb !== false)
      setProxyUrl(s.scrape_proxy_url || '')
      setTmdbKey(s.tmdb_api_key_masked || '')
      setTmdbBaseUrl(s.tmdb_base_url || '')
      setTmdbImgBaseUrl(s.tmdb_image_base_url || '')

      setEnableDouban(s.enable_douban !== false)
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
      await api('/api/v1/scrape/settings', {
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
      toast.ok('刮削设置已保存')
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

  const triggerEnrichment = async () => {
    setEnriching(true)
    try {
      const res = await runEnrichmentBatch()
      const summary = `信息补全完成：成功 ${res.enriched}/${res.processed}（跳过 ${res.skipped}，失败 ${res.failed}）`
      if (res.failed > 0 && res.enriched === 0) {
        toast.err(`信息补全失败：${res.failed}/${res.processed} 项失败（跳过 ${res.skipped}）`)
      } else if (res.failed > 0) {
        toast.show(summary, 'info', 4500)
      } else {
        toast.ok(summary)
      }
    } catch (e: any) {
      toast.err(e?.message || '补全信息失败')
    } finally {
      setEnriching(false)
    }
  }

  if (loading) {
    return embedded ? <SkeletonCard /> : (
      <div>
        <div className="page-header">
          <div>
            <h1 style={{ margin: 0 }}>刮削设置</h1>
          </div>
        </div>
        <SkeletonCard />
      </div>
    )
  }

  return (
    <div>
      {!embedded && (
        <div className="page-header">
          <div>
            <h1 style={{ margin: 0 }}>刮削设置</h1>
          </div>
        </div>
      )}

      {err && <div className="alert err">{err}</div>}

      <div className="card">
        <form onSubmit={save}>
          <div className="config-sections">
            <section className="config-group">
              <div className="config-group-header">
                <h3 className="config-group-title">策略与语言</h3>
              </div>
              <div className="config-fields">
                <label className="toggle-card">
                  <div>
                    <div className="toggle-card-title">主源失败时切换备用源</div>
                  </div>
                  <input
                    type="checkbox"
                    className="switch-input"
                    checked={fallbackEnabled}
                    onChange={(e) => setFallbackEnabled(e.target.checked)}
                  />
                </label>

                <label>
                  主刮削源
                  <select value={primaryProvider} onChange={(e) => setPrimaryProvider(e.target.value)}>
                    <option value="tmdb">TMDB 优先</option>
                    <option value="douban">豆瓣优先</option>
                  </select>
                </label>

                <label>
                  首选语言
                  <input
                    value={langsText}
                    onChange={(e) => setLangsText(e.target.value)}
                    placeholder="如：zh-CN, en-US"
                  />
                </label>

                <label>
                  网络代理
                  <input
                    value={proxyUrl}
                    onChange={(e) => setProxyUrl(e.target.value)}
                    placeholder="http://127.0.0.1:7890 或 socks5://127.0.0.1:1080"
                  />
                </label>
              </div>
            </section>

            <section className="config-group">
              <div className="config-group-header">
                <h3 className="config-group-title">TMDB</h3>
              </div>
              <div className="config-fields">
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
                    placeholder="输入 API Key"
                  />
                </label>

                <label>
                  API 接口地址
                  <input
                    value={tmdbBaseUrl}
                    onChange={(e) => setTmdbBaseUrl(e.target.value)}
                    placeholder="https://api.themoviedb.org/3"
                  />
                </label>

                <label>
                  图片 CDN 地址
                  <input
                    value={tmdbImgBaseUrl}
                    onChange={(e) => setTmdbImgBaseUrl(e.target.value)}
                    placeholder="https://image.tmdb.org/t/p/w500"
                  />
                </label>
              </div>
            </section>

            <section className="config-group">
              <div className="config-group-header">
                <h3 className="config-group-title">豆瓣</h3>
              </div>
              <div className="config-fields">
                <label className="toggle-card">
                  <div>
                    <div className="toggle-card-title">启用豆瓣</div>
                  </div>
                  <input
                    type="checkbox"
                    className="switch-input"
                    checked={enableDouban}
                    onChange={(e) => setEnableDouban(e.target.checked)}
                  />
                </label>

                <label>
                  Cookie
                  <input
                    type="password"
                    value={doubanCookie}
                    onChange={(e) => setDoubanCookie(e.target.value)}
                    placeholder="dbcl2=...; bid=..."
                  />
                </label>

                <label>
                  接口地址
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
                <span className="btn-content">
                  {testing === 'tmdb' && <span className="spinner" aria-hidden="true" />}
                  {testing === 'tmdb' ? '测试中…' : '测试 TMDB'}
                </span>
              </button>
              <button type="button" onClick={() => testSource('douban')} disabled={testing !== ''}>
                <span className="btn-content">
                  {testing === 'douban' && <span className="spinner" aria-hidden="true" />}
                  {testing === 'douban' ? '测试中…' : '测试豆瓣'}
                </span>
              </button>
              <LoadingButton type="button" loading={enriching} loadingText="补全中…" onClick={triggerEnrichment}>
                补全媒体信息
              </LoadingButton>
            </div>
            <button type="submit" className="primary" disabled={saving}>
              <span className="btn-content">
                {saving && <span className="spinner" aria-hidden="true" />}
                {saving ? '保存中…' : '保存配置'}
              </span>
            </button>
          </div>
        </form>
      </div>
    </div>
  )
}
