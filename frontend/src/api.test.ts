import { afterEach, describe, expect, it, vi } from 'vitest'
import { ApiError, api, fmtSeconds } from './api'

afterEach(() => {
  vi.restoreAllMocks()
})

describe('fmtSeconds', () => {
  it('prints mm:ss below an hour', () => {
    expect(fmtSeconds(0)).toBe('00:00')
    expect(fmtSeconds(59)).toBe('00:59')
    expect(fmtSeconds(61)).toBe('01:01')
    expect(fmtSeconds(3599)).toBe('59:59')
  })

  it('prints hh:mm:ss from the first hour on', () => {
    expect(fmtSeconds(3600)).toBe('01:00:00')
    expect(fmtSeconds(3661)).toBe('01:01:01')
    expect(fmtSeconds(36000)).toBe('10:00:00')
  })

  it('floors fractions and clamps negatives', () => {
    expect(fmtSeconds(61.9)).toBe('01:01')
    expect(fmtSeconds(-3)).toBe('00:00')
  })
})

describe('CAS image URL builders', () => {
  it('attaches ?h= only when a SHA-256 hash is known', () => {
    expect(api.cover(42)).toBe('/api/v1/videos/42/cover')
    expect(api.cover(42, 'abc123')).toBe('/api/v1/videos/42/cover?h=abc123')
    expect(api.creatorAvatar(7)).toBe('/api/v1/creators/7/avatar')
    expect(api.creatorAvatar(7, 'def456')).toBe('/api/v1/creators/7/avatar?h=def456')
  })
})

describe('decoupled upload & creator endpoints', () => {
  it('routes upload session calls to /api/v1/uploads/*', async () => {
    const fetchMock = vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url = String(input)
      if (url === '/api/v1/uploads/init') {
        return new Response(
          JSON.stringify({
            session_id: 'u_test_1',
            instant: false,
            part_size: 8388608,
            total_size: 1024,
            total_parts: 1,
            missing_parts: [1],
          }),
          { status: 200 },
        )
      }
      if (url === '/api/v1/uploads/u_test_1/chunks/1') {
        return new Response(JSON.stringify({ part_number: 1, etag: '"e1"' }), { status: 200 })
      }
      if (url === '/api/v1/uploads/u_test_1/complete') {
        return new Response(
          JSON.stringify({ id: 99, group_id: 200, tasks: { DEMUX: 200 }, video_hash: 'a'.repeat(64) }),
          { status: 201 },
        )
      }
      return new Response(JSON.stringify({ aborted: true }), { status: 200 })
    })

    const init = await api.uploadInit({ creator_id: 3, file_sha256: 'a'.repeat(64), total_size: 1024 })
    expect(init.session_id).toBe('u_test_1')
    await api.uploadChunk('u_test_1', 1, new Blob(['hello']))
    const done = await api.uploadComplete('u_test_1', { creator_id: 3, title: '测试视频' })
    expect(done.id).toBe(99)
    await api.uploadAbort('u_test_1')
    expect(fetchMock).toHaveBeenCalledTimes(4)
  })

  it('preserves existing_video and existing_video_id on 409 ApiError', async () => {
    vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(
      new Response(
        JSON.stringify({
          error: 'duplicate_content',
          existing_video: { id: 18, title: '已有归档', creator_id: 2, creator_name: '测试UP' },
        }),
        { status: 409 },
      ),
    )
    await expect(api.uploadComplete('u_dup', { creator_id: 2, title: '新标题' })).rejects.toMatchObject({
      name: 'ApiError',
      code: 'duplicate_content',
      existingVideo: { id: 18, title: '已有归档', creator_id: 2, creator_name: '测试UP' },
    } satisfies Partial<ApiError>)
  })
})
