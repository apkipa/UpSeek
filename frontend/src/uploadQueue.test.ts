// @vitest-environment happy-dom
import { flushPromises } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { api } from './api'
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

  it('reuses precomputed SHA-256, uploads missing parts, and notifies completion listeners', async () => {
    const initSpy = vi.spyOn(api, 'uploadInit').mockResolvedValue({
      session_id: 'u_test_session_1',
      instant: false,
      part_size: 4,
      total_size: 8,
      total_parts: 2,
      missing_parts: [1, 2],
    })
    const chunkSpy = vi.spyOn(api, 'uploadChunk').mockResolvedValue({ part_number: 1, etag: 'e' })
    const completeSpy = vi.spyOn(api, 'uploadComplete').mockResolvedValue({
      id: 77,
      group_id: 501,
      tasks: { DEMUX: 1 },
      video_hash: 'deadbeef',
    })

    const completedEvents: { id: number; title: string }[] = []
    const off = onUploadCompleted((ev) => completedEvents.push({ id: ev.id, title: ev.title }))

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
        file_sha256: 'a'.repeat(64),
        total_size: 8,
      }),
      expect.any(AbortSignal),
    )
    expect(chunkSpy).toHaveBeenCalledTimes(2)
    expect(completeSpy).toHaveBeenCalledWith(
      'u_test_session_1',
      expect.objectContaining({ creator_id: 5, title: '测试本地视频' }),
      expect.any(AbortSignal),
    )
    expect(job.status).toBe('done')
    expect(completedEvents).toEqual([{ id: 77, title: '测试本地视频' }])
    off()
  })

  it('keeps failed jobs in error state and retries cleanly', async () => {
    let attempts = 0
    vi.spyOn(api, 'uploadInit').mockImplementation(async () => {
      attempts++
      if (attempts === 1) throw new Error('storage_error')
      return {
        session_id: 'u_test_session_2',
        instant: true,
        part_size: 8 * 1024 * 1024,
        total_size: 4,
        total_parts: 1,
        missing_parts: [],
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
      instant: false,
      part_size: 4,
      total_size: 4,
      total_parts: 1,
      missing_parts: [1],
    })
    vi.spyOn(api, 'uploadChunk').mockImplementation(
      (_sid, _part, _body, signal) =>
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
})
