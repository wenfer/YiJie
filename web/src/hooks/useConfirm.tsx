import React, { createContext, useCallback, useContext, useRef, useState } from 'react'
import Modal from '../components/Modal'

export interface ConfirmOptions {
  title: string
  message?: string
  confirmLabel?: string
  cancelLabel?: string
  destructive?: boolean
}

type ConfirmFn = (opts: ConfirmOptions) => Promise<boolean>

const ConfirmContext = createContext<ConfirmFn | null>(null)

export function ConfirmProvider({ children }: { children: React.ReactNode }) {
  const [opts, setOpts] = useState<ConfirmOptions | null>(null)
  const resolverRef = useRef<((ok: boolean) => void) | null>(null)
  const cancelRef = useRef<HTMLButtonElement | null>(null)

  const settle = useCallback((accepted: boolean) => {
    const resolve = resolverRef.current
    resolverRef.current = null
    setOpts(null)
    if (resolve) resolve(accepted)
  }, [])

  const confirm = useCallback<ConfirmFn>((nextOpts) => {
    if (resolverRef.current) {
      resolverRef.current(false)
      resolverRef.current = null
    }
    setOpts(nextOpts)
    return new Promise<boolean>((resolve) => {
      resolverRef.current = resolve
    })
  }, [])

  return (
    <ConfirmContext.Provider value={confirm}>
      {children}
      <Modal
        open={Boolean(opts)}
        title={opts?.title || '确认操作'}
        width="min(420px, 100%)"
        dismissOnBackdrop={false}
        initialFocusRef={cancelRef}
        onClose={() => settle(false)}
        footer={
          <>
            <button
              ref={cancelRef}
              type="button"
              onClick={() => settle(false)}
            >
              {opts?.cancelLabel || '取消'}
            </button>
            <button
              type="button"
              className={opts?.destructive ? 'danger-solid' : 'primary'}
              onClick={() => settle(true)}
            >
              {opts?.confirmLabel || '确认'}
            </button>
          </>
        }
      >
        {opts?.message && <p className="confirm-dialog-message">{opts.message}</p>}
      </Modal>
    </ConfirmContext.Provider>
  )
}

export function useConfirm(): ConfirmFn {
  const ctx = useContext(ConfirmContext)
  if (!ctx) {
    return async (opts) => window.confirm(opts.message ? `${opts.title}\n\n${opts.message}` : opts.title)
  }
  return ctx
}
