import { describe, expect, it } from 'vitest'
import type { SpriteManifest } from './api'
import { buildSourceJumpUrl, findNearestSpriteIndex, resolveSpriteTile } from './spritePreview'

const sampleManifest: SpriteManifest = {
  sprite_hash: 'ab'.repeat(32),
  tile_w: 320,
  tile_h: 180,
  cols: 10,
  rows: 10,
  timestamps: Array.from({ length: 105 }, (_, i) => i * 5),
  pages: [
    { offset: 0, size: 200000, width: 3200, height: 1800, cols: 10, rows: 10, count: 100 },
    { offset: 200000, size: 18000, width: 1600, height: 180, cols: 5, rows: 1, count: 5 },
  ],
}

describe('spritePreview', () => {
  it('finds nearest frame index via binary search', () => {
    expect(findNearestSpriteIndex(sampleManifest.timestamps, -3)).toBe(0)
    expect(findNearestSpriteIndex(sampleManifest.timestamps, 12)).toBe(2)
    expect(findNearestSpriteIndex(sampleManifest.timestamps, 13)).toBe(3)
    expect(findNearestSpriteIndex(sampleManifest.timestamps, 9999)).toBe(104)
  })

  it('resolves pixel-exact coordinates across full 10x10 and trimmed 5x1 tail pages', () => {
    // Frame 23 (115s): page 0, row 2, col 3
    const p0 = resolveSpriteTile(sampleManifest, 7, 114, 200, 112)
    expect(p0).not.toBeNull()
    expect(p0!.pageIndex).toBe(0)
    expect(p0!.actualSec).toBe(115)
    expect(p0!.style.backgroundSize).toBe('2000px 1120px')
    expect(p0!.style.backgroundPosition).toBe('-600px -224px')

    // Frame 103 (515s): page 1 (trimmed 5x1), row 0, col 3
    const p1 = resolveSpriteTile(sampleManifest, 7, 516, 200, 112)
    expect(p1).not.toBeNull()
    expect(p1!.pageIndex).toBe(1)
    expect(p1!.actualSec).toBe(515)
    expect(p1!.style.backgroundSize).toBe('1000px 112px')
    expect(p1!.style.backgroundPosition).toBe('-600px -0px')
  })

  it('renders platform-aware deep links and guards lookalike domains and zero-sec overrides', () => {
    expect(buildSourceJumpUrl('bilibili', 'https://www.bilibili.com/video/BV1kP41127mA?p=2', 134)).toBe(
      'https://www.bilibili.com/video/BV1kP41127mA?p=2&t=134',
    )
    expect(buildSourceJumpUrl('bilibili', 'https://www.bilibili.com/video/BV1kP41127mA?t=120', 0)).toBe(
      'https://www.bilibili.com/video/BV1kP41127mA?t=0',
    )
    expect(buildSourceJumpUrl('youtube', 'https://www.youtube.com/watch?v=dQw4w9WgXcQ', 85)).toBe(
      'https://www.youtube.com/watch?v=dQw4w9WgXcQ&t=85s',
    )
    expect(buildSourceJumpUrl('other', 'https://evil-bilibili.com/clip', 42)).toBe(
      'https://evil-bilibili.com/clip',
    )
  })
})
