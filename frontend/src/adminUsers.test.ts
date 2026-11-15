// @vitest-environment happy-dom
import { flushPromises, mount } from '@vue/test-utils'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { api, type Me, type SysUser } from './api'
import AdminUsers from './components/admin/AdminUsers.vue'

const adminMe: Me = {
  id: 1,
  username: 'admin',
  role: 'ADMIN',
  status: 'ACTIVE',
  created_at: '2026-11-10T00:00:00Z',
}

afterEach(() => {
  vi.restoreAllMocks()
  document.body.innerHTML = ''
})

describe('AdminUsers table + drawer workflow', () => {
  it('renders clean badge rows without inline selects, creates users, and sends partial PATCH from drawer', async () => {
    const mockUsers: SysUser[] = [
      { id: 1, username: 'admin', role: 'ADMIN', status: 'ACTIVE', created_at: '2026-11-10T00:00:00Z' },
      { id: 2, username: 'alice', role: 'MEMBER', status: 'ACTIVE', created_at: '2026-11-12T00:00:00Z' },
    ]
    const usersSpy = vi
      .spyOn(api, 'users')
      .mockResolvedValue({ items: mockUsers, total: 2, page: 1, size: 20 })
    const createSpy = vi
      .spyOn(api, 'createUser')
      .mockResolvedValue({ id: 3, username: 'bob', role: 'VIEWER', status: 'ACTIVE' })
    const updateSpy = vi
      .spyOn(api, 'updateUser')
      .mockResolvedValue({ id: 2, role: 'ADMIN', status: 'ACTIVE' })

    const wrapper = mount(AdminUsers, {
      props: { me: adminMe },
      attachTo: document.body,
    })
    await flushPromises()

    // No inline <select> clutter in the table; current account is protected
    expect(wrapper.findAll('select').length).toBe(0)
    expect(wrapper.text()).toContain('当前登录')
    expect(wrapper.text()).toContain('成员 · MEMBER')
    expect(wrapper.find('button[aria-label="编辑 admin"]').exists()).toBe(false)

    // 1. Open Create User drawer and create "bob" with VIEWER role
    const createBtn = wrapper.findAll('button').find((b) => b.text().includes('新建用户'))
    expect(createBtn).toBeDefined()
    await createBtn!.trigger('click')
    await flushPromises()

    const usernameInput = document.querySelector('input[aria-label="用户名"]') as HTMLInputElement
    const pwdInput = document.querySelector('input[aria-label="初始密码"]') as HTMLInputElement
    expect(usernameInput).not.toBeNull()
    expect(pwdInput).not.toBeNull()

    usernameInput.value = 'bob'
    usernameInput.dispatchEvent(new Event('input', { bubbles: true }))
    pwdInput.value = 'password123'
    pwdInput.dispatchEvent(new Event('input', { bubbles: true }))
    await flushPromises()

    // Select VIEWER in the custom reka-ui Select
    const roleTrigger = document.querySelector('button[aria-label="角色权限"]') as HTMLButtonElement
    roleTrigger.dispatchEvent(new PointerEvent('pointerdown', { bubbles: true, button: 0 }))
    await flushPromises()

    const viewerOpt = Array.from(document.querySelectorAll('[role="option"]')).find((el) =>
      (el.textContent ?? '').includes('只读访客'),
    ) as HTMLElement
    expect(viewerOpt).toBeDefined()
    viewerOpt.dispatchEvent(new PointerEvent('pointerup', { bubbles: true }))
    await flushPromises()

    const submitCreateBtn = Array.from(document.querySelectorAll('button')).find((b) =>
      (b.textContent ?? '').includes('创建用户'),
    )
    submitCreateBtn!.click()
    await flushPromises()

    expect(createSpy).toHaveBeenCalledWith({
      username: 'bob',
      password: 'password123',
      role: 'VIEWER',
    })
    expect(usersSpy).toHaveBeenCalledTimes(2)

    // 2. Open Edit User drawer for "alice" and promote to ADMIN via partial PATCH
    const editAliceBtn = wrapper.get('button[aria-label="编辑 alice"]')
    await editAliceBtn.trigger('click')
    await flushPromises()

    const editRoleTrigger = document.querySelector('button[aria-label="角色权限"]') as HTMLButtonElement
    editRoleTrigger.dispatchEvent(new PointerEvent('pointerdown', { bubbles: true, button: 0 }))
    await flushPromises()

    const adminOpt = Array.from(document.querySelectorAll('[role="option"]')).find((el) =>
      (el.textContent ?? '').includes('管理员'),
    ) as HTMLElement
    expect(adminOpt).toBeDefined()
    adminOpt.dispatchEvent(new PointerEvent('pointerup', { bubbles: true }))
    await flushPromises()

    const saveBtn = Array.from(document.querySelectorAll('button')).find((b) =>
      (b.textContent ?? '').includes('保存修改'),
    )
    expect(saveBtn).toBeDefined()
    saveBtn!.click()
    await flushPromises()

    // Sends only the changed field (`role`), omitting unchanged `status` and empty `password`
    expect(updateSpy).toHaveBeenCalledWith(2, { role: 'ADMIN' })

    wrapper.unmount()
  })
})
