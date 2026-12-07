import React from 'react'

interface LoadingButtonProps extends React.ButtonHTMLAttributes<HTMLButtonElement> {
  loading?: boolean
  loadingText?: React.ReactNode
}

/**
 * 统一加载态按钮：自动管理 disabled / aria-busy 与内联微调指示器。
 */
export default function LoadingButton({
  loading = false,
  loadingText,
  disabled,
  type = 'button',
  children,
  ...rest
}: LoadingButtonProps) {
  return (
    <button
      {...rest}
      type={type}
      disabled={Boolean(disabled || loading)}
      aria-busy={loading || undefined}
    >
      <span className="btn-content">
        {loading && <span className="spinner" aria-hidden="true" />}
        {loading && loadingText ? loadingText : children}
      </span>
    </button>
  )
}
