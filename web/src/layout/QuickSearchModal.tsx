import React, { useEffect, useRef, useState } from 'react'
import Modal from '../components/Modal'
import { api, isAbortError } from '../lib/api'
import { mediaTypeLabel } from '../lib/labels'
import { IconPlayTriangle } from '../components/icons'

interface QuickSearchItem {
  id: string
  title: string
  type: string
  year?: number
  has_poster?: boolean
  updated_at?: string
  missing?: boolean
}

interface QuickSearchModalProps {
  open: boolean
  onClose: () => void
  onSelectItem: (itemId: string) => void
  onPlayItem: (itemId: string) => void
  onSearchInDiscover: (query: string) => void
}

export default function QuickSearchModal({
  open,
  onClose,
  onSelectItem,
  onPlayItem,
  onSearchInDiscover
}: QuickSearchModalProps) {
  const [query, setQuery] = useState('')
  const [results, setResults] = useState<QuickSearchItem[]>([])
  const [loading, setLoading] = useState(false)
  const inputRef = useRef<HTMLInputElement | null>(null)

  useEffect(() => {
    if (!open) {
      setQuery('')
      setResults([])
      return
    }
    const q = query.trim()
    if (!q) {
      setResults([])
      setLoading(false)
      return
    }
    const controller = new AbortController()
    const timer = window.setTimeout(() => {
      setLoading(true)
      const params = new URLSearchParams({ q, limit: '10', offset: '0' })
      api<{ items?: QuickSearchItem[] }>(`/api/v1/items?${params.toString()}`, {
        signal: controller.signal
      })
        .then((res) => {
          if (!controller.signal.aborted) {
            setResults(Array.isArray(res?.items) ? res.items : [])
          }
        })
        .catch((err) => {
          if (!isAbortError(err) && !controller.signal.aborted) {
            setResults([])
          }
        })
        .finally(() => {
          if (!controller.signal.aborted) setLoading(false)
        })
    }, 180)

    return () => {
      window.clearTimeout(timer)
      controller.abort()
    }
  }, [open, query])

  const trimmed = query.trim()

  return (
    <Modal
      open={open}
      title="快速搜索"
      width="min(560px, 100%)"
      initialFocusRef={inputRef}
      onClose={onClose}
    >
      <div className="cinema-quick-search-body">
      <form
        onSubmit={(e) => {
          e.preventDefault()
          if (!trimmed) return
          onClose()
          onSearchInDiscover(trimmed)
        }}
      >
        <input
          ref={inputRef}
          type="search"
          value={query}
          onChange={(e) => setQuery(e.target.value)}
          placeholder="搜索片库影片，或按回车前往发现检索"
          aria-label="搜索片库与发现"
        />
      </form>

      {!trimmed ? (
        <div className="muted" style={{ fontSize: 'var(--c-text-meta)', padding: '8px 2px' }}>
          输入片名即时查找片库内容，按回车可在发现页全网检索
        </div>
      ) : loading ? (
        <div className="muted" style={{ fontSize: 'var(--c-text-meta)', padding: '10px 2px' }}>
          正在搜索…
        </div>
      ) : (
        <div className="cinema-quick-results" role="list" aria-label="片库搜索结果">
          {results.map((it) => (
            <div key={it.id} className="cinema-quick-row" role="listitem">
              <button
                type="button"
                style={{
                  display: 'flex',
                  alignItems: 'center',
                  gap: 12,
                  flex: 1,
                  minWidth: 0,
                  border: 0,
                  background: 'transparent',
                  padding: 0,
                  textAlign: 'left',
                  color: 'inherit'
                }}
                onClick={() => {
                  onClose()
                  onSelectItem(it.id)
                }}
              >
                {it.has_poster ? (
                  <img
                    src={`/Items/${encodeURIComponent(it.id)}/Images/Primary?maxWidth=120`}
                    alt=""
                    width={36}
                    height={54}
                    className="cinema-quick-thumb"
                  />
                ) : (
                  <div className="cinema-quick-thumb" aria-hidden="true" />
                )}
                <div className="cinema-quick-info">
                  <div className="cinema-quick-title">{it.title}</div>
                  <div className="cinema-quick-sub">
                    {[it.year ? String(it.year) : '', mediaTypeLabel(it.type)]
                      .filter(Boolean)
                      .join('  ')}
                  </div>
                </div>
              </button>
              {!it.missing && (
                <button
                  type="button"
                  className="cinema-quick-play"
                  aria-label={`播放 ${it.title}`}
                  onClick={() => {
                    onClose()
                    onPlayItem(it.id)
                  }}
                >
                  <IconPlayTriangle size={14} />
                </button>
              )}
            </div>
          ))}

          {results.length === 0 && (
            <div className="muted" style={{ fontSize: 'var(--c-text-meta)', padding: '8px 2px' }}>
              本地片库暂无匹配结果
            </div>
          )}

          <button
            type="button"
            className="primary"
            style={{ marginTop: 6 }}
            onClick={() => {
              onClose()
              onSearchInDiscover(trimmed)
            }}
          >
            在发现页搜索「{trimmed}」
          </button>
        </div>
      )}
      </div>
    </Modal>
  )
}
