// @vitest-environment happy-dom
import { flushPromises, mount } from '@vue/test-utils'
import { createMemoryHistory, createRouter } from 'vue-router'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { api } from '../api'
import { archiveDraft, clearArchiveDraft } from '../archiveDraft'
import { routes } from '../routes'
import { resetUploadQueueForTest, uploadQueue } from '../uploadQueue'
import Upload from './Upload.vue'

describe('Upload (/new) 2-step archive flow', () => {
  beforeEach(() => {
    clearArchiveDraft()
    resetUploadQueueForTest()
  })

  afterEach(() => {
    clearArchiveDraft()
    resetUploadQueueForTest()
    vi.restoreAllMocks()
  })

  it('auto-parses pasted share copy, advances to Step 2, and submits batch URLs with continue-archiving toggle', async () => {
    const router = createRouter({ history: createMemoryHistory(), routes })
    await router.push('/new')

    const previewSpy = vi.spyOn(api, 'extractPreview').mockResolvedValue({
      platform: 'bilibili',
      limit: 20,
      creator: {
        id: 12,
        platform: 'bilibili',
        platform_uid: '946974',
        name: '影视飓风',
        space_url: 'https://space.bilibili.com/946974',
      },
      items: [
        {
          source_url: 'https://www.bilibili.com/video/BV1GJ411x7h7?p=1',
          source_key: 'BV1GJ411x7h7:101',
          title: '相机评测合集',
          part_title: '第一期 机身',
          duration_sec: 320,
          cover_url: '',
          owner_name: '影视飓风',
        },
        {
          source_url: 'https://www.bilibili.com/video/BV1GJ411x7h7?p=2',
          source_key: 'BV1GJ411x7h7:102',
          title: '相机评测合集',
          part_title: '第二期 镜头',
          duration_sec: 410,
          cover_url: '',
          owner_name: '影视飓风',
          archived_video_id: 99,
        },
      ],
    })

    const batchSpy = vi.spyOn(api, 'createVideosBatch').mockResolvedValue({
      created: 1,
      existing: 0,
      failed: 0,
      results: [
        {
          index: 0,
          source_url: 'https://www.bilibili.com/video/BV1GJ411x7h7?p=1',
          status: 'created',
          id: 501,
          group_id: 900,
          title: '相机评测合集',
        },
      ],
    })

    const wrapper = mount(Upload, {
      props: { active: true },
      global: { plugins: [router] },
    })
    await flushPromises()

    // Header has unified BackButton + single h1 "新建归档"
    expect(wrapper.find('h1#upload-title').text()).toBe('新建归档')
    expect(wrapper.text()).toContain('返回')

    // Simulate pasting mobile share text
    const input = wrapper.get('input[aria-label="视频或创作者主页链接"]')
    const pasteEvent = new Event('paste', { bubbles: true, cancelable: true }) as ClipboardEvent
    Object.defineProperty(pasteEvent, 'clipboardData', {
      value: {
        getData: () => '【相机评测合集-哔哩哔哩】 https://www.bilibili.com/video/BV1GJ411x7h7，快来看！',
      },
    })
    input.element.dispatchEvent(pasteEvent)
    await flushPromises()

    expect(previewSpy).toHaveBeenCalledWith(
      'https://www.bilibili.com/video/BV1GJ411x7h7',
      20,
      expect.any(AbortSignal),
    )
    expect(archiveDraft.step).toBe(2)
    expect(wrapper.text()).toContain('影视飓风')
    expect(wrapper.text()).toContain('已收录创作者')

    // Select all unarchived (only P1 is unarchived; P2 is archived_video_id=99)
    const selectAllBtn = wrapper.findAll('button').find((b) => b.text().includes('全选未归档'))
    expect(selectAllBtn).toBeDefined()
    await selectAllBtn!.trigger('click')
    expect(archiveDraft.picked).toEqual([0])

    // Enable "继续归档" and submit
    archiveDraft.keepArchiving = true
    await wrapper.get('form').trigger('submit')
    await flushPromises()

    expect(batchSpy).toHaveBeenCalledWith([
      { source_url: 'https://www.bilibili.com/video/BV1GJ411x7h7?p=1' },
    ])
    expect(wrapper.emitted('done')?.[0]?.[0]).toEqual({
      id: 501,
      count: 1,
      stay: true,
    })
    // Stays on Step 1 with keepArchiving preserved
    expect(archiveDraft.step).toBe(1)
    expect(archiveDraft.keepArchiving).toBe(true)
    wrapper.unmount()
  })

  it('pre-fills creatorId from ?creatorId= query and enqueues local file uploads to background queue without blocking', async () => {
    const router = createRouter({ history: createMemoryHistory(), routes })
    await router.push('/new?creatorId=15')

    vi.spyOn(api, 'creators').mockResolvedValue({
      items: [
        {
          id: 15,
          platform: 'other',
          platform_uid: 'custom_15',
          name: '公开课录屏',
          avatar_hash: '',
          space_url: '',
          video_count: 3,
        },
      ],
      total: 1,
      page: 1,
      size: 20,
      video_total: 3,
      platforms: ['other'],
    })

    // Hold uploadInit pending so we prove /new returns immediately without waiting on upload
    vi.spyOn(api, 'uploadInit').mockImplementation(() => new Promise(() => {}))

    const wrapper = mount(Upload, {
      props: { active: true },
      global: { plugins: [router] },
    })
    await flushPromises()
    expect(archiveDraft.creatorId).toBe(15)

    // Pick a local video file
    const fileInput = wrapper.get('input[type="file"]')
    const mockFile = new File([new Uint8Array([0, 1, 2, 3])], '2026-分布式系统导论.mp4', { type: 'video/mp4' })
    Object.defineProperty(fileInput.element, 'files', { value: [mockFile] })
    await fileInput.trigger('change')
    await flushPromises()

    expect(archiveDraft.step).toBe(2)
    expect(archiveDraft.sourceKind).toBe('file')
    expect(archiveDraft.title).toBe('2026-分布式系统导论')

    await wrapper.get('form').trigger('submit')
    await flushPromises()

    // Enqueued in global uploadQueue and emitted done immediately with stay=false, queuedFile=true
    expect(uploadQueue.jobs).toHaveLength(1)
    expect(uploadQueue.jobs[0]).toMatchObject({
      title: '2026-分布式系统导论',
      creatorId: 15,
    })
    expect(wrapper.emitted('done')?.[0]?.[0]).toEqual({
      id: 0,
      count: 1,
      stay: false,
      queuedFile: true,
    })
    wrapper.unmount()
  })
})
