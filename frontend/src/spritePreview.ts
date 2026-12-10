import { reactive } from 'vue'
import type { SpriteManifest, SpritePageMeta } from './api'
import { isHttpUrl } from './lib/utils'

export interface ResolvedSpriteTile {
  index: number
  pageIndex: number
  actualSec: number
  pageUrl: string
  style: Record<string, string>
}

const MAX_MANIFEST_ENTRIES = 64
const MAX_PAGE_BLOBS = 128
const MAX_USPR_HEADER_LEN = 256 * 1024
const INITIAL_RANGE_END = 65535
const PAGE_FAIL_COOLDOWN_MS = 10_000
const REVOKE_DEFER_MS = 1500

const manifestCache = new Map<string, SpriteManifest>()
const inflightManifests = new Map<string, Promise<SpriteManifest | null>>()
const pageBlobUrls = reactive(new Map<string, string>())
// Non-reactive LRU order & failure cooldown maps so reading/touching inside a
// Vue computed (resolveSpriteTile) never causes reactive self-invalidation.
const pageLruOrder = new Map<string, true>()
const inflightPages = new Map<string, Promise<string | null>>()
const pageFailUntil = new Map<string, number>()
const pendingRevokes = new Map<string, ReturnType<typeof setTimeout>>()

/**
 * Strips the volatile SigV4 query string so day-bucketed presigned URLs for the
 * same immutable `sprite_{tok}.pack` object share manifest & WebP blob caches.
 */
export function spriteCacheKey(spriteUrl: string): string {
  const s = (spriteUrl || '').trim()
  if (!s) return ''
  const q = s.indexOf('?')
  return q >= 0 ? s.slice(0, q) : s
}

function revokeObjectUrlSafe(url: string) {
  if (!url) return
  try {
    if (typeof URL !== 'undefined' && typeof URL.revokeObjectURL === 'function') {
      URL.revokeObjectURL(url)
    }
  } catch {
    // ignore detached test environment errors
  }
}

function scheduleRevoke(url: string) {
  if (!url) return
  const existing = pendingRevokes.get(url)
  if (existing) clearTimeout(existing)
  const timer = setTimeout(() => {
    pendingRevokes.delete(url)
    revokeObjectUrlSafe(url)
  }, REVOKE_DEFER_MS)
  pendingRevokes.set(url, timer)
}

function touchPageLru(pageKey: string) {
  if (!pageKey || !pageLruOrder.has(pageKey)) return
  pageLruOrder.delete(pageKey)
  pageLruOrder.set(pageKey, true)
}

function storePageBlobUrl(pageKey: string, blobUrl: string) {
  if (!pageKey || !blobUrl) return
  const prev = pageBlobUrls.get(pageKey)
  if (prev && prev !== blobUrl) {
    scheduleRevoke(prev)
  }
  if (!pageBlobUrls.has(pageKey) && pageBlobUrls.size >= MAX_PAGE_BLOBS) {
    const oldest = pageLruOrder.keys().next().value
    if (oldest !== undefined) {
      pageLruOrder.delete(oldest)
      const oldUrl = pageBlobUrls.get(oldest)
      pageBlobUrls.delete(oldest)
      if (oldUrl) scheduleRevoke(oldUrl)
    }
  }
  pageLruOrder.delete(pageKey)
  pageLruOrder.set(pageKey, true)
  pageFailUntil.delete(pageKey)
  pageBlobUrls.set(pageKey, blobUrl)
}

export function clearSpriteManifestCache(): void {
  manifestCache.clear()
  inflightManifests.clear()
  inflightPages.clear()
  pageFailUntil.clear()
  pageLruOrder.clear()
  for (const [url, timer] of pendingRevokes.entries()) {
    clearTimeout(timer)
    revokeObjectUrlSafe(url)
  }
  pendingRevokes.clear()
  for (const url of pageBlobUrls.values()) {
    revokeObjectUrlSafe(url)
  }
  pageBlobUrls.clear()
}

interface RawUsprManifest {
  version?: number
  tile_w?: number
  tile_h?: number
  cols?: number
  rows?: number
  timestamps?: number[]
  pages?: SpritePageMeta[]
}

/**
 * Parses a USPR v1 binary container prefix (`"USPR" + uint32BE(hdrLen) + JSON`).
 * Returns `{ needBytes }` if `buf` holds a valid 8-byte header whose JSON body
 * extends past `buf.byteLength`, or `null` if the container is malformed.
 */
export function parseUsprHeader(
  buf: Uint8Array,
  spriteUrl: string,
): { manifest: SpriteManifest } | { needBytes: number } | null {
  if (buf.byteLength < 8) return null
  if (buf[0] !== 0x55 || buf[1] !== 0x53 || buf[2] !== 0x50 || buf[3] !== 0x52) {
    return null
  }
  const view = new DataView(buf.buffer, buf.byteOffset, buf.byteLength)
  const hdrLen = view.getUint32(4, false)
  if (hdrLen < 1 || hdrLen > MAX_USPR_HEADER_LEN) return null

  const dataBase = 8 + hdrLen
  if (buf.byteLength < dataBase) {
    return { needBytes: dataBase }
  }

  let raw: RawUsprManifest
  try {
    const jsonText = new TextDecoder('utf-8', { fatal: true }).decode(buf.subarray(8, dataBase))
    raw = JSON.parse(jsonText) as RawUsprManifest
  } catch {
    return null
  }

  if (
    !raw ||
    raw.version !== 1 ||
    typeof raw.tile_w !== 'number' ||
    raw.tile_w <= 0 ||
    typeof raw.tile_h !== 'number' ||
    raw.tile_h <= 0 ||
    typeof raw.cols !== 'number' ||
    raw.cols <= 0 ||
    typeof raw.rows !== 'number' ||
    raw.rows <= 0 ||
    !Array.isArray(raw.timestamps) ||
    raw.timestamps.length === 0 ||
    !Array.isArray(raw.pages) ||
    raw.pages.length === 0
  ) {
    return null
  }

  return {
    manifest: {
      sprite_url: spriteUrl,
      cache_key: spriteCacheKey(spriteUrl),
      data_base: dataBase,
      tile_w: raw.tile_w,
      tile_h: raw.tile_h,
      cols: raw.cols,
      rows: raw.rows,
      timestamps: raw.timestamps,
      pages: raw.pages,
    },
  }
}

function preseedPagesFromPrefix(m: SpriteManifest, buf: Uint8Array) {
  if (
    !m.cache_key ||
    buf.byteLength <= m.data_base ||
    typeof URL === 'undefined' ||
    typeof URL.createObjectURL !== 'function'
  ) {
    return
  }
  for (let i = 0; i < m.pages.length; i++) {
    const page = m.pages[i]
    if (!page || page.size <= 0 || page.offset < 0) continue
    const start = m.data_base + page.offset
    const endExclusive = start + page.size
    if (endExclusive <= buf.byteLength) {
      const pageKey = `${m.cache_key}:${i}`
      if (!pageBlobUrls.has(pageKey)) {
        const blob = new Blob([buf.slice(start, endExclusive)], { type: 'image/webp' })
        storePageBlobUrl(pageKey, URL.createObjectURL(blob))
      }
    }
  }
}

export async function loadSpriteManifest(spriteUrl: string): Promise<SpriteManifest | null> {
  const key = spriteCacheKey(spriteUrl)
  if (!key) return null

  const hit = manifestCache.get(key)
  if (hit) {
    hit.sprite_url = spriteUrl
    return hit
  }

  const pending = inflightManifests.get(key)
  if (pending) {
    return pending.then((m) => {
      if (m) m.sprite_url = spriteUrl
      return m
    })
  }

  const req = (async (): Promise<SpriteManifest | null> => {
    try {
      const resp = await fetch(spriteUrl, {
        headers: { Range: `bytes=0-${INITIAL_RANGE_END}` },
        credentials: 'omit',
      })
      if (!resp.ok && resp.status !== 206) return null
      let buf = new Uint8Array(await resp.arrayBuffer())
      let parsed = parseUsprHeader(buf, spriteUrl)
      if (parsed && 'needBytes' in parsed) {
        if (buf.byteLength <= INITIAL_RANGE_END) return null
        const resp2 = await fetch(spriteUrl, {
          headers: { Range: `bytes=0-${parsed.needBytes - 1}` },
          credentials: 'omit',
        })
        if (!resp2.ok && resp2.status !== 206) return null
        buf = new Uint8Array(await resp2.arrayBuffer())
        parsed = parseUsprHeader(buf, spriteUrl)
      }
      if (!parsed || !('manifest' in parsed)) return null

      const m = parsed.manifest
      preseedPagesFromPrefix(m, buf)

      if (manifestCache.size >= MAX_MANIFEST_ENTRIES) {
        const oldest = manifestCache.keys().next().value
        if (oldest !== undefined) manifestCache.delete(oldest)
      }
      manifestCache.set(key, m)
      return m
    } catch {
      return null
    } finally {
      inflightManifests.delete(key)
    }
  })()

  inflightManifests.set(key, req)
  return req
}

export function ensureSpritePageLoaded(manifest: SpriteManifest, pageIndex: number): Promise<string | null> {
  const page = manifest.pages[pageIndex]
  if (!manifest.sprite_url || !manifest.cache_key || !page || page.size <= 0 || page.offset < 0) {
    return Promise.resolve(null)
  }
  const pageKey = `${manifest.cache_key}:${pageIndex}`
  const cached = pageBlobUrls.get(pageKey)
  if (cached) {
    touchPageLru(pageKey)
    return Promise.resolve(cached)
  }

  const failUntil = pageFailUntil.get(pageKey)
  if (failUntil !== undefined && Date.now() < failUntil) {
    return Promise.resolve(null)
  }

  const inflight = inflightPages.get(pageKey)
  if (inflight) return inflight

  const start = manifest.data_base + page.offset
  const endInclusive = start + page.size - 1
  const req = fetch(manifest.sprite_url, {
    headers: { Range: `bytes=${start}-${endInclusive}` },
    credentials: 'omit',
  })
    .then(async (resp) => {
      if (resp.status !== 206 && resp.status !== 200) {
        pageFailUntil.set(pageKey, Date.now() + PAGE_FAIL_COOLDOWN_MS)
        return null
      }
      const ab = await resp.arrayBuffer()
      if (typeof URL === 'undefined' || typeof URL.createObjectURL !== 'function') {
        return null
      }
      let slice: ArrayBuffer
      if (resp.status === 200) {
        // Intermediary stripped Range and returned the full USPR container:
        // slice the exact page byte window rather than wrapping the container.
        if (ab.byteLength < start + page.size) {
          pageFailUntil.set(pageKey, Date.now() + PAGE_FAIL_COOLDOWN_MS)
          return null
        }
        slice = ab.slice(start, start + page.size)
      } else {
        if (ab.byteLength <= 0) {
          pageFailUntil.set(pageKey, Date.now() + PAGE_FAIL_COOLDOWN_MS)
          return null
        }
        slice = ab
      }
      const blobUrl = URL.createObjectURL(new Blob([slice], { type: 'image/webp' }))
      storePageBlobUrl(pageKey, blobUrl)
      return blobUrl
    })
    .catch(() => {
      pageFailUntil.set(pageKey, Date.now() + PAGE_FAIL_COOLDOWN_MS)
      return null
    })
    .finally(() => {
      inflightPages.delete(pageKey)
    })

  inflightPages.set(pageKey, req)
  return req
}

/** Binary-search the closest frame timestamp in ascending timestamps[]. */
export function findNearestSpriteIndex(timestamps: number[], targetSec: number): number {
  const n = timestamps.length
  if (n === 0) return -1
  if (targetSec <= timestamps[0]) return 0
  if (targetSec >= timestamps[n - 1]) return n - 1

  let lo = 0
  let hi = n - 1
  while (lo + 1 < hi) {
    const mid = (lo + hi) >> 1
    if (timestamps[mid] <= targetSec) lo = mid
    else hi = mid
  }
  return Math.abs(timestamps[lo] - targetSec) <= Math.abs(timestamps[hi] - targetSec) ? lo : hi
}

/**
 * Resolves exact CSS pixel background-size & background-position for a sprite tile
 * scaled to (displayW x displayH), kicking off an S3 HTTP Range fetch if the target
 * WebP page is not yet cached in `pageBlobUrls`.
 */
export function resolveSpriteTile(
  manifest: SpriteManifest | null | undefined,
  targetSec: number,
  displayW: number,
  displayH: number,
): ResolvedSpriteTile | null {
  if (!manifest || !manifest.timestamps.length || !manifest.pages.length) return null
  const perMasterPage = manifest.cols * manifest.rows
  if (perMasterPage <= 0) return null

  const idx = findNearestSpriteIndex(manifest.timestamps, targetSec)
  if (idx < 0) return null

  const pageIndex = Math.floor(idx / perMasterPage)
  const localIndex = idx % perMasterPage
  const page = manifest.pages[pageIndex]
  if (!page || page.cols <= 0 || page.rows <= 0) return null

  const col = localIndex % page.cols
  const row = Math.floor(localIndex / page.cols)

  const pageKey = manifest.cache_key ? `${manifest.cache_key}:${pageIndex}` : ''
  const pageUrl = pageKey ? (pageBlobUrls.get(pageKey) ?? '') : ''
  if (pageUrl) {
    touchPageLru(pageKey)
  } else if (manifest.sprite_url && pageKey) {
    void ensureSpritePageLoaded(manifest, pageIndex)
  }

  return {
    index: idx,
    pageIndex,
    actualSec: manifest.timestamps[idx],
    pageUrl,
    style: {
      width: `${displayW}px`,
      height: `${displayH}px`,
      backgroundImage: pageUrl ? `url("${pageUrl}")` : 'none',
      backgroundSize: `${page.cols * displayW}px ${page.rows * displayH}px`,
      backgroundPosition: `-${col * displayW}px -${row * displayH}px`,
      backgroundRepeat: 'no-repeat',
    },
  }
}

/** Builds a platform-aware timestamp deep link matching backend Extractor.Render. */
export function buildSourceJumpUrl(platform: string, sourceUrl: string, sec: number): string {
  if (!isHttpUrl(sourceUrl)) return ''
  const s = Math.max(0, Math.floor(sec))
  try {
    const u = new URL(sourceUrl)
    const p = (platform || '').toLowerCase()
    const host = u.hostname.toLowerCase()
    const isBili = p === 'bilibili' || host === 'bilibili.com' || host.endsWith('.bilibili.com')
    if (isBili) {
      if (s > 0 || u.searchParams.has('t')) u.searchParams.set('t', String(s))
      return u.toString()
    }
    const isYT =
      p === 'youtube' ||
      host === 'youtube.com' ||
      host.endsWith('.youtube.com') ||
      host === 'youtu.be' ||
      host.endsWith('.youtu.be')
    if (isYT) {
      if (s > 0 || u.searchParams.has('t')) u.searchParams.set('t', `${s}s`)
      return u.toString()
    }
    return u.toString()
  } catch {
    return sourceUrl
  }
}
