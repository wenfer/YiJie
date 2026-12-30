/** Shared formatting helpers for Web Cinema & Console surfaces. */

export function formatBytes(bytes?: number): string {
  if (!bytes || bytes <= 0) return '-'
  const units = ['B', 'KB', 'MB', 'GB', 'TB']
  let idx = 0
  let v = bytes
  while (v >= 1024 && idx < units.length - 1) {
    v /= 1024
    idx++
  }
  return `${v >= 10 || idx === 0 ? v.toFixed(0) : v.toFixed(1)} ${units[idx]}`
}

export function formatShortDateTime(raw?: string): string {
  if (!raw) return '-'
  const d = new Date(raw)
  if (Number.isNaN(d.getTime())) return raw
  return d.toLocaleString('zh-CN', {
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
    second: '2-digit',
    hour12: false
  })
}

export function formatAppVersion(raw?: string): string {
  const v = (raw || '').trim()
  if (!v) return ''
  if (v.startsWith('v') || v.toLowerCase() === 'dev') return v
  return `v${v}`
}

export function sortEpisodesDesc<T extends { episode_number?: number | null; title?: string | null }>(
  episodes: readonly T[]
): T[] {
  return [...episodes].sort((a, b) => {
    const diff = Number(b?.episode_number || 0) - Number(a?.episode_number || 0)
    if (diff !== 0) return diff
    return String(b?.title || '').localeCompare(String(a?.title || ''))
  })
}

export function libraryCoverUrl(lib: any): string {
  if (!lib?.id || !lib?.has_cover) return ''
  const tag = lib.cover_tag ? `&tag=${encodeURIComponent(lib.cover_tag)}` : ''
  return `/Items/${lib.id}/Images/Primary?maxWidth=720${tag}`
}

export function formatIntervalMinutes(mins?: number, zeroLabel = '仅手动'): string {
  if (!mins || mins <= 0) return zeroLabel
  if (mins >= 60 && mins % 60 === 0) return `每 ${mins / 60} 小时`
  return `每 ${mins} 分钟`
}

export function formatSourceOrigin(src: any): { text: string; isLocal: boolean } {
  const sk = src?.source_kind || (src?.kind === 'local' ? 'local' : src?.kind === 'live' ? 'live' : 'virtual')
  if (sk === 'local') return { text: '本地', isLocal: true }
  if (sk === 'live') return { text: '直播', isLocal: false }
  if (src?.provider_id && src.provider_id !== 'virtual' && src.provider_id !== 'http') {
    return { text: `云端 · ${src.provider_id}`, isLocal: false }
  }
  return { text: '云端', isLocal: false }
}

export function formatSourceResolution(src: any): string {
  const rawRes = typeof src?.resolution === 'string' ? src.resolution.trim() : ''
  if (rawRes === '2160p') return '4K'
  if (rawRes) return rawRes
  const w = Number(src?.width || 0)
  const h = Number(src?.height || 0)
  if (w >= 3600 || h >= 1800) return '4K'
  if (h >= 1440) return '1440p'
  if (w >= 1800 || h >= 900) return '1080p'
  if (w >= 1200 || h >= 600) return '720p'
  return h > 0 ? `${h}p` : ''
}

export function formatSourceSpec(src: any): string {
  const res = formatSourceResolution(src)
  const codec = src?.video_codec ? String(src.video_codec).toUpperCase() : ''
  return [res, src?.hdr ? 'HDR' : '', codec].filter(Boolean).join(' ')
}
