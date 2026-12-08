import { useCallback, useEffect, useRef, useState } from 'react'
import {
  createIntent,
  deleteIntent,
  listIntents,
  type AutonomyMode,
  type CreateIntentPayload,
  type WorkIntent
} from '../lib/api'
import type { DiscoverCard, DiscoverDetailTarget } from '../lib/discoverTypes'
import { intentStateLabel } from '../lib/labels'
import { useToast } from './useToast'

/**
 * Shared Cinema hook for managing declarative Want / Subscribe intents
 * across Discover and Favorites views.
 */
export function useIntents() {
  const [intents, setIntents] = useState<WorkIntent[]>([])
  const [intentKeyMap, setIntentKeyMap] = useState<Record<string, string>>({})
  const [autonomyMode, setAutonomyMode] = useState<AutonomyMode>('auto')
  const abortRef = useRef<AbortController | null>(null)
  const toast = useToast()

  const loadIntents = useCallback(async () => {
    abortRef.current?.abort()
    const controller = new AbortController()
    abortRef.current = controller
    try {
      const items = await listIntents(controller.signal)
      if (controller.signal.aborted) return
      setIntents(items)
    } catch {
      // ignore when intent API is temporarily unavailable
    }
  }, [])

  useEffect(() => {
    loadIntents()
    return () => abortRef.current?.abort()
  }, [loadIntents])

  const resolveIntentForCard = useCallback(
    (card: DiscoverCard): WorkIntent | undefined => {
      const mappedId = card.canonical_key ? intentKeyMap[card.canonical_key] : ''
      if (mappedId) {
        const hit = intents.find((it) => it.id === mappedId)
        if (hit) return hit
      }
      const targetKind = card.media_type === 'tv' ? 'series' : 'movie'
      const normTitle = (card.title || '').trim().toLowerCase()
      return intents.find((it) => {
        const kindMatch = !it.work_kind || it.work_kind === targetKind
        if (card.tmdb_id && it.tmdb_id && card.tmdb_id === it.tmdb_id && kindMatch) return true
        if (card.douban_id && it.douban_id && card.douban_id === it.douban_id && kindMatch) return true
        if (card.imdb_id && it.imdb_id && card.imdb_id === it.imdb_id && kindMatch) return true
        if (card.bangumi_id && it.bangumi_id && card.bangumi_id === it.bangumi_id && kindMatch) return true
        if (normTitle && it.work_title && it.work_title.trim().toLowerCase() === normTitle && kindMatch) {
          return true
        }
        return false
      })
    },
    [intents, intentKeyMap]
  )

  const resolveIntentForTarget = useCallback(
    (target: DiscoverDetailTarget | null): WorkIntent | undefined => {
      if (!target) return undefined
      if (target.fallbackCard) {
        const hit = resolveIntentForCard(target.fallbackCard)
        if (hit) return hit
      }
      const targetKind = target.mediaType === 'tv' ? 'series' : 'movie'
      return intents.find((it) => {
        const kindMatch = !it.work_kind || it.work_kind === targetKind
        if (target.provider === 'tmdb' && it.tmdb_id === target.id && kindMatch) return true
        if (target.provider === 'douban' && it.douban_id === target.id && kindMatch) return true
        return false
      })
    },
    [intents, resolveIntentForCard]
  )

  const submitIntent = useCallback(
    async (payload: CreateIntentPayload, canonicalKey = ''): Promise<WorkIntent | null> => {
      try {
        const res = await createIntent(payload)
        const nextIntent = res.intent
        setIntents((prev) => {
          const rest = prev.filter((it) => it.id !== nextIntent.id && it.work_id !== nextIntent.work_id)
          return [nextIntent, ...rest]
        })
        if (canonicalKey) {
          setIntentKeyMap((prev) => ({ ...prev, [canonicalKey]: nextIntent.id }))
        }
        const actionWord = payload.intent_type === 'subscribe' ? '追更' : '想看'
        toast.ok(`已加入${actionWord} · ${intentStateLabel(nextIntent.state)}`)
        return nextIntent
      } catch (e: any) {
        toast.err(e?.message || '加入想看失败')
        return null
      }
    },
    [toast]
  )

  const quickCreateIntent = useCallback(
    (card: DiscoverCard) => {
      const isSeries = card.media_type === 'tv'
      void submitIntent(
        {
          title: card.title,
          original_title: card.original_title || undefined,
          year: card.year || undefined,
          kind: isSeries ? 'series' : 'movie',
          tmdb_id: card.tmdb_id || undefined,
          douban_id: card.douban_id || undefined,
          imdb_id: card.imdb_id || undefined,
          bangumi_id: card.bangumi_id || undefined,
          poster_url: card.poster_url || undefined,
          overview: card.overview || undefined,
          intent_type: isSeries ? 'subscribe' : 'want',
          autonomy_mode: autonomyMode,
          auto_reconcile: true
        },
        card.canonical_key
      )
    },
    [autonomyMode, submitIntent]
  )

  const removeIntent = useCallback(
    async (intentId: string): Promise<boolean> => {
      try {
        await deleteIntent(intentId)
        setIntents((prev) => prev.filter((it) => it.id !== intentId))
        toast.ok('已取消想看')
        return true
      } catch (e: any) {
        toast.err(e?.message || '操作失败')
        return false
      }
    },
    [toast]
  )

  return {
    intents,
    autonomyMode,
    setAutonomyMode,
    loadIntents,
    resolveIntentForCard,
    resolveIntentForTarget,
    submitIntent,
    quickCreateIntent,
    removeIntent
  }
}
