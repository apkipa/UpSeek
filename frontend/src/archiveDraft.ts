import { computed, reactive } from 'vue'
import type { PreviewCreator, PreviewItem } from './api'

// Stops at whitespace, quotes, angle brackets and common CJK share-copy delimiters.
const HTTP_URL_RE = /https?:\/\/[^\s"'<>«»“”‘’，。！？；：、【】「」『』（）]+/i
const TRAILING_PUNCT_RE = /[.,;:!?)}\]]+$/

/**
 * Extracts the first HTTP(S) URL from raw input or mobile share copy
 * (e.g. "【视频标题-哔哩哔哩】 https://www.bilibili.com/video/BV1xx，快来看").
 */
export function extractHttpUrl(raw: string): string | null {
  if (!raw) return null
  const match = raw.match(HTTP_URL_RE)
  if (!match) return null
  const candidate = match[0].replace(TRAILING_PUNCT_RE, '')
  try {
    const parsed = new URL(candidate)
    if (parsed.protocol !== 'http:' && parsed.protocol !== 'https:') return null
    if (!parsed.hostname) return null
    return candidate
  } catch {
    return null
  }
}

export function formatFileSize(n: number): string {
  if (n < 1024) return n + ' B'
  if (n < 1024 * 1024) return (n / 1024).toFixed(1) + ' KB'
  if (n < 1024 * 1024 * 1024) return (n / 1024 / 1024).toFixed(1) + ' MB'
  return (n / 1024 / 1024 / 1024).toFixed(2) + ' GB'
}

/**
 * Picks initial selected indexes after URL preview:
 * - Single unarchived item: pre-selected ([0]) for immediate Enter submit.
 * - Multi-item list: pre-selects the matching unarchived part if the pasted URL
 *   explicitly carried `?p=N` ( > 1 or explicit param); otherwise leaves empty.
 */
export function pickDefaultPreviewIndexes(rawUrl: string, items: PreviewItem[]): number[] {
  if (items.length === 0) return []
  if (items.length === 1) {
    return items[0].archived_video_id ? [] : [0]
  }
  try {
    const u = new URL(rawUrl)
    const pRaw = u.searchParams.get('p')
    if (pRaw && /^\d+$/.test(pRaw)) {
      const targetSuffix = '?p=' + Number(pRaw)
      const idx = items.findIndex(
        (it) => !it.archived_video_id && it.source_url.endsWith(targetSuffix),
      )
      if (idx >= 0) return [idx]
    }
  } catch {
    // ignore URL parse failure
  }
  return []
}

/**
 * Probes duration and a 480px WebP/JPEG preview frame from a local video file
 * using an offscreen <video>, immediately revoking the blob URL on completion.
 */
export async function probeLocalVideo(
  file: File,
  signal?: AbortSignal,
): Promise<{ durationSec: number; coverDataUrl: string }> {
  if (
    typeof document === 'undefined' ||
    typeof URL === 'undefined' ||
    typeof URL.createObjectURL !== 'function' ||
    signal?.aborted
  ) {
    return { durationSec: 0, coverDataUrl: '' }
  }

  const blobUrl = URL.createObjectURL(file)
  const video = document.createElement('video')
  video.preload = 'metadata'
  video.muted = true
  video.playsInline = true

  const cleanup = () => {
    try {
      video.pause()
      video.removeAttribute('src')
      video.load()
    } catch {
      // ignorehappy-dom / detached media errors
    }
    try {
      URL.revokeObjectURL(blobUrl)
    } catch {
      // ignore
    }
  }

  try {
    const durationSec = await new Promise<number>((resolve) => {
      let settled = false
      const finish = (val: number) => {
        if (settled) return
        settled = true
        clearTimeout(timer)
        resolve(val)
      }
      const timer = setTimeout(() => finish(0), 3000)
      const onAbort = () => finish(0)
      signal?.addEventListener('abort', onAbort, { once: true })
      video.onloadedmetadata = () => {
        signal?.removeEventListener('abort', onAbort)
        const d = Number.isFinite(video.duration) && video.duration > 0 ? Math.round(video.duration) : 0
        finish(d)
      }
      video.onerror = () => {
        signal?.removeEventListener('abort', onAbort)
        finish(0)
      }
      video.src = blobUrl
    })

    if (signal?.aborted || durationSec <= 0) {
      return { durationSec: Math.max(0, durationSec), coverDataUrl: '' }
    }

    const seekTarget = Math.min(1, Math.max(0.05, durationSec * 0.08))
    const frameReady = await new Promise<boolean>((resolve) => {
      let settled = false
      const finish = (ok: boolean) => {
        if (settled) return
        settled = true
        clearTimeout(timer)
        resolve(ok)
      }
      const timer = setTimeout(() => finish(false), 2000)
      video.onseeked = () => finish(true)
      video.onerror = () => finish(false)
      try {
        video.currentTime = seekTarget
      } catch {
        finish(false)
      }
    })

    if (!frameReady || signal?.aborted || !video.videoWidth || !video.videoHeight) {
      return { durationSec, coverDataUrl: '' }
    }

    const scale = Math.min(1, 480 / video.videoWidth)
    const width = Math.max(1, Math.round(video.videoWidth * scale))
    const height = Math.max(1, Math.round(video.videoHeight * scale))
    const canvas = document.createElement('canvas')
    canvas.width = width
    canvas.height = height
    const ctx = canvas.getContext('2d')
    if (!ctx) return { durationSec, coverDataUrl: '' }
    ctx.drawImage(video, 0, 0, width, height)
    let dataUrl = canvas.toDataURL('image/webp', 0.82)
    if (!dataUrl.startsWith('data:image/')) {
      dataUrl = canvas.toDataURL('image/jpeg', 0.82)
    }
    return { durationSec, coverDataUrl: dataUrl.startsWith('data:image/') ? dataUrl : '' }
  } catch {
    return { durationSec: 0, coverDataUrl: '' }
  } finally {
    cleanup()
  }
}

export const archiveDraft = reactive({
  step: 1 as 1 | 2,
  sourceKind: 'url' as 'url' | 'file',
  urlInput: '',
  previewUrl: '',
  previewPlatform: '',
  previewCreator: null as PreviewCreator | null,
  previewItems: [] as PreviewItem[],
  picked: [] as number[],
  filterQuery: '',
  file: null as File | null,
  localCover: '',
  localDurationSec: 0,
  resumeHint: '',
  prehashState: 'idle' as 'idle' | 'hashing' | 'ready',
  prehashProgress: 0,
  creatorId: 0,
  title: '',
  titleEdited: false,
  fileSourceUrl: '',
  sourceUrlExpanded: false,
  keepArchiving: false,
})

let prehashAbort: AbortController | null = null
let prehashPromise: Promise<string> | null = null

export function setDraftPrehash(controller: AbortController | null, promise: Promise<string> | null) {
  prehashAbort?.abort()
  prehashAbort = controller
  prehashPromise = promise
}

/**
 * Detaches the in-flight or completed SHA-256 prehash so it can be handed off
 * to the background upload queue without being aborted by draft reset.
 */
export function takeDraftPrehash(): { promise: Promise<string> | null; abort: (() => void) | null } {
  const promise = prehashPromise
  const controller = prehashAbort
  prehashPromise = null
  prehashAbort = null
  return {
    promise,
    abort: controller ? () => controller.abort() : null,
  }
}

export const hasArchiveDraft = computed(() => {
  return (
    archiveDraft.step === 2 ||
    archiveDraft.urlInput.trim() !== '' ||
    archiveDraft.file !== null
  )
})

export function clearArchiveDraft(opts?: { keepCreator?: boolean; keepContinueFlag?: boolean }) {
  prehashAbort?.abort()
  prehashAbort = null
  prehashPromise = null

  archiveDraft.step = 1
  archiveDraft.sourceKind = 'url'
  archiveDraft.urlInput = ''
  archiveDraft.previewUrl = ''
  archiveDraft.previewPlatform = ''
  archiveDraft.previewCreator = null
  archiveDraft.previewItems = []
  archiveDraft.picked = []
  archiveDraft.filterQuery = ''
  archiveDraft.file = null
  archiveDraft.localCover = ''
  archiveDraft.localDurationSec = 0
  archiveDraft.resumeHint = ''
  archiveDraft.prehashState = 'idle'
  archiveDraft.prehashProgress = 0
  archiveDraft.title = ''
  archiveDraft.titleEdited = false
  archiveDraft.fileSourceUrl = ''
  archiveDraft.sourceUrlExpanded = false

  if (!opts?.keepCreator) {
    archiveDraft.creatorId = 0
  }
  if (!opts?.keepContinueFlag) {
    archiveDraft.keepArchiving = false
  }
}

/**
 * Called when navigating away from `/new`:
 * - Has draft -> keep everything in memory so returning restores the exact form.
 * - Empty Step 1 -> reset `keepArchiving` back to false (no localStorage).
 */
export function onLeaveArchiveRoute() {
  if (!hasArchiveDraft.value) {
    archiveDraft.keepArchiving = false
  }
}
