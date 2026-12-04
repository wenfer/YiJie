import React from 'react'

/**
 * SF Symbols 风格线性图标（1.8px 描边，currentColor）。
 * 仅内联 SVG，零外部依赖。
 */

interface IconProps {
  size?: number
  className?: string
  filled?: boolean
}

function base(size: number | undefined, className: string | undefined, children: React.ReactNode) {
  return (
    <svg
      className={className ? `nav-icon ${className}` : 'nav-icon'}
      width={size ?? 22}
      height={size ?? 22}
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth="1.8"
      strokeLinecap="round"
      strokeLinejoin="round"
      aria-hidden="true"
    >
      {children}
    </svg>
  )
}

export const IconGauge = (p: IconProps) =>
  base(p.size, p.className, (
    <>
      <path
        d="M12 4a9 9 0 0 1 9 9c0 2.4-1 4.6-2.5 6.2-.4.5-1.1.8-1.7.8H7.2c-.6 0-1.3-.3-1.7-.8A8.9 8.9 0 0 1 3 13a9 9 0 0 1 9-9Z"
        fill={p.filled ? 'currentColor' : 'none'}
        fillOpacity={p.filled ? '0.18' : undefined}
      />
      <path d="M12 13l3.5-3.5" />
      <circle cx="12" cy="13" r="1.6" fill={p.filled ? 'currentColor' : 'none'} />
    </>
  ))

export const IconLibrary = (p: IconProps) =>
  base(p.size, p.className, (
    <>
      <rect x="3" y="4" width="5" height="16" rx="1.2" fill={p.filled ? 'currentColor' : 'none'} fillOpacity={p.filled ? '0.2' : undefined} />
      <rect x="10" y="4" width="5" height="16" rx="1.2" fill={p.filled ? 'currentColor' : 'none'} fillOpacity={p.filled ? '0.2' : undefined} />
      <path d="M17.5 5.2l3.6 13.3c.2.7-.2 1.3-.9 1.5l-1.5.4" />
    </>
  ))

export const IconOrganize = (p: IconProps) =>
  base(p.size, p.className, (
    <>
      <rect x="3" y="3" width="18" height="18" rx="3" fill={p.filled ? 'currentColor' : 'none'} fillOpacity={p.filled ? '0.16' : undefined} />
      <path d="M8 8v8M8 8L6 10M8 8l2 2" />
      <path d="M16 16V8M16 16l2-2M16 16l-2-2" />
    </>
  ))

export const IconCloud = (p: IconProps) =>
  base(p.size, p.className, (
    <>
      <path d="M7 18a4 4 0 0 1-.6-7.9A5.5 5.5 0 0 1 17 8.7 4.2 4.2 0 0 1 17 18H7Z" />
      <path d="M12 11v6M9.5 13.5L12 11l2.5 2.5" />
    </>
  ))

export const IconPuzzle = (p: IconProps) =>
  base(p.size, p.className, (
    <>
      <path d="M9 4h4v2.5a1.8 1.8 0 1 0 3.6 0V4H20v5h-2.5a1.8 1.8 0 1 0 0 3.6H20V20h-6v-2.5a1.8 1.8 0 1 0-3.6 0V20H4v-5h2.5a1.8 1.8 0 1 0 0-3.6H4V4h5Z" />
    </>
  ))

export const IconPlay = (p: IconProps) =>
  base(p.size, p.className, (
    <>
      <rect x="3" y="4" width="18" height="13" rx="2.5" fill={p.filled ? 'currentColor' : 'none'} fillOpacity={p.filled ? '0.16' : undefined} />
      <path d="M10.5 8.2l4.3 2.5-4.3 2.5V8.2Z" fill="currentColor" stroke="none" />
      <path d="M8 21h8" />
    </>
  ))

export const IconUsers = (p: IconProps) =>
  base(p.size, p.className, (
    <>
      <circle cx="9" cy="8" r="3.4" />
      <path d="M3.5 20c.5-3.4 2.8-5.4 5.5-5.4s5 2 5.5 5.4" />
      <path d="M15.5 5.4a3.4 3.4 0 0 1 0 5.9" />
      <path d="M17.5 14.9c1.8.7 2.8 2.3 3 5.1" />
    </>
  ))

export const IconGear = (p: IconProps) =>
  base(p.size, p.className, (
    <>
      <circle cx="12" cy="12" r="3.2" />
      <path d="M12 2.8l1.2 2.7 2.9-.6 1 2.8 2.8 1-.6 2.9 1.9 2.4-1.9 2.4.6 2.9-2.8 1-1 2.8-2.9-.6L12 21.2l-1.2-2.7-2.9.6-1-2.8-2.8-1 .6-2.9L2.8 12l1.9-2.4-.6-2.9 2.8-1 1-2.8 2.9.6L12 2.8Z" />
    </>
  ))

export const IconMore = (p: IconProps) =>
  base(p.size, p.className, (
    <>
      {p.filled && <circle cx="12" cy="12" r="9.5" fill="currentColor" fillOpacity="0.16" stroke="none" />}
      <circle cx="5" cy="12" r="1.7" fill="currentColor" stroke="none" />
      <circle cx="12" cy="12" r="1.7" fill="currentColor" stroke="none" />
      <circle cx="19" cy="12" r="1.7" fill="currentColor" stroke="none" />
    </>
  ))

export const IconChevron = (p: IconProps) =>
  base(p.size, p.className, (
    <path d="M9 5l7 7-7 7" />
  ))

export const IconLogout = (p: IconProps) =>
  base(p.size, p.className, (
    <>
      <path d="M14 4h4a2 2 0 0 1 2 2v12a2 2 0 0 1-2 2h-4" />
      <path d="M10 8l-4 4 4 4M6 12h9" />
    </>
  ))

export const IconInbox = (p: IconProps) =>
  base(p.size, p.className, (
    <>
      <path d="M4 13l2.5-7A2 2 0 0 1 8.4 4.6h7.2a2 2 0 0 1 1.9 1.4L20 13v5a2 2 0 0 1-2 2H6a2 2 0 0 1-2-2v-5Z" />
      <path d="M4 13h4l1.5 2.5h5L16 13h4" />
    </>
  ))

export const IconScrape = (p: IconProps) =>
  base(p.size, p.className, (
    <>
      <circle cx="10.5" cy="10.5" r="6" />
      <path d="M15 15l5 5" />
      <path d="M10.5 7.5v6M7.5 10.5h6" />
    </>
  ))

export const IconTV = (p: IconProps) =>
  base(p.size, p.className, (
    <>
      <rect x="3" y="6.5" width="18" height="12.5" rx="2.2" />
      <path d="M8.5 3.5L12 6.5l3.5-3" />
      <path d="M8 21h8" />
    </>
  ))

export const IconSidebarToggle = (p: IconProps) =>
  base(p.size, p.className, (
    <>
      <rect x="3" y="4" width="18" height="16" rx="2.5" />
      <path d="M9 4v16" />
    </>
  ))
