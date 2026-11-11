// @vitest-environment happy-dom
import { flushPromises, mount } from '@vue/test-utils'
import { describe, expect, it } from 'vitest'
import ToastHost from './components/ToastHost.vue'
import { toast } from './toast'

describe('ToastHost', () => {
  it('renders a toast through the shadcn Sonner wrapper', async () => {
    const wrapper = mount(ToastHost, { attachTo: document.body })
    await flushPromises()
    toast('归档完成', 'ok')
    await flushPromises()
    await new Promise((r) => setTimeout(r, 50))
    expect(document.body.textContent).toContain('归档完成')
    wrapper.unmount()
  })
})
