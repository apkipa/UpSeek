// @vitest-environment happy-dom
import { flushPromises, mount } from '@vue/test-utils'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { createMemoryHistory, createRouter } from 'vue-router'
import { api } from './api'
import { routes } from './routes'
import Admin from './views/Admin.vue'

async function makeRouter(initialPath: string) {
  const router = createRouter({
    history: createMemoryHistory(),
    routes,
  })
  await router.push(initialPath)
  await router.isReady()
  return router
}

afterEach(() => {
  vi.restoreAllMocks()
})

describe('Admin lazy sub-sections', () => {
  it('deep-linking to /admin/sys loads only sysConfig and skips users/aiConfig/me', async () => {
    const sysSpy = vi.spyOn(api, 'sysConfigs').mockResolvedValue({ items: [] })
    const usersSpy = vi.spyOn(api, 'users').mockResolvedValue({ items: [], total: 0, page: 1, size: 20 })
    const aiSpy = vi.spyOn(api, 'aiConfig')
    const meSpy = vi.spyOn(api, 'me')

    const router = await makeRouter('/admin/sys')
    const wrapper = mount(Admin, {
      props: {
        me: { id: 1, username: 'admin', role: 'ADMIN', status: 'ACTIVE', created_at: '2026-11-10T00:00:00Z' },
      },
      global: { plugins: [router] },
    })

    await vi.waitFor(() => {
      expect(sysSpy).toHaveBeenCalledTimes(1)
    })
    expect(usersSpy).not.toHaveBeenCalled()
    expect(aiSpy).not.toHaveBeenCalled()
    expect(meSpy).not.toHaveBeenCalled()

    // Switching to /admin/users lazily mounts AdminUsers and reuses App's me prop
    await router.push('/admin/users')
    await flushPromises()
    await vi.waitFor(() => {
      expect(usersSpy).toHaveBeenCalledTimes(1)
    })
    expect(meSpy).not.toHaveBeenCalled()
    expect(aiSpy).not.toHaveBeenCalled()

    wrapper.unmount()
  })

  it('offers per-field and draft-aware reset buttons for search.visual.prompts', async () => {
    vi.spyOn(api, 'sysConfigs').mockResolvedValue({
      items: [
        {
          key: 'search.visual.prompts',
          value: {
            text: 'Find the video frame that matches this description:',
            image: 'Describe the visual content of this video frame.',
            image_text: 'Find the video frame that contains this cropped region and matches this description:',
          },
          defaultValue: {
            text: 'Find the video frame that matches this description:',
            image: 'Describe the visual content of this video frame.',
            image_text: 'Find the video frame that contains this cropped region and matches this description:',
          },
          isOverridden: false,
          updatedAt: null,
          fields: [
            { name: 'text', type: 'string', step: 1 },
            { name: 'image', type: 'string', step: 1 },
            { name: 'image_text', type: 'string', step: 1 },
          ],
        },
      ],
    })

    const router = await makeRouter('/admin/sys')
    const wrapper = mount(Admin, {
      props: {
        me: { id: 1, username: 'admin', role: 'ADMIN', status: 'ACTIVE', created_at: '2026-11-10T00:00:00Z' },
      },
      global: { plugins: [router] },
    })

    await vi.waitFor(() => {
      expect(wrapper.find('input[aria-label="纯图指令"]').exists()).toBe(true)
    })
    expect(wrapper.find('button[aria-label="恢复纯图指令默认值"]').exists()).toBe(false)

    const imageInput = wrapper.find('input[aria-label="纯图指令"]')
    await imageInput.setValue('')
    await flushPromises()

    const resetFieldBtn = wrapper.find('button[aria-label="恢复纯图指令默认值"]')
    expect(resetFieldBtn.exists()).toBe(true)

    await resetFieldBtn.trigger('click')
    await flushPromises()

    expect((imageInput.element as HTMLInputElement).value).toBe('Describe the visual content of this video frame.')
    expect(wrapper.find('button[aria-label="恢复纯图指令默认值"]').exists()).toBe(false)

    wrapper.unmount()
  })
})
