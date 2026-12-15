import React, { useEffect, useRef, useState } from 'react'
import Modal from './Modal'
import { formatBytes } from '../lib/format'
import { useToast } from '../hooks/useToast'

export interface PluginInstallLogEntry {
  seq: number
  timestamp: string
  level: 'info' | 'warn' | 'error' | 'success' | string
  message: string
}

export interface PluginInstallTaskState {
  task_id?: string
  plugin_id: string
  plugin_name?: string
  version?: string
  source?: 'marketplace' | 'upload' | 'path' | string
  action?: 'install' | 'upgrade' | 'enable' | string
  status: 'pending' | 'running' | 'succeeded' | 'failed' | 'unknown' | string
  stage?: string
  stage_label?: string
  progress: number
  downloaded_bytes?: number
  total_bytes?: number
  speed_bytes_per_sec?: number
  logs?: PluginInstallLogEntry[]
  error?: string
  started_at?: string
  finished_at?: string
  updated_at?: string
}

interface PluginInstallProgressModalProps {
  open: boolean
  task: PluginInstallTaskState | null
  onClose: () => void
  onRetry?: () => void
  onConfigure?: (pluginId: string) => void
}

interface StageStep {
  key: string
  label: string
}

function getStageSteps(source?: string, action?: string): StageStep[] {
  if (action === 'enable') {
    return [
      { key: 'preparing', label: '检查权限' },
      { key: 'spawning', label: '启动插件' },
      { key: 'handshaking', label: '就绪验证' }
    ]
  }
  const finalLabel = action === 'upgrade' ? '升级' : '完成'
  if (source === 'marketplace') {
    return [
      { key: 'fetching_index', label: '获取索引' },
      { key: 'downloading', label: '下载' },
      { key: 'verifying', label: '校验' },
      { key: 'extracting', label: '解压' },
      { key: action === 'upgrade' ? 'upgrading' : 'installing', label: finalLabel }
    ]
  }
  if (source === 'upload') {
    return [
      { key: 'uploading', label: '上传' },
      { key: 'extracting', label: '解压' },
      { key: 'installing', label: '安装' }
    ]
  }
  return [
    { key: 'extracting', label: '解压' },
    { key: 'installing', label: '安装' }
  ]
}

function normalizeStageKey(stage?: string): string {
  if (!stage) return ''
  if (stage === 'restarting') return 'upgrading'
  if (stage === 'starting_proxy') return 'preparing'
  if (stage === 'waiting_socket') return 'spawning'
  return stage
}

function formatLogTime(raw?: string): string {
  if (!raw) return '--:--:--'
  const d = new Date(raw)
  if (Number.isNaN(d.getTime())) return '--:--:--'
  return d.toLocaleTimeString('zh-CN', {
    hour12: false,
    hour: '2-digit',
    minute: '2-digit',
    second: '2-digit'
  })
}

function formatElapsed(startedAt?: string, finishedAt?: string, tickNow?: number): string {
  if (!startedAt) return '0s'
  const startMs = new Date(startedAt).getTime()
  if (Number.isNaN(startMs)) return '0s'
  const endMs = finishedAt ? new Date(finishedAt).getTime() : tickNow || Date.now()
  const sec = Math.max(0, Math.floor((endMs - startMs) / 1000))
  if (sec < 60) return `${sec}s`
  const min = Math.floor(sec / 60)
  const rem = sec % 60
  return `${min}m ${rem}s`
}

function sourceLabel(source?: string, action?: string): string {
  if (action === 'enable') return '插件启动'
  if (source === 'marketplace') return '插件市场'
  if (source === 'upload') return '本地上传'
  if (source === 'path') return '服务器路径'
  return '安装任务'
}

export default function PluginInstallProgressModal({
  open,
  task,
  onClose,
  onRetry,
  onConfigure
}: PluginInstallProgressModalProps) {
  const toast = useToast()
  const logBoxRef = useRef<HTMLDivElement | null>(null)
  const autoScrollRef = useRef(true)
  const [tickNow, setTickNow] = useState(() => Date.now())

  const isRunning = Boolean(task && (task.status === 'running' || task.status === 'pending'))
  const isSucceeded = task?.status === 'succeeded'
  const isFailed = task?.status === 'failed'

  useEffect(() => {
    if (!open || !isRunning) return
    setTickNow(Date.now())
    const timer = window.setInterval(() => setTickNow(Date.now()), 1000)
    return () => window.clearInterval(timer)
  }, [open, isRunning])

  useEffect(() => {
    if (!open) {
      autoScrollRef.current = true
      return
    }
    const el = logBoxRef.current
    if (!el || !autoScrollRef.current) return
    el.scrollTop = el.scrollHeight
  }, [open, task?.logs?.length, task?.updated_at])

  const handleLogScroll = () => {
    const el = logBoxRef.current
    if (!el) return
    const distanceToBottom = el.scrollHeight - el.scrollTop - el.clientHeight
    autoScrollRef.current = distanceToBottom < 24
  }

  const copyLogs = async () => {
    const lines = (task?.logs || []).map((l) => `[${formatLogTime(l.timestamp)}] [${l.level.toUpperCase()}] ${l.message}`)
    if (lines.length === 0) {
      toast.show('暂无可复制的日志', 'info')
      return
    }
    try {
      await navigator.clipboard.writeText(lines.join('\n'))
      toast.ok('已复制日志')
    } catch {
      toast.err('复制失败，请手动选择复制')
    }
  }

  const pct = Math.min(100, Math.max(0, Math.round(Number(task?.progress || 0))))
  const actionText = task?.action === 'upgrade' ? '升级' : task?.action === 'enable' ? '启用' : '安装'
  const displayName = task?.plugin_name || task?.plugin_id || '插件'
  const title = task ? `${actionText}插件：${displayName}` : '插件安装进度'
  const subtitleParts = task
    ? [
        sourceLabel(task.source, task.action),
        task.plugin_id ? task.plugin_id : '',
        task.version ? `v${task.version}` : ''
      ].filter(Boolean)
    : []

  const steps = getStageSteps(task?.source, task?.action)
  const normStage = normalizeStageKey(task?.stage)
  const currentStepIdx = steps.findIndex((s) => s.key === normStage)
  const logs = task?.logs || []

  return (
    <Modal
      open={open && Boolean(task)}
      title={title}
      subtitle={subtitleParts.join(' · ') || undefined}
      width="min(640px, 100%)"
      dismissOnBackdrop={!isRunning}
      onClose={onClose}
      footer={
        task ? (
          isRunning ? (
            <button type="button" onClick={onClose}>
              后台运行
            </button>
          ) : isFailed ? (
            <>
              <button type="button" onClick={onClose}>
                关闭
              </button>
              {onRetry && (
                <button type="button" className="primary" onClick={onRetry}>
                  {task.source === 'marketplace' || task.action === 'enable' ? '重试' : '重新选择'}
                </button>
              )}
            </>
          ) : (
            <>
              <button type="button" onClick={onClose}>
                关闭
              </button>
              {onConfigure && task.plugin_id && (
                <button type="button" className="primary" onClick={() => onConfigure(task.plugin_id)}>
                  前往配置
                </button>
              )}
            </>
          )
        ) : undefined
      }
    >
      {task && (
        <div className="plugin-install-modal">
          <div className="plugin-install-head">
            <div className="row" style={{ gap: 8, minWidth: 0 }}>
              <span
                className={`tag ${
                  isSucceeded ? 'ok' : isFailed ? 'err' : 'warn'
                }`}
              >
                {isSucceeded ? '已完成' : isFailed ? '失败' : '进行中'}
              </span>
              <span className="plugin-install-stage-label">
                {task.stage_label ||
                  (isSucceeded
                    ? task.action === 'enable'
                      ? '已启用'
                      : '安装完成'
                    : isFailed
                      ? task.action === 'enable'
                        ? '启用失败'
                        : '安装失败'
                      : '正在处理…')}
              </span>
            </div>
            <span className="plugin-install-pct">{pct}%</span>
          </div>

          <div
            className="plugin-install-track"
            role="progressbar"
            aria-valuenow={pct}
            aria-valuemin={0}
            aria-valuemax={100}
            aria-label="插件安装进度"
          >
            <div
              className={`plugin-install-fill${
                isSucceeded ? ' is-ok' : isFailed ? ' is-err' : pct === 0 ? ' is-indeterminate' : ''
              }`}
              style={{ width: `${pct === 0 && isRunning ? 18 : pct}%` }}
            />
          </div>

          <div className="plugin-install-steps" aria-label="安装阶段">
            {steps.map((step, idx) => {
              let stateCls = ''
              if (isSucceeded || (currentStepIdx !== -1 && idx < currentStepIdx)) {
                stateCls = 'is-done'
              } else if (isFailed && idx === currentStepIdx) {
                stateCls = 'is-err'
              } else if (idx === currentStepIdx) {
                stateCls = 'is-active'
              }
              return (
                <span key={step.key} className={`plugin-install-step ${stateCls}`}>
                  {step.label}
                </span>
              )
            })}
          </div>

          <div className="plugin-install-metrics">
            <span>
              用时 <strong>{formatElapsed(task.started_at, task.finished_at, tickNow)}</strong>
            </span>
            {((task.downloaded_bytes ?? 0) > 0 || (task.total_bytes ?? 0) > 0) && (
              <span>
                传输{' '}
                <strong>
                  {formatBytes(task.downloaded_bytes || 0)}
                  {(task.total_bytes ?? 0) > 0 ? ` / ${formatBytes(task.total_bytes)}` : ''}
                </strong>
              </span>
            )}
            {(task.speed_bytes_per_sec ?? 0) > 0 && isRunning && (
              <span>
                速率 <strong>{formatBytes(task.speed_bytes_per_sec)}/s</strong>
              </span>
            )}
          </div>

          {isFailed && task.error && (
            <div className="alert err" style={{ marginBottom: 0 }}>
              {task.error}
            </div>
          )}

          <div className="plugin-install-log-wrap">
            <div className="plugin-install-log-header">
              <span>{task.action === 'enable' ? '实时启动日志' : '实时安装日志'}（{logs.length} 条）</span>
              <button type="button" className="btn-inline" onClick={copyLogs}>
                复制日志
              </button>
            </div>
            <div
              ref={logBoxRef}
              onScroll={handleLogScroll}
              className="log-box plugin-install-log-box"
            >
              {logs.length === 0 ? (
                <div className="plugin-install-log-empty">等待任务输出日志…</div>
              ) : (
                logs.map((entry) => (
                  <div key={entry.seq} className={`plugin-install-log-line is-${entry.level || 'info'}`}>
                    <span className="plugin-install-log-time">[{formatLogTime(entry.timestamp)}]</span>
                    <span className="plugin-install-log-msg">{entry.message}</span>
                  </div>
                ))
              )}
            </div>
          </div>
        </div>
      )}
    </Modal>
  )
}
