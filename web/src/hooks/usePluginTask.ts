import { useEffect, useRef, useState } from 'react'
import { api } from '../lib/api'
import { formatBytes } from '../lib/format'
import { useToast } from './useToast'
import type {
  PluginInstallLogEntry,
  PluginInstallTaskState
} from '../components/PluginInstallProgressModal'

export type PluginTaskRetryTarget =
  | { kind: 'marketplace'; item: any }
  | { kind: 'local'; mode: 'upload' | 'path' }
  | { kind: 'enable'; plugin: any; riskConfirmed: boolean; degradedConfirmed: boolean }
  | null

interface SubscribeTaskOptions {
  uploadPrefix?: {
    logs: PluginInstallLogEntry[]
    totalBytes: number
  }
  isUpgrade?: boolean
  onRefreshPlugins?: () => Promise<void> | void
  onRefreshMarketplace?: () => Promise<void> | void
  onFinished?: () => void
}

export function usePluginTask(callbacks?: {
  onRefreshPlugins?: () => Promise<void> | void
  onRefreshMarketplace?: () => Promise<void> | void
}) {
  const toast = useToast()
  const [task, setTask] = useState<PluginInstallTaskState | null>(null)
  const [open, setOpen] = useState(false)
  const [retryTarget, setRetryTarget] = useState<PluginTaskRetryTarget>(null)

  const openRef = useRef(false)
  openRef.current = open

  const callbacksRef = useRef(callbacks)
  callbacksRef.current = callbacks

  const streamRef = useRef<{
    es: EventSource | null
    pollTimer: number | null
    xhr: XMLHttpRequest | null
  }>({ es: null, pollTimer: null, xhr: null })

  const stopWatchers = () => {
    const cur = streamRef.current
    if (cur.es) {
      cur.es.close()
      cur.es = null
    }
    if (cur.pollTimer !== null) {
      window.clearTimeout(cur.pollTimer)
      cur.pollTimer = null
    }
    if (cur.xhr) {
      cur.xhr.abort()
      cur.xhr = null
    }
  }

  useEffect(() => {
    return () => {
      stopWatchers()
    }
  }, [])

  const failTask = (stageLabel: string, msg: string, extraLogs?: PluginInstallLogEntry[]) => {
    const errTime = new Date().toISOString()
    setTask((prev) => {
      if (!prev) return prev
      const baseLogs = extraLogs ? [...extraLogs] : [...(prev.logs || [])]
      baseLogs.push({
        seq: baseLogs.length + 1,
        timestamp: errTime,
        level: 'error',
        message: msg
      })
      return {
        ...prev,
        status: 'failed',
        stage: 'failed',
        stage_label: stageLabel,
        speed_bytes_per_sec: 0,
        error: msg,
        finished_at: errTime,
        updated_at: errTime,
        logs: baseLogs
      }
    })
  }

  const subscribeTask = (taskId: string, opts?: SubscribeTaskOptions) => {
    stopWatchers()
    let finished = false
    const deadline = Date.now() + 240_000

    const mergeSnapshot = (raw: PluginInstallTaskState): PluginInstallTaskState => {
      if (!opts?.uploadPrefix) return raw
      const prefixLogs = opts.uploadPrefix.logs
      const serverLogs = (raw.logs || []).map((l) => ({
        ...l,
        seq: l.seq + prefixLogs.length
      }))
      const mappedPct =
        raw.status === 'succeeded'
          ? 100
          : raw.status === 'failed'
            ? Math.max(40, Number(raw.progress || 0))
            : Math.min(99, 40 + Math.round((Number(raw.progress || 0) * 60) / 100))
      return {
        ...raw,
        progress: mappedPct,
        downloaded_bytes: opts.uploadPrefix.totalBytes,
        total_bytes: opts.uploadPrefix.totalBytes,
        logs: [...prefixLogs, ...serverLogs]
      }
    }

    const handleSnapshot = (raw: PluginInstallTaskState) => {
      const next = mergeSnapshot(raw)
      setTask(next)
      if (next.status === 'succeeded' || next.status === 'failed') {
        if (finished) return
        finished = true
        stopWatchers()
        opts?.onFinished?.()
        if (next.status === 'succeeded') {
          void Promise.all([
            callbacksRef.current?.onRefreshPlugins?.(),
            callbacksRef.current?.onRefreshMarketplace?.()
          ])
          if (!openRef.current) {
            const label = next.plugin_name || next.plugin_id || '插件'
            if (next.action === 'enable') {
              toast.ok(`插件 ${label} 已启用`)
            } else {
              toast.ok(
                next.action === 'upgrade' || opts?.isUpgrade
                  ? `插件 ${label} 升级成功`
                  : `插件 ${label} 安装成功，配置后即可启用`
              )
            }
          }
        } else {
          if (next.action === 'enable') {
            void callbacksRef.current?.onRefreshPlugins?.()
          }
          if (!openRef.current) {
            toast.err(next.error || (next.action === 'enable' ? '启用失败' : '安装失败'))
          }
        }
      }
    }

    const startPolling = () => {
      if (finished) return
      const pollOnce = async () => {
        if (finished) return
        if (Date.now() >= deadline) {
          finished = true
          stopWatchers()
          opts?.onFinished?.()
          setTask((prev) => {
            if (!prev) return prev
            const isEnable = prev.action === 'enable'
            return {
              ...prev,
              status: 'failed',
              stage: 'failed',
              stage_label: isEnable ? '启用超时' : '安装超时',
              error: isEnable
                ? '插件启用超时，请检查插件运行日志或沙箱环境'
                : '安装超时，请稍后刷新查看或配置加速镜像/网络代理'
            }
          })
          return
        }
        try {
          const st = await api<PluginInstallTaskState>(
            `/api/v1/plugin-install-tasks/${encodeURIComponent(taskId)}`,
            { timeoutMs: 15_000 }
          )
          handleSnapshot(st)
        } catch {
          // Keep polling until deadline on transient network glitches
        }
        if (!finished) {
          streamRef.current.pollTimer = window.setTimeout(pollOnce, 600)
        }
      }
      streamRef.current.pollTimer = window.setTimeout(pollOnce, 600)
    }

    if (typeof EventSource !== 'undefined') {
      const es = new EventSource(
        `/api/v1/plugin-install-tasks/${encodeURIComponent(taskId)}/stream`,
        { withCredentials: true }
      )
      streamRef.current.es = es
      es.addEventListener('progress', (ev) => {
        try {
          const parsed = JSON.parse((ev as MessageEvent).data) as PluginInstallTaskState
          handleSnapshot(parsed)
        } catch {
          // Ignore malformed event frame
        }
      })
      es.onerror = () => {
        if (finished) {
          es.close()
          return
        }
        es.close()
        if (streamRef.current.es === es) {
          streamRef.current.es = null
        }
        startPolling()
      }
    } else {
      startPolling()
    }
  }

  const uploadArchiveWithProgress = (
    file: File,
    opts?: {
      onUploaded?: () => void
      onFinished?: () => void
    }
  ) => {
    const startedAt = new Date().toISOString()
    const startMs = Date.now()
    const baseLogs: PluginInstallLogEntry[] = [
      {
        seq: 1,
        timestamp: startedAt,
        level: 'info',
        message: `开始上传插件包: ${file.name} (${formatBytes(file.size)})`
      }
    ]
    let lastMilestone = 0

    setRetryTarget({ kind: 'local', mode: 'upload' })
    setTask({
      plugin_id: '',
      plugin_name: file.name,
      source: 'upload',
      action: 'install',
      status: 'running',
      stage: 'uploading',
      stage_label: '上传安装包',
      progress: 1,
      downloaded_bytes: 0,
      total_bytes: file.size,
      started_at: startedAt,
      updated_at: startedAt,
      logs: baseLogs
    })
    setOpen(true)
    stopWatchers()

    const form = new FormData()
    form.append('file', file)
    const xhr = new XMLHttpRequest()
    streamRef.current.xhr = xhr
    xhr.open('POST', '/api/v1/plugins/install?async=1', true)
    xhr.withCredentials = true

    xhr.upload.onprogress = (ev) => {
      if (!ev.lengthComputable || ev.total <= 0) return
      const ratio = Math.min(1, ev.loaded / ev.total)
      const pct = Math.max(1, Math.round(ratio * 40))
      const elapsed = Math.max(0.05, (Date.now() - startMs) / 1000)
      const speed = Math.round(ev.loaded / elapsed)
      const milestone = Math.floor((ratio * 100) / 50) * 50
      if (milestone >= 50 && milestone < 100 && milestone > lastMilestone) {
        lastMilestone = milestone
        baseLogs.push({
          seq: baseLogs.length + 1,
          timestamp: new Date().toISOString(),
          level: 'info',
          message: `上传进度 ${milestone}% (${formatBytes(ev.loaded)} / ${formatBytes(ev.total)})`
        })
      }
      setTask((prev) =>
        prev
          ? {
              ...prev,
              stage: 'uploading',
              stage_label: '上传安装包',
              progress: pct,
              downloaded_bytes: ev.loaded,
              total_bytes: ev.total,
              speed_bytes_per_sec: speed,
              updated_at: new Date().toISOString(),
              logs: [...baseLogs]
            }
          : prev
      )
    }

    xhr.onload = () => {
      if (streamRef.current.xhr === xhr) {
        streamRef.current.xhr = null
      }
      let data: any = null
      try {
        data = xhr.responseText ? JSON.parse(xhr.responseText) : null
      } catch {
        data = null
      }
      if (xhr.status >= 200 && xhr.status < 300 && data?.task_id) {
        baseLogs.push({
          seq: baseLogs.length + 1,
          timestamp: new Date().toISOString(),
          level: 'info',
          message: '安装包上传完成，服务端开始解压与校验…'
        })
        opts?.onUploaded?.()
        subscribeTask(String(data.task_id), {
          uploadPrefix: {
            logs: [...baseLogs],
            totalBytes: file.size
          },
          onFinished: opts?.onFinished
        })
        return
      }
      opts?.onFinished?.()
      failTask('上传失败', data?.error || `上传安装失败 (HTTP ${xhr.status})`, baseLogs)
    }

    xhr.onerror = () => {
      if (streamRef.current.xhr === xhr) {
        streamRef.current.xhr = null
      }
      opts?.onFinished?.()
      failTask('上传失败', '网络异常，安装包上传失败', baseLogs)
    }

    xhr.send(form)
  }

  return {
    task,
    setTask,
    open,
    setOpen,
    openRef,
    retryTarget,
    setRetryTarget,
    failTask,
    subscribeTask,
    uploadArchiveWithProgress
  }
}
