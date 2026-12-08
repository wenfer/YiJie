export interface VttCue {
  start: number
  end: number
  text: string
}

function parseVttTimestamp(raw: string): number {
  const s = raw.trim().replace(',', '.')
  const parts = s.split(':')
  if (parts.length === 2) {
    const m = parseFloat(parts[0])
    const sec = parseFloat(parts[1])
    return Number.isFinite(m) && Number.isFinite(sec) ? m * 60 + sec : NaN
  }
  if (parts.length === 3) {
    const h = parseFloat(parts[0])
    const m = parseFloat(parts[1])
    const sec = parseFloat(parts[2])
    return Number.isFinite(h) && Number.isFinite(m) && Number.isFinite(sec)
      ? h * 3600 + m * 60 + sec
      : NaN
  }
  return NaN
}

function stripCueMarkup(raw: string): string {
  return raw
    .replace(/<br\s*\/?>/gi, '\n')
    .replace(/<\/?[a-zA-Z][^>]*>/g, '')
    .replace(/&nbsp;/g, ' ')
    .replace(/&amp;/g, '&')
    .replace(/&lt;/g, '<')
    .replace(/&gt;/g, '>')
    .trim()
}

export function parseWebVTT(vtt: string): VttCue[] {
  const normalized = vtt.replace(/^\uFEFF/, '').replace(/\r\n?/g, '\n')
  const blocks = normalized.split(/\n{2,}/)
  const cues: VttCue[] = []

  for (const block of blocks) {
    const lines = block.split('\n')
    let arrowIdx = -1
    for (let i = 0; i < lines.length; i++) {
      if (lines[i].includes('-->')) {
        arrowIdx = i
        break
      }
    }
    if (arrowIdx < 0) continue

    const arrowLine = lines[arrowIdx]
    const [left, rightWithSettings] = arrowLine.split('-->')
    if (!left || !rightWithSettings) continue
    const right = rightWithSettings.trim().split(/\s+/)[0]
    const start = parseVttTimestamp(left)
    const end = parseVttTimestamp(right)
    if (!Number.isFinite(start) || !Number.isFinite(end) || end <= start) continue

    const text = stripCueMarkup(lines.slice(arrowIdx + 1).join('\n'))
    if (!text) continue
    cues.push({ start, end, text })
  }
  return cues
}

export function findActiveCues(cues: VttCue[], mediaTimeSec: number): VttCue[] {
  if (!cues.length || !Number.isFinite(mediaTimeSec)) return []
  const out: VttCue[] = []
  for (let i = 0; i < cues.length; i++) {
    const c = cues[i]
    if (mediaTimeSec >= c.start && mediaTimeSec <= c.end) {
      out.push(c)
    }
  }
  return out
}
