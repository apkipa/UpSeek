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

describe('Library unified workspace & lazy per-tab execution', () => {
  it('runs only the active tab on search and reuses cached results on tab switch without firing visual embedding early', async () => {
    vi.spyOn(api, 'creators').mockResolvedValue({
      items: [],
      total: 0,
      page: 1,
      size: 1,
      video_total: 0,
      platforms: ['bilibili', 'youtube'],
    })
    const videosSpy = vi.spyOn(api, 'videos').mockResolvedValue({
      items: [],
      total: 0,
      page: 1,
      size: 20,
    })
    const subtitleSpy = vi.spyOn(api, 'searchSubtitle').mockResolvedValue({
      items: [
        {
          video_item_id: 11,
          title: '测试视频',
          creator_name: '测试UP',
          platform: 'bilibili',
          duration_sec: 180,
          cover_hash: '',
          source_url: 'https://www.bilibili.com/video/BV1xx411c7mD',
          media_status: 'READY',
          score: 0.91,
          hits: [{ track: 'asr', start_sec: 12, end_sec: 16, score: 0.91, snippet: '遇到报错代码', hl_start: 2, hl_end: 4 }],
        },
      ],
      total: 1,
      page: 1,
      size: 20,
    })
    const visualSpy = vi.spyOn(api, 'searchVisual').mockResolvedValue({
      items: [
        {
          video_item_id: 11,
          title: '测试视频',
          creator_name: '测试UP',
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

    // Initial catalog browse: only api.videos runs.
    expect(videosSpy).toHaveBeenCalledTimes(1)
    expect(subtitleSpy).not.toHaveBeenCalled()
    expect(visualSpy).not.toHaveBeenCalled()

    // Submit a keyword on [视频条目]: only api.videos runs; visual & subtitle stay untouched.
    const input = wrapper.get('input[aria-label="搜索归档条目、台词或画面"]')
    await input.setValue('报错')
    await wrapper.get('form[role="search"]').trigger('submit')
    await flushPromises()

    expect(router.currentRoute.value.query).toEqual({ q: '报错' })
    expect(videosSpy).toHaveBeenCalledTimes(2)
    expect(subtitleSpy).not.toHaveBeenCalled()
    expect(visualSpy).not.toHaveBeenCalled()

    // Switch to [台词片段]: lazily runs subtitle search ONLY; visual still untouched.
    const tabButtons = () => wrapper.findAll('form[role="search"] button[type="button"]')
    const findTab = (label: string) => tabButtons().find((b) => b.text().includes(label))!
    await findTab('台词片段').trigger('click')
    await flushPromises()

    expect(router.currentRoute.value.query).toEqual({ mode: 'subtitle', q: '报错' })
    expect(subtitleSpy).toHaveBeenCalledTimes(1)
    expect(visualSpy).not.toHaveBeenCalled()

    // Switch back to [视频条目]: cached results reused, 0 extra api.videos calls!
    await findTab('视频条目').trigger('click')
    await flushPromises()
    expect(videosSpy).toHaveBeenCalledTimes(2)

    // Switch to [画面帧]: now lazily runs visual search and renders timeline heatmap.
    await findTab('画面帧').trigger('click')
    await flushPromises()
    expect(visualSpy).toHaveBeenCalledTimes(1)
    expect(wrapper.find('[aria-label="画面命中时间轴热力条"]').exists()).toBe(true)
    expect(wrapper.text()).toContain('命中明细 (1)')
  })

  it('deep-links directly into subtitle mode without firing catalog or visual requests', async () => {
    vi.spyOn(api, 'creators').mockResolvedValue({
      items: [],
      total: 0,
      page: 1,
      size: 1,
      video_total: 0,
      platforms: ['bilibili'],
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
    expect(videosSpy).not.toHaveBeenCalled()
    expect(visualSpy).not.toHaveBeenCalled()
  })
})
