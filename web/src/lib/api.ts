/**
 * yijie Web 管理端 · API 客户端
 * - 统一 credentials / JSON 头
 * - 请求超时（AbortController，默认 30s）
 * - 类型化错误 ApiError（保留服务端 error 字段）
 */

export class ApiError extends Error {
  status: number
  constructor(message: string, status: number) {
    super(message)
    this.name = 'ApiError'
    this.status = status
  }
}

export function isAbortError(e: unknown): boolean {
  return Boolean(e && typeof e === 'object' && (e as { name?: string }).name === 'AbortError')
}

const DEFAULT_TIMEOUT_MS = 30_000

export async function api<T = any>(
  path: string,
  init?: RequestInit & { timeoutMs?: number }
): Promise<T> {
  const { timeoutMs = DEFAULT_TIMEOUT_MS, signal: externalSignal, ...rest } = init || {}
  const controller = new AbortController()
  let timedOut = false
  const timer = setTimeout(() => {
    timedOut = true
    controller.abort()
  }, timeoutMs)

  const onExternalAbort = () => controller.abort(externalSignal?.reason)
  if (externalSignal) {
    if (externalSignal.aborted) {
      onExternalAbort()
    } else {
      externalSignal.addEventListener('abort', onExternalAbort, { once: true })
    }
  }

  const isFormData = typeof FormData !== 'undefined' && rest.body instanceof FormData
  const headers: Record<string, string> = {
    ...(isFormData ? {} : { 'Content-Type': 'application/json' }),
    ...((rest.headers as Record<string, string>) || {})
  }

  let res: Response
  try {
    res = await fetch(path, {
      credentials: 'include',
      ...rest,
      headers,
      signal: controller.signal
    })
  } catch (e: any) {
    if (e?.name === 'AbortError') {
      if (!timedOut && externalSignal?.aborted) {
        throw e
      }
      throw new ApiError('请求超时，请检查网络或服务状态', 0)
    }
    throw new ApiError(e?.message || '网络请求失败', 0)
  } finally {
    clearTimeout(timer)
    if (externalSignal) {
      externalSignal.removeEventListener('abort', onExternalAbort)
    }
  }

  const text = await res.text()
  let data: any = null
  if (text) {
    try {
      data = JSON.parse(text)
    } catch {
      data = text
    }
  }
  if (!res.ok) {
    const msg =
      data && typeof data === 'object' && data.error
        ? String(data.error)
        : `HTTP ${res.status}`
    throw new ApiError(msg, res.status)
  }
  return data as T
}
