import { describe, expect, it } from 'vitest'
import { dayEndUnix, dayStartUnix } from './dates'

describe('day boundaries', () => {
  it('treats an empty value as "no filter"', () => {
    expect(dayStartUnix('')).toBeUndefined()
    expect(dayEndUnix('')).toBeUndefined()
  })

  it('anchors to the local calendar day, not UTC', () => {
    const start = new Date(dayStartUnix('2026-03-01')! * 1000)
    const end = new Date(dayEndUnix('2026-03-01')! * 1000)

    expect([start.getFullYear(), start.getMonth(), start.getDate()]).toEqual([2026, 2, 1])
    expect([start.getHours(), start.getMinutes(), start.getSeconds()]).toEqual([0, 0, 0])
    expect([end.getHours(), end.getMinutes(), end.getSeconds()]).toEqual([23, 59, 59])
    expect(end.getTime()).toBeGreaterThan(start.getTime())
  })
})
