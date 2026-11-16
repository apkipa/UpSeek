// @vitest-environment happy-dom
import { flushPromises, mount } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { api, type TaskPage } from '../api'
import * as dialogMod from '../dialog'
import Tasks from './Tasks.vue'

class FakeEventSource {
  static instances: FakeEventSource[] = []
  url: string
  onopen: (() => void) | null = null
  onerror: (() => void) | null = null
  closed = false
  private listeners = new Map<string, Array<(ev: Event) => void>>()

  constructor(url: string) {
    this.url = url
    FakeEventSource.instances.push(this)
  }

  addEventListener(type: string, cb: (ev: Event) => void) {
    const list = this.listeners.get(type) ?? []
    list.push(cb)
    this.listeners.set(type, list)
  }

  emit(type: string, data = '{}') {
    for (const cb of this.listeners.get(type) ?? []) {
      cb(new MessageEvent(type, { data }))
    }
  }

  close() {
    this.closed = true
  }
}

beforeEach(() => {
  FakeEventSource.instances = []
  vi.stubGlobal('EventSource', FakeEventSource)
})

afterEach(() => {
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
  document.body.innerHTML = ''
})

function samplePage(): TaskPage {
  return {
    total: 3,
    page: 1,
    size: 20,
    summary: {
      processing: 1,
      retryable: 1,
      done: 1,
      terminal: 2,
    },
    items: [
      {
        group_id: 30,
        video_item_id: 3,
        entry_type: 'FETCH',
        status: 'processing',
        title: '运行中视频',
        creator_name: 'UP-A',
        updated_at: '2026-11-16T08:00:00Z',
        members: [{ id: 31, group_id: 30, type: 'VISUAL', status: 'RUNNING', retry_count: 0, error_msg: null, progress: 45 }],
      },
      {
        group_id: 20,
        video_item_id: 2,
        entry_type: 'FETCH',
        status: 'failed_retryable',
        title: '失败待重试视频',
        creator_name: 'UP-B',
        updated_at: '2026-11-16T07:50:00Z',
        members: [{ id: 21, group_id: 20, type: 'ASR', status: 'FAILED', retry_count: 1, error_msg: 'timeout', progress: 0 }],
      },
      {
        group_id: 10,
        video_item_id: 1,
        entry_type: 'DEMUX',
        status: 'done',
        title: '已完成视频',
        creator_name: 'UP-C',
        updated_at: '2026-11-16T07:30:00Z',
        members: [{ id: 11, group_id: 10, type: 'DEMUX', status: 'DONE', retry_count: 0, error_msg: null, progress: 100 }],
      },
    ],
  }
}

describe('Tasks bulk actions and SSE live refresh', () => {
  it('renders counts and executes retry-failed, cleanup(done), and cleanup(all) on confirmation', async () => {
    vi.spyOn(api, 'tasks').mockResolvedValue(samplePage())
    vi.spyOn(dialogMod, 'confirmDialog').mockResolvedValue(true)
    const retrySpy = vi.spyOn(api, 'retryFailedTasks').mockResolvedValue({ retried_groups: 1, reset_tasks: 1 })
    const cleanSpy = vi.spyOn(api, 'cleanupTasks').mockResolvedValue({ deleted_groups: 2, deleted_tasks: 4 })

    const wrapper = mount(Tasks, { attachTo: document.body })
    await flushPromises()

    const buttons = wrapper.findAll('button')
    const retryBtn = buttons.find((b) => b.text().includes('重试失败项'))
    const cleanDoneBtn = buttons.find((b) => b.text().includes('清理成功项'))
    const cleanAllBtn = buttons.find((b) => b.text().includes('全部清理'))

    expect(retryBtn?.text()).toContain('(1)')
    expect(cleanDoneBtn?.text()).toContain('(1)')
    expect(cleanAllBtn?.text()).toContain('(2)')

    await retryBtn!.trigger('click')
    await flushPromises()
    expect(retrySpy).toHaveBeenCalledWith(undefined)

    await cleanDoneBtn!.trigger('click')
    await flushPromises()
    expect(cleanSpy).toHaveBeenCalledWith('done', undefined)

    await cleanAllBtn!.trigger('click')
    await flushPromises()
    expect(cleanSpy).toHaveBeenCalledWith('all', undefined)

    wrapper.unmount()
  })

  it('disables bulk buttons when corresponding summary counts are zero', async () => {
    vi.spyOn(api, 'tasks').mockResolvedValue({
      total: 1,
      page: 1,
      size: 20,
      summary: { processing: 1, retryable: 0, done: 0, terminal: 0 },
      items: [samplePage().items[0]],
    })

    const wrapper = mount(Tasks, { attachTo: document.body })
    await flushPromises()

    const buttons = wrapper.findAll('button')
    expect((buttons.find((b) => b.text().includes('重试失败项'))?.element as HTMLButtonElement).disabled).toBe(true)
    expect((buttons.find((b) => b.text().includes('清理成功项'))?.element as HTMLButtonElement).disabled).toBe(true)
    expect((buttons.find((b) => b.text().includes('全部清理'))?.element as HTMLButtonElement).disabled).toBe(true)

    wrapper.unmount()
  })

  it('subscribes to /api/v1/tasks/events and refreshes list + open logs on SSE change signal', async () => {
    const tasksSpy = vi.spyOn(api, 'tasks').mockResolvedValue(samplePage())
    const logsSpy = vi.spyOn(api, 'taskLogs').mockResolvedValue({ group_id: 30, items: [] })

    const wrapper = mount(Tasks, { attachTo: document.body })
    await flushPromises()

    expect(FakeEventSource.instances).toHaveLength(1)
    const es = FakeEventSource.instances[0]
    expect(es.url).toBe('/api/v1/tasks/events')
    expect(tasksSpy).toHaveBeenCalledTimes(1)

    // Open logs panel for group 30
    const logBtn = wrapper.findAll('button').find((b) => b.text().includes('日志'))
    await logBtn!.trigger('click')
    await flushPromises()
    expect(logsSpy).toHaveBeenCalledTimes(1)

    // Emit SSE ready + change signal -> refreshes both tasks and open logs!
    es.emit('ready')
    es.emit('change')
    await flushPromises()

    expect(tasksSpy).toHaveBeenCalledTimes(2)
    expect(logsSpy).toHaveBeenCalledTimes(2)

    wrapper.unmount()
    expect(es.closed).toBe(true)
  })

  it('locks task logs to bottom by default, pauses on upward scroll, marks unread logs, and re-locks on scroll/click', async () => {
    let mockScrollHeight = 600
    const origScrollHeight = Object.getOwnPropertyDescriptor(HTMLUListElement.prototype, 'scrollHeight')
    const origClientHeight = Object.getOwnPropertyDescriptor(HTMLUListElement.prototype, 'clientHeight')
    Object.defineProperty(HTMLUListElement.prototype, 'scrollHeight', {
      configurable: true,
      get(this: HTMLUListElement) {
        return this.className.includes('max-h-[260px]') ? mockScrollHeight : 0
      },
    })
    Object.defineProperty(HTMLUListElement.prototype, 'clientHeight', {
      configurable: true,
      get(this: HTMLUListElement) {
        return this.className.includes('max-h-[260px]') ? 200 : 0
      },
    })

    try {
      vi.spyOn(api, 'tasks').mockResolvedValue(samplePage())
      const logsSpy = vi.spyOn(api, 'taskLogs').mockResolvedValueOnce({
        group_id: 30,
        items: [
          { id: 1, task_id: 31, type: 'VISUAL', level: 'info', message: '开始抽帧', created_at: '2026-11-16T08:00:00Z' },
          { id: 2, task_id: 31, type: 'VISUAL', level: 'info', message: '完成聚簇', created_at: '2026-11-16T08:01:00Z' },
        ],
      })

      const wrapper = mount(Tasks, { attachTo: document.body })
      await flushPromises()

      const es = FakeEventSource.instances[0]
      const logBtn = wrapper.findAll('button').find((b) => b.text().includes('运行日志'))
      await logBtn!.trigger('click')
      await flushPromises()

      const ul = wrapper.find('ul[class*="max-h-[260px]"]').element as HTMLUListElement
      const pinBtn = () => wrapper.findAll('button').find((b) => b.attributes('aria-pressed') !== undefined)!
      const jumpBtn = () => wrapper.find('button[aria-label="回到底部并锁定跟随"]')

      // Default pinned to bottom on open
      expect(ul.scrollTop).toBe(600)
      expect(pinBtn().attributes('aria-pressed')).toBe('true')
      expect(pinBtn().text()).toContain('跟随底部')
      expect(jumpBtn().exists()).toBe(false)

      // Scroll up -> unlock without waiting for a click
      ul.scrollTop = 100
      ul.dispatchEvent(new Event('scroll'))
      await flushPromises()

      expect(pinBtn().attributes('aria-pressed')).toBe('false')
      expect(pinBtn().text()).toContain('已暂停跟随')
      expect(jumpBtn().exists()).toBe(true)
      expect(jumpBtn().text()).toContain('回到底部')
      expect(jumpBtn().text()).not.toContain('有新日志')

      // Incoming SSE update while unlocked preserves reading scrollTop and flags unread
      mockScrollHeight = 760
      logsSpy.mockResolvedValueOnce({
        group_id: 30,
        items: [
          { id: 1, task_id: 31, type: 'VISUAL', level: 'info', message: '开始抽帧', created_at: '2026-11-16T08:00:00Z' },
          { id: 2, task_id: 31, type: 'VISUAL', level: 'info', message: '完成聚簇', created_at: '2026-11-16T08:01:00Z' },
          { id: 3, task_id: 31, type: 'VISUAL', level: 'info', message: '写入向量索引', created_at: '2026-11-16T08:02:00Z' },
        ],
      })
      es.emit('change')
      await flushPromises()

      expect(ul.scrollTop).toBe(100)
      expect(pinBtn().attributes('aria-pressed')).toBe('false')
      expect(jumpBtn().text()).toContain('有新日志 · 回到底部')

      // Click floating jump button -> snaps to bottom and re-locks
      await jumpBtn().trigger('click')
      await flushPromises()

      expect(ul.scrollTop).toBe(760)
      expect(pinBtn().attributes('aria-pressed')).toBe('true')
      expect(jumpBtn().exists()).toBe(false)

      // Scroll up again, then manually scroll back near bottom (within 24px threshold) -> auto re-locks
      ul.scrollTop = 200
      ul.dispatchEvent(new Event('scroll'))
      await flushPromises()
      expect(pinBtn().attributes('aria-pressed')).toBe('false')

      ul.scrollTop = 550 // 760 - 550 - 200 = 10 <= 24
      ul.dispatchEvent(new Event('scroll'))
      await flushPromises()
      expect(pinBtn().attributes('aria-pressed')).toBe('true')
      expect(jumpBtn().exists()).toBe(false)

      wrapper.unmount()
    } finally {
      if (origScrollHeight) Object.defineProperty(HTMLUListElement.prototype, 'scrollHeight', origScrollHeight)
      else delete (HTMLUListElement.prototype as unknown as Record<string, unknown>).scrollHeight
      if (origClientHeight) Object.defineProperty(HTMLUListElement.prototype, 'clientHeight', origClientHeight)
      else delete (HTMLUListElement.prototype as unknown as Record<string, unknown>).clientHeight
    }
  })
})
