<script setup lang="ts">
import { computed, nextTick, onUnmounted, ref, watch } from 'vue'
import { useRoute } from 'vue-router'
import { api, fmtSeconds, type CreateCreatorPayload } from '../api'
import {
  archiveDraft,
  clearArchiveDraft,
  extractHttpUrl,
  formatFileSize,
  hasArchiveDraft,
  onLeaveArchiveRoute,
  pickDefaultPreviewIndexes,
  probeLocalVideo,
  setDraftPrehash,
  takeDraftPrehash,
} from '../archiveDraft'
import AlertBanner from '../components/AlertBanner.vue'
import BackButton from '../components/BackButton.vue'
import CreatorPicker from '../components/CreatorPicker.vue'
import { Badge } from '../components/ui/badge'
import { Button } from '../components/ui/button'
import { Card } from '../components/ui/card'
import { Checkbox } from '../components/ui/checkbox'
import { Input } from '../components/ui/input'
import { NativeSelect } from '../components/ui/native-select'
import { friendlyError } from '../errors'
import { sha256File } from '../fileHash'
import { toast } from '../toast'
import { enqueueFileUpload, hasResumeForFile } from '../uploadQueue'
import {
  ArrowLeft,
  Check,
  ChevronRight,
  ExternalLink,
  Film,
  Link2,
  LoaderCircle,
  Plus,
  RotateCcw,
  Search as SearchIcon,
  UploadCloud,
  UserPlus,
  UserRound,
  X,
} from '@lucide/vue'

const props = defineProps<{ active: boolean }>()
export type UploadDonePayload = {
  id: number
  count: number
  existing?: boolean
  stay?: boolean
  queuedFile?: boolean
  partial?: boolean
}
const emit = defineEmits<{ close: []; done: [result: UploadDonePayload] }>()

const route = useRoute()
const PREVIEW_LIMIT = 20

// Kept out of template prop literals: @vue/language-core 3.3.14 rewrites "//"
// inside component attributes into block comments (vuejs/language-tools#6240).
const urlPlaceholder = '粘贴视频/主页链接或移动端分享口令（自动提取 https://...）'
const creatorUrlPlaceholder = '粘贴 B 站 / YouTube 视频或创作者主页链接'
const optionalSourcePlaceholder = 'https://www.bilibili.com/video/BV... 或 YouTube 链接'

const urlInputEl = ref<InstanceType<typeof Input> | null>(null)
const fileInput = ref<HTMLInputElement | null>(null)
const creatorPicker = ref<{
  reload: () => Promise<void>
  selectCreator: (c: {
    id: number
    platform: string
    platform_uid: string
    name: string
    avatar_hash: string
    space_url: string
    video_count: number
  }) => void
} | null>(null)

const newCreatorKind = ref<'other' | 'url' | 'bilibili' | 'youtube'>('other')
const newName = ref('')
const newUID = ref('')
const newCreatorUrl = ref('')
const creatingCreator = ref(false)

const previewing = ref(false)
const submittingUrl = ref(false)
const dragDepth = ref(0)
const dragActive = computed(() => dragDepth.value > 0)
const error = ref('')

let previewSeq = 0
let previewAbort: AbortController | null = null
let probeAbort: AbortController | null = null

const selectedSize = computed(() => (archiveDraft.file ? formatFileSize(archiveDraft.file.size) : ''))

const selectablePreviewIndexes = computed(() =>
  archiveDraft.previewItems
    .map((item, idx) => (item.archived_video_id ? -1 : idx))
    .filter((idx) => idx >= 0),
)

const filteredPreviewRows = computed(() => {
  const q = archiveDraft.filterQuery.trim().toLowerCase()
  return archiveDraft.previewItems
    .map((item, index) => ({ item, index }))
    .filter(({ item }) => {
      if (!q) return true
      const hay = (item.title + ' ' + (item.part_title || '')).toLowerCase()
      return hay.includes(q)
    })
})

const filteredSelectableIndexes = computed(() =>
  filteredPreviewRows.value.filter(({ item }) => !item.archived_video_id).map(({ index }) => index),
)

const allFilteredSelectablePicked = computed(
  () =>
    filteredSelectableIndexes.value.length > 0 &&
    filteredSelectableIndexes.value.every((idx) => archiveDraft.picked.includes(idx)),
)

const singleUrlItem = computed(() =>
  archiveDraft.sourceKind === 'url' && archiveDraft.previewItems.length === 1
    ? archiveDraft.previewItems[0]
    : null,
)

const singleArchivedId = computed(() => singleUrlItem.value?.archived_video_id ?? 0)

const resolvedCreatorName = computed(() => {
  if (archiveDraft.previewCreator?.name) return archiveDraft.previewCreator.name
  const first = archiveDraft.previewItems.find((it) => it.owner_name)?.owner_name
  return first || '源站创作者'
})

const resolvedCreatorUid = computed(() => {
  if (archiveDraft.previewCreator?.platform_uid) return archiveDraft.previewCreator.platform_uid
  return archiveDraft.previewItems.find((it) => it.owner_uid)?.owner_uid || ''
})

const resolvedCreatorSpaceUrl = computed(() => {
  const u =
    archiveDraft.previewCreator?.space_url ||
    archiveDraft.previewItems.find((it) => it.owner_space_url)?.owner_space_url ||
    ''
  return /^https?:\/\//i.test(u) ? u : ''
})

onUnmounted(() => {
  previewAbort?.abort()
  probeAbort?.abort()
})

watch(
  () => props.active,
  async (active, wasActive) => {
    if (!active) {
      if (wasActive) {
        cancelPreview()
        error.value = ''
        onLeaveArchiveRoute()
      }
      return
    }
    const qCreator = Number(route.query.creatorId)
    if (!hasArchiveDraft.value) {
      if (Number.isInteger(qCreator) && qCreator > 0) {
        archiveDraft.creatorId = qCreator
      } else if (!archiveDraft.keepArchiving) {
        archiveDraft.creatorId = 0
      }
    }
    if (archiveDraft.step === 2 && archiveDraft.sourceKind === 'file') {
      void creatorPicker.value?.reload()
    }
    await nextTick()
    if (archiveDraft.step === 1) {
      urlInputEl.value?.focus()
    }
  },
  { immediate: true },
)

function onBack() {
  cancelPreview()
  emit('close')
}

function onClearDraft() {
  cancelPreview()
  probeAbort?.abort()
  error.value = ''
  clearArchiveDraft()
  if (fileInput.value) fileInput.value.value = ''
  void nextTick(() => urlInputEl.value?.focus())
}

function backToStep1() {
  if (submittingUrl.value) return
  error.value = ''
  archiveDraft.step = 1
  void nextTick(() => urlInputEl.value?.focus())
}

function cancelPreview() {
  if (!previewing.value) return
  previewSeq++
  previewAbort?.abort()
  previewAbort = null
  previewing.value = false
}

async function runPreview(overrideRaw?: string) {
  error.value = ''
  const raw = (overrideRaw ?? archiveDraft.urlInput).trim()
  if (!raw) {
    error.value = '请粘贴视频或创作者主页链接'
    return
  }
  const normalizedUrl = extractHttpUrl(raw) ?? raw
  archiveDraft.urlInput = normalizedUrl

  // Reuse already-fetched preview when the normalized URL hasn't changed.
  if (archiveDraft.previewUrl === normalizedUrl && archiveDraft.previewItems.length > 0) {
    archiveDraft.sourceKind = 'url'
    archiveDraft.step = 2
    return
  }

  cancelPreview()
  const seq = ++previewSeq
  const controller = new AbortController()
  previewAbort = controller
  previewing.value = true

  try {
    const res = await api.extractPreview(normalizedUrl, PREVIEW_LIMIT, controller.signal)
    if (seq !== previewSeq) return
    if (!res.items.length) {
      error.value = '没有解析到可归档的视频'
      return
    }
    archiveDraft.previewUrl = normalizedUrl
    archiveDraft.previewPlatform = res.platform
    archiveDraft.previewCreator = res.creator ?? null
    archiveDraft.previewItems = res.items
    archiveDraft.filterQuery = ''
    archiveDraft.picked = pickDefaultPreviewIndexes(normalizedUrl, res.items)
    archiveDraft.sourceKind = 'url'
    archiveDraft.step = 2
  } catch (e) {
    if (seq !== previewSeq || (e as Error).name === 'AbortError' || controller.signal.aborted) return
    error.value = friendlyError(e)
  } finally {
    if (seq === previewSeq) {
      previewing.value = false
      previewAbort = null
    }
  }
}

function onPasteUrl(ev: ClipboardEvent) {
  const pasted = ev.clipboardData?.getData('text') ?? ''
  const extracted = extractHttpUrl(pasted)
  if (!extracted) return
  // Auto-replace and parse when input is empty or fully selected, or when paste contains share wrapper text.
  const input = ev.target as HTMLInputElement | null
  const replacesAll =
    !archiveDraft.urlInput.trim() ||
    (input != null && input.selectionStart === 0 && input.selectionEnd === archiveDraft.urlInput.length)
  if (!replacesAll) return
  ev.preventDefault()
  archiveDraft.urlInput = extracted
  void runPreview(extracted)
}

function onPageDragOver(ev: DragEvent) {
  if (!ev.dataTransfer?.types?.includes('Files')) return
  ev.preventDefault()
}

function onPageDragEnter(ev: DragEvent) {
  if (!ev.dataTransfer?.types?.includes('Files')) return
  dragDepth.value++
}

function onPageDragLeave(ev: DragEvent) {
  if (!ev.dataTransfer?.types?.includes('Files')) return
  dragDepth.value = Math.max(0, dragDepth.value - 1)
}

function onDrop(ev: DragEvent) {
  dragDepth.value = 0
  const f = ev.dataTransfer?.files?.[0]
  if (f) acceptLocalFile(f)
}

function pickFile(ev: Event) {
  const input = ev.target as HTMLInputElement
  const f = input.files?.[0] ?? null
  input.value = ''
  if (f) acceptLocalFile(f)
}

function acceptLocalFile(f: File) {
  error.value = ''
  if (f.size <= 0) {
    error.value = '所选文件为空（0 B）'
    return
  }
  const previousFile = archiveDraft.file
  const isSameFile =
    previousFile &&
    previousFile.name === f.name &&
    previousFile.size === f.size &&
    previousFile.lastModified === f.lastModified

  archiveDraft.file = f
  archiveDraft.sourceKind = 'file'
  if (!archiveDraft.titleEdited || !archiveDraft.title.trim() || !isSameFile) {
    archiveDraft.title = f.name.replace(/\.[^.]+$/, '')
    archiveDraft.titleEdited = false
  }
  archiveDraft.resumeHint = hasResumeForFile(f) ? '检测到未完成的上传分片，提交后将自动断点续传' : ''
  archiveDraft.step = 2

  // Kick off offscreen thumbnail/duration probe + background SHA-256 prehash.
  probeAbort?.abort()
  const pCtrl = new AbortController()
  probeAbort = pCtrl
  archiveDraft.localCover = ''
  archiveDraft.localDurationSec = 0
  void probeLocalVideo(f, pCtrl.signal).then((meta) => {
    if (pCtrl.signal.aborted || archiveDraft.file !== f) return
    archiveDraft.localDurationSec = meta.durationSec
    archiveDraft.localCover = meta.coverDataUrl
  })

  const hashCtrl = new AbortController()
  archiveDraft.prehashState = 'hashing'
  archiveDraft.prehashProgress = 0
  const promise = sha256File(f, {
    signal: hashCtrl.signal,
    onProgress: (pct) => {
      if (!hashCtrl.signal.aborted && archiveDraft.file === f) {
        archiveDraft.prehashProgress = Math.max(0, Math.min(100, Math.round(pct)))
      }
    },
  })
  promise
    .then(() => {
      if (!hashCtrl.signal.aborted && archiveDraft.file === f) {
        archiveDraft.prehashState = 'ready'
        archiveDraft.prehashProgress = 100
      }
    })
    .catch(() => {
      if (!hashCtrl.signal.aborted && archiveDraft.file === f) {
        archiveDraft.prehashState = 'idle'
      }
    })
  setDraftPrehash(hashCtrl, promise)

  void nextTick(() => {
    void creatorPicker.value?.reload()
  })
}

function togglePick(i: number) {
  if (archiveDraft.previewItems[i]?.archived_video_id) return
  archiveDraft.picked = archiveDraft.picked.includes(i)
    ? archiveDraft.picked.filter((x) => x !== i)
    : [...archiveDraft.picked, i]
}

function toggleFilteredAll() {
  const targets = filteredSelectableIndexes.value
  if (!targets.length) return
  if (allFilteredSelectablePicked.value) {
    const remove = new Set(targets)
    archiveDraft.picked = archiveDraft.picked.filter((idx) => !remove.has(idx))
  } else {
    const merged = new Set([...archiveDraft.picked, ...targets])
    archiveDraft.picked = Array.from(merged).sort((a, b) => a - b)
  }
}

function openExistingPreview(videoId?: number) {
  if (!videoId) return
  const stay = archiveDraft.keepArchiving
  if (!stay) {
    clearArchiveDraft()
  }
  emit('done', { id: videoId, count: 1, existing: true })
}

function buildNewCreatorPayload(): CreateCreatorPayload | null {
  if (newCreatorKind.value === 'url') {
    const raw = newCreatorUrl.value.trim()
    const u = extractHttpUrl(raw) ?? raw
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
    archiveDraft.creatorId = created.id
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

async function submitStep2() {
  if (archiveDraft.sourceKind === 'file') {
    await submitLocalFile()
  } else {
    await submitUrlArchive()
  }
}

async function submitLocalFile() {
  error.value = ''
  const pickedFile = archiveDraft.file
  if (!pickedFile) {
    error.value = '请选择本地视频文件'
    return
  }
  if (!archiveDraft.title.trim()) {
    error.value = '请填写视频标题'
    return
  }

  let resolvedCreatorId = archiveDraft.creatorId
  if (!resolvedCreatorId) {
    if (buildNewCreatorPayload()) {
      resolvedCreatorId = await createCreatorNow()
      if (!resolvedCreatorId) return
    } else {
      error.value = '请先选择或创建归属创作者'
      return
    }
  }

  const rawSource = archiveDraft.fileSourceUrl.trim()
  const normalizedSource = rawSource ? (extractHttpUrl(rawSource) ?? rawSource) : ''
  const prehash = takeDraftPrehash()
  const stay = archiveDraft.keepArchiving

  enqueueFileUpload({
    file: pickedFile,
    title: archiveDraft.title.trim(),
    creatorId: resolvedCreatorId,
    sourceUrl: normalizedSource,
    prehashPromise: prehash.promise,
    prehashAbort: prehash.abort,
  })

  probeAbort?.abort()
  probeAbort = null
  clearArchiveDraft({ keepCreator: stay, keepContinueFlag: stay })
  if (stay) {
    archiveDraft.creatorId = resolvedCreatorId
    toast('已加入左侧上传队列，可继续添加下一条', 'info')
    await nextTick()
    urlInputEl.value?.focus()
  }
  emit('done', { id: 0, count: 1, stay, queuedFile: true })
}

async function submitUrlArchive() {
  error.value = ''
  if (submittingUrl.value) return
  const pickedIndexes = [...archiveDraft.picked].sort((a, b) => a - b)
  if (!pickedIndexes.length) {
    error.value = '请至少勾选一条未归档视频'
    return
  }

  const batchPayload = pickedIndexes
    .map((idx) => archiveDraft.previewItems[idx])
    .filter(Boolean)
    .map((item) => ({ source_url: item.source_url }))

  submittingUrl.value = true
  try {
    const res = await api.createVideosBatch(batchPayload)
    const failedIndexes: number[] = []
    const failureMessages: string[] = []
    let firstCreatedId = 0
    let lastExistingId = 0

    for (const r of res.results) {
      const origIndex = pickedIndexes[r.index]
      if (origIndex === undefined) continue
      if (r.status === 'created') {
        if (!firstCreatedId && r.id) firstCreatedId = r.id
        if (r.id && archiveDraft.previewItems[origIndex]) {
          archiveDraft.previewItems[origIndex] = {
            ...archiveDraft.previewItems[origIndex],
            archived_video_id: r.id,
          }
        }
      } else if (r.status === 'already_exists') {
        if (r.existing_video_id) {
          lastExistingId = r.existing_video_id
          if (archiveDraft.previewItems[origIndex]) {
            archiveDraft.previewItems[origIndex] = {
              ...archiveDraft.previewItems[origIndex],
              archived_video_id: r.existing_video_id,
            }
          }
        }
      } else {
        failedIndexes.push(origIndex)
        const errCode = r.detail ? `${r.error}: ${r.detail}` : (r.error || 'failed')
        failureMessages.push(friendlyError(new Error(errCode)))
      }
    }

    if (failedIndexes.length === 0) {
      if (res.created === 0 && res.existing > 0) {
        archiveDraft.picked = []
        if (pickedIndexes.length === 1 && lastExistingId > 0) {
          openExistingPreview(lastExistingId)
          return
        }
        toast('所选视频均已归档，无需重复提交', 'info')
        return
      }
      const stay = archiveDraft.keepArchiving
      const createdCount = res.created
      clearArchiveDraft({ keepCreator: stay, keepContinueFlag: stay })
      emit('done', {
        id: createdCount === 1 ? firstCreatedId : 0,
        count: createdCount,
        stay,
      })
      if (stay) {
        await nextTick()
        urlInputEl.value?.focus()
      }
      return
    }

    archiveDraft.picked = failedIndexes
    const summaryErr = failureMessages[0] || '部分条目提交失败'
    if (res.created > 0) {
      emit('done', { id: 0, count: res.created, stay: true, partial: true })
      error.value = `已成功提交 ${res.created} 条，剩余 ${failedIndexes.length} 条失败（已为您保留勾选）：${summaryErr}`
      toast(`已提交 ${res.created} 条，${failedIndexes.length} 条失败`, 'error')
    } else {
      error.value = `归档提交失败：${summaryErr}`
      toast(error.value, 'error')
    }
  } catch (e) {
    error.value = friendlyError(e)
    toast(error.value, 'error')
  } finally {
    submittingUrl.value = false
  }
}
</script>

<template>
  <section
    v-if="props.active"
    class="grid min-w-0 gap-4"
    @dragover="onPageDragOver"
    @dragenter="onPageDragEnter"
    @dragleave="onPageDragLeave"
    @drop.prevent="onDrop"
  >
    <input
      ref="fileInput"
      type="file"
      accept="video/*,.mp4,.mkv,.mov,.webm,.flv,.m4v,.avi,.ts"
      class="hidden"
      @change="pickFile"
    >

    <!-- Header Row 1: Unified Eyebrow Back + Draft Clear -->
    <div class="flex flex-wrap items-center justify-between gap-2.5">
      <BackButton @click="onBack" />
      <Button
        v-if="hasArchiveDraft"
        type="button"
        variant="ghost"
        size="xs"
        class="-mr-2 text-muted-foreground hover:text-foreground"
        :disabled="previewing || submittingUrl"
        @click="onClearDraft"
      >
        <RotateCcw :size="13" />清空草稿
      </Button>
    </div>

    <!-- Header Row 2: Page Title + 2-Step Stepper -->
    <header class="flex flex-wrap items-center justify-between gap-3">
      <h1
        id="upload-title"
        class="m-0 text-[23px] leading-[1.2] font-semibold tracking-[-0.01em] text-foreground"
      >
        新建归档
      </h1>

      <nav aria-label="归档步骤" class="flex items-center gap-1.5 text-[13px]">
        <span
          v-if="archiveDraft.step === 1"
          aria-current="step"
          class="inline-flex h-7 items-center gap-1.5 rounded-full border border-brand/35 bg-brand-soft px-3 font-medium text-foreground"
        >
          <span class="grid size-4 place-items-center rounded-full bg-brand text-[11px] font-semibold text-white">1</span>
          选择来源
        </span>
        <button
          v-else
          type="button"
          :disabled="submittingUrl"
          class="inline-flex h-7 cursor-pointer items-center gap-1.5 rounded-full border border-border bg-card px-3 font-medium text-muted-foreground transition-colors outline-none hover:border-border-strong hover:text-foreground focus-visible:ring-[2px] focus-visible:ring-brand-soft disabled:opacity-45"
          @click="backToStep1"
        >
          <Check :size="13" class="text-ok" />
          <span>1. 选择来源</span>
        </button>

        <ChevronRight :size="14" class="text-muted-foreground/60" aria-hidden="true" />

        <span
          :aria-current="archiveDraft.step === 2 ? 'step' : undefined"
          class="inline-flex h-7 items-center gap-1.5 rounded-full border px-3"
          :class="archiveDraft.step === 2
            ? 'border-brand/35 bg-brand-soft font-medium text-foreground'
            : 'border-transparent text-muted-foreground'"
        >
          <span
            class="grid size-4 place-items-center rounded-full text-[11px]"
            :class="archiveDraft.step === 2
              ? 'bg-brand font-semibold text-white'
              : 'border border-border-strong'"
          >
            2
          </span>
          确认信息
        </span>
      </nav>
    </header>

    <AlertBanner v-if="error" tone="err">
      <span>{{ error }}</span>
      <Button type="button" variant="link" size="inline" @click="error = ''">
        <X :size="13" />关闭
      </Button>
    </AlertBanner>

    <!-- STEP 1: Choose Source (Equal-priority 2-Column Cards) -->
    <div
      v-if="archiveDraft.step === 1"
      class="grid grid-cols-2 items-stretch gap-4 max-[900px]:grid-cols-1"
      aria-labelledby="upload-title"
    >
      <!-- Left Entry: Platform URL -->
      <Card class="flex flex-col justify-between gap-4">
        <div class="grid gap-3.5">
          <header class="flex items-start gap-2.5">
            <span class="grid size-9 flex-none place-items-center rounded-[10px] border border-brand/25 bg-brand-soft text-brand">
              <Link2 :size="18" />
            </span>
            <div class="grid gap-0.5">
              <h2 class="m-0 text-[15px] font-semibold text-foreground">粘贴平台链接</h2>
              <p class="m-0 text-xs text-muted-foreground">自动识别单视频、多 P 选集或创作者主页，支持直接粘贴分享口令</p>
            </div>
          </header>

          <form class="flex items-center gap-2 max-[520px]:flex-col max-[520px]:items-stretch" @submit.prevent="runPreview()">
            <div class="relative min-w-0 flex-1">
              <Input
                ref="urlInputEl"
                v-model="archiveDraft.urlInput"
                type="text"
                :disabled="previewing"
                :placeholder="urlPlaceholder"
                aria-label="视频或创作者主页链接"
                class="h-10 pr-8 text-[13.5px]"
                @paste="onPasteUrl"
              />
              <button
                v-if="archiveDraft.urlInput && !previewing"
                type="button"
                aria-label="清空链接"
                title="清空链接"
                class="absolute top-1/2 right-1.5 grid size-6 -translate-y-1/2 cursor-pointer place-items-center rounded-[6px] border-0 bg-transparent text-muted-foreground transition-colors hover:bg-hover hover:text-foreground"
                @click="archiveDraft.urlInput = ''; urlInputEl?.focus()"
              >
                <X :size="14" />
              </button>
            </div>

            <div class="flex items-center gap-1.5">
              <Button type="submit" class="h-10 px-4 max-[520px]:flex-1" :disabled="previewing || !archiveDraft.urlInput.trim()">
                <LoaderCircle v-if="previewing" class="animate-spin" :size="15" />
                {{ previewing ? '解析中…' : '解析链接' }}
              </Button>
              <Button v-if="previewing" type="button" variant="outline" class="h-10" @click="cancelPreview">
                取消
              </Button>
            </div>
          </form>
        </div>

        <div class="grid gap-1.5 rounded-[10px] border border-border bg-surface-subtle px-3 py-2.5 text-xs text-muted-foreground">
          <div class="flex flex-wrap items-center gap-2">
            <Badge>Bilibili</Badge>
            <span>单视频 · 多 P 选集 · UP 主空间</span>
            <span class="text-border-strong">|</span>
            <Badge>YouTube</Badge>
            <span>单视频 · 频道最新列表</span>
          </div>
          <span>解析 B 站创作者空间列表需先在「管理 → 运行配置」中填写 SESSDATA。</span>
        </div>
      </Card>

      <!-- Right Entry: Local Video File -->
      <Card class="flex flex-col justify-between gap-3.5">
        <header class="flex items-start gap-2.5">
          <span class="grid size-9 flex-none place-items-center rounded-[10px] border border-brand/25 bg-brand-soft text-brand">
            <UploadCloud :size="18" />
          </span>
          <div class="grid gap-0.5">
            <h2 class="m-0 text-[15px] font-semibold text-foreground">本地视频文件</h2>
            <p class="m-0 text-xs text-muted-foreground">SHA-256 秒传去重 · 侧栏后台分片续传，上传期间可自由浏览检索</p>
          </div>
        </header>

        <div
          role="button"
          tabindex="0"
          aria-label="选择或拖放本地视频文件"
          class="flex min-h-[142px] flex-1 cursor-pointer flex-col items-center justify-center gap-2 rounded-[12px] border border-dashed px-4 py-5 text-center transition-colors outline-none focus-visible:ring-[3px] focus-visible:ring-brand-soft"
          :class="dragActive
            ? 'border-brand bg-brand-soft'
            : 'border-border-strong bg-surface-subtle hover:border-brand/55 hover:bg-secondary'"
          @click="fileInput?.click()"
          @keydown.enter.prevent="fileInput?.click()"
          @keydown.space.prevent="fileInput?.click()"
        >
          <span class="grid size-10 place-items-center rounded-full border border-brand/25 bg-card text-brand shadow-xs">
            <UploadCloud :size="20" />
          </span>
          <div class="grid gap-0.5">
            <strong class="text-[13.5px] font-semibold text-foreground">
              {{ dragActive ? '松开鼠标即可载入视频' : '点击选择视频，或直接拖放到页面任意位置' }}
            </strong>
            <span class="text-xs text-muted-foreground">支持 MP4 / MKV / MOV / WebM / FLV 等格式，单文件最大 32 GiB</span>
          </div>
        </div>
      </Card>
    </div>

    <!-- STEP 2: Confirm Details -->
    <form v-else class="grid min-w-0 gap-4" aria-labelledby="upload-title" @submit.prevent="submitStep2">
      <!-- 2A: Local File Confirmation -->
      <div
        v-if="archiveDraft.sourceKind === 'file' && archiveDraft.file"
        class="grid grid-cols-[minmax(280px,0.82fr)_minmax(0,1.18fr)] items-start gap-4 max-[880px]:grid-cols-1"
      >
        <Card class="grid content-start gap-3">
          <header class="flex items-center justify-between gap-2">
            <h2 class="m-0 text-[15px] font-semibold text-foreground">待上传文件</h2>
            <Button type="button" variant="outline" size="xs" @click="fileInput?.click()">更换文件</Button>
          </header>

          <div class="relative aspect-video w-full overflow-hidden rounded-[10px] border border-border bg-surface-subtle">
            <img
              v-if="archiveDraft.localCover"
              :src="archiveDraft.localCover"
              alt=""
              class="size-full object-cover"
            >
            <div v-else class="grid size-full place-items-center text-muted-foreground/55">
              <Film :size="32" />
            </div>
            <span
              v-if="archiveDraft.localDurationSec > 0"
              class="absolute right-2 bottom-2 rounded-[6px] bg-black/75 px-1.5 py-0.5 text-[11px] font-medium text-white tabular-nums"
            >
              {{ fmtSeconds(archiveDraft.localDurationSec) }}
            </span>
          </div>

          <div class="grid min-w-0 gap-1">
            <strong class="truncate text-[13.5px] font-semibold text-foreground" :title="archiveDraft.file.name">
              {{ archiveDraft.file.name }}
            </strong>
            <span class="text-xs text-muted-foreground">文件大小：{{ selectedSize }}</span>
            <span v-if="archiveDraft.resumeHint" class="text-xs text-warn">{{ archiveDraft.resumeHint }}</span>
          </div>

          <div class="flex items-center gap-1.5 rounded-[9px] border border-border bg-surface-subtle px-2.5 py-2 text-xs text-muted-foreground">
            <template v-if="archiveDraft.prehashState === 'hashing'">
              <LoaderCircle class="flex-none animate-spin text-brand" :size="13" />
              <span>正在预计算 SHA-256（{{ archiveDraft.prehashProgress }}%），无需等待可直接提交</span>
            </template>
            <template v-else-if="archiveDraft.prehashState === 'ready'">
              <Check class="flex-none text-ok" :size="14" />
              <span>SHA-256 摘要已就绪，提交后即时检测秒传</span>
            </template>
            <template v-else>
              <UploadCloud class="flex-none text-brand" :size="14" />
              <span>提交后将在左侧栏后台分片上传</span>
            </template>
          </div>
        </Card>

        <Card class="grid content-start gap-3.5">
          <header class="flex items-center justify-between gap-2">
            <h2 class="m-0 text-[15px] font-semibold text-foreground">确认归档信息</h2>
            <span class="text-xs text-muted-foreground">本地视频需指定归属创作者或分类</span>
          </header>

          <div class="grid gap-1.5 text-xs text-muted-foreground">
            <span class="font-medium text-foreground">归属创作者</span>
            <CreatorPicker
              ref="creatorPicker"
              v-model="archiveDraft.creatorId"
              create-label="＋ 新建创作者 / 自定义分类"
              auto-select-first
              :disabled="creatingCreator"
              placeholder="搜索创作者"
            />
          </div>

          <div
            v-if="!archiveDraft.creatorId"
            class="grid gap-2.5 rounded-[10px] border border-dashed border-border-strong bg-surface-subtle p-3"
          >
            <div class="flex flex-wrap items-center justify-between gap-2 text-xs">
              <span class="inline-flex items-center gap-1 font-medium text-foreground">
                <UserPlus :size="14" class="text-brand" />新建创作者 / 分类
              </span>
              <NativeSelect
                v-model="newCreatorKind"
                aria-label="创作者来源"
                class="h-7 w-auto min-w-[150px] text-xs"
                :disabled="creatingCreator"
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
                  :disabled="creatingCreator"
                  :placeholder="creatorUrlPlaceholder"
                />
              </label>
              <label class="grid gap-1 text-xs text-muted-foreground">
                <span>备注名称（可选，留空自动读取平台昵称）</span>
                <Input v-model="newName" :disabled="creatingCreator" placeholder="留空则使用平台昵称" />
              </label>
            </template>

            <template v-else-if="newCreatorKind === 'other'">
              <label class="grid gap-1 text-xs text-muted-foreground">
                <span>自定义分类 / 创作者名称</span>
                <Input v-model="newName" :disabled="creatingCreator" placeholder="例如 公开课录屏 / 团队分享" />
              </label>
            </template>

            <template v-else>
              <div class="grid grid-cols-2 gap-2 max-[560px]:grid-cols-1">
                <label class="grid gap-1 text-xs text-muted-foreground">
                  <span>创作者名称</span>
                  <Input v-model="newName" :disabled="creatingCreator" placeholder="例如 某UP主" />
                </label>
                <label class="grid gap-1 text-xs text-muted-foreground">
                  <span>平台 UID</span>
                  <Input v-model="newUID" :disabled="creatingCreator" placeholder="例如 163637592 / UC..." />
                </label>
              </div>
            </template>

            <div class="flex items-center justify-between gap-2">
              <span class="text-[11.5px] text-muted-foreground">创建后自动选中，平台身份不可变</span>
              <Button
                type="button"
                variant="outline"
                size="sm"
                :disabled="creatingCreator"
                @click="createCreatorNow"
              >
                {{ creatingCreator ? '创建中…' : '创建并选中' }}
              </Button>
            </div>
          </div>

          <label class="grid gap-1.5 text-xs text-muted-foreground">
            <span class="font-medium text-foreground">视频标题</span>
            <Input
              v-model="archiveDraft.title"
              placeholder="视频标题"
              @input="archiveDraft.titleEdited = true"
            />
          </label>

          <div v-if="!archiveDraft.sourceUrlExpanded && !archiveDraft.fileSourceUrl" class="pt-0.5">
            <Button
              type="button"
              variant="ghost"
              size="xs"
              class="-ml-2 text-muted-foreground hover:text-foreground"
              @click="archiveDraft.sourceUrlExpanded = true"
            >
              <Plus :size="13" />关联外部原片链接（可选）
            </Button>
          </div>
          <label v-else class="grid gap-1.5 text-xs text-muted-foreground">
            <span class="font-medium text-foreground">外部原片链接（可选）</span>
            <Input
              v-model="archiveDraft.fileSourceUrl"
              :placeholder="optionalSourcePlaceholder"
              @blur="archiveDraft.fileSourceUrl = (extractHttpUrl(archiveDraft.fileSourceUrl) ?? archiveDraft.fileSourceUrl).trim()"
            />
            <span>用于检索命中时间点一键跳转回源站视频；已下架原片链接同样支持离线登记。</span>
          </label>
        </Card>
      </div>

      <!-- 2B: Single URL Item Confirmation -->
      <div
        v-else-if="singleUrlItem"
        class="grid grid-cols-[minmax(280px,0.82fr)_minmax(0,1.18fr)] items-start gap-4 max-[880px]:grid-cols-1"
      >
        <Card class="grid content-start gap-3">
          <div class="relative aspect-video w-full overflow-hidden rounded-[10px] border border-border bg-surface-subtle">
            <img
              v-if="singleUrlItem.cover_url"
              :src="singleUrlItem.cover_url"
              alt=""
              referrerpolicy="no-referrer"
              class="size-full object-cover"
            >
            <div v-else class="grid size-full place-items-center text-muted-foreground/55">
              <Film :size="32" />
            </div>
            <span
              v-if="singleUrlItem.duration_sec > 0"
              class="absolute right-2 bottom-2 rounded-[6px] bg-black/75 px-1.5 py-0.5 text-[11px] font-medium text-white tabular-nums"
            >
              {{ fmtSeconds(singleUrlItem.duration_sec) }}
            </span>
          </div>

          <div class="flex flex-wrap items-center justify-between gap-2 text-xs text-muted-foreground">
            <Badge>{{ archiveDraft.previewPlatform }}</Badge>
            <a
              :href="singleUrlItem.source_url"
              target="_blank"
              rel="noreferrer"
              class="inline-flex items-center gap-1 text-brand hover:underline"
            >
              打开源链接<ExternalLink :size="12" />
            </a>
          </div>
        </Card>

        <Card class="grid content-start gap-4">
          <div class="grid gap-2">
            <span class="text-xs font-medium text-muted-foreground">归属创作者</span>
            <div class="flex flex-wrap items-center gap-2.5 rounded-[10px] border border-border bg-surface-subtle px-3 py-2.5">
              <span class="grid size-9 flex-none place-items-center overflow-hidden rounded-full border border-brand/25 bg-brand-soft text-xs font-semibold text-brand">
                <img
                  v-if="archiveDraft.previewCreator?.id && archiveDraft.previewCreator.avatar_hash"
                  :src="api.creatorAvatar(archiveDraft.previewCreator.id, archiveDraft.previewCreator.avatar_hash)"
                  alt=""
                  class="size-full object-cover"
                >
                <UserRound v-else :size="16" />
              </span>
              <div class="grid min-w-0 flex-1 gap-0.5">
                <div class="flex flex-wrap items-center gap-2">
                  <strong class="truncate text-[13.5px] font-semibold text-foreground">{{ resolvedCreatorName }}</strong>
                  <Badge v-if="archiveDraft.previewCreator?.id" variant="ok">已收录创作者</Badge>
                  <Badge v-else>入库时自动关联或创建</Badge>
                </div>
                <div class="flex flex-wrap items-center gap-2 text-xs text-muted-foreground">
                  <span v-if="resolvedCreatorUid">UID {{ resolvedCreatorUid }}</span>
                  <a
                    v-if="resolvedCreatorSpaceUrl"
                    :href="resolvedCreatorSpaceUrl"
                    target="_blank"
                    rel="noreferrer"
                    class="inline-flex items-center gap-0.5 text-brand hover:underline"
                  >
                    主页<ExternalLink :size="11" />
                  </a>
                </div>
              </div>
            </div>
          </div>

          <div class="grid gap-2">
            <span class="text-xs font-medium text-muted-foreground">待归档视频</span>
            <div class="grid gap-2 rounded-[10px] border border-border bg-card p-3">
              <strong class="text-[14.5px] leading-[1.4] font-semibold text-foreground wrap-anywhere">
                {{ singleUrlItem.title }}
                <span v-if="singleUrlItem.part_title" class="font-normal text-muted-foreground"> · {{ singleUrlItem.part_title }}</span>
              </strong>
              <div v-if="singleArchivedId" class="flex flex-wrap items-center justify-between gap-2 pt-1">
                <span class="inline-flex items-center gap-1.5 text-xs text-ok">
                  <Badge variant="ok">已归档</Badge>该视频已在归档库中，无需重复抓取
                </span>
                <Button type="button" variant="link" size="inline" class="text-xs" @click="openExistingPreview(singleArchivedId)">
                  查看已有归档 →
                </Button>
              </div>
              <span v-else class="text-xs text-muted-foreground">
                确认无误后可直接按 Enter 或点击下方「立即归档」，媒体拉取与转写将在后台任务队列执行。
              </span>
            </div>
          </div>
        </Card>
      </div>

      <!-- 2C: Multi-Part / Creator Space Batch Selection -->
      <div v-else class="grid min-w-0 gap-3.5">
        <Card class="flex flex-wrap items-center justify-between gap-3 py-3">
          <div class="flex min-w-0 items-center gap-2.5">
            <span class="grid size-9 flex-none place-items-center overflow-hidden rounded-full border border-brand/25 bg-brand-soft text-brand">
              <img
                v-if="archiveDraft.previewCreator?.id && archiveDraft.previewCreator.avatar_hash"
                :src="api.creatorAvatar(archiveDraft.previewCreator.id, archiveDraft.previewCreator.avatar_hash)"
                alt=""
                class="size-full object-cover"
              >
              <UserRound v-else :size="16" />
            </span>
            <div class="grid min-w-0 gap-0.5">
              <div class="flex flex-wrap items-center gap-2">
                <strong class="truncate text-[14px] font-semibold text-foreground">{{ resolvedCreatorName }}</strong>
                <Badge>{{ archiveDraft.previewPlatform }}</Badge>
                <Badge v-if="archiveDraft.previewCreator?.id" variant="ok">已收录创作者</Badge>
                <Badge v-else>入库时自动关联或创建</Badge>
              </div>
              <span class="text-xs text-muted-foreground">
                共解析出 {{ archiveDraft.previewItems.length }} 条候选视频，其中 {{ selectablePreviewIndexes.length }} 条未归档
              </span>
            </div>
          </div>
        </Card>

        <Card class="grid min-w-0 gap-3">
          <div class="flex flex-wrap items-center justify-between gap-2.5">
            <div class="relative min-w-[220px] flex-1 max-w-[380px] max-[640px]:max-w-full">
              <SearchIcon :size="14" class="pointer-events-none absolute top-1/2 left-2.5 -translate-y-1/2 text-muted-foreground" />
              <Input
                v-model="archiveDraft.filterQuery"
                type="text"
                placeholder="按标题或分 P 名称过滤…"
                aria-label="过滤候选条目"
                class="h-8 rounded-[8px] pr-7 pl-8 text-xs"
                @keydown.enter.prevent
              />
              <button
                v-if="archiveDraft.filterQuery"
                type="button"
                aria-label="清空过滤词"
                title="清空过滤词"
                class="absolute top-1/2 right-1 grid size-5 -translate-y-1/2 cursor-pointer place-items-center rounded-[5px] border-0 bg-transparent text-muted-foreground transition-colors hover:bg-hover hover:text-foreground"
                @click="archiveDraft.filterQuery = ''"
              >
                <X :size="12" />
              </button>
            </div>

            <div class="flex flex-wrap items-center gap-2.5 text-xs">
              <span class="text-muted-foreground tabular-nums">
                已选 <strong class="font-semibold text-foreground">{{ archiveDraft.picked.length }}</strong> / {{ selectablePreviewIndexes.length }} 条可归档
              </span>
              <Button
                v-if="filteredSelectableIndexes.length"
                type="button"
                variant="outline"
                size="xs"
                :disabled="submittingUrl"
                @click="toggleFilteredAll"
              >
                {{ allFilteredSelectablePicked ? '取消全选' : (archiveDraft.filterQuery.trim() ? '全选筛选结果' : '全选未归档') }}
              </Button>
            </div>
          </div>

          <ul
            v-if="filteredPreviewRows.length"
            class="m-0 grid grid-cols-2 list-none gap-2 p-0 max-[960px]:grid-cols-1"
          >
            <li
              v-for="{ item, index } in filteredPreviewRows"
              :key="item.source_key || item.source_url"
              class="rounded-[10px] border px-3 py-2.5 transition-colors"
              :class="item.archived_video_id
                ? 'border-border bg-surface-subtle opacity-75'
                : archiveDraft.picked.includes(index)
                  ? 'border-brand/55 bg-brand/8'
                  : 'border-border bg-surface-empty hover:border-border-strong'"
            >
              <label
                class="flex min-w-0 items-center gap-2.5 text-[13px] text-foreground"
                :class="item.archived_video_id ? 'cursor-default' : 'cursor-pointer'"
              >
                <Checkbox
                  :model-value="archiveDraft.picked.includes(index)"
                  :disabled="submittingUrl || Boolean(item.archived_video_id)"
                  @update:model-value="togglePick(index)"
                />
                <img
                  v-if="item.cover_url"
                  :src="item.cover_url"
                  alt=""
                  loading="lazy"
                  referrerpolicy="no-referrer"
                  class="h-10 w-16 flex-none rounded-[6px] border border-border object-cover"
                >
                <div class="grid min-w-0 flex-1 gap-0.5">
                  <span class="truncate font-medium" :title="item.part_title ? item.title + ' · ' + item.part_title : item.title">
                    {{ item.part_title || item.title }}
                  </span>
                  <span v-if="item.part_title" class="truncate text-[11.5px] text-muted-foreground">{{ item.title }}</span>
                </div>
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
          <p v-else class="m-0 py-4 text-center text-xs text-muted-foreground">
            没有匹配「{{ archiveDraft.filterQuery }}」的候选条目
          </p>
        </Card>
      </div>

      <!-- Unified Step 2 Bottom Bar -->
      <div class="flex flex-wrap items-center justify-between gap-3 rounded-[13px] border border-border bg-card px-4 py-3">
        <Button type="button" variant="outline" :disabled="submittingUrl" @click="backToStep1">
          <ArrowLeft :size="15" />重选来源
        </Button>

        <div class="flex flex-wrap items-center gap-3.5 max-[560px]:w-full max-[560px]:justify-between">
          <label class="inline-flex cursor-pointer items-center gap-2 text-[13px] text-muted-foreground select-none hover:text-foreground">
            <Checkbox
              :model-value="archiveDraft.keepArchiving"
              :disabled="submittingUrl"
              @update:model-value="(v) => (archiveDraft.keepArchiving = Boolean(v))"
            />
            <span>继续归档</span>
          </label>

          <div class="flex items-center gap-2">
            <template v-if="singleArchivedId">
              <Button type="button" variant="outline" @click="openExistingPreview(singleArchivedId)">
                查看已有归档
              </Button>
              <Button type="submit" disabled>该视频已归档</Button>
            </template>
            <Button
              v-else-if="archiveDraft.sourceKind === 'file'"
              type="submit"
              :disabled="creatingCreator"
            >
              开始上传
            </Button>
            <Button
              v-else
              type="submit"
              :disabled="submittingUrl || archiveDraft.picked.length === 0"
            >
              <LoaderCircle v-if="submittingUrl" class="animate-spin" :size="15" />
              {{ submittingUrl ? '正在提交…' : '立即归档（' + archiveDraft.picked.length + '）' }}
            </Button>
          </div>
        </div>
      </div>
    </form>
  </section>
</template>
