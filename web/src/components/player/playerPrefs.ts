export type SubtitleSizePref = 'sm' | 'md' | 'lg'
export type QualityPref = 'auto' | 'original' | '2160p' | '1080p' | '720p' | '480p'

export interface PlayerPrefs {
  volume: number
  muted: boolean
  playbackRate: number
  subtitleSize: SubtitleSizePref
  quality: QualityPref
}

const PREFS_KEY = 'yijie_theater_prefs_v1'

const DEFAULT_PREFS: PlayerPrefs = {
  volume: 1,
  muted: false,
  playbackRate: 1,
  subtitleSize: 'md',
  quality: 'auto'
}

export function loadPlayerPrefs(): PlayerPrefs {
  try {
    const raw = localStorage.getItem(PREFS_KEY)
    if (!raw) return { ...DEFAULT_PREFS }
    const p = JSON.parse(raw)
    return {
      volume: typeof p.volume === 'number' && p.volume >= 0 && p.volume <= 1 ? p.volume : 1,
      muted: Boolean(p.muted),
      playbackRate:
        typeof p.playbackRate === 'number' && p.playbackRate >= 0.5 && p.playbackRate <= 2
          ? p.playbackRate
          : 1,
      subtitleSize: p.subtitleSize === 'sm' || p.subtitleSize === 'lg' ? p.subtitleSize : 'md',
      quality:
        p.quality === 'original' ||
        p.quality === '2160p' ||
        p.quality === '1080p' ||
        p.quality === '720p' ||
        p.quality === '480p'
          ? p.quality
          : 'auto'
    }
  } catch {
    return { ...DEFAULT_PREFS }
  }
}

export function savePlayerPrefs(prefs: PlayerPrefs): void {
  try {
    localStorage.setItem(PREFS_KEY, JSON.stringify(prefs))
  } catch {
    // ignore storage quota errors
  }
}

export function formatTime(sec: number): string {
  if (!Number.isFinite(sec) || sec < 0) return '00:00'
  const total = Math.floor(sec)
  const h = Math.floor(total / 3600)
  const m = Math.floor((total % 3600) / 60)
  const s = total % 60
  const pad = (n: number) => String(n).padStart(2, '0')
  return h > 0 ? `${h}:${pad(m)}:${pad(s)}` : `${pad(m)}:${pad(s)}`
}

export function canBrowserDirectPlay(params: {
  container: string
  videoCodec: string
  audioCodec: string
  dynamicRange?: string
  videoEl: HTMLVideoElement | null
}): boolean {
  const c = (params.container || '').toLowerCase()
  const vc = (params.videoCodec || '').toLowerCase()
  const ac = (params.audioCodec || '').toLowerCase()
  const dr = (params.dynamicRange || '').toUpperCase()

  if (dr === 'DOVI_P5') return false

  const directContainers = ['mp4', 'm4v', 'mov', 'webm']
  if (!directContainers.includes(c)) return false

  const unsupportedAudio = ['dts', 'dca', 'truehd', 'mlp', 'ac3', 'eac3', 'pcm_bluray', 'pcm_s24le']
  if (ac && unsupportedAudio.some((u) => ac.includes(u))) return false

  const el = params.videoEl || (typeof document !== 'undefined' ? document.createElement('video') : null)
  if (!el) return vc === '' || vc === 'h264' || vc === 'avc' || vc === 'avc1'

  if (c === 'webm') {
    if (vc.includes('vp9')) return el.canPlayType('video/webm; codecs="vp9, opus"') !== ''
    if (vc.includes('av1')) return el.canPlayType('video/webm; codecs="av01.0.04M.08, opus"') !== ''
    return el.canPlayType('video/webm') !== ''
  }

  if (vc === '' || vc === 'h264' || vc === 'avc' || vc === 'avc1') {
    return el.canPlayType('video/mp4; codecs="avc1.640028"') !== ''
  }
  if (vc === 'hevc' || vc === 'h265' || vc === 'hev1' || vc === 'hvc1') {
    return (
      el.canPlayType('video/mp4; codecs="hvc1.1.6.L120.90"') !== '' ||
      el.canPlayType('video/mp4; codecs="hev1.1.6.L120.90"') !== ''
    )
  }
  if (vc === 'av1' || vc === 'av01') {
    return el.canPlayType('video/mp4; codecs="av01.0.08M.08"') !== ''
  }
  return false
}
