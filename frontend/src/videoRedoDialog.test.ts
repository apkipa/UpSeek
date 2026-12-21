// @vitest-environment happy-dom
import { flushPromises, mount } from '@vue/test-utils'
import { afterEach, describe, expect, it } from 'vitest'
import type { Snapshot, Video } from './api'
import VideoRedoDialog from './components/VideoRedoDialog.vue'

afterEach(() => {
  document.body.innerHTML = ''
})

function makeVideo(overrides: Partial<Video> = {}): Video {
  return {
    id: 42,
    creator_id: 1,
    creator_name: '测试UP',
    creator_space_url: '',
    platform: 'bilibili',
    title: '测试视频',
    part_title: '',
    ingest_mode: 'URL_FETCH',
    duration_sec: 120,
    cover_url: '',
    has_video: true,
    source_url: 'https://www.bilibili.com/video/BV1xx411c7mD',
    description: null,
    pub_time: null,
    created_at: '2026-11-15T00:00:00Z',
    updated_at: '2026-11-15T00:00:00Z',
    media_status: 'READY',
    cc_status: 'EMPTY',
    asr_status: 'READY',
    visual_status: 'READY',
    summary_status: 'EMPTY',
    norm_version: 1,
    visual_model: 'wemm_2b_2048d',
    visual_state: 'OUTDATED',
    task_status: 'DONE',
    ...overrides,
  }
}

function makeSnapshot(overrides: Partial<Snapshot> = {}): Snapshot {
  return {
    video_item_id: 42,
    duration_sec: 120,
    cover_url: '',
    media_status: 'READY',
    cc_status: 'EMPTY',
    asr_status: 'READY',
    visual_status: 'READY',
    visual_state: 'OUTDATED',
    visual_model: 'wemm_2b_2048d',
    summary_status: 'EMPTY',
    norm_version: 1,
    tracks: { subtitle: true, visual: false },
    tasks: [],
    group_id: 10,
    failed_group_id: 0,
    ...overrides,
  }
}

describe('VideoRedoDialog', () => {
  it('preselects visual when OUTDATED, disables unavailable scopes, and emits selected target', async () => {
    const video = makeVideo({ cc_status: 'EMPTY', asr_status: 'EMPTY' })
    const snapshot = makeSnapshot({ cc_status: 'EMPTY', asr_status: 'EMPTY' })

    const wrapper = mount(VideoRedoDialog, {
      attachTo: document.body,
      props: {
        open: true,
        video,
        snapshot,
      },
    })
    await flushPromises()

    const dialog = document.querySelector('[role="dialog"]')
    expect(dialog).not.toBeNull()

    const radios = Array.from(dialog!.querySelectorAll<HTMLButtonElement>('[role="radio"]'))
    expect(radios.length).toBe(6)

    const spriteRadio = radios.find((el) => el.textContent?.includes('时间轴雪碧图'))
    expect(spriteRadio?.disabled).toBe(false)

    // Summary must be disabled when CC, ASR, and sprite tracks are all non-READY
    const summaryRadio = radios.find((el) => el.textContent?.includes('AI 章节导读'))
    expect(summaryRadio?.disabled).toBe(true)
    expect(summaryRadio?.textContent).toContain('尚无可用字幕或雪碧图')

    // Visual is pre-selected because visual_state === 'OUTDATED'
    const visualRadio = radios.find((el) => el.textContent?.includes('画面索引'))
    expect(visualRadio?.getAttribute('aria-checked')).toBe('true')

    // Switch to ASR and submit
    const asrRadio = radios.find((el) => el.textContent?.includes('语音识别与台词索引'))
    asrRadio!.click()
    await flushPromises()

    dialog!.querySelector<HTMLButtonElement>('button[type="submit"]')!.click()
    await flushPromises()

    expect(wrapper.emitted('submit')).toEqual([['asr']])
    wrapper.unmount()
  })

  it('enables summary redo on silent videos when sprite_status is READY', async () => {
    const video = makeVideo({ cc_status: 'EMPTY', asr_status: 'EMPTY', sprite_status: 'READY' })
    const snapshot = makeSnapshot({ cc_status: 'EMPTY', asr_status: 'EMPTY', sprite_status: 'READY' })

    const wrapper = mount(VideoRedoDialog, {
      attachTo: document.body,
      props: {
        open: true,
        video,
        snapshot,
        initialTarget: 'summary',
      },
    })
    await flushPromises()

    const dialog = document.querySelector('[role="dialog"]')
    const radios = Array.from(dialog!.querySelectorAll<HTMLButtonElement>('[role="radio"]'))
    const summaryRadio = radios.find((el) => el.textContent?.includes('AI 章节导读'))
    expect(summaryRadio?.disabled).toBe(false)
    expect(summaryRadio?.getAttribute('aria-checked')).toBe('true')

    dialog!.querySelector<HTMLButtonElement>('button[type="submit"]')!.click()
    await flushPromises()

    expect(wrapper.emitted('submit')).toEqual([['summary']])
    wrapper.unmount()
  })
})
