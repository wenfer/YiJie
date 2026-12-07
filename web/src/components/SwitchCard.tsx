import React from 'react'

interface SwitchCardProps {
  title: React.ReactNode
  description?: React.ReactNode
  checked: boolean
  disabled?: boolean
  onChange: (checked: boolean) => void
  compact?: boolean
  className?: string
}

/**
 * 带说明卡片的开关控件，统一使用 role="switch" 与 aria-checked。
 */
export default function SwitchCard({
  title,
  description,
  checked,
  disabled,
  onChange,
  compact = false,
  className = ''
}: SwitchCardProps) {
  const classes = ['toggle-card', compact ? 'compact' : '', className].filter(Boolean).join(' ')
  return (
    <label className={classes}>
      <div>
        <div className="toggle-card-title">{title}</div>
        {description && <div className="toggle-card-desc">{description}</div>}
      </div>
      <input
        type="checkbox"
        role="switch"
        aria-checked={checked}
        className="switch-input"
        checked={checked}
        disabled={disabled}
        onChange={(e) => onChange(e.target.checked)}
      />
    </label>
  )
}
