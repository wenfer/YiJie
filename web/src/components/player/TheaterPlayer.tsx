import React, { useCallback, useEffect, useId, useMemo, useRef, useState } from 'react'
import { api, isAbortError } from '../../lib/api'
import { sortEpisodesDesc } from '../../lib/format'
import type {
  PlayerSessionData,
  PlayerSource,
  PlayerSubtitleTrack,
  PlayerTranscodeStatus
} from './playerTypes'
import {
  canBrowserDirectPlay,
  formatTime,
  loadPlayerPrefs,
  savePlayerPrefs,
  type QualityPref,
  type SubtitleSizePref
} from './playerPrefs'
import { findActiveCues, parseWebVTT, type VttCue } from './vttParser'
import {
  IconAudioTrack,
  IconCheck,
  IconChevronLeft,
  IconEpisodes,
  IconExitFullscreen,
  IconFullscreen,
  IconInfo,
  IconNextTrack,
  IconPause,
  IconPip,
  IconPlayTriangle,
  IconPrevTrack,
  IconSkipBack,
  IconSkipForward,
  IconSubtitles,
  IconVolume,
  IconVolumeMute
} from '../icons'
import './theater-player.css'

interface Props {
  itemId: string
  startFromZero?: boolean
  initialSourceId?: string
  onClose: () => void
  onItemChange?: (nextItemId: string) => void
}

type PopoverKind = 'quality' | 'source' | 'audio' | 'subtitles' | 'speed' | null
type SubMode = 'off' | 'vtt' | 'burn'

const SPEED_OPTIONS = [0.5, 0.75, 1.0, 1.25, 1.5, 2.0]

function appendForceProxyParam(rawUrl: string): string {
  try {
    const base = typeof window !== 'undefined' ? window.location.origin : 'http://localhost'
    const u = new URL(rawUrl, base)
    u.searchParams.set('force_proxy', '1')
    return `${u.pathname}${u.search}${u.hash}`
  } catch {
    return rawUrl.includes('?') ? `${rawUrl}&force_proxy=1` : `${rawUrl}?force_proxy=1`
  }
}

function sourceOriginText(src: PlayerSource): { text: string; isLocal: boolean } {
  const sk = src.source_kind || (src.kind === 'local' ? 'local' : src.kind === 'live' ? 'live' : 'virtual')
  if (sk === 'local') return { text: '本地', isLocal: true }
  if (sk === 'live') return { text: '直播', isLocal: false }
  if (src.provider_id && src.provider_id !== 'virtual' && src.provider_id !== 'http') {
    return { text: `云端 · ${src.provider_id}`, isLocal: false }
  }
  return { text: '云端', isLocal: false }
}

function sourceSpecText(src: PlayerSource): string {
  const rawRes = typeof src.resolution === 'string' ? src.resolution.trim() : ''
  const res =
    rawRes === '2160p'
      ? '4K'
      : rawRes ||
        (src.width >= 3600 || src.height >= 1800
          ? '4K'
          : src.height >= 1440
            ? '1440p'
            : src.width >= 1800 || src.height >= 900
              ? '1080p'
              : src.width >= 1200 || src.height >= 600
                ? '720p'
                : src.height > 0
                  ? `${src.height}p`
                  : '')
  const codec = src.video_codec ? src.video_codec.toUpperCase() : ''
  const parts = [res, src.hdr ? 'HDR' : '', codec].filter(Boolean)
  return parts.join(' ') || src.label || src.container?.toUpperCase() || '默认版本'
}

export default function TheaterPlayer({
  itemId,
  startFromZero = false,
  initialSourceId = '',
  onClose,
  onItemChange
}: Props) {
  const dialogRef = useRef<HTMLDialogElement | null>(null)
  const titleId = useId()
  const closingRef = useRef(false)
  const shellRef = useRef<HTMLDivElement | null>(null)
  const videoRef = useRef<HTMLVideoElement | null>(null)
  const scrubberRef = useRef<HTMLInputElement | null>(null)
  const volumeRef = useRef<HTMLInputElement | null>(null)
  const hlsRef = useRef<any>(null)
  const hideTimerRef = useRef<number | null>(null)
  const seekingRef = useRef(false)
  const seekToRef = useRef<(sec: number) => void>(() => {})
  const desiredTimeRef = useRef(0)
  const displayTimeRef = useRef(0)
  const sessionRef = useRef<PlayerSessionData | null>(null)
  const playMethodRef = useRef<'DirectPlay' | 'Transcode'>('DirectPlay')

  const [prefs, setPrefs] = useState(loadPlayerPrefs)
  const [activeItemId, setActiveItemId] = useState(itemId)
  const [freshStart, setFreshStart] = useState(startFromZero)
  const [session, setSession] = useState<PlayerSessionData | null>(null)
  const [sourceId, setSourceId] = useState(initialSourceId)
  const switchingSourceTimeRef = useRef<number | null>(null)
  const [loading, setLoading] = useState(true)
  const [buffering, setBuffering] = useState(false)
  const [errorMsg, setErrorMsg] = useState('')

  const [quality, setQuality] = useState<QualityPref>(() => loadPlayerPrefs().quality)
  const [audioIndex, setAudioIndex] = useState<number>(-1)
  const [selectedSubId, setSelectedSubId] = useState<string>('')
  const [subMode, setSubMode] = useState<SubMode>('off')
  const [subOffsetSec, setSubOffsetSec] = useState(0)
  const [vttCues, setVttCues] = useState<VttCue[]>([])
  const [autoFallbackHls, setAutoFallbackHls] = useState(false)
  const [forceProxyRetry, setForceProxyRetry] = useState(false)

  const [hlsStartOffsetSec, setHlsStartOffsetSec] = useState(0)
  const [hlsStartTicks, setHlsStartTicks] = useState(0)
  const [hlsBackend, setHlsBackend] = useState('')
  const [paused, setPaused] = useState(true)
  const [currentTime, setCurrentTime] = useState(0)
  const [scrubPreviewSec, setScrubPreviewSec] = useState<number | null>(null)
  const [duration, setDuration] = useState(0)
  const [bufferedEnd, setBufferedEnd] = useState(0)

  const [controlsVisible, setControlsVisible] = useState(true)
  const [activePopover, setActivePopover] = useState<PopoverKind>(null)
  const [episodesOpen, setEpisodesOpen] = useState(false)
  const [selectedSeason, setSelectedSeason] = useState<number>(1)
  const [statsOpen, setStatsOpen] = useState(false)
  const [transcodeStats, setTranscodeStats] = useState<PlayerTranscodeStatus | null>(null)
  const [isFullscreen, setIsFullscreen] = useState(false)
  const [hoverInfo, setHoverInfo] = useState<{ sec: number; leftPx: number; thumbUrl: string; chapterTitle: string } | null>(null)
  const [nextCountdown, setNextCountdown] = useState<number | null>(null)
  const [nextDismissed, setNextDismissed] = useState(false)

  // Keep prop in sync
  useEffect(() => {
    setActiveItemId(itemId)
    setFreshStart(startFromZero)
    setSourceId(initialSourceId)
    switchingSourceTimeRef.current = null
  }, [itemId, startFromZero, initialSourceId])

  // Persist prefs
  const updatePrefs = useCallback((patch: Partial<typeof prefs>) => {
    setPrefs((prev) => {
      const next = { ...prev, ...patch }
      savePlayerPrefs(next)
      return next
    })
  }, [])

  // Show top-layer <dialog> cleanly (browser handles Esc & focus return natively)
  useEffect(() => {
    const dlg = dialogRef.current
    if (!dlg) return
    if (!dlg.open) {
      dlg.showModal()
    }
    return () => {
      if (dlg.open) dlg.close()
    }
  }, [])

  // Report stop for current session
  const sendStopReport = useCallback((useBeacon = false) => {
    const s = sessionRef.current
    if (!s) return
    const payload = JSON.stringify({
      item_id: s.item_id,
      media_source_id: s.active_source_id,
      play_session_id: s.play_session_id,
      position_sec: displayTimeRef.current,
      is_paused: true,
      play_method: playMethodRef.current
    })
    if (useBeacon && navigator.sendBeacon) {
      navigator.sendBeacon('/api/v1/player/stop', new Blob([payload], { type: 'application/json' }))
      return
    }
    void fetch('/api/v1/player/stop', {
      method: 'POST',
      credentials: 'include',
      headers: { 'Content-Type': 'application/json' },
      body: payload,
      keepalive: true
    }).catch(() => {})
  }, [])

  const sendProgressReport = useCallback((isPausedFlag: boolean) => {
    const s = sessionRef.current
    if (!s) return
    void fetch('/api/v1/player/progress', {
      method: 'POST',
      credentials: 'include',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        item_id: s.item_id,
        media_source_id: s.active_source_id,
        play_session_id: s.play_session_id,
        position_sec: displayTimeRef.current,
        is_paused: isPausedFlag,
        play_method: playMethodRef.current
      })
    }).catch(() => {})
  }, [])

  const destroyHls = useCallback(() => {
    if (hlsRef.current) {
      try {
        hlsRef.current.destroy()
      } catch {
        // ignore
      }
      hlsRef.current = null
    }
  }, [])

  const handleClose = useCallback(() => {
    if (closingRef.current) return
    closingRef.current = true
    destroyHls()
    sendStopReport(false)
    if (document.fullscreenElement) {
      void document.exitFullscreen().catch(() => {})
    }
    onClose()
  }, [destroyHls, onClose, sendStopReport])

  const switchEpisode = useCallback(
    (nextId: string) => {
      if (!nextId) return
      destroyHls()
      sendStopReport(false)
      setActivePopover(null)
      setEpisodesOpen(false)
      setNextCountdown(null)
      setNextDismissed(false)
      setFreshStart(false)
      setSourceId('')
      setActiveItemId(nextId)
      onItemChange?.(nextId)
    },
    [destroyHls, onItemChange, sendStopReport]
  )

  // Fetch player session metadata
  useEffect(() => {
    const controller = new AbortController()
    setLoading(true)
    setErrorMsg('')
    setAutoFallbackHls(false)
    setForceProxyRetry(false)
    setHlsStartOffsetSec(0)
    setHlsStartTicks(0)
    setHlsBackend('')
    setNextCountdown(null)
    setNextDismissed(false)

    api<PlayerSessionData>(`/api/v1/player/items/${encodeURIComponent(activeItemId)}/session`, {
      method: 'POST',
      body: JSON.stringify({ source_id: sourceId }),
      signal: controller.signal
    })
      .then((data) => {
        if (controller.signal.aborted) return
        sessionRef.current = data
        setSession(data)
        const resume =
          switchingSourceTimeRef.current !== null
            ? switchingSourceTimeRef.current
            : freshStart
              ? 0
              : data.resume_sec || 0
        switchingSourceTimeRef.current = null
        desiredTimeRef.current = resume
        displayTimeRef.current = resume
        setCurrentTime(resume)
        setDuration(data.runtime_sec || 0)

        const defAudio = data.audio_tracks.find((a) => a.is_default) || data.audio_tracks[0]
        setAudioIndex(defAudio ? defAudio.index : -1)

        const defSub = data.subtitle_tracks.find((s) => s.is_default)
        if (defSub && (!defSub.is_bitmap || data.transcode_allowed)) {
          setSelectedSubId(defSub.id)
          setSubMode(defSub.is_bitmap ? 'burn' : 'vtt')
        } else {
          setSelectedSubId('')
          setSubMode('off')
        }
        setSubOffsetSec(0)
        if (data.season_number) setSelectedSeason(data.season_number)
        else if (data.seasons?.length) setSelectedSeason(data.seasons[0].season_number)
      })
      .catch((e: any) => {
        if (isAbortError(e)) return
        setErrorMsg(e?.message || '无法加载播放会话')
      })
      .finally(() => {
        if (!controller.signal.aborted) setLoading(false)
      })

    return () => {
      controller.abort()
    }
  }, [activeItemId, sourceId, freshStart])

  // Cleanup on unmount & pagehide
  useEffect(() => {
    const onPageHide = () => sendStopReport(true)
    window.addEventListener('pagehide', onPageHide)
    return () => {
      window.removeEventListener('pagehide', onPageHide)
      destroyHls()
      sendStopReport(false)
    }
  }, [destroyHls, sendStopReport])

  const selectedSubTrack: PlayerSubtitleTrack | undefined = useMemo(
    () => session?.subtitle_tracks.find((s) => s.id === selectedSubId),
    [selectedSubId, session]
  )

  const activeSource = useMemo(
    () => session?.sources.find((s) => s.id === session.active_source_id),
    [session]
  )
  const isCloudSource = Boolean(
    activeSource &&
      (activeSource.source_kind === 'virtual' ||
        (activeSource.kind !== 'local' && activeSource.kind !== 'live'))
  )
  const isRemoteSource = Boolean(
    activeSource &&
      (isCloudSource || activeSource.source_kind === 'live' || activeSource.kind === 'live')
  )

  // Decide DirectPlay vs HLS Transcode
  const playbackMode: 'direct' | 'hls' = useMemo(() => {
    if (!session) return 'direct'
    if (!session.transcode_allowed || isCloudSource) return 'direct'
    if (autoFallbackHls) return 'hls'
    if (subMode === 'burn') return 'hls'
    if (quality === '2160p' || quality === '1080p' || quality === '720p' || quality === '480p') return 'hls'

    const defaultAudio = session.audio_tracks.find((a) => a.is_default) || session.audio_tracks[0]
    if (defaultAudio && audioIndex >= 0 && audioIndex !== defaultAudio.index) {
      return 'hls'
    }

    if (quality === 'original' || isCloudSource) {
      return 'direct'
    }

    const canDirect = canBrowserDirectPlay({
      container: session.active_container,
      videoCodec: session.active_video_codec,
      audioCodec: session.active_audio_codec,
      dynamicRange: session.dynamic_range,
      videoEl: videoRef.current
    })
    return canDirect ? 'direct' : 'hls'
  }, [audioIndex, autoFallbackHls, isCloudSource, quality, session, subMode])

  useEffect(() => {
    playMethodRef.current = playbackMode === 'hls' ? 'Transcode' : 'DirectPlay'
  }, [playbackMode])

  // Load VTT cues when subtitle is in text VTT mode
  useEffect(() => {
    if (subMode !== 'vtt' || !selectedSubTrack?.vtt_url) {
      setVttCues([])
      return
    }
    const controller = new AbortController()
    fetch(selectedSubTrack.vtt_url, { credentials: 'include', signal: controller.signal })
      .then((res) => (res.ok ? res.text() : ''))
      .then((txt) => {
        if (!controller.signal.aborted) {
          setVttCues(txt ? parseWebVTT(txt) : [])
        }
      })
      .catch(() => {
        if (!controller.signal.aborted) setVttCues([])
      })
    return () => controller.abort()
  }, [selectedSubTrack?.vtt_url, subMode])

  // Attach media stream (DirectPlay or HLS)
  useEffect(() => {
    const video = videoRef.current
    if (!video || !session) return

    let cancelled = false
    destroyHls()
    setErrorMsg('')
    setBuffering(true)

    const targetStartSec = Math.max(0, desiredTimeRef.current)

    if (playbackMode === 'direct') {
      setHlsStartOffsetSec(0)
      const onLoadedMeta = () => {
        if (cancelled) return
        if (targetStartSec > 0 && Number.isFinite(video.duration) && targetStartSec < video.duration - 1) {
          video.currentTime = targetStartSec
        }
        video.volume = prefs.volume
        video.muted = prefs.muted
        video.playbackRate = prefs.playbackRate
        void video.play().catch(() => {})
      }
      video.addEventListener('loadedmetadata', onLoadedMeta, { once: true })
      video.src = forceProxyRetry ? appendForceProxyParam(session.stream_url) : session.stream_url
      video.load()
      return () => {
        cancelled = true
        video.removeEventListener('loadedmetadata', onLoadedMeta)
      }
    }

    // HLS mode
    const params = new URLSearchParams()
    params.set('source_id', session.active_source_id)
    params.set('play_session_id', session.play_session_id)
    if (hlsStartTicks > 0) params.set('start_ticks', String(hlsStartTicks))
    if (audioIndex >= 0) params.set('audio_index', String(audioIndex))
    if (subMode === 'burn' && selectedSubTrack) {
      params.set('sub_index', String(selectedSubTrack.index))
      params.set('sub_method', 'Encode')
    }
    const preset = session.quality_presets.find((q) => q.id === quality)
    let endpoint = 'master.m3u8'
    if (preset && (quality === '2160p' || quality === '1080p' || quality === '720p' || quality === '480p')) {
      endpoint = 'main.m3u8'
      if (preset.max_bitrate) params.set('max_bitrate', String(preset.max_bitrate))
      if (preset.width) params.set('max_width', String(preset.width))
      if (preset.height) params.set('max_height', String(preset.height))
    }
    const hlsUrl = `/api/v1/player/items/${encodeURIComponent(session.item_id)}/${endpoint}?${params.toString()}`
    const offsetForThisLoad = hlsStartTicks / 10_000_000
    setHlsStartOffsetSec(offsetForThisLoad)

    import('hls.js')
      .then(({ default: Hls }) => {
        if (cancelled || !videoRef.current) return
        if (Hls.isSupported()) {
          let networkRetries = 0
          const hls = new Hls({
            enableWorker: true,
            lowLatencyMode: false,
            manifestLoadingTimeOut: 35000,
            manifestLoadingMaxRetry: 2,
            levelLoadingTimeOut: 35000,
            fragLoadingTimeOut: 35000,
            xhrSetup: (xhr: XMLHttpRequest) => {
              xhr.withCredentials = true
            }
          })
          hlsRef.current = hls
          hls.on(Hls.Events.MANIFEST_LOADED, (_evt: any, data: any) => {
            const rawHdr = data?.networkDetails?.getResponseHeader?.('X-YiJie-Transcode-Backend')
            if (rawHdr) setHlsBackend(rawHdr)
          })
          hls.on(Hls.Events.MANIFEST_PARSED, () => {
            if (cancelled) return
            networkRetries = 0
            video.volume = prefs.volume
            video.muted = prefs.muted
            video.playbackRate = prefs.playbackRate
            void video.play().catch(() => {})
          })
          hls.on(Hls.Events.FRAG_LOADED, () => {
            networkRetries = 0
          })
          hls.on(Hls.Events.ERROR, (_evt: any, data: any) => {
            if (data?.fatal && !cancelled) {
              if (data.type === Hls.ErrorTypes.NETWORK_ERROR && networkRetries < 3) {
                networkRetries += 1
                hls.startLoad()
              } else if (data.type === Hls.ErrorTypes.MEDIA_ERROR) {
                hls.recoverMediaError()
              } else {
                setErrorMsg(
                  data.type === Hls.ErrorTypes.NETWORK_ERROR
                    ? '转码启动超时或网络中断，请重试'
                    : '转码播放失败，请切换画质重试'
                )
                setBuffering(false)
              }
            }
          })
          hls.loadSource(hlsUrl)
          hls.attachMedia(video)
        } else if (video.canPlayType('application/vnd.apple.mpegurl')) {
          video.src = hlsUrl
          void video.play().catch(() => {})
        } else {
          setErrorMsg('当前浏览器不支持 HLS 播放')
        }
      })
      .catch(() => {
        if (!cancelled) setErrorMsg('无法加载播放内核')
      })

    return () => {
      cancelled = true
      destroyHls()
    }
  }, [audioIndex, destroyHls, forceProxyRetry, hlsStartTicks, playbackMode, quality, selectedSubTrack, session, subMode])

  // Sync volume/mute/speed to video element cleanly
  useEffect(() => {
    const v = videoRef.current
    if (!v) return
    v.volume = prefs.volume
    v.muted = prefs.muted
    v.playbackRate = prefs.playbackRate
  }, [prefs.muted, prefs.playbackRate, prefs.volume])

  // Sync CSS custom properties for range sliders (Safari + Firefox + Chrome)
  const syncSliderProps = useCallback((el: HTMLInputElement | null, min: number, max: number, val: number) => {
    if (!el) return
    el.style.setProperty('--attr-min', String(min))
    el.style.setProperty('--attr-max', String(max))
    el.style.setProperty('--control-value', String(val))
  }, [])

  const shownTime = scrubPreviewSec ?? currentTime
  useEffect(() => {
    syncSliderProps(scrubberRef.current, 0, Math.max(duration, 1), shownTime)
  }, [duration, shownTime, syncSliderProps])

  useEffect(() => {
    syncSliderProps(volumeRef.current, 0, 1, prefs.muted ? 0 : prefs.volume)
  }, [prefs.muted, prefs.volume, syncSliderProps])

  // Periodic progress sync every 10s
  useEffect(() => {
    if (!session || paused) return
    const timer = window.setInterval(() => sendProgressReport(false), 10_000)
    return () => window.clearInterval(timer)
  }, [paused, sendProgressReport, session])

  // Poll transcode status when info overlay open in HLS mode
  useEffect(() => {
    if (!statsOpen || !session || playbackMode !== 'hls') {
      setTranscodeStats(null)
      return
    }
    const fetchStats = () => {
      api<PlayerTranscodeStatus>(`/api/v1/player/transcode/${encodeURIComponent(session.play_session_id)}`)
        .then(setTranscodeStats)
        .catch(() => {})
    }
    fetchStats()
    const id = window.setInterval(fetchStats, 2000)
    return () => window.clearInterval(id)
  }, [playbackMode, session, statsOpen])

  // Fullscreen listener
  useEffect(() => {
    const onFs = () => setIsFullscreen(Boolean(document.fullscreenElement))
    document.addEventListener('fullscreenchange', onFs)
    return () => document.removeEventListener('fullscreenchange', onFs)
  }, [])

  // Auto-hide controls after 3s idle during playback
  const bumpControls = useCallback(() => {
    setControlsVisible(true)
    if (hideTimerRef.current) window.clearTimeout(hideTimerRef.current)
    if (!paused && !activePopover && !episodesOpen) {
      hideTimerRef.current = window.setTimeout(() => {
        setControlsVisible(false)
      }, 3000)
    }
  }, [activePopover, episodesOpen, paused])

  useEffect(() => {
    bumpControls()
    return () => {
      if (hideTimerRef.current) window.clearTimeout(hideTimerRef.current)
    }
  }, [bumpControls])

  // Seek logic handling both DirectPlay and FFmpeg HLS offset
  const seekTo = useCallback(
    (targetSec: number) => {
      const maxDur = duration || session?.runtime_sec || 0
      const clamped = Math.max(0, maxDur > 0 ? Math.min(targetSec, maxDur - 0.5) : targetSec)
      const video = videoRef.current
      desiredTimeRef.current = clamped
      displayTimeRef.current = clamped
      setCurrentTime(clamped)

      if (!video) return
      if (playbackMode === 'direct') {
        video.currentTime = clamped
        sendProgressReport(paused)
        return
      }
      const localSec = clamped - hlsStartOffsetSec
      let inBuffered = false
      for (let i = 0; i < video.buffered.length; i++) {
        if (localSec >= video.buffered.start(i) && localSec <= video.buffered.end(i) + 2) {
          inBuffered = true
          break
        }
      }
      if (localSec >= 0 && (inBuffered || localSec <= (video.duration || 0) + 1)) {
        video.currentTime = localSec
        sendProgressReport(paused)
      } else {
        setHlsStartTicks(Math.round(clamped * 10_000_000))
      }
    },
    [duration, hlsStartOffsetSec, paused, playbackMode, sendProgressReport, session?.runtime_sec]
  )

  useEffect(() => {
    seekToRef.current = seekTo
  }, [seekTo])

  // Commit seek only on native range `change` event (pointer release or keyboard step) instead of every drag tick
  useEffect(() => {
    const el = scrubberRef.current
    if (!el) return
    const onNativeChange = () => {
      const val = parseFloat(el.value)
      seekingRef.current = false
      setScrubPreviewSec(null)
      if (Number.isFinite(val)) {
        seekToRef.current(val)
      }
    }
    el.addEventListener('change', onNativeChange)
    return () => el.removeEventListener('change', onNativeChange)
  }, [])

  const restartHlsAtCurrent = useCallback(() => {
    desiredTimeRef.current = displayTimeRef.current
    setHlsStartTicks(Math.round(displayTimeRef.current * 10_000_000))
  }, [])

  const togglePlay = useCallback(() => {
    const v = videoRef.current
    if (!v) return
    if (v.paused) {
      void v.play().catch(() => {})
    } else {
      v.pause()
    }
  }, [])

  const toggleFullscreen = useCallback(() => {
    const dlg = dialogRef.current
    if (!dlg) return
    if (document.fullscreenElement) {
      void document.exitFullscreen().catch(() => {})
    } else {
      void dlg.requestFullscreen().catch(() => {})
    }
  }, [])

  const togglePip = useCallback(() => {
    const v = videoRef.current
    if (!v || !document.pictureInPictureEnabled) return
    if (document.pictureInPictureElement) {
      void document.exitPictureInPicture().catch(() => {})
    } else {
      void v.requestPictureInPicture().catch(() => {})
    }
  }, [])

  const toggleSubtitlesQuick = useCallback(() => {
    if (!session || session.subtitle_tracks.length === 0) return
    if (subMode !== 'off') {
      setSubMode('off')
      return
    }
    const track = selectedSubTrack || session.subtitle_tracks[0]
    setSelectedSubId(track.id)
    setSubMode(track.is_bitmap ? 'burn' : 'vtt')
    if (track.is_bitmap) restartHlsAtCurrent()
  }, [restartHlsAtCurrent, selectedSubTrack, session, subMode])

  // Keyboard shortcuts
  const handleKeyDown = useCallback(
    (e: React.KeyboardEvent) => {
      const target = e.target as HTMLElement | null
      const tag = target?.tagName
      const isRange = tag === 'INPUT' && (target as HTMLInputElement).type === 'range'
      if (tag === 'TEXTAREA' || tag === 'SELECT' || (tag === 'INPUT' && !isRange)) return

      bumpControls()
      if (e.key === ' ' || e.key === 'k' || e.key === 'K') {
        if (tag !== 'BUTTON') {
          e.preventDefault()
          togglePlay()
        }
      } else if (e.key === 'ArrowLeft' && !isRange) {
        e.preventDefault()
        seekTo(displayTimeRef.current - 10)
      } else if (e.key === 'ArrowRight' && !isRange) {
        e.preventDefault()
        seekTo(displayTimeRef.current + 10)
      } else if (e.key === 'ArrowUp' && !isRange) {
        e.preventDefault()
        updatePrefs({ volume: Math.min(1, Math.round((prefs.volume + 0.05) * 100) / 100), muted: false })
      } else if (e.key === 'ArrowDown' && !isRange) {
        e.preventDefault()
        updatePrefs({ volume: Math.max(0, Math.round((prefs.volume - 0.05) * 100) / 100) })
      } else if (e.key === 'm' || e.key === 'M') {
        e.preventDefault()
        updatePrefs({ muted: !prefs.muted })
      } else if (e.key === 'f' || e.key === 'F') {
        e.preventDefault()
        toggleFullscreen()
      } else if (e.key === 'p' || e.key === 'P') {
        e.preventDefault()
        togglePip()
      } else if (e.key === 'c' || e.key === 'C') {
        e.preventDefault()
        toggleSubtitlesQuick()
      } else if (e.key === '[' || e.key === ']') {
        e.preventDefault()
        const curIdx = SPEED_OPTIONS.indexOf(prefs.playbackRate)
        const baseIdx = curIdx >= 0 ? curIdx : 2
        const nextIdx = e.key === ']' ? Math.min(SPEED_OPTIONS.length - 1, baseIdx + 1) : Math.max(0, baseIdx - 1)
        updatePrefs({ playbackRate: SPEED_OPTIONS[nextIdx] })
      } else if ((e.key === 'n' || e.key === 'N') && session?.next_episode_id) {
        e.preventDefault()
        switchEpisode(session.next_episode_id)
      }
    },
    [bumpControls, prefs.muted, prefs.playbackRate, prefs.volume, seekTo, session?.next_episode_id, switchEpisode, toggleFullscreen, togglePip, togglePlay, toggleSubtitlesQuick, updatePrefs]
  )

  // Video event handlers
  const handleTimeUpdate = useCallback(() => {
    const v = videoRef.current
    if (!v) return
    const realTime = playbackMode === 'hls' ? hlsStartOffsetSec + v.currentTime : v.currentTime
    displayTimeRef.current = realTime
    if (!seekingRef.current) setCurrentTime(realTime)

    const total = session?.runtime_sec || (playbackMode === 'hls' ? hlsStartOffsetSec + (v.duration || 0) : v.duration || 0)
    if (Number.isFinite(total) && total > 0) setDuration(total)

    if (v.buffered.length > 0) {
      const bEnd = v.buffered.end(v.buffered.length - 1)
      setBufferedEnd(playbackMode === 'hls' ? hlsStartOffsetSec + bEnd : bEnd)
    }

    if (session?.next_episode_id && total > 30 && total - realTime <= 15 && !nextDismissed && nextCountdown === null) {
      setNextCountdown(Math.max(1, Math.ceil(total - realTime)))
    }
  }, [hlsStartOffsetSec, nextCountdown, nextDismissed, playbackMode, session?.next_episode_id, session?.runtime_sec])

  // Next episode countdown tick
  useEffect(() => {
    if (nextCountdown === null || nextDismissed || !session?.next_episode_id) return
    if (nextCountdown <= 0) {
      switchEpisode(session.next_episode_id)
      return
    }
    const t = window.setTimeout(() => setNextCountdown((c) => (c !== null ? c - 1 : null)), 1000)
    return () => window.clearTimeout(t)
  }, [nextCountdown, nextDismissed, session?.next_episode_id, switchEpisode])

  // Active intro chapter & cues
  const activeIntro = useMemo(() => {
    if (!session?.chapters?.length) return null
    return session.chapters.find((c) => c.is_intro && currentTime >= c.start_sec && currentTime < c.end_sec - 1) || null
  }, [currentTime, session?.chapters])

  const activeCues = useMemo(() => {
    if (subMode !== 'vtt' || !vttCues.length) return []
    return findActiveCues(vttCues, currentTime + subOffsetSec)
  }, [currentTime, subMode, subOffsetSec, vttCues])

  const nextEpisodeInfo = useMemo(() => {
    if (!session?.next_episode_id || !session.seasons) return null
    for (const s of session.seasons) {
      const ep = s.episodes.find((e) => e.id === session.next_episode_id)
      if (ep) return ep
    }
    return null
  }, [session?.next_episode_id, session?.seasons])

  const displayTitle = useMemo(() => {
    if (!session) return '正在准备播放…'
    if (session.type === 'Episode' && session.series_title) {
      const sn = String(session.season_number || 0).padStart(2, '0')
      const en = String(session.episode_number || 0).padStart(2, '0')
      return `${session.series_title} · S${sn}E${en} ${session.title}`
    }
    return session.title
  }, [session])

  const handleTimelineHover = useCallback(
    (e: React.PointerEvent<HTMLDivElement>) => {
      if (!session || duration <= 0) return
      const rect = e.currentTarget.getBoundingClientRect()
      if (rect.width <= 0) return
      const ratio = Math.max(0, Math.min(1, (e.clientX - rect.left) / rect.width))
      const sec = ratio * duration
      const leftPx = Math.max(88, Math.min(rect.width - 88, ratio * rect.width))

      let thumbUrl = ''
      if (session.thumbnails?.length) {
        let bestDiff = Infinity
        for (const t of session.thumbnails) {
          const diff = Math.abs(t.timestamp_ms / 1000 - sec)
          if (diff < bestDiff) {
            bestDiff = diff
            thumbUrl = t.url
          }
        }
      }
      const ch = session.chapters?.find((c) => sec >= c.start_sec && sec <= c.end_sec)
      setHoverInfo({ sec, leftPx, thumbUrl, chapterTitle: ch?.title || '' })
    },
    [duration, session]
  )

  const activeSeasonEps = useMemo(() => {
    if (!session?.seasons?.length) return []
    const found = session.seasons.find((s) => s.season_number === selectedSeason)
    return sortEpisodesDesc(found ? found.episodes : session.seasons[0].episodes)
  }, [selectedSeason, session?.seasons])

  const posterUrl = useMemo(() => {
    if (!session) return undefined
    if (session.has_backdrop) {
      return `/Items/${encodeURIComponent(session.item_id)}/Images/Backdrop?maxWidth=1280`
    }
    if (session.has_poster) {
      return `/Items/${encodeURIComponent(session.item_id)}/Images/Primary?maxWidth=720`
    }
    return undefined
  }, [session])

  const bufferedRatio = duration > 0 ? Math.min(1, bufferedEnd / duration) : 0

  return (
    <dialog
      ref={dialogRef}
      className="theater-dialog"
      aria-labelledby={titleId}
      onClose={handleClose}
      onCancel={(e) => {
        if (activePopover) {
          e.preventDefault()
          setActivePopover(null)
        } else if (episodesOpen) {
          e.preventDefault()
          setEpisodesOpen(false)
        } else {
          e.preventDefault()
          handleClose()
        }
      }}
    >
      <div
        ref={shellRef}
        className={`theater-shell${!controlsVisible && !paused && !activePopover && !episodesOpen ? ' controls-hidden' : ''}`}
        onPointerMove={bumpControls}
        onFocus={bumpControls}
        onKeyDown={handleKeyDown}
        onClick={() => {
          if (activePopover) setActivePopover(null)
        }}
      >
        <video
          ref={videoRef}
          className="theater-video"
          poster={posterUrl}
          playsInline
          onClick={(e) => {
            e.stopPropagation()
            if (activePopover) {
              setActivePopover(null)
              return
            }
            togglePlay()
            bumpControls()
          }}
          onDoubleClick={(e) => {
            e.stopPropagation()
            toggleFullscreen()
          }}
          onPlay={() => {
            setPaused(false)
            setBuffering(false)
          }}
          onPause={() => {
            setPaused(true)
            sendProgressReport(true)
          }}
          onWaiting={() => setBuffering(true)}
          onPlaying={() => setBuffering(false)}
          onCanPlay={() => setBuffering(false)}
          onTimeUpdate={handleTimeUpdate}
          onEnded={() => {
            sendProgressReport(true)
            if (session?.next_episode_id && !nextDismissed) {
              setNextCountdown(5)
            }
          }}
          onError={() => {
            // R-G06 302 -> ?force_proxy=1 client re-entry loop: when a remote/cloud 302 direct
            // link fails upstream (e.g. 403/CORS/expired URL), retry once through server proxy.
            if (session && playbackMode === 'direct' && isRemoteSource && !forceProxyRetry) {
              desiredTimeRef.current = displayTimeRef.current
              setBuffering(true)
              setForceProxyRetry(true)
              return
            }
            if (session && playbackMode === 'direct' && session.transcode_allowed && !isCloudSource && !autoFallbackHls) {
              desiredTimeRef.current = displayTimeRef.current
              setHlsStartTicks(Math.round(displayTimeRef.current * 10_000_000))
              setAutoFallbackHls(true)
            } else {
              setErrorMsg(
                isCloudSource
                  ? '当前浏览器不支持直放该网盘视频格式，建议使用 Infuse、VidHub 等专业客户端播放'
                  : '无法播放，请检查片源或转码设置'
              )
              setBuffering(false)
            }
          }}
        />

        {(loading || buffering) && !errorMsg && (
          <div className="theater-loading-overlay">
            <span className="spinner" aria-hidden="true" />
          </div>
        )}

        {errorMsg && (
          <div className="theater-error-overlay" role="alert">
            <div className="theater-error-msg">{errorMsg}</div>
            <div className="theater-error-actions">
              {session?.transcode_allowed && !isCloudSource && playbackMode === 'direct' && (
                <button
                  type="button"
                  className="primary"
                  onClick={() => {
                    setErrorMsg('')
                    setAutoFallbackHls(true)
                  }}
                >
                  转码播放
                </button>
              )}
              <button type="button" onClick={handleClose}>退出播放器</button>
            </div>
          </div>
        )}

        {/* WebVTT 安全字幕渲染层 */}
        {subMode === 'vtt' && activeCues.length > 0 && (
          <div className={`theater-subtitle-layer size-${prefs.subtitleSize}`} aria-live="off">
            {activeCues.map((c, idx) => (
              <div key={idx} className="theater-subtitle-cue">
                {c.text}
              </div>
            ))}
          </div>
        )}

        {/* 跳过片头 */}
        {activeIntro && (
          <button
            type="button"
            className="theater-skip-intro"
            onClick={(e) => {
              e.stopPropagation()
              seekTo(activeIntro.end_sec)
            }}
          >
            跳过片头
          </button>
        )}

        {/* 下一集倒计时卡片 */}
        {nextCountdown !== null && !nextDismissed && nextEpisodeInfo && (
          <div className="theater-next-card" onClick={(e) => e.stopPropagation()}>
            <div className="theater-next-title">
              下一集：S{String(nextEpisodeInfo.season_number).padStart(2, '0')}E
              {String(nextEpisodeInfo.episode_number).padStart(2, '0')} · {nextCountdown} 秒后播放
            </div>
            <button
              type="button"
              className="primary theater-next-btn"
              onClick={() => switchEpisode(nextEpisodeInfo.id)}
            >
              立即播放
            </button>
            <button
              type="button"
              className="theater-next-btn"
              onClick={() => {
                setNextDismissed(true)
                setNextCountdown(null)
              }}
            >
              取消
            </button>
          </div>
        )}

        {/* 播放信息浮层 */}
        {statsOpen && session && (
          <dl className="theater-stats-overlay" onClick={(e) => e.stopPropagation()}>
            <div className="theater-stats-row">
              <dt className="theater-stats-label">播放方式</dt>
              <dd className="theater-stats-val">
                {playbackMode === 'hls' ? 'HLS 转码' : forceProxyRetry ? '服务端中转' : '原画直放'}
              </dd>
            </div>
            <div className="theater-stats-row">
              <dt className="theater-stats-label">编码器</dt>
              <dd className="theater-stats-val">
                {playbackMode === 'hls'
                  ? (transcodeStats?.actual_backend || hlsBackend || '自适应').toUpperCase()
                  : `${(session.active_video_codec || '-').toUpperCase()} / ${(session.active_audio_codec || '-').toUpperCase()}`}
              </dd>
            </div>
            <div className="theater-stats-row">
              <dt className="theater-stats-label">分辨率</dt>
              <dd className="theater-stats-val">
                {playbackMode === 'hls' && transcodeStats?.target_width
                  ? `${transcodeStats.target_width}×${transcodeStats.target_height}`
                  : session.active_width
                    ? `${session.active_width}×${session.active_height}`
                    : '-'}
              </dd>
            </div>
            <div className="theater-stats-row">
              <dt className="theater-stats-label">码率</dt>
              <dd className="theater-stats-val">
                {(() => {
                  const br = playbackMode === 'hls' && transcodeStats?.bitrate ? transcodeStats.bitrate : session.active_bitrate
                  return br > 0 ? `${(br / 1_000_000).toFixed(1)} Mbps` : '-'
                })()}
              </dd>
            </div>
            <div className="theater-stats-row">
              <dt className="theater-stats-label">缓冲</dt>
              <dd className="theater-stats-val">
                {playbackMode === 'hls' && transcodeStats?.buffered_ahead_sec !== undefined
                  ? `${transcodeStats.buffered_ahead_sec}s`
                  : `${Math.max(0, Math.round(bufferedEnd - currentTime))}s`}
              </dd>
            </div>
          </dl>
        )}

        {/* 顶部栏 */}
        <header className="theater-topbar" onClick={(e) => e.stopPropagation()}>
          <div className="theater-topbar-left">
            <button type="button" autoFocus className="theater-btn theater-btn-ghost" onClick={handleClose} aria-label="返回">
              <IconChevronLeft size={20} />
              <span>返回</span>
            </button>
            <h1 id={titleId} className="theater-title">{displayTitle}</h1>
          </div>
          <div className="theater-topbar-right">
            <button
              type="button"
              className="theater-btn"
              aria-pressed={statsOpen}
              onClick={() => setStatsOpen((s) => !s)}
              aria-label="信息"
            >
              <IconInfo size={18} />
              <span className="theater-btn-label">信息</span>
            </button>
            {typeof document !== 'undefined' && document.pictureInPictureEnabled && (
              <button type="button" className="theater-btn" onClick={togglePip} aria-label="画中画">
                <IconPip size={18} />
                <span className="theater-btn-label">画中画</span>
              </button>
            )}
            <button
              type="button"
              className="theater-btn"
              onClick={toggleFullscreen}
              aria-label={isFullscreen ? '退出全屏' : '全屏'}
            >
              {isFullscreen ? <IconExitFullscreen size={18} /> : <IconFullscreen size={18} />}
              <span className="theater-btn-label">{isFullscreen ? '退出全屏' : '全屏'}</span>
            </button>
          </div>
        </header>

        {/* 底部控制栏 */}
        <div className="theater-bottombar" onClick={(e) => e.stopPropagation()}>
          <div
            className="theater-timeline-wrap"
            onPointerMove={handleTimelineHover}
            onPointerLeave={() => setHoverInfo(null)}
          >
            {hoverInfo && (
              <div className="theater-hover-preview" style={{ left: `${hoverInfo.leftPx}px` }}>
                {hoverInfo.thumbUrl && <img src={hoverInfo.thumbUrl} alt="" width={160} height={90} />}
                <div className="theater-hover-meta">
                  {formatTime(hoverInfo.sec)}
                  {hoverInfo.chapterTitle ? ` · ${hoverInfo.chapterTitle}` : ''}
                </div>
              </div>
            )}

            <div className="theater-buffer-track" aria-hidden="true">
              <div
                className="theater-buffer-fill"
                style={{ '--buffer-scale': String(bufferedRatio) } as React.CSSProperties}
              />
            </div>

            {duration > 0 &&
              session?.chapters?.map((ch, idx) =>
                ch.start_sec > 2 ? (
                  <span
                    key={idx}
                    className="theater-chapter-tick"
                    style={{ left: `${Math.min(99.5, (ch.start_sec / duration) * 100)}%` }}
                    aria-hidden="true"
                  />
                ) : null
              )}

            <input
              ref={scrubberRef}
              type="range"
              className="theater-scrubber"
              aria-label="播放进度"
              aria-valuetext={`${formatTime(shownTime)} / ${formatTime(duration)}`}
              min={0}
              max={Math.max(duration, 1)}
              step={0.5}
              value={Math.min(shownTime, Math.max(duration, 1))}
              onChange={(e) => {
                seekingRef.current = true
                setScrubPreviewSec(parseFloat(e.target.value))
              }}
              onBlur={() => {
                if (seekingRef.current) {
                  seekingRef.current = false
                  setScrubPreviewSec(null)
                }
              }}
            />
          </div>

          <div className="theater-controls-row">
            <div className="theater-controls-left">
              <button
                type="button"
                className="theater-btn theater-btn-ghost"
                onClick={togglePlay}
                aria-label={paused ? '播放' : '暂停'}
              >
                {paused ? <IconPlayTriangle size={20} /> : <IconPause size={20} />}
              </button>
              <button
                type="button"
                className="theater-btn theater-btn-ghost"
                onClick={() => seekTo(displayTimeRef.current - 10)}
                aria-label="快退 10 秒"
              >
                <IconSkipBack size={18} />
              </button>
              <button
                type="button"
                className="theater-btn theater-btn-ghost"
                onClick={() => seekTo(displayTimeRef.current + 10)}
                aria-label="快进 10 秒"
              >
                <IconSkipForward size={18} />
              </button>

              {session?.prev_episode_id && (
                <button
                  type="button"
                  className="theater-btn theater-btn-ghost"
                  onClick={() => switchEpisode(session.prev_episode_id!)}
                  aria-label="上一集"
                >
                  <IconPrevTrack size={18} />
                </button>
              )}
              {session?.next_episode_id && (
                <button
                  type="button"
                  className="theater-btn theater-btn-ghost"
                  onClick={() => switchEpisode(session.next_episode_id!)}
                  aria-label="下一集"
                >
                  <IconNextTrack size={18} />
                </button>
              )}

              <div className="theater-volume-group">
                <button
                  type="button"
                  className="theater-btn theater-btn-ghost"
                  onClick={() => updatePrefs({ muted: !prefs.muted })}
                  aria-label={prefs.muted || prefs.volume === 0 ? '取消静音' : '静音'}
                >
                  {prefs.muted || prefs.volume === 0 ? <IconVolumeMute size={18} /> : <IconVolume size={18} />}
                </button>
                <input
                  ref={volumeRef}
                  type="range"
                  className="theater-volume-slider"
                  aria-label="音量"
                  aria-valuetext={`${Math.round((prefs.muted ? 0 : prefs.volume) * 100)}%`}
                  min={0}
                  max={1}
                  step={0.05}
                  value={prefs.muted ? 0 : prefs.volume}
                  onInput={(e) => {
                    const v = parseFloat((e.target as HTMLInputElement).value)
                    updatePrefs({ volume: v, muted: v === 0 })
                  }}
                  onChange={(e) => {
                    const v = parseFloat(e.target.value)
                    updatePrefs({ volume: v, muted: v === 0 })
                  }}
                />
              </div>

              <span className="theater-time-display">
                {formatTime(shownTime)} / {formatTime(duration)}
              </span>
            </div>

            <div className="theater-controls-right">
              {session?.seasons && session.seasons.length > 0 && (
                <button
                  type="button"
                  className="theater-btn"
                  aria-expanded={episodesOpen}
                  onClick={() => {
                    setActivePopover(null)
                    setEpisodesOpen((v) => !v)
                  }}
                >
                  <IconEpisodes size={17} />
                  <span>选集</span>
                </button>
              )}

              {/* 倍速 */}
              <div className="theater-popover-anchor">
                <button
                  type="button"
                  className="theater-btn"
                  aria-expanded={activePopover === 'speed'}
                  onClick={() => setActivePopover((p) => (p === 'speed' ? null : 'speed'))}
                >
                  <span>{prefs.playbackRate === 1 ? '倍速' : `${prefs.playbackRate}x`}</span>
                </button>
                {activePopover === 'speed' && (
                  <div className="theater-popover" role="radiogroup" aria-label="倍速">
                    <div className="theater-popover-title">倍速</div>
                    {SPEED_OPTIONS.map((sp) => (
                      <button
                        key={sp}
                        type="button"
                        role="radio"
                        aria-checked={prefs.playbackRate === sp}
                        className={`theater-menu-item${prefs.playbackRate === sp ? ' active' : ''}`}
                        onClick={() => {
                          updatePrefs({ playbackRate: sp })
                          setActivePopover(null)
                        }}
                      >
                        <span>{sp.toFixed(sp % 1 === 0 ? 1 : 2).replace(/\.00$/, '.0')}x</span>
                        {prefs.playbackRate === sp && <IconCheck size={16} />}
                      </button>
                    ))}
                  </div>
                )}
              </div>

              {/* 片源版本切换 */}
              {session && session.sources.length > 1 && (() => {
                const activeSrc =
                  session.sources.find((s) => s.id === session.active_source_id) || session.sources[0]
                const activeOrigin = sourceOriginText(activeSrc)
                return (
                  <div className="theater-popover-anchor">
                    <button
                      type="button"
                      className="theater-btn"
                      aria-expanded={activePopover === 'source'}
                      aria-label="切换片源版本"
                      onClick={() => setActivePopover((p) => (p === 'source' ? null : 'source'))}
                    >
                      <span className={`theater-source-pill ${activeOrigin.isLocal ? 'is-local' : 'is-cloud'}`}>
                        {activeOrigin.text}
                      </span>
                      <span>{sourceSpecText(activeSrc)}</span>
                    </button>
                    {activePopover === 'source' && (
                      <div className="theater-popover" role="radiogroup" aria-label="片源版本">
                        <div className="theater-popover-title">片源版本</div>
                        {session.sources.map((src) => {
                          const origin = sourceOriginText(src)
                          const spec = sourceSpecText(src)
                          return (
                            <button
                              key={src.id}
                              type="button"
                              role="radio"
                              aria-checked={session.active_source_id === src.id}
                              className={`theater-menu-item${session.active_source_id === src.id ? ' active' : ''}`}
                              onClick={() => {
                                if (session.active_source_id !== src.id) {
                                  switchingSourceTimeRef.current = displayTimeRef.current
                                  destroyHls()
                                  setSourceId(src.id)
                                }
                                setActivePopover(null)
                              }}
                            >
                              <span className="theater-source-option">
                                <span className={`theater-source-pill ${origin.isLocal ? 'is-local' : 'is-cloud'}`}>
                                  {origin.text}
                                </span>
                                <span>{spec}</span>
                              </span>
                              {session.active_source_id === src.id && <IconCheck size={16} />}
                            </button>
                          )
                        })}
                      </div>
                    )}
                  </div>
                )
              })()}

              {/* 画质 */}
              <div className="theater-popover-anchor">
                {(() => {
                  const canTranscodeQuality = Boolean(session?.transcode_allowed && !isCloudSource)
                  const activeQuality = canTranscodeQuality ? quality : 'original'
                  const qualityOptions = canTranscodeQuality
                    ? (session?.quality_presets || [])
                    : (() => {
                        const orig = session?.quality_presets.find((q) => q.id === 'original')
                        return orig ? [orig] : [{ id: 'original', label: '原画' }]
                      })()
                  const activeLabel = qualityOptions.find((q) => q.id === activeQuality)?.label || '原画'
                  return (
                    <>
                      <button
                        type="button"
                        className="theater-btn"
                        aria-expanded={activePopover === 'quality'}
                        onClick={() => setActivePopover((p) => (p === 'quality' ? null : 'quality'))}
                      >
                        <span>{activeLabel}</span>
                      </button>
                      {activePopover === 'quality' && session && (
                        <div className="theater-popover">
                          <div className="theater-popover-group" role="radiogroup" aria-label="画质">
                            <div className="theater-popover-title">画质</div>
                            {qualityOptions.map((q) => (
                              <button
                                key={q.id}
                                type="button"
                                role="radio"
                                aria-checked={activeQuality === q.id}
                                className={`theater-menu-item${activeQuality === q.id ? ' active' : ''}`}
                                onClick={() => {
                                  const nextQ = q.id as QualityPref
                                  desiredTimeRef.current = displayTimeRef.current
                                  if (canTranscodeQuality && nextQ !== 'auto' && nextQ !== 'original') {
                                    setHlsStartTicks(Math.round(displayTimeRef.current * 10_000_000))
                                  }
                                  setAutoFallbackHls(false)
                                  setQuality(nextQ)
                                  updatePrefs({ quality: nextQ })
                                  setActivePopover(null)
                                }}
                              >
                                <span>{q.label}</span>
                                {activeQuality === q.id && <IconCheck size={16} />}
                              </button>
                            ))}
                          </div>
                        </div>
                      )}
                    </>
                  )
                })()}
              </div>

              {/* 音轨 */}
              <div className="theater-popover-anchor">
                <button
                  type="button"
                  className="theater-btn"
                  aria-expanded={activePopover === 'audio'}
                  onClick={() => setActivePopover((p) => (p === 'audio' ? null : 'audio'))}
                  aria-label="音轨"
                >
                  <IconAudioTrack size={17} />
                  <span className="theater-btn-label">音轨</span>
                </button>
                {activePopover === 'audio' && session && (
                  <div className="theater-popover" role="radiogroup" aria-label="音轨">
                    <div className="theater-popover-title">音轨</div>
                    {session.audio_tracks.length === 0 ? (
                      <div className="theater-popover-title">暂无音轨</div>
                    ) : (
                      session.audio_tracks.map((tr) => (
                        <button
                          key={tr.index}
                          type="button"
                          role="radio"
                          aria-checked={audioIndex === tr.index}
                          className={`theater-menu-item${audioIndex === tr.index ? ' active' : ''}`}
                          onClick={() => {
                            desiredTimeRef.current = displayTimeRef.current
                            setHlsStartTicks(Math.round(displayTimeRef.current * 10_000_000))
                            setAudioIndex(tr.index)
                            setActivePopover(null)
                          }}
                        >
                          <span>{tr.label}</span>
                          {audioIndex === tr.index && <IconCheck size={16} />}
                        </button>
                      ))
                    )}
                  </div>
                )}
              </div>

              {/* 字幕 */}
              <div className="theater-popover-anchor">
                <button
                  type="button"
                  className="theater-btn"
                  aria-expanded={activePopover === 'subtitles'}
                  onClick={() => setActivePopover((p) => (p === 'subtitles' ? null : 'subtitles'))}
                  aria-label="字幕"
                >
                  <IconSubtitles size={17} />
                  <span className="theater-btn-label">字幕</span>
                </button>
                {activePopover === 'subtitles' && session && (
                  <div className="theater-popover">
                    <div className="theater-popover-group" role="radiogroup" aria-label="字幕轨道">
                      <div className="theater-popover-title">字幕</div>
                      <button
                        type="button"
                        role="radio"
                        aria-checked={subMode === 'off'}
                        className={`theater-menu-item${subMode === 'off' ? ' active' : ''}`}
                        onClick={() => {
                          setSubMode('off')
                          setSelectedSubId('')
                          setActivePopover(null)
                        }}
                      >
                        <span>关闭</span>
                        {subMode === 'off' && <IconCheck size={16} />}
                      </button>
                      {session.subtitle_tracks.map((tr) => {
                        const isTextActive = subMode === 'vtt' && selectedSubId === tr.id
                        const isBurnActive = subMode === 'burn' && selectedSubId === tr.id
                        return (
                          <React.Fragment key={tr.id}>
                            {!tr.is_bitmap && (
                              <button
                                type="button"
                                role="radio"
                                aria-checked={isTextActive}
                                className={`theater-menu-item${isTextActive ? ' active' : ''}`}
                                onClick={() => {
                                  setSelectedSubId(tr.id)
                                  setSubMode('vtt')
                                  setActivePopover(null)
                                }}
                              >
                                <span>{tr.label}</span>
                                {isTextActive && <IconCheck size={16} />}
                              </button>
                            )}
                            {session.transcode_allowed && !isCloudSource && (tr.is_bitmap || tr.is_ass) && (
                              <button
                                type="button"
                                role="radio"
                                aria-checked={isBurnActive}
                                className={`theater-menu-item${isBurnActive ? ' active' : ''}`}
                                onClick={() => {
                                  setSelectedSubId(tr.id)
                                  setSubMode('burn')
                                  restartHlsAtCurrent()
                                  setActivePopover(null)
                                }}
                              >
                                <span>{tr.is_bitmap ? tr.label : `${tr.label} · 烧录字幕`}</span>
                                {isBurnActive && <IconCheck size={16} />}
                              </button>
                            )}
                          </React.Fragment>
                        )
                      })}
                    </div>

                    <div className="theater-menu-section">
                      <div className="theater-chip-row">
                        <span className="theater-chip-label">字号</span>
                        <div className="theater-chip-group" role="radiogroup" aria-label="字幕字号">
                          {([
                            ['sm', '小'],
                            ['md', '标准'],
                            ['lg', '大']
                          ] as [SubtitleSizePref, string][]).map(([sz, label]) => (
                            <button
                              key={sz}
                              type="button"
                              role="radio"
                              aria-checked={prefs.subtitleSize === sz}
                              className={`theater-chip-btn${prefs.subtitleSize === sz ? ' active' : ''}`}
                              onClick={() => updatePrefs({ subtitleSize: sz })}
                            >
                              {label}
                            </button>
                          ))}
                        </div>
                      </div>
                      <div className="theater-chip-row">
                        <span className="theater-chip-label">时间偏移</span>
                        <div className="theater-chip-group">
                          <button
                            type="button"
                            className="theater-chip-btn"
                            onClick={() => setSubOffsetSec((v) => Math.round((v - 0.5) * 10) / 10)}
                          >
                            -0.5s
                          </button>
                          <span className="theater-offset-val">
                            {subOffsetSec > 0 ? `+${subOffsetSec}s` : `${subOffsetSec}s`}
                          </span>
                          <button
                            type="button"
                            className="theater-chip-btn"
                            onClick={() => setSubOffsetSec((v) => Math.round((v + 0.5) * 10) / 10)}
                          >
                            +0.5s
                          </button>
                          {subOffsetSec !== 0 && (
                            <button
                              type="button"
                              className="theater-chip-btn"
                              onClick={() => setSubOffsetSec(0)}
                            >
                              重置
                            </button>
                          )}
                        </div>
                      </div>
                    </div>
                  </div>
                )}
              </div>
            </div>
          </div>
        </div>

        {/* 剧集选集侧栏抽屉 */}
        {episodesOpen && session?.seasons && (
          <aside className="theater-drawer" aria-label="选集" onClick={(e) => e.stopPropagation()}>
            <div className="theater-drawer-head">
              <strong>选集</strong>
              <button
                type="button"
                className="theater-btn theater-btn-ghost"
                onClick={() => setEpisodesOpen(false)}
                aria-label="关闭选集"
              >
                关闭
              </button>
            </div>
            <div className="theater-season-tabs" role="tablist" aria-label="剧集季数">
              {session.seasons.map((s) => (
                <button
                  key={s.season_number}
                  type="button"
                  role="tab"
                  aria-selected={selectedSeason === s.season_number}
                  className={`theater-chip-btn${selectedSeason === s.season_number ? ' active' : ''}`}
                  onClick={() => setSelectedSeason(s.season_number)}
                >
                  第 {s.season_number} 季
                </button>
              ))}
            </div>
            <ul className="theater-episode-list" role="list">
              {activeSeasonEps.map((ep) => {
                const isCur = ep.id === session.item_id
                const pct =
                  ep.runtime_sec > 0 && ep.position_sec > 0
                    ? Math.min(100, Math.round((ep.position_sec / ep.runtime_sec) * 100))
                    : 0
                return (
                  <li key={ep.id}>
                    <button
                      type="button"
                      className={`theater-episode-row${isCur ? ' active' : ''}`}
                      onClick={() => switchEpisode(ep.id)}
                    >
                      <div className="theater-episode-head">
                        <span className="theater-episode-title">
                          第 {ep.episode_number} 集 · {ep.title}
                        </span>
                        {ep.played && (
                          <span className="theater-episode-played">已看</span>
                        )}
                      </div>
                      {pct > 0 && (
                        <div className="theater-ep-progress">
                          <div
                            className="theater-ep-progress-fill"
                            style={{ '--ep-progress': String(pct / 100) } as React.CSSProperties}
                          />
                        </div>
                      )}
                    </button>
                  </li>
                )
              })}
            </ul>
          </aside>
        )}
      </div>
    </dialog>
  )
}
