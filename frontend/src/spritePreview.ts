import { api, type SpriteManifest } from './api'
import { isHttpUrl } from './lib/utils'

export interface ResolvedSpriteTile {
  index: number
  pageIndex: number
  actualSec: number
  pageUrl: string
  style: Record<string, string>
}

const MAX_CACHE_ENTRIES = 64
const manifestCache = new Map<string, SpriteManifest>()
const inflightManifests = new Map<string, Promise<SpriteManifest | null>>()

export function clearSpriteManifestCache(): void {
  manifestCache.clear()
  inflightManifests.clear()
}

export async function loadSpriteManifest(videoId: number, spriteHash: string): Promise<SpriteManifest | null> {
  if (!videoId || !spriteHash) return null
  const key = `${videoId}:${spriteHash}`
  const hit = manifestCache.get(key)
  if (hit) return hit

  const pending = inflightManifests.get(key)
  if (pending) return pending

  const req = api
    .spriteManifest(videoId, spriteHash)
    .then((m) => {
      if (!m || !Array.isArray(m.timestamps) || !m.timestamps.length || !Array.isArray(m.pages) || !m.pages.length) {
        return null
      }
      if (manifestCache.size >= MAX_CACHE_ENTRIES) {
        const oldest = manifestCache.keys().next().value
        if (oldest !== undefined) manifestCache.delete(oldest)
      }
      manifestCache.set(key, m)
      return m
    })
    .catch(() => null)
    .finally(() => {
      inflightManifests.delete(key)
    })

  inflightManifests.set(key, req)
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
 * scaled to (displayW x displayH). Pixel coordinates avoid 0/0 division when a
 * trimmed final page has only 1 row or 1 column.
 */
export function resolveSpriteTile(
  manifest: SpriteManifest | null | undefined,
  videoId: number,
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
  const pageUrl = api.spritePageUrl(videoId, pageIndex, manifest.sprite_hash)

  return {
    index: idx,
    pageIndex,
    actualSec: manifest.timestamps[idx],
    pageUrl,
    style: {
      width: `${displayW}px`,
      height: `${displayH}px`,
      backgroundImage: `url("${pageUrl}")`,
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
