import React, { useMemo, useState } from 'react'

interface PaginationProps {
  page: number
  totalPages: number
  totalItems: number
  pageSize: number
  itemUnit?: string
  onPageChange: (nextPage: number) => void
  showJump?: boolean
}

type PageToken = number | 'ellipsis'

function buildPageTokens(current: number, total: number): PageToken[] {
  if (total <= 7) {
    return Array.from({ length: total }, (_, i) => i + 1)
  }
  const tokens: PageToken[] = [1]
  const start = Math.max(2, current - 1)
  const end = Math.min(total - 1, current + 1)
  if (start > 2) tokens.push('ellipsis')
  for (let p = start; p <= end; p++) tokens.push(p)
  if (end < total - 1) tokens.push('ellipsis')
  tokens.push(total)
  return tokens
}

/**
 * 通用分页控件（1-based）：展示条目区间、页码按钮及可选快速跳转。
 */
export default function Pagination({
  page,
  totalPages,
  totalItems,
  pageSize,
  itemUnit = '条',
  onPageChange,
  showJump = true
}: PaginationProps) {
  const [jumpInput, setJumpInput] = useState('')

  const safeTotalPages = Math.max(1, totalPages)
  const safePage = Math.min(Math.max(1, page), safeTotalPages)
  const startIdx = totalItems === 0 ? 0 : (safePage - 1) * pageSize + 1
  const endIdx = Math.min(totalItems, safePage * pageSize)

  const pageNumbers = useMemo(
    () => buildPageTokens(safePage, safeTotalPages),
    [safePage, safeTotalPages]
  )

  if (totalItems <= 0) return null

  const go = (target: number) => {
    const clamped = Math.min(Math.max(1, target), safeTotalPages)
    if (clamped !== safePage) {
      onPageChange(clamped)
    }
  }

  return (
    <div className="pagination-bar">
      <span className="muted" style={{ fontSize: 'var(--text-xs)' }}>
        显示第 {startIdx}–{endIdx} {itemUnit}，共 {totalItems} {itemUnit}（第 {safePage} / {safeTotalPages} 页）
      </span>
      {safeTotalPages > 1 && (
        <div className="pagination-pages">
          <button
            type="button"
            className="pagination-page-btn pagination-edge-btn"
            disabled={safePage <= 1}
            onClick={() => go(1)}
          >
            首页
          </button>
          <button
            type="button"
            className="pagination-page-btn"
            disabled={safePage <= 1}
            onClick={() => go(safePage - 1)}
          >
            上一页
          </button>
          {pageNumbers.map((token, idx) =>
            token === 'ellipsis' ? (
              <span key={`e-${idx}`} className="pagination-ellipsis">…</span>
            ) : (
              <button
                key={token}
                type="button"
                className={`pagination-page-btn pagination-num-btn${token === safePage ? ' active' : ''}`}
                aria-current={token === safePage ? 'page' : undefined}
                onClick={() => go(token)}
              >
                {token}
              </button>
            )
          )}
          <button
            type="button"
            className="pagination-page-btn"
            disabled={safePage >= safeTotalPages}
            onClick={() => go(safePage + 1)}
          >
            下一页
          </button>
          <button
            type="button"
            className="pagination-page-btn pagination-edge-btn"
            disabled={safePage >= safeTotalPages}
            onClick={() => go(safeTotalPages)}
          >
            末页
          </button>
          {showJump && (
            <form
              className="pagination-jump"
              onSubmit={(e) => {
                e.preventDefault()
                const parsed = parseInt(jumpInput, 10)
                if (Number.isFinite(parsed) && parsed >= 1) {
                  go(parsed)
                  setJumpInput('')
                }
              }}
            >
              <span>跳至</span>
              <input
                type="number"
                min={1}
                max={safeTotalPages}
                value={jumpInput}
                onChange={(e) => setJumpInput(e.target.value)}
                placeholder={String(safePage)}
                aria-label="跳转页码"
              />
              <span>页</span>
              <button type="submit">跳转</button>
            </form>
          )}
        </div>
      )}
    </div>
  )
}
