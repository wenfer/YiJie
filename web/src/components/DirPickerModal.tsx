import React, { useEffect, useState } from 'react'
import { createPortal } from 'react-dom'
import { api } from '../lib/api'

interface DirEntry {
  name: string
  path: string
}

interface BrowseResp {
  path: string
  parent: string
  roots: string[]
  entries: DirEntry[]
}

interface Props {
  open: boolean
  initialPath?: string
  mode?: 'setup' | 'system'
  title?: string
  onSelect: (path: string) => void
  onClose: () => void
}

export default function DirPickerModal({
  open,
  initialPath = '',
  mode = 'system',
  title = '选择服务器目录',
  onSelect,
  onClose
}: Props) {
  const [currentPath, setCurrentPath] = useState('/')
  const [pathInput, setPathInput] = useState('/')
  const [parentPath, setParentPath] = useState('')
  const [roots, setRoots] = useState<string[]>(['/'])
  const [entries, setEntries] = useState<DirEntry[]>([])
  const [showHidden, setShowHidden] = useState(false)
  const [loading, setLoading] = useState(false)
  const [err, setErr] = useState('')

  const endpoint = mode === 'setup' ? '/api/v1/setup/browse-dirs' : '/api/v1/system/browse-dirs'

  const loadDir = async (target: string, hidden = showHidden, fallbackRoot = false) => {
    setLoading(true)
    setErr('')
    try {
      const qs = new URLSearchParams()
      if (target) qs.set('path', target)
      if (hidden) qs.set('show_hidden', '1')
      const res: BrowseResp = await api(`${endpoint}?${qs.toString()}`)
      setCurrentPath(res.path || '/')
      setPathInput(res.path || '/')
      setParentPath(res.parent || '')
      setRoots(Array.isArray(res.roots) && res.roots.length > 0 ? res.roots : ['/'])
      setEntries(Array.isArray(res.entries) ? res.entries : [])
    } catch (e: any) {
      if (fallbackRoot && target !== '/') {
        await loadDir('/', hidden, false)
        return
      }
      setErr(e.message || '读取目录失败')
    } finally {
      setLoading(false)
    }
  }

  useEffect(() => {
    if (!open) return
    const start = initialPath.trim() || '/'
    loadDir(start, showHidden, start !== '/').catch(() => {})
  }, [open])

  useEffect(() => {
    if (!open) return
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') onClose()
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [open, onClose])

  if (!open) return null

  return createPortal(
    <div
      className="modal-backdrop"
      role="dialog"
      aria-modal="true"
      aria-label={title}
      onClick={(e) => {
        if (e.target === e.currentTarget) onClose()
      }}
    >
      <div className="modal-dialog">
        <div className="modal-header">
          <div>
            <h2 className="modal-title">{title}</h2>
            <p className="modal-subtitle">浏览并选择服务器上的目录路径</p>
          </div>
          <button type="button" className="modal-close" aria-label="关闭" onClick={onClose}>
            ×
          </button>
        </div>

        <div className="row" style={{ gap: 6, flexWrap: 'wrap' }}>
          <span className="muted" style={{ fontSize: 12 }}>快捷入口：</span>
          {roots.map((r) => (
            <button
              key={r}
              type="button"
              onClick={() => loadDir(r)}
              style={{
                minHeight: 30,
                padding: '4px 10px',
                fontSize: 12,
                borderColor: currentPath === r ? 'var(--primary)' : undefined,
                color: currentPath === r ? 'var(--primary)' : undefined
              }}
            >
              {r}
            </button>
          ))}
        </div>

        <div className="input-action-row" style={{ marginTop: 0 }}>
          <button
            type="button"
            disabled={!parentPath || loading}
            onClick={() => parentPath && loadDir(parentPath)}
          >
            ↑ 上级
          </button>
          <input
            value={pathInput}
            onChange={(e) => setPathInput(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === 'Enter') {
                e.preventDefault()
                loadDir(pathInput.trim() || '/')
              }
            }}
            placeholder="/media"
          />
          <button
            type="button"
            disabled={loading}
            onClick={() => loadDir(pathInput.trim() || '/')}
          >
            跳转
          </button>
        </div>

        <div className="row" style={{ justifyContent: 'space-between' }}>
          <label className="row" style={{ gap: 6, fontSize: 12, cursor: 'pointer' }}>
            <input
              type="checkbox"
              checked={showHidden}
              onChange={(e) => {
                const next = e.target.checked
                setShowHidden(next)
                loadDir(currentPath, next)
              }}
              style={{ width: 'auto', minHeight: 'auto' }}
            />
            显示隐藏目录（以 . 开头）
          </label>
          <span className="muted" style={{ fontSize: 12 }}>
            共 {entries.length} 个子目录
          </span>
        </div>

        {err && (
          <div className="alert err" style={{ margin: 0 }}>
            {err}
          </div>
        )}

        <div className="dir-picker-list">
          {loading ? (
            <div style={{ padding: 16, color: 'var(--text-secondary)', fontSize: 13 }}>
              正在读取目录...
            </div>
          ) : entries.length === 0 ? (
            <div style={{ padding: 16, color: 'var(--text-secondary)', fontSize: 13 }}>
              当前目录下无子目录，可直接点击下方「选择此目录」。
            </div>
          ) : (
            entries.map((item) => (
              <button
                key={item.path}
                type="button"
                className="dir-picker-item"
                onClick={() => loadDir(item.path)}
              >
                <span style={{ overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>
                  📁 {item.name}
                </span>
                <span className="muted" style={{ fontSize: 12, flexShrink: 0 }}>
                  进入 ›
                </span>
              </button>
            ))
          )}
        </div>

        <div className="inset-panel" style={{ fontSize: 13 }}>
          当前目录：<code>{currentPath}</code>
        </div>

        <div className="modal-footer" style={{ justifyContent: 'flex-end', paddingTop: 12 }}>
          <button type="button" onClick={onClose}>
            取消
          </button>
          <button
            type="button"
            className="primary"
            onClick={() => {
              onSelect(currentPath)
              onClose()
            }}
          >
            选择此目录
          </button>
        </div>
      </div>
    </div>,
    document.body
  )
}
