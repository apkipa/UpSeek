import { describe, expect, it } from 'vitest'
import type { SubtitleHit, Video } from './api'
import {
  highlightParts,
  ingestModeText,
  isCancelledVideo,
  taskStatusLabel,
  taskStatusVariant,
  taskTypeLabel,
  videoBadges,
} from './videoMeta'

function stubVideo(patch: Partial<Video> = {}): Video {
  return {
    id: 1,
    creator_id: 1,
    creator_name: 'tester',
    creator_space_url: '',
    platform: 'bilibili',
    ingest_mode: 'URL_FETCH',
    title: 'demo',
    part_title: '',
    description: '',
    tags: [],
    duration_sec: 60,
    pub_time: null,
    created_at: '2026-01-01T00:00:00Z',
    updated_at: '2026-01-01T00:00:00Z',
    source_url: '',
    cover_hash: '',
    has_video: true,
    media_status: 'READY',
    cc_status: 'READY',
    asr_status: 'EMPTY',
    visual_status: 'PENDING',
    summary_status: 'READY',
    norm_version: 1,
    visual_state: 'PENDING',
    visual_model: '',
    task_status: 'DONE',
    ...patch,
  }
}

describe('videoMeta', () => {
  it('formats ingest mode labels', () => {
    expect(ingestModeText('FILE_UPLOAD')).toBe('本地上传')
    expect(ingestModeText('URL_FETCH')).toBe('链接抓取')
    expect(ingestModeText('CUSTOM')).toBe('CUSTOM')
  })

  it('collapses unstarted cancelled ingests into a single badge', () => {
    const cancelled = stubVideo({ media_status: 'PENDING', task_status: 'CANCELLED' })
    expect(isCancelledVideo(cancelled)).toBe(true)
    expect(videoBadges(cancelled).map((b) => [b.text, b.cls])).toEqual([['已取消', 'na']])
  })

  it('renders task state and five track badges consistently', () => {
    const running = stubVideo({ task_status: 'running' })
    expect(videoBadges(running).map((b) => [b.text, b.cls])).toEqual([
      ['处理中', 'run'],
      ['CC', 'ok'],
      ['ASR', 'na'],
      ['台词索引', 'ok'],
      ['画面索引', 'na'],
      ['AI 导读', 'ok'],
    ])
  })

  it('highlights outdated visual space with warn tone', () => {
    const outdated = stubVideo({ visual_status: 'READY', visual_state: 'OUTDATED' })
    const visual = videoBadges(outdated).find((b) => b.text === '画面索引')
    expect(visual?.cls).toBe('warn')
  })

  it('slices subtitle snippets by Unicode code points', () => {
    const hit: SubtitleHit = {
      start_sec: 1,
      end_sec: 3,
      track: 'cc',
      snippet: '前😀中测试后',
      hl_start: 2,
      hl_end: 5,
      score: 1,
    }
    expect(highlightParts(hit)).toEqual({
      before: '前😀',
      mark: '中测试',
      after: '后',
    })
  })

  it('maps task stage labels and status tones consistently across views', () => {
    expect(taskTypeLabel('ASR')).toBe('语音识别')
    expect(taskTypeLabel('SPRITE')).toBe('雪碧图')
    expect(taskTypeLabel('VISUAL')).toBe('画面索引')
    expect(taskStatusLabel('RUNNING')).toBe('运行中')
    expect(taskStatusLabel('CANCELLED')).toBe('已取消')
    expect(taskStatusVariant('RUNNING')).toBe('brand')
    expect(taskStatusVariant('DONE')).toBe('ok')
    expect(taskStatusVariant('FAILED')).toBe('err')
    expect(taskStatusVariant('CANCELLED')).toBe('err')
    expect(taskStatusVariant('PENDING')).toBe('default')
  })
})
