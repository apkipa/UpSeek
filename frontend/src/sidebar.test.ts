// @vitest-environment happy-dom
import { flushPromises, mount } from '@vue/test-utils'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { createMemoryHistory, createRouter } from 'vue-router'
import App from './App.vue'
import { api } from './api'
import { routes } from './routes'

async function mountShell() {
  localStorage.clear()
  vi.stubGlobal('matchMedia', vi.fn().mockImplementation((query: string) => ({
    matches: false,
    media: query,
    onchange: null,
    addEventListener: vi.fn(),
    removeEventListener: vi.fn(),
    addListener: vi.fn(),
    removeListener: vi.fn(),
    dispatchEvent: vi.fn(),
  })))

  vi.spyOn(api, 'me').mockResolvedValue({
    id: 1,
    username: 'admin',
    role: 'ADMIN',
    status: 'ACTIVE',
    created_at: '2026-11-10T00:00:00Z',
  })

  const router = createRouter({ history: createMemoryHistory(), routes })
  await router.push('/library')
  await router.isReady()

  const wrapper = mount(App, {
    global: {
      plugins: [router],
      stubs: {
        Library: true,
        Upload: true,
        ToastHost: true,
        DialogHost: true,
      },
    },
  })

  await vi.waitFor(() => {
    expect(wrapper.find('#app-sidebar').exists()).toBe(true)
  })
  return wrapper
}

afterEach(() => {
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
  localStorage.clear()
})

describe('App sidebar collapse & left-rail anchoring', () => {
  it('toggles 244px <-> 73px cleanly without centering-shift on #app-sidebar', async () => {
    const wrapper = await mountShell()
    const aside = wrapper.find('#app-sidebar')
    const shell = aside.element.parentElement!

    expect(shell.className).toContain('min-[761px]:grid-cols-[244px_minmax(0,1fr)]')
    expect(shell.className).not.toContain('min-[761px]:grid-cols-[73px_minmax(0,1fr)]')
    expect(aside.classes()).not.toContain('min-[761px]:items-center')

    const collapseBtn = wrapper.find('button[aria-label="收起侧边栏"]')
    expect(collapseBtn.attributes('aria-expanded')).toBe('true')
    expect(collapseBtn.attributes('tabindex')).toBe('0')

    await collapseBtn.trigger('click')
    await flushPromises()

    expect(localStorage.getItem('upseek.sidebar.collapsed')).toBe('1')
    expect(shell.className).toContain('min-[761px]:grid-cols-[73px_minmax(0,1fr)]')
    expect(aside.classes()).not.toContain('min-[761px]:items-center')

    const expandBtn = wrapper.find('button[aria-label="展开侧边栏"]')
    expect(expandBtn.attributes('aria-expanded')).toBe('false')
    expect(expandBtn.attributes('tabindex')).toBe('0')
    expect(wrapper.find('button[aria-label="收起侧边栏"]').attributes('tabindex')).toBe('-1')

    await expandBtn.trigger('click')
    await flushPromises()

    expect(localStorage.getItem('upseek.sidebar.collapsed')).toBe('0')
    expect(shell.className).toContain('min-[761px]:grid-cols-[244px_minmax(0,1fr)]')
    expect(wrapper.find('button[aria-label="收起侧边栏"]').attributes('tabindex')).toBe('0')

    wrapper.unmount()
  })
})
