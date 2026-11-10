import { describe, expect, it } from 'vitest'
import { pagerSlots } from './pagerSlots'

describe('pagerSlots', () => {
  it('lists every page while they fit one row', () => {
    expect(pagerSlots(1, 1)).toEqual([1])
    expect(pagerSlots(4, 7)).toEqual([1, 2, 3, 4, 5, 6, 7])
  })

  it('keeps the ends and the current page, collapsing the gaps', () => {
    expect(pagerSlots(5, 50)).toEqual([1, null, 4, 5, 6, null, 50])
    expect(pagerSlots(1, 50)).toEqual([1, 2, null, 50])
    expect(pagerSlots(50, 50)).toEqual([1, null, 49, 50])
  })

  it('clamps an out-of-range page instead of returning an empty row', () => {
    expect(pagerSlots(0, 50)).toEqual([1, 2, null, 50])
    expect(pagerSlots(99, 50)).toEqual([1, null, 49, 50])
    expect(pagerSlots(3, 0)).toEqual([1])
  })
})
