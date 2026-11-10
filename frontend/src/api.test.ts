import { describe, expect, it } from 'vitest'
import { fmtSeconds } from './api'

describe('fmtSeconds', () => {
  it('prints mm:ss below an hour', () => {
    expect(fmtSeconds(0)).toBe('00:00')
    expect(fmtSeconds(59)).toBe('00:59')
    expect(fmtSeconds(61)).toBe('01:01')
    expect(fmtSeconds(3599)).toBe('59:59')
  })

  it('prints hh:mm:ss from the first hour on', () => {
    expect(fmtSeconds(3600)).toBe('01:00:00')
    expect(fmtSeconds(3661)).toBe('01:01:01')
    expect(fmtSeconds(36000)).toBe('10:00:00')
  })

  it('floors fractions and clamps negatives', () => {
    expect(fmtSeconds(61.9)).toBe('01:01')
    expect(fmtSeconds(-3)).toBe('00:00')
  })
})
