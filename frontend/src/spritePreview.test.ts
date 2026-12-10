import { afterEach, describe, expect, it, vi } from 'vitest'
import type { SpriteManifest } from './api'
import {
  buildSourceJumpUrl,
  clearSpriteManifestCache,
  ensureSpritePageLoaded,
  findNearestSpriteIndex,
  loadSpriteManifest,
  parseUsprHeader,
  resolveSpriteTile,
  spriteCacheKey,
} from './spritePreview'

afterEach(() => {
  clearSpriteManifestCache()
  vi.restoreAllMocks()
})

const sampleManifest: SpriteManifest = {
  sprite_url: '',
  cache_key: '/upseek/videos/7/sprite_a1b2c3d4e5f6.pack',
  data_base: 240,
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

function encodeUsprContainer(manifestJson: object, pagePayloads: Uint8Array[]): Uint8Array<ArrayBuffer> {
  const jsonBytes = new TextEncoder().encode(JSON.stringify(manifestJson))
  const totalPayload = pagePayloads.reduce((acc, p) => acc + p.byteLength, 0)
  const out = new Uint8Array(8 + jsonBytes.byteLength + totalPayload)
  out.set([0x55, 0x53, 0x50, 0x52], 0)
  new DataView(out.buffer).setUint32(4, jsonBytes.byteLength, false)
  out.set(jsonBytes, 8)
  let pos = 8 + jsonBytes.byteLength
  for (const p of pagePayloads) {
    out.set(p, pos)
    pos += p.byteLength
  }
  return out
}

describe('spritePreview', () => {
  it('strips SigV4 query parameters from spriteCacheKey so day-bucketed URLs share cache', () => {
    expect(
      spriteCacheKey('/upseek/videos/7/sprite_abc.pack?X-Amz-Date=20261125T000000Z&X-Amz-Signature=111'),
    ).toBe('/upseek/videos/7/sprite_abc.pack')
  })

  it('parses USPR binary headers and fetches WebP pages via HTTP Range', async () => {
    const page0 = new Uint8Array([82, 73, 70, 70, 1, 2, 3, 4])
    const page1 = new Uint8Array([82, 73, 70, 70, 5, 6, 7, 8, 9, 10])
    const pack = encodeUsprContainer(
      {
        version: 1,
        tile_w: 320,
        tile_h: 180,
        cols: 2,
        rows: 1,
        timestamps: [0, 5, 10],
        pages: [
          { offset: 0, size: page0.byteLength, width: 640, height: 180, cols: 2, rows: 1, count: 2 },
          { offset: page0.byteLength, size: page1.byteLength, width: 320, height: 180, cols: 1, rows: 1, count: 1 },
        ],
      },
      [page0, page1],
    )

    // Truncated buffer requests exact needBytes
    const partial = parseUsprHeader(pack.subarray(0, 12), '/upseek/videos/9/sprite_tok.pack?sig=1')
    expect(partial).toEqual({ needBytes: pack.byteLength - page0.byteLength - page1.byteLength })

    // Simulate S3 Range server returning only header + page0 on first request, then page1 on demand
    const headerPlusPage0Len = pack.byteLength - page1.byteLength
    const rangeHeaders: string[] = []
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (_input, init) => {
      const range = (init?.headers as Record<string, string>)?.Range ?? ''
      rangeHeaders.push(range)
      if (range === 'bytes=0-65535') {
        return new Response(pack.slice(0, headerPlusPage0Len), { status: 206 })
      }
      const m = /^bytes=(\d+)-(\d+)$/.exec(range)
      if (!m) return new Response(null, { status: 416 })
      const start = Number(m[1])
      const end = Number(m[2])
      return new Response(pack.slice(start, end + 1), { status: 206 })
    })

    const manifest = await loadSpriteManifest('/upseek/videos/9/sprite_tok.pack?sig=1')
    expect(manifest).not.toBeNull()
    expect(manifest!.data_base).toBe(headerPlusPage0Len - page0.byteLength)

    // Page 0 was inside the initial prefix -> already pre-seeded with a blob: URL!
    const tile0 = resolveSpriteTile(manifest, 4, 160, 90)
    expect(tile0!.pageUrl).toMatch(/^blob:/)

    // Page 1 is fetched via exact byte-range [data_base + offset .. data_base + offset + size - 1]
    const page1BlobUrl = await ensureSpritePageLoaded(manifest!, 1)
    expect(page1BlobUrl).toMatch(/^blob:/)
    expect(rangeHeaders).toEqual([
      'bytes=0-65535',
      `bytes=${headerPlusPage0Len}-${pack.byteLength - 1}`,
    ])
  })

  it('slices exact WebP page when proxy strips Range (200 OK) and throttles retries on page failure', async () => {
    const page0 = new Uint8Array([82, 73, 70, 70, 1, 2, 3, 4])
    const page1 = new Uint8Array([82, 73, 70, 70, 9, 8, 7, 6, 5, 4])
    const pack = encodeUsprContainer(
      {
        version: 1,
        tile_w: 320,
        tile_h: 180,
        cols: 2,
        rows: 1,
        timestamps: [0, 5, 10],
        pages: [
          { offset: 0, size: page0.byteLength, width: 640, height: 180, cols: 2, rows: 1, count: 2 },
          { offset: page0.byteLength, size: page1.byteLength, width: 320, height: 180, cols: 1, rows: 1, count: 1 },
        ],
      },
      [page0, page1],
    )
    const dataBase = pack.byteLength - page0.byteLength - page1.byteLength
    const manifest: SpriteManifest = {
      sprite_url: '/upseek/videos/10/sprite_full200.pack?sig=1',
      cache_key: '/upseek/videos/10/sprite_full200.pack',
      data_base: dataBase,
      tile_w: 320,
      tile_h: 180,
      cols: 2,
      rows: 1,
      timestamps: [0, 5, 10],
      pages: [
        { offset: 0, size: page0.byteLength, width: 640, height: 180, cols: 2, rows: 1, count: 2 },
        { offset: page0.byteLength, size: page1.byteLength, width: 320, height: 180, cols: 1, rows: 1, count: 1 },
      ],
    }

    let createdBlobSize = 0
    const origCreate = URL.createObjectURL
    vi.spyOn(URL, 'createObjectURL').mockImplementation((obj: Blob | MediaSource) => {
      createdBlobSize = obj instanceof Blob ? obj.size : 0
      return typeof origCreate === 'function' ? origCreate(obj as Blob) : 'blob:mock-page1'
    })

    // Simulate non-Range proxy returning 200 OK with the full USPR container.
    const fetchSpy = vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(new Response(pack, { status: 200 }))
    const url = await ensureSpritePageLoaded(manifest, 1)
    expect(url).toMatch(/^blob:/)
    expect(createdBlobSize).toBe(page1.byteLength)

    // Simulate 403 error on page 0 -> cooldown suppresses immediate repeated fetches.
    fetchSpy.mockClear()
    fetchSpy.mockResolvedValue(new Response(null, { status: 403 }))
    expect(await ensureSpritePageLoaded(manifest, 0)).toBeNull()
    expect(await ensureSpritePageLoaded(manifest, 0)).toBeNull()
    expect(fetchSpy).toHaveBeenCalledTimes(1)
  })

  it('finds nearest frame index via binary search', () => {
    expect(findNearestSpriteIndex(sampleManifest.timestamps, -3)).toBe(0)
    expect(findNearestSpriteIndex(sampleManifest.timestamps, 12)).toBe(2)
    expect(findNearestSpriteIndex(sampleManifest.timestamps, 13)).toBe(3)
    expect(findNearestSpriteIndex(sampleManifest.timestamps, 9999)).toBe(104)
  })

  it('resolves pixel-exact coordinates across full 10x10 and trimmed 5x1 tail pages', () => {
    // Frame 23 (115s): page 0, row 2, col 3
    const p0 = resolveSpriteTile(sampleManifest, 114, 200, 112)
    expect(p0).not.toBeNull()
    expect(p0!.pageIndex).toBe(0)
    expect(p0!.actualSec).toBe(115)
    expect(p0!.style.backgroundSize).toBe('2000px 1120px')
    expect(p0!.style.backgroundPosition).toBe('-600px -224px')

    // Frame 103 (515s): page 1 (trimmed 5x1), row 0, col 3
    const p1 = resolveSpriteTile(sampleManifest, 516, 200, 112)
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
