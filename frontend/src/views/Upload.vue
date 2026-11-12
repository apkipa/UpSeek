<script setup lang="ts">
import { computed, nextTick, onMounted, onUnmounted, ref, watch } from 'vue'
import { api, fmtSeconds, type PreviewItem } from '../api'
import { sha256File } from '../fileHash'
import { friendlyError } from '../errors'
import CreatorPicker from '../components/CreatorPicker.vue'
import { toast } from '../toast'
import { beginUpload, endUpload, updateUpload } from '../uploadState'
import { confirmDialog } from '../dialog'
import { UploadCloud, Link2, ArrowLeft, Video, LoaderCircle, ListChecks } from '@lucide/vue'

// `active` mirrors the /new route. The component stays mounted while the route
// is elsewhere so an in-flight upload is not aborted by navigation.
const props = defineProps<{ active: boolean }>()
// background marks an upload that finished after the user left the page. The
// shell still has to refresh the library, but must not open the detail view
// behind their back.
type UploadDone = { id: number; count: number; background?: boolean }
const emit = defineEmits<{ close: []; done: [result: UploadDone] }>()

const PREVIEW_LIMIT = 20

type ResumeRecord = { videoId: number; title: string; creatorId: number; size: number; name: string; lastModified: number }
const RESUME_KEY = 'upseek.upload.resume'

const mode = ref<'file' | 'url'>('file')
const creatorId = ref<number>(0)
const creatorPicker = ref<{ reload: () => Promise<void> } | null>(null)
const newName = ref('')
const newUID = ref('')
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
const createdGroupId = ref(0)
const cancelRequested = ref(false)
const titleEdited = ref(false)
const previewUrl = ref('')
let previewSeq = 0
let abort: AbortController | null = null

const selectedSize = computed(() => (file.value ? formatSize(file.value.size) : ''))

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
    // Entering the page starts a new archive. Keep the live upload state when
    // it is still running so the progress view remains meaningful.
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
  // The picker shows a thumbnail only for images; a video object URL in an
  // <img> would render as a broken-image icon.
  if (f && f.type.startsWith('image/')) coverPreview.value = URL.createObjectURL(f)
})

// A preview is bound to the URL that produced it. Editing the URL invalidates
// the list so a later submit cannot archive the previous link's items.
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
  // A preview is a request, not a reason to hold the user on the page. Drop
  // its result (the sequence guard ignores the response) and leave normally.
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

// Drop everything that belongs to one page session. Called before a fresh
// archive so a previous file/URL/title cannot be submitted by accident.
function resetForm() {
  mode.value = 'file'
  newName.value = ''
  newUID.value = ''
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
  createdGroupId.value = 0
  cancelRequested.value = false
  titleEdited.value = false
  dragActive.value = false
  if (fileInput.value) fileInput.value.value = ''
  updateUpload('', 0)
}

// A cancelled upload is over: clear the payload so switching modes or
// returning cannot resubmit the abandoned file/URL. Keep the current tab and a
// short outcome notice so the page still says why it is empty.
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
    // The URL branch has no local chunks to stop; abort the createVideo call
    // so the server's request context cancels the platform metadata fetch.
    abort?.abort()
    setPhase('正在取消')
    return
  }
  cancelRequested.value = true
  abort?.abort()
  setPhase('正在取消')
  if (createdGroupId.value) {
    try {
      await api.cancelTask(createdGroupId.value)
    } catch {
      // The group may already be terminal; the aborted request is the main stop.
    }
  }
  // submitUpload owns finishBusy: clearing busy here would let the request that
  // is still in flight create and initialise the upload after this handler ran.
  setPhase('已取消')
  error.value = '上传已取消'
  if (file.value) dropResume(file.value)
  toast('上传已取消', 'info')
}

function fileKey(f: File): string {
  return f.name + ':' + f.size + ':' + f.lastModified
}

function readResume(): Record<string, ResumeRecord> {
  try {
    return JSON.parse(localStorage.getItem(RESUME_KEY) || '{}') as Record<string, ResumeRecord>
  } catch {
    return {}
  }
}

function writeResume(all: Record<string, ResumeRecord>) {
  try {
    localStorage.setItem(RESUME_KEY, JSON.stringify(all))
  } catch {
    // Storage can be unavailable; the upload still works without resume hints.
  }
}

function saveResume(f: File, rec: ResumeRecord) {
  const all = readResume()
  all[fileKey(f)] = rec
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
  // Replacing the file should update a title that is still the previous
  // filename, but never overwrite a title the user typed.
  if (f && !titleEdited.value) title.value = f.name.replace(/\.[^.]+$/, '')
  const rec = f ? readResume()[fileKey(f)] : undefined
  resumeHint.value = rec ? '检测到未完成的上传会话，将续传 #' + rec.videoId : ''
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
  const pickedFile = file.value
  startBusy(pickedFile.name)
  createdGroupId.value = 0
  let videoId = 0
  try {
    setPhase('计算文件摘要')
    const digest = await sha256File(pickedFile, { signal: abort?.signal, onProgress: setProgress })

    let init: Awaited<ReturnType<typeof api.uploadInit>> | null = null
    const saved = readResume()[fileKey(pickedFile)]
    if (saved) {
      setPhase('续传归档 #' + saved.videoId)
      try {
        init = await api.uploadInit(saved.videoId, digest, pickedFile.size, abort?.signal)
        videoId = saved.videoId
      } catch (e) {
        if ((e as Error).name === 'AbortError') throw e
        // The archive was deleted or its session no longer matches: start over.
        dropResume(pickedFile)
      }
    }

    if (!init) {
      setPhase('创建归档条目')
      const payload: Record<string, unknown> = { title: title.value, source_url: fileSourceUrl.value.trim() }
      if (creatorId.value) payload.creator_id = creatorId.value
      else {
        let uid = newUID.value.trim()
        // A blank account is the same local identity for one signed-in user, so
        // repeated uploads aggregate instead of creating one creator per file.
        if (!uid) {
          try {
            uid = 'local:' + (await api.me()).id
          } catch {
            uid = 'local:' + Date.now().toString(36)
          }
        }
        payload.creator = { platform: 'other', platform_uid: uid, name: newName.value || '本地上传' }
      }
      const created = await api.createVideo(payload)
      videoId = created.id
      createdGroupId.value = created.group_id
      if (cancelRequested.value) {
        // The cancel handler ran while the create request was in flight and had
        // no group id yet; cancel the row now before any upload session starts.
        await api.cancelTask(created.group_id).catch(() => undefined)
        dropResume(pickedFile)
        throw new DOMException('aborted', 'AbortError')
      }
      saveResume(pickedFile, {
        videoId,
        title: title.value,
        creatorId: creatorId.value,
        size: pickedFile.size,
        name: pickedFile.name,
        lastModified: pickedFile.lastModified,
      })
      setPhase('初始化上传会话')
      init = await api.uploadInit(videoId, digest, pickedFile.size, abort?.signal)
      if (cancelRequested.value) {
        await api.cancelTask(createdGroupId.value).catch(() => undefined)
        dropResume(pickedFile)
        throw new DOMException('aborted', 'AbortError')
      }
    }

    const missing = init.missing_parts
    const total = init.total_parts
    if (missing.length === 0) setProgress(100)
    for (let i = 0; i < missing.length; i++) {
      if (abort?.signal.aborted) throw new DOMException('aborted', 'AbortError')
      const partNumber = missing[i]
      const start = (partNumber - 1) * init.part_size
      const end = Math.min(start + init.part_size, pickedFile.size)
      setPhase('上传分片 ' + partNumber + '/' + total)
      await api.uploadChunk(videoId, partNumber, pickedFile.slice(start, end), abort?.signal)
      setProgress(((i + 1) / missing.length) * 100)
    }

    setPhase('合并并校验')
    await api.uploadComplete(videoId, abort?.signal)
    dropResume(pickedFile)
    resumeHint.value = ''
    setPhase('完成')
    setProgress(100)
    if (!props.active || closedWhileBusy.value) {
      // The shell still owns the library refresh; a local toast here left the
      // newly archived row invisible until a full page reload.
      const doneId = videoId
      resetForm()
      emit('done', { id: doneId, count: 1, background: true })
    } else {
      const doneId = videoId
      resetForm()
      emit('done', { id: doneId, count: 1 })
    }
  } catch (e) {
    if (cancelRequested.value || (e as Error).name === 'AbortError' || abort?.signal.aborted) {
      resetAfterCancel('上传已取消')
    } else {
      error.value = friendlyError(e)
      toast(error.value, 'error')
    }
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
    // DESIGN_v2 §1.3: the preview is a picker, not a batch import. Nothing is
    // selected until the user ticks the items to archive.
    picked.value = []
    if (!res.items.length) error.value = '没有解析到可归档的视频'
  } catch (e) {
    if (seq === previewSeq && urlSource.value.trim() === url) error.value = friendlyError(e)
  } finally {
    if (seq === previewSeq) previewing.value = false
  }
}

function togglePick(i: number) {
  picked.value = picked.value.includes(i) ? picked.value.filter((x) => x !== i) : [...picked.value, i]
}

function toggleAll() {
  picked.value = picked.value.length === previewItems.value.length ? [] : previewItems.value.map((_, i) => i)
}

// DESIGN_v2 §1.3: a pasted link is previewed first, then the user ticks the
// videos/parts to archive. Submitting the raw link used to skip that picker and
// silently create only the first part of a multi-part video.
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
    // A stale picker must never submit the previous URL's items.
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
    error.value = '请至少勾选一条'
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
      if (!props.active || closedWhileBusy.value) {
        resetForm()
        emit('done', { id: 0, count: ok, background: true })
      } else {
        resetForm()
        emit('done', { id: 0, count: ok })
      }
      return
    }

    // Keep the page and the failed rows selected: leaving on a failed submit
    // used to show a success toast while the error disappeared with it.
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
  <div v-if="props.active" class="ingest-page">
    <header class="page-head">
      <div class="title">
        <span class="icon-tile"><UploadCloud :size="19" /></span>
        <div>
          <h2 id="upload-title">新建归档</h2>
          <p>本地文件或链接抓取；上传中断后重新选择同一文件即可续传</p>
        </div>
      </div>
      <div class="head-actions">
        <button type="button" class="link back" @click="requestClose"><ArrowLeft :size="15" />返回</button>
      </div>
    </header>

    <div class="bar">
      <div class="seg">
        <button type="button" :disabled="busy" :class="{ active: mode === 'file' }" @click="mode = 'file'"><UploadCloud :size="15" />本地文件</button>
        <button type="button" :disabled="busy" :class="{ active: mode === 'url' }" @click="mode = 'url'"><Link2 :size="15" />链接抓取</button>
      </div>
      <span class="muted small bar-hint">上传期间可切换页面，传输不中断</span>
    </div>

    <form
      ref="pageEl"
      class="ingest-grid"
      aria-labelledby="upload-title"
      tabindex="-1"
      @submit.prevent="mode === 'file' ? submitUpload() : submitURL()"
    >
      <section class="card">
        <header class="section-head">
          <div class="sec-title">
            <component :is="mode === 'file' ? Video : Link2" :size="16" />
            <h3>{{ mode === 'file' ? '视频信息' : '视频链接' }}</h3>
          </div>
          <span class="muted small">{{ mode === 'file' ? '创作者、标题与原片链接' : '粘贴后先预览，再勾选' }}</span>
        </header>

        <template v-if="mode === 'file'">
          <div class="field">
            <span>创作者</span>
            <CreatorPicker
              ref="creatorPicker"
              v-model="creatorId"
              create-label="＋ 新建创作者"
              auto-select-first
              :disabled="busy"
              placeholder="搜索创作者"
            />
          </div>
          <div v-if="!creatorId" class="grid2">
            <label>创作者名称<input v-model="newName" :disabled="busy" placeholder="例如 某UP主" /></label>
            <label>平台账号<input v-model="newUID" :disabled="busy" placeholder="可留空" /></label>
          </div>
          <label>标题<input v-model="title" :disabled="busy" placeholder="视频标题" @input="titleEdited = true" /></label>
          <label>外部链接<input v-model="fileSourceUrl" :disabled="busy" placeholder="可选，用于原片跳转" @blur="fileSourceUrl = fileSourceUrl.trim()" /></label>
        </template>

        <template v-else>
          <label>视频 / 创作者主页链接
            <input v-model="urlSource" :disabled="busy" placeholder="https://www.bilibili.com/video/BV... 或 https://space.bilibili.com/..." />
          </label>
          <div class="row">
            <button type="button" :disabled="busy || previewing" @click="preview">{{ previewing ? '解析中…' : '预览' }}</button>
          </div>
        </template>
      </section>

      <section class="card">
        <header class="section-head">
          <div class="sec-title">
            <component :is="mode === 'file' ? UploadCloud : ListChecks" :size="16" />
            <h3>{{ mode === 'file' ? '本地文件' : '选择条目' }}</h3>
          </div>
          <span class="muted small">{{ mode === 'file' ? '8 MB 分片 · 断点续传' : (previewItems.length ? previewItems.length + ' 条可选' : '预览后勾选') }}</span>
        </header>

        <template v-if="mode === 'file'">
          <input ref="fileInput" type="file" class="hidden-file" @change="pickFile" />
          <div
            class="picker"
            :class="{ active: dragActive }"
            role="button"
            tabindex="0"
            @click="fileInput?.click()"
            @keydown.enter.prevent="fileInput?.click()"
            @keydown.space.prevent="fileInput?.click()"
            @dragover.prevent="dragActive = true"
            @dragleave="dragActive = false"
            @drop.prevent="onDrop"
          >
            <template v-if="file">
              <img v-if="coverPreview" class="picker-cover" :src="coverPreview" alt="" />
              <span v-else class="picker-icon"><Video :size="20" /></span>
              <div class="picker-copy">
                <strong>{{ file.name }}</strong>
                <span class="muted">{{ selectedSize }} · 点击可更换</span>
                <span v-if="resumeHint" class="resume">{{ resumeHint }}</span>
              </div>
              <button type="button" class="plain" :disabled="busy" @click.stop="clearFile"
                      @keydown.enter.prevent.stop="clearFile" @keydown.space.prevent.stop="clearFile">移除</button>
            </template>
            <template v-else>
              <span class="picker-icon"><UploadCloud :size="20" /></span>
              <div class="picker-copy">
                <strong>选择或拖放视频文件</strong>
                <span class="muted">点击选择，或拖到这里</span>
              </div>
              <span class="picker-action">选择文件</span>
            </template>
          </div>
        </template>

        <template v-else>
          <ul v-if="previewItems.length" class="preview">
            <li v-for="(item, i) in previewItems" :key="item.part_id + '-' + item.page_no" :class="{ picked: picked.includes(i) }">
              <label class="pick">
                <input class="check-input" type="checkbox" :checked="picked.includes(i)" :disabled="busy" @change="togglePick(i)" />
                <img v-if="item.cover_url" class="preview-cover" :src="item.cover_url" alt="" loading="lazy" referrerpolicy="no-referrer" />
                <span class="ptitle">{{ item.title }}<span v-if="item.part_title"> · {{ item.part_title }}</span></span>
                <span class="muted">{{ fmtSeconds(item.duration_sec) }}</span>
              </label>
            </li>
          </ul>
          <p v-else class="muted small">粘贴链接并预览后，在这里勾选要归档的条目（单次最多 {{ PREVIEW_LIMIT }} 条）。</p>
          <button v-if="previewItems.length" type="button" class="plain" :disabled="busy" @click="toggleAll">
            {{ picked.length === previewItems.length ? '取消全选' : '全选' }}
          </button>
          <p class="muted small">创作者主页需要先配置 extractor.bilibili.sessdata；单视频会展开全部分 P。</p>
        </template>

        <div v-if="phase" class="phase" aria-live="polite">
          <span><LoaderCircle v-if="busy" class="spin" :size="14" />{{ phase }}</span>
          <span v-if="busy" class="muted">{{ progress }}%</span>
        </div>
        <progress v-if="busy" :value="progress" max="100"></progress>
        <p v-if="error" class="error" role="alert">{{ error }}</p>

        <div class="actions">
          <button v-if="busy" type="button" class="danger" @click="cancelUpload">取消上传</button>
          <button
            class="primary"
            :disabled="busy || previewing || (mode === 'url' && previewItems.length > 0 && !picked.length)"
          >
            {{ busy ? '处理中…' : mode === 'file' ? '开始上传' : previewItems.length ? '归档选中（' + picked.length + '）' : '预览并勾选' }}
          </button>
        </div>
      </section>
    </form>
  </div>
</template>

<style scoped>
.ingest-page { display: grid; gap: 16px; }
.page-head .back { width: fit-content; }
.bar {
  display: flex; gap: 8px; flex-wrap: wrap; align-items: center;
  padding: 11px; border: 1px solid var(--line); border-radius: 13px;
  background: var(--panel-glass-soft);
}
.bar-hint { margin-left: auto; }
.ingest-grid {
  display: grid; gap: 16px; align-items: start;
  grid-template-columns: repeat(auto-fit, minmax(min(100%, 420px), 1fr));
}
.ingest-grid .card { display: grid; gap: 12px; align-content: start; }
.ingest-grid .section-head { margin-bottom: 0; }
.sec-title { display: flex; align-items: center; gap: 7px; }
.sec-title svg { color: var(--accent); }
label, .field { display: grid; gap: 6px; font-size: 12px; color: var(--muted); }
.hidden-file { display: none; }
.grid2 { display: grid; grid-template-columns: 1fr 1fr; gap: 10px; }
progress { width: 100%; height: 7px; }
.error { color: var(--err); margin: 0; font-size: 12.5px; background: rgba(255, 122, 138, .07); border: 1px solid rgba(255, 122, 138, .18); border-radius: 9px; padding: 9px 11px; }
.plain { border: none; background: transparent; color: var(--muted); cursor: pointer; }
.row { display: flex; gap: 10px; align-items: center; flex-wrap: wrap; }
.phase { display: flex; justify-content: space-between; align-items: center; gap: 10px; font-size: 12.5px; color: var(--muted); }
.phase > span:first-child { display: inline-flex; align-items: center; gap: 7px; color: var(--text); }
.picker {
  display: flex; align-items: center; gap: 12px;
  padding: 14px 16px; border: 1px solid var(--line); border-radius: 12px;
  background: var(--panel); cursor: pointer;
  transition: border-color .16s, background .16s;
}
.picker:hover { border-color: var(--line-strong); background: var(--panel-2); }
.picker.active { border-color: var(--accent); background: var(--accent-soft); border-style: dashed; }
.picker-icon {
  display: grid; place-items: center; width: 40px; height: 40px; flex: none;
  border-radius: 10px; color: var(--accent); background: var(--accent-soft);
  border: 1px solid rgba(124, 150, 255, .16);
}
.picker-cover { width: 64px; height: 40px; object-fit: cover; border-radius: 8px; border: 1px solid var(--line); flex: none; }
.picker-copy { display: grid; gap: 3px; min-width: 0; flex: 1; }
.picker-copy strong { font-size: 13.5px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.picker-copy .muted { font-size: 12px; }
.picker-action {
  flex: none; display: inline-flex; align-items: center; height: var(--ctl-h-sm); padding: 0 11px;
  border: 1px solid var(--line-strong); border-radius: 8px; background: var(--panel-2);
  font-size: 12px; color: var(--text);
}
.resume { color: var(--warn); font-size: 12px; }
.preview { list-style: none; margin: 0; padding: 0; display: grid; gap: 6px; max-height: 260px; overflow: auto; }
.preview li { border: 1px solid var(--line); border-radius: 9px; padding: 7px 10px; background: rgba(255, 255, 255, .014); transition: border-color .16s, background .16s; }
.preview li.picked { border-color: rgba(124, 150, 255, .48); background: rgba(124, 150, 255, .07); }
.pick { display: flex; align-items: center; gap: 8px; color: var(--text); font-size: 13px; }
.pick .check-input { width: 18px; height: 18px; flex: none; }
.preview-cover { width: 56px; height: 32px; object-fit: cover; border-radius: 5px; flex: none; }
.ptitle { flex: 1; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.actions { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; }
.actions .danger { color: var(--err); border-color: rgba(255, 122, 138, .34); background: rgba(255, 122, 138, .06); }
.small { font-size: 12px; }
@media (max-width: 560px) {
  .grid2 { grid-template-columns: 1fr; }
  .picker-cover { width: 56px; height: 36px; }
  .actions button { flex: 1; }
}
</style>
