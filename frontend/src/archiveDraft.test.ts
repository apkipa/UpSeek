import { beforeEach, describe, expect, it } from 'vitest'
import {
  archiveDraft,
  clearArchiveDraft,
  extractHttpUrl,
  hasArchiveDraft,
  onLeaveArchiveRoute,
  pickDefaultPreviewIndexes,
} from './archiveDraft'

describe('archiveDraft & URL helpers', () => {
  beforeEach(() => {
    clearArchiveDraft()
  })

  it('extracts clean HTTP(S) URLs from mobile share text and strips trailing CJK/ASCII punctuation', () => {
    expect(
      extractHttpUrl('【【官方】课程合集-哔哩哔哩】 https://www.bilibili.com/video/BV1GJ411x7h7/?p=2，快来看看！'),
    ).toBe('https://www.bilibili.com/video/BV1GJ411x7h7/?p=2')

    expect(extractHttpUrl('来看看这个视频 "https://youtu.be/jNQXAC9IVRw?t=12".')).toBe(
      'https://youtu.be/jNQXAC9IVRw?t=12',
    )

    expect(extractHttpUrl('分享自UP主（https://space.bilibili.com/163637592）')).toBe(
      'https://space.bilibili.com/163637592',
    )

    expect(extractHttpUrl('javascript:alert(1)')).toBeNull()
    expect(extractHttpUrl('普通文本不含链接')).toBeNull()
  })

  it('pre-selects single unarchived items and explicit ?p=N multi-part links', () => {
    expect(
      pickDefaultPreviewIndexes('https://www.bilibili.com/video/BV1xx', [
        { source_url: 'https://www.bilibili.com/video/BV1xx', source_key: 'BV1xx', title: 'A', part_title: '', duration_sec: 10, cover_url: '' },
      ]),
    ).toEqual([0])

    expect(
      pickDefaultPreviewIndexes('https://www.bilibili.com/video/BV1xx', [
        { source_url: 'https://www.bilibili.com/video/BV1xx', source_key: 'BV1xx', title: 'A', part_title: '', duration_sec: 10, cover_url: '', archived_video_id: 88 },
      ]),
    ).toEqual([])

    const parts = [
      { source_url: 'https://www.bilibili.com/video/BV1xx?p=1', source_key: 'BV1xx:1', title: 'A', part_title: 'P1', duration_sec: 10, cover_url: '' },
      { source_url: 'https://www.bilibili.com/video/BV1xx?p=2', source_key: 'BV1xx:2', title: 'A', part_title: 'P2', duration_sec: 20, cover_url: '' },
    ]
    expect(pickDefaultPreviewIndexes('https://www.bilibili.com/video/BV1xx?p=2', parts)).toEqual([1])
    expect(pickDefaultPreviewIndexes('https://www.bilibili.com/video/BV1xx', parts)).toEqual([])
  })

  it('preserves draft across route leave when dirty, and resets keepArchiving when leaving empty Step 1', () => {
    archiveDraft.keepArchiving = true
    expect(hasArchiveDraft.value).toBe(false)
    onLeaveArchiveRoute()
    expect(archiveDraft.keepArchiving).toBe(false)

    archiveDraft.urlInput = 'https://www.bilibili.com/video/BV1xx'
    archiveDraft.keepArchiving = true
    expect(hasArchiveDraft.value).toBe(true)
    onLeaveArchiveRoute()
    expect(archiveDraft.urlInput).toBe('https://www.bilibili.com/video/BV1xx')
    expect(archiveDraft.keepArchiving).toBe(true)

    archiveDraft.creatorId = 42
    clearArchiveDraft({ keepCreator: true, keepContinueFlag: true })
    expect(archiveDraft.step).toBe(1)
    expect(archiveDraft.urlInput).toBe('')
    expect(archiveDraft.creatorId).toBe(42)
    expect(archiveDraft.keepArchiving).toBe(true)
  })
})
