import { afterEach, describe, expect, it, vi } from 'vitest'
import { ApiError, S3PartUploadError, api, fmtSeconds } from './api'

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

describe('presigned upload & session endpoints', () => {
  it('routes upload session calls to /api/v1/uploads/* and PUTs parts directly with credentials omitted', async () => {
    const seenCalls: { url: string; init?: RequestInit }[] = []
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
      const url = String(input)
      seenCalls.push({ url, init })
      if (url === '/api/v1/uploads/init') {
        return new Response(
          JSON.stringify({
            session_id: 'u_test_1',
            part_size: 8388608,
            total_size: 1024,
            total_parts: 1,
            missing_parts: [1],
            part_urls: { '1': '/upseek/uploads/abc.mp4?partNumber=1&X-Amz-Signature=sig1' },
          }),
          { status: 200 },
        )
      }
      if (url.startsWith('/upseek/uploads/abc.mp4')) {
        return new Response(null, { status: 200, headers: { ETag: '"e1"' } })
      }
      if (url === '/api/v1/uploads/u_test_1/parts') {
        return new Response(
          JSON.stringify({ part_urls: { '1': '/upseek/uploads/abc.mp4?partNumber=1&X-Amz-Signature=sig2' } }),
          { status: 200 },
        )
      }
      if (url === '/api/v1/uploads/u_test_1/complete') {
        return new Response(
          JSON.stringify({ id: 99, group_id: 200, tasks: { DEMUX: 200 }, video_hash: 'a'.repeat(64) }),
          { status: 201 },
        )
      }
      return new Response(JSON.stringify({ aborted: true }), { status: 200 })
    })

    const init = await api.uploadInit({
      creator_id: 3,
      filename: 'demo.mp4',
      file_sha256: 'a'.repeat(64),
      total_size: 1024,
    })
    expect(init.session_id).toBe('u_test_1')
    expect(init.part_urls['1']).toContain('/upseek/uploads/abc.mp4')

    const putRes = await api.uploadPartToUrl(init.part_urls['1'], new Blob(['hello']))
    expect(putRes.etag).toBe('"e1"')
    expect(seenCalls[1].init?.method).toBe('PUT')
    expect(seenCalls[1].init?.credentials).toBe('omit')

    const refreshed = await api.uploadSignParts('u_test_1', [1])
    expect(refreshed.part_urls['1']).toContain('sig2')

    const done = await api.uploadComplete('u_test_1', { creator_id: 3, title: '测试视频' })
    expect(done.id).toBe(99)
    await api.uploadAbort('u_test_1')
    expect(seenCalls).toHaveLength(5)
  })

  it('throws S3PartUploadError with HTTP status when presigned PUT fails', async () => {
    vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(new Response('ExpiredRequest', { status: 403 }))
    await expect(api.uploadPartToUrl('/upseek/uploads/abc.mp4?partNumber=1', new Blob(['x']))).rejects.toMatchObject({
      name: 'S3PartUploadError',
      status: 403,
    } satisfies Partial<S3PartUploadError>)
  })

  it('preserves existing_video and existing_video_id on 409 already_exists ApiError', async () => {
    vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(
      new Response(
        JSON.stringify({
          error: 'already_exists',
          existing_video_id: 18,
          existing_video: { id: 18, title: '已有归档', creator_id: 2, creator_name: '测试UP' },
        }),
        { status: 409 },
      ),
    )
    await expect(
      api.uploadInit({ creator_id: 2, file_sha256: 'b'.repeat(64), total_size: 1024 }),
    ).rejects.toMatchObject({
      name: 'ApiError',
      code: 'already_exists',
      existingVideoId: 18,
      existingVideo: { id: 18, title: '已有归档', creator_id: 2, creator_name: '测试UP' },
    } satisfies Partial<ApiError>)
  })
})
