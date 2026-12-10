import React, { useEffect, useId, useRef } from 'react'
import { createPortal } from 'react-dom'

interface ModalProps {
  open: boolean
  title: string
  subtitle?: string
  width?: string
  maxHeight?: string
  dismissOnBackdrop?: boolean
  onClose: () => void
  initialFocusRef?: React.RefObject<HTMLElement | null>
  bodyRef?: React.RefObject<HTMLDivElement | null>
  footer?: React.ReactNode
  footerClassName?: string
  children: React.ReactNode
}

const FOCUSABLE_SELECTOR = [
  'a[href]',
  'button:not([disabled])',
  'input:not([disabled]):not([type="hidden"])',
  'select:not([disabled])',
  'textarea:not([disabled])',
  '[tabindex]:not([tabindex="-1"])'
].join(', ')

let openModalCount = 0
let savedBodyOverflow = ''

function getFocusableElements(container: HTMLElement): HTMLElement[] {
  return Array.from(container.querySelectorAll<HTMLElement>(FOCUSABLE_SELECTOR)).filter(
    (el) => el.offsetParent !== null || el.getClientRects().length > 0
  )
}

export default function Modal({
  open,
  title,
  subtitle,
  width = 'min(580px, 100%)',
  maxHeight,
  dismissOnBackdrop = true,
  onClose,
  initialFocusRef,
  bodyRef,
  footer,
  footerClassName,
  children
}: ModalProps) {
  const titleId = useId()
  const backdropRef = useRef<HTMLDivElement | null>(null)
  const dialogRef = useRef<HTMLDivElement | null>(null)
  const onCloseRef = useRef(onClose)
  onCloseRef.current = onClose

  useEffect(() => {
    if (!open) return

    if (openModalCount === 0) {
      savedBodyOverflow = document.body.style.overflow
      document.body.style.overflow = 'hidden'
    }
    openModalCount++

    const prevFocused = document.activeElement as HTMLElement | null

    const raf = window.requestAnimationFrame(() => {
      if (initialFocusRef?.current) {
        initialFocusRef.current.focus()
        return
      }
      const dlg = dialogRef.current
      if (!dlg) return
      const focusables = getFocusableElements(dlg)
      // Prefer first non-close-button control when available so keyboard users land inside the form/actions.
      const firstInput = focusables.find((el) => !el.classList.contains('modal-close'))
      if (firstInput) {
        firstInput.focus()
      } else if (focusables.length > 0) {
        focusables[0].focus()
      } else {
        dlg.focus()
      }
    })

    const onKeyDown = (e: KeyboardEvent) => {
      const backdrops = document.querySelectorAll('.modal-backdrop')
      if (backdrops.length > 0 && backdrops[backdrops.length - 1] !== backdropRef.current) {
        return
      }
      if (e.key === 'Escape') {
        e.preventDefault()
        onCloseRef.current()
        return
      }
      if (e.key === 'Tab') {
        const dlg = dialogRef.current
        if (!dlg) return
        const focusables = getFocusableElements(dlg)
        if (focusables.length === 0) {
          e.preventDefault()
          dlg.focus()
          return
        }
        const first = focusables[0]
        const last = focusables[focusables.length - 1]
        const active = document.activeElement as HTMLElement | null
        if (e.shiftKey) {
          if (!active || active === first || !dlg.contains(active)) {
            e.preventDefault()
            last.focus()
          }
        } else if (!active || active === last || !dlg.contains(active)) {
          e.preventDefault()
          first.focus()
        }
      }
    }

    window.addEventListener('keydown', onKeyDown)
    return () => {
      openModalCount = Math.max(0, openModalCount - 1)
      if (openModalCount === 0) {
        document.body.style.overflow = savedBodyOverflow
      }
      window.cancelAnimationFrame(raf)
      window.removeEventListener('keydown', onKeyDown)
      if (prevFocused && typeof prevFocused.focus === 'function' && prevFocused.isConnected) {
        prevFocused.focus()
      }
    }
  }, [open, initialFocusRef])

  if (!open) return null

  return createPortal(
    <div
      ref={backdropRef}
      className="modal-backdrop"
      role="dialog"
      aria-modal="true"
      aria-labelledby={titleId}
      onClick={(e) => {
        if (dismissOnBackdrop && e.target === e.currentTarget) {
          onCloseRef.current()
        }
      }}
    >
      <div
        ref={dialogRef}
        className="modal-dialog"
        tabIndex={-1}
        style={{ width, ...(maxHeight ? { maxHeight } : {}) }}
      >
        <div className="modal-header">
          <div>
            <h2 id={titleId} className="modal-title">{title}</h2>
            {subtitle && <p className="modal-subtitle">{subtitle}</p>}
          </div>
          <button
            type="button"
            className="modal-close"
            aria-label="关闭"
            onClick={() => onCloseRef.current()}
          >
            ×
          </button>
        </div>
        <div ref={bodyRef} className="modal-body">{children}</div>
        {footer && (
          <div className={footerClassName ? `modal-footer ${footerClassName}` : 'modal-footer'}>
            {footer}
          </div>
        )}
      </div>
    </div>,
    document.body
  )
}
