// @vitest-environment happy-dom
import { flushPromises } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError, S3PartUploadError, api } from './api'
import * as dialog from './dialog'
import {
  cancelUploadJob,
  enqueueFileUpload,
  onUploadCompleted,
  resetUploadQueueForTest,
  retryUploadJob,
  uploadQueue,
} from './uploadQueue'

describe('uploadQueue', () => {
  beforeEach(() => {
    localStorage.clear()
    resetUploadQueueForTest()
  })

  afterEach(() => {
    resetUploadQueueForTest()
    vi.restoreAllMocks()
  })

  it('reuses precomputed SHA-256, PUTs missing parts via presigned URLs, refreshes expired 403 URLs, and notifies listeners', async () => {
    const initSpy = vi.spyOn(api, 'uploadInit').mockResolvedValue({
      session_id: 'u_test_session_1',
      part_size: 4,
      total_size: 8,
      total_parts: 2,
      missing_parts: [1, 2],
      part_urls: {
        '1': '/upseek/uploads/1.mp4?partNumber=1&sig=old1',
        '2': '/upseek/uploads/1.mp4?partNumber=2&sig=ok2',
      },
    })
    let part1Tries = 0
    const partSpy = vi.spyOn(api, 'uploadPartToUrl').mockImplementation(async (url) => {
      if (url.includes('sig=old1')) {
        part1Tries++
        throw new S3PartUploadError(403)
      }
      return { etag: '"e"' }
    })
    const signSpy = vi.spyOn(api, 'uploadSignParts').mockResolvedValue({
      part_urls: { '1': '/upseek/uploads/1.mp4?partNumber=1&sig=fresh1' },
    })
    const completeSpy = vi.spyOn(api, 'uploadComplete').mockResolvedValue({
      id: 77,
      group_id: 501,
      tasks: { DEMUX: 1 },
      video_hash: 'deadbeef',
    })

    const completedEvents: { id: number; title: string; existing?: boolean }[] = []
    const off = onUploadCompleted((ev) =>
      completedEvents.push({ id: ev.id, title: ev.title, existing: ev.existing }),
    )

    const file = new File([new Uint8Array([1, 2, 3, 4, 5, 6, 7, 8])], 'demo.mp4', { type: 'video/mp4' })
    const job = enqueueFileUpload({
      file,
      title: '测试本地视频',
      creatorId: 5,
      prehashPromise: Promise.resolve('a'.repeat(64)),
    })

    await flushPromises()
    await new Promise((r) => setTimeout(r, 20))
    await flushPromises()

    expect(initSpy).toHaveBeenCalledWith(
      expect.objectContaining({
        creator_id: 5,
        filename: 'demo.mp4',
        file_sha256: 'a'.repeat(64),
        total_size: 8,
      }),
      expect.any(AbortSignal),
    )
    expect(part1Tries).toBe(1)
    expect(signSpy).toHaveBeenCalledWith('u_test_session_1', [1, 2], expect.any(AbortSignal))
    expect(partSpy).toHaveBeenCalledTimes(3)
    expect(completeSpy).toHaveBeenCalledWith(
      'u_test_session_1',
      expect.objectContaining({ creator_id: 5, title: '测试本地视频' }),
      expect.any(AbortSignal),
    )
    expect(job.status).toBe('done')
    expect(completedEvents).toEqual([{ id: 77, title: '测试本地视频', existing: false }])
    off()
  })

  it('intercepts 0-byte 409 already_exists on uploadInit and opens the existing video on confirmation', async () => {
    vi.spyOn(api, 'uploadInit').mockRejectedValue(
      new ApiError('already_exists', 'already_exists', [], 42, {
        id: 42,
        title: '已归档原片',
        creator_id: 5,
        creator_name: '测试UP',
      }),
    )
    const partSpy = vi.spyOn(api, 'uploadPartToUrl')
    vi.spyOn(dialog, 'confirmDialog').mockResolvedValue(true)

    const completedEvents: { id: number; existing?: boolean }[] = []
    const off = onUploadCompleted((ev) => completedEvents.push({ id: ev.id, existing: ev.existing }))

    const file = new File([new Uint8Array([1, 2, 3, 4])], 'dup.mp4', { type: 'video/mp4' })
    enqueueFileUpload({
      file,
      title: '重复视频',
      creatorId: 5,
      prehashPromise: Promise.resolve('d'.repeat(64)),
    })

    await flushPromises()
    await new Promise((r) => setTimeout(r, 20))
    await flushPromises()

    expect(partSpy).not.toHaveBeenCalled()
    expect(uploadQueue.jobs).toHaveLength(0)
    expect(completedEvents).toEqual([{ id: 42, existing: true }])
    off()
  })

  it('keeps failed jobs in error state and retries cleanly', async () => {
    let attempts = 0
    vi.spyOn(api, 'uploadInit').mockImplementation(async () => {
      attempts++
      if (attempts === 1) throw new Error('storage_error')
      return {
        session_id: 'u_test_session_2',
        part_size: 8 * 1024 * 1024,
        total_size: 4,
        total_parts: 1,
        missing_parts: [],
        part_urls: {},
      }
    })
    vi.spyOn(api, 'uploadComplete').mockResolvedValue({
      id: 88,
      group_id: 502,
      tasks: { DEMUX: 2 },
      video_hash: 'beef',
    })

    const file = new File([new Uint8Array([1, 2, 3, 4])], 'retry.mp4', { type: 'video/mp4' })
    const job = enqueueFileUpload({
      file,
      title: '重试测试',
      creatorId: 3,
      prehashPromise: Promise.resolve('b'.repeat(64)),
    })

    await flushPromises()
    await new Promise((r) => setTimeout(r, 20))
    expect(job.status).toBe('error')
    expect(uploadQueue.jobs).toHaveLength(1)

    retryUploadJob(job.id)
    await flushPromises()
    await new Promise((r) => setTimeout(r, 30))
    expect(job.status).toBe('done')
    expect(job.videoId).toBe(88)
  })

  it('cancels an in-flight upload and aborts its server session', async () => {
    let rejectChunk: ((err: unknown) => void) | null = null
    vi.spyOn(api, 'uploadInit').mockResolvedValue({
      session_id: 'u_cancel_session',
      part_size: 4,
      total_size: 4,
      total_parts: 1,
      missing_parts: [1],
      part_urls: { '1': '/upseek/uploads/cancel.mp4?partNumber=1' },
    })
    vi.spyOn(api, 'uploadPartToUrl').mockImplementation(
      (_url, _body, signal) =>
        new Promise((_resolve, reject) => {
          rejectChunk = reject
          signal?.addEventListener('abort', () => reject(new DOMException('aborted', 'AbortError')))
        }),
    )
    const abortSpy = vi.spyOn(api, 'uploadAbort').mockResolvedValue({ aborted: true })

    const file = new File([new Uint8Array([1, 2, 3, 4])], 'cancel.mp4', { type: 'video/mp4' })
    const job = enqueueFileUpload({
      file,
      title: '取消测试',
      creatorId: 2,
      prehashPromise: Promise.resolve('c'.repeat(64)),
    })

    await flushPromises()
    await new Promise((r) => setTimeout(r, 20))
    expect(job.status).toBe('uploading')
    expect(rejectChunk).not.toBeNull()

    await cancelUploadJob(job.id)
    await flushPromises()
    expect(abortSpy).toHaveBeenCalledWith('u_cancel_session')
    expect(uploadQueue.jobs).toHaveLength(0)
  })

  it('marks part-upload errors as error (retryable) rather than cancelled', async () => {
    vi.spyOn(api, 'uploadInit').mockResolvedValue({
      session_id: 'u_part_fail',
      part_size: 4,
      total_size: 8,
      total_parts: 2,
      missing_parts: [1, 2],
      part_urls: {
        '1': '/upseek/uploads/fail.mp4?partNumber=1',
        '2': '/upseek/uploads/fail.mp4?partNumber=2',
      },
    })
    vi.spyOn(api, 'uploadPartToUrl').mockImplementation(async (url, _body, signal) => {
      if (url.includes('partNumber=1')) {
        throw new S3PartUploadError(500)
      }
      return await new Promise((_resolve, reject) => {
        signal?.addEventListener('abort', () => reject(new DOMException('aborted', 'AbortError')))
      })
    })

    const file = new File([new Uint8Array([1, 2, 3, 4, 5, 6, 7, 8])], 'fail.mp4', { type: 'video/mp4' })
    const job = enqueueFileUpload({
      file,
      title: '分片报错测试',
      creatorId: 5,
      prehashPromise: Promise.resolve('e'.repeat(64)),
    })

    await flushPromises()
    await new Promise((r) => setTimeout(r, 25))
    await flushPromises()

    expect(job.status).toBe('error')
    expect(job.phase).toBe('上传失败')
    expect(job.error).toContain('对象存储暂时不可用')
    expect(uploadQueue.jobs).toHaveLength(1)
  })
})
