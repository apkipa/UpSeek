// @vitest-environment happy-dom
import { flushPromises, mount } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { api, type Snapshot, type Video } from '../api'
import { clearSpriteManifestCache } from '../spritePreview'
import VideoDetail from './VideoDetail.vue'

class MockEventSource {
  static instances: MockEventSource[] = []
  url: string
  onopen: (() => void) | null = null
  onerror: (() => void) | null = null
  closed = false
  private listeners = new Map<string, ((ev: MessageEvent) => void)[]>()

  constructor(url: string) {
    this.url = url
    MockEventSource.instances.push(this)
  }

  addEventListener(type: string, cb: (ev: MessageEvent) => void) {
    const arr = this.listeners.get(type) ?? []
    arr.push(cb)
    this.listeners.set(type, arr)
  }

  emitSnapshot(snap: Snapshot) {
    for (const cb of this.listeners.get('snapshot') ?? []) {
      cb(new MessageEvent('snapshot', { data: JSON.stringify(snap) }))
    }
  }

  close() {
    this.closed = true
  }
}

beforeEach(() => {
  MockEventSource.instances = []
  vi.stubGlobal('EventSource', MockEventSource)
})

afterEach(() => {
  clearSpriteManifestCache()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
  document.body.innerHTML = ''
})

function makeVideo(overrides: Partial<Video> = {}): Video {
  return {
    id: 42,
    creator_id: 7,
    creator_name: '冷鸢yousa',
    creator_space_url: 'https://space.bilibili.com/282994',
    platform: 'bilibili',
    title: '【冷鸢翻唱】茶汤',
    part_title: '',
    ingest_mode: 'URL_FETCH',
    duration_sec: 315,
    cover_url: '/upseek/videos/42/cover_deadbeef1234.webp?X-Amz-Signature=test',
    has_video: true,
    source_url: 'https://www.bilibili.com/video/BV1xx411c7mD',
    description: '原唱: 郁可唯\n作词: 方文山',
    pub_time: '2023-04-30T12:00:00Z',
    created_at: '2026-11-15T00:00:00Z',
    updated_at: '2026-11-15T00:00:00Z',
    media_status: 'READY',
    cc_status: 'EMPTY',
    asr_status: 'READY',
    visual_status: 'READY',
    summary_status: 'EMPTY',
    norm_version: 1,
    visual_model: 'wemm_2b_2048d',
    visual_state: 'READY',
    task_status: 'RUNNING',
    ...overrides,
  }
}

function makeSnapshot(overrides: Partial<Snapshot> = {}): Snapshot {
  return {
    video_item_id: 42,
    duration_sec: 315,
    cover_url: '/upseek/videos/42/cover_deadbeef1234.webp?X-Amz-Signature=test',
    media_status: 'READY',
    cc_status: 'EMPTY',
    asr_status: 'READY',
    visual_status: 'READY',
    visual_state: 'READY',
    visual_model: 'wemm_2b_2048d',
    summary_status: 'EMPTY',
    norm_version: 1,
    tracks: { subtitle: true, visual: true },
    // Intentionally scrambled DB order matching MySQL GROUP BY output
    tasks: [
      { id: 3, group_id: 10, type: 'ASR', status: 'DONE', retry_count: 0, error_msg: null, progress: 100 },
      { id: 1, group_id: 10, type: 'FETCH', status: 'DONE', retry_count: 0, error_msg: null, progress: 100 },
      {
        id: 5,
        group_id: 12,
        type: 'SUMMARY',
        status: 'RUNNING',
        retry_count: 0,
        error_msg: null,
        progress: 10,
        progress_text: '请求摘要模型生成章节',
      },
      { id: 4, group_id: 10, type: 'VISUAL', status: 'DONE', retry_count: 0, error_msg: null, progress: 100 },
      { id: 6, group_id: 10, type: 'SPRITE', status: 'DONE', retry_count: 0, error_msg: null, progress: 100 },
    ],
    group_id: 12,
    failed_group_id: 0,
    ...overrides,
  }
}

describe('VideoDetail UI & interactions', () => {
  it('orders pipeline badges canonically, hides healthy SSE pill, and renders live AI summary progress instead of empty copy', async () => {
    vi.spyOn(api, 'video').mockResolvedValue(makeVideo())
    vi.spyOn(api, 'snapshot').mockResolvedValue(makeSnapshot())
    vi.spyOn(api, 'summary').mockResolvedValue({ available: false })

    const wrapper = mount(VideoDetail, {
      attachTo: document.body,
      props: { id: 42, role: 'ADMIN' },
    })
    await flushPromises()

    const es = MockEventSource.instances[0]
    expect(es).toBeDefined()
    es.onopen?.()
    await flushPromises()

    // Healthy SSE stays quiet; only degraded SSE shows warning pill
    expect(wrapper.text()).not.toContain('实时连接')

    es.onerror?.()
    await flushPromises()
    expect(wrapper.text()).toContain('连接中断，正在重连')
    expect(wrapper.text()).toContain('立即重连')

    // Canonical stage order: 媒体抓取 -> 语音识别 -> 雪碧图 -> 画面索引 -> AI 导读
    const statusArea = wrapper.find('[aria-label="任务状态"]')
    const statusText = statusArea.text()
    expect(statusText.indexOf('媒体抓取')).toBeLessThan(statusText.indexOf('语音识别'))
    expect(statusText.indexOf('语音识别')).toBeLessThan(statusText.indexOf('雪碧图'))
    expect(statusText.indexOf('雪碧图')).toBeLessThan(statusText.indexOf('画面索引'))
    expect(statusText.indexOf('画面索引')).toBeLessThan(statusText.indexOf('AI 导读'))

    // While SUMMARY is RUNNING without an existing summary, show live progress rather than "尚未生成导读"
    expect(wrapper.text()).toContain('请求摘要模型生成章节')
    expect(wrapper.text()).toContain('10%')
    expect(wrapper.text()).not.toContain('尚未生成导读')

    wrapper.unmount()
  })

  it('unifies single-video search into a mode switch + single submit button and maps Select track filter cleanly', async () => {
    vi.spyOn(api, 'video').mockResolvedValue(makeVideo({ task_status: 'DONE' }))
    vi.spyOn(api, 'snapshot').mockResolvedValue(
      makeSnapshot({
        tasks: [
          { id: 1, group_id: 10, type: 'FETCH', status: 'DONE', retry_count: 0, error_msg: null, progress: 100 },
          { id: 2, group_id: 10, type: 'ASR', status: 'DONE', retry_count: 0, error_msg: null, progress: 100 },
          { id: 3, group_id: 10, type: 'VISUAL', status: 'DONE', retry_count: 0, error_msg: null, progress: 100 },
        ],
      }),
    )
    vi.spyOn(api, 'summary').mockResolvedValue({ available: false })
    const subSpy = vi.spyOn(api, 'searchSubtitle').mockResolvedValue({
      items: [],
      total: 0,
      page: 1,
      size: 20,
    })
    const visSpy = vi.spyOn(api, 'searchVisual').mockResolvedValue({
      items: [],
      total: 0,
      page: 1,
      size: 20,
    })

    const wrapper = mount(VideoDetail, {
      attachTo: document.body,
      props: { id: 42, role: 'ADMIN' },
    })
    await flushPromises()

    const form = wrapper.find('form[role="search"]')
    expect(form.exists()).toBe(true)

    // Only one submit button inside the search form
    const submitButtons = form.findAll('button[type="submit"]')
    expect(submitButtons.length).toBe(1)
    expect(submitButtons[0].text()).toContain('检索')

    // Default subtitle mode: 'all' sentinel maps to track: undefined
    const input = form.find('input[aria-label="单视频检索关键词"]')
    await input.setValue('茶汤')
    await form.trigger('submit')
    await flushPromises()

    expect(subSpy).toHaveBeenCalledWith('茶汤', 1, {
      video_item_id: 42,
      track: undefined,
    })

    // Select 'asr' in custom reka-ui Select
    const trigger = form.find('[aria-label="字幕轨筛选"]')
    expect(trigger.exists()).toBe(true)
    await trigger.trigger('pointerdown', { button: 0, ctrlKey: false })
    await flushPromises()

    const asrOption = Array.from(document.body.querySelectorAll('[role="option"]')).find((el) =>
      el.textContent?.includes('仅 ASR 转写'),
    )
    expect(asrOption).toBeDefined()
    asrOption!.dispatchEvent(new PointerEvent('pointerup', { bubbles: true }))
    await flushPromises()

    await form.trigger('submit')
    await flushPromises()
    expect(subSpy).toHaveBeenLastCalledWith('茶汤', 1, {
      video_item_id: 42,
      track: 'asr',
    })

    // Switch mode to 搜画面: track Select disappears and submit calls searchVisual
    const modeButtons = wrapper.find('[aria-label="检索维度"]').findAll('button')
    const visualTab = modeButtons.find((b) => b.text().includes('搜画面'))
    expect(visualTab).toBeDefined()
    await visualTab!.trigger('click')
    await flushPromises()

    expect(form.find('[aria-label="字幕轨筛选"]').exists()).toBe(false)
    await form.trigger('submit')
    await flushPromises()

    expect(visSpy).toHaveBeenCalledWith({
      text: '茶汤',
      image: undefined,
      filters: { video_item_id: 42 },
      page: 1,
    })

    wrapper.unmount()
  })

  it('supports attaching an image in single-video search (image-only & multimodal) and auto-switches to visual mode', async () => {
    vi.spyOn(api, 'video').mockResolvedValue(makeVideo({ task_status: 'DONE' }))
    vi.spyOn(api, 'snapshot').mockResolvedValue(
      makeSnapshot({
        tasks: [
          { id: 1, group_id: 10, type: 'FETCH', status: 'DONE', retry_count: 0, error_msg: null, progress: 100 },
          { id: 2, group_id: 10, type: 'ASR', status: 'DONE', retry_count: 0, error_msg: null, progress: 100 },
          { id: 3, group_id: 10, type: 'VISUAL', status: 'DONE', retry_count: 0, error_msg: null, progress: 100 },
        ],
      }),
    )
    vi.spyOn(api, 'summary').mockResolvedValue({ available: false })
    const visSpy = vi.spyOn(api, 'searchVisual').mockResolvedValue({
      items: [],
      total: 0,
      page: 1,
      size: 20,
    })

    const wrapper = mount(VideoDetail, {
      attachTo: document.body,
      props: { id: 42, role: 'ADMIN' },
    })
    await flushPromises()

    expect(wrapper.find('button[aria-label="以图搜帧"]').exists()).toBe(true)

    const fileInput = wrapper.find('input[type="file"]')
    const fakeFile = new File([new Uint8Array([137, 80, 78, 71])], 'frame-shot.png', { type: 'image/png' })
    Object.defineProperty(fileInput.element, 'files', {
      value: [fakeFile],
      configurable: true,
    })
    await fileInput.trigger('change')
    // Wait for FileReader onload + async searchVisual
    await new Promise((r) => setTimeout(r, 25))
    await flushPromises()

    expect(wrapper.text()).toContain('frame-shot.png')
    expect(wrapper.text()).toContain('裁剪')
    expect(visSpy).toHaveBeenCalledWith({
      text: undefined,
      image: expect.stringContaining('data:image/png;base64,'),
      filters: { video_item_id: 42 },
      page: 1,
    })

    wrapper.unmount()
  })

  it('mounts timeline hover scrubber when sprite_url is present and fetches USPR header via HTTP Range', async () => {
    const spriteUrl = '/upseek/videos/42/sprite_cd12ef34ab56.pack?X-Amz-Signature=sig'
    const jsonBytes = new TextEncoder().encode(
      JSON.stringify({
        version: 1,
        tile_w: 320,
        tile_h: 180,
        cols: 10,
        rows: 10,
        timestamps: [0, 5, 10, 15, 20],
        pages: [{ offset: 0, size: 16, width: 1600, height: 180, cols: 5, rows: 1, count: 5 }],
      }),
    )
    const pack = new Uint8Array(8 + jsonBytes.byteLength + 16)
    pack.set([0x55, 0x53, 0x50, 0x52], 0)
    new DataView(pack.buffer).setUint32(4, jsonBytes.byteLength, false)
    pack.set(jsonBytes, 8)

    vi.spyOn(api, 'video').mockResolvedValue(
      makeVideo({ sprite_url: spriteUrl, sprite_status: 'READY', task_status: 'DONE' }),
    )
    vi.spyOn(api, 'snapshot').mockResolvedValue(
      makeSnapshot({ sprite_url: spriteUrl, sprite_status: 'READY', tasks: [] }),
    )
    vi.spyOn(api, 'summary').mockResolvedValue({ available: false })
    const fetchSpy = vi.spyOn(globalThis, 'fetch').mockResolvedValue(new Response(pack, { status: 206 }))

    const wrapper = mount(VideoDetail, {
      attachTo: document.body,
      props: { id: 42, role: 'ADMIN' },
    })
    await flushPromises()

    expect(fetchSpy).toHaveBeenCalledWith(
      spriteUrl,
      expect.objectContaining({
        credentials: 'omit',
        headers: { Range: 'bytes=0-65535' },
      }),
    )
    expect(wrapper.find('[data-testid="video-timeline-scrubber"]').exists()).toBe(true)

    wrapper.unmount()
  })
})
