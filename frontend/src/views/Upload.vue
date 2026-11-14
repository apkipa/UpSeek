<script setup lang="ts">
import { computed, nextTick, onMounted, onUnmounted, ref, watch } from 'vue'
import {
  ApiError,
  api,
  fmtSeconds,
  type CreateCreatorPayload,
  type ExistingVideoHint,
  type PreviewItem,
  type UploadCompletePayload,
} from '../api'
import { sha256File } from '../fileHash'
import { friendlyError } from '../errors'
import AlertBanner from '../components/AlertBanner.vue'
import CreatorPicker from '../components/CreatorPicker.vue'
import PageHeader from '../components/PageHeader.vue'
import SegmentedBar from '../components/SegmentedBar.vue'
import { Badge } from '../components/ui/badge'
import { Button } from '../components/ui/button'
import { Card } from '../components/ui/card'
import { Checkbox } from '../components/ui/checkbox'
import { Input } from '../components/ui/input'
import { NativeSelect } from '../components/ui/native-select'
import { toast } from '../toast'
import { beginUpload, endUpload, updateUpload } from '../uploadState'
import { confirmDialog } from '../dialog'
import { UploadCloud, Link2, ArrowLeft, Video, LoaderCircle, ListChecks, UserPlus } from '@lucide/vue'

// `active` mirrors the /new route. The component stays mounted while the route
// is elsewhere so an in-flight upload is not aborted by navigation.
const props = defineProps<{ active: boolean }>()
// background marks an upload that finished after the user left the page;
// existing opens an already-archived item without firing a "created" toast.
type UploadDone = { id: number; count: number; background?: boolean; existing?: boolean }
const emit = defineEmits<{ close: []; done: [result: UploadDone] }>()

const PREVIEW_LIMIT = 20
// Kept out of template prop literals: @vue/language-core 3.3.14 rewrites "//"
// inside component attributes into block comments (vuejs/language-tools#6240).
const urlPlaceholder = 'https://www.bilibili.com/video/BV... 或 https://space.bilibili.com/...'
const creatorUrlPlaceholder = '粘贴 B 站 / YouTube 视频或创作者主页链接'

type ResumeRecord = {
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

const mode = ref<'file' | 'url'>('file')
const creatorId = ref<number>(0)
const creatorPicker = ref<{ reload: () => Promise<void>; selectCreator: (c: { id: number; platform: string; platform_uid: string; name: string; avatar_hash: string; space_url: string; video_count: number }) => void } | null>(null)
const newCreatorKind = ref<'other' | 'url' | 'bilibili' | 'youtube'>('other')
const newName = ref('')
const newUID = ref('')
const newCreatorUrl = ref('')
const creatingCreator = ref(false)
const title = ref('')
// URL_FETCH and FILE_UPLOAD each own their source field. Sharing one ref let a
// URL typed in one mode silently become the external link of the other.
const urlSource = ref('')
const fileSourceUrl = ref('')
const file = ref<File | null>(null)
const phase = ref('')
const progress = ref(0)
const error = ref('')
const busy = ref(false)
const previewItems = ref<PreviewItem[]>([])
const picked = ref<number[]>([])
const previewing = ref(false)
const resumeHint = ref('')
const fileInput = ref<HTMLInputElement | null>(null)
const pageEl = ref<HTMLElement | null>(null)
const dragActive = ref(false)
const closedWhileBusy = ref(false)
const coverPreview = ref('')
const activeSessionId = ref('')
const cancelRequested = ref(false)
const titleEdited = ref(false)
const previewUrl = ref('')
let previewSeq = 0
let abort: AbortController | null = null

const selectedSize = computed(() => (file.value ? formatSize(file.value.size) : ''))
const selectablePreviewIndexes = computed(() =>
  previewItems.value
    .map((item, idx) => (item.archived_video_id ? -1 : idx))
    .filter((idx) => idx >= 0),
)
const allSelectablePicked = computed(
  () =>
    selectablePreviewIndexes.value.length > 0 &&
    selectablePreviewIndexes.value.every((idx) => picked.value.includes(idx)),
)

onMounted(() => {
  window.addEventListener('beforeunload', onBeforeUnload)
})

onUnmounted(() => {
  window.removeEventListener('beforeunload', onBeforeUnload)
  abort?.abort()
  revokeCover()
})

watch(
  () => props.active,
  async (active) => {
    if (!active) return
    if (!busy.value) resetForm()
    void creatorPicker.value?.reload()
    closedWhileBusy.value = false
    await nextTick()
    const target = pageEl.value?.querySelector<HTMLElement>('input:not([type="file"]), select')
    ;(target ?? pageEl.value?.querySelector<HTMLElement>('button'))?.focus()
  },
)

watch(file, (f) => {
  revokeCover()
  if (f && f.type.startsWith('image/')) coverPreview.value = URL.createObjectURL(f)
})

watch(urlSource, (value) => {
  if (value.trim() === previewUrl.value) return
  previewSeq++
  previewUrl.value = ''
  previewItems.value = []
  picked.value = []
  previewing.value = false
})

function revokeCover() {
  if (coverPreview.value) URL.revokeObjectURL(coverPreview.value)
  coverPreview.value = ''
}

function formatSize(n: number): string {
  if (n < 1024) return n + ' B'
  if (n < 1024 * 1024) return (n / 1024).toFixed(1) + ' KB'
  if (n < 1024 * 1024 * 1024) return (n / 1024 / 1024).toFixed(1) + ' MB'
  return (n / 1024 / 1024 / 1024).toFixed(2) + ' GB'
}

function onBeforeUnload(ev: BeforeUnloadEvent) {
  if (!busy.value) return
  ev.preventDefault()
  ev.returnValue = ''
}

async function requestClose() {
  if (previewing.value) {
    previewSeq++
    previewing.value = false
    emit('close')
    return
  }
  if (busy.value) {
    const close = await confirmDialog({
      title: '上传仍在进行',
      message: '离开页面后会在后台继续，可从底部进度条重新打开。',
      confirmText: '后台运行并离开',
      cancelText: '继续上传',
    })
    if (!close) return
    closedWhileBusy.value = true
  }
  emit('close')
}

function setPhase(text: string) {
  phase.value = text
  updateUpload(text, progress.value)
}

function setProgress(n: number) {
  progress.value = Math.max(0, Math.min(100, Math.round(n)))
  updateUpload(phase.value, progress.value)
}

function startBusy(name: string) {
  busy.value = true
  cancelRequested.value = false
  closedWhileBusy.value = false
  abort = new AbortController()
  beginUpload(name || '本地文件', cancelUpload)
}

function finishBusy() {
  busy.value = false
  abort = null
  endUpload()
}

function resetForm() {
  mode.value = 'file'
  newCreatorKind.value = 'other'
  newName.value = ''
  newUID.value = ''
  newCreatorUrl.value = ''
  title.value = ''
  urlSource.value = ''
  fileSourceUrl.value = ''
  file.value = null
  phase.value = ''
  progress.value = 0
  error.value = ''
  previewItems.value = []
  picked.value = []
  previewing.value = false
  previewUrl.value = ''
  previewSeq++
  resumeHint.value = ''
  activeSessionId.value = ''
  cancelRequested.value = false
  titleEdited.value = false
  dragActive.value = false
  if (fileInput.value) fileInput.value.value = ''
  updateUpload('', 0)
}

function resetAfterCancel(message: string) {
  const keepMode = mode.value
  resetForm()
  mode.value = keepMode
  phase.value = '已取消'
  error.value = message
}

async function cancelUpload() {
  if (!busy.value) return
  if (mode.value === 'url') {
    cancelRequested.value = true
    abort?.abort()
    setPhase('正在取消')
    return
  }
  cancelRequested.value = true
  abort?.abort()
  setPhase('正在取消')
  const sid = activeSessionId.value
  activeSessionId.value = ''
  if (sid) {
    await api.uploadAbort(sid).catch(() => undefined)
  }
  setPhase('已取消')
  error.value = '上传已取消'
  if (file.value) dropResume(file.value)
  toast('上传已取消', 'info')
}

function fileKey(f: File): string {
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

function readResume(): Record<string, ResumeRecord> {
  try {
    return pruneResume(JSON.parse(localStorage.getItem(RESUME_KEY) || '{}') as Record<string, ResumeRecord>)
  } catch {
    return {}
  }
}

function writeResume(all: Record<string, ResumeRecord>) {
  try {
    localStorage.setItem(RESUME_KEY, JSON.stringify(pruneResume(all)))
  } catch {
    // Storage can be unavailable; the upload still works without resume hints.
  }
}

function saveResume(f: File, rec: ResumeRecord) {
  const all = readResume()
  all[fileKey(f)] = { ...rec, savedAt: Date.now() }
  writeResume(all)
}

function dropResume(f: File) {
  const all = readResume()
  delete all[fileKey(f)]
  writeResume(all)
}

function pickFile(ev: Event) {
  const input = ev.target as HTMLInputElement
  acceptFile(input.files?.[0] ?? null)
  input.value = ''
}

function acceptFile(f: File | null) {
  file.value = f
  if (f && !titleEdited.value) title.value = f.name.replace(/\.[^.]+$/, '')
  const rec = f ? readResume()[fileKey(f)] : undefined
  resumeHint.value = rec ? '检测到未完成的上传分片，开始后将自动断点续传' : ''
}

function onDrop(ev: DragEvent) {
  dragActive.value = false
  const f = ev.dataTransfer?.files?.[0]
  if (f) acceptFile(f)
}

function clearFile() {
  file.value = null
  resumeHint.value = ''
  if (fileInput.value) fileInput.value.value = ''
}

function buildNewCreatorPayload(): CreateCreatorPayload | null {
  if (newCreatorKind.value === 'url') {
    const u = newCreatorUrl.value.trim()
    if (!u) return null
    return { url: u, name: newName.value.trim() || undefined }
  }
  if (newCreatorKind.value === 'other') {
    const name = newName.value.trim()
    if (!name) return null
    return { platform: 'other', name }
  }
  const name = newName.value.trim()
  const uid = newUID.value.trim()
  if (!name || !uid) return null
  return { platform: newCreatorKind.value, platform_uid: uid, name }
}

async function createCreatorNow(): Promise<number> {
  error.value = ''
  const payload = buildNewCreatorPayload()
  if (!payload) {
    if (newCreatorKind.value === 'url') error.value = '请粘贴平台视频或主页链接'
    else if (newCreatorKind.value === 'other') error.value = '请填写自定义分类 / 创作者名称'
    else error.value = '请填写平台创作者名称与 UID'
    return 0
  }
  creatingCreator.value = true
  try {
    const created = await api.createCreator(payload)
    creatorId.value = created.id
    creatorPicker.value?.selectCreator(created)
    newName.value = ''
    newUID.value = ''
    newCreatorUrl.value = ''
    toast(
      created.existing
        ? '该平台创作者已存在，已自动选中：' + created.name
        : '已创建创作者：' + created.name,
      'ok',
    )
    return created.id
  } catch (e) {
    error.value = friendlyError(e)
    toast(error.value, 'error')
    return 0
  } finally {
    creatingCreator.value = false
  }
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
    cancelText: '留在当前页',
  })
}

async function submitUpload() {
  error.value = ''
  if (!file.value) {
    error.value = '请选择本地文件'
    return
  }
  if (file.value.size <= 0) {
    error.value = '文件为空'
    return
  }
  if (!title.value.trim()) {
    error.value = '请填写标题'
    return
  }

  let resolvedCreatorId = creatorId.value
  if (!resolvedCreatorId) {
    if (buildNewCreatorPayload()) {
      resolvedCreatorId = await createCreatorNow()
      if (!resolvedCreatorId) return
    } else {
      error.value = '请先选择或创建创作者'
      return
    }
  }

  const pickedFile = file.value
  startBusy(pickedFile.name)
  activeSessionId.value = ''
  let forceDuplicate = false

  try {
    setPhase('计算文件摘要')
    const digest = await sha256File(pickedFile, { signal: abort?.signal, onProgress: setProgress })

    const saved = readResume()[fileKey(pickedFile)]
    const resumeSessionId =
      saved && saved.sha256 === digest && saved.size === pickedFile.size ? saved.sessionId : undefined
    if (saved && !resumeSessionId) {
      dropResume(pickedFile)
    }

    setPhase(resumeSessionId ? '恢复上传会话' : '初始化上传会话')
    const init = await api.uploadInit(
      {
        creator_id: resolvedCreatorId,
        source_url: fileSourceUrl.value.trim() || undefined,
        file_sha256: digest,
        total_size: pickedFile.size,
        resume_session_id: resumeSessionId,
      },
      abort?.signal,
    )
    activeSessionId.value = init.session_id
    if (cancelRequested.value) {
      await api.uploadAbort(init.session_id).catch(() => undefined)
      activeSessionId.value = ''
      dropResume(pickedFile)
      throw new DOMException('aborted', 'AbortError')
    }

    if (init.instant && init.existing_video) {
      setPhase('检测到相同视频内容，等待确认')
      const createNew = await promptDuplicateVideo(init.existing_video)
      if (cancelRequested.value || abort?.signal.aborted) {
        await api.uploadAbort(init.session_id).catch(() => undefined)
        activeSessionId.value = ''
        dropResume(pickedFile)
        throw new DOMException('aborted', 'AbortError')
      }
      if (!createNew) {
        const targetId = init.existing_video.id
        await api.uploadAbort(init.session_id).catch(() => undefined)
        activeSessionId.value = ''
        dropResume(pickedFile)
        resetForm()
        emit('done', { id: targetId, count: 1, existing: true })
        return
      }
      forceDuplicate = true
    }

    const missing = init.missing_parts
    const total = init.total_parts
    if (init.instant || missing.length === 0) {
      setPhase(init.instant ? 'CAS 秒传命中，正在创建归档' : '分片已齐备，正在校验归档')
      setProgress(100)
    } else {
      saveResume(pickedFile, {
        sessionId: init.session_id,
        sha256: digest,
        size: pickedFile.size,
        name: pickedFile.name,
        lastModified: pickedFile.lastModified,
      })
      const partBytes = (partNumber: number) => {
        const start = (partNumber - 1) * init.part_size
        const end = Math.min(start + init.part_size, pickedFile.size)
        return Math.max(0, end - start)
      }
      const missingBytes = missing.reduce((acc, partNumber) => acc + partBytes(partNumber), 0)
      let uploadedBytes = Math.max(0, pickedFile.size - missingBytes)
      let finishedParts = Math.max(0, total - missing.length)
      let cursor = 0
      let firstError: unknown = null
      const concurrency = Math.min(4, missing.length)

      const worker = async () => {
        while (firstError === null) {
          if (abort?.signal.aborted) throw new DOMException('aborted', 'AbortError')
          const idx = cursor++
          if (idx >= missing.length) return
          const partNumber = missing[idx]
          const start = (partNumber - 1) * init.part_size
          const end = Math.min(start + init.part_size, pickedFile.size)
          try {
            await api.uploadChunk(init.session_id, partNumber, pickedFile.slice(start, end), abort?.signal)
            uploadedBytes += Math.max(0, end - start)
            finishedParts++
            setPhase('并发上传分片 (' + finishedParts + '/' + total + ')')
            setProgress((uploadedBytes / Math.max(1, pickedFile.size)) * 100)
          } catch (err) {
            if (firstError === null) {
              firstError = err
              abort?.abort()
            }
            return
          }
        }
      }

      setPhase('并发上传分片 (' + finishedParts + '/' + total + ')')
      setProgress((uploadedBytes / Math.max(1, pickedFile.size)) * 100)
      await Promise.all(Array.from({ length: concurrency }, () => worker()))
      if (firstError !== null) throw firstError
    }

    setPhase('校验 SHA-256 并创建归档')
    const completeBody: UploadCompletePayload = {
      creator_id: resolvedCreatorId,
      title: title.value.trim(),
      source_url: fileSourceUrl.value.trim(),
      force_duplicate: forceDuplicate,
    }
    let completed: Awaited<ReturnType<typeof api.uploadComplete>>
    try {
      completed = await api.uploadComplete(init.session_id, completeBody, abort?.signal)
    } catch (e) {
      if (e instanceof ApiError && e.code === 'duplicate_content' && e.existingVideo) {
        setPhase('检测到相同视频内容，等待确认')
        const createNew = await promptDuplicateVideo(e.existingVideo)
        if (cancelRequested.value || abort?.signal.aborted) {
          throw new DOMException('aborted', 'AbortError')
        }
        if (!createNew) {
          const targetId = e.existingVideo.id
          await api.uploadAbort(init.session_id).catch(() => undefined)
          activeSessionId.value = ''
          dropResume(pickedFile)
          resetForm()
          emit('done', { id: targetId, count: 1, existing: true })
          return
        }
        setPhase('正在秒传创建归档')
        completed = await api.uploadComplete(
          init.session_id,
          { ...completeBody, force_duplicate: true },
          abort?.signal,
        )
      } else {
        throw e
      }
    }

    activeSessionId.value = ''
    dropResume(pickedFile)
    resumeHint.value = ''
    setPhase('完成')
    setProgress(100)
    const doneId = completed.id
    if (!props.active || closedWhileBusy.value) {
      resetForm()
      emit('done', { id: doneId, count: 1, background: true })
    } else {
      resetForm()
      emit('done', { id: doneId, count: 1 })
    }
  } catch (e) {
    if (cancelRequested.value || (e as Error).name === 'AbortError' || abort?.signal.aborted) {
      resetAfterCancel('上传已取消')
      return
    }
    if (e instanceof ApiError && e.code === 'already_exists' && e.existingVideoId) {
      const existingId = e.existingVideoId
      const openIt = await promptExistingSource(existingId)
      if (openIt) {
        if (activeSessionId.value) {
          void api.uploadAbort(activeSessionId.value).catch(() => undefined)
          activeSessionId.value = ''
        }
        dropResume(pickedFile)
        resetForm()
        emit('done', { id: existingId, count: 1, existing: true })
        return
      }
      activeSessionId.value = ''
      setPhase('等待修改原片链接后重试')
      error.value = friendlyError(e) + '（已上传分片保留，修改或清空原片链接后可免重传继续）'
      toast(error.value, 'error')
      return
    }
    if (
      e instanceof ApiError &&
      ['sha256_mismatch', 'upload_session_not_found', 'upload_session_lost', 'instant_blob_missing', 'size_mismatch'].includes(e.code)
    ) {
      dropResume(pickedFile)
      resumeHint.value = ''
    }
    error.value = friendlyError(e)
    toast(error.value, 'error')
  } finally {
    finishBusy()
  }
}

async function preview() {
  error.value = ''
  const url = urlSource.value.trim()
  if (!url) {
    error.value = '请粘贴视频或创作者主页链接'
    return
  }
  const seq = ++previewSeq
  previewing.value = true
  previewItems.value = []
  picked.value = []
  previewUrl.value = ''
  try {
    const res = await api.extractPreview(url, PREVIEW_LIMIT)
    if (seq !== previewSeq || urlSource.value.trim() !== url) return
    previewItems.value = res.items
    previewUrl.value = url
    picked.value = []
    if (!res.items.length) error.value = '没有解析到可归档的视频'
  } catch (e) {
    if (seq === previewSeq && urlSource.value.trim() === url) error.value = friendlyError(e)
  } finally {
    if (seq === previewSeq) previewing.value = false
  }
}

function togglePick(i: number) {
  if (previewItems.value[i]?.archived_video_id) return
  picked.value = picked.value.includes(i) ? picked.value.filter((x) => x !== i) : [...picked.value, i]
}

function toggleAll() {
  picked.value = allSelectablePicked.value ? [] : [...selectablePreviewIndexes.value]
}

function openExistingPreview(videoId?: number) {
  if (!videoId) return
  resetForm()
  emit('done', { id: videoId, count: 1, existing: true })
}

async function submitURL() {
  error.value = ''
  const url = urlSource.value.trim()
  if (!url) {
    error.value = '请粘贴视频链接'
    return
  }
  if (previewing.value) return
  if (!previewItems.value.length) {
    await preview()
    return
  }
  if (previewUrl.value !== url) {
    previewItems.value = []
    picked.value = []
    previewUrl.value = ''
    error.value = '链接已修改，请重新预览后再归档'
    return
  }
  await submitPicked()
}

async function submitPicked() {
  error.value = ''
  if (!picked.value.length) {
    error.value = '请至少勾选一条未归档条目'
    return
  }
  if (picked.value.length > PREVIEW_LIMIT) {
    error.value = '单次最多归档 ' + PREVIEW_LIMIT + ' 条'
    return
  }
  const pickedIndexes = [...picked.value]
  startBusy('批量抓取 ' + pickedIndexes.length + ' 条')
  const failed: string[] = []
  const groups: number[] = []
  const succeeded = new Set<number>()
  let lastCreatedId = 0
  let ok = 0
  try {
    for (let n = 0; n < pickedIndexes.length; n++) {
      if (cancelRequested.value) break
      const index = pickedIndexes[n]
      const item = previewItems.value[index]
      setPhase('归档 ' + (n + 1) + '/' + pickedIndexes.length + '：' + item.title)
      setProgress(((n + 1) / pickedIndexes.length) * 100)
      try {
        const created = await api.createVideo({ mode: 'url', source_url: item.source_url }, abort?.signal)
        groups.push(created.group_id)
        lastCreatedId = created.id
        succeeded.add(index)
        ok++
      } catch (e) {
        if (cancelRequested.value || (e as Error).name === 'AbortError') break
        failed.push(item.source_url + '：' + friendlyError(e))
      }
    }

    if (cancelRequested.value) {
      await Promise.all(groups.map((g) => api.cancelTask(g).catch(() => undefined)))
      resetAfterCancel('已取消批量抓取')
      toast('已取消批量抓取', 'info')
      return
    }

    if (!failed.length) {
      setPhase('已归档 ' + ok + ' 条')
      const jumpId = ok === 1 ? lastCreatedId : 0
      if (!props.active || closedWhileBusy.value) {
        resetForm()
        emit('done', { id: jumpId, count: ok, background: true })
      } else {
        resetForm()
        emit('done', { id: jumpId, count: ok })
      }
      return
    }

    if (ok > 0) {
      picked.value = pickedIndexes.filter((index) => !succeeded.has(index))
      error.value = '已归档 ' + ok + ' 条，' + failed.length + ' 条失败：' + failed.join('；')
      setPhase('已归档 ' + ok + ' 条，' + failed.length + ' 条失败')
    } else {
      error.value = '归档失败：' + failed.join('；')
      setPhase('归档失败')
    }
    toast(ok > 0 ? '部分条目归档失败，请查看页面内错误' : '归档失败，请查看页面内错误', 'error')
  } finally {
    finishBusy()
  }
}
</script>

<template>
  <div v-if="props.active" class="grid gap-4">
    <PageHeader
      title="新建归档"
      subtitle="本地文件或链接抓取；上传中断后重新选择同一文件即可断点续传"
      title-id="upload-title"
    >
      <template #icon><UploadCloud :size="19" /></template>
      <template #actions>
        <Button type="button" variant="link" size="inline" @click="requestClose">
          <ArrowLeft :size="15" />返回
        </Button>
      </template>
    </PageHeader>

    <div class="flex flex-wrap items-center gap-2 rounded-[13px] border border-border bg-[color:var(--panel-glass-soft)] p-[11px]">
      <SegmentedBar>
        <button
          type="button"
          :disabled="busy"
          class="inline-flex h-8 items-center justify-center gap-1.5 rounded-[7px] border px-3 text-[13px] font-medium transition-colors outline-none focus-visible:ring-[2px] focus-visible:ring-brand-soft disabled:opacity-45"
          :class="mode === 'file'
            ? 'border-brand/35 bg-brand-soft text-foreground'
            : 'border-transparent bg-transparent text-muted-foreground hover:text-foreground'"
          @click="mode = 'file'"
        >
          <UploadCloud :size="15" />本地文件
        </button>
        <button
          type="button"
          :disabled="busy"
          class="inline-flex h-8 items-center justify-center gap-1.5 rounded-[7px] border px-3 text-[13px] font-medium transition-colors outline-none focus-visible:ring-[2px] focus-visible:ring-brand-soft disabled:opacity-45"
          :class="mode === 'url'
            ? 'border-brand/35 bg-brand-soft text-foreground'
            : 'border-transparent bg-transparent text-muted-foreground hover:text-foreground'"
          @click="mode = 'url'"
        >
          <Link2 :size="15" />链接抓取
        </button>
      </SegmentedBar>
      <span class="ml-auto text-xs text-muted-foreground">上传期间可切换页面，未完成传输不产生脏记录</span>
    </div>

    <form
      ref="pageEl"
      class="grid grid-cols-[repeat(auto-fit,minmax(min(100%,420px),1fr))] items-start gap-4 outline-none"
      aria-labelledby="upload-title"
      tabindex="-1"
      @submit.prevent="mode === 'file' ? submitUpload() : submitURL()"
    >
      <Card class="grid content-start gap-3">
        <header class="flex items-center justify-between gap-2.5">
          <div class="flex items-center gap-1.5">
            <component :is="mode === 'file' ? Video : Link2" :size="16" class="text-brand" />
            <h3 class="m-0 text-[15px] font-semibold">{{ mode === "file" ? "视频信息" : "视频链接" }}</h3>
          </div>
          <span class="text-xs text-muted-foreground">{{ mode === "file" ? "先选定创作者，再填写标题" : "粘贴后先预览，再勾选" }}</span>
        </header>

        <template v-if="mode === 'file'">
          <div class="grid gap-1.5 text-xs text-muted-foreground">
            <span>创作者</span>
            <CreatorPicker
              ref="creatorPicker"
              v-model="creatorId"
              create-label="＋ 新建创作者 / 自定义分类"
              auto-select-first
              :disabled="busy || creatingCreator"
              placeholder="搜索创作者"
            />
          </div>

          <div
            v-if="!creatorId"
            class="grid gap-2.5 rounded-[10px] border border-dashed border-border-strong bg-surface-subtle p-3"
          >
            <div class="flex items-center justify-between gap-2 text-xs">
              <span class="inline-flex items-center gap-1 font-medium text-foreground">
                <UserPlus :size="14" class="text-brand" />新建创作者
              </span>
              <NativeSelect
                v-model="newCreatorKind"
                aria-label="创作者来源"
                class="h-7 w-auto min-w-[140px] text-xs"
                :disabled="busy || creatingCreator"
              >
                <option value="other">本地 / 自定义分类</option>
                <option value="url">粘贴平台链接解析</option>
                <option value="bilibili">Bilibili（手动 UID）</option>
                <option value="youtube">YouTube（手动 UID）</option>
              </NativeSelect>
            </div>

            <template v-if="newCreatorKind === 'url'">
              <label class="grid gap-1 text-xs text-muted-foreground">
                <span>平台视频或主页链接</span>
                <Input
                  v-model="newCreatorUrl"
                  :disabled="busy || creatingCreator"
                  :placeholder="creatorUrlPlaceholder"
                />
              </label>
              <label class="grid gap-1 text-xs text-muted-foreground">
                <span>备注名称（可选，留空自动读取平台昵称）</span>
                <Input v-model="newName" :disabled="busy || creatingCreator" placeholder="留空则使用平台昵称" />
              </label>
            </template>

            <template v-else-if="newCreatorKind === 'other'">
              <label class="grid gap-1 text-xs text-muted-foreground">
                <span>自定义分类 / 创作者名称</span>
                <Input v-model="newName" :disabled="busy || creatingCreator" placeholder="例如 公开课录屏 / 团队分享" />
              </label>
            </template>

            <template v-else>
              <div class="grid grid-cols-2 gap-2 max-[560px]:grid-cols-1">
                <label class="grid gap-1 text-xs text-muted-foreground">
                  <span>创作者名称</span>
                  <Input v-model="newName" :disabled="busy || creatingCreator" placeholder="例如 某UP主" />
                </label>
                <label class="grid gap-1 text-xs text-muted-foreground">
                  <span>平台 UID</span>
                  <Input v-model="newUID" :disabled="busy || creatingCreator" placeholder="例如 163637592 / UC..." />
                </label>
              </div>
            </template>

            <div class="flex items-center justify-between gap-2">
              <span class="text-[11.5px] text-muted-foreground">创建后自动选中，平台身份不可变</span>
              <Button
                type="button"
                variant="outline"
                size="sm"
                :disabled="busy || creatingCreator"
                @click="createCreatorNow"
              >
                {{ creatingCreator ? "创建中…" : "创建并选中" }}
              </Button>
            </div>
          </div>

          <label class="grid gap-1.5 text-xs text-muted-foreground">
            <span>标题</span>
            <Input v-model="title" :disabled="busy" placeholder="视频标题" @input="titleEdited = true" />
          </label>
          <label class="grid gap-1.5 text-xs text-muted-foreground">
            <span>外部原片链接</span>
            <Input
              v-model="fileSourceUrl"
              :disabled="busy"
              placeholder="可选，用于命中时间点跳转原片"
              @blur="fileSourceUrl = fileSourceUrl.trim()"
            />
          </label>
        </template>

        <template v-else>
          <label class="grid gap-1.5 text-xs text-muted-foreground">
            <span>视频 / 创作者主页链接</span>
            <Input
              v-model="urlSource"
              :disabled="busy"
              :placeholder="urlPlaceholder"
            />
          </label>
          <div class="flex flex-wrap items-center gap-2.5">
            <Button type="button" variant="outline" :disabled="busy || previewing" @click="preview">
              {{ previewing ? "解析中…" : "预览" }}
            </Button>
          </div>
        </template>
      </Card>

      <Card class="grid content-start gap-3">
        <header class="flex items-center justify-between gap-2.5">
          <div class="flex items-center gap-1.5">
            <component :is="mode === 'file' ? UploadCloud : ListChecks" :size="16" class="text-brand" />
            <h3 class="m-0 text-[15px] font-semibold">{{ mode === "file" ? "本地文件" : "选择条目" }}</h3>
          </div>
          <span class="text-xs text-muted-foreground">
            {{ mode === "file" ? "SHA-256 秒传 · 4 路无锁并发续传" : (previewItems.length ? selectablePreviewIndexes.length + " 条可归档" : "预览后勾选") }}
          </span>
        </header>

        <template v-if="mode === 'file'">
          <input ref="fileInput" type="file" class="hidden" @change="pickFile">
          <div
            role="button"
            tabindex="0"
            class="flex cursor-pointer items-center gap-3 rounded-[12px] border px-4 py-3.5 transition-colors outline-none focus-visible:ring-[3px] focus-visible:ring-brand-soft"
            :class="dragActive
              ? 'border-dashed border-brand bg-brand-soft'
              : 'border-border bg-card hover:border-border-strong hover:bg-secondary'"
            @click="fileInput?.click()"
            @keydown.enter.prevent="fileInput?.click()"
            @keydown.space.prevent="fileInput?.click()"
            @dragover.prevent="dragActive = true"
            @dragleave="dragActive = false"
            @drop.prevent="onDrop"
          >
            <template v-if="file">
              <img v-if="coverPreview" :src="coverPreview" alt="" class="h-10 w-16 flex-none rounded-[8px] border border-border object-cover max-[560px]:h-9 max-[560px]:w-14">
              <span v-else class="grid size-10 flex-none place-items-center rounded-[10px] border border-brand/20 bg-brand-soft text-brand">
                <Video :size="20" />
              </span>
              <div class="grid min-w-0 flex-1 gap-0.5">
                <strong class="truncate text-[13.5px] font-semibold">{{ file.name }}</strong>
                <span class="text-xs text-muted-foreground">{{ selectedSize }} · 点击可更换</span>
                <span v-if="resumeHint" class="text-xs text-warn">{{ resumeHint }}</span>
              </div>
              <Button
                type="button"
                variant="ghost"
                size="sm"
                :disabled="busy"
                @click.stop="clearFile"
                @keydown.enter.prevent.stop="clearFile"
                @keydown.space.prevent.stop="clearFile"
              >
                移除
              </Button>
            </template>
            <template v-else>
              <span class="grid size-10 flex-none place-items-center rounded-[10px] border border-brand/20 bg-brand-soft text-brand">
                <UploadCloud :size="20" />
              </span>
              <div class="grid min-w-0 flex-1 gap-0.5">
                <strong class="truncate text-[13.5px] font-semibold">选择或拖放视频文件</strong>
                <span class="text-xs text-muted-foreground">点击选择，或拖到这里</span>
              </div>
              <span class="inline-flex h-7 flex-none items-center rounded-[8px] border border-border-strong bg-secondary px-2.5 text-xs text-foreground">
                选择文件
              </span>
            </template>
          </div>
        </template>

        <template v-else>
          <ul v-if="previewItems.length" class="m-0 grid max-h-[260px] list-none gap-1.5 overflow-auto p-0">
            <li
              v-for="(item, i) in previewItems"
              :key="item.source_key || item.source_url"
              class="rounded-[9px] border px-2.5 py-2 transition-colors"
              :class="item.archived_video_id
                ? 'border-border bg-surface-subtle opacity-75'
                : picked.includes(i)
                  ? 'border-brand/50 bg-brand/8'
                  : 'border-border bg-surface-empty'"
            >
              <label
                class="flex items-center gap-2 text-[13px] text-foreground"
                :class="item.archived_video_id ? 'cursor-default' : 'cursor-pointer'"
              >
                <Checkbox
                  :model-value="picked.includes(i)"
                  :disabled="busy || Boolean(item.archived_video_id)"
                  @update:model-value="togglePick(i)"
                />
                <img v-if="item.cover_url" :src="item.cover_url" alt="" loading="lazy" referrerpolicy="no-referrer" class="h-8 w-14 flex-none rounded-[5px] object-cover">
                <span class="flex-1 truncate">{{ item.title }}<span v-if="item.part_title"> · {{ item.part_title }}</span></span>
                <template v-if="item.archived_video_id">
                  <Badge variant="ok" class="flex-none text-[11px]">已归档</Badge>
                  <Button
                    type="button"
                    variant="link"
                    size="inline"
                    class="flex-none text-xs"
                    @click.stop.prevent="openExistingPreview(item.archived_video_id)"
                  >
                    查看
                  </Button>
                </template>
                <span class="flex-none text-xs text-muted-foreground tabular-nums">{{ fmtSeconds(item.duration_sec) }}</span>
              </label>
            </li>
          </ul>
          <p v-else class="m-0 text-xs text-muted-foreground">
            粘贴链接并预览后，在这里勾选要归档的条目（单次最多 {{ PREVIEW_LIMIT }} 条）。
          </p>
          <Button
            v-if="selectablePreviewIndexes.length"
            type="button"
            variant="ghost"
            size="sm"
            class="justify-self-start"
            :disabled="busy"
            @click="toggleAll"
          >
            {{ allSelectablePicked ? "取消全选" : "全选未归档" }}
          </Button>
          <p class="m-0 text-xs text-muted-foreground">创作者主页需要先配置 extractor.bilibili.sessdata；单视频会展开全部分 P。</p>
        </template>

        <div v-if="phase" class="flex items-center justify-between gap-2.5 text-[12.5px] text-muted-foreground" aria-live="polite">
          <span class="inline-flex items-center gap-1.5 text-foreground">
            <LoaderCircle v-if="busy" class="animate-spin" :size="14" />{{ phase }}
          </span>
          <span v-if="busy" class="tabular-nums">{{ progress }}%</span>
        </div>

        <div v-if="busy" class="h-1.5 w-full overflow-hidden rounded-full bg-[color:var(--bar-bg)]" role="progressbar" :aria-valuenow="progress" aria-valuemin="0" aria-valuemax="100">
          <span class="block h-full rounded-full bg-brand transition-[width] duration-200" :style="{ width: progress + '%' }" />
        </div>

        <AlertBanner v-if="error" tone="err" class="text-[12.5px]">{{ error }}</AlertBanner>

        <div class="flex flex-wrap items-center gap-2.5 max-[560px]:[&>*]:flex-1">
          <Button v-if="busy" type="button" variant="danger-outline" @click="cancelUpload">取消上传</Button>
          <Button
            type="submit"
            :disabled="busy || creatingCreator || previewing || (mode === 'url' && previewItems.length > 0 && !picked.length)"
          >
            {{ busy ? "处理中…" : mode === "file" ? "开始上传" : previewItems.length ? "归档选中（" + picked.length + "）" : "预览并勾选" }}
          </Button>
        </div>
      </Card>
    </form>
  </div>
</template>
