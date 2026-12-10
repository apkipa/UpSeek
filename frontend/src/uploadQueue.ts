import { computed, reactive } from 'vue'
import { ApiError, S3PartUploadError, api, type ExistingVideoHint, type UploadCompletePayload } from './api'
import { confirmDialog } from './dialog'
import { friendlyError } from './errors'
import { sha256File } from './fileHash'
import { toast } from './toast'
import { beginUpload, endUpload, updateUpload } from './uploadState'

export interface ResumeRecord {
  sessionId: string
  sha256: string
  size: number
  name: string
  lastModified: number
  savedAt?: number
}

const RESUME_KEY = 'upseek.upload.resume.v2'
const RESUME_MAX_AGE_MS = 12 * 3600 * 1000
const RESUME_MAX_ENTRIES = 30
const AUTO_DISMISS_DONE_MS = 4500
const PRESIGN_BATCH_SIZE = 128

export type UploadJobStatus = 'queued' | 'uploading' | 'done' | 'error' | 'cancelled'

export interface UploadJob {
  id: string
  file: File
  title: string
  creatorId: number
  sourceUrl: string
  status: UploadJobStatus
  phase: string
  progress: number
  error: string
  videoId?: number
  existing?: boolean
  prehashPromise?: Promise<string> | null
  prehashAbort?: (() => void) | null
}

export interface EnqueueUploadInput {
  file: File
  title: string
  creatorId: number
  sourceUrl?: string
  prehashPromise?: Promise<string> | null
  prehashAbort?: (() => void) | null
}

export interface UploadCompletionEvent {
  jobId: string
  id: number
  title: string
  existing?: boolean
}

type CompletionListener = (ev: UploadCompletionEvent) => void

export const uploadQueue = reactive({
  jobs: [] as UploadJob[],
})

let jobSeq = 0
let runnerActive = false
let currentJobId = ''
let currentSessionId = ''
let currentAbort: AbortController | null = null
let currentCancelRequested = false
let beforeUnloadBound = false
const completionListeners = new Set<CompletionListener>()
const doneTimers = new Map<string, ReturnType<typeof setTimeout>>()

function onBeforeUnload(ev: BeforeUnloadEvent) {
  if (!hasRunningUploads.value) return
  ev.preventDefault()
  ev.returnValue = ''
}

function ensureBeforeUnloadBound() {
  if (beforeUnloadBound || typeof window === 'undefined') return
  window.addEventListener('beforeunload', onBeforeUnload)
  beforeUnloadBound = true
}

export const hasRunningUploads = computed(() =>
  uploadQueue.jobs.some((j) => j.status === 'queued' || j.status === 'uploading'),
)

export const activeUploadCount = computed(
  () => uploadQueue.jobs.filter((j) => j.status === 'queued' || j.status === 'uploading').length,
)

export const errorUploadCount = computed(
  () => uploadQueue.jobs.filter((j) => j.status === 'error').length,
)

export const primaryUploadJob = computed<UploadJob | null>(() => {
  return (
    uploadQueue.jobs.find((j) => j.status === 'uploading') ??
    uploadQueue.jobs.find((j) => j.status === 'queued') ??
    uploadQueue.jobs.find((j) => j.status === 'error') ??
    uploadQueue.jobs.find((j) => j.status === 'done') ??
    null
  )
})

export function onUploadCompleted(listener: CompletionListener): () => void {
  completionListeners.add(listener)
  return () => {
    completionListeners.delete(listener)
  }
}

function emitCompleted(ev: UploadCompletionEvent) {
  for (const listener of completionListeners) {
    listener(ev)
  }
}

export function fileResumeKey(f: File): string {
  return f.name + ':' + f.size + ':' + f.lastModified
}

function pruneResume(raw: Record<string, ResumeRecord>): Record<string, ResumeRecord> {
  const now = Date.now()
  const entries = Object.entries(raw).filter(([, rec]) => {
    if (!rec || typeof rec.sessionId !== 'string') return false
    if (rec.savedAt && now - rec.savedAt > RESUME_MAX_AGE_MS) return false
    return true
  })
  entries.sort((a, b) => (b[1].savedAt ?? 0) - (a[1].savedAt ?? 0))
  return Object.fromEntries(entries.slice(0, RESUME_MAX_ENTRIES))
}

export function readResumeRecords(): Record<string, ResumeRecord> {
  try {
    return pruneResume(JSON.parse(localStorage.getItem(RESUME_KEY) || '{}') as Record<string, ResumeRecord>)
  } catch {
    return {}
  }
}

export function hasResumeForFile(f: File): boolean {
  return Boolean(readResumeRecords()[fileResumeKey(f)])
}

function writeResumeRecords(all: Record<string, ResumeRecord>) {
  try {
    localStorage.setItem(RESUME_KEY, JSON.stringify(pruneResume(all)))
  } catch {
    // Storage can be unavailable; upload still proceeds without resume hints.
  }
}

function saveResume(f: File, rec: ResumeRecord) {
  const all = readResumeRecords()
  all[fileResumeKey(f)] = { ...rec, savedAt: Date.now() }
  writeResumeRecords(all)
}

function dropResume(f: File) {
  const all = readResumeRecords()
  delete all[fileResumeKey(f)]
  writeResumeRecords(all)
}

function promptExistingDuplicate(existing: ExistingVideoHint): Promise<boolean> {
  const who = existing.creator_name ? '（创作者：' + existing.creator_name + '）' : ''
  return confirmDialog({
    title: '该视频内容已归档',
    message:
      '归档库中已存在相同内容的视频《' +
      existing.title +
      '》' +
      who +
      '，无需重复上传。是否直接打开已有归档？',
    confirmText: '查看已有归档',
    cancelText: '留在当前页',
  })
}

function promptExistingSource(existingId: number): Promise<boolean> {
  return confirmDialog({
    title: '该原片链接已归档',
    message: '所选创作者下已存在同一原片归档（#' + existingId + '），是否直接打开已有视频？',
    confirmText: '查看已有归档',
    cancelText: '保留在队列',
  })
}

function scheduleAutoDismiss(id: string) {
  const prev = doneTimers.get(id)
  if (prev) clearTimeout(prev)
  const timer = setTimeout(() => {
    doneTimers.delete(id)
    const idx = uploadQueue.jobs.findIndex((j) => j.id === id && j.status === 'done')
    if (idx >= 0) uploadQueue.jobs.splice(idx, 1)
  }, AUTO_DISMISS_DONE_MS)
  doneTimers.set(id, timer)
}

export function enqueueFileUpload(input: EnqueueUploadInput): UploadJob {
  ensureBeforeUnloadBound()
  const job: UploadJob = reactive({
    id: 'uj_' + ++jobSeq + '_' + Date.now(),
    file: input.file,
    title: input.title.trim() || input.file.name.replace(/\.[^.]+$/, ''),
    creatorId: input.creatorId,
    sourceUrl: (input.sourceUrl ?? '').trim(),
    status: 'queued' as UploadJobStatus,
    phase: '等待上传',
    progress: 0,
    error: '',
    prehashPromise: input.prehashPromise ?? null,
    prehashAbort: input.prehashAbort ?? null,
  })
  uploadQueue.jobs.push(job)
  void pumpQueue()
  return job
}

export async function cancelUploadJob(id: string): Promise<void> {
  const job = uploadQueue.jobs.find((j) => j.id === id)
  if (!job) return
  if (job.status === 'queued') {
    job.prehashAbort?.()
    job.status = 'cancelled'
    const idx = uploadQueue.jobs.findIndex((j) => j.id === id)
    if (idx >= 0) uploadQueue.jobs.splice(idx, 1)
    return
  }
  if (job.status !== 'uploading' || currentJobId !== id) {
    dismissUploadJob(id)
    return
  }
  currentCancelRequested = true
  // Clear resume before aborting & awaiting uploadAbort so a queued retry for
  // the same file cannot have its newly created resume entry wiped afterwards.
  dropResume(job.file)
  job.prehashAbort?.()
  currentAbort?.abort()
  job.phase = '正在取消'
  updateUpload('正在取消', job.progress)
  const sid = currentSessionId
  currentSessionId = ''
  if (sid) {
    await api.uploadAbort(sid).catch(() => undefined)
  }
}

export function cancelAllUploads(): void {
  for (const job of [...uploadQueue.jobs]) {
    if (job.status === 'queued' || job.status === 'uploading') {
      void cancelUploadJob(job.id)
    }
  }
}

export function retryUploadJob(id: string): void {
  const job = uploadQueue.jobs.find((j) => j.id === id)
  if (!job || job.status !== 'error') return
  job.status = 'queued'
  job.error = ''
  job.phase = '等待重试'
  job.progress = 0
  void pumpQueue()
}

export function dismissUploadJob(id: string): void {
  const timer = doneTimers.get(id)
  if (timer) {
    clearTimeout(timer)
    doneTimers.delete(id)
  }
  const idx = uploadQueue.jobs.findIndex((j) => j.id === id)
  if (idx >= 0 && uploadQueue.jobs[idx].status !== 'uploading') {
    uploadQueue.jobs.splice(idx, 1)
  }
}

async function pumpQueue(): Promise<void> {
  if (runnerActive) return
  runnerActive = true
  try {
    while (true) {
      const next = uploadQueue.jobs.find((j) => j.status === 'queued')
      if (!next) break
      await runSingleJob(next)
    }
  } finally {
    runnerActive = false
    endUpload()
  }
}

async function runSingleJob(job: UploadJob): Promise<void> {
  currentJobId = job.id
  currentSessionId = ''
  currentCancelRequested = false
  currentAbort = new AbortController()
  const signal = currentAbort.signal

  job.status = 'uploading'
  job.error = ''
  beginUpload(job.title || job.file.name, () => {
    void cancelUploadJob(job.id)
  })

  const setJobPhase = (text: string) => {
    job.phase = text
    updateUpload(text, job.progress)
  }
  const setJobProgress = (pct: number) => {
    const clamped = Math.max(0, Math.min(100, Math.round(pct)))
    job.progress = clamped
    updateUpload(job.phase, clamped)
  }

  try {
    setJobPhase('计算文件摘要')
    let digest = ''
    if (job.prehashPromise) {
      try {
        digest = await job.prehashPromise
      } catch {
        digest = ''
      } finally {
        job.prehashPromise = null
        job.prehashAbort = null
      }
    }
    if (currentCancelRequested || signal.aborted) {
      throw new DOMException('aborted', 'AbortError')
    }
    if (!digest) {
      digest = await sha256File(job.file, { signal, onProgress: setJobProgress })
    }

    const saved = readResumeRecords()[fileResumeKey(job.file)]
    const resumeSessionId =
      saved && saved.sha256 === digest && saved.size === job.file.size ? saved.sessionId : undefined
    if (saved && !resumeSessionId) {
      dropResume(job.file)
    }

    setJobPhase(resumeSessionId ? '恢复上传会话' : '初始化上传会话')
    const init = await api.uploadInit(
      {
        creator_id: job.creatorId,
        source_url: job.sourceUrl || undefined,
        filename: job.file.name,
        file_sha256: digest,
        total_size: job.file.size,
        resume_session_id: resumeSessionId,
      },
      signal,
    )
    currentSessionId = init.session_id
    if (currentCancelRequested || signal.aborted) {
      await api.uploadAbort(init.session_id).catch(() => undefined)
      currentSessionId = ''
      dropResume(job.file)
      throw new DOMException('aborted', 'AbortError')
    }

    const missing = init.missing_parts
    const total = init.total_parts
    const partUrls: Record<string, string> = { ...(init.part_urls ?? {}) }

    if (missing.length === 0) {
      setJobPhase('分片已齐备，正在校验归档')
      setJobProgress(100)
    } else {
      saveResume(job.file, {
        sessionId: init.session_id,
        sha256: digest,
        size: job.file.size,
        name: job.file.name,
        lastModified: job.file.lastModified,
      })

      // Separate worker-group abort controller so a part-upload failure stops
      // sibling workers without tripping the outer user-cancellation branch.
      const partAbort = new AbortController()
      const forwardUserAbort = () => partAbort.abort()
      if (signal.aborted) partAbort.abort()
      else signal.addEventListener('abort', forwardUserAbort, { once: true })

      const uploadedParts = new Set<number>()
      let inflightSign: Promise<void> | null = null

      const getPartUrl = async (partNumber: number, expiredUrl?: string): Promise<string> => {
        const key = String(partNumber)
        if (!expiredUrl && partUrls[key]) return partUrls[key]
        if (expiredUrl && partUrls[key] && partUrls[key] !== expiredUrl) {
          return partUrls[key]
        }
        if (!inflightSign) {
          inflightSign = (async () => {
            if (expiredUrl) {
              for (const k of Object.keys(partUrls)) {
                delete partUrls[k]
              }
            }
            const remaining = missing.filter((p) => !uploadedParts.has(p) && !partUrls[String(p)])
            if (!uploadedParts.has(partNumber) && !remaining.includes(partNumber)) {
              remaining.unshift(partNumber)
            }
            const batch = remaining.slice(0, PRESIGN_BATCH_SIZE)
            if (batch.length === 0) return
            const refreshed = await api.uploadSignParts(init.session_id, batch, partAbort.signal)
            Object.assign(partUrls, refreshed.part_urls)
          })().finally(() => {
            inflightSign = null
          })
        }
        await inflightSign
        if (!partUrls[key]) {
          throw new Error('storage_error: missing presigned URL for part ' + partNumber)
        }
        return partUrls[key]
      }

      const partBytes = (partNumber: number) => {
        const start = (partNumber - 1) * init.part_size
        const end = Math.min(start + init.part_size, job.file.size)
        return Math.max(0, end - start)
      }
      const missingBytes = missing.reduce((acc, p) => acc + partBytes(p), 0)
      let uploadedBytes = Math.max(0, job.file.size - missingBytes)
      let finishedParts = Math.max(0, total - missing.length)
      let cursor = 0
      let firstError: unknown = null
      const concurrency = Math.min(4, missing.length)

      const worker = async () => {
        while (firstError === null) {
          if (partAbort.signal.aborted) return
          const idx = cursor++
          if (idx >= missing.length) return
          const partNumber = missing[idx]
          const start = (partNumber - 1) * init.part_size
          const end = Math.min(start + init.part_size, job.file.size)
          const slice = job.file.slice(start, end)
          try {
            let partUrl = await getPartUrl(partNumber)
            try {
              await api.uploadPartToUrl(partUrl, slice, partAbort.signal)
            } catch (partErr) {
              if (partErr instanceof S3PartUploadError && partErr.status === 403 && !partAbort.signal.aborted) {
                partUrl = await getPartUrl(partNumber, partUrl)
                await api.uploadPartToUrl(partUrl, slice, partAbort.signal)
              } else {
                throw partErr
              }
            }
            uploadedParts.add(partNumber)
            delete partUrls[String(partNumber)]
            uploadedBytes += Math.max(0, end - start)
            finishedParts++
            setJobPhase('并发直传分片 (' + finishedParts + '/' + total + ')')
            setJobProgress((uploadedBytes / Math.max(1, job.file.size)) * 100)
          } catch (err) {
            if (firstError === null && !currentCancelRequested && !signal.aborted) {
              firstError = err
              partAbort.abort()
            }
            return
          }
        }
      }

      try {
        setJobPhase('并发直传分片 (' + finishedParts + '/' + total + ')')
        setJobProgress((uploadedBytes / Math.max(1, job.file.size)) * 100)
        await Promise.all(Array.from({ length: concurrency }, () => worker()))
      } finally {
        signal.removeEventListener('abort', forwardUserAbort)
      }
      if (currentCancelRequested || signal.aborted) {
        throw new DOMException('aborted', 'AbortError')
      }
      if (firstError !== null) throw firstError
    }

    setJobPhase('校验 SHA-256 并创建归档')
    const completeBody: UploadCompletePayload = {
      creator_id: job.creatorId,
      title: job.title,
      source_url: job.sourceUrl,
    }
    const completed = await api.uploadComplete(init.session_id, completeBody, signal)

    currentSessionId = ''
    dropResume(job.file)
    job.status = 'done'
    job.videoId = completed.id
    setJobPhase('已完成')
    setJobProgress(100)
    scheduleAutoDismiss(job.id)
    emitCompleted({ jobId: job.id, id: completed.id, title: job.title, existing: false })
  } catch (e) {
    if (currentCancelRequested || signal.aborted) {
      job.status = 'cancelled'
      const idx = uploadQueue.jobs.findIndex((j) => j.id === job.id)
      if (idx >= 0) uploadQueue.jobs.splice(idx, 1)
      toast('已取消上传：' + job.title, 'info')
      return
    }
    if (e instanceof ApiError && e.code === 'already_exists' && e.existingVideo) {
      if (currentSessionId) {
        void api.uploadAbort(currentSessionId).catch(() => undefined)
        currentSessionId = ''
      }
      dropResume(job.file)
      const target = e.existingVideo
      const openIt = await promptExistingDuplicate(target)
      if (openIt) {
        const idx = uploadQueue.jobs.findIndex((j) => j.id === job.id)
        if (idx >= 0) uploadQueue.jobs.splice(idx, 1)
        emitCompleted({ jobId: job.id, id: target.id, title: job.title, existing: true })
        return
      }
      job.status = 'error'
      job.phase = '视频内容已归档'
      job.error = friendlyError(e)
      toast(job.error, 'info')
      return
    }
    if (e instanceof ApiError && e.code === 'already_exists' && e.existingVideoId) {
      const existingId = e.existingVideoId
      const openIt = await promptExistingSource(existingId)
      if (openIt) {
        if (currentSessionId) {
          void api.uploadAbort(currentSessionId).catch(() => undefined)
          currentSessionId = ''
        }
        dropResume(job.file)
        const idx = uploadQueue.jobs.findIndex((j) => j.id === job.id)
        if (idx >= 0) uploadQueue.jobs.splice(idx, 1)
        emitCompleted({ jobId: job.id, id: existingId, title: job.title, existing: true })
        return
      }
      currentSessionId = ''
      job.status = 'error'
      job.phase = '原片链接冲突'
      job.error = friendlyError(e)
      toast(job.error, 'error')
      return
    }
    if (
      e instanceof ApiError &&
      (['sha256_mismatch', 'upload_session_not_found', 'upload_session_lost'].includes(e.code) ||
        e.code.startsWith('incomplete:'))
    ) {
      dropResume(job.file)
    }
    currentSessionId = ''
    job.status = 'error'
    job.phase = '上传失败'
    job.error = friendlyError(e)
    toast(job.title + '：' + job.error, 'error')
  } finally {
    currentJobId = ''
    currentAbort = null
  }
}

export function resetUploadQueueForTest(): void {
  for (const timer of doneTimers.values()) clearTimeout(timer)
  doneTimers.clear()
  currentCancelRequested = true
  currentAbort?.abort()
  uploadQueue.jobs.splice(0, uploadQueue.jobs.length)
  endUpload()
}
