import React, { useRef } from 'react'

export interface SegmentedOption<T extends string> {
  value: T
  label: React.ReactNode
  disabled?: boolean
}

interface SegmentedControlProps<T extends string> {
  options: ReadonlyArray<SegmentedOption<T>>
  value: T
  onChange: (value: T) => void
  variant?: 'tabs' | 'radio'
  size?: 'inline' | 'full'
  ariaLabel?: string
  className?: string
}

/**
 * 可复用的分段切换 / 标签页控件：
 * 内置 WAI-ARIA role/aria-selected/aria-checked 与左右方向键/Home/End  roving focus。
 */
export default function SegmentedControl<T extends string>({
  options,
  value,
  onChange,
  variant = 'tabs',
  size = 'inline',
  ariaLabel,
  className = ''
}: SegmentedControlProps<T>) {
  const btnRefs = useRef<Array<HTMLButtonElement | null>>([])

  const containerRole = variant === 'tabs' ? 'tablist' : 'radiogroup'
  const itemRole = variant === 'tabs' ? 'tab' : 'radio'
  const baseClass = size === 'full' ? 'segmented-full' : 'segmented-inline'
  const classes = className ? `${baseClass} ${className}` : baseClass

  const findNextEnabled = (startIndex: number, step: number): number => {
    const len = options.length
    if (len === 0) return -1
    for (let i = 1; i <= len; i++) {
      const idx = (startIndex + i * step + len) % len
      if (!options[idx].disabled) return idx
    }
    return -1
  }

  const handleKeyDown = (e: React.KeyboardEvent<HTMLButtonElement>, idx: number) => {
    let targetIdx = -1
    if (e.key === 'ArrowRight' || e.key === 'ArrowDown') {
      targetIdx = findNextEnabled(idx, 1)
    } else if (e.key === 'ArrowLeft' || e.key === 'ArrowUp') {
      targetIdx = findNextEnabled(idx, -1)
    } else if (e.key === 'Home') {
      targetIdx = options.findIndex((opt) => !opt.disabled)
    } else if (e.key === 'End') {
      for (let i = options.length - 1; i >= 0; i--) {
        if (!options[i].disabled) {
          targetIdx = i
          break
        }
      }
    }
    if (targetIdx >= 0 && targetIdx !== idx) {
      e.preventDefault()
      const nextOpt = options[targetIdx]
      onChange(nextOpt.value)
      btnRefs.current[targetIdx]?.focus()
    }
  }

  return (
    <div className={classes} role={containerRole} aria-label={ariaLabel}>
      {options.map((opt, idx) => {
        const active = opt.value === value
        return (
          <button
            key={opt.value}
            ref={(el) => {
              btnRefs.current[idx] = el
            }}
            type="button"
            role={itemRole}
            aria-selected={variant === 'tabs' ? active : undefined}
            aria-checked={variant === 'radio' ? active : undefined}
            tabIndex={active ? 0 : -1}
            disabled={opt.disabled}
            className={active ? 'active' : ''}
            onClick={() => onChange(opt.value)}
            onKeyDown={(e) => handleKeyDown(e, idx)}
          >
            {opt.label}
          </button>
        )
      })}
    </div>
  )
}
