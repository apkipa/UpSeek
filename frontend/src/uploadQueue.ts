import { computed, reactive } from 'vue'
import { ApiError, api, type ExistingVideoHint, type UploadCompletePayload } from './api'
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

function promptDuplicateVideo(existing: ExistingVideoHint): Promise<boolean> {
  const who = existing.creator_name ? '（创作者：' + existing.creator_name + '）' : ''
  return confirmDialog({
    title: '检测到相同视频内容（CAS 秒传）',
    message:
      '归档库中已存在相同内容的视频《' +
      existing.title +
      '》' +
      who +
      '。点击「继续秒传新建」将 0 字节秒传创建新条目；点击「查看已有归档」直接打开该视频。',
    confirmText: '继续秒传新建',
    cancelText: '查看已有归档',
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
  job.prehashAbort?.()
  currentAbort?.abort()
  job.phase = '正在取消'
  updateUpload('正在取消', job.progress)
  const sid = currentSessionId
  currentSessionId = ''
  if (sid) {
    await api.uploadAbort(sid).catch(() => undefined)
  }
  dropResume(job.file)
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

  let forceDuplicate = false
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

    if (init.instant && init.existing_video) {
      setJobPhase('检测到相同视频内容，等待确认')
      const createNew = await promptDuplicateVideo(init.existing_video)
      if (currentCancelRequested || signal.aborted) {
        await api.uploadAbort(init.session_id).catch(() => undefined)
        currentSessionId = ''
        dropResume(job.file)
        throw new DOMException('aborted', 'AbortError')
      }
      if (!createNew) {
        const targetId = init.existing_video.id
        await api.uploadAbort(init.session_id).catch(() => undefined)
        currentSessionId = ''
        dropResume(job.file)
        const idx = uploadQueue.jobs.findIndex((j) => j.id === job.id)
        if (idx >= 0) uploadQueue.jobs.splice(idx, 1)
        emitCompleted({ jobId: job.id, id: targetId, title: job.title, existing: true })
        return
      }
      forceDuplicate = true
    }

    const missing = init.missing_parts
    const total = init.total_parts
    if (init.instant || missing.length === 0) {
      setJobPhase(init.instant ? 'CAS 秒传命中，正在创建归档' : '分片已齐备，正在校验归档')
      setJobProgress(100)
    } else {
      saveResume(job.file, {
        sessionId: init.session_id,
        sha256: digest,
        size: job.file.size,
        name: job.file.name,
        lastModified: job.file.lastModified,
      })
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
          if (signal.aborted) throw new DOMException('aborted', 'AbortError')
          const idx = cursor++
          if (idx >= missing.length) return
          const partNumber = missing[idx]
          const start = (partNumber - 1) * init.part_size
          const end = Math.min(start + init.part_size, job.file.size)
          try {
            await api.uploadChunk(init.session_id, partNumber, job.file.slice(start, end), signal)
            uploadedBytes += Math.max(0, end - start)
            finishedParts++
            setJobPhase('并发上传分片 (' + finishedParts + '/' + total + ')')
            setJobProgress((uploadedBytes / Math.max(1, job.file.size)) * 100)
          } catch (err) {
            if (firstError === null) {
              firstError = err
              currentAbort?.abort()
            }
            return
          }
        }
      }

      setJobPhase('并发上传分片 (' + finishedParts + '/' + total + ')')
      setJobProgress((uploadedBytes / Math.max(1, job.file.size)) * 100)
      await Promise.all(Array.from({ length: concurrency }, () => worker()))
      if (firstError !== null) throw firstError
    }

    setJobPhase('校验 SHA-256 并创建归档')
    const completeBody: UploadCompletePayload = {
      creator_id: job.creatorId,
      title: job.title,
      source_url: job.sourceUrl,
      force_duplicate: forceDuplicate,
    }
    let completed: Awaited<ReturnType<typeof api.uploadComplete>>
    try {
      completed = await api.uploadComplete(init.session_id, completeBody, signal)
    } catch (e) {
      if (e instanceof ApiError && e.code === 'duplicate_content' && e.existingVideo) {
        setJobPhase('检测到相同视频内容，等待确认')
        const createNew = await promptDuplicateVideo(e.existingVideo)
        if (currentCancelRequested || signal.aborted) {
          throw new DOMException('aborted', 'AbortError')
        }
        if (!createNew) {
          const targetId = e.existingVideo.id
          await api.uploadAbort(init.session_id).catch(() => undefined)
          currentSessionId = ''
          dropResume(job.file)
          const idx = uploadQueue.jobs.findIndex((j) => j.id === job.id)
          if (idx >= 0) uploadQueue.jobs.splice(idx, 1)
          emitCompleted({ jobId: job.id, id: targetId, title: job.title, existing: true })
          return
        }
        setJobPhase('正在秒传创建归档')
        completed = await api.uploadComplete(
          init.session_id,
          { ...completeBody, force_duplicate: true },
          signal,
        )
      } else {
        throw e
      }
    }

    currentSessionId = ''
    dropResume(job.file)
    job.status = 'done'
    job.videoId = completed.id
    setJobPhase('已完成')
    setJobProgress(100)
    scheduleAutoDismiss(job.id)
    emitCompleted({ jobId: job.id, id: completed.id, title: job.title, existing: false })
  } catch (e) {
    if (currentCancelRequested || (e as Error).name === 'AbortError' || signal.aborted) {
      job.status = 'cancelled'
      const idx = uploadQueue.jobs.findIndex((j) => j.id === job.id)
      if (idx >= 0) uploadQueue.jobs.splice(idx, 1)
      toast('已取消上传：' + job.title, 'info')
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
      ['sha256_mismatch', 'upload_session_not_found', 'upload_session_lost', 'instant_blob_missing', 'size_mismatch'].includes(e.code)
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
