import { createMemoryHistory, createRouter } from 'vue-router'
import { describe, expect, it } from 'vitest'
import { routes } from './routes'

const router = createRouter({ history: createMemoryHistory(), routes })

describe('routes', () => {
  it('keeps the opening tab on detail paths', () => {
    expect(router.resolve('/library/video/12')).toMatchObject({ name: 'video', params: { tab: 'library', id: '12' } })
    expect(router.resolve('/tasks/video/12')).toMatchObject({ name: 'video', params: { tab: 'tasks', id: '12' } })
    expect(router.resolve('/library/creator/5')).toMatchObject({ name: 'creator', params: { tab: 'library', id: '5' } })
  })

  it('redirects legacy /search routes to /library while preserving queries', async () => {
    await router.push('/search?q=BV1xx&mode=visual')
    expect(router.currentRoute.value.fullPath).toBe('/library?q=BV1xx&mode=visual')
    await router.push('/search/video/12')
    expect(router.currentRoute.value.fullPath).toBe('/library/video/12')
    await router.push('/search/creator/5')
    expect(router.currentRoute.value.fullPath).toBe('/library/creator/5')
  })

  it('sends unknown paths to the library', async () => {
    await router.push('/nope')
    expect(router.currentRoute.value.fullPath).toBe('/library')
  })

  it('keeps every admin section addressable', async () => {
    for (const section of ['users', 'ai', 'sys']) {
      expect(router.resolve('/admin/' + section)).toMatchObject({
        name: 'admin-section',
        params: { tab: 'admin', section },
      })
    }
  })

  it('lands the bare admin path on the users section', async () => {
    await router.push('/admin')
    expect(router.currentRoute.value.fullPath).toBe('/admin/users')
    expect(router.currentRoute.value.params).toMatchObject({ tab: 'admin', section: 'users' })
  })
})
