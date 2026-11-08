<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch, type Component } from 'vue'
import { ArrowLeft, RefreshCw, Copy, Sparkles, Search as SearchIcon, Ban, RotateCcw, Wand2, Trash2, X, LoaderCircle, Captions, AudioLines, ScanSearch, Gauge, ExternalLink, Clock3, CalendarDays, Film, Images, TextSearch, Play, UserRound } from '@lucide/vue'
import { api, fmtSeconds, type Snapshot, type SubtitleHit, type Video, type VisualHit } from '../api'
import { friendlyError } from '../errors'
import { toast } from '../toast'
import { confirmDialog } from '../dialog'

const props = defineProps<{ id: number; role?: string }>()
const emit = defineEmits<{ back: []; deleted: []; openCreator: [id: number] }>()

const video = ref<Video | null>(null)
const snapshot = ref<Snapshot | null>(null)
const summary = ref<{ overall_summary: string; chapters: { start_sec: number; end_sec: number; title: string; summary: string; jump_url?: string }[] } | null>(null)
const stale = ref(false)
const error = ref('')
const busy = ref(false)
const query = ref('')
const hits = ref<SubtitleHit[]>([])
const visualHits = ref<VisualHit[]>([])
const searchedVisual = ref(false)
const inVideoTrack = ref('')
const inVideoMode = ref<'subtitle' | 'visual'>('subtitle')
const redoTarget = ref('visual')
// media redo re-fetches the platform source and is only valid for URL_FETCH;
// a local upload has no upstream stream to re-read.
const redoTargets = computed(() => {
  const all = ['media', 'asr', 'index', 'visual', 'summary']
  return video.value?.ingest_mode === 'FILE_UPLOAD' ? all.filter((t) => t !== 'media') : all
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
const coverBroken = ref(false)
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

const tagList = computed(() => {
  const raw = video.value?.tags_json
  if (!raw) return []
  try {
    const parsed = JSON.parse(raw)
    if (Array.isArray(parsed)) return parsed.filter((x): x is string => typeof x === 'string').slice(0, 12)
  } catch {
    // fall through to a comma-separated legacy value
  }
  return raw.split(/[,\s]+/).filter(Boolean).slice(0, 12)
})

watch(
  () => snapshot.value?.summary_ver,
  async (ver, old) => {
    if (ver !== old) await loadSummary()
  },
)

// Media stamp changes mean duration/cover were just backfilled by FRAMES, so the
// video row itself has to be re-read, not just the task snapshot.
watch(
  () => snapshot.value?.media_ver,
  async (ver) => {
    if (ver !== video.value?.media_ver) {
      try {
        // A redo can replace the cover object; let the new URL be attempted.
        coverBroken.value = false
        video.value = await api.video(props.id)
      } catch {
        // keep the previous row
      }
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
  coverBroken.value = false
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
    if (snap.summary_ver || task?.status === 'FAILED' || task?.status === 'CANCELLED') summaryRequested.value = false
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
    toast(`已创建重做任务组 #${res.group_id}（${Object.keys(res.tasks).length} 个任务）`, 'ok')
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
    message: '取消当前任务组？正在运行的上传会话会被中止，已完成的产物保留。',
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
  // SSE is authoritative while it is live. After a write action the row still
  // has to move immediately, and with the stream down the task snapshot must be
  // rebuilt from REST or the controls keep showing the pre-action state.
  const id = props.id
  try {
    const [v, snap] = await Promise.all([api.video(id), api.snapshot(id)])
    if (id !== props.id) return
    video.value = v
    if (sseState.value === 'live') return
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
    hits.value = res.items.flatMap((v) => v.hits)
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

// Go returns rune offsets; slice by code points so CJK/emoji stay aligned.
function highlight(h: SubtitleHit) {
  const chars = Array.from(h.snippet ?? '')
  const a = Math.max(0, Math.min(h.hl_start ?? 0, chars.length))
  const b = Math.max(a, Math.min(h.hl_end ?? 0, chars.length))
  return {
    before: chars.slice(0, a).join(''),
    mark: chars.slice(a, b).join(''),
    after: chars.slice(b).join(''),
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

const taskLabels: Record<string, string> = {
  MEDIA: '媒体',
  FRAMES: '抽帧',
  ASR: '语音识别',
  VISUAL: '画面索引',
  INDEX: '台词索引',
  SUMMARY: 'AI 导读',
}
const statusLabels: Record<string, string> = {
  DONE: '已完成',
  FAILED: '失败',
  RUNNING: '运行中',
  PENDING: '排队',
  WAITING: '等待',
  CANCELLED: '已取消',
}
function taskLabel(type: string): string {
  return taskLabels[type] ?? type
}
function statusLabel(status: string): string {
  return statusLabels[status] ?? status
}
function taskIcon(type: string): Component {
  switch (type) {
    case 'MEDIA':
      return Film
    case 'FRAMES':
      return Images
    case 'ASR':
      return AudioLines
    case 'VISUAL':
      return ScanSearch
    case 'INDEX':
      return TextSearch
    case 'SUMMARY':
      return Sparkles
    default:
      return Play
  }
}

function ingestLabel(mode: string): string {
  if (mode === 'FILE_UPLOAD') return '本地上传'
  if (mode === 'URL_FETCH') return '链接抓取'
  return mode
}

// The two retrieval tracks open independently once their own artifacts settle
// (§1.2): subtitle needs INDEX DONE plus both source verdicts, visual needs a
// positive generation. Controls stay hidden until then instead of failing at
// the API.
const subtitleReady = computed(() => Boolean(snapshot.value?.tracks?.subtitle))
const visualReady = computed(() => Boolean(snapshot.value?.tracks?.visual))

function jump(url: string | undefined) {
  if (url) window.open(url, '_blank', 'noopener,noreferrer')
}
</script>

<template>
  <div class="detail">
    <div class="topline">
      <button class="back" @click="emit('back')"><ArrowLeft :size="15" />返回</button>
      <span class="sse" :class="'sse-' + sseState" role="status"><i class="sse-dot"></i>{{ sseLabel }}</span>
      <button v-if="sseState === 'retrying' || sseState === 'closed'" class="link" @click="reconnect"><RefreshCw :size="13" />立即重连</button>
      <div class="spacer"></div>
      <button class="link" @click="copyLink"><Copy :size="13" />复制链接</button>
    </div>
    <p v-if="error" class="error" role="alert">{{ error }} <button class="link" @click="error = ''"><X :size="13" />关闭</button></p>

    <section v-if="video" class="card head">
      <div v-if="video.cover_key" class="cover-wrap">
        <img v-if="!coverBroken" class="cover" :src="api.cover(video.id, video.media_ver ?? 0)" :alt="video.title" @error="coverBroken = true" />
        <div v-else class="cover placeholder">封面暂不可用</div>
      </div>
      <div class="title-row">
        <span class="icon-tile"><Film :size="18" /></span>
        <h2>{{ video.title }}</h2>
      </div>
      <p class="meta muted">
        <span class="meta-item">
          <UserRound :size="13" />
          <button type="button" class="creator" @click="emit('openCreator', video.creator_id)">{{ video.creator_name }}</button>
          <a v-if="video.creator_space_url" :href="video.creator_space_url" target="_blank" rel="noreferrer" class="creator-external" aria-label="打开创作者平台主页" title="打开创作者平台主页"><ExternalLink :size="12" /></a>
        </span>
        <span class="meta-item"><Clock3 :size="13" />{{ fmtSeconds(video.duration_sec) }}</span>
        <span class="meta-item">{{ video.ingest_mode === 'FILE_UPLOAD' ? '本地上传' : video.ingest_mode === 'URL_FETCH' ? '链接抓取' : ingestLabel(video.ingest_mode) }}</span>
        <span v-if="video.pub_time" class="meta-item"><CalendarDays :size="13" />{{ video.pub_time.slice(0, 10) }}</span>
        <a v-if="video.source_url" :href="video.source_url" target="_blank" rel="noreferrer" class="src"><ExternalLink :size="13" />原片</a>
      </p>
      <p v-if="video.visual_state === 'OUTDATED'" class="warn">
        画面索引属于旧模型空间（{{ video.visual_model || '未知' }}），与当前激活空间不同：可重做画面索引，或切回原模型。
      </p>
      <div v-if="canWrite || isAdmin" class="ops">
        <button v-if="canWrite && activeTasks" class="danger" :disabled="busy" @click="cancelRunning"><Ban :size="14" />取消当前任务</button>
        <button v-if="canWrite && failedTasks.length" class="retry" :disabled="busy" @click="retryFailed">
          <RotateCcw :size="14" />重试失败任务（{{ failedTasks.length }}）
        </button>
        <template v-if="canWrite">
          <select v-model="redoTarget" aria-label="重做范围">
            <option v-for="t in redoTargets" :key="t" :value="t">{{ redoLabel(t) }}</option>
          </select>
          <button :disabled="busy" @click="redo"><Wand2 :size="14" />重做</button>
        </template>
        <button v-if="isAdmin" class="danger" :disabled="busy" @click="removeVideo"><Trash2 :size="14" />删除归档</button>
      </div>
      <div class="tasks" aria-label="任务状态">
        <span v-for="(status, type) in taskState" :key="type" class="badge"
              :class="status === 'DONE' ? 'ok' : status === 'FAILED' ? 'err' : 'run'"
              :title="taskProgress[type]?.text || ''">
          <component :is="taskIcon(type)" :size="13" />{{ taskLabel(type) }} {{ statusLabel(status) }}<em v-if="taskProgress[type]?.pct" class="task-progress">{{ taskProgress[type].pct }}%</em>
        </span>
      </div>
      <div v-if="video.description || tagList.length" class="meta-block">
        <p v-if="video.description" class="description">{{ video.description }}</p>
        <div v-if="tagList.length" class="tags">
          <span v-for="tag in tagList" :key="tag" class="tag">{{ tag }}</span>
        </div>
      </div>
    </section>

    <section class="card">
      <header class="sec-head">
        <h3><span class="sec-icon"><Sparkles :size="15" /></span>AI 导读</h3>
        <button v-if="canWrite && snapshot && (!snapshot.summary_ver || stale)" class="primary" :disabled="busy || summaryInFlight" @click="regenerate">
          <LoaderCircle v-if="summaryInFlight" class="spin" :size="15" />
          {{ summaryInFlight ? '生成中…' : snapshot.summary_ver ? '重新生成' : '生成 AI 章节导读' }}
        </button>
      </header>
      <p v-if="stale" class="warn">字幕已更新，可重新生成导读。</p>
      <template v-if="summary">
        <p>{{ summary.overall_summary }}</p>
        <ol class="chapters">
          <li v-for="(c, i) in summary.chapters" :key="i">
            <a v-if="c.jump_url" href="#" @click.prevent="jump(c.jump_url)">{{ fmtSeconds(c.start_sec) }}</a>
            <span v-else>{{ fmtSeconds(c.start_sec) }}</span>
            <strong>{{ c.title }}</strong>
            <p class="muted">{{ c.summary }}</p>
          </li>
        </ol>
      </template>
      <p v-else class="muted">尚未生成导读。</p>
    </section>

    <section class="card">
      <h3><span class="sec-icon"><SearchIcon :size="15" /></span>单视频检索</h3>
      <div class="row">
        <div class="input-wrap">
          <SearchIcon :size="15" />
          <input v-model="query" aria-label="单视频检索台词或画面" placeholder="输入台词、梗或报错码；有画面索引时可搜画面" :disabled="busy" @keyup.enter="inVideoMode === 'visual' && visualReady ? searchInsideVisual() : (subtitleReady ? searchInside() : (visualReady && searchInsideVisual()))" />
        </div>
        <select v-if="subtitleReady && visualReady" v-model="inVideoMode" aria-label="检索类型">
          <option value="subtitle">搜台词</option>
          <option value="visual">搜画面</option>
        </select>
        <select v-if="subtitleReady" v-model="inVideoTrack">
          <option value="">全部</option>
          <option value="cc">仅 CC</option>
          <option value="asr">仅 ASR</option>
        </select>
        <button v-if="subtitleReady" :disabled="busy" @click="searchInside"><Captions :size="14" />搜台词</button>
        <button v-if="visualReady" :disabled="busy" @click="searchInsideVisual"><ScanSearch :size="14" />搜画面</button>
      </div>
      <p v-if="!subtitleReady && !visualReady" class="muted">台词索引与画面索引尚未就绪。</p>
      <ul class="hits">
        <li v-for="(h, i) in hits" :key="i">
          <a v-if="h.jump_url" href="#" @click.prevent="jump(h.jump_url)">{{ fmtSeconds(h.start_sec) }} - {{ fmtSeconds(h.end_sec) }}</a>
          <span v-else>{{ fmtSeconds(h.start_sec) }} - {{ fmtSeconds(h.end_sec) }}</span>
          <span class="badge"><component :is="h.track === 'asr' ? AudioLines : Captions" :size="13" />{{ h.track === 'asr' ? 'ASR' : 'CC' }}{{ h.spk ? ' · ' + h.spk : '' }}</span>
          <span class="score"><Gauge :size="13" />{{ h.score.toFixed(3) }}</span>
          <p>{{ highlight(h).before }}<mark>{{ highlight(h).mark }}</mark>{{ highlight(h).after }}</p>
        </li>
      </ul>
      <ul class="hits">
        <li v-for="(h, i) in visualHits" :key="'v' + i">
          <a v-if="h.jump_url" href="#" @click.prevent="jump(h.jump_url)">代表帧 {{ fmtSeconds(h.rep_sec) }}</a>
          <span v-else>代表帧 {{ fmtSeconds(h.rep_sec) }}</span>
          <span class="score"><Gauge :size="13" />{{ h.score.toFixed(3) }}</span>
          <span class="muted">另有 {{ Math.max(0, h.intervals.length - 1) }} 处</span>
        </li>
      </ul>
      <div v-if="(searched && !hits.length) || (searchedVisual && !visualHits.length)" class="empty-state">
        <SearchIcon :size="26" />
        <strong>没有命中</strong>
        <p>换个关键词，或等索引就绪后再试。</p>
      </div>
    </section>
  </div>
</template>

<style scoped>
.detail { display: grid; gap: 16px; }
.topline { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; }
.topline .spacer { flex: 1; }
.topline .back { width: fit-content; }
.sse {
  display: inline-flex; align-items: center; gap: 6px;
  font-size: 11.5px; color: var(--muted); padding: 3px 8px;
  border: 1px solid var(--line); border-radius: 999px; background: rgba(255, 255, 255, .015);
}
.sse-dot { width: 6px; height: 6px; border-radius: 50%; background: #68748c; }
.sse-live { color: var(--ok); border-color: rgba(76, 214, 160, .22); }
.sse-live .sse-dot { background: var(--ok); box-shadow: 0 0 0 3px rgba(76, 214, 160, .12); }
.sse-retrying, .sse-closed { color: var(--warn); border-color: rgba(242, 193, 92, .22); }
.sse-retrying .sse-dot, .sse-closed .sse-dot { background: var(--warn); }
.head { position: relative; overflow: hidden; padding: 20px; }
.head::after {
  content: ""; position: absolute; right: -80px; top: -120px; width: 320px; height: 320px;
  background: radial-gradient(circle, rgba(124, 150, 255, .12), transparent 68%); pointer-events: none;
}
.title-row { display: flex; align-items: flex-start; gap: 10px; position: relative; z-index: 1; }
.title-row .icon-tile { width: 34px; height: 34px; border-radius: 9px; margin-top: 1px; }
.head h2 { margin: 0 0 7px; font-size: 22px; line-height: 1.25; position: relative; z-index: 1; }
.cover-wrap {
  float: right; width: 236px; height: 133px; margin: 0 0 12px 18px;
  border-radius: 10px; overflow: hidden; border: 1px solid var(--line);
  box-shadow: var(--shadow); position: relative; z-index: 1;
}
.cover-wrap .cover { width: 100%; height: 100%; object-fit: cover; display: block; }
.cover-wrap .placeholder { display: grid; place-items: center; height: 100%; color: var(--muted); font-size: 12px; background: var(--cover-bg); }
.meta { display: flex; align-items: center; gap: 12px; flex-wrap: wrap; font-size: 12px; position: relative; z-index: 1; }
.meta-item { display: inline-flex; align-items: center; gap: 4px; }
.meta-item svg { color: var(--muted); }
.src { display: inline-flex; align-items: center; gap: 4px; color: var(--accent); text-decoration: none; }
.creator { padding: 0; border: 0; background: transparent; color: var(--accent); font: inherit; text-decoration: none; cursor: pointer; }
.creator:hover { text-decoration: underline; }
.creator-external { display: inline-flex; align-items: center; color: var(--muted); }
.creator-external:hover { color: var(--accent); }
.meta-block { clear: both; margin-top: 12px; display: grid; gap: 8px; }
.description { margin: 0; color: var(--muted); white-space: pre-wrap; line-height: 1.6; max-height: 8.5em; overflow: auto; font-size: 13px; }
.tags { display: flex; gap: 6px; flex-wrap: wrap; }
.tag { font-size: 11.5px; color: var(--muted); border: 1px solid var(--line); border-radius: 999px; padding: 2px 8px; background: rgba(255, 255, 255, .015); }
.sec-head { display: flex; justify-content: space-between; align-items: center; gap: 12px; }
.sec-head h3, section > h3 { display: flex; align-items: center; gap: 8px; margin: 0 0 12px; font-size: 15px; }
.sec-icon {
  display: inline-grid; place-items: center; width: 26px; height: 26px;
  border-radius: 8px; color: #becbff; background: var(--accent-soft); border: 1px solid rgba(124, 150, 255, .16);
}
.tasks { display: flex; flex-wrap: wrap; gap: 6px; margin-top: 12px; position: relative; z-index: 1; }
.task-progress { font-style: normal; margin-left: 2px; opacity: .78; font-variant-numeric: tabular-nums; }
.ops {
  display: flex; gap: 8px; align-items: center; margin-top: 12px; flex-wrap: wrap;
  padding-top: 12px; border-top: 1px solid var(--line); position: relative; z-index: 1;
}
.retry { border-color: rgba(255, 122, 138, .34); color: var(--err); background: rgba(255, 122, 138, .06); }
.danger { border-color: rgba(255, 122, 138, .34); color: var(--err); background: rgba(255, 122, 138, .06); }
.chapters { list-style: none; padding: 0; display: grid; gap: 10px; margin: 0; }
.chapters li { padding: 2px 0 2px 14px; border-left: 2px solid rgba(124, 150, 255, .24); }
.chapters a { color: var(--accent); font-variant-numeric: tabular-nums; font-size: 12px; text-decoration: none; }
.chapters strong { margin-left: 8px; font-size: 13.5px; }
.chapters p { margin: 4px 0 0; font-size: 13px; line-height: 1.6; }
.row { display: flex; gap: 8px; align-items: stretch; flex-wrap: wrap; }
.row .input-wrap { flex: 1 1 260px; min-width: 180px; }
.row select { flex: 0 0 auto; }
.row button { white-space: nowrap; }
.hits { list-style: none; padding: 0; display: grid; gap: 9px; margin: 12px 0 0; }
.hits li {
  display: flex; align-items: center; gap: 9px; flex-wrap: wrap;
  padding: 11px 12px; border: 1px solid var(--line); border-radius: 10px;
  background: rgba(255, 255, 255, .014);
}
.hits li > p { flex-basis: 100%; margin: 2px 0 0; color: #c6d0e2; font-size: 13px; line-height: 1.65; }
.hits a { display: inline-flex; align-items: center; gap: 4px; color: var(--accent); text-decoration: none; font-variant-numeric: tabular-nums; font-size: 12px; }
.score {
  display: inline-flex; align-items: center; gap: 4px;
  color: var(--accent); font-size: 11px; font-variant-numeric: tabular-nums;
  background: var(--accent-soft); border: 1px solid rgba(124, 150, 255, .16);
  padding: 2px 7px; border-radius: 999px;
}
.warn {
  color: #f5d28f; font-size: 12.5px; line-height: 1.6;
  background: rgba(242, 193, 92, .07); border: 1px solid rgba(242, 193, 92, .18);
  border-radius: 9px; padding: 9px 11px;
}
mark { background: rgba(124, 150, 255, .3); color: inherit; border-radius: 2px; padding: 0 1px; }
.error {
  color: #ffb3bc; font-size: 13px;
  background: rgba(255, 122, 138, .07); border: 1px solid rgba(255, 122, 138, .18);
  border-radius: 10px; padding: 10px 12px;
}
.error .link, .topline .link { display: inline-flex; align-items: center; gap: 4px; background: none; border: none; color: var(--accent); cursor: pointer; padding: 0; }
@media (max-width: 640px) {
  .cover-wrap { float: none; width: 100%; height: 180px; margin: 0 0 14px; }
  .head { padding: 16px; }
  .head h2 { font-size: 19px; }
  .sec-head { align-items: flex-start; gap: 10px; flex-wrap: wrap; }
  .row .input-wrap { flex-basis: 100%; }
  .row button { flex: 1 1 auto; }
}
</style>
