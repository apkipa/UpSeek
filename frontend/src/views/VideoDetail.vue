<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch, type Component } from 'vue'
import { RefreshCw, Copy, Sparkles, Search as SearchIcon, Ban, RotateCcw, Wand2, Trash2, X, LoaderCircle, Captions, AudioLines, ScanSearch, Gauge, ExternalLink, Clock3, CalendarDays, Film, Play, UserRound, List } from '@lucide/vue'
import { api, fmtSeconds, type Snapshot, type SubtitleHit, type Video, type VisualHit } from '../api'
import AlertBanner from '../components/AlertBanner.vue'
import BackButton from '../components/BackButton.vue'
import EmptyState from '../components/EmptyState.vue'
import VideoCover from '../components/VideoCover.vue'
import VisualHitsDrawer from '../components/VisualHitsDrawer.vue'
import VisualTimelineBar from '../components/VisualTimelineBar.vue'
import { Badge } from '../components/ui/badge'
import { Button } from '../components/ui/button'
import { Card } from '../components/ui/card'
import { Input } from '../components/ui/input'
import { NativeSelect } from '../components/ui/native-select'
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

const props = defineProps<{ id: number; role?: string }>()
const emit = defineEmits<{ back: []; deleted: []; openCreator: [id: number] }>()

const video = ref<Video | null>(null)
const snapshot = ref<Snapshot | null>(null)
const summary = ref<{ overall_summary: string; chapters: { start_sec: number; end_sec: number; title: string; summary: string; jump_url?: string }[] } | null>(null)
const stale = ref(false)
const error = ref('')
const busy = ref(false)
const query = ref('')
type RenderedSubtitleHit = SubtitleHit & { hl: HighlightParts }
const hits = ref<RenderedSubtitleHit[]>([])
const visualHits = ref<VisualHit[]>([])
const searchedVisual = ref(false)
const visualDrawerOpen = ref(false)
const inVideoScoreRange = computed(() => scoreRangeFromHits(visualHits.value))
const inVideoTrack = ref('')
const inVideoMode = ref<'subtitle' | 'visual'>('subtitle')
const redoTarget = ref('visual')
// media redo re-runs cover/audio extraction for FILE_UPLOAD (when video_hash
// is present) or re-fetches the platform source for URL_FETCH.
const redoTargets = computed(() => {
  const all = ['media', 'asr', 'index', 'visual', 'summary']
  if (video.value?.ingest_mode === 'FILE_UPLOAD' && !video.value?.has_video) {
    return all.filter((t) => t !== 'media')
  }
  return all
})
watch(
  redoTargets,
  (targets) => {
    if (!targets.includes(redoTarget.value)) redoTarget.value = targets[0] ?? 'visual'
  },
  { immediate: true },
)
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
    query.value = ''
    inVideoTrack.value = ''
    inVideoMode.value = 'subtitle'
    redoTarget.value = 'visual'
    await loadAll()
    if (!disposed && id === props.id) openSource()
  },
)

const tagList = computed(() => video.value?.tags ?? [])

function applySnapshotToVideo(snap: Snapshot) {
  const v = video.value
  if (!v || v.id !== snap.video_item_id) return
  v.duration_sec = snap.duration_sec
  v.cover_hash = snap.cover_hash
  v.media_status = snap.media_status
  v.cc_status = snap.cc_status
  v.asr_status = snap.asr_status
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
  try {
    const v = await api.video(id)
    if (id !== props.id) return
    video.value = v
    // SSE is the live source, but it can be blocked by a proxy. Seed the same
    // shape from REST so write controls do not depend on the stream.
    await Promise.all([loadFallbackSnapshot(v), loadSummary(id)])
  } catch (e) {
    if (id === props.id) error.value = friendlyError(e)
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

const failedTasks = computed(() => (snapshot.value?.tasks ?? []).filter((t) => t.status === 'FAILED'))
const activeTasks = computed(() => (snapshot.value?.tasks ?? []).some((t) => t.status === 'WAITING' || t.status === 'PENDING' || t.status === 'RUNNING'))
// The 202 response only creates the task; keep the generate entry disabled until
// the new summary lands or the task reaches a terminal failure.
const summaryRequested = ref(false)
const summaryInFlight = computed(() => summaryRequested.value ||
  (snapshot.value?.tasks ?? []).some((t) => t.type === 'SUMMARY' && (t.status === 'WAITING' || t.status === 'PENDING' || t.status === 'RUNNING')))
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
const sseLabel = computed(() => {
  switch (sseState.value) {
    case 'live':
      return '实时连接'
    case 'retrying':
      return '连接中断，正在重连'
    case 'closed':
      return '实时连接已停止'
    default:
      return '连接中'
  }
})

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

async function redo() {
  const label = redoLabel(redoTarget.value)
  const confirmed = await confirmDialog({
    title: '重做「' + label + '」',
    message: '下游产物会按依赖关系重新排队，旧产物在新代次完成前仍可读。',
    confirmText: '重做',
  })
  if (!confirmed) return
  busy.value = true
  error.value = ''
  try {
    const res = await api.redoVideo(props.id, redoTarget.value)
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

function redoLabel(target: string): string {
  switch (target) {
    case 'media':
      return '媒体与画面/台词索引（不含导读）'
    case 'asr':
      return '语音识别与台词索引'
    case 'index':
      return '台词索引'
    case 'visual':
      return '画面索引'
    case 'summary':
      return 'AI 导读'
    default:
      return target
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

async function searchInside() {
  if (!query.value.trim()) return
  const id = props.id
  busy.value = true
  // A previous failure must not sit above a successful new result.
  error.value = ''
  try {
    const res = await api.searchSubtitle(query.value, 1, {
      video_item_id: id,
      track: inVideoTrack.value || undefined,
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
    if (id === props.id) busy.value = false
  }
}

async function searchInsideVisual() {
  if (!query.value.trim()) return
  const id = props.id
  busy.value = true
  error.value = ''
  try {
    const res = await api.searchVisual({
      text: query.value,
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
    if (id === props.id) busy.value = false
  }
}

const taskState = computed(() => {
  const out: Record<string, string> = {}
  for (const t of snapshot.value?.tasks ?? []) out[t.type] = t.status
  return out
})

const taskProgress = computed(() => {
  const out: Record<string, { pct: number; text: string }> = {}
  for (const t of snapshot.value?.tasks ?? []) {
    if (t.status === 'RUNNING') out[t.type] = { pct: t.progress ?? 0, text: t.progress_text ?? '' }
  }
  return out
})

function clearInVideoSearch() {
  query.value = ''
  hits.value = []
  visualHits.value = []
  searched.value = false
  searchedVisual.value = false
}

function taskIcon(type: string, status: string): Component {
  if (status === 'RUNNING') return LoaderCircle
  switch (type) {
    case 'FETCH':
    case 'DEMUX':
      return Film
    case 'ASR':
      return AudioLines
    case 'VISUAL':
      return ScanSearch
    case 'SUMMARY':
      return Sparkles
    default:
      return Play
  }
}

// The two retrieval tracks open independently once their own artifacts settle.
const subtitleReady = computed(() => Boolean(snapshot.value?.tracks?.subtitle))
const visualReady = computed(() => Boolean(snapshot.value?.tracks?.visual))

function jump(url: string | undefined) {
  if (url) window.open(url, '_blank', 'noopener,noreferrer')
}
</script>

<template>
  <section class="grid min-w-0 gap-4">
    <div class="flex flex-wrap items-center gap-2">
      <BackButton @click="emit('back')" />
      <span
        role="status"
        class="inline-flex h-7 items-center gap-1.5 rounded-full border px-2.5 text-xs"
        :class="sseState === 'live'
          ? 'border-ok/25 bg-ok/6 text-ok'
          : sseState === 'retrying' || sseState === 'closed'
            ? 'border-warn/25 bg-warn/6 text-warn'
            : 'border-border bg-surface-subtle text-muted-foreground'"
      >
        <i
          class="size-1.5 rounded-full"
          :class="sseState === 'live'
            ? 'bg-ok shadow-[0_0_0_3px_color-mix(in_oklab,var(--ok)_16%,transparent)]'
            : sseState === 'retrying' || sseState === 'closed'
              ? 'bg-warn'
              : 'bg-muted-foreground'"
        />
        {{ sseLabel }}
      </span>
      <Button
        v-if="sseState === 'retrying' || sseState === 'closed'"
        type="button"
        variant="ghost"
        size="xs"
        class="text-muted-foreground hover:text-foreground"
        @click="reconnect"
      >
        <RefreshCw :size="13" />立即重连
      </Button>
      <div class="flex-1" />
      <Button
        type="button"
        variant="ghost"
        size="xs"
        class="-mr-2 text-muted-foreground hover:text-foreground"
        @click="copyLink"
      >
        <Copy :size="13" />复制链接
      </Button>
    </div>

    <AlertBanner v-if="error" tone="err">
      <span>{{ error }}</span>
      <Button type="button" variant="link" size="inline" @click="error = ''"><X :size="13" />关闭</Button>
    </AlertBanner>

    <Card
      v-if="video"
      class="relative overflow-hidden p-5 after:pointer-events-none after:absolute after:-top-[120px] after:-right-20 after:size-80 after:bg-[radial-gradient(circle,rgba(124,150,255,.12),transparent_68%)] after:content-[''] max-[640px]:p-4"
    >
      <div class="relative z-10 flex items-start justify-between gap-5 max-[640px]:flex-col-reverse max-[640px]:gap-3.5">
        <div class="grid min-w-0 flex-1 gap-2">
          <div class="flex items-start gap-2.5">
            <span class="mt-0.5 grid size-[34px] flex-none place-items-center rounded-[9px] border border-brand/25 bg-brand-soft text-brand">
              <Film :size="18" />
            </span>
            <h1 class="m-0 text-[22px] leading-[1.25] font-semibold wrap-anywhere max-[640px]:text-[19px]">{{ video.title }}</h1>
          </div>

          <p class="m-0 flex flex-wrap items-center gap-3 text-xs text-muted-foreground">
            <span class="inline-flex items-center gap-1">
              <UserRound :size="13" />
              <button
                type="button"
                class="text-brand hover:underline"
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
            <span class="inline-flex items-center gap-1"><Clock3 :size="13" />{{ fmtSeconds(video.duration_sec) }}</span>
            <span class="inline-flex items-center gap-1">
              <component :is="ingestModeIcon(video.ingest_mode)" :size="13" />
              {{ ingestModeText(video.ingest_mode) }}
            </span>
            <span v-if="video.pub_time" class="inline-flex items-center gap-1"><CalendarDays :size="13" />{{ fmtDay(video.pub_time) }}</span>
            <a
              v-if="isHttpUrl(video.source_url)"
              :href="video.source_url"
              target="_blank"
              rel="noreferrer"
              class="inline-flex items-center gap-1 text-brand hover:underline"
            >
              <ExternalLink :size="13" />原片
            </a>
          </p>
        </div>

        <div
          v-if="video.cover_hash"
          class="h-[133px] w-[236px] flex-none overflow-hidden rounded-[10px] border border-border shadow-[var(--shadow)] max-[640px]:h-[180px] max-[640px]:w-full"
        >
          <VideoCover :id="video.id" :hash="video.cover_hash" :alt="video.title" />
        </div>
      </div>

      <AlertBanner v-if="video.visual_state === 'OUTDATED'" tone="warn" class="relative z-10 mt-3">
        画面索引属于旧模型空间（{{ video.visual_model || "未知" }}），与当前激活空间不同：可重做画面索引，或切回原模型。
      </AlertBanner>

      <div
        v-if="canWrite || isAdmin"
        class="relative z-10 mt-3 flex flex-wrap items-center gap-2 border-t border-border pt-3"
      >
        <Button v-if="canWrite && activeTasks" type="button" variant="danger-outline" :disabled="busy" @click="cancelRunning">
          <Ban :size="14" />取消当前任务
        </Button>
        <Button v-if="canWrite && failedTasks.length" type="button" variant="danger-outline" :disabled="busy" @click="retryFailed">
          <RotateCcw :size="14" />重试失败任务（{{ failedTasks.length }}）
        </Button>
        <template v-if="canWrite">
          <NativeSelect v-model="redoTarget" aria-label="重做范围" class="w-auto min-w-[136px]">
            <option v-for="t in redoTargets" :key="t" :value="t">{{ redoLabel(t) }}</option>
          </NativeSelect>
          <Button type="button" variant="outline" :disabled="busy" @click="redo">
            <Wand2 :size="14" />重做
          </Button>
        </template>
        <Button v-if="isAdmin" type="button" variant="danger-outline" :disabled="busy" @click="removeVideo">
          <Trash2 :size="14" />删除归档
        </Button>
      </div>

      <div class="relative z-10 mt-3 flex flex-wrap gap-1.5" aria-label="任务状态">
        <Badge
          v-for="(status, type) in taskState"
          :key="type"
          :variant="taskStatusVariant(status)"
          :title="taskProgress[type]?.text || ''"
        >
          <component :is="taskIcon(type, status)" :class="{ 'animate-spin': status === 'RUNNING' }" :size="12" />
          {{ taskTypeLabel(type) }} · {{ taskStatusLabel(status) }}
          <em v-if="taskProgress[type]?.pct" class="ml-0.5 not-italic opacity-80 tabular-nums">{{ taskProgress[type].pct }}%</em>
        </Badge>
      </div>

      <div v-if="video.description || tagList.length" class="relative z-10 mt-3 grid gap-2">
        <p v-if="video.description" class="m-0 max-h-[8.5em] overflow-auto text-[13px] leading-[1.6] whitespace-pre-wrap text-muted-foreground">
          {{ video.description }}
        </p>
        <div v-if="tagList.length" class="flex flex-wrap gap-1.5">
          <Badge v-for="tag in tagList" :key="tag">{{ tag }}</Badge>
        </div>
      </div>
    </Card>

    <Card class="grid gap-3">
      <header class="flex flex-wrap items-center justify-between gap-3">
        <h2 class="m-0 flex items-center gap-2 text-[15px] font-semibold">
          <span class="inline-grid size-7 flex-none place-items-center rounded-[8px] border border-brand/20 bg-brand-soft text-brand">
            <Sparkles :size="15" />
          </span>
          AI 导读
        </h2>
        <Button v-if="canWrite && snapshot && (snapshot.summary_status !== 'READY' || stale)" type="button" :disabled="busy || summaryInFlight" @click="regenerate">
          <LoaderCircle v-if="summaryInFlight" class="animate-spin" :size="15" />
          {{ summaryInFlight ? "生成中…" : snapshot.summary_status === "READY" ? "重新生成" : "生成 AI 章节导读" }}
        </Button>
      </header>

      <AlertBanner v-if="stale" tone="warn">字幕已更新，可重新生成导读。</AlertBanner>

      <template v-if="summary">
        <p class="m-0 text-[13.5px] leading-[1.65] text-foreground">{{ summary.overall_summary }}</p>
        <ol class="m-0 grid list-none gap-2.5 p-0">
          <li v-for="(c, i) in summary.chapters" :key="i" class="border-l-2 border-brand/25 py-0.5 pl-3.5">
            <a v-if="c.jump_url" href="#" class="text-xs text-brand tabular-nums hover:underline" @click.prevent="jump(c.jump_url)">
              {{ fmtSeconds(c.start_sec) }}
            </a>
            <span v-else class="text-xs text-muted-foreground tabular-nums">{{ fmtSeconds(c.start_sec) }}</span>
            <strong class="ml-2 text-[13.5px] font-semibold">{{ c.title }}</strong>
            <p class="mt-1 mb-0 text-[13px] leading-[1.6] text-muted-foreground">{{ c.summary }}</p>
          </li>
        </ol>
      </template>
      <p v-else class="m-0 text-[13px] text-muted-foreground">尚未生成导读。</p>
    </Card>

    <Card class="grid gap-3">
      <h2 class="m-0 flex items-center gap-2 text-[15px] font-semibold">
        <span class="inline-grid size-7 flex-none place-items-center rounded-[8px] border border-brand/20 bg-brand-soft text-brand">
          <SearchIcon :size="15" />
        </span>
        单视频检索
      </h2>

      <div class="flex flex-wrap items-stretch gap-2">
        <div class="relative min-w-[180px] flex-[1_1_260px] max-[640px]:basis-full">
          <SearchIcon :size="15" class="pointer-events-none absolute top-1/2 left-3 -translate-y-1/2 text-muted-foreground" />
          <Input
            v-model="query"
            aria-label="单视频检索台词或画面"
            placeholder="输入台词、梗或报错码；有画面索引时可搜画面"
            :disabled="busy"
            class="pr-8 pl-9"
            @keyup.enter="inVideoMode === 'visual' && visualReady ? searchInsideVisual() : (subtitleReady ? searchInside() : (visualReady && searchInsideVisual()))"
          />
          <button
            v-if="(query || searched || searchedVisual) && !busy"
            type="button"
            class="absolute top-1/2 right-1.5 grid size-6 -translate-y-1/2 cursor-pointer place-items-center rounded-[6px] border-0 bg-transparent text-muted-foreground transition-colors hover:bg-hover hover:text-foreground"
            aria-label="清空单视频检索"
            title="清空检索"
            @click="clearInVideoSearch"
          >
            <X :size="13" />
          </button>
        </div>
        <NativeSelect v-if="subtitleReady && visualReady" v-model="inVideoMode" aria-label="检索类型" class="w-auto min-w-[104px]">
          <option value="subtitle">搜台词</option>
          <option value="visual">搜画面</option>
        </NativeSelect>
        <NativeSelect v-if="subtitleReady" v-model="inVideoTrack" class="w-auto min-w-[100px]">
          <option value="">全部</option>
          <option value="cc">仅 CC</option>
          <option value="asr">仅 ASR</option>
        </NativeSelect>
        <Button v-if="subtitleReady" type="button" variant="outline" class="max-[640px]:flex-1" :disabled="busy" @click="searchInside">
          <Captions :size="14" />搜台词
        </Button>
        <Button v-if="visualReady" type="button" variant="outline" class="max-[640px]:flex-1" :disabled="busy" @click="searchInsideVisual">
          <ScanSearch :size="14" />搜画面
        </Button>
      </div>

      <p v-if="!subtitleReady && !visualReady && video?.visual_state === 'OUTDATED'" class="m-0 text-[13px] text-muted-foreground">
        台词索引尚未就绪；画面索引因模型空间切换已过期，请重做画面索引或切回原模型。
      </p>
      <p v-else-if="!subtitleReady && !visualReady" class="m-0 text-[13px] text-muted-foreground">台词索引与画面索引尚未就绪。</p>

      <ul v-if="hits.length" class="m-0 grid list-none gap-2.5 p-0">
        <li
          v-for="(h, i) in hits"
          :key="i"
          class="flex flex-wrap items-center gap-2.5 rounded-[10px] border border-border bg-surface-empty px-3 py-2.5"
        >
          <a v-if="h.jump_url" href="#" class="inline-flex items-center gap-1 text-xs text-brand tabular-nums hover:underline" @click.prevent="jump(h.jump_url)">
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
          :hits="visualHits"
          :duration-sec="video?.duration_sec ?? 0"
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
        :video-id="video?.id ?? 0"
        :cover-hash="video?.cover_hash ?? ''"
        :title="video?.title ?? ''"
        :creator-name="video?.creator_name ?? ''"
        :duration-sec="video?.duration_sec ?? 0"
        :hits="visualHits"
        :score-range="inVideoScoreRange"
        :show-open-video="false"
        @close="visualDrawerOpen = false"
        @jump="jump($event.jumpUrl)"
      />

      <EmptyState
        v-if="(searched && !hits.length) || (searchedVisual && !visualHits.length)"
        title="没有命中"
        description="换个关键词，或等索引就绪后再试。"
      >
        <template #icon><SearchIcon /></template>
      </EmptyState>
    </Card>
  </section>
</template>
