import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { isAbortError, listCinemaLiveChannels, type CinemaLiveChannel } from '../lib/api'
import { hasUserPerm, type AdminUserInfo, type NavKey } from '../layout/nav'
import {
  IconExitFullscreen,
  IconFullscreen,
  IconPause,
  IconPlayTriangle,
  IconSidebarToggle,
  IconTV,
  IconVolume,
  IconVolumeMute
} from '../components/icons'
import { SkeletonCard } from '../components/Skeleton'
import './live-tv-watch.css'

interface LiveTVWatchPageProps {
  currentUser?: AdminUserInfo | null
  onNavigate?: (key: NavKey) => void
}

const VOL_STORAGE_KEY = 'yijie_livetv_volume'

function loadSavedVolume(): number {
  try {
    const raw = window.localStorage.getItem(VOL_STORAGE_KEY)
    const parsed = raw ? parseFloat(raw) : NaN
    if (Number.isFinite(parsed) && parsed >= 0 && parsed <= 1) return parsed
  } catch {
    // ignore storage errors
  }
  return 0.85
}

export default function LiveTVWatchPage({ currentUser, onNavigate }: LiveTVWatchPageProps) {
  const [channels, setChannels] = useState<CinemaLiveChannel[]>([])
  const [groups, setGroups] = useState<string[]>([])
  const [selectedGroup, setSelectedGroup] = useState('')
  const [searchInput, setSearchInput] = useState('')
  const [loading, setLoading] = useState(true)
  const [loadErr, setLoadErr] = useState('')

  const [activeChannelId, setActiveChannelId] = useState('')
  const [reloadNonce, setReloadNonce] = useState(0)
  const [buffering, setBuffering] = useState(false)
  const [streamErr, setStreamErr] = useState('')
  const [paused, setPaused] = useState(true)
  const [muted, setMuted] = useState(false)
  const [volume, setVolume] = useState<number>(loadSavedVolume)
  const [isFullscreen, setIsFullscreen] = useState(false)
  const [drawerCollapsed, setDrawerCollapsed] = useState(false)
  const [brokenLogos, setBrokenLogos] = useState<Record<string, boolean>>({})

  const stageRef = useRef<HTMLDivElement | null>(null)
  const videoRef = useRef<HTMLVideoElement | null>(null)
  const hlsRef = useRef<any>(null)
  const volumeRef = useRef<HTMLInputElement | null>(null)

  const canManageLiveTV = hasUserPerm(currentUser, 'admin.livetv')

  const destroyHls = useCallback(() => {
    const inst = hlsRef.current
    if (inst) {
      try {
        inst.destroy()
      } catch {
        // ignore hls destroy error
      }
      hlsRef.current = null
    }
  }, [])

  const fetchChannels = useCallback(async (signal?: AbortSignal) => {
    setLoading(true)
    setLoadErr('')
    try {
      const res = await listCinemaLiveChannels({ limit: 500 }, signal)
      if (signal?.aborted) return
      setChannels(res.items)
      setGroups(res.groups)
      setActiveChannelId((prev) => {
        if (prev && res.items.some((c) => c.id === prev)) return prev
        return res.items[0]?.id || ''
      })
    } catch (e: any) {
      if (isAbortError(e)) return
      setLoadErr(e?.message || '加载频道列表失败')
    } finally {
      if (!signal?.aborted) setLoading(false)
    }
  }, [])

  useEffect(() => {
    const controller = new AbortController()
    void fetchChannels(controller.signal)
    return () => controller.abort()
  }, [fetchChannels])

  const filteredChannels = useMemo(() => {
    const q = searchInput.trim().toLowerCase()
    return channels.filter((ch) => {
      if (selectedGroup && ch.group_title !== selectedGroup) return false
      if (!q) return true
      const nameMatch = ch.name.toLowerCase().includes(q)
      const groupMatch = (ch.group_title || '').toLowerCase().includes(q)
      const numMatch = ch.channel_number != null && String(ch.channel_number).includes(q)
      return nameMatch || groupMatch || numMatch
    })
  }, [channels, selectedGroup, searchInput])

  const activeChannel = useMemo(
    () => channels.find((c) => c.id === activeChannelId) || null,
    [channels, activeChannelId]
  )

  // Sync volume slider CSS custom properties for filled track
  useEffect(() => {
    const el = volumeRef.current
    if (!el) return
    el.style.setProperty('--attr-min', '0')
    el.style.setProperty('--attr-max', '1')
    el.style.setProperty('--control-value', String(muted ? 0 : volume))
  }, [muted, volume, activeChannel?.id])

  // Sync volume & mute to video element
  useEffect(() => {
    const v = videoRef.current
    if (!v) return
    v.volume = volume
    v.muted = muted
    try {
      window.localStorage.setItem(VOL_STORAGE_KEY, String(volume))
    } catch {
      // ignore storage errors
    }
  }, [volume, muted])

  // Track fullscreen changes
  useEffect(() => {
    const onFsChange = () => {
      setIsFullscreen(Boolean(document.fullscreenElement))
    }
    document.addEventListener('fullscreenchange', onFsChange)
    return () => document.removeEventListener('fullscreenchange', onFsChange)
  }, [])

  // Attach live stream with hls.js + automatic native <video> fallback
  useEffect(() => {
    const video = videoRef.current
    if (!video || !activeChannel) {
      destroyHls()
      return
    }

    let cancelled = false
    let netRetries = 0
    let mediaRetries = 0
    let fellBackToNative = false

    const stopVideo = () => {
      try {
        video.pause()
        video.removeAttribute('src')
        video.load()
      } catch {
        // ignore cleanup error
      }
    }

    destroyHls()
    stopVideo()
    setStreamErr('')
    setBuffering(true)

    const streamUrl = activeChannel.stream_url

    const attachNative = () => {
      if (cancelled) return
      fellBackToNative = true
      destroyHls()
      video.src = streamUrl
      video.load()
      void video.play().catch(() => {
        if (!cancelled) setBuffering(false)
      })
    }

    const onPlaying = () => {
      if (cancelled) return
      setBuffering(false)
      setStreamErr('')
      setPaused(false)
    }
    const onPause = () => {
      if (!cancelled) setPaused(true)
    }
    const onWaiting = () => {
      if (!cancelled) setBuffering(true)
    }
    const onCanPlay = () => {
      if (!cancelled) setBuffering(false)
    }
    const onNativeError = () => {
      if (cancelled) return
      // Only report native error when not actively managed by Hls.js
      if (!hlsRef.current) {
        setBuffering(false)
        setStreamErr('当前频道无法播放，请重试或切换频道')
      }
    }

    video.addEventListener('playing', onPlaying)
    video.addEventListener('pause', onPause)
    video.addEventListener('waiting', onWaiting)
    video.addEventListener('canplay', onCanPlay)
    video.addEventListener('error', onNativeError)

    import('hls.js')
      .then(({ default: Hls }) => {
        if (cancelled || !videoRef.current) return
        if (Hls.isSupported()) {
          const hls = new Hls({
            enableWorker: true,
            lowLatencyMode: true,
            backBufferLength: 30,
            xhrSetup: (xhr: XMLHttpRequest) => {
              xhr.withCredentials = true
            }
          })
          hlsRef.current = hls

          hls.on(Hls.Events.MANIFEST_PARSED, () => {
            if (cancelled) return
            video.volume = volume
            video.muted = muted
            void video.play().catch(() => {
              if (!cancelled) setBuffering(false)
            })
          })

          hls.on(Hls.Events.ERROR, (_evt: any, data: any) => {
            if (cancelled || !data?.fatal) return
            // Non-HLS direct stream (e.g., MP4/WebM/TS) causes manifest parse error -> fall back to native <video>
            if (
              !fellBackToNative &&
              (data.details === Hls.ErrorDetails.MANIFEST_PARSING_ERROR ||
                data.details === Hls.ErrorDetails.MANIFEST_INCOMPATIBLE_CODECS_ERROR)
            ) {
              attachNative()
              return
            }
            if (data.type === Hls.ErrorTypes.NETWORK_ERROR && netRetries < 1) {
              netRetries++
              hls.startLoad()
              return
            }
            if (data.type === Hls.ErrorTypes.MEDIA_ERROR && mediaRetries < 1) {
              mediaRetries++
              hls.recoverMediaError()
              return
            }
            destroyHls()
            setBuffering(false)
            setStreamErr('播放中断或格式不支持，请重试')
          })

          hls.loadSource(streamUrl)
          hls.attachMedia(video)
        } else {
          attachNative()
        }
      })
      .catch(() => {
        attachNative()
      })

    return () => {
      cancelled = true
      video.removeEventListener('playing', onPlaying)
      video.removeEventListener('pause', onPause)
      video.removeEventListener('waiting', onWaiting)
      video.removeEventListener('canplay', onCanPlay)
      video.removeEventListener('error', onNativeError)
      destroyHls()
      stopVideo()
    }
    // Intentionally only re-attach when channel or explicit reloadNonce changes (not on volume/mute changes)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [activeChannel?.id, activeChannel?.stream_url, reloadNonce, destroyHls])

  const togglePlay = useCallback(() => {
    const v = videoRef.current
    if (!v) return
    if (v.paused) {
      void v.play().catch(() => {
        setStreamErr('浏览器阻止了自动播放，请再次点击播放')
      })
    } else {
      v.pause()
    }
  }, [])

  const toggleFullscreen = useCallback(async () => {
    const el = stageRef.current
    if (!el) return
    try {
      if (document.fullscreenElement) {
        await document.exitFullscreen()
      } else {
        await el.requestFullscreen()
      }
    } catch {
      // ignore fullscreen denial
    }
  }, [])

  const selectChannel = useCallback(
    (ch: CinemaLiveChannel) => {
      if (ch.id === activeChannelId) {
        setReloadNonce((n) => n + 1)
      } else {
        setActiveChannelId(ch.id)
      }
    },
    [activeChannelId]
  )

  // Keyboard shortcuts for Live TV viewing: ArrowUp/ArrowDown zap, Space play/pause, M mute, F fullscreen
  useEffect(() => {
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.metaKey || e.ctrlKey || e.altKey) return
      const target = e.target as HTMLElement | null
      if (
        target &&
        (target.tagName === 'INPUT' ||
          target.tagName === 'TEXTAREA' ||
          target.tagName === 'SELECT' ||
          target.isContentEditable)
      ) {
        return
      }
      if (e.key === 'ArrowUp' || e.key === 'ArrowDown') {
        if (filteredChannels.length === 0) return
        e.preventDefault()
        const idx = filteredChannels.findIndex((c) => c.id === activeChannelId)
        const delta = e.key === 'ArrowUp' ? -1 : 1
        const nextIdx =
          idx < 0
            ? 0
            : (idx + delta + filteredChannels.length) % filteredChannels.length
        setActiveChannelId(filteredChannels[nextIdx].id)
      } else if (e.key === ' ' || e.code === 'Space') {
        if (target?.tagName === 'BUTTON') return
        e.preventDefault()
        togglePlay()
      } else if (e.key === 'm' || e.key === 'M') {
        e.preventDefault()
        setMuted((m) => !m)
      } else if (e.key === 'f' || e.key === 'F') {
        e.preventDefault()
        void toggleFullscreen()
      }
    }
    window.addEventListener('keydown', onKeyDown)
    return () => window.removeEventListener('keydown', onKeyDown)
  }, [filteredChannels, activeChannelId, togglePlay, toggleFullscreen])

  if (loading && channels.length === 0) {
    return (
      <div className="cinema-container livetv-watch-page">
        <div className="livetv-head-row">
          <h1 tabIndex={-1} className="livetv-page-title">电视直播</h1>
        </div>
        <SkeletonCard />
      </div>
    )
  }

  if (!loading && loadErr && channels.length === 0) {
    return (
      <div className="cinema-container livetv-watch-page">
        <div className="livetv-head-row">
          <h1 tabIndex={-1} className="livetv-page-title">电视直播</h1>
        </div>
        <div className="livetv-empty-panel">
          <div className="alert err">{loadErr}</div>
          <button type="button" className="primary" onClick={() => fetchChannels()}>
            重试
          </button>
        </div>
      </div>
    )
  }

  if (!loading && channels.length === 0) {
    return (
      <div className="cinema-container livetv-watch-page">
        <div className="livetv-head-row">
          <h1 tabIndex={-1} className="livetv-page-title">电视直播</h1>
        </div>
        <div className="livetv-empty-panel">
          <div className="empty-state">
            <IconTV size={40} />
            <div style={{ marginTop: 8, fontWeight: 600, color: 'var(--c-ink-1, var(--text))' }}>
              暂无直播频道
            </div>
            {canManageLiveTV && onNavigate && (
              <div className="empty-state-actions">
                <button
                  type="button"
                  className="primary"
                  onClick={() => onNavigate('livetv')}
                >
                  前往控制台配置直播源
                </button>
              </div>
            )}
          </div>
        </div>
      </div>
    )
  }

  return (
    <div className="cinema-container livetv-watch-page">
      <div className="livetv-head-row">
        <h1 tabIndex={-1} className="livetv-page-title">电视直播</h1>
        <span className="livetv-kbd-hint">↑ / ↓ 切台 · 空格 播放 · M 静音 · F 全屏</span>
      </div>

      <div className={`livetv-watch-grid${drawerCollapsed ? ' is-drawer-collapsed' : ''}`}>
        {/* 主播放舞台 */}
        <section className="livetv-player-col" aria-label="直播播放器">
          <div ref={stageRef} className="livetv-stage">
            <video
              ref={videoRef}
              className="livetv-video"
              playsInline
              onClick={togglePlay}
            />

            {buffering && !streamErr && (
              <div className="livetv-overlay" role="status" aria-label="正在缓冲直播流">
                <span className="spinner" aria-hidden="true" />
                <span>正在连接…</span>
              </div>
            )}

            {streamErr && (
              <div className="livetv-overlay is-error" role="alert">
                <div className="livetv-overlay-msg">{streamErr}</div>
                <button
                  type="button"
                  className="primary"
                  onClick={() => setReloadNonce((n) => n + 1)}
                >
                  重新加载
                </button>
              </div>
            )}

            {activeChannel && (
              <div className="livetv-stage-badge" aria-hidden="true">
                <span className="livetv-live-dot" />
                <span>LIVE</span>
              </div>
            )}
          </div>

          <div className="livetv-controlbar">
            <div className="livetv-now-playing">
              <div className="livetv-now-title-row">
                <span className="livetv-live-pill">
                  <span className="livetv-live-dot" aria-hidden="true" />
                  LIVE
                </span>
                {activeChannel?.channel_number ? (
                  <span className="livetv-ch-num">
                    {String(activeChannel.channel_number).padStart(2, '0')}
                  </span>
                ) : null}
                <strong className="livetv-now-name">
                  {activeChannel ? activeChannel.name : '请选择频道'}
                </strong>
                {activeChannel?.group_title && (
                  <span className="livetv-now-group">{activeChannel.group_title}</span>
                )}
              </div>
            </div>

            <div className="livetv-controls">
              <div className="livetv-controls-left">
                <button
                  type="button"
                  className="livetv-icon-btn"
                  aria-label={paused ? '播放' : '暂停'}
                  title={paused ? '播放' : '暂停'}
                  disabled={!activeChannel}
                  onClick={togglePlay}
                >
                  {paused ? <IconPlayTriangle size={18} /> : <IconPause size={18} />}
                </button>

                <div className="livetv-volume-group">
                  <button
                    type="button"
                    className="livetv-icon-btn"
                    aria-label={muted || volume === 0 ? '取消静音' : '静音'}
                    title={muted || volume === 0 ? '取消静音' : '静音'}
                    onClick={() => setMuted((m) => !m)}
                  >
                    {muted || volume === 0 ? <IconVolumeMute size={18} /> : <IconVolume size={18} />}
                  </button>
                  <input
                    ref={volumeRef}
                    type="range"
                    className="livetv-volume-slider"
                    aria-label="音量"
                    aria-valuetext={`${Math.round((muted ? 0 : volume) * 100)}%`}
                    min={0}
                    max={1}
                    step={0.05}
                    value={muted ? 0 : volume}
                    onChange={(e) => {
                      const next = parseFloat(e.target.value)
                      setVolume(next)
                      setMuted(next === 0)
                    }}
                  />
                </div>
              </div>

              <div className="livetv-controls-right">
                <button
                  type="button"
                  className="livetv-text-btn"
                  disabled={!activeChannel}
                  onClick={() => setReloadNonce((n) => n + 1)}
                >
                  重新加载
                </button>
                <button
                  type="button"
                  className="livetv-text-btn livetv-drawer-toggle"
                  aria-expanded={!drawerCollapsed}
                  onClick={() => setDrawerCollapsed((c) => !c)}
                >
                  <IconSidebarToggle size={15} />
                  <span>{drawerCollapsed ? '展开频道列表' : '收起频道列表'}</span>
                </button>
                <button
                  type="button"
                  className="livetv-icon-btn"
                  aria-label={isFullscreen ? '退出全屏' : '全屏'}
                  title={isFullscreen ? '退出全屏' : '全屏'}
                  onClick={toggleFullscreen}
                >
                  {isFullscreen ? <IconExitFullscreen size={18} /> : <IconFullscreen size={18} />}
                </button>
              </div>
            </div>
          </div>
        </section>

        {/* 频道目录 */}
        {!drawerCollapsed && (
          <aside className="livetv-directory" aria-label="频道列表">
            <div className="livetv-dir-head">
              <h2>频道列表</h2>
              <span className="livetv-dir-count">
                {filteredChannels.length} / {channels.length}
              </span>
            </div>

            <input
              type="search"
              className="livetv-dir-search"
              value={searchInput}
              onChange={(e) => setSearchInput(e.target.value)}
              placeholder="搜索频道名称或编号"
              aria-label="搜索频道"
            />

            {groups.length > 0 && (
              <div className="livetv-group-pills" role="tablist" aria-label="频道分组">
                <button
                  type="button"
                  role="tab"
                  aria-selected={selectedGroup === ''}
                  className={`livetv-group-pill${selectedGroup === '' ? ' active' : ''}`}
                  onClick={() => setSelectedGroup('')}
                >
                  全部
                </button>
                {groups.map((g) => (
                  <button
                    key={g}
                    type="button"
                    role="tab"
                    aria-selected={selectedGroup === g}
                    className={`livetv-group-pill${selectedGroup === g ? ' active' : ''}`}
                    onClick={() => setSelectedGroup(g)}
                  >
                    {g}
                  </button>
                ))}
              </div>
            )}

            {filteredChannels.length === 0 ? (
              <div className="empty-state" style={{ padding: '24px 12px' }}>
                没有匹配的频道
              </div>
            ) : (
              <div className="livetv-channel-list" role="list">
                {filteredChannels.map((ch) => {
                  const isActive = ch.id === activeChannelId
                  const showLogo = Boolean(ch.logo_url && !brokenLogos[ch.id])
                  return (
                    <button
                      key={ch.id}
                      type="button"
                      role="listitem"
                      className={`livetv-channel-item${isActive ? ' active' : ''}`}
                      aria-current={isActive ? 'true' : undefined}
                      onClick={() => selectChannel(ch)}
                    >
                      <div className="livetv-channel-logo" aria-hidden="true">
                        {showLogo ? (
                          <img
                            src={ch.logo_url}
                            alt=""
                            loading="lazy"
                            onError={() =>
                              setBrokenLogos((prev) => ({ ...prev, [ch.id]: true }))
                            }
                          />
                        ) : (
                          <IconTV size={18} />
                        )}
                      </div>
                      <div className="livetv-channel-meta">
                        <div className="livetv-channel-title">
                          {ch.channel_number ? (
                            <span className="livetv-channel-num">
                              {String(ch.channel_number).padStart(2, '0')}
                            </span>
                          ) : null}
                          <span className="livetv-channel-name">{ch.name}</span>
                        </div>
                        {ch.group_title && (
                          <div className="livetv-channel-group">{ch.group_title}</div>
                        )}
                      </div>
                    </button>
                  )
                })}
              </div>
            )}
          </aside>
        )}
      </div>
    </div>
  )
}
