import type { VisualHit } from './api'

export const TIMELINE_BIN_COUNT = 96

export interface ScoreRange {
  min: number
  max: number
}

export interface TimelineBin {
  index: number
  startSec: number
  endSec: number
  hitCount: number
  maxScore: number
  norm: number
  bestHit: VisualHit | null
  jumpSec: number
  jumpUrl?: string
}

export interface TimelineModel {
  spanSec: number
  bins: TimelineBin[]
}

export function scoreRangeFromHits(hits: readonly VisualHit[]): ScoreRange {
  let min = Number.POSITIVE_INFINITY
  let max = Number.NEGATIVE_INFINITY
  for (const h of hits) {
    if (h.score < min) min = h.score
    if (h.score > max) max = h.score
  }
  if (!Number.isFinite(min) || !Number.isFinite(max)) return { min: 0, max: 1 }
  return { min, max }
}

export function scoreRangeFromVideos(videos: readonly { hits: readonly VisualHit[] }[]): ScoreRange {
  let min = Number.POSITIVE_INFINITY
  let max = Number.NEGATIVE_INFINITY
  for (const v of videos) {
    for (const h of v.hits) {
      if (h.score < min) min = h.score
      if (h.score > max) max = h.score
    }
  }
  if (!Number.isFinite(min) || !Number.isFinite(max)) return { min: 0, max: 1 }
  return { min, max }
}

/**
 * Page-relative score normalization without a global cosine threshold:
 * keeps near-ties visibly bright (minimum denominator 0.12) while fading
 * low-score companion clusters down to 0.18 background trace intensity.
 */
export function normalizeHeatScore(score: number, pageMin: number, pageMax: number): number {
  const span = Math.max(pageMax - pageMin, 0.12)
  const raw = 1 - (pageMax - score) / span
  return Math.min(1, Math.max(0.18, raw))
}

/**
 * Rewrites the timestamp parameter (`t=14` or `t=14s`) on a backend-rendered
 * jump URL when jumping to a secondary merged interval of the same medoid cluster.
 */
export function jumpUrlForSec(baseJumpUrl: string | undefined, sec: number): string | undefined {
  if (!baseJumpUrl) return undefined
  try {
    const u = new URL(baseJumpUrl)
    if (!u.searchParams.has('t')) return baseJumpUrl
    const cur = u.searchParams.get('t') ?? ''
    const target = Math.max(0, Math.floor(sec))
    u.searchParams.set('t', cur.endsWith('s') ? `${target}s` : String(target))
    return u.toString()
  } catch {
    return baseJumpUrl
  }
}

export function buildTimelineModel(
  hits: readonly VisualHit[],
  durationSec: number,
  range: ScoreRange,
  binCount = TIMELINE_BIN_COUNT,
): TimelineModel {
  const count = Math.max(1, Math.floor(binCount))
  let maxHitSec = 0
  for (const h of hits) {
    if (h.rep_sec > maxHitSec) maxHitSec = h.rep_sec
    for (const iv of h.intervals) {
      if (iv.end_sec > maxHitSec) maxHitSec = iv.end_sec
    }
  }
  const spanSec = Math.max(durationSec > 0 ? durationSec : 0, Math.ceil(maxHitSec), 1)
  const binWidth = spanSec / count

  const bins: TimelineBin[] = Array.from({ length: count }, (_, i) => ({
    index: i,
    startSec: i * binWidth,
    endSec: (i + 1) * binWidth,
    hitCount: 0,
    maxScore: 0,
    norm: 0,
    bestHit: null,
    jumpSec: 0,
    jumpUrl: undefined,
  }))

  for (const hit of hits) {
    const norm = normalizeHeatScore(hit.score, range.min, range.max)
    const segments = hit.intervals.length > 0
      ? hit.intervals
      : [{ start_sec: hit.rep_sec, end_sec: hit.rep_sec }]

    for (const seg of segments) {
      const s = Math.max(0, Math.min(seg.start_sec, spanSec))
      const e = Math.max(s, Math.min(seg.end_sec, spanSec))
      const firstBin = Math.min(count - 1, Math.max(0, Math.floor(s / binWidth)))
      const lastBin = Math.min(count - 1, Math.max(firstBin, Math.floor(Math.max(s, e - 1e-6) / binWidth)))
      const repInside = hit.rep_sec >= seg.start_sec - 1e-6 && hit.rep_sec <= seg.end_sec + 1e-6
      const targetSec = repInside ? hit.rep_sec : seg.start_sec
      const targetUrl = repInside ? hit.jump_url : jumpUrlForSec(hit.jump_url, targetSec)

      for (let idx = firstBin; idx <= lastBin; idx++) {
        const bin = bins[idx]
        bin.hitCount++
        if (bin.bestHit === null || hit.score > bin.maxScore) {
          bin.maxScore = hit.score
          bin.norm = norm
          bin.bestHit = hit
          bin.jumpSec = targetSec
          bin.jumpUrl = targetUrl
        }
      }
    }
  }

  return { spanSec, bins }
}
