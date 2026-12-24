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

/* ============================================================
 * M1 Declarative Kernel REST API Types & Clients
 * ============================================================ */

export type IntentType = 'want' | 'subscribe'
export type AutonomyMode = 'auto' | 'manual'
export type IntentState =
  | 'wanted'
  | 'resolving'
  | 'awaiting_confirm'
  | 'acquiring'
  | 'fulfilled'
  | 'failed'

export type AcquisitionState =
  | 'pending'
  | 'running'
  | 'completed'
  | 'failed'
  | 'cancelled'

export interface AcquisitionCandidate {
  candidate_id?: string
  resolver_plugin_id?: string
  title: string
  resolution?: string
  codec?: string
  hdr?: string
  subtitle_tags?: string[]
  size_bytes?: number
  confidence: number
  resource_token: string
  provider_hint?: string
  extra?: Record<string, unknown>
}

export interface ScoreBreakdown {
  resolution: number
  hdr: number
  codec: number
  subtitle: number
  size: number
  confidence: number
}

export interface ScoredCandidate {
  candidate: AcquisitionCandidate
  score: number
  eligible: boolean
  reject_reasons?: string[]
  breakdown?: ScoreBreakdown
}

export interface WorkIntent {
  id: string
  user_id: string
  work_id: string
  work_title?: string
  work_kind?: string
  poster_url?: string
  projected_item_id?: string
  tmdb_id?: string
  douban_id?: string
  imdb_id?: string
  bangumi_id?: string
  intent_type: IntentType
  autonomy_mode: AutonomyMode
  quality_profile_id: string
  target_provider_id?: string
  target_library_id?: string
  target_season?: number
  target_episodes?: number[]
  fulfilled_episodes?: number
  total_episodes?: number
  state: IntentState
  last_reason?: string
  candidates?: ScoredCandidate[]
  created_at?: string
  updated_at: string
}

export interface CreateIntentPayload {
  title: string
  original_title?: string
  year?: number
  kind: 'movie' | 'series'
  tmdb_id?: string
  douban_id?: string
  imdb_id?: string
  bangumi_id?: string
  poster_url?: string
  overview?: string
  intent_type: IntentType
  autonomy_mode: AutonomyMode
  quality_profile_id?: string
  target_season?: number
  target_episodes?: number[]
  auto_reconcile?: boolean
}

export interface CreateIntentResponse {
  intent: WorkIntent
  work_id: string
  task?: AcquisitionTask
}

export interface ConfirmIntentPayload {
  candidate_index?: number
  resource_token?: string
  target_provider_id?: string
  quality_profile_id?: string
}

export interface ReconcileIntentPayload {
  quality_profile_id?: string
}

export interface ConfirmIntentResponse {
  intent: WorkIntent
  task: AcquisitionTask
}

export interface AcquisitionTask {
  id: string
  intent_id: string
  work_id: string
  work_title?: string
  resolver_plugin_id?: string
  transfer_plugin_id?: string
  external_task_id?: string
  candidate?: AcquisitionCandidate
  target_provider_id?: string
  state: AcquisitionState
  progress_pct: number
  bound_source_id?: string
  error_detail?: string
  created_at?: string
  updated_at: string
}

export interface PollAcquisitionResponse {
  task: AcquisitionTask
  intent?: WorkIntent
}

export interface QualityProfileRules {
  preferred_resolutions?: string[]
  min_resolution?: string
  preferred_codecs?: string[]
  preferred_hdr?: string[]
  require_hdr?: boolean
  prefer_hdr?: boolean
  preferred_subtitles?: string[]
  require_subtitles?: boolean
  exclude_keywords?: string[]
  min_size_mb?: number
  max_size_mb?: number
  min_size_bytes?: number
  max_size_bytes?: number
  min_confidence?: number
  min_score?: number
}

export interface QualityProfile {
  id: string
  name: string
  description?: string
  rules?: QualityProfileRules
  rules_json?: string
  is_default?: boolean
}

export interface VirtualMount {
  id: string
  name: string
  plugin_id: string
  remote_path: string
  library_id?: string
  target_library_id?: string
  sync_mode?: 'strm' | 'virtual' | string
  local_strm_dir?: string
  sync_interval_mins?: number
  enabled: boolean
  sync_cursor?: string
  last_sync_at?: string
  last_full_sync_at?: string
  next_retry_at?: string
  consecutive_errors?: number
  has_checkpoint?: boolean
  initial_sync_completed?: boolean
  last_status?: string
  last_error?: string
  mounted_count?: number
  created_at?: string
  updated_at?: string
}

export interface CreateVirtualMountPayload {
  name: string
  plugin_id: string
  remote_path: string
  library_id: string
  sync_mode?: 'strm' | 'virtual'
  local_strm_dir?: string
  sync_interval_mins?: number
  enabled?: boolean
  auto_sync?: boolean
}

export interface UpdateVirtualMountPayload {
  name?: string
  sync_mode?: 'strm' | 'virtual'
  local_strm_dir?: string
  sync_interval_mins?: number
  enabled?: boolean
}

export interface SyncVirtualMountResponse {
  job_id?: string
  mounted?: number
  updated?: number
  removed?: number
  generated?: number
  skipped?: number
  deleted?: number
  pages_fetched?: number
  rate_limited?: boolean
  paused_at_checkpoint?: boolean
  sync_mode?: string
  local_strm_dir?: string
}

export interface CodecCapability {
  codec: string
  decode: boolean
  encode: boolean
}

export interface HardwareCandidate {
  id: string
  backend: string
  device_path: string
  device_name: string
  label: string
}

export interface HardwareProbeResult {
  backend: string
  tier?: string
  tier_label?: string
  detected: boolean
  usable_v02: boolean
  hevc10bit_hw_decode?: boolean
  h264_hw_decode?: boolean
  h264_hw_encode?: boolean
  hevc_hw_encode?: boolean
  av1_hw_encode?: boolean
  hdr_tonemap_supported?: boolean
  device_path?: string
  device_name?: string
  codec_capabilities?: CodecCapability[]
  decode_codecs?: string[]
  encode_codecs?: string[]
  reason: string
  test_output_excerpt?: string
  checked_at_utc?: string
}

export function probeHardwareTarget(backend: string, devicePath: string): Promise<HardwareProbeResult> {
  return api<HardwareProbeResult>('/api/v1/system/probe/hardware', {
    method: 'POST',
    body: JSON.stringify({ backend, device_path: devicePath })
  })
}

function unwrapItems<T>(res: { items?: T[] } | T[] | null | undefined): T[] {
  if (Array.isArray(res)) return res
  if (res && Array.isArray(res.items)) return res.items
  return []
}

export async function listIntents(signal?: AbortSignal): Promise<WorkIntent[]> {
  const res = await api<{ items: WorkIntent[] }>('/api/v1/intents', { signal })
  return unwrapItems(res)
}

export function createIntent(payload: CreateIntentPayload): Promise<CreateIntentResponse> {
  return api<CreateIntentResponse>('/api/v1/intents', {
    method: 'POST',
    body: JSON.stringify(payload)
  })
}

export function reconcileIntent(
  id: string,
  payload?: ReconcileIntentPayload
): Promise<{ intent: WorkIntent; task?: AcquisitionTask }> {
  const hasBody = Boolean(payload && payload.quality_profile_id)
  return api<{ intent: WorkIntent; task?: AcquisitionTask }>(
    `/api/v1/intents/${encodeURIComponent(id)}/reconcile`,
    hasBody
      ? { method: 'POST', body: JSON.stringify(payload) }
      : { method: 'POST' }
  )
}

export function confirmIntent(
  id: string,
  payload: ConfirmIntentPayload
): Promise<ConfirmIntentResponse> {
  return api<ConfirmIntentResponse>(`/api/v1/intents/${encodeURIComponent(id)}/confirm`, {
    method: 'POST',
    body: JSON.stringify(payload)
  })
}

export function deleteIntent(id: string): Promise<{ ok: boolean }> {
  return api<{ ok: boolean }>(`/api/v1/intents/${encodeURIComponent(id)}`, {
    method: 'DELETE'
  })
}

export async function listAcquisitions(signal?: AbortSignal): Promise<AcquisitionTask[]> {
  const res = await api<{ items: AcquisitionTask[] }>('/api/v1/acquisitions', { signal })
  return unwrapItems(res)
}

export function pollAcquisition(id: string): Promise<PollAcquisitionResponse> {
  return api<PollAcquisitionResponse>(`/api/v1/acquisitions/${encodeURIComponent(id)}/poll`, {
    method: 'POST'
  })
}

export async function listQualityProfiles(signal?: AbortSignal): Promise<QualityProfile[]> {
  const res = await api<{ items: QualityProfile[] }>('/api/v1/quality-profiles', { signal })
  return unwrapItems(res)
}

export function createQualityProfile(
  payload: QualityProfile
): Promise<{ profile: QualityProfile }> {
  return api<{ profile: QualityProfile }>('/api/v1/quality-profiles', {
    method: 'POST',
    body: JSON.stringify(payload)
  })
}

export function updateQualityProfile(
  id: string,
  payload: QualityProfile
): Promise<{ profile: QualityProfile }> {
  return api<{ profile: QualityProfile }>(`/api/v1/quality-profiles/${encodeURIComponent(id)}`, {
    method: 'PUT',
    body: JSON.stringify(payload)
  })
}

export function deleteQualityProfile(id: string): Promise<{ ok: boolean }> {
  return api<{ ok: boolean }>(`/api/v1/quality-profiles/${encodeURIComponent(id)}`, {
    method: 'DELETE'
  })
}

export async function listVirtualMounts(signal?: AbortSignal): Promise<VirtualMount[]> {
  const res = await api<{ items: VirtualMount[] }>('/api/v1/virtual-mounts', { signal })
  return unwrapItems(res)
}

export function createVirtualMount(payload: CreateVirtualMountPayload): Promise<VirtualMount> {
  return api<VirtualMount>('/api/v1/virtual-mounts', {
    method: 'POST',
    body: JSON.stringify(payload)
  })
}

export function updateVirtualMount(id: string, payload: UpdateVirtualMountPayload): Promise<VirtualMount> {
  return api<VirtualMount>(`/api/v1/virtual-mounts/${encodeURIComponent(id)}`, {
    method: 'PUT',
    body: JSON.stringify(payload)
  })
}

export function deleteVirtualMount(id: string, opts?: { purgeStrm?: boolean }): Promise<{ ok: boolean }> {
  const qs = opts?.purgeStrm ? '?purge_strm=1' : ''
  return api<{ ok: boolean }>(`/api/v1/virtual-mounts/${encodeURIComponent(id)}${qs}`, {
    method: 'DELETE'
  })
}

export function syncVirtualMount(
  id: string,
  opts?: { mode?: 'incremental' | 'full'; async?: boolean }
): Promise<SyncVirtualMountResponse> {
  const params = new URLSearchParams()
  if (opts?.mode) params.set('mode', opts.mode)
  if (opts?.async) params.set('async', '1')
  const qs = params.toString() ? `?${params.toString()}` : ''
  return api<SyncVirtualMountResponse>(`/api/v1/virtual-mounts/${encodeURIComponent(id)}/sync${qs}`, {
    method: 'POST',
    timeoutMs: 120_000
  })
}

export function cancelVirtualMountSync(id: string): Promise<{ ok: boolean; canceled: boolean }> {
  return api<{ ok: boolean; canceled: boolean }>(`/api/v1/virtual-mounts/${encodeURIComponent(id)}/cancel`, {
    method: 'POST'
  })
}

/* ============================================================
 * M2 Smart Collections, Work Multi-Source & Kernel Scheduler
 * ============================================================ */

export type SmartCollectionKind =
  | 'favorites'
  | 'subscribed_ready'
  | 'top_rated'
  | 'recently_added'

export interface SmartCollectionItem {
  id: string
  work_id?: string
  title: string
  year?: number
  type: string
  poster_url?: string
  community_rating?: number
}

export interface SmartCollection {
  id: string
  kind: SmartCollectionKind
  name: string
  item_count: number
  items: SmartCollectionItem[]
}

export interface WorkSummary {
  id: string
  kind: string
  title: string
  original_title?: string
  year?: number
  poster_url?: string
}

export interface WorkSource {
  id: string
  item_id?: string
  source_kind: 'local' | 'virtual' | 'live'
  provider_id?: string
  label: string
  resolution?: string
  video_codec?: string
  hdr?: boolean
  priority: number
  health_state: string
  size_bytes?: number
}

export interface WorkUserState {
  position_ticks: number
  played: boolean
  is_favorite: boolean
}

export interface WorkDetailResponse {
  work: WorkSummary
  sources: WorkSource[]
  user_state?: WorkUserState
}

export interface SchedulerJobStatus {
  id: string
  name: string
  interval_sec: number
  running: boolean
  last_run_at?: string
  next_run_at?: string
  last_duration_ms: number
  last_error?: string
  run_count: number
}

export interface RateBudgetStatus {
  provider_id: string
  tokens_remaining: number
  capacity: number
  backoff_until?: string
  consecutive_429: number
}

export interface SchedulerStatusResponse {
  jobs: SchedulerJobStatus[]
  rate_budgets: RateBudgetStatus[]
}

export async function listCollections(signal?: AbortSignal): Promise<SmartCollection[]> {
  const res = await api<{ items: SmartCollection[] }>('/api/v1/collections', { signal })
  return unwrapItems(res)
}

export function getWorkDetail(id: string, signal?: AbortSignal): Promise<WorkDetailResponse> {
  return api<WorkDetailResponse>(`/api/v1/works/${encodeURIComponent(id)}`, { signal })
}

export async function getSchedulerStatus(signal?: AbortSignal): Promise<SchedulerStatusResponse> {
  const res = await api<SchedulerStatusResponse>('/api/v1/system/scheduler', { signal })
  return {
    jobs: Array.isArray(res?.jobs) ? res.jobs : [],
    rate_budgets: Array.isArray(res?.rate_budgets) ? res.rate_budgets : []
  }
}

export function runSchedulerJob(id: string): Promise<{ ok: boolean }> {
  return api<{ ok: boolean }>(`/api/v1/system/scheduler/${encodeURIComponent(id)}/run`, {
    method: 'POST'
  })
}

/* ============================================================
 * M3 Notifications & Progressive Enrichment
 * ============================================================ */

export type NotificationChannelKind = 'webhook' | 'telegram' | 'feishu' | 'wecom' | 'dingtalk'

export interface NotificationChannel {
  id: string
  name: string
  kind: NotificationChannelKind
  endpoint_masked: string
  has_secret: boolean
  events: string[]
  enabled: boolean
  last_sent_at?: string
  last_error?: string
}

export interface SaveNotificationChannelPayload {
  name: string
  kind: NotificationChannelKind
  endpoint?: string
  secret?: string
  events: string[]
  enabled: boolean
}

export interface EnrichmentBatchResult {
  processed: number
  enriched: number
  skipped: number
  failed: number
}

export async function listNotificationChannels(
  signal?: AbortSignal
): Promise<NotificationChannel[]> {
  const res = await api<{ items: NotificationChannel[] }>('/api/v1/notifications/channels', {
    signal
  })
  return unwrapItems(res)
}

export function createNotificationChannel(
  payload: SaveNotificationChannelPayload
): Promise<{ channel: NotificationChannel }> {
  return api<{ channel: NotificationChannel }>('/api/v1/notifications/channels', {
    method: 'POST',
    body: JSON.stringify(payload)
  })
}

export function updateNotificationChannel(
  id: string,
  payload: SaveNotificationChannelPayload
): Promise<{ channel: NotificationChannel }> {
  return api<{ channel: NotificationChannel }>(
    `/api/v1/notifications/channels/${encodeURIComponent(id)}`,
    {
      method: 'PUT',
      body: JSON.stringify(payload)
    }
  )
}

export function deleteNotificationChannel(id: string): Promise<{ ok: boolean }> {
  return api<{ ok: boolean }>(`/api/v1/notifications/channels/${encodeURIComponent(id)}`, {
    method: 'DELETE'
  })
}

export function testNotificationChannel(id: string): Promise<{ ok: boolean; message?: string }> {
  return api<{ ok: boolean; message?: string }>(
    `/api/v1/notifications/channels/${encodeURIComponent(id)}/test`,
    { method: 'POST' }
  )
}

export function runEnrichmentBatch(): Promise<EnrichmentBatchResult> {
  return api<EnrichmentBatchResult>('/api/v1/enrichment/run', {
    method: 'POST',
    timeoutMs: 120_000
  })
}

/* ============================================================
 * IM Private-Chat Bots & User Bindings
 * ============================================================ */

export type IMBotPlatform = 'telegram' | 'feishu' | 'dingtalk' | 'wecom'
export type IMBotTransport = 'long_poll' | 'stream' | 'webhook'

export interface IMBotCredentials {
  bot_token?: string
  webhook_secret?: string
  app_id?: string
  app_secret?: string
  verification_token?: string
  encrypt_key?: string
  client_id?: string
  client_secret?: string
  robot_code?: string
  corp_id?: string
  agent_id?: string
  corp_secret?: string
  token?: string
  encoding_aes_key?: string
}

export interface IMBotSettings {
  enable_event_push?: boolean
  push_events?: string[]
  push_target?: string
  enable_interactive?: boolean
  default_autonomy_mode?: 'auto' | 'manual'
  default_quality_profile_id?: string
  default_target_provider_id?: string
  default_target_library_id?: string
}

export interface IMBot {
  id: string
  name: string
  platform: IMBotPlatform
  transport: IMBotTransport
  settings: IMBotSettings
  enabled: boolean
  status: string
  last_error?: string
  has_credentials: boolean
  credential_summary?: string
  binding_count: number
  webhook_path?: string
  created_at: string
  updated_at: string
}

export interface SaveIMBotPayload {
  name: string
  platform?: IMBotPlatform
  transport: IMBotTransport
  credentials: IMBotCredentials
  settings: IMBotSettings
  enabled: boolean
}

export interface IMBinding {
  id: string
  bot_id: string
  bot_name?: string
  platform: IMBotPlatform
  external_user_id: string
  external_chat_id?: string
  external_name?: string
  yijie_user_id: string
  yijie_username?: string
  created_at: string
}

export interface IMBindCode {
  code: string
  expires_at: string
  expires_in_sec: number
}

export async function listIMBots(signal?: AbortSignal): Promise<IMBot[]> {
  const res = await api<{ items: IMBot[] }>('/api/v1/im/bots', { signal })
  return unwrapItems(res)
}

export function createIMBot(payload: SaveIMBotPayload): Promise<{ bot: IMBot }> {
  return api<{ bot: IMBot }>('/api/v1/im/bots', {
    method: 'POST',
    body: JSON.stringify(payload)
  })
}

export function updateIMBot(id: string, payload: SaveIMBotPayload): Promise<{ bot: IMBot }> {
  return api<{ bot: IMBot }>(`/api/v1/im/bots/${encodeURIComponent(id)}`, {
    method: 'PUT',
    body: JSON.stringify(payload)
  })
}

export function deleteIMBot(id: string): Promise<{ ok: boolean }> {
  return api<{ ok: boolean }>(`/api/v1/im/bots/${encodeURIComponent(id)}`, {
    method: 'DELETE'
  })
}

export function testIMBot(id: string): Promise<{ ok: boolean; message?: string }> {
  return api<{ ok: boolean; message?: string }>(
    `/api/v1/im/bots/${encodeURIComponent(id)}/test`,
    { method: 'POST' }
  )
}

export async function listIMBindings(signal?: AbortSignal): Promise<IMBinding[]> {
  const res = await api<{ items: IMBinding[] }>('/api/v1/im/bindings', { signal })
  return unwrapItems(res)
}

export function deleteIMBinding(id: string): Promise<{ ok: boolean }> {
  return api<{ ok: boolean }>(`/api/v1/im/bindings/${encodeURIComponent(id)}`, {
    method: 'DELETE'
  })
}

export function createIMBindCode(userId?: string): Promise<IMBindCode> {
  return api<IMBindCode>(
    '/api/v1/im/bind-code',
    userId ? { method: 'POST', body: JSON.stringify({ user_id: userId }) } : { method: 'POST' }
  )
}

/* ============================================================
 * Cinema Live TV (Unified Delivery Streaming)
 * ============================================================ */

export interface CinemaLiveChannel {
  id: string
  name: string
  group_title: string
  channel_number?: number
  logo_url?: string
  stream_format?: 'hls' | 'mpegts' | 'flv' | 'auto'
  stream_url: string
}

export interface CinemaLiveChannelsResponse {
  items: CinemaLiveChannel[]
  total: number
  groups: string[]
}

export async function listCinemaLiveChannels(
  params?: { group?: string; q?: string; limit?: number; offset?: number },
  signal?: AbortSignal
): Promise<CinemaLiveChannelsResponse> {
  const qs = new URLSearchParams()
  if (params?.group) qs.set('group', params.group)
  if (params?.q) qs.set('q', params.q)
  qs.set('limit', String(params?.limit ?? 200))
  if (params?.offset) qs.set('offset', String(params.offset))
  const res = await api<CinemaLiveChannelsResponse>(
    `/api/v1/cinema/livetv/channels?${qs.toString()}`,
    { signal }
  )
  return {
    items: Array.isArray(res?.items) ? res.items : [],
    total: typeof res?.total === 'number' ? res.total : 0,
    groups: Array.isArray(res?.groups) ? res.groups : []
  }
}

/* ============================================================
 * Cinema Home Spotlight & Continue Watching
 * ============================================================ */

export interface CinemaSpotlightItem {
  id: string
  work_id?: string
  library_id?: string
  title: string
  type: string
  year?: number
  overview?: string
  community_rating?: number
  genres?: string[]
  series_id?: string
  series_name?: string
  season_number?: number
  episode_number?: number
  runtime_ticks?: number
  position_ticks?: number
  progress_pct?: number
  has_poster?: boolean
  has_backdrop?: boolean
  source_summary?: string
}

export interface CinemaResumeResponse {
  spotlight: CinemaSpotlightItem[]
  resume: CinemaSpotlightItem[]
}

export async function getCinemaResume(signal?: AbortSignal): Promise<CinemaResumeResponse> {
  const res = await api<CinemaResumeResponse>('/api/v1/cinema/resume', { signal })
  return {
    spotlight: Array.isArray(res?.spotlight) ? res.spotlight : [],
    resume: Array.isArray(res?.resume) ? res.resume : []
  }
}
