import { describe, expect, it } from 'vitest'
import { friendlyError } from './errors'

describe('friendlyError', () => {
  it('translates a known code', () => {
    expect(friendlyError(new Error('unauthorized'))).toBe('登录已过期，请重新登录')
  })

  it('keeps the detail the API appended after the code', () => {
    expect(friendlyError(new Error('invalid_config: models.visual.dim'))).toBe('配置校验失败（models.visual.dim）')
  })

  it('passes an unknown message through untouched', () => {
    expect(friendlyError(new Error('boom: why'))).toBe('boom: why')
    expect(friendlyError('plain string')).toBe('plain string')
  })
})
