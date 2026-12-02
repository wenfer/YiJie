import React, { createContext, useCallback, useContext, useRef, useState } from 'react'

/**
 * Toast 系统：顶部下滑玻璃胶囊，成功/错误左侧语义色圆点。
 * 用法：const toast = useToast(); toast.ok('已保存'); toast.err(e.message)
 */

export type ToastKind = 'ok' | 'err' | 'info'
interface ToastItem {
  id: number
  kind: ToastKind
  text: string
  leaving: boolean
}

interface ToastApi {
  show: (text: string, kind?: ToastKind, durationMs?: number) => void
  ok: (text: string, durationMs?: number) => void
  err: (text: string, durationMs?: number) => void
}

const ToastContext = createContext<ToastApi | null>(null)

const LEAVE_MS = 200

export function ToastProvider({ children }: { children: React.ReactNode }) {
  const [items, setItems] = useState<ToastItem[]>([])
  const seq = useRef(0)

  const remove = useCallback((id: number) => {
    // 先标记 leaving 播放退出动画，再真正移除
    setItems((cur) => cur.map((t) => (t.id === id ? { ...t, leaving: true } : t)))
    setTimeout(() => {
      setItems((cur) => cur.filter((t) => t.id !== id))
    }, LEAVE_MS)
  }, [])

  const show = useCallback(
    (text: string, kind: ToastKind = 'info', durationMs = 2600) => {
      const id = ++seq.current
      setItems((cur) => [...cur.slice(-3), { id, kind, text, leaving: false }])
      setTimeout(() => remove(id), durationMs)
    },
    [remove]
  )

  const apiRef: ToastApi = {
    show,
    ok: (text, d) => show(text, 'ok', d),
    err: (text, d) => show(text, 'err', d ?? 3600)
  }

  return (
    <ToastContext.Provider value={apiRef}>
      {children}
      <div className="toast-viewport" aria-live="polite" aria-atomic="false">
        {items.map((t) => (
          <div
            key={t.id}
            className={`toast ${t.kind} ${t.leaving ? 'leaving' : ''}`}
            role={t.kind === 'err' ? 'alert' : 'status'}
          >
            <span className="toast-dot" aria-hidden="true" />
            <span>{t.text}</span>
          </div>
        ))}
      </div>
    </ToastContext.Provider>
  )
}

export function useToast(): ToastApi {
  const ctx = useContext(ToastContext)
  if (!ctx) {
    // 未包裹 Provider 时降级为 no-op，避免崩溃
    return { show: () => {}, ok: () => {}, err: () => {} }
  }
  return ctx
}
