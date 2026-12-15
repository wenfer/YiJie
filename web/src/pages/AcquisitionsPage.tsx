import React, { useCallback, useEffect, useMemo, useState } from 'react'
import {
  api,
  confirmIntent,
  createQualityProfile,
  deleteIntent,
  deleteQualityProfile,
  listAcquisitions,
  listIntents,
  listQualityProfiles,
  pollAcquisition,
  reconcileIntent,
  updateQualityProfile,
  type AcquisitionTask,
  type QualityProfile,
  type QualityProfileRules,
  type ScoredCandidate,
  type WorkIntent
} from '../lib/api'
import {
  acquisitionStateLabel,
  intentStateLabel,
  intentStateTagClass,
  mediaTypeLabel
} from '../lib/labels'
import { formatBytes, formatShortDateTime } from '../lib/format'
import { useToast } from '../hooks/useToast'
import { useConfirm } from '../hooks/useConfirm'
import SegmentedControl from '../components/SegmentedControl'
import Modal from '../components/Modal'
import LoadingButton from '../components/LoadingButton'
import { SkeletonCard } from '../components/Skeleton'

interface AcquisitionsPageProps {
  onOpenLocalItem?: (itemId: string) => void
  onPlayItem?: (itemId: string) => void
}

interface PluginSummary {
  id: string
  name: string
  status?: string
  capabilities?: string[]
}

function hasCapability(p: PluginSummary, cap: string): boolean {
  return Array.isArray(p.capabilities) && p.capabilities.some((c) => c.toLowerCase() === cap)
}

function acqStateTagClass(state: string): string {
  if (state === 'completed') return 'tag ok'
  if (state === 'running' || state === 'pending') return 'tag warn'
  if (state === 'failed' || state === 'cancelled') return 'tag err'
  return 'tag'
}

function formatSeriesProgress(it: WorkIntent): string {
  const hasSeason = (it.target_season ?? 0) > 0
  const hasEpisodes = (it.total_episodes ?? 0) > 0
  if (!hasSeason && !hasEpisodes) return ''
  const seasonPart = hasSeason ? `S${String(it.target_season).padStart(2, '0')}` : ''
  const epPart = hasEpisodes ? `${it.fulfilled_episodes ?? 0}/${it.total_episodes} 集` : ''
  return [seasonPart, epPart].filter(Boolean).join(' · ')
}

function splitCsv(raw: string): string[] {
  return raw
    .split(/[,，\n]+/)
    .map((s) => s.trim())
    .filter(Boolean)
}

function extractRules(profile: QualityProfile): QualityProfileRules {
  let rules: QualityProfileRules = {}
  if (profile.rules && typeof profile.rules === 'object') {
    rules = { ...profile.rules }
  } else if (profile.rules_json) {
    try {
      const parsed = JSON.parse(profile.rules_json)
      if (parsed && typeof parsed === 'object') {
        rules = parsed as QualityProfileRules
      }
    } catch {
      // ignore invalid rules_json
    }
  }
  if (rules.min_size_mb === undefined && typeof rules.min_size_bytes === 'number' && rules.min_size_bytes > 0) {
    rules.min_size_mb = Math.round(rules.min_size_bytes / (1024 * 1024))
  }
  if (rules.max_size_mb === undefined && typeof rules.max_size_bytes === 'number' && rules.max_size_bytes > 0) {
    rules.max_size_mb = Math.round(rules.max_size_bytes / (1024 * 1024))
  }
  if (rules.prefer_hdr === undefined && Array.isArray(rules.preferred_hdr) && rules.preferred_hdr.length > 0) {
    rules.prefer_hdr = rules.preferred_hdr.some((h) => h.toLowerCase() !== 'sdr')
  }
  return rules
}

export default function AcquisitionsPage({ onOpenLocalItem, onPlayItem }: AcquisitionsPageProps) {
  const [tab, setTab] = useState<'confirm' | 'tasks' | 'profiles'>('confirm')
  const [intents, setIntents] = useState<WorkIntent[]>([])
  const [tasks, setTasks] = useState<AcquisitionTask[]>([])
  const [profiles, setProfiles] = useState<QualityProfile[]>([])
  const [plugins, setPlugins] = useState<PluginSummary[]>([])
  const [loading, setLoading] = useState(true)
  const [err, setErr] = useState('')

  const [busyKey, setBusyKey] = useState('')
  const [targetProviderByIntent, setTargetProviderByIntent] = useState<Record<string, string>>({})
  const [profileByIntent, setProfileByIntent] = useState<Record<string, string>>({})

  // Quality profile editor modal state
  const [profileModalOpen, setProfileModalOpen] = useState(false)
  const [editingProfileId, setEditingProfileId] = useState('')
  const [pfId, setPfId] = useState('')
  const [pfName, setPfName] = useState('')
  const [pfDesc, setPfDesc] = useState('')
  const [pfIsDefault, setPfIsDefault] = useState(false)
  const [pfResolutions, setPfResolutions] = useState('1080p, 2160p, 720p')
  const [pfCodecs, setPfCodecs] = useState('hevc, av1, h264')
  const [pfPreferHDR, setPfPreferHDR] = useState(true)
  const [pfRequireHDR, setPfRequireHDR] = useState(false)
  const [pfSubtitles, setPfSubtitles] = useState('zh, chs, cht')
  const [pfExclude, setPfExclude] = useState('')
  const [pfMinSizeMB, setPfMinSizeMB] = useState('100')
  const [pfMaxSizeMB, setPfMaxSizeMB] = useState('20480')
  const [pfMinConfidence, setPfMinConfidence] = useState('75')
  const [pfSaving, setPfSaving] = useState(false)
  const [pfErr, setPfErr] = useState('')
  const [localIntakeMode, setLocalIntakeMode] = useState('hardlink')
  const [defaultTransferId, setDefaultTransferId] = useState('')
  const [intakeSaving, setIntakeSaving] = useState(false)

  const toast = useToast()
  const confirm = useConfirm()

  const loadAll = useCallback(async () => {
    setLoading(true)
    setErr('')
    try {
      const [intentList, taskList, profileList, pluginList, orgSettings] = await Promise.all([
        listIntents(),
        listAcquisitions(),
        listQualityProfiles().catch(() => [] as QualityProfile[]),
        api<PluginSummary[]>('/api/v1/plugins').catch(() => [] as PluginSummary[]),
        api<any>('/api/v1/organize/settings').catch(() => null)
      ])
      setIntents(intentList)
      setTasks(taskList)
      setProfiles(profileList)
      setPlugins(Array.isArray(pluginList) ? pluginList : [])
      if (orgSettings) {
        setLocalIntakeMode(orgSettings.local_transfer_intake_mode || 'hardlink')
        setDefaultTransferId(orgSettings.default_transfer_plugin_id || '')
      }
    } catch (e: any) {
      setErr(e?.message || '加载失败')
      toast.err(e?.message || '加载失败')
    } finally {
      setLoading(false)
    }
  }, [toast])

  useEffect(() => {
    loadAll()
  }, [loadAll])

  const awaitingIntents = useMemo(
    () => intents.filter((it) => it.state === 'awaiting_confirm'),
    [intents]
  )

  const otherIntents = useMemo(
    () => intents.filter((it) => it.state !== 'awaiting_confirm'),
    [intents]
  )

  const storagePlugins = useMemo(() => {
    const matched = plugins.filter((p) => hasCapability(p, 'storage'))
    return matched.length > 0 ? matched : plugins
  }, [plugins])

  const transferPlugins = useMemo(
    () => plugins.filter((p) => hasCapability(p, 'transfer')),
    [plugins]
  )

  const saveIntakeSettings = async (e: React.FormEvent) => {
    e.preventDefault()
    setIntakeSaving(true)
    try {
      await api('/api/v1/organize/settings', {
        method: 'PUT',
        body: JSON.stringify({
          local_transfer_intake_mode: localIntakeMode,
          default_transfer_plugin_id: defaultTransferId
        })
      })
      toast.ok('下载与入库默认策略已保存')
    } catch (e: any) {
      toast.err(e?.message || '保存失败')
    } finally {
      setIntakeSaving(false)
    }
  }

  const profileNameMap = useMemo(() => {
    const map = new Map<string, string>()
    for (const p of profiles) map.set(p.id, p.name)
    return map
  }, [profiles])

  const handleConfirmCandidate = async (
    intent: WorkIntent,
    candidateIndex: number,
    sc: ScoredCandidate
  ) => {
    const key = `confirm:${intent.id}:${candidateIndex}`
    setBusyKey(key)
    try {
      const selectedProvider =
        targetProviderByIntent[intent.id] ||
        intent.target_provider_id ||
        sc.candidate.provider_hint ||
        storagePlugins[0]?.id ||
        undefined
      const selectedProfile = profileByIntent[intent.id] || intent.quality_profile_id || undefined
      await confirmIntent(intent.id, {
        candidate_index: candidateIndex,
        resource_token: sc.candidate.resource_token,
        target_provider_id: selectedProvider,
        quality_profile_id: selectedProfile
      })
      toast.ok(`已确认入库：${sc.candidate.title}`)
      await loadAll()
    } catch (e: any) {
      toast.err(e?.message || '确认入库失败')
    } finally {
      setBusyKey('')
    }
  }

  const handleReconcile = async (intent: WorkIntent) => {
    const key = `reconcile:${intent.id}`
    setBusyKey(key)
    try {
      const selectedProfile = profileByIntent[intent.id] || intent.quality_profile_id || undefined
      const res = await reconcileIntent(
        intent.id,
        selectedProfile ? { quality_profile_id: selectedProfile } : undefined
      )
      toast.ok(`已更新状态：${intentStateLabel(res.intent.state)}`)
      await loadAll()
    } catch (e: any) {
      toast.err(e?.message || '匹配失败')
    } finally {
      setBusyKey('')
    }
  }

  const handleDeleteIntent = async (intent: WorkIntent) => {
    const ok = await confirm({
      title: `删除「${intent.work_title || intent.work_id}」`,
      confirmLabel: '删除',
      destructive: true
    })
    if (!ok) return
    setBusyKey(`delete-intent:${intent.id}`)
    try {
      await deleteIntent(intent.id)
      toast.ok('已删除')
      await loadAll()
    } catch (e: any) {
      toast.err(e?.message || '删除失败')
    } finally {
      setBusyKey('')
    }
  }

  const handlePollTask = async (task: AcquisitionTask) => {
    const key = `poll:${task.id}`
    setBusyKey(key)
    try {
      const res = await pollAcquisition(task.id)
      toast.ok(`任务状态：${acquisitionStateLabel(res.task.state)} (${res.task.progress_pct}%)`)
      await loadAll()
    } catch (e: any) {
      toast.err(e?.message || '刷新状态失败')
    } finally {
      setBusyKey('')
    }
  }

  const openCreateProfileModal = () => {
    setEditingProfileId('')
    setPfId('')
    setPfName('')
    setPfDesc('')
    setPfIsDefault(false)
    setPfResolutions('2160p, 1080p, 720p')
    setPfCodecs('hevc, av1, h264')
    setPfPreferHDR(true)
    setPfRequireHDR(false)
    setPfSubtitles('zh, chs, cht')
    setPfExclude('cam, ts, tc')
    setPfMinSizeMB('100')
    setPfMaxSizeMB('20480')
    setPfMinConfidence('75')
    setPfErr('')
    setProfileModalOpen(true)
  }

  const openEditProfileModal = (p: QualityProfile) => {
    const rules = extractRules(p)
    setEditingProfileId(p.id)
    setPfId(p.id)
    setPfName(p.name)
    setPfDesc(p.description || '')
    setPfIsDefault(Boolean(p.is_default))
    setPfResolutions((rules.preferred_resolutions || []).join(', '))
    setPfCodecs((rules.preferred_codecs || []).join(', '))
    setPfPreferHDR(Boolean(rules.prefer_hdr))
    setPfRequireHDR(Boolean(rules.require_hdr))
    setPfSubtitles((rules.preferred_subtitles || []).join(', '))
    setPfExclude((rules.exclude_keywords || []).join(', '))
    setPfMinSizeMB(rules.min_size_mb !== undefined ? String(rules.min_size_mb) : '')
    setPfMaxSizeMB(rules.max_size_mb !== undefined ? String(rules.max_size_mb) : '')
    setPfMinConfidence(rules.min_confidence !== undefined ? String(Math.round(rules.min_confidence * 100)) : '75')
    setPfErr('')
    setProfileModalOpen(true)
  }

  const handleSaveProfile = async (e: React.FormEvent) => {
    e.preventDefault()
    const cleanName = pfName.trim()
    const cleanId =
      editingProfileId ||
      pfId.trim() ||
      cleanName
        .toLowerCase()
        .replace(/[^a-z0-9]+/g, '_')
        .replace(/^_+|_+$/g, '')
    if (!cleanId || !cleanName) {
      setPfErr('请填写策略标识与名称')
      return
    }
    const minSize = pfMinSizeMB.trim() === '' ? undefined : Math.max(0, Number(pfMinSizeMB))
    const maxSize = pfMaxSizeMB.trim() === '' ? undefined : Math.max(0, Number(pfMaxSizeMB))
    const minConf = pfMinConfidence.trim() === '' ? undefined : Math.min(1, Math.max(0, Number(pfMinConfidence) / 100))
    const payload: QualityProfile = {
      id: cleanId,
      name: cleanName,
      description: pfDesc.trim() || undefined,
      is_default: pfIsDefault,
      rules: {
        preferred_resolutions: splitCsv(pfResolutions),
        preferred_codecs: splitCsv(pfCodecs),
        prefer_hdr: pfPreferHDR,
        require_hdr: pfRequireHDR,
        preferred_subtitles: splitCsv(pfSubtitles),
        exclude_keywords: splitCsv(pfExclude),
        min_size_mb: Number.isFinite(minSize) ? minSize : undefined,
        max_size_mb: Number.isFinite(maxSize) ? maxSize : undefined,
        min_confidence: Number.isFinite(minConf) ? minConf : undefined
      }
    }
    setPfSaving(true)
    setPfErr('')
    try {
      if (editingProfileId) {
        await updateQualityProfile(editingProfileId, payload)
        toast.ok(`画质策略「${cleanName}」已更新`)
      } else {
        await createQualityProfile(payload)
        toast.ok(`画质策略「${cleanName}」已创建`)
      }
      setProfileModalOpen(false)
      await loadAll()
    } catch (e: any) {
      setPfErr(e?.message || '保存失败')
    } finally {
      setPfSaving(false)
    }
  }

  const handleDeleteProfile = async (p: QualityProfile) => {
    const ok = await confirm({
      title: `删除画质策略「${p.name}」`,
      message: '正被想看或追更使用的策略无法删除。',
      confirmLabel: '删除策略',
      destructive: true
    })
    if (!ok) return
    setBusyKey(`del-profile:${p.id}`)
    try {
      await deleteQualityProfile(p.id)
      toast.ok(`已删除策略「${p.name}」`)
      await loadAll()
    } catch (e: any) {
      toast.err(e?.message || '删除失败')
    } finally {
      setBusyKey('')
    }
  }

  const activeTaskCount = tasks.filter((t) => t.state === 'pending' || t.state === 'running').length

  return (
    <div>
      <div className="page-header has-tabs">
        <h1 style={{ margin: 0 }}>入库任务</h1>
        <SegmentedControl
          className="page-header-tabs"
          options={[
            { value: 'confirm', label: `待确认与想看 (${awaitingIntents.length}/${intents.length})` },
            { value: 'tasks', label: `入库执行 (${tasks.length})` },
            { value: 'profiles', label: `画质策略 (${profiles.length})` }
          ]}
          value={tab}
          onChange={setTab}
          ariaLabel="入库任务视图"
        />
        <div className="page-header-actions">
          <button type="button" onClick={loadAll} disabled={loading}>
            {loading ? '刷新中…' : '刷新'}
          </button>
          {tab === 'profiles' && (
            <button type="button" className="primary" onClick={openCreateProfileModal}>
              + 新建画质策略
            </button>
          )}
        </div>
      </div>

      {err && <div className="alert err">{err}</div>}

      {loading && intents.length === 0 && tasks.length === 0 && profiles.length === 0 ? (
        <SkeletonCard />
      ) : (
        <>
          {tab === 'confirm' && (
            <>
              <div className="card">
                <div className="card-header">
                  <h2>待确认</h2>
                </div>
                {awaitingIntents.length === 0 ? (
                  <div className="empty-state">暂无待确认项目</div>
                ) : (
                  <div className="acq-confirm-list">
                    {awaitingIntents.map((intent) => {
                      const candidates = Array.isArray(intent.candidates) ? intent.candidates : []
                      const selectedProvider =
                        targetProviderByIntent[intent.id] ?? intent.target_provider_id ?? ''
                      const selectedProfile =
                        profileByIntent[intent.id] ?? intent.quality_profile_id ?? ''
                      const seriesProgress = formatSeriesProgress(intent)
                      return (
                        <div key={intent.id} className="inset-panel acq-confirm-item">
                          <div className="acq-confirm-head">
                            <div className="row" style={{ gap: 8 }}>
                              <strong>{intent.work_title || intent.work_id}</strong>
                              {intent.work_kind && (
                                <span className="tag">{mediaTypeLabel(intent.work_kind)}</span>
                              )}
                              <span className="tag warn">
                                {intent.intent_type === 'subscribe' ? '追更' : '想看'} ·{' '}
                                {intent.autonomy_mode === 'auto' ? '自动入库' : '手动选源'}
                              </span>
                              {seriesProgress && <span className="tag ok">{seriesProgress}</span>}
                            </div>
                            <div className="row" style={{ gap: 8, flexWrap: 'wrap' }}>
                              {profiles.length > 0 && (
                                <select
                                  aria-label="画质策略"
                                  title="画质策略"
                                  value={selectedProfile}
                                  onChange={(e) =>
                                    setProfileByIntent((prev) => ({
                                      ...prev,
                                      [intent.id]: e.target.value
                                    }))
                                  }
                                >
                                  {profiles.map((p) => (
                                    <option key={p.id} value={p.id}>
                                      {p.name}
                                    </option>
                                  ))}
                                </select>
                              )}
                              {storagePlugins.length > 0 && (
                                <select
                                  aria-label="保存位置"
                                  title="保存位置"
                                  value={selectedProvider}
                                  onChange={(e) =>
                                    setTargetProviderByIntent((prev) => ({
                                      ...prev,
                                      [intent.id]: e.target.value
                                    }))
                                  }
                                >
                                  <option value="">自动选择</option>
                                  {storagePlugins.map((p) => (
                                    <option key={p.id} value={p.id}>
                                      {p.name} ({p.id})
                                    </option>
                                  ))}
                                </select>
                              )}
                              <LoadingButton
                                type="button"
                                loading={busyKey === `reconcile:${intent.id}`}
                                loadingText="匹配中…"
                                onClick={() => handleReconcile(intent)}
                              >
                                重新匹配
                              </LoadingButton>
                              <button
                                type="button"
                                className="danger"
                                disabled={busyKey === `delete-intent:${intent.id}`}
                                onClick={() => handleDeleteIntent(intent)}
                              >
                                删除
                              </button>
                            </div>
                          </div>

                          {intent.last_reason && (
                            <div className="muted" style={{ fontSize: 12, marginTop: 6 }}>
                              等待原因：{intent.last_reason}
                            </div>
                          )}

                          {candidates.length === 0 ? (
                            <div className="muted" style={{ marginTop: 10 }}>
                              暂无匹配资源
                            </div>
                          ) : (
                            <div
                              className="table-scroll"
                              tabIndex={0}
                              role="region"
                              aria-label={`${intent.work_title || intent.work_id} 候选资源`}
                              style={{ marginTop: 10 }}
                            >
                              <table>
                                <thead>
                                  <tr>
                                    <th className="col-wide">候选资源</th>
                                    <th className="col-tags">规格</th>
                                    <th className="col-nowrap">体积</th>
                                    <th className="col-nowrap">匹配度</th>
                                    <th className="col-actions">操作</th>
                                  </tr>
                                </thead>
                                <tbody>
                                  {candidates.map((sc, idx) => {
                                    const c = sc.candidate
                                    const confirmKey = `confirm:${intent.id}:${idx}`
                                    return (
                                      <tr key={c.candidate_id || c.resource_token || idx}>
                                        <td data-label="候选资源" className="col-wide">
                                          <div><strong>{c.title}</strong></div>
                                          {c.provider_hint && (
                                            <div className="muted" style={{ fontSize: 12 }}>
                                              目标：{c.provider_hint}
                                            </div>
                                          )}
                                        </td>
                                        <td data-label="规格" className="col-tags">
                                          <div className="tag-group">
                                            {c.resolution && <span className="tag">{c.resolution}</span>}
                                            {c.hdr && <span className="tag">{c.hdr}</span>}
                                            {c.codec && <span className="tag">{c.codec}</span>}
                                            {(c.subtitle_tags || []).map((st) => (
                                              <span key={st} className="tag ok">{st}</span>
                                            ))}
                                          </div>
                                        </td>
                                        <td data-label="体积" className="col-nowrap">
                                          {formatBytes(c.size_bytes)}
                                        </td>
                                        <td data-label="匹配度" className="col-nowrap">
                                          <div className="tag-group">
                                            <span className={`tag ${sc.eligible ? 'ok' : 'warn'}`}>
                                              {Number(sc.score || 0).toFixed(1)} 分
                                            </span>
                                            <span className="muted" style={{ fontSize: 12 }}>
                                              {Math.round(Number(c.confidence || 0) * 100)}%
                                            </span>
                                          </div>
                                          {sc.reject_reasons && sc.reject_reasons.length > 0 && (
                                            <div className="muted" style={{ fontSize: 11, marginTop: 2 }}>
                                              {sc.reject_reasons.join(', ')}
                                            </div>
                                          )}
                                        </td>
                                        <td data-label="操作" className="col-actions">
                                            <div className="table-actions">
                                              <LoadingButton
                                                type="button"
                                                className="tinted"
                                                loading={busyKey === confirmKey}
                                              loadingText="提交中…"
                                              onClick={() => handleConfirmCandidate(intent, idx, sc)}
                                            >
                                              确认入库
                                            </LoadingButton>
                                          </div>
                                        </td>
                                      </tr>
                                    )
                                  })}
                                </tbody>
                              </table>
                            </div>
                          )}
                        </div>
                      )
                    })}
                  </div>
                )}
              </div>

              <div className="card">
                <div className="card-header">
                  <h2>想看与追更</h2>
                </div>
                {otherIntents.length === 0 ? (
                  <div className="empty-state">
                    {awaitingIntents.length > 0 ? '所有记录均在上方待确认中' : '暂无记录'}
                  </div>
                ) : (
                  <div className="table-scroll" tabIndex={0} role="region" aria-label="想看与追更列表">
                    <table>
                      <thead>
                        <tr>
                          <th className="col-title">作品</th>
                          <th className="col-nowrap">类型 / 模式</th>
                          <th className="col-nowrap">画质策略</th>
                          <th className="col-text">状态</th>
                          <th className="col-nowrap">更新时间</th>
                          <th className="col-actions">操作</th>
                        </tr>
                      </thead>
                      <tbody>
                        {otherIntents.map((it) => {
                          const seriesProgress = formatSeriesProgress(it)
                          const selectedProfile =
                            profileByIntent[it.id] ?? it.quality_profile_id ?? ''
                          return (
                            <tr key={it.id}>
                              <td data-label="作品" className="col-title">
                                <div className="row" style={{ gap: 6 }}>
                                  <strong>{it.work_title || it.work_id}</strong>
                                  {seriesProgress && <span className="tag ok">{seriesProgress}</span>}
                                </div>
                                {it.work_kind && (
                                  <div className="muted" style={{ fontSize: 12 }}>
                                    {mediaTypeLabel(it.work_kind)}
                                  </div>
                                )}
                              </td>
                              <td data-label="类型 / 模式" className="col-nowrap">
                                {it.intent_type === 'subscribe' ? '追更' : '想看'} ·{' '}
                                {it.autonomy_mode === 'auto' ? '自动入库' : '手动选源'}
                              </td>
                              <td data-label="画质策略" className="col-nowrap">
                                {profiles.length > 0 && it.state !== 'fulfilled' ? (
                                  <select
                                    aria-label={`选择 ${it.work_title || it.work_id} 的画质策略`}
                                    value={selectedProfile}
                                    onChange={(e) =>
                                      setProfileByIntent((prev) => ({
                                        ...prev,
                                        [it.id]: e.target.value
                                      }))
                                    }
                                    style={{ width: 'auto', minWidth: 112, maxWidth: 150 }}
                                  >
                                    {profiles.map((p) => (
                                      <option key={p.id} value={p.id}>
                                        {p.name}
                                      </option>
                                    ))}
                                  </select>
                                ) : (
                                  profileNameMap.get(it.quality_profile_id) || it.quality_profile_id
                                )}
                              </td>
                              <td data-label="状态" className="col-text">
                                <span className={intentStateTagClass(it.state)}>
                                  {intentStateLabel(it.state)}
                                </span>
                                {it.last_reason && (
                                  <div
                                    className="muted"
                                    style={{ fontSize: 12, marginTop: 4, maxWidth: 220, overflowWrap: 'anywhere' }}
                                  >
                                    {it.last_reason}
                                  </div>
                                )}
                              </td>
                              <td data-label="更新时间" className="col-nowrap">
                                {formatShortDateTime(it.updated_at)}
                              </td>
                              <td data-label="操作" className="col-actions">
                                <div className="table-actions wrap-compact">
                                  {it.projected_item_id && onPlayItem && (
                                    <button
                                      type="button"
                                      className="ok"
                                      onClick={() => onPlayItem(it.projected_item_id!)}
                                    >
                                      播放
                                    </button>
                                  )}
                                  {it.projected_item_id && onOpenLocalItem && (
                                    <button
                                      type="button"
                                      onClick={() => onOpenLocalItem(it.projected_item_id!)}
                                    >
                                      详情
                                    </button>
                                  )}
                                  {it.state !== 'fulfilled' && (
                                    <LoadingButton
                                      type="button"
                                      className="tinted"
                                      loading={busyKey === `reconcile:${it.id}`}
                                      loadingText="匹配中…"
                                      onClick={() => handleReconcile(it)}
                                    >
                                      重新匹配
                                    </LoadingButton>
                                  )}
                                  <button
                                    type="button"
                                    className="danger"
                                    disabled={busyKey === `delete-intent:${it.id}`}
                                    onClick={() => handleDeleteIntent(it)}
                                  >
                                    删除
                                  </button>
                                </div>
                              </td>
                            </tr>
                          )
                        })}
                      </tbody>
                    </table>
                  </div>
                )}
              </div>
            </>
          )}

          {tab === 'tasks' && (
            <div className="card">
              <div className="card-header">
                <h2>入库执行记录</h2>
              </div>
              {tasks.length === 0 ? (
                <div className="empty-state">暂无入库任务</div>
              ) : (
                <div className="table-scroll" tabIndex={0} role="region" aria-label="入库执行记录">
                  <table>
                    <thead>
                      <tr>
                        <th className="col-title">作品 / 候选</th>
                        <th className="col-tags">使用插件</th>
                        <th className="col-nowrap">状态</th>
                        <th className="col-nowrap">进度</th>
                        <th className="col-text">结果</th>
                        <th className="col-nowrap">更新时间</th>
                        <th className="col-actions">操作</th>
                      </tr>
                    </thead>
                    <tbody>
                      {tasks.map((t) => {
                        const pct = Math.min(100, Math.max(0, Number(t.progress_pct || 0)))
                        return (
                          <tr key={t.id}>
                            <td data-label="作品 / 候选" className="col-title">
                              <div><strong>{t.work_title || t.work_id}</strong></div>
                              {t.candidate?.title && (
                                <div className="muted" style={{ fontSize: 12 }}>
                                  {t.candidate.title}
                                </div>
                              )}
                            </td>
                            <td data-label="使用插件" className="col-tags">
                              <div className="tag-group">
                                {t.resolver_plugin_id && <span className="tag">{t.resolver_plugin_id}</span>}
                                {t.transfer_plugin_id && <span className="tag">{t.transfer_plugin_id}</span>}
                                {t.target_provider_id && <span className="tag ok">{t.target_provider_id}</span>}
                              </div>
                            </td>
                            <td data-label="状态" className="col-nowrap">
                              <span className={acqStateTagClass(t.state)}>
                                {acquisitionStateLabel(t.state)}
                              </span>
                            </td>
                            <td data-label="进度" className="col-nowrap">
                              <div className="acq-progress-wrap">
                                <div className="gpu-bar" style={{ width: 84 }}>
                                  <div className="gpu-bar-fill" style={{ width: `${pct}%` }} />
                                </div>
                                <span className="muted" style={{ fontSize: 12 }}>{pct}%</span>
                              </div>
                            </td>
                            <td data-label="结果" className="col-text">
                              {t.bound_source_id ? (
                                <code>{t.bound_source_id}</code>
                              ) : t.error_detail ? (
                                <span style={{ color: 'var(--danger-text)', fontSize: 12 }}>
                                  {t.error_detail}
                                </span>
                              ) : (
                                '-'
                              )}
                            </td>
                            <td data-label="更新时间" className="col-nowrap">
                              {formatShortDateTime(t.updated_at)}
                            </td>
                            <td data-label="操作" className="col-actions">
                              <div className="table-actions">
                                <LoadingButton
                                  type="button"
                                  className="tinted"
                                  loading={busyKey === `poll:${t.id}`}
                                  loadingText="刷新中…"
                                  onClick={() => handlePollTask(t)}
                                >
                                  刷新状态
                                </LoadingButton>
                              </div>
                            </td>
                          </tr>
                        )
                      })}
                    </tbody>
                  </table>
                </div>
              )}
            </div>
          )}

          {tab === 'profiles' && (
            <>
              <div className="card" style={{ marginBottom: 16 }}>
                <div className="card-header">
                  <h2>默认下载与入库方式</h2>
                </div>
                <form onSubmit={saveIntakeSettings}>
                  <div className="form-grid">
                    <label>
                      默认下载器
                      <select value={defaultTransferId} onChange={(e) => setDefaultTransferId(e.target.value)}>
                        <option value="">自动选择</option>
                        {transferPlugins.map((p) => (
                          <option key={p.id} value={p.id}>{p.name} ({p.id})</option>
                        ))}
                        {defaultTransferId && !transferPlugins.some((p) => p.id === defaultTransferId) && (
                          <option value={defaultTransferId}>{defaultTransferId}</option>
                        )}
                      </select>
                    </label>
                    <label>
                      下载器自动入库方式
                      <select value={localIntakeMode} onChange={(e) => setLocalIntakeMode(e.target.value)}>
                        <option value="hardlink">硬链接（推荐）</option>
                        <option value="readonly_mount">直接使用原路径</option>
                        <option value="copy">复制到媒体库</option>
                        <option value="move">移动到媒体库</option>
                      </select>
                    </label>
                  </div>
                  <div className="form-footer" style={{ justifyContent: 'flex-end' }}>
                    <LoadingButton type="submit" className="primary" loading={intakeSaving} loadingText="保存中…">
                      保存策略
                    </LoadingButton>
                  </div>
                </form>
              </div>

              <div className="card">
                <div className="card-header">
                  <h2>画质策略</h2>
                </div>
              {profiles.length === 0 ? (
                <div className="empty-state">暂无画质策略</div>
              ) : (
                <div className="table-scroll" tabIndex={0} role="region" aria-label="画质策略列表">
                  <table>
                    <thead>
                      <tr>
                        <th className="col-title">策略名称</th>
                        <th className="col-tags">分辨率 / 编码 / HDR</th>
                        <th className="col-tags">字幕与排除词</th>
                        <th className="col-nowrap">体积 / 匹配度</th>
                        <th className="col-actions">操作</th>
                      </tr>
                    </thead>
                    <tbody>
                      {profiles.map((p) => {
                        const r = extractRules(p)
                        const sizeText =
                          r.min_size_mb || r.max_size_mb
                            ? `${r.min_size_mb ?? 0}–${r.max_size_mb ?? '∞'} MB`
                            : '不限'
                        const confText =
                          r.min_confidence !== undefined
                            ? `≥ ${Math.round(r.min_confidence * 100)}%`
                            : '-'
                        return (
                          <tr key={p.id}>
                            <td data-label="策略名称" className="col-title">
                              <div className="row" style={{ gap: 6 }}>
                                <strong>{p.name}</strong>
                                {p.is_default && <span className="tag ok">默认</span>}
                              </div>
                              {p.description && (
                                <div className="muted" style={{ fontSize: 12 }}>
                                  {p.description}
                                </div>
                              )}
                            </td>
                            <td data-label="分辨率 / 编码 / HDR" className="col-tags">
                              <div className="tag-group">
                                {(r.preferred_resolutions || []).map((res) => (
                                  <span key={`res-${res}`} className="tag">{res}</span>
                                ))}
                                {(r.preferred_codecs || []).map((c) => (
                                  <span key={`codec-${c}`} className="tag">{c}</span>
                                ))}
                                {r.require_hdr ? (
                                  <span className="tag warn">仅限 HDR</span>
                                ) : r.prefer_hdr ? (
                                  <span className="tag ok">优先 HDR</span>
                                ) : null}
                              </div>
                            </td>
                            <td data-label="字幕与排除词" className="col-tags">
                              <div className="tag-group">
                                {(r.preferred_subtitles || []).map((sub) => (
                                  <span key={`sub-${sub}`} className="tag ok">{sub}</span>
                                ))}
                                {(r.exclude_keywords || []).map((kw) => (
                                  <span key={`ex-${kw}`} className="tag err">-{kw}</span>
                                ))}
                              </div>
                            </td>
                            <td data-label="体积 / 匹配度" className="col-nowrap">
                              <div>{sizeText}</div>
                              <div className="muted" style={{ fontSize: 12 }}>匹配度 {confText}</div>
                            </td>
                            <td data-label="操作" className="col-actions">
                              <div className="table-actions">
                                <button type="button" onClick={() => openEditProfileModal(p)}>
                                  编辑
                                </button>
                                <button
                                  type="button"
                                  className="danger"
                                  disabled={Boolean(p.is_default) || busyKey === `del-profile:${p.id}`}
                                  title={p.is_default ? '默认策略不可删除' : '删除画质策略'}
                                  onClick={() => handleDeleteProfile(p)}
                                >
                                  删除
                                </button>
                              </div>
                            </td>
                          </tr>
                        )
                      })}
                    </tbody>
                  </table>
                </div>
              )}
              </div>
            </>
          )}
        </>
      )}

      <Modal
        open={profileModalOpen}
        title={editingProfileId ? '编辑画质策略' : '新建画质策略'}
        width="min(620px, 100%)"
        onClose={() => setProfileModalOpen(false)}
        footer={
          <>
            <button type="button" onClick={() => setProfileModalOpen(false)}>取消</button>
            <LoadingButton type="submit" form="acq-profile-form" className="primary" loading={pfSaving} loadingText="保存中…">
              保存策略
            </LoadingButton>
          </>
        }
      >
        {pfErr && <div className="alert err" style={{ marginBottom: 0 }}>{pfErr}</div>}

        <form id="acq-profile-form" onSubmit={handleSaveProfile} className="config-fields" style={{ gap: 12 }}>
          <div className="settings-fields-2col">
            <label>
              策略名称
              <input
                value={pfName}
                onChange={(e) => setPfName(e.target.value)}
                placeholder="如：4K 杜比视界优先"
                required
              />
            </label>
            <label>
              策略编号
              <input
                value={pfId}
                onChange={(e) => setPfId(e.target.value)}
                placeholder="如：uhd_dv"
                disabled={Boolean(editingProfileId)}
                required={!editingProfileId}
              />
            </label>
          </div>

          <label>
            策略说明
            <input
              value={pfDesc}
              onChange={(e) => setPfDesc(e.target.value)}
              placeholder="可选，简述画质偏好"
            />
          </label>

          <div className="settings-fields-2col">
            <label>
              偏好分辨率（逗号分隔）
              <input
                value={pfResolutions}
                onChange={(e) => setPfResolutions(e.target.value)}
                placeholder="2160p, 1080p, 720p"
              />
            </label>
            <label>
              偏好视频编码（逗号分隔）
              <input
                value={pfCodecs}
                onChange={(e) => setPfCodecs(e.target.value)}
                placeholder="hevc, av1, h264"
              />
            </label>
          </div>

          <div className="settings-fields-2col">
            <label>
              偏好字幕标签（逗号分隔）
              <input
                value={pfSubtitles}
                onChange={(e) => setPfSubtitles(e.target.value)}
                placeholder="zh, chs, cht"
              />
            </label>
            <label>
              排除关键词（逗号分隔）
              <input
                value={pfExclude}
                onChange={(e) => setPfExclude(e.target.value)}
                placeholder="cam, ts, tc"
              />
            </label>
          </div>

          <div className="form-grid">
            <label>
              最小体积（MB）
              <input
                type="number"
                min={0}
                value={pfMinSizeMB}
                onChange={(e) => setPfMinSizeMB(e.target.value)}
                placeholder="100"
              />
            </label>
            <label>
              最大体积（MB）
              <input
                type="number"
                min={0}
                value={pfMaxSizeMB}
                onChange={(e) => setPfMaxSizeMB(e.target.value)}
                placeholder="20480"
              />
            </label>
            <label>
              最低匹配度（%）
              <input
                type="number"
                min={0}
                max={100}
                step={5}
                value={pfMinConfidence}
                onChange={(e) => setPfMinConfidence(e.target.value)}
                placeholder="75"
              />
            </label>
          </div>

          <div className="settings-fields-2col">
            <label className="toggle-card">
              <div>
                <div className="toggle-card-title">优先 HDR</div>
              </div>
              <input
                type="checkbox"
                className="switch-input"
                checked={pfPreferHDR}
                onChange={(e) => setPfPreferHDR(e.target.checked)}
              />
            </label>
            <label className="toggle-card">
              <div>
                <div className="toggle-card-title">仅限 HDR</div>
              </div>
              <input
                type="checkbox"
                className="switch-input"
                checked={pfRequireHDR}
                onChange={(e) => setPfRequireHDR(e.target.checked)}
              />
            </label>
          </div>

          <label className="toggle-card">
            <div>
              <div className="toggle-card-title">设为默认策略</div>
            </div>
            <input
              type="checkbox"
              className="switch-input"
              checked={pfIsDefault}
              onChange={(e) => setPfIsDefault(e.target.checked)}
            />
          </label>

        </form>
      </Modal>
    </div>
  )
}
