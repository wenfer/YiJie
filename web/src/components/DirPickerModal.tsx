import React, { useEffect, useState } from 'react'
import { api } from '../lib/api'
import Modal from './Modal'
import { IconLibrary } from './icons'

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
  mode?: 'setup' | 'system' | 'plugin'
  pluginId?: string
  title?: string
  subtitle?: string
  onSelect: (path: string) => void
  onClose: () => void
}

export default function DirPickerModal({
  open,
  initialPath = '',
  mode = 'system',
  pluginId = '',
  title = '选择服务器目录',
  subtitle,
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

  const isPlugin = mode === 'plugin'
  const endpoint = isPlugin
    ? `/api/v1/plugins/${encodeURIComponent(pluginId)}/browse-dirs`
    : mode === 'setup'
      ? '/api/v1/setup/browse-dirs'
      : '/api/v1/system/browse-dirs'

  const loadDir = async (target: string, hidden = showHidden, fallbackRoot = false) => {
    if (isPlugin && !pluginId) return
    setLoading(true)
    setErr('')
    try {
      const qs = new URLSearchParams()
      if (target) qs.set('path', target)
      if (!isPlugin && hidden) qs.set('show_hidden', '1')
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
    setShowHidden(false)
    const start = initialPath.trim() || '/'
    loadDir(start, false, start !== '/').catch(() => {})
  }, [open, pluginId, initialPath, mode])

  return (
    <Modal
      open={open}
      title={title}
      subtitle={subtitle ?? (isPlugin ? `插件：${pluginId}` : undefined)}
      onClose={onClose}
      footer={
        <>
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
        </>
      }
    >
      {!isPlugin && (
        <div className="row" style={{ gap: 6, flexWrap: 'wrap' }}>
          <span className="muted" style={{ fontSize: 12 }}>快捷入口：</span>
          {roots.map((r) => (
            <button
              key={r}
              type="button"
              onClick={() => loadDir(r)}
              style={{
                padding: '4px 10px',
                fontSize: 12,
                borderColor: currentPath === r ? 'var(--primary)' : undefined,
                color: currentPath === r ? 'var(--primary-text)' : undefined
              }}
            >
              {r}
            </button>
          ))}
        </div>
      )}

        <div className="input-action-row" style={{ marginTop: 0 }}>
          {isPlugin && (
            <button type="button" disabled={loading || currentPath === '/'} onClick={() => loadDir('/')}>
              根目录 /
            </button>
          )}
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
                if (e.nativeEvent.isComposing || e.keyCode === 229) return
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

        <div className="row" style={{ justifyContent: isPlugin ? 'flex-end' : 'flex-start' }}>
          {!isPlugin && (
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
              显示隐藏目录
            </label>
          )}
        </div>

        {err && (
          <div className="alert err" style={{ margin: 0 }}>
            {err}
          </div>
        )}

        <div className="dir-picker-list">
          {loading ? (
            <div style={{ padding: 16, color: 'var(--text-secondary)', fontSize: 13 }}>
              正在读取目录…
            </div>
          ) : entries.length === 0 ? (
            <div style={{ padding: 16, color: 'var(--text-secondary)', fontSize: 13 }}>
              无子目录
            </div>
          ) : (
            entries.map((item) => (
              <button
                key={item.path}
                type="button"
                className="dir-picker-item"
                onClick={() => loadDir(item.path)}
              >
                <span className="row" style={{ gap: 6, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>
                  <IconLibrary size={14} />
                  <span>{item.name}</span>
                </span>
                <span className="muted" style={{ fontSize: 12, flexShrink: 0 }}>
                  ›
                </span>
              </button>
            ))
          )}
        </div>

        <div className="inset-panel" style={{ fontSize: 13 }}>
          当前目录：<code>{currentPath}</code>
        </div>
    </Modal>
  )
}
