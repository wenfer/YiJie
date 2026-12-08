import React, { createContext, useCallback, useContext, useEffect, useMemo, useRef, useState } from 'react'

/**
 * Toast 系统：右下角浮动通知胶囊，支持悬停/聚焦暂停计时与显式关闭。
 * 用法：const toast = useToast(); toast.ok('已保存'); toast.err(e.message)
 */

export type ToastKind = 'ok' | 'err' | 'info'

interface ToastItem {
  id: number
  kind: ToastKind
  text: string
  leaving: boolean
  durationMs: number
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
  const timers = useRef<Map<number, number>>(new Map())
  const leaveTimers = useRef<Map<number, number>>(new Map())

  const clearTimer = useCallback((id: number) => {
    const t = timers.current.get(id)
    if (t !== undefined) {
      window.clearTimeout(t)
      timers.current.delete(id)
    }
    const lt = leaveTimers.current.get(id)
    if (lt !== undefined) {
      window.clearTimeout(lt)
      leaveTimers.current.delete(id)
    }
  }, [])

  const remove = useCallback(
    (id: number) => {
      clearTimer(id)
      setItems((cur) => cur.map((t) => (t.id === id ? { ...t, leaving: true } : t)))
      const handle = window.setTimeout(() => {
        leaveTimers.current.delete(id)
        setItems((cur) => cur.filter((t) => t.id !== id))
      }, LEAVE_MS)
      leaveTimers.current.set(id, handle)
    },
    [clearTimer]
  )

  const scheduleDismiss = useCallback(
    (id: number, durationMs: number) => {
      clearTimer(id)
      const handle = window.setTimeout(() => remove(id), durationMs)
      timers.current.set(id, handle)
    },
    [clearTimer, remove]
  )

  useEffect(() => {
    return () => {
      timers.current.forEach((h) => window.clearTimeout(h))
      timers.current.clear()
      leaveTimers.current.forEach((h) => window.clearTimeout(h))
      leaveTimers.current.clear()
    }
  }, [])

  const show = useCallback(
    (text: string, kind: ToastKind = 'info', durationMs = 3200) => {
      const id = ++seq.current
      setItems((cur) => {
        if (cur.length >= 4) {
          for (const evicted of cur.slice(0, cur.length - 3)) {
            clearTimer(evicted.id)
          }
        }
        return [...cur.slice(-3), { id, kind, text, leaving: false, durationMs }]
      })
      scheduleDismiss(id, durationMs)
    },
    [clearTimer, scheduleDismiss]
  )

  const apiRef = useMemo<ToastApi>(
    () => ({
      show,
      ok: (text, d) => show(text, 'ok', d ?? 3200),
      err: (text, d) => show(text, 'err', d ?? 5000)
    }),
    [show]
  )

  return (
    <ToastContext.Provider value={apiRef}>
      {children}
      <div className="toast-viewport" role="region" aria-label="系统通知" aria-live="polite" aria-atomic="false">
        {items.map((t) => (
          <div
            key={t.id}
            className={`toast ${t.kind} ${t.leaving ? 'leaving' : ''}`}
            role={t.kind === 'err' ? 'alert' : 'status'}
            onMouseEnter={() => clearTimer(t.id)}
            onMouseLeave={() => {
              if (!t.leaving) scheduleDismiss(t.id, Math.min(t.durationMs, 2500))
            }}
            onFocus={() => clearTimer(t.id)}
            onBlur={() => {
              if (!t.leaving) scheduleDismiss(t.id, Math.min(t.durationMs, 2500))
            }}
          >
            <span className="toast-dot" aria-hidden="true" />
            <span className="toast-text">{t.text}</span>
            <button
              type="button"
              className="toast-close"
              aria-label="关闭提示"
              onClick={() => remove(t.id)}
            >
              ×
            </button>
          </div>
        ))}
      </div>
    </ToastContext.Provider>
  )
}

export function useToast(): ToastApi {
  const ctx = useContext(ToastContext)
  if (!ctx) {
    return { show: () => {}, ok: () => {}, err: () => {} }
  }
  return ctx
}
