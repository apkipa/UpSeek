import { beforeEach, describe, expect, it } from 'vitest'
import { beginUpload, endUpload, updateUpload, uploadState } from './uploadState'

describe('upload state', () => {
  beforeEach(() => endUpload())

  it('keeps the banner describing the transfer that started it', () => {
    const cancel = () => {}
    beginUpload('clip.mp4', cancel)
    expect(uploadState).toMatchObject({ busy: true, title: 'clip.mp4', phase: '准备中', progress: 0 })
    expect(uploadState.cancel).toBe(cancel)
  })

  it('clamps progress to a percentage and rounds it', () => {
    updateUpload('上传中', 42.6)
    expect(uploadState.progress).toBe(43)
    updateUpload('上传中', -5)
    expect(uploadState.progress).toBe(0)
    updateUpload('上传中', 140)
    expect(uploadState.progress).toBe(100)
  })

  it('clears everything so a cancelled transfer cannot resurface', () => {
    beginUpload('clip.mp4', () => {})
    endUpload()
    expect(uploadState.busy).toBe(false)
    expect(uploadState.title).toBe('')
    expect(uploadState.cancel).toBe(null)
  })
})
