import React from 'react'

interface EmptyStateProps {
  title: React.ReactNode
  description?: React.ReactNode
  icon?: React.ReactNode
  actions?: React.ReactNode
  className?: string
}

/**
 * 统一空态占位控件。
 */
export default function EmptyState({
  title,
  description,
  icon,
  actions,
  className = ''
}: EmptyStateProps) {
  const classes = className ? `empty-state ${className}` : 'empty-state'
  return (
    <div className={classes}>
      {icon}
      <div style={{ fontWeight: 600, color: 'var(--text)' }}>{title}</div>
      {description && <div style={{ marginTop: 4 }}>{description}</div>}
      {actions && <div className="empty-state-actions">{actions}</div>}
    </div>
  )
}
