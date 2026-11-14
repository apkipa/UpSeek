import { describe, expect, it } from 'vitest'
import type { VisualHit } from './api'
import {
  TIMELINE_BIN_COUNT,
  buildTimelineModel,
  jumpUrlForSec,
  normalizeHeatScore,
  scoreRangeFromHits,
  scoreRangeFromVideos,
} from './visualHeatmap'

describe('visualHeatmap', () => {
  it('keeps top hits at 1.0 and preserves near-ties without artificial stretching', () => {
    expect(normalizeHeatScore(0.68, 0.68, 0.68)).toBe(1)
    // Spread is only 0.02 (< 0.12 floor), so 0.66 stays bright instead of dropping to 0.18.
    expect(normalizeHeatScore(0.66, 0.66, 0.68)).toBeCloseTo(1 - 0.02 / 0.12, 5)
  })

  it('fades wide-spread low-score companion clusters to the 0.18 floor', () => {
    expect(normalizeHeatScore(0.75, 0.45, 0.75)).toBe(1)
    expect(normalizeHeatScore(0.45, 0.45, 0.75)).toBe(0.18)
    expect(normalizeHeatScore(0.60, 0.45, 0.75)).toBeCloseTo(0.5, 5)
  })

  it('computes score ranges across hits and grouped videos', () => {
    expect(scoreRangeFromHits([])).toEqual({ min: 0, max: 1 })
    const hits: VisualHit[] = [
      { rep_sec: 10, intervals: [{ start_sec: 9, end_sec: 12 }], score: 0.72 },
      { rep_sec: 40, intervals: [{ start_sec: 39, end_sec: 41 }], score: 0.51 },
    ]
    expect(scoreRangeFromHits(hits)).toEqual({ min: 0.51, max: 0.72 })
    expect(scoreRangeFromVideos([{ hits }, { hits: [{ rep_sec: 5, intervals: [], score: 0.81 }] }])).toEqual({
      min: 0.51,
      max: 0.81,
    })
  })

  it('maps short hits in a 2-hour video to at least one visible bin and rewrites secondary interval jump URLs', () => {
    const hit: VisualHit = {
      rep_sec: 14.5,
      intervals: [
        { start_sec: 12, end_sec: 15 },
        { start_sec: 3600, end_sec: 3602 },
      ],
      score: 0.74,
      jump_url: 'https://www.bilibili.com/video/BV1xx411c7mD?p=2&t=14',
    }
    const model = buildTimelineModel([hit], 7200, { min: 0.5, max: 0.74 }, TIMELINE_BIN_COUNT)
    expect(model.spanSec).toBe(7200)
    const active = model.bins.filter((b) => b.hitCount > 0)
    expect(active.length).toBe(2)
    expect(active[0].jumpSec).toBe(14.5)
    expect(active[0].jumpUrl).toBe('https://www.bilibili.com/video/BV1xx411c7mD?p=2&t=14')
    expect(active[1].jumpSec).toBe(3600)
    expect(active[1].jumpUrl).toBe('https://www.bilibili.com/video/BV1xx411c7mD?p=2&t=3600')
  })

  it('falls back to max hit timestamp when duration_sec is 0 and handles YouTube t=...s URLs', () => {
    const hit: VisualHit = {
      rep_sec: 95,
      intervals: [{ start_sec: 90, end_sec: 100 }],
      score: 0.62,
      jump_url: 'https://www.youtube.com/watch?v=dQw4w9WgXcQ&t=95s',
    }
    const model = buildTimelineModel([hit], 0, { min: 0.62, max: 0.62 }, 10)
    expect(model.spanSec).toBe(100)
    expect(model.bins[9].norm).toBe(1)
    expect(jumpUrlForSec(hit.jump_url, 120.8)).toBe('https://www.youtube.com/watch?v=dQw4w9WgXcQ&t=120s')
  })
})
