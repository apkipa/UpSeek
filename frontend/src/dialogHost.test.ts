// @vitest-environment happy-dom
import { flushPromises, mount } from '@vue/test-utils'
import { afterEach, describe, expect, it } from 'vitest'
import DialogHost from './components/DialogHost.vue'
import { confirmDialog, promptDialog } from './dialog'

afterEach(() => {
  document.body.innerHTML = ''
})

describe('DialogHost', () => {
  it('renders the prompt in a dialog and resolves with the typed value', async () => {
    const pending = promptDialog({ title: '重命名', label: '名称', value: '旧值' })
    const wrapper = mount(DialogHost, { attachTo: document.body })
    await flushPromises()

    const dialog = document.querySelector('[role="dialog"]')
    expect(dialog).not.toBeNull()
    const field = dialog!.querySelector<HTMLInputElement>('input')
    expect(field?.value).toBe('旧值')

    field!.value = '新值'
    field!.dispatchEvent(new Event('input'))
    await flushPromises()
    const confirm = Array.from(dialog!.querySelectorAll('button')).find((b) => b.textContent?.includes('确定'))
    confirm!.click()
    await flushPromises()

    await expect(pending).resolves.toBe('新值')
    wrapper.unmount()
  })

  it('renders a second call as its own dialog while the first is open', async () => {
    const first = confirmDialog({ message: '第一件事' })
    const second = confirmDialog({ message: '第二件事' })
    const wrapper = mount(DialogHost, { attachTo: document.body })
    await flushPromises()

    expect(document.querySelectorAll('[role="dialog"]').length).toBe(2)
    document.querySelectorAll('[role="dialog"]')[0]
      .querySelector<HTMLButtonElement>('button[type="submit"]')!
      .click()
    await flushPromises()
    await expect(first).resolves.toBe(true)

    const remaining = document.querySelectorAll('[role="dialog"]')
    expect(remaining.length).toBe(1)
    expect(remaining[0].textContent).toContain('第二件事')
    void second
    wrapper.unmount()
  })
})