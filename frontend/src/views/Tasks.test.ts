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
})
