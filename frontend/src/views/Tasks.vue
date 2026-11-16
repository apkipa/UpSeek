<script setup lang="ts">
import { computed, nextTick, onMounted, onUnmounted, ref, watch, type Component } from 'vue'
import { ListTodo, LoaderCircle, CircleCheck, CircleX, Clock3, Ban, X, RotateCcw, Trash2, CheckCheck, ExternalLink, ListChecks, ChevronDown, ChevronUp, ScrollText, ArrowDown, ArrowDownToLine } from '@lucide/vue'
import { api, type TaskGroup, type TaskLog, type TaskRow, type TaskSummaryCounts } from '../api'
import { toast } from '../toast'
import { friendlyError } from '../errors'
import { confirmDialog } from '../dialog'
import { useRefreshSpin } from '../useRefreshSpin'
import { taskStatusLabel, taskStatusVariant, taskTypeLabel } from '../videoMeta'
import AlertBanner from '../components/AlertBanner.vue'
import EmptyState from '../components/EmptyState.vue'
import PageHeader from '../components/PageHeader.vue'
import Pager from '../components/Pager.vue'
import RefreshButton from '../components/RefreshButton.vue'
import { Badge } from '../components/ui/badge'
import { Button } from '../components/ui/button'
import { Card } from '../components/ui/card'
import { Skeleton } from '../components/ui/skeleton'

const props = defineProps<{ videoId?: number | null }>()
const emit = defineEmits<{ open: [id: number] }>()

const groups = ref<TaskGroup[]>([])
const summaryFromApi = ref<TaskSummaryCounts | null>(null)
const loading = ref(true)
const error = ref('')
const busy = ref<number | null>(null)
const batchBusy = ref<'retry' | 'done' | 'all' | null>(null)
const lastLoaded = ref('')
// Logs are loaded per group on demand; progress arrives with the group list.
const logsOpen = ref<number | null>(null)
const logs = ref<Record<number, TaskLog[]>>({})
const logsLoading = ref(false)
const logsError = ref('')
const logsListEl = ref<HTMLElement | null>(null)
const logsPinned = ref(true)
const logsHasUnread = ref(false)
const logsScrollable = ref(false)
let lastLogsScrollTop = 0
const LOGS_BOTTOM_THRESHOLD = 24
// The API paginates by task group. Keep the page on the server so the task
// center can reach groups beyond the first response and auto-refresh still
// preserves the user's position.
const page = ref(1)
const total = ref(0)
const PAGE_SIZE = 20
const totalPages = computed(() => Math.max(1, Math.ceil(total.value / PAGE_SIZE)))

function goPage(target: number) {
  if (target < 1 || target > totalPages.value || target === page.value) return
  page.value = target
  void load()
}

let seq = 0
let fgPending = 0
let logsSeq = 0
let logsFgPending = 0

const title = computed(() => (props.videoId ? '视频任务' : '任务中心'))
const subtitle = computed(() =>
  props.videoId ? '当前视频的全部任务组，可取消、重试或清理终态记录。' : '所有归档任务的执行状态，进度与日志实时推送。',
)

function statusIcon(status: string): Component {
  switch (status.toLowerCase()) {
    case 'processing':
    case 'running':
      return LoaderCircle
    case 'done':
      return CircleCheck
    case 'failed':
    case 'cancelled':
      return CircleX
    case 'failed_retryable':
    case 'waiting':
    case 'pending':
      return Clock3
    default:
      return Ban
  }
}

function entryText(value: string): string {
  switch (value) {
    case 'FILE_UPLOAD':
      return '本地上传'
    case 'URL_FETCH':
      return '链接抓取'
    default:
      return taskTypeLabel(value)
  }
}

function errorText(message: string): string {
  switch (message) {
    case 'sha256_mismatch':
      return '文件校验失败'
    case 'storage_error':
      return '存储写入失败'
    case 'upload_session_lost':
      return '上传会话已失效'
    case 'upstream_failed':
      return '上游阶段失败'
    case 'transfer_stalled':
      return '传输停滞'
    case 'stale_running':
      return '运行超时'
    case 'UPLOAD_ABORT':
      return '上传中断'
    default:
      return message
  }
}

function rowStatus(row: TaskRow): string {
  if (row.status === 'FAILED' && row.error_msg) return taskTypeLabel(row.type) + ' 失败'
  return taskTypeLabel(row.type) + ' · ' + taskStatusLabel(row.status)
}

function memberErrors(g: TaskGroup): string[] {
  return g.members
    .filter((m) => m.error_msg)
    .map((m) => taskTypeLabel(m.type) + '：' + errorText(m.error_msg ?? ''))
}

const refreshSpin = useRefreshSpin()
const refreshing = computed(() => refreshSpin.spinning.value)
const logsRefreshSpin = useRefreshSpin()
const logsRefreshing = computed(() => logsRefreshSpin.spinning.value)

async function manualRefresh() {
  if (loading.value || refreshing.value) return
  await refreshSpin.run(() => load())
}

async function refreshLogs(group: TaskGroup) {
  if (logsLoading.value || logsRefreshing.value) return
  await logsRefreshSpin.run(() => loadLogs(group))
}

async function load(silent = false) {
  const current = ++seq
  if (!silent) {
    fgPending++
    loading.value = true
  }
  error.value = ''
  try {
    const res = await api.tasks({ videoId: props.videoId ?? undefined, page: page.value, size: PAGE_SIZE })
    if (current !== seq) return
    groups.value = res.items
    total.value = res.total
    page.value = res.page
    summaryFromApi.value = res.summary ?? null
    lastLoaded.value = new Date().toLocaleTimeString()
  } catch (e) {
    if (current !== seq) return
    error.value = friendlyError(e)
  } finally {
    if (!silent && --fgPending <= 0) {
      fgPending = 0
      loading.value = false
    }
  }
}

function groupProgress(g: TaskGroup): { pct: number; text: string } {
  // Only the running member owns a live percentage; another member's last
  // reported value would be stale here (for example 100 from a finished stage
  // while the next stage is still queued).
  const source = g.members.filter((m) => m.status === 'RUNNING')
  if (!source.length) return { pct: 0, text: '' }
  const pct = Math.max(...source.map((m) => m.progress ?? 0))
  const text = source.find((m) => m.progress_text)?.progress_text ?? ''
  return { pct, text }
}

function setLogsListEl(el: unknown) {
  logsListEl.value = el instanceof HTMLElement ? el : null
}

function isNearLogsBottom(el: HTMLElement): boolean {
  return el.scrollHeight - el.scrollTop - el.clientHeight <= LOGS_BOTTOM_THRESHOLD
}

function syncLogsScrollable() {
  const el = logsListEl.value
  logsScrollable.value = Boolean(el && el.scrollHeight > el.clientHeight + 2)
}

function scrollLogsToBottom() {
  logsPinned.value = true
  logsHasUnread.value = false
  const el = logsListEl.value
  if (!el) return
  el.scrollTop = el.scrollHeight
  lastLogsScrollTop = el.scrollTop
  syncLogsScrollable()
}

function resetLogsScrollState() {
  logsPinned.value = true
  logsHasUnread.value = false
  logsScrollable.value = false
  lastLogsScrollTop = 0
}

function toggleLogsPin() {
  if (logsPinned.value) {
    logsPinned.value = false
    syncLogsScrollable()
  } else {
    scrollLogsToBottom()
  }
}

function onLogsScroll() {
  const el = logsListEl.value
  if (!el) return
  syncLogsScrollable()
  const cur = el.scrollTop
  if (isNearLogsBottom(el)) {
    logsPinned.value = true
    logsHasUnread.value = false
  } else if (cur < lastLogsScrollTop) {
    logsPinned.value = false
  }
  lastLogsScrollTop = cur
}

function evictGroupLogs(groupId: number) {
  if (logsOpen.value === groupId) {
    logsOpen.value = null
    logsError.value = ''
    resetLogsScrollState()
  }
  if (groupId in logs.value) {
    const next = { ...logs.value }
    delete next[groupId]
    logs.value = next
  }
}

async function loadLogs(group: TaskGroup, silent = false) {
  const id = group.group_id
  const current = ++logsSeq
  if (!silent) {
    logsFgPending++
    logsLoading.value = true
  }
  logsError.value = ''
  try {
    const res = await api.taskLogs(id)
    if (current !== logsSeq || logsOpen.value !== id) return
    const prev = logs.value[id] ?? []
    const prevLastId = prev.length ? prev[prev.length - 1].id : null
    const nextLastId = res.items.length ? res.items[res.items.length - 1].id : null
    const appended = res.items.length > 0 && (res.items.length > prev.length || nextLastId !== prevLastId)
    logs.value = { ...logs.value, [id]: res.items }
    await nextTick()
    if (logsOpen.value !== id) return
    syncLogsScrollable()
    if (logsPinned.value) {
      scrollLogsToBottom()
    } else if (appended) {
      logsHasUnread.value = true
    }
  } catch (e) {
    if (current !== logsSeq || logsOpen.value !== id) return
    logsError.value = friendlyError(e)
  } finally {
    if (!silent && --logsFgPending <= 0) {
      logsFgPending = 0
      logsLoading.value = false
    }
  }
}

function toggleLogs(group: TaskGroup) {
  if (logsOpen.value === group.group_id) {
    logsOpen.value = null
    logsError.value = ''
    resetLogsScrollState()
    return
  }
  logsOpen.value = group.group_id
  logsError.value = ''
  resetLogsScrollState()
  void nextTick(() => {
    if (logsOpen.value === group.group_id) scrollLogsToBottom()
  })
  void loadLogs(group)
}

function logTime(value: string): string {
  if (!value) return ''
  const d = new Date(value)
  return Number.isNaN(d.getTime()) ? value : d.toLocaleTimeString('zh-CN', { hour12: false })
}

async function act(group: TaskGroup, kind: 'cancel' | 'retry' | 'delete') {
  if (kind === 'cancel') {
    const confirmed = await confirmDialog({
      title: '取消任务组',
      message: '取消该任务组？正在运行的阶段会收到取消标记，已完成的产物会保留。',
      confirmText: '取消任务',
      danger: true,
    })
    if (!confirmed) return
  }
  if (kind === 'delete') {
    const confirmed = await confirmDialog({
      title: '删除任务记录',
      message: '删除该任务组的记录？只允许删除全部终态的任务组，已生成的媒体和索引不会删除。',
      confirmText: '删除记录',
      danger: true,
    })
    if (!confirmed) return
  }
  busy.value = group.group_id
  error.value = ''
  try {
    if (kind === 'cancel') {
      const res = await api.cancelTask(group.group_id)
      toast('已取消 ' + res.cancelled + ' 个任务', 'ok')
    } else if (kind === 'retry') {
      const res = await api.retryTask(group.group_id)
      toast('已重新排队 ' + res.reset.length + ' 个任务', 'ok')
    } else {
      await api.deleteTask(group.group_id)
      evictGroupLogs(group.group_id)
      toast('任务组记录已删除', 'ok')
    }
    await load(true)
  } catch (e) {
    error.value = friendlyError(e)
    toast(error.value, 'error')
  } finally {
    busy.value = null
  }
}

function open(group: TaskGroup) {
  if (group.video_item_id) emit('open', group.video_item_id)
}

function ts(value: string): string {
  if (!value) return ''
  const d = new Date(value)
  return Number.isNaN(d.getTime()) ? value : d.toLocaleString('zh-CN', { year: 'numeric', month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', hour12: false })
}

function active(group: TaskGroup): boolean {
  return group.status === 'processing'
}

function terminal(group: TaskGroup): boolean {
  return !active(group)
}

const summaryCounts = computed<TaskSummaryCounts>(() => {
  if (summaryFromApi.value) return summaryFromApi.value
  let processing = 0
  let retryable = 0
  let done = 0
  let term = 0
  for (const g of groups.value) {
    if (active(g)) {
      processing++
    } else {
      term++
      if (g.status === 'done') done++
      if (g.status === 'failed_retryable') retryable++
    }
  }
  return { processing, retryable, done, terminal: term }
})

const anyBusy = computed(() => busy.value !== null || batchBusy.value !== null)

async function batchRetryFailed() {
  const n = summaryCounts.value.retryable
  if (n <= 0 || anyBusy.value) return
  const confirmed = await confirmDialog({
    title: '批量重试失败项',
    message: `重新排队全部 ${n} 个可重试的失败任务组？`,
    confirmText: '重试失败项',
  })
  if (!confirmed) return
  batchBusy.value = 'retry'
  error.value = ''
  try {
    const res = await api.retryFailedTasks(props.videoId ?? undefined)
    toast(`已重新排队 ${res.retried_groups} 个任务组（${res.reset_tasks} 个任务）`, 'ok')
    await load(true)
  } catch (e) {
    error.value = friendlyError(e)
    toast(error.value, 'error')
  } finally {
    batchBusy.value = null
  }
}

async function batchCleanup(scope: 'done' | 'all') {
  const n = scope === 'done' ? summaryCounts.value.done : summaryCounts.value.terminal
  if (n <= 0 || anyBusy.value) return
  const confirmed = await confirmDialog(
    scope === 'done'
      ? {
          title: '清理成功项',
          message: `清理全部 ${n} 个已完成的任务组记录？已生成的媒体和检索索引不会受影响。`,
          confirmText: '清理成功项',
        }
      : {
          title: '全部清理已结束记录',
          message: `清理全部 ${n} 个已结束（含成功、失败、已取消）的任务组记录？正在运行的任务组会保留，已生成的媒体和检索索引不会删除。`,
          confirmText: '全部清理',
          danger: true,
        },
  )
  if (!confirmed) return
  batchBusy.value = scope
  error.value = ''
  try {
    const openGroupBefore = logsOpen.value !== null ? groups.value.find((g) => g.group_id === logsOpen.value) : undefined
    const res = await api.cleanupTasks(scope, props.videoId ?? undefined)
    if (scope === 'all') {
      logsOpen.value = null
      logsError.value = ''
      resetLogsScrollState()
      logs.value = {}
    } else if (openGroupBefore?.status === 'done') {
      evictGroupLogs(openGroupBefore.group_id)
    }
    page.value = 1
    toast(
      scope === 'done'
        ? `已清理 ${res.deleted_groups} 个成功任务组记录`
        : `已清理 ${res.deleted_groups} 个已结束任务组记录`,
      'ok',
    )
    await runLiveRefresh()
    if (logsOpen.value !== null && !groups.value.some((g) => g.group_id === logsOpen.value)) {
      logsOpen.value = null
      logsError.value = ''
      resetLogsScrollState()
    }
  } catch (e) {
    error.value = friendlyError(e)
    toast(error.value, 'error')
  } finally {
    batchBusy.value = null
  }
}

const sseState = ref<'connecting' | 'live' | 'retrying' | 'closed'>('connecting')
const retryCount = ref(0)
const sseDegraded = computed(() => sseState.value === 'retrying' || sseState.value === 'closed')
const sseLabel = computed(() =>
  sseState.value === 'retrying' ? '连接中断，正在重连' : '实时连接已停止',
)

let source: EventSource | null = null
let disposed = false
let retryTimer: number | undefined
let fallbackTimer: number | undefined
let liveRefreshRunning = false
let liveRefreshQueued = false
let dirtyWhileHidden = false
let forceCatchup = false

async function runLiveRefresh() {
  if (disposed) return
  if (liveRefreshRunning) {
    liveRefreshQueued = true
    return
  }
  liveRefreshRunning = true
  try {
    do {
      liveRefreshQueued = false
      await load(true)
      const open = logsOpen.value !== null ? groups.value.find((g) => g.group_id === logsOpen.value) : undefined
      if (open) await loadLogs(open, true)
    } while (liveRefreshQueued && !disposed)
  } finally {
    liveRefreshRunning = false
  }
}

function scheduleLiveRefresh() {
  if (disposed) return
  if (typeof document !== 'undefined' && document.visibilityState === 'hidden') {
    dirtyWhileHidden = true
    return
  }
  void runLiveRefresh()
}

function onVisibilityChange() {
  if (document.visibilityState === 'visible' && dirtyWhileHidden) {
    dirtyWhileHidden = false
    void runLiveRefresh()
  }
}

function startFallbackPolling() {
  if (fallbackTimer !== undefined) return
  fallbackTimer = window.setInterval(() => {
    if (!disposed && sseState.value !== 'live') scheduleLiveRefresh()
  }, 5000)
}

function stopFallbackPolling() {
  if (fallbackTimer !== undefined) {
    window.clearInterval(fallbackTimer)
    fallbackTimer = undefined
  }
}

function closeSource() {
  if (retryTimer !== undefined) {
    window.clearTimeout(retryTimer)
    retryTimer = undefined
  }
  stopFallbackPolling()
  source?.close()
  source = null
}

function markLive() {
  const recovered = forceCatchup || retryCount.value > 0 || sseState.value === 'retrying'
  forceCatchup = false
  sseState.value = 'live'
  retryCount.value = 0
  stopFallbackPolling()
  if (recovered) scheduleLiveRefresh()
}

function openSource() {
  if (disposed) return
  if (retryTimer !== undefined) {
    window.clearTimeout(retryTimer)
    retryTimer = undefined
  }
  source?.close()
  if (typeof EventSource === 'undefined') {
    sseState.value = 'closed'
    startFallbackPolling()
    return
  }
  sseState.value = 'connecting'
  const qs = props.videoId ? '?video_item_id=' + encodeURIComponent(String(props.videoId)) : ''
  const es = new EventSource('/api/v1/tasks/events' + qs)
  source = es
  es.onopen = () => {
    if (disposed || source !== es) return
    markLive()
  }
  es.addEventListener('ready', () => {
    if (disposed || source !== es) return
    markLive()
  })
  es.addEventListener('change', () => {
    if (disposed || source !== es) return
    sseState.value = 'live'
    scheduleLiveRefresh()
  })
  es.onerror = () => {
    if (disposed || source !== es) return
    es.close()
    source = null
    sseState.value = 'retrying'
    retryCount.value++
    if (retryCount.value > 8) {
      sseState.value = 'closed'
      scheduleLiveRefresh()
      startFallbackPolling()
      return
    }
    retryTimer = window.setTimeout(() => {
      if (!disposed) openSource()
    }, Math.min(15000, 2000 * retryCount.value))
  }
}

function reconnect() {
  forceCatchup = true
  retryCount.value = 0
  openSource()
  scheduleLiveRefresh()
}

onMounted(() => {
  document.addEventListener('visibilitychange', onVisibilityChange)
  openSource()
  void load()
})
onUnmounted(() => {
  disposed = true
  document.removeEventListener('visibilitychange', onVisibilityChange)
  closeSource()
  sseState.value = 'closed'
})
watch(
  () => props.videoId,
  () => {
    page.value = 1
    retryCount.value = 0
    forceCatchup = false
    dirtyWhileHidden = false
    groups.value = []
    total.value = 0
    summaryFromApi.value = null
    logsOpen.value = null
    logsError.value = ''
    resetLogsScrollState()
    error.value = ''
    closeSource()
    openSource()
    void load()
  },
)
</script>

<template>
  <section class="grid min-w-0 gap-4">
    <PageHeader :title="title" :subtitle="subtitle">
      <template #icon><ListTodo :size="19" /></template>
      <template #actions>
        <template v-if="total > 0 || groups.length > 0">
          <Button
            type="button"
            variant="outline"
            size="sm"
            :disabled="anyBusy || summaryCounts.retryable === 0"
            @click="batchRetryFailed"
          >
            <LoaderCircle v-if="batchBusy === 'retry'" :size="14" class="animate-spin" />
            <RotateCcw v-else :size="14" />
            重试失败项<span v-if="summaryCounts.retryable > 0" class="tabular-nums opacity-80">({{ summaryCounts.retryable }})</span>
          </Button>
          <Button
            type="button"
            variant="outline"
            size="sm"
            :disabled="anyBusy || summaryCounts.done === 0"
            @click="batchCleanup('done')"
          >
            <LoaderCircle v-if="batchBusy === 'done'" :size="14" class="animate-spin" />
            <CheckCheck v-else :size="14" />
            清理成功项<span v-if="summaryCounts.done > 0" class="tabular-nums opacity-80">({{ summaryCounts.done }})</span>
          </Button>
          <Button
            type="button"
            variant="danger-outline"
            size="sm"
            :disabled="anyBusy || summaryCounts.terminal === 0"
            @click="batchCleanup('all')"
          >
            <LoaderCircle v-if="batchBusy === 'all'" :size="14" class="animate-spin" />
            <Trash2 v-else :size="14" />
            全部清理<span v-if="summaryCounts.terminal > 0" class="tabular-nums opacity-80">({{ summaryCounts.terminal }})</span>
          </Button>
          <span class="mx-0.5 h-4 w-px bg-border max-[640px]:hidden" aria-hidden="true" />
        </template>
        <template v-if="sseDegraded">
          <span
            role="status"
            class="inline-flex h-7 items-center gap-1.5 rounded-full border border-warn/25 bg-warn/8 px-2.5 text-xs text-warn"
          >
            <i class="size-1.5 rounded-full bg-warn" />
            {{ sseLabel }}
          </span>
          <Button
            v-if="sseState === 'closed'"
            type="button"
            variant="ghost"
            size="xs"
            @click="reconnect"
          >
            <RotateCcw :size="12" />重连
          </Button>
        </template>
        <span
          class="inline-flex h-7 items-center gap-1.5 rounded-full border border-border bg-card px-2.5 text-xs text-muted-foreground tabular-nums transition-opacity"
          :class="{ 'opacity-55': !lastLoaded }"
          :title="sseState === 'live' ? '实时连接正常' : undefined"
        >
          <i v-if="sseState === 'live'" class="size-1.5 rounded-full bg-ok" aria-hidden="true" />
          <Clock3 v-else :size="13" />{{ lastLoaded || "—" }}
        </span>
        <RefreshButton
          :spinning="refreshing"
          :disabled="(loading && !refreshing) || anyBusy"
          label="刷新任务列表"
          @click="manualRefresh"
        />
      </template>
    </PageHeader>

    <AlertBanner v-if="error" tone="err">
      <span>{{ error }}</span>
      <Button type="button" variant="link" size="inline" @click="manualRefresh">重试</Button>
    </AlertBanner>

    <div v-if="loading && !groups.length" class="grid gap-3" aria-busy="true">
      <Skeleton v-for="i in 4" :key="i" class="h-28 rounded-[14px]" />
    </div>

    <EmptyState
      v-else-if="!groups.length"
      title="还没有任务组"
      description="新建归档或重做某个视频后，任务会出现在这里。"
    >
      <template #icon><ListChecks /></template>
    </EmptyState>

    <ul v-else class="m-0 grid list-none gap-3 p-0 [overflow-anchor:none]">
      <Card v-for="g in groups" :key="g.group_id" as="li" class="grid gap-3 px-[18px] py-4 max-[760px]:p-3.5">
        <div class="flex flex-wrap justify-between gap-3">
          <div class="flex flex-wrap items-center gap-2">
            <a
              v-if="g.video_item_id"
              href="#"
              class="text-[14px] font-semibold text-foreground hover:text-brand hover:underline"
              @click.prevent="open(g)"
            >
              {{ g.title || "视频 #" + g.video_item_id }}
            </a>
            <span v-else class="text-[14px] text-muted-foreground">未关联视频</span>
            <span class="text-[13px] text-muted-foreground"> · {{ g.creator_name || "未知创作者" }}</span>
            <Badge :variant="taskStatusVariant(g.status)">
              <component :is="statusIcon(g.status)" :class="{ 'animate-spin': g.status === 'processing' }" :size="12" />
              {{ taskStatusLabel(g.status) }}
            </Badge>
          </div>
          <div class="flex flex-wrap gap-2.5 text-xs text-muted-foreground tabular-nums">
            <span>组 #{{ g.group_id }}</span>
            <span v-if="g.entry_type">{{ entryText(g.entry_type) }}</span>
            <span v-if="g.updated_at">{{ ts(g.updated_at) }}</span>
          </div>
        </div>

        <div v-if="active(g)" class="grid gap-1.5">
          <div class="flex justify-between gap-2.5 text-xs text-muted-foreground">
            <span>{{ groupProgress(g).text || "等待阶段上报进度" }}</span>
            <strong class="text-brand tabular-nums">{{ groupProgress(g).pct }}%</strong>
          </div>
          <div class="h-1.5 overflow-hidden rounded-full bg-border" role="progressbar" :aria-valuenow="groupProgress(g).pct" aria-valuemin="0" aria-valuemax="100">
            <span
              class="block h-full rounded-full bg-[image:linear-gradient(90deg,var(--accent),var(--ok))] transition-[width] duration-300"
              :style="{ width: Math.max(2, groupProgress(g).pct) + '%' }"
            />
          </div>
        </div>

        <div class="flex flex-wrap gap-1.5">
          <Badge
            v-for="m in g.members"
            :key="m.id"
            :variant="taskStatusVariant(m.status)"
            class="px-2.5 py-1 text-[11.5px]"
            :title="m.progress_text ? m.progress_text + ' · ' + (m.progress ?? 0) + '%' : m.error_msg ? errorText(m.error_msg) : ''"
          >
            <component :is="statusIcon(m.status)" :class="{ 'animate-spin': m.status === 'RUNNING' }" :size="12" />
            {{ rowStatus(m) }}
            <em v-if="m.retry_count" class="not-italic text-warn">×{{ m.retry_count }}</em>
            <span v-if="m.status === 'RUNNING' && m.progress" class="text-brand tabular-nums">{{ m.progress }}%</span>
          </Badge>
        </div>

        <AlertBanner v-for="(text, i) in memberErrors(g)" :key="i" tone="err" class="break-words">
          {{ text }}
        </AlertBanner>

        <div class="flex flex-wrap items-center gap-2 border-t border-border pt-3">
          <Button v-if="active(g)" type="button" variant="outline" size="sm" :disabled="anyBusy" @click="act(g, 'cancel')">
            <X :size="14" />取消
          </Button>
          <Button
            v-if="g.status === 'failed_retryable'"
            type="button"
            variant="outline"
            size="sm"
            :disabled="anyBusy"
            @click="act(g, 'retry')"
          >
            <RotateCcw :size="14" />重试失败
          </Button>
          <Button v-if="terminal(g)" type="button" variant="outline" size="sm" :disabled="anyBusy" @click="act(g, 'delete')">
            <Trash2 :size="14" />删除记录
          </Button>
          <Button type="button" variant="link" size="inline" class="text-xs" :aria-expanded="logsOpen === g.group_id" @click="toggleLogs(g)">
            <ScrollText :size="13" />{{ logsOpen === g.group_id ? "收起日志" : "运行日志" }}
            <ChevronUp v-if="logsOpen === g.group_id" :size="13" /><ChevronDown v-else :size="13" />
          </Button>
          <Button v-if="g.video_item_id" type="button" variant="link" size="inline" class="text-xs" @click="open(g)">
            <ExternalLink :size="13" />查看视频
          </Button>
        </div>

        <div v-if="logsOpen === g.group_id" class="grid gap-2 border-t border-dashed border-border pt-2.5">
          <div class="flex items-center justify-between gap-2.5 text-xs text-muted-foreground">
            <span class="inline-flex items-center gap-1.5"><ScrollText :size="13" />任务日志</span>
            <div class="inline-flex items-center gap-2">
              <button
                v-if="logs[g.group_id]?.length"
                type="button"
                class="inline-flex h-6 items-center gap-1 rounded-full border px-2 text-[11px] transition-colors"
                :class="logsPinned
                  ? 'border-brand/30 bg-brand-soft text-brand'
                  : 'border-border bg-card text-muted-foreground hover:text-foreground'"
                :aria-pressed="logsPinned"
                @click="toggleLogsPin"
              >
                <ArrowDownToLine :size="11" />
                {{ logsPinned ? "跟随底部" : "已暂停跟随" }}
              </button>
              <RefreshButton
                inline
                :spinning="logsRefreshing"
                :disabled="logsLoading && !logsRefreshing"
                label="刷新任务日志"
                @click="refreshLogs(g)"
              />
            </div>
          </div>
          <AlertBanner v-if="logsError" tone="err">{{ logsError }}</AlertBanner>
          <p v-else-if="logsLoading && !(logs[g.group_id]?.length)" class="m-0 text-xs text-muted-foreground">加载日志…</p>
          <p v-else-if="!(logs[g.group_id]?.length)" class="m-0 text-xs text-muted-foreground">暂无日志；阶段开始或失败时会记录。</p>
          <div v-else class="relative">
            <ul
              :ref="setLogsListEl"
              class="m-0 grid max-h-[260px] list-none gap-1 overflow-auto p-0 text-xs [overflow-anchor:none]"
              @scroll.passive="onLogsScroll"
            >
              <li
                v-for="entry in logs[g.group_id]"
                :key="entry.id"
                class="grid grid-cols-[62px_84px_1fr] items-baseline gap-2 rounded-[7px] px-2 py-1 max-[760px]:grid-cols-[52px_66px_1fr] max-[760px]:gap-1.5"
                :class="entry.level === 'warn'
                  ? 'bg-warn/8'
                  : entry.level === 'error'
                    ? 'bg-err/8'
                    : 'bg-surface-subtle'"
              >
                <time class="text-muted-foreground tabular-nums">{{ logTime(entry.created_at) }}</time>
                <span class="whitespace-nowrap text-brand">{{ taskTypeLabel(entry.type) }}</span>
                <span
                  class="break-words"
                  :class="entry.level === 'warn' ? 'text-warn' : entry.level === 'error' ? 'text-err' : 'text-foreground'"
                >
                  {{ entry.message }}
                </span>
              </li>
            </ul>
            <button
              v-if="!logsPinned && logsScrollable"
              type="button"
              class="absolute right-2 bottom-2 inline-flex h-7 items-center gap-1.5 rounded-full border border-brand/40 bg-card/95 px-2.5 text-[11px] font-medium text-brand shadow-[var(--shadow-sm)] backdrop-blur-sm transition-colors hover:bg-brand-soft"
              aria-label="回到底部并锁定跟随"
              @click="scrollLogsToBottom"
            >
              <span v-if="logsHasUnread" class="size-1.5 rounded-full bg-brand" aria-hidden="true" />
              <ArrowDown :size="12" />
              {{ logsHasUnread ? "有新日志 · 回到底部" : "回到底部" }}
            </button>
          </div>
        </div>
      </Card>
    </ul>

    <Pager
      v-if="total > 0"
      :page="page"
      :page-count="totalPages"
      :disabled="loading"
      :summary="'共 ' + total + ' 组'"
      @change="goPage"
    />
  </section>
</template>
