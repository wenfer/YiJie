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
