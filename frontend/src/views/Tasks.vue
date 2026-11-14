<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch, type Component } from 'vue'
import { ListTodo, RefreshCw, LoaderCircle, CircleCheck, CircleX, Clock3, Ban, X, RotateCcw, Trash2, ExternalLink, ListChecks, ChevronDown, ChevronUp, ScrollText } from '@lucide/vue'
import { api, type TaskGroup, type TaskLog, type TaskRow } from '../api'
import { toast } from '../toast'
import { friendlyError } from '../errors'
import { confirmDialog } from '../dialog'
import { useRefreshSpin } from '../useRefreshSpin'
import AlertBanner from '../components/AlertBanner.vue'
import EmptyState from '../components/EmptyState.vue'
import PageHeader from '../components/PageHeader.vue'
import Pager from '../components/Pager.vue'
import { Badge, type BadgeVariants } from '../components/ui/badge'
import { Button } from '../components/ui/button'
import { Card } from '../components/ui/card'
import { Skeleton } from '../components/ui/skeleton'

function statusVariant(status: string): BadgeVariants['variant'] {
  switch (status.toLowerCase()) {
    case 'processing':
    case 'running':
      return 'brand'
    case 'done':
      return 'ok'
    case 'failed':
    case 'cancelled':
      return 'err'
    case 'failed_retryable':
      return 'warn'
    default:
      return 'default'
  }
}

const props = defineProps<{ videoId?: number | null }>()
const emit = defineEmits<{ open: [id: number] }>()

const groups = ref<TaskGroup[]>([])
const loading = ref(true)
const error = ref('')
const busy = ref<number | null>(null)
const lastLoaded = ref('')
// Logs are loaded per group on demand; progress arrives with the group list.
const logsOpen = ref<number | null>(null)
const logs = ref<Record<number, TaskLog[]>>({})
const logsLoading = ref(false)
const logsError = ref('')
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

let timer: number | undefined
let seq = 0

const title = computed(() => (props.videoId ? '视频任务' : '任务中心'))
const subtitle = computed(() =>
  props.videoId ? '当前视频的全部任务组，可取消、重试或清理终态记录。' : '所有归档任务的执行状态；每 5 秒自动刷新。',
)

function statusText(status: string): string {
  switch (status) {
    case 'processing':
      return '进行中'
    case 'done':
      return '已完成'
    case 'failed':
      return '失败'
    case 'failed_retryable':
      return '部分失败'
    case 'cancelled':
      return '已取消'
    case 'waiting':
      return '等待'
    case 'pending':
      return '排队'
    case 'running':
      return '运行中'
    default:
      return status
  }
}

function typeText(type: string): string {
  switch (type) {
    case 'FETCH':
      return '媒体抓取'
    case 'DEMUX':
      return '媒体解复用'
    case 'ASR':
      return '语音识别'
    case 'VISUAL':
      return '画面索引'
    case 'SUMMARY':
      return 'AI 导读'
    default:
      return type
  }
}

function statusIcon(status: string): Component {
  switch (status) {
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
    case 'FETCH':
      return '媒体抓取'
    case 'DEMUX':
      return '媒体解复用'
    case 'ASR':
      return '语音识别'
    case 'VISUAL':
      return '画面索引'
    case 'SUMMARY':
      return 'AI 导读'
    default:
      return value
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
  if (row.status === 'FAILED' && row.error_msg) return typeText(row.type) + ' 失败'
  return typeText(row.type) + ' · ' + statusText(row.status.toLowerCase())
}

function memberErrors(g: TaskGroup): string[] {
  return g.members
    .filter((m) => m.error_msg)
    .map((m) => typeText(m.type) + '：' + errorText(m.error_msg ?? ''))
}

const refreshSpin = useRefreshSpin()
const refreshing = computed(() => refreshSpin.spinning.value)

async function manualRefresh() {
  if (loading.value || refreshing.value) return
  await refreshSpin.run(() => load())
}

async function load(silent = false) {
  const current = ++seq
  if (!silent) loading.value = true
  error.value = ''
  try {
    const res = await api.tasks({ videoId: props.videoId ?? undefined, page: page.value, size: PAGE_SIZE })
    if (current !== seq) return
    groups.value = res.items
    total.value = res.total
    page.value = res.page
    lastLoaded.value = new Date().toLocaleTimeString()
  } catch (e) {
    if (current !== seq) return
    error.value = friendlyError(e)
  } finally {
    if (current === seq) loading.value = false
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

async function loadLogs(group: TaskGroup, silent = false) {
  const id = group.group_id
  if (!silent) logsLoading.value = true
  logsError.value = ''
  try {
    const res = await api.taskLogs(id)
    if (logsOpen.value !== id) return
    logs.value = { ...logs.value, [id]: res.items }
  } catch (e) {
    if (logsOpen.value !== id) return
    logsError.value = friendlyError(e)
  } finally {
    if (logsOpen.value === id) logsLoading.value = false
  }
}

function toggleLogs(group: TaskGroup) {
  if (logsOpen.value === group.group_id) {
    logsOpen.value = null
    return
  }
  logsOpen.value = group.group_id
  logsError.value = ''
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

onMounted(() => {
  void load()
  timer = window.setInterval(() => {
    if (document.visibilityState !== 'visible') return
    void load(true)
    const open = groups.value.find((g) => g.group_id === logsOpen.value)
    if (open) void loadLogs(open, true)
  }, 5000)
})
onUnmounted(() => {
  if (timer) window.clearInterval(timer)
})
watch(
  () => props.videoId,
  () => {
    page.value = 1
    void load()
  },
)
</script>

<template>
  <section class="grid gap-4">
    <PageHeader :title="title" :subtitle="subtitle">
      <template #icon><ListTodo :size="19" /></template>
      <template #actions>
        <span
          class="inline-flex h-7 items-center gap-1.5 rounded-full border border-border bg-card px-2.5 text-xs text-muted-foreground tabular-nums transition-opacity"
          :class="{ 'opacity-55': !lastLoaded }"
        >
          <Clock3 :size="13" />{{ lastLoaded || "—" }}
        </span>
        <Button
          type="button"
          variant="outline"
          size="icon"
          :aria-label="refreshing ? '正在刷新' : '刷新任务列表'"
          :aria-busy="refreshing"
          title="刷新"
          @click="manualRefresh"
        >
          <RefreshCw :size="15" :class="refreshing ? 'animate-[spin_0.6s_linear_infinite] text-brand' : ''" />
        </Button>
      </template>
    </PageHeader>

    <AlertBanner v-if="error" tone="err">{{ error }}</AlertBanner>

    <div v-if="loading && !groups.length" class="grid gap-3" aria-busy="true">
      <Skeleton v-for="i in 4" :key="i" class="h-28 rounded-[14px]" />
    </div>

    <EmptyState
      v-else-if="!groups.length"
      title="还没有任务组"
      description="新建归档或重做某个视频后，任务会出现在这里。"
    >
      <template #icon><ListChecks :size="28" /></template>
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
            <Badge :variant="statusVariant(g.status)">
              <component :is="statusIcon(g.status)" :class="{ 'animate-spin': g.status === 'processing' }" :size="12" />
              {{ statusText(g.status) }}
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
            :variant="statusVariant(m.status)"
            class="px-2.5 py-1 text-[11.5px]"
            :title="m.progress_text ? m.progress_text + ' · ' + (m.progress ?? 0) + '%' : m.error_msg ? errorText(m.error_msg) : ''"
          >
            <component :is="statusIcon(m.status.toLowerCase())" :class="{ 'animate-spin': m.status === 'RUNNING' }" :size="12" />
            {{ rowStatus(m) }}
            <em v-if="m.retry_count" class="not-italic text-warn">×{{ m.retry_count }}</em>
            <span v-if="m.status === 'RUNNING' && m.progress" class="text-brand tabular-nums">{{ m.progress }}%</span>
          </Badge>
        </div>

        <AlertBanner v-for="(text, i) in memberErrors(g)" :key="i" tone="err" class="text-xs break-words">
          {{ text }}
        </AlertBanner>

        <div class="flex flex-wrap items-center gap-2 border-t border-border pt-3">
          <Button v-if="active(g)" type="button" variant="outline" size="sm" :disabled="busy === g.group_id" @click="act(g, 'cancel')">
            <X :size="14" />取消
          </Button>
          <Button
            v-if="g.status === 'failed' || g.status === 'failed_retryable'"
            type="button"
            variant="outline"
            size="sm"
            :disabled="busy === g.group_id"
            @click="act(g, 'retry')"
          >
            <RotateCcw :size="14" />重试失败
          </Button>
          <Button v-if="terminal(g)" type="button" variant="outline" size="sm" :disabled="busy === g.group_id" @click="act(g, 'delete')">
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
            <Button type="button" variant="link" size="inline" class="text-xs" :disabled="logsLoading" @click="loadLogs(g)">
              <RefreshCw :size="12" :class="{ 'animate-spin': logsLoading }" />刷新
            </Button>
          </div>
          <AlertBanner v-if="logsError" tone="err" class="text-xs">{{ logsError }}</AlertBanner>
          <p v-else-if="logsLoading && !(logs[g.group_id]?.length)" class="m-0 text-xs text-muted-foreground">加载日志…</p>
          <p v-else-if="!(logs[g.group_id]?.length)" class="m-0 text-xs text-muted-foreground">暂无日志；阶段开始或失败时会记录。</p>
          <ul v-else class="m-0 grid max-h-[260px] list-none gap-1 overflow-auto p-0 text-xs">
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
              <span class="whitespace-nowrap text-brand">{{ typeText(entry.type) }}</span>
              <span
                class="break-words"
                :class="entry.level === 'warn' ? 'text-warn' : entry.level === 'error' ? 'text-err' : 'text-foreground'"
              >
                {{ entry.message }}
              </span>
            </li>
          </ul>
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
