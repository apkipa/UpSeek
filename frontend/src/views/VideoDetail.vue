<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch, type Component } from 'vue'
import {
  RefreshCw,
  Copy,
  Sparkles,
  Search as SearchIcon,
  Ban,
  RotateCcw,
  Wand2,
  Trash2,
  X,
  LoaderCircle,
  Captions,
  AudioLines,
  ScanSearch,
  Gauge,
  ExternalLink,
  Clock3,
  CalendarDays,
  Film,
  Play,
  UserRound,
  List,
  TriangleAlert,
  ImagePlus,
  Crop,
  LayoutGrid,
} from '@lucide/vue'
import { api, fmtSeconds, type Snapshot, type SubtitleHit, type TaskRow, type Video, type VisualHit } from '../api'
import AlertBanner from '../components/AlertBanner.vue'
import BackButton from '../components/BackButton.vue'
import EmptyState from '../components/EmptyState.vue'
import ImageCropDialog, { type CropBox } from '../components/ImageCropDialog.vue'
import SegmentedBar from '../components/SegmentedBar.vue'
import SegmentedItem from '../components/SegmentedItem.vue'
import VideoCover from '../components/VideoCover.vue'
import VideoRedoDialog from '../components/VideoRedoDialog.vue'
import VideoTimelineScrubber from '../components/VideoTimelineScrubber.vue'
import VisualHitsDrawer from '../components/VisualHitsDrawer.vue'
import VisualTimelineBar from '../components/VisualTimelineBar.vue'
import { Badge } from '../components/ui/badge'
import { Button } from '../components/ui/button'
import { Card } from '../components/ui/card'
import { Input } from '../components/ui/input'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '../components/ui/select'
import { Skeleton } from '../components/ui/skeleton'
import { fmtDay } from '../dates'
import { friendlyError } from '../errors'
import { toast } from '../toast'
import { confirmDialog } from '../dialog'
import { isHttpUrl } from '../lib/utils'
import {
  highlightParts,
  ingestModeIcon,
  ingestModeText,
  taskStatusLabel,
  taskStatusVariant,
  taskTypeLabel,
  type HighlightParts,
} from '../videoMeta'
import { scoreRangeFromHits } from '../visualHeatmap'

const TASK_STAGE_ORDER: Record<string, number> = {
  FETCH: 1,
  DEMUX: 2,
  ASR: 3,
  SPRITE: 4,
  VISUAL: 5,
  SUMMARY: 6,
}
const MAX_IMAGE_BYTES = 10 * 1024 * 1024

const props = defineProps<{ id: number; role?: string }>()
const emit = defineEmits<{ back: []; deleted: []; openCreator: [id: number] }>()

const video = ref<Video | null>(null)
const snapshot = ref<Snapshot | null>(null)
const summary = ref<{ overall_summary: string; chapters: { start_sec: number; end_sec: number; title: string; summary: string; jump_url?: string }[] } | null>(null)
const stale = ref(false)
const initialLoading = ref(true)
const error = ref('')
const busy = ref(false)
const searching = ref(false)
const query = ref('')
const fileInput = ref<HTMLInputElement | null>(null)
const cropDialogOpen = ref(false)
const imageData = ref('')
const imageName = ref('')
const cropBox = ref<CropBox | null>(null)
const croppedDataUrl = ref('')
const activeImagePayload = computed(() => croppedDataUrl.value || imageData.value)
type RenderedSubtitleHit = SubtitleHit & { hl: HighlightParts }
const hits = ref<RenderedSubtitleHit[]>([])
const visualHits = ref<VisualHit[]>([])
const searchedVisual = ref(false)
const visualDrawerOpen = ref(false)
const inVideoScoreRange = computed(() => scoreRangeFromHits(visualHits.value))
const inVideoTrack = ref<'all' | 'cc' | 'asr'>('all')
const inVideoMode = ref<'subtitle' | 'visual'>('subtitle')
const redoDialogOpen = ref(false)
const redoInitialTarget = ref<string | undefined>(undefined)
const searched = ref(false)
const isAdmin = computed(() => props.role === 'ADMIN')
const canWrite = computed(() => props.role === 'MEMBER' || props.role === 'ADMIN')
const sseState = ref<'connecting' | 'live' | 'retrying' | 'closed'>('connecting')
const retryCount = ref(0)

let source: EventSource | null = null
let disposed = false
let retryTimer: number | undefined
let fallbackTimer: number | undefined

// A blocked EventSource never recovers by itself. Poll the REST snapshot while
// the stream is down so task progress and control buttons keep working.
function startFallbackPolling() {
  if (fallbackTimer !== undefined) return
  fallbackTimer = window.setInterval(() => {
    if (!disposed && sseState.value !== 'live') void refreshSnapshotFromREST()
  }, 5000)
}

function stopFallbackPolling() {
  if (fallbackTimer !== undefined) {
    window.clearInterval(fallbackTimer)
    fallbackTimer = undefined
  }
}

function openSource() {
  if (disposed) return
  if (retryTimer) {
    window.clearTimeout(retryTimer)
    retryTimer = undefined
  }
  source?.close()
  sseState.value = 'connecting'
  const es = new EventSource('/api/v1/videos/' + props.id + '/events')
  source = es
  es.onopen = () => {
    sseState.value = 'live'
    retryCount.value = 0
    stopFallbackPolling()
  }
  es.onerror = () => {
    if (disposed || source !== es) return
    es.close()
    source = null
    sseState.value = 'retrying'
    retryCount.value++
    if (retryCount.value > 8) {
      sseState.value = 'closed'
      // Control buttons no longer receive snapshots, so fall back to the REST
      // task list and keep polling instead of freezing the page.
      void refreshSnapshotFromREST()
      startFallbackPolling()
      return
    }
    retryTimer = window.setTimeout(() => {
      if (!disposed) openSource()
    }, Math.min(15000, 2000 * retryCount.value))
  }
  es.addEventListener('snapshot', (ev) => {
    // One malformed frame must not throw out of the event handler and take the
    // fallback path down with it; the next valid snapshot can still land.
    try {
      snapshot.value = JSON.parse((ev as MessageEvent).data) as Snapshot
    } catch {
      return
    }
    sseState.value = 'live'
  })
}

function closeSource() {
  if (retryTimer) {
    window.clearTimeout(retryTimer)
    retryTimer = undefined
  }
  stopFallbackPolling()
  source?.close()
  source = null
}

function reconnect() {
  // A manual retry is a fresh attempt: without this the counter stays above the
  // give-up threshold and the next transient error closes the stream again.
  retryCount.value = 0
  openSource()
}

onMounted(async () => {
  const id = props.id
  await loadAll()
  if (id === props.id) openSource()
})

onUnmounted(() => {
  disposed = true
  closeSource()
  sseState.value = 'closed'
})

// The shell reuses this component when a #video link changes; reset state and
// move the SSE subscription instead of keeping the previous item on screen.
watch(
  () => props.id,
  async () => {
    const id = props.id
    closeSource()
    video.value = null
    snapshot.value = null
    summary.value = null
    stale.value = false
    initialLoading.value = true
    hits.value = []
    visualHits.value = []
    searched.value = false
    searchedVisual.value = false
    visualDrawerOpen.value = false
    error.value = ''
    // These are per-video controls, not shell state. A previous video's
    // pending summary or retrieval mode must not make the new one look busy or
    // keep a query the user never ran here.
    summaryRequested.value = false
    busy.value = false
    searching.value = false
    query.value = ''
    clearImageStateOnly()
    cropDialogOpen.value = false
    inVideoTrack.value = 'all'
    inVideoMode.value = 'subtitle'
    redoDialogOpen.value = false
    redoInitialTarget.value = undefined
    await loadAll()
    if (!disposed && id === props.id) openSource()
  },
)

const tagList = computed(() => video.value?.tags ?? [])

function applySnapshotToVideo(snap: Snapshot) {
  const v = video.value
  if (!v || v.id !== snap.video_item_id) return
  v.duration_sec = snap.duration_sec
  if (snap.has_video !== undefined) v.has_video = snap.has_video
  v.cover_url = snap.cover_url
  v.sprite_url = snap.sprite_url
  v.media_status = snap.media_status
  v.cc_status = snap.cc_status
  v.asr_status = snap.asr_status
  v.sprite_status = snap.sprite_status
  v.visual_status = snap.visual_status
  v.visual_state = snap.visual_state
  v.visual_model = snap.visual_model
  v.summary_status = snap.summary_status
  v.norm_version = snap.norm_version
}

watch(
  () => snapshot.value,
  (snap) => {
    if (snap) applySnapshotToVideo(snap)
  },
)

watch(
  () => {
    const snap = snapshot.value
    if (!snap) return ''
    const sumTask = snap.tasks.find((t) => t.type === 'SUMMARY')
    return `${snap.summary_status}:${sumTask?.id ?? 0}:${sumTask?.status ?? ''}`
  },
  async (next, prev) => {
    if (!next || next === prev) return
    const snap = snapshot.value
    if (!snap) return
    if (
      (prev === '' && snap.summary_status === 'READY' && !summary.value) ||
      (prev !== '' && (snap.summary_status === 'READY' || summary.value !== null))
    ) {
      await loadSummary()
    }
  },
)

async function loadFallbackSnapshot(v: Video) {
  try {
    const snap = await api.snapshot(v.id)
    if (v.id !== props.id || snapshot.value) return
    snapshot.value = snap
  } catch {
    // The versions alone still enable the summary entry; tasks are optional.
  }
}

async function refreshSnapshotFromREST() {
  const id = props.id
  try {
    const [v, snap] = await Promise.all([api.video(id), api.snapshot(id)])
    if (id !== props.id || sseState.value === 'live') return
    video.value = v
    snapshot.value = snap
  } catch {
    // Keep the last known snapshot; the reconnect button remains available.
  }
}

async function loadAll() {
  const id = props.id
  initialLoading.value = true
  try {
    const v = await api.video(id)
    if (id !== props.id) return
    video.value = v
    // SSE is the live source, but it can be blocked by a proxy. Seed the same
    // shape from REST so write controls do not depend on the stream.
    await Promise.all([loadFallbackSnapshot(v), loadSummary(id)])
  } catch (e) {
    if (id === props.id) error.value = friendlyError(e)
  } finally {
    if (id === props.id) initialLoading.value = false
  }
}

async function loadSummary(id = props.id) {
  try {
    const res = await api.summary(id)
    if (id !== props.id) return
    summary.value = res.available ? (res.summary ?? null) : null
    stale.value = Boolean(res.stale)
  } catch (e) {
    if (id === props.id) error.value = friendlyError(e)
  }
}

const orderedTasks = computed<TaskRow[]>(() => {
  const list = [...(snapshot.value?.tasks ?? [])]
  return list.sort((a, b) => {
    const oa = TASK_STAGE_ORDER[a.type] ?? 99
    const ob = TASK_STAGE_ORDER[b.type] ?? 99
    if (oa !== ob) return oa - ob
    return a.type.localeCompare(b.type)
  })
})

const summaryTask = computed<TaskRow | undefined>(() =>
  (snapshot.value?.tasks ?? []).find((t) => t.type === 'SUMMARY'),
)

const failedTasks = computed(() => orderedTasks.value.filter((t) => t.status === 'FAILED'))
const activeTasks = computed(() =>
  orderedTasks.value.some((t) => t.status === 'WAITING' || t.status === 'PENDING' || t.status === 'RUNNING'),
)

// The 202 response only creates the task; keep the generate entry disabled until
// the new summary lands or the task reaches a terminal failure.
const summaryRequested = ref(false)
const summaryInFlight = computed(() =>
  summaryRequested.value ||
  (snapshot.value?.tasks ?? []).some(
    (t) => t.type === 'SUMMARY' && (t.status === 'WAITING' || t.status === 'PENDING' || t.status === 'RUNNING'),
  ),
)

const summaryProgressPct = computed(() => {
  const t = summaryTask.value
  if (!t || t.status !== 'RUNNING') return 0
  return Math.max(0, Math.min(100, t.progress ?? 0))
})

const summaryProgressLabel = computed(() => {
  const t = summaryTask.value
  if (!t) return '正在提交导读任务…'
  if (t.status === 'RUNNING') {
    return t.progress_text?.trim() || '正在生成全文摘要与章节时间轴…'
  }
  if (t.status === 'WAITING') return '等待前置阶段完成…'
  return '已进入队列，等待工作节点执行…'
})

watch(
  () => snapshot.value,
  (snap) => {
    if (!summaryRequested.value || !snap) return
    const task = snap.tasks.find((t) => t.type === 'SUMMARY')
    if (
      task?.status === 'DONE' ||
      task?.status === 'FAILED' ||
      task?.status === 'CANCELLED' ||
      (!task && snap.summary_status === 'READY')
    ) {
      summaryRequested.value = false
    }
  },
)

const sseDegraded = computed(() => sseState.value === 'retrying' || sseState.value === 'closed')
const sseLabel = computed(() =>
  sseState.value === 'retrying' ? '连接中断，正在重连' : '实时连接已停止',
)

async function retryFailed() {
  const snap = snapshot.value
  const groups = snap?.failed_groups?.length
    ? snap.failed_groups
    : [snap?.failed_group_id || snap?.group_id].filter((g): g is number => Boolean(g))
  if (!groups.length) return
  busy.value = true
  error.value = ''
  let done = 0
  let lastError = ''
  for (const group of groups) {
    try {
      await api.retryTask(group)
      done++
    } catch (e) {
      lastError = friendlyError(e)
    }
  }
  if (lastError) {
    error.value = done ? `已重试 ${done} 组，仍有失败：${lastError}` : lastError
    toast(error.value, 'error')
  } else {
    toast('已重新排队 ' + done + ' 个任务组', 'ok')
  }
  busy.value = false
  void reloadSnapshot()
}

function openRedoDialog(target?: string) {
  redoInitialTarget.value = target
  redoDialogOpen.value = true
}

async function submitRedo(target: string) {
  busy.value = true
  error.value = ''
  try {
    const res = await api.redoVideo(props.id, target)
    redoDialogOpen.value = false
    if (res.reindexed) {
      toast('台词索引已同步重建', 'ok')
    } else {
      toast(`已创建重做任务组 #${res.group_id}（${Object.keys(res.tasks ?? {}).length} 个任务）`, 'ok')
    }
  } catch (e) {
    error.value = friendlyError(e)
    toast(error.value, 'error')
  } finally {
    busy.value = false
    void reloadSnapshot()
  }
}

async function removeVideo() {
  const confirmed = await confirmDialog({
    title: '删除归档',
    message: '删除这个归档？会同时清理字幕索引、画面向量和对象存储。',
    confirmText: '删除归档',
    danger: true,
  })
  if (!confirmed) return
  busy.value = true
  error.value = ''
  try {
    await api.deleteVideo(props.id)
    toast('归档已删除', 'ok')
    emit('deleted')
    emit('back')
  } catch (e) {
    error.value = friendlyError(e)
    toast(error.value, 'error')
  } finally {
    busy.value = false
  }
}

async function regenerate() {
  if (summaryInFlight.value) return
  const id = props.id
  busy.value = true
  summaryRequested.value = true
  try {
    const res = await api.triggerSummary(id)
    if (id !== props.id) return
    toast('已创建 AI 导读任务 #' + res.task_id, 'ok')
    await reloadSnapshot()
  } catch (e) {
    if (id !== props.id) return
    summaryRequested.value = false
    error.value = friendlyError(e)
    toast(error.value, 'error')
  } finally {
    if (id === props.id) busy.value = false
  }
}

async function cancelRunning() {
  const group = snapshot.value?.group_id
  if (!group) return
  const confirmed = await confirmDialog({
    title: '取消任务组',
    message: '取消当前任务组？正在运行的阶段会收到取消标记，已完成的产物保留。',
    confirmText: '取消任务',
    danger: true,
  })
  if (!confirmed) return
  busy.value = true
  try {
    const res = await api.cancelTask(group)
    toast('已取消 ' + res.cancelled + ' 个任务', 'ok')
    await reloadSnapshot()
  } catch (e) {
    toast(friendlyError(e), 'error')
  } finally {
    busy.value = false
  }
}

async function reloadSnapshot() {
  // Always refresh both video and snapshot after an explicit write action so
  // buttons and task badges update immediately even if the SSE stream lags.
  const id = props.id
  try {
    const [v, snap] = await Promise.all([api.video(id), api.snapshot(id)])
    if (id !== props.id) return
    video.value = v
    snapshot.value = snap
  } catch {
    // best effort
  }
}

async function copyLink() {
  try {
    await navigator.clipboard.writeText(window.location.href)
    toast('链接已复制', 'ok')
  } catch {
    toast('复制失败，请从地址栏复制', 'error')
  }
}

// The two retrieval tracks open independently once their own artifacts settle.
const subtitleReady = computed(() => Boolean(snapshot.value?.tracks?.subtitle))
const visualReady = computed(() => Boolean(snapshot.value?.tracks?.visual))
const summaryMaterialReady = computed(
  () =>
    snapshot.value?.cc_status === 'READY' ||
    snapshot.value?.asr_status === 'READY' ||
    snapshot.value?.sprite_status === 'READY',
)
const canSearchInVideo = computed(() => subtitleReady.value || visualReady.value)

const effectiveSearchMode = computed<'subtitle' | 'visual'>(() => {
  if (inVideoMode.value === 'visual' && visualReady.value) return 'visual'
  if (inVideoMode.value === 'subtitle' && subtitleReady.value) return 'subtitle'
  if (subtitleReady.value) return 'subtitle'
  if (visualReady.value) return 'visual'
  return 'subtitle'
})

const inVideoPlaceholder = computed(() => {
  if (!canSearchInVideo.value) {
    return '索引构建完成后可在此检索本视频台词或画面'
  }
  if (imageData.value) {
    return '可补充画面描述文本（可选），按回车检索画面帧'
  }
  if (effectiveSearchMode.value === 'visual') {
    return '描述想定位的画面内容，或点击右侧图标 / 按 Ctrl+V 粘贴截图搜帧…'
  }
  return visualReady.value
    ? '搜索本视频台词、关键词或报错码；支持 Ctrl+V 粘贴截图搜画面帧…'
    : '搜索本视频台词、关键词或报错码…'
})

const canSubmitSearch = computed(() => {
  if (!canSearchInVideo.value || searching.value) return false
  if (effectiveSearchMode.value === 'visual') {
    return Boolean(query.value.trim() || activeImagePayload.value)
  }
  return Boolean(query.value.trim())
})

function clearImageStateOnly() {
  imageData.value = ''
  imageName.value = ''
  cropBox.value = null
  croppedDataUrl.value = ''
}

function clearImage() {
  clearImageStateOnly()
  visualDrawerOpen.value = false
  if (effectiveSearchMode.value === 'visual' && query.value.trim()) {
    void searchInsideVisual()
  } else {
    visualHits.value = []
    searchedVisual.value = false
  }
}

function pickImage() {
  fileInput.value?.click()
}

function readImage(file: File): Promise<void> {
  if (file.size > MAX_IMAGE_BYTES) return Promise.reject(new Error('图片不能超过 10 MB'))
  return new Promise<void>((resolve, reject) => {
    const reader = new FileReader()
    reader.onload = () => {
      imageData.value = String(reader.result ?? '')
      imageName.value = file.name || '粘贴的截图'
      cropBox.value = null
      croppedDataUrl.value = ''
      resolve()
    }
    reader.onerror = () => reject(reader.error)
    reader.readAsDataURL(file)
  })
}

async function attachImageFile(file: File) {
  if (!visualReady.value) {
    toast('画面索引尚未就绪，暂无法以图搜帧', 'error')
    return
  }
  error.value = ''
  try {
    await readImage(file)
    inVideoMode.value = 'visual'
    hits.value = []
    searched.value = false
    await searchInsideVisual()
  } catch (e) {
    error.value = e instanceof Error ? e.message : '图片读取失败'
  }
}

async function onFileChange(event: Event) {
  const input = event.target as HTMLInputElement
  const file = input.files?.[0]
  if (file) await attachImageFile(file)
  input.value = ''
}

async function onPaste(event: ClipboardEvent) {
  const item = Array.from(event.clipboardData?.items ?? []).find((i) => i.type.startsWith('image/'))
  const file = item?.getAsFile()
  if (!file) return
  event.preventDefault()
  await attachImageFile(file)
}

function onApplyCrop(payload: { box: CropBox | null; croppedDataUrl: string }) {
  cropBox.value = payload.box
  croppedDataUrl.value = payload.croppedDataUrl
  cropDialogOpen.value = false
  inVideoMode.value = 'visual'
  void searchInsideVisual()
}

function switchSearchMode(next: 'subtitle' | 'visual') {
  if (inVideoMode.value === next) return
  inVideoMode.value = next
  if (next === 'subtitle') clearImageStateOnly()
  hits.value = []
  visualHits.value = []
  searched.value = false
  searchedVisual.value = false
  visualDrawerOpen.value = false
}

async function runInVideoSearch() {
  if (!canSubmitSearch.value) return
  if (effectiveSearchMode.value === 'visual') {
    await searchInsideVisual()
  } else {
    await searchInside()
  }
}

async function searchInside() {
  if (!query.value.trim()) return
  const id = props.id
  searching.value = true
  // A previous failure must not sit above a successful new result.
  error.value = ''
  try {
    const res = await api.searchSubtitle(query.value, 1, {
      video_item_id: id,
      track: inVideoTrack.value === 'all' ? undefined : inVideoTrack.value,
    })
    if (id !== props.id) return
    hits.value = res.items.flatMap((v) => v.hits.map((h) => ({ ...h, hl: highlightParts(h) })))
    visualHits.value = []
    searched.value = true
    searchedVisual.value = false
  } catch (e) {
    if (id !== props.id) return
    // A failed query must not leave the previous query's hits on screen as if
    // they were its result.
    hits.value = []
    visualHits.value = []
    searched.value = false
    searchedVisual.value = false
    error.value = friendlyError(e)
  } finally {
    if (id === props.id) searching.value = false
  }
}

async function searchInsideVisual() {
  const trimmed = query.value.trim()
  const img = activeImagePayload.value
  if (!trimmed && !img) return
  const id = props.id
  searching.value = true
  error.value = ''
  try {
    const res = await api.searchVisual({
      text: trimmed || undefined,
      image: img || undefined,
      filters: { video_item_id: id },
      page: 1,
    })
    if (id !== props.id) return
    visualHits.value = res.items.flatMap((v) => v.hits)
    hits.value = []
    searchedVisual.value = true
    searched.value = false
  } catch (e) {
    if (id !== props.id) return
    hits.value = []
    visualHits.value = []
    searched.value = false
    searchedVisual.value = false
    error.value = friendlyError(e)
  } finally {
    if (id === props.id) searching.value = false
  }
}

function clearInVideoSearch() {
  query.value = ''
  clearImageStateOnly()
  hits.value = []
  visualHits.value = []
  searched.value = false
  searchedVisual.value = false
  visualDrawerOpen.value = false
}

function taskIcon(type: string, status: string): Component {
  if (status === 'RUNNING') return LoaderCircle
  switch (type) {
    case 'FETCH':
    case 'DEMUX':
      return Film
    case 'ASR':
      return AudioLines
    case 'SPRITE':
      return LayoutGrid
    case 'VISUAL':
      return ScanSearch
    case 'SUMMARY':
      return Sparkles
    default:
      return Play
  }
}

function taskTooltip(t: TaskRow): string {
  if (t.status === 'RUNNING' && t.progress_text) return t.progress_text
  if (t.status === 'FAILED' && t.error_msg) return t.error_msg
  return ''
}

function jump(url: string | undefined) {
  if (url) window.open(url, '_blank', 'noopener,noreferrer')
}
</script>

<template>
  <section class="grid min-w-0 gap-4" @paste="onPaste">
    <!-- Top bar: quiet when SSE is healthy; surface reconnect only when degraded -->
    <div class="flex flex-wrap items-center gap-2">
      <BackButton @click="emit('back')" />
      <template v-if="sseDegraded">
        <span
          role="status"
          class="inline-flex h-7 items-center gap-1.5 rounded-full border border-warn/25 bg-warn/8 px-2.5 text-xs text-warn"
        >
          <i class="size-1.5 rounded-full bg-warn" />
          {{ sseLabel }}
        </span>
        <Button
          type="button"
          variant="ghost"
          size="xs"
          class="text-muted-foreground hover:text-foreground"
          @click="reconnect"
        >
          <RefreshCw :size="13" />立即重连
        </Button>
      </template>

      <div class="-mr-2 ml-auto flex flex-wrap items-center gap-1">
        <Button
          type="button"
          variant="ghost"
          size="xs"
          class="text-muted-foreground hover:text-foreground"
          @click="copyLink"
        >
          <Copy :size="13" />复制链接
        </Button>
        <Button
          v-if="canWrite && video"
          type="button"
          variant="ghost"
          size="xs"
          class="text-muted-foreground hover:text-foreground"
          :disabled="busy"
          @click="openRedoDialog()"
        >
          <Wand2 :size="13" />重做
        </Button>
        <Button
          v-if="isAdmin && video"
          type="button"
          variant="ghost"
          size="xs"
          class="text-muted-foreground hover:bg-err/10 hover:text-err"
          :disabled="busy || activeTasks"
          :title="activeTasks ? '存在运行中任务，暂不可删除' : '删除归档'"
          @click="removeVideo"
        >
          <Trash2 :size="13" />删除
        </Button>
      </div>
    </div>

    <AlertBanner v-if="error" tone="err">
      <span>{{ error }}</span>
      <Button type="button" variant="link" size="inline" @click="error = ''"><X :size="13" />关闭</Button>
    </AlertBanner>

    <div v-if="initialLoading && !video && !error" class="grid gap-4" aria-busy="true">
      <Skeleton class="h-[184px] rounded-[14px]" />
      <Skeleton class="h-[116px] rounded-[14px]" />
      <Skeleton class="h-[116px] rounded-[14px]" />
    </div>

    <template v-else-if="video">
      <!-- Hero media card: continuous left column next to 16:9 cover with zero dead vertical whitespace -->
      <Card class="relative p-5 max-[640px]:p-4">
        <div
          aria-hidden="true"
          class="pointer-events-none absolute inset-0 overflow-hidden rounded-[inherit] after:absolute after:-top-[120px] after:-right-20 after:size-80 after:bg-[radial-gradient(circle,rgba(124,150,255,.10),transparent_68%)] after:content-['']"
        />
        <div class="relative z-10 grid grid-cols-[minmax(0,1fr)_248px] items-start gap-5 max-[760px]:grid-cols-1 max-[760px]:gap-3.5">
          <div class="grid min-w-0 content-start gap-2.5">
            <div class="grid gap-1">
              <h1 class="m-0 text-[21px] leading-[1.32] font-semibold tracking-[-0.01em] text-foreground wrap-anywhere max-[640px]:text-[18px]">
                {{ video.title }}
              </h1>
              <p
                v-if="video.part_title && video.part_title !== video.title"
                class="m-0 text-xs text-muted-foreground"
              >
                分P · {{ video.part_title }}
              </p>
            </div>

            <div class="flex flex-wrap items-center gap-x-3.5 gap-y-1 text-xs text-muted-foreground">
              <span class="inline-flex items-center gap-1">
                <UserRound :size="13" />
                <button
                  type="button"
                  class="font-medium text-brand hover:underline"
                  @click="emit('openCreator', video.creator_id)"
                >
                  {{ video.creator_name }}
                </button>
                <a
                  v-if="isHttpUrl(video.creator_space_url)"
                  :href="video.creator_space_url"
                  target="_blank"
                  rel="noreferrer"
                  class="inline-flex items-center text-muted-foreground hover:text-brand"
                  aria-label="打开创作者平台主页"
                  title="打开创作者平台主页"
                >
                  <ExternalLink :size="12" />
                </a>
              </span>
              <span class="inline-flex items-center gap-1 tabular-nums"><Clock3 :size="13" />{{ fmtSeconds(video.duration_sec) }}</span>
              <span class="inline-flex items-center gap-1">
                <component :is="ingestModeIcon(video.ingest_mode)" :size="13" />
                {{ ingestModeText(video.ingest_mode) }}
              </span>
              <span v-if="video.pub_time" class="inline-flex items-center gap-1 tabular-nums"><CalendarDays :size="13" />{{ fmtDay(video.pub_time) }}</span>
              <a
                v-if="isHttpUrl(video.source_url)"
                :href="video.source_url"
                target="_blank"
                rel="noreferrer"
                class="inline-flex items-center gap-1 text-brand hover:underline"
              >
                <ExternalLink :size="13" />原片
              </a>
            </div>

            <div
              v-if="video.cc_status === 'READY' || orderedTasks.length || (canWrite && (activeTasks || failedTasks.length))"
              class="flex flex-wrap items-center gap-1.5 pt-0.5"
              aria-label="任务状态"
            >
              <Badge v-if="video.cc_status === 'READY'" variant="ok">
                <Captions :size="12" />CC 字幕 · 已就绪
              </Badge>
              <Badge
                v-for="t in orderedTasks"
                :key="t.type"
                :variant="taskStatusVariant(t.status)"
                :title="taskTooltip(t)"
              >
                <component :is="taskIcon(t.type, t.status)" :class="{ 'animate-spin': t.status === 'RUNNING' }" :size="12" />
                {{ taskTypeLabel(t.type) }} · {{ taskStatusLabel(t.status) }}
                <em v-if="t.status === 'RUNNING' && t.progress" class="ml-0.5 not-italic opacity-85 tabular-nums">{{ t.progress }}%</em>
              </Badge>

              <template v-if="canWrite && (activeTasks || failedTasks.length)">
                <span class="mx-0.5 h-3 w-px bg-border max-[520px]:hidden" aria-hidden="true" />
                <button
                  v-if="activeTasks"
                  type="button"
                  :disabled="busy"
                  class="inline-flex h-[21px] items-center gap-1 rounded-full border border-err/35 bg-err/8 px-2.5 text-[11px] leading-none font-medium text-err transition-colors hover:border-err/55 hover:bg-err/14 disabled:pointer-events-none disabled:opacity-45"
                  @click="cancelRunning"
                >
                  <Ban :size="11" />取消当前任务
                </button>
                <button
                  v-if="failedTasks.length"
                  type="button"
                  :disabled="busy"
                  class="inline-flex h-[21px] items-center gap-1 rounded-full border border-err/35 bg-err/8 px-2.5 text-[11px] leading-none font-medium text-err transition-colors hover:border-err/55 hover:bg-err/14 disabled:pointer-events-none disabled:opacity-45"
                  @click="retryFailed"
                >
                  <RotateCcw :size="11" />重试失败任务（{{ failedTasks.length }}）
                </button>
              </template>
            </div>

            <div
              v-if="video.description || tagList.length"
              class="grid gap-2 border-t border-border/65 pt-2.5"
            >
              <p
                v-if="video.description"
                class="m-0 max-h-[8.5em] overflow-y-auto pr-1 text-[13px] leading-[1.65] whitespace-pre-wrap text-muted-foreground"
              >
                {{ video.description }}
              </p>
              <div v-if="tagList.length" class="flex flex-wrap gap-1.5">
                <Badge v-for="tag in tagList" :key="tag">{{ tag }}</Badge>
              </div>
            </div>
          </div>

          <a
            v-if="isHttpUrl(video.source_url)"
            :href="video.source_url"
            target="_blank"
            rel="noreferrer"
            class="group relative aspect-video w-[248px] overflow-hidden rounded-[10px] border border-border bg-[color:var(--cover-bg)] shadow-[var(--row-shadow)] transition-colors hover:border-brand/45 max-[760px]:order-first max-[760px]:w-full"
            title="在新标签页打开原片"
          >
            <VideoCover :url="video.cover_url" :alt="video.title" />
            <span
              class="pointer-events-none absolute right-2 bottom-2 inline-flex items-center gap-1 rounded-[6px] bg-black/68 px-2 py-0.5 text-[11px] font-medium text-white opacity-0 backdrop-blur-xs transition-opacity group-hover:opacity-100"
            >
              <ExternalLink :size="11" />打开原片
            </span>
          </a>
          <div
            v-else
            class="aspect-video w-[248px] overflow-hidden rounded-[10px] border border-border bg-[color:var(--cover-bg)] shadow-[var(--row-shadow)] max-[760px]:order-first max-[760px]:w-full"
          >
            <VideoCover :url="video.cover_url" :alt="video.title" />
          </div>
        </div>

        <VideoTimelineScrubber
          v-if="video.sprite_url"
          class="relative z-20 mt-3.5 border-t border-border/65 pt-3"
          :sprite-url="video.sprite_url"
          :duration-sec="video.duration_sec"
          :platform="video.platform"
          :source-url="video.source_url"
          :chapters="summary?.chapters"
        />

        <AlertBanner v-if="video.visual_state === 'OUTDATED'" tone="warn" class="relative z-10 mt-3.5">
          <span>画面索引属于旧模型空间（{{ video.visual_model || "未知" }}），与当前激活空间不同：可重做画面索引，或切回原模型。</span>
          <Button v-if="canWrite" type="button" variant="link" size="inline" @click="openRedoDialog('visual')">重做画面索引</Button>
        </AlertBanner>
      </Card>

      <!-- AI chapter summary card -->
      <Card class="grid gap-3">
        <header class="flex flex-wrap items-center justify-between gap-2.5">
          <h2 class="m-0 flex items-center gap-2 text-[15px] font-semibold">
            <Sparkles :size="15" class="flex-none text-brand" />
            <span>AI 导读</span>
            <Badge v-if="summary?.chapters?.length" class="font-normal tabular-nums">
              {{ summary.chapters.length }} 章节
            </Badge>
          </h2>
          <Button
            v-if="canWrite && snapshot && (snapshot.summary_status !== 'READY' || stale || summaryTask?.status === 'FAILED')"
            type="button"
            :variant="summary || summaryInFlight ? 'outline' : 'default'"
            size="sm"
            :disabled="busy || summaryInFlight || !summaryMaterialReady"
            :title="!summaryMaterialReady ? '待字幕、语音识别或雪碧图就绪后可生成导读' : ''"
            @click="regenerate"
          >
            <LoaderCircle v-if="summaryInFlight" class="animate-spin" :size="14" />
            <RefreshCw v-else-if="summary || summaryTask?.status === 'FAILED'" :size="14" />
            <Sparkles v-else :size="14" />
            {{ summaryInFlight ? '生成中…' : summary ? '重新生成' : summaryTask?.status === 'FAILED' ? '重试生成' : '生成导读' }}
          </Button>
        </header>

        <AlertBanner v-if="stale" tone="warn">字幕或雪碧图素材已更新，可重新生成导读。</AlertBanner>

        <!-- Existing summary available (optionally regenerating a fresh revision in background) -->
        <template v-if="summary">
          <div
            v-if="summaryInFlight"
            class="flex items-center justify-between gap-3 rounded-[9px] border border-brand/20 bg-brand-soft/45 px-3 py-2 text-xs text-foreground"
            role="status"
          >
            <span class="inline-flex items-center gap-2">
              <LoaderCircle :size="13" class="animate-spin text-brand" />
              <span>{{ summaryProgressLabel }}</span>
            </span>
            <span v-if="summaryProgressPct" class="font-medium text-brand tabular-nums">{{ summaryProgressPct }}%</span>
          </div>

          <p class="m-0 rounded-[10px] border border-border/70 bg-surface-empty px-3.5 py-3 text-[13.5px] leading-[1.7] text-foreground">
            {{ summary.overall_summary }}
          </p>

          <ol v-if="summary.chapters.length" class="m-0 grid list-none gap-2 p-0">
            <li
              v-for="(c, i) in summary.chapters"
              :key="i"
              class="grid gap-1 rounded-[10px] border border-border/65 bg-surface-subtle/45 px-3.5 py-2.5 transition-colors hover:border-border-strong/70"
            >
              <div class="flex flex-wrap items-center gap-2">
                <a
                  v-if="c.jump_url"
                  href="#"
                  class="inline-flex items-center gap-1 rounded-[5px] bg-brand-soft px-1.5 py-0.5 text-xs font-medium text-brand tabular-nums hover:underline"
                  @click.prevent="jump(c.jump_url)"
                >
                  {{ fmtSeconds(c.start_sec) }}<template v-if="c.end_sec > c.start_sec"> - {{ fmtSeconds(c.end_sec) }}</template>
                </a>
                <span
                  v-else
                  class="inline-flex items-center rounded-[5px] bg-surface-subtle px-1.5 py-0.5 text-xs text-muted-foreground tabular-nums"
                >
                  {{ fmtSeconds(c.start_sec) }}<template v-if="c.end_sec > c.start_sec"> - {{ fmtSeconds(c.end_sec) }}</template>
                </span>
                <strong class="text-[13.5px] font-semibold text-foreground">{{ c.title }}</strong>
              </div>
              <p class="m-0 text-[13px] leading-[1.6] text-muted-foreground">{{ c.summary }}</p>
            </li>
          </ol>
        </template>

        <!-- In-flight initial generation: show live stage & progress bar instead of "尚未生成导读" -->
        <div
          v-else-if="summaryInFlight"
          class="grid gap-2.5 rounded-[10px] border border-brand/20 bg-brand-soft/35 px-3.5 py-3"
          role="status"
          aria-live="polite"
        >
          <div class="flex items-center justify-between gap-3 text-[13px]">
            <span class="inline-flex min-w-0 items-center gap-2 text-foreground">
              <LoaderCircle :size="15" class="flex-none animate-spin text-brand" />
              <span class="truncate font-medium">{{ summaryProgressLabel }}</span>
            </span>
            <span v-if="summaryProgressPct" class="flex-none text-xs font-semibold text-brand tabular-nums">
              {{ summaryProgressPct }}%
            </span>
          </div>
          <div class="h-1.5 overflow-hidden rounded-full bg-brand/15" aria-hidden="true">
            <div
              class="h-full rounded-full bg-brand transition-[width] duration-300"
              :style="{ width: (summaryProgressPct ? Math.max(6, summaryProgressPct) : 12) + '%' }"
            />
          </div>
        </div>

        <!-- Failed summary task -->
        <div
          v-else-if="summaryTask?.status === 'FAILED'"
          class="flex flex-wrap items-center justify-between gap-2 rounded-[10px] border border-err/25 bg-err/6 px-3.5 py-2.5 text-[13px] text-err"
        >
          <span class="inline-flex items-center gap-2">
            <TriangleAlert :size="15" class="flex-none" />
            <span>AI 导读生成失败{{ summaryTask.error_msg ? '：' + summaryTask.error_msg : '，请检查模型配置后重试。' }}</span>
          </span>
        </div>

        <!-- Idle empty state -->
        <p v-else class="m-0 text-[13px] text-muted-foreground">
          {{ summaryMaterialReady ? '尚未生成导读，可点击右上角基于当前字幕或画面雪碧图生成全文摘要与章节时间轴。' : '待字幕提取、语音识别或雪碧图完成后，可生成全文摘要与章节时间轴。' }}
        </p>
      </Card>

      <!-- Single-video retrieval card -->
      <Card class="grid gap-3">
        <header class="flex flex-wrap items-center justify-between gap-2.5">
          <h2 class="m-0 flex items-center gap-2 text-[15px] font-semibold">
            <SearchIcon :size="15" class="flex-none text-brand" />
            <span>单视频检索</span>
          </h2>

          <SegmentedBar v-if="canSearchInVideo" aria-label="检索维度">
            <SegmentedItem
              size="sm"
              :active="effectiveSearchMode === 'subtitle'"
              :disabled="!subtitleReady"
              :title="!subtitleReady ? '台词索引尚未就绪' : '在本视频字幕与语音转写中检索'"
              @click="switchSearchMode('subtitle')"
            >
              <Captions :size="13" />搜台词
            </SegmentedItem>
            <SegmentedItem
              size="sm"
              :active="effectiveSearchMode === 'visual'"
              :disabled="!visualReady"
              :title="!visualReady ? (video.visual_state === 'OUTDATED' ? '画面索引属于旧模型空间，请先重做' : '画面索引尚未就绪') : '按自然语言描述检索本视频画面帧'"
              @click="switchSearchMode('visual')"
            >
              <ScanSearch :size="13" />搜画面
            </SegmentedItem>
          </SegmentedBar>
        </header>

        <form
          v-if="canSearchInVideo"
          role="search"
          class="grid gap-2"
          @submit.prevent="runInVideoSearch"
        >
          <div class="flex flex-wrap items-center gap-2">
            <div class="relative min-w-[200px] flex-[1_1_280px] max-[640px]:basis-full">
              <SearchIcon :size="15" class="pointer-events-none absolute top-1/2 left-3 -translate-y-1/2 text-muted-foreground" />
              <Input
                v-model="query"
                aria-label="单视频检索关键词"
                :placeholder="inVideoPlaceholder"
                :disabled="searching"
                :class="visualReady ? 'pr-16 pl-9' : 'pr-8 pl-9'"
              />
              <div class="absolute top-1 right-1 bottom-1 flex items-center gap-0.5">
                <button
                  v-if="(query || imageData || searched || searchedVisual) && !searching"
                  type="button"
                  class="grid size-6 cursor-pointer place-items-center rounded-[6px] border-0 bg-transparent text-muted-foreground transition-colors hover:bg-hover hover:text-foreground"
                  aria-label="清空单视频检索"
                  title="清空检索"
                  @click="clearInVideoSearch"
                >
                  <X :size="13" />
                </button>
                <button
                  v-if="visualReady"
                  type="button"
                  class="grid size-6 cursor-pointer place-items-center rounded-[6px] border-0 bg-transparent text-muted-foreground transition-colors hover:bg-hover hover:text-brand"
                  :disabled="searching"
                  aria-label="以图搜帧"
                  title="选择图片搜画面帧（或直接按 Ctrl+V 粘贴截图）"
                  @click="pickImage"
                >
                  <ImagePlus :size="14" />
                </button>
              </div>
            </div>

            <input ref="fileInput" type="file" accept="image/*" class="hidden" @change="onFileChange">

            <Select
              v-if="effectiveSearchMode === 'subtitle' && subtitleReady"
              v-model="inVideoTrack"
              :disabled="searching"
            >
              <SelectTrigger aria-label="字幕轨筛选" class="w-[126px] flex-none max-[520px]:flex-1">
                <SelectValue placeholder="全部字幕" />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="all">全部字幕</SelectItem>
                <SelectItem value="cc">仅 CC 字幕</SelectItem>
                <SelectItem value="asr">仅 ASR 转写</SelectItem>
              </SelectContent>
            </Select>

            <Button
              type="submit"
              variant="outline"
              class="h-9 flex-none px-4 max-[520px]:flex-1"
              :disabled="!canSubmitSearch"
            >
              <LoaderCircle v-if="searching" class="animate-spin" :size="14" />
              <SearchIcon v-else :size="14" />
              检索
            </Button>
          </div>

          <div v-if="imageData" class="flex flex-wrap items-center gap-2">
            <div class="inline-flex h-8 max-w-full items-center gap-1.5 rounded-[8px] border border-brand/35 bg-brand-soft px-2 text-xs text-foreground">
              <img
                :src="activeImagePayload"
                alt="查询图片缩略图"
                class="size-5 flex-none rounded-[4px] border border-border object-cover"
              >
              <span class="max-w-[160px] truncate font-medium">{{ imageName }}</span>
              <span v-if="cropBox" class="text-[11px] text-brand">(已裁剪)</span>
              <button
                type="button"
                class="inline-flex h-5 cursor-pointer items-center gap-1 rounded-[5px] border border-brand/30 bg-card px-1.5 text-[11px] text-brand transition-colors hover:bg-brand/15"
                @click="cropDialogOpen = true"
              >
                <Crop :size="11" />裁剪
              </button>
              <button
                type="button"
                class="grid size-5 cursor-pointer place-items-center rounded-[5px] border-0 bg-transparent text-muted-foreground transition-colors hover:bg-hover hover:text-err"
                aria-label="移除查询图片"
                @click="clearImage"
              >
                <X :size="13" />
              </button>
            </div>
          </div>
        </form>

        <p v-else-if="video.visual_state === 'OUTDATED'" class="m-0 text-[13px] text-muted-foreground">
          台词索引尚未就绪；画面索引因模型空间切换已过期，请重做画面索引或切回原模型。
        </p>
        <p v-else class="m-0 text-[13px] text-muted-foreground">
          台词索引与画面索引尚未就绪，待后台处理完成后可在此检索本视频。
        </p>

        <ul v-if="hits.length" class="m-0 grid list-none gap-2.5 p-0">
          <li
            v-for="(h, i) in hits"
            :key="i"
            class="flex flex-wrap items-center gap-2.5 rounded-[10px] border border-border bg-surface-empty px-3 py-2.5"
          >
            <a v-if="h.jump_url" href="#" class="inline-flex items-center gap-1 text-xs font-medium text-brand tabular-nums hover:underline" @click.prevent="jump(h.jump_url)">
              {{ fmtSeconds(h.start_sec) }} - {{ fmtSeconds(h.end_sec) }}
            </a>
            <span v-else class="text-xs text-muted-foreground tabular-nums">{{ fmtSeconds(h.start_sec) }} - {{ fmtSeconds(h.end_sec) }}</span>
            <Badge>
              <component :is="h.track === 'asr' ? AudioLines : Captions" :size="12" />
              {{ h.track === "asr" ? "ASR" : "CC" }}{{ h.spk ? " · " + h.spk : "" }}
            </Badge>
            <Badge variant="brand" class="tabular-nums"><Gauge :size="12" />{{ h.score.toFixed(3) }}</Badge>
            <p class="m-0 basis-full text-[13px] leading-[1.65] text-foreground-soft">
              {{ h.hl.before }}<mark class="rounded-[2px] bg-brand/30 px-0.5 text-inherit">{{ h.hl.mark }}</mark>{{ h.hl.after }}
            </p>
          </li>
        </ul>

        <div v-if="visualHits.length" class="grid gap-2.5 rounded-[10px] border border-border bg-surface-empty p-3">
          <VisualTimelineBar
            :sprite-url="video.sprite_url"
            :hits="visualHits"
            :duration-sec="video.duration_sec"
            :score-range="inVideoScoreRange"
            @jump="jump($event.jumpUrl)"
          />
          <div class="flex flex-wrap items-center justify-between gap-2 text-xs">
            <div class="flex flex-wrap items-center gap-2.5">
              <a
                v-if="visualHits[0].jump_url"
                href="#"
                class="inline-flex items-center gap-1 font-medium text-brand tabular-nums hover:underline"
                @click.prevent="jump(visualHits[0].jump_url)"
              >
                <ScanSearch :size="13" />最佳命中 {{ fmtSeconds(visualHits[0].rep_sec) }}
                <ExternalLink :size="11" class="opacity-75" />
              </a>
              <span v-else class="inline-flex items-center gap-1 text-muted-foreground tabular-nums">
                <ScanSearch :size="13" />最佳命中 {{ fmtSeconds(visualHits[0].rep_sec) }}
              </span>
              <Badge variant="brand" class="tabular-nums"><Gauge :size="12" />{{ visualHits[0].score.toFixed(3) }}</Badge>
              <span class="text-muted-foreground tabular-nums">共 {{ visualHits.length }} 个代表帧簇</span>
            </div>
            <Button
              type="button"
              variant="ghost"
              size="xs"
              class="h-6 px-2 text-xs text-muted-foreground hover:text-foreground"
              @click="visualDrawerOpen = true"
            >
              <List :size="13" />命中明细 ({{ visualHits.length }})
            </Button>
          </div>
        </div>

        <VisualHitsDrawer
          :open="visualDrawerOpen"
          :video-id="video.id"
          :cover-url="video.cover_url ?? ''"
          :sprite-url="video.sprite_url ?? ''"
          :title="video.title"
          :creator-name="video.creator_name"
          :duration-sec="video.duration_sec"
          :hits="visualHits"
          :score-range="inVideoScoreRange"
          :show-open-video="false"
          @close="visualDrawerOpen = false"
          @jump="jump($event.jumpUrl)"
        />

        <EmptyState
          v-if="(searched && !hits.length) || (searchedVisual && !visualHits.length)"
          title="没有命中"
          description="换个关键词，或切换检索维度后再试。"
        >
          <template #icon><SearchIcon /></template>
        </EmptyState>
      </Card>
    </template>

    <ImageCropDialog
      :open="cropDialogOpen"
      :image-src="imageData"
      :initial-box="cropBox"
      @close="cropDialogOpen = false"
      @apply="onApplyCrop"
    />

    <VideoRedoDialog
      :open="redoDialogOpen"
      :video="video"
      :snapshot="snapshot"
      :initial-target="redoInitialTarget"
      :busy="busy"
      @close="redoDialogOpen = false"
      @submit="submitRedo"
    />
  </section>
</template>
