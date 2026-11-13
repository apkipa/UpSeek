// @vitest-environment happy-dom
import { flushPromises, mount } from '@vue/test-utils'
import { afterEach, describe, expect, it } from 'vitest'
import SideDrawer from './components/SideDrawer.vue'

afterEach(() => {
  document.body.innerHTML = ''
})

describe('SideDrawer (shadcn Sheet)', () => {
  it('renders title, subtitle, activeCount, and emits apply/reset/close', async () => {
    const wrapper = mount(SideDrawer, {
      attachTo: document.body,
      props: {
        open: true,
        title: '筛选归档',
        subtitle: '创作者、状态与排序',
        activeCount: 3,
      },
      slots: {
        default: '<div data-testid="drawer-body">条件内容</div>',
      },
    })
    await flushPromises()

    const dialog = document.querySelector('[role="dialog"]')
    expect(dialog).not.toBeNull()
    expect(dialog!.textContent).toContain('筛选归档')
    expect(dialog!.textContent).toContain('3 项条件')
    expect(dialog!.querySelector('[data-testid="drawer-body"]')?.textContent).toBe('条件内容')

    const buttons = Array.from(dialog!.querySelectorAll('button'))
    buttons.find((b) => b.textContent?.includes('清空'))!.click()
    buttons.find((b) => b.textContent?.includes('应用筛选'))!.click()
    buttons.find((b) => b.textContent?.includes('取消'))!.click()
    await flushPromises()

    expect(wrapper.emitted('reset')?.length).toBe(1)
    expect(wrapper.emitted('apply')?.length).toBe(1)
    expect(wrapper.emitted('close')?.length).toBe(1)
    wrapper.unmount()
  })
})
