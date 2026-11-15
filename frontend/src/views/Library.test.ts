// @vitest-environment happy-dom
import { flushPromises, mount } from '@vue/test-utils'
import { createMemoryHistory, createRouter } from 'vue-router'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { api } from '../api'
import { routes } from '../routes'
import Library from './Library.vue'

afterEach(() => {
  vi.restoreAllMocks()
})

describe('Library Browse <-> Search workspace & heterogeneous mixed stream', () => {
  it('separates Browse tabs (视频/创作者) from Search tabs (综合/视频/台词/画面帧/创作者) and runs visual embedding strictly on demand', async () => {
    const creatorsSpy = vi.spyOn(api, 'creators').mockImplementation(async (params = {}) => ({
      items: [
        {
          id: 7,
          platform: 'bilibili',
          platform_uid: '946974',
          name: params.q ? '影视飓风' : '测试UP',
          avatar_hash: '',
          space_url: 'https://space.bilibili.com/946974',
          video_count: 12,
        },
      ],
      total: 1,
      page: 1,
      size: params.size ?? 20,
      video_total: 12,
      platforms: ['bilibili', 'youtube'],
    }))
    const videosSpy = vi.spyOn(api, 'videos').mockResolvedValue({
      items: [],
      total: 3,
      page: 1,
      size: 20,
    })
    const allSpy = vi.spyOn(api, 'searchAll').mockResolvedValue({
      items: [
        {
          kind: 'creator',
          score: 1.4,
          creator: {
            id: 7,
            platform: 'bilibili',
            platform_uid: '946974',
            name: '影视飓风',
            avatar_hash: '',
            space_url: 'https://space.bilibili.com/946974',
            video_count: 12,
          },
        },
        {
          kind: 'video',
          score: 1.35,
          video: {
            video_item_id: 11,
            creator_id: 7,
            creator_name: '影视飓风',
            platform: 'bilibili',
            ingest_mode: 'URL_FETCH',
            title: '达芬奇调色报错排查',
            part_title: '',
            cover_hash: '',
            duration_sec: 180,
            source_url: 'https://www.bilibili.com/video/BV1xx411c7mD',
            media_status: 'READY',
            matched_meta: true,
            hit_count: 1,
            hits: [{ track: 'asr', start_sec: 12, end_sec: 16, score: 0.91, snippet: '遇到报错代码', hl_start: 2, hl_end: 4 }],
          },
        },
      ],
      total: 2,
      counts: { videos: 4, subtitles: 2, creators: 1 },
      page: 1,
      size: 20,
    })
    const subtitleSpy = vi.spyOn(api, 'searchSubtitle').mockResolvedValue({
      items: [
        {
          video_item_id: 11,
          creator_id: 7,
          title: '达芬奇调色报错排查',
          creator_name: '影视飓风',
          platform: 'bilibili',
          duration_sec: 180,
          cover_hash: '',
          source_url: 'https://www.bilibili.com/video/BV1xx411c7mD',
          media_status: 'READY',
          score: 0.91,
          hits: [{ track: 'asr', start_sec: 12, end_sec: 16, score: 0.91, snippet: '遇到报错代码', hl_start: 2, hl_end: 4 }],
        },
      ],
      total: 2,
      page: 1,
      size: 20,
    })
    const visualSpy = vi.spyOn(api, 'searchVisual').mockResolvedValue({
      items: [
        {
          video_item_id: 11,
          creator_id: 7,
          title: '达芬奇调色报错排查',
          creator_name: '影视飓风',
          platform: 'bilibili',
          duration_sec: 180,
          cover_hash: '',
          source_url: 'https://www.bilibili.com/video/BV1xx411c7mD',
          media_status: 'READY',
          score: 0.72,
          hits: [
            {
              rep_sec: 30,
              intervals: [{ start_sec: 28, end_sec: 35 }],
              score: 0.72,
              jump_url: 'https://www.bilibili.com/video/BV1xx411c7mD?t=30',
            },
          ],
        },
      ],
      total: 1,
      page: 1,
      size: 20,
    })

    const router = createRouter({ history: createMemoryHistory(), routes })
    await router.push('/library')
    await router.isReady()

    const wrapper = mount(Library, { global: { plugins: [router] } })
    await flushPromises()

    const tabLabels = () => wrapper.findAll('[role="tab"]').map((b) => b.text().trim())
    const findTab = (label: string) => wrapper.findAll('[role="tab"]').find((b) => b.text().includes(label))!

    // 1. Initial Browse mode: ONLY [视频] & [创作者] tabs exist; zero search endpoints run.
    expect(tabLabels()).toEqual(['视频', '创作者'])
    expect(videosSpy).toHaveBeenCalledTimes(1)
    expect(allSpy).not.toHaveBeenCalled()
    expect(subtitleSpy).not.toHaveBeenCalled()
    expect(visualSpy).not.toHaveBeenCalled()

    // 2. Typing without pressing Enter must NOT prematurely switch Browse -> Search.
    const input = wrapper.get('input[aria-label="搜索归档条目、台词或画面"]')
    await input.setValue('影视飓风')
    expect(tabLabels()).toEqual(['视频', '创作者'])

    // 3. Submitting query switches in-place to Search [综合], populates counts, and never fires visual!
    await wrapper.get('form[role="search"]').trigger('submit')
    await flushPromises()

    expect(router.currentRoute.value.query).toEqual({ q: '影视飓风' })
    expect(allSpy).toHaveBeenCalledTimes(1)
    expect(videosSpy).toHaveBeenCalledTimes(1) // no redundant api.videos call on [综合]
    expect(subtitleSpy).not.toHaveBeenCalled()
    expect(visualSpy).not.toHaveBeenCalled()

    // Search tabs now show [综合, 视频 4, 台词 2, 画面帧, 创作者 1]
    expect(findTab('综合').attributes('aria-selected')).toBe('true')
    expect(findTab('视频').text()).toContain('4')
    expect(findTab('台词').text()).toContain('2')
    expect(findTab('创作者').text()).toContain('1')
    expect(wrapper.text()).toContain('达芬奇调色报错排查')
    expect(wrapper.text()).toContain('12 个归档视频')
    expect(wrapper.find('[data-slot="video-cover"]').exists()).toBe(true)
    expect(wrapper.find('[data-slot="video-cover"]').text()).toContain('封面待生成')

    // 4. Switch to [台词]: lazily runs subtitle search ONLY; visual still untouched.
    await findTab('台词').trigger('click')
    await flushPromises()
    expect(router.currentRoute.value.query).toEqual({ mode: 'subtitle', q: '影视飓风' })
    expect(subtitleSpy).toHaveBeenCalledTimes(1)
    expect(visualSpy).not.toHaveBeenCalled()
    expect(wrapper.find('[data-slot="video-cover"]').exists()).toBe(true)
    expect(wrapper.find('[data-slot="video-cover"]').text()).toContain('封面待生成')

    // 5. Switch to [画面帧]: lazily triggers visual embedding search, renders unified cover slot + heatmap.
    await findTab('画面帧').trigger('click')
    await flushPromises()
    expect(visualSpy).toHaveBeenCalledTimes(1)
    expect(wrapper.find('[data-slot="video-cover"]').exists()).toBe(true)
    expect(wrapper.find('[data-slot="video-cover"]').text()).toContain('封面待生成')
    expect(wrapper.find('[aria-label="画面命中时间轴热力条"]').exists()).toBe(true)
    expect(wrapper.text()).toContain('命中明细 (1)')

    // 6. Clicking inline clear [清空检索] returns cleanly to Browse mode without extra api.videos fetch!
    await wrapper.get('button[aria-label="清空检索"]').trigger('click')
    await flushPromises()
    expect(router.currentRoute.value.query).toEqual({})
    expect(tabLabels()).toEqual(['视频', '创作者'])
    expect(videosSpy).toHaveBeenCalledTimes(1)

    // 7. Browse [创作者] tab loads creator list and emits openCreator on click.
    await findTab('创作者').trigger('click')
    await flushPromises()
    expect(router.currentRoute.value.query).toEqual({ view: 'creators' })
    expect(creatorsSpy).toHaveBeenCalledTimes(2) // 1st was loadMeta(size:1), 2nd is creators list(size:20)
    await wrapper.get('li[role="button"]').trigger('click')
    expect(wrapper.emitted('openCreator')).toEqual([[7]])

    // 8. Top-right manual RefreshButton re-fetches metadata and active tab.
    await wrapper.get('button[aria-label="刷新归档库"]').trigger('click')
    await flushPromises()
    expect(creatorsSpy).toHaveBeenCalledTimes(4) // loadMeta + active creators tab
  })

  it('deep-links directly into subtitle mode without firing catalog, all, or visual requests', async () => {
    vi.spyOn(api, 'creators').mockResolvedValue({
      items: [],
      total: 0,
      page: 1,
      size: 1,
      video_total: 0,
      platforms: ['bilibili'],
    })
    const allSpy = vi.spyOn(api, 'searchAll').mockResolvedValue({
      items: [],
      total: 0,
      counts: { videos: 0, subtitles: 0, creators: 0 },
      page: 1,
      size: 20,
    })
    const videosSpy = vi.spyOn(api, 'videos').mockResolvedValue({ items: [], total: 0, page: 1, size: 20 })
    const subtitleSpy = vi.spyOn(api, 'searchSubtitle').mockResolvedValue({ items: [], total: 0, page: 1, size: 20 })
    const visualSpy = vi.spyOn(api, 'searchVisual').mockResolvedValue({ items: [], total: 0, page: 1, size: 20 })

    const router = createRouter({ history: createMemoryHistory(), routes })
    await router.push('/search?q=Never&mode=subtitle')
    await router.isReady()

    mount(Library, { global: { plugins: [router] } })
    await flushPromises()

    expect(router.currentRoute.value.fullPath).toBe('/library?q=Never&mode=subtitle')
    expect(subtitleSpy).toHaveBeenCalledTimes(1)
    expect(allSpy).not.toHaveBeenCalled()
    expect(videosSpy).not.toHaveBeenCalled()
    expect(visualSpy).not.toHaveBeenCalled()
  })

  it('redirects legacy /library?creator=X links into the creator detail workspace', async () => {
    vi.spyOn(api, 'creators').mockResolvedValue({
      items: [],
      total: 0,
      page: 1,
      size: 1,
      video_total: 0,
      platforms: ['bilibili'],
    })
    const videosSpy = vi.spyOn(api, 'videos').mockResolvedValue({ items: [], total: 0, page: 1, size: 20 })

    const router = createRouter({ history: createMemoryHistory(), routes })
    await router.push('/library?creator=5&q=报错')
    await router.isReady()

    mount(Library, { global: { plugins: [router] } })
    await flushPromises()

    expect(router.currentRoute.value.fullPath).toBe('/library/creator/5?q=%E6%8A%A5%E9%94%99')
    expect(videosSpy).not.toHaveBeenCalled()
  })

  it('defaults video tab sort to relevance when searching and newest when browsing, while respecting explicit sort overrides', async () => {
    vi.spyOn(api, 'creators').mockResolvedValue({
      items: [],
      total: 0,
      page: 1,
      size: 1,
      video_total: 0,
      platforms: ['bilibili'],
    })
    const videosSpy = vi.spyOn(api, 'videos').mockResolvedValue({ items: [], total: 0, page: 1, size: 20 })

    const router = createRouter({ history: createMemoryHistory(), routes })
    await router.push('/library')
    await router.isReady()

    mount(Library, { global: { plugins: [router] } })
    await flushPromises()
    expect(videosSpy).toHaveBeenLastCalledWith(expect.objectContaining({ sort: 'newest' }))

    await router.push({ path: '/library', query: { q: '显卡', mode: 'videos' } })
    await flushPromises()
    expect(videosSpy).toHaveBeenLastCalledWith(expect.objectContaining({ q: '显卡', sort: 'relevance' }))
    expect(router.currentRoute.value.query.sort).toBeUndefined()

    await router.push({ path: '/library', query: { q: '显卡', mode: 'videos', sort: 'newest' } })
    await flushPromises()
    expect(videosSpy).toHaveBeenLastCalledWith(expect.objectContaining({ q: '显卡', sort: 'newest' }))
  })
})
