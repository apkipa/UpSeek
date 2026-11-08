<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch, type Component } from 'vue'
import { ListTodo, RefreshCw, LoaderCircle, CircleCheck, CircleX, Clock3, Ban, X, RotateCcw, Trash2, ExternalLink, ListChecks, ChevronLeft, ChevronRight, ChevronDown, ChevronUp, ScrollText } from '@lucide/vue'
import { api, type TaskGroup, type TaskLog, type TaskRow } from '../api'
import { toast } from '../toast'
import { friendlyError } from '../errors'
import { confirmDialog } from '../dialog'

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

function prevPage() {
  if (page.value > 1) {
    page.value--
    void load()
  }
}
function nextPage() {
  if (page.value < totalPages.value) {
    page.value++
    void load()
  }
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
    case 'MEDIA':
      return '媒体'
    case 'FRAMES':
      return '抽帧'
    case 'ASR':
      return '语音识别'
    case 'VISUAL':
      return '画面索引'
    case 'INDEX':
      return '台词索引'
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
    case 'MEDIA':
      return '媒体处理'
    case 'FRAMES':
      return '抽帧'
    case 'ASR':
      return '语音识别'
    case 'VISUAL':
      return '画面索引'
    case 'INDEX':
      return '台词索引'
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
  <section class="tasks">
    <header class="page-head">
      <div class="title">
        <span class="icon-tile"><ListTodo :size="19" /></span>
        <div>
          <h2>{{ title }}</h2>
          <p>{{ subtitle }}</p>
        </div>
      </div>
      <div class="head-actions">
        <span v-if="lastLoaded" class="count-pill"><Clock3 :size="13" />{{ lastLoaded }}</span>
        <button :disabled="loading" @click="load()">
          <RefreshCw :size="15" :class="{ spin: loading }" />{{ loading ? '刷新中…' : '刷新' }}
        </button>
      </div>
    </header>

    <p v-if="error" class="error" role="alert">{{ error }}</p>
    <div v-if="loading && !groups.length" class="skeleton-list" aria-busy="true">
      <div v-for="i in 4" :key="i" class="skeleton card"></div>
    </div>
    <div v-else-if="!groups.length" class="empty-state">
      <ListChecks :size="28" />
      <strong>还没有任务组</strong>
      <p>新建归档或重做某个视频后，任务会出现在这里。</p>
    </div>

    <ul v-else class="group-list">
      <li v-for="g in groups" :key="g.group_id" class="card group">
        <div class="group-head">
          <div class="group-title">
            <a v-if="g.video_item_id" href="#" @click.prevent="open(g)">{{ g.title || '视频 #' + g.video_item_id }}</a>
            <span v-else class="muted">未关联视频</span>
            <span class="muted"> · {{ g.creator_name || '未知创作者' }}</span>
            <span class="badge" :class="'status-' + g.status">
              <component :is="statusIcon(g.status)" :class="{ spin: g.status === 'processing' }" :size="13" />{{ statusText(g.status) }}
            </span>
          </div>
          <div class="group-meta muted small">
            <span>组 #{{ g.group_id }}</span>
            <span v-if="g.entry_type">{{ entryText(g.entry_type) }}</span>
            <span v-if="g.updated_at">{{ ts(g.updated_at) }}</span>
          </div>
        </div>

        <div v-if="active(g)" class="progress-block">
          <div class="progress-head">
            <span>{{ groupProgress(g).text || '等待阶段上报进度' }}</span>
            <strong>{{ groupProgress(g).pct }}%</strong>
          </div>
          <div class="progress-track" role="progressbar" :aria-valuenow="groupProgress(g).pct" aria-valuemin="0" aria-valuemax="100">
            <span :style="{ width: Math.max(2, groupProgress(g).pct) + '%' }" />
          </div>
        </div>

        <div class="members">
          <span v-for="m in g.members" :key="m.id" class="member" :class="'status-' + m.status.toLowerCase()" :title="m.progress_text ? m.progress_text + ' · ' + (m.progress ?? 0) + '%' : m.error_msg ? errorText(m.error_msg) : ''">
            <component :is="statusIcon(m.status.toLowerCase())" :class="{ spin: m.status === 'RUNNING' }" :size="12" />{{ rowStatus(m) }}<em v-if="m.retry_count"> ×{{ m.retry_count }}</em><span v-if="m.status === 'RUNNING' && m.progress" class="member-pct">{{ m.progress }}%</span>
          </span>
        </div>
        <p v-for="(text, i) in memberErrors(g)" :key="i" class="member-error">{{ text }}</p>

        <div class="group-actions">
          <button v-if="active(g)" :disabled="busy === g.group_id" @click="act(g, 'cancel')"><X :size="14" />取消</button>
          <button v-if="g.status === 'failed' || g.status === 'failed_retryable'" :disabled="busy === g.group_id" @click="act(g, 'retry')"><RotateCcw :size="14" />重试失败</button>
          <button v-if="terminal(g)" :disabled="busy === g.group_id" @click="act(g, 'delete')"><Trash2 :size="14" />删除记录</button>
          <button class="link" :aria-expanded="logsOpen === g.group_id" @click="toggleLogs(g)">
            <ScrollText :size="13" />{{ logsOpen === g.group_id ? '收起日志' : '运行日志' }}
            <ChevronUp v-if="logsOpen === g.group_id" :size="13" /><ChevronDown v-else :size="13" />
          </button>
          <button v-if="g.video_item_id" class="link" @click="open(g)"><ExternalLink :size="13" />查看视频</button>
        </div>

        <div v-if="logsOpen === g.group_id" class="logs">
          <div class="logs-head">
            <span><ScrollText :size="13" />任务日志</span>
            <button class="link" :disabled="logsLoading" @click="loadLogs(g)"><RefreshCw :size="12" :class="{ spin: logsLoading }" />刷新</button>
          </div>
          <p v-if="logsError" class="member-error">{{ logsError }}</p>
          <p v-else-if="logsLoading && !(logs[g.group_id]?.length)" class="muted small">加载日志…</p>
          <p v-else-if="!(logs[g.group_id]?.length)" class="muted small">暂无日志；阶段开始或失败时会记录。</p>
          <ul v-else class="log-list">
            <li v-for="entry in logs[g.group_id]" :key="entry.id" :class="'log-' + entry.level">
              <time>{{ logTime(entry.created_at) }}</time>
              <span class="log-type">{{ typeText(entry.type) }}</span>
              <span class="log-msg">{{ entry.message }}</span>
            </li>
          </ul>
        </div>
      </li>
    </ul>
    <div v-if="totalPages > 1" class="pager">
      <button :disabled="page <= 1" @click="prevPage"><ChevronLeft :size="14" />上一页</button>
      <span class="count-pill">第 {{ page }} / {{ totalPages }} 页 · 共 {{ total }} 组</span>
      <button :disabled="page >= totalPages" @click="nextPage">下一页<ChevronRight :size="14" /></button>
    </div>
  </section>
</template>

<style scoped>
.tasks { display: grid; gap: 16px; }
.head-actions { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; }
.group-list { list-style: none; margin: 0; padding: 0; display: grid; gap: 12px; }
.pager { display: flex; justify-content: center; align-items: center; gap: 12px; flex-wrap: wrap; margin-top: 4px; }
.pager button { min-width: 94px; }
.group { display: grid; gap: 12px; padding: 16px 18px; }
.group-head { display: flex; justify-content: space-between; gap: 12px; flex-wrap: wrap; }
.group-title { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
.group-title a { color: inherit; text-decoration: none; font-weight: 600; font-size: 14px; }
.group-title a:hover { color: var(--accent); }
.group-meta { display: flex; gap: 10px; flex-wrap: wrap; font-variant-numeric: tabular-nums; }
.members { display: flex; flex-wrap: wrap; gap: 6px; }
.member {
  display: inline-flex; align-items: center; gap: 4px;
  border: 1px solid var(--line); border-radius: 999px; padding: 3px 9px;
  font-size: 11.5px; color: var(--muted); background: rgba(255, 255, 255, .015);
}
.member svg { flex: 0 0 auto; }
.member em { font-style: normal; color: var(--warn); }
.member-pct { color: var(--accent); font-variant-numeric: tabular-nums; }
.progress-block { display: grid; gap: 5px; }
.progress-head { display: flex; justify-content: space-between; gap: 10px; font-size: 12px; color: var(--muted); }
.progress-head strong { color: var(--accent); font-variant-numeric: tabular-nums; }
.progress-track { height: 6px; border-radius: 999px; background: var(--line); overflow: hidden; }
.progress-track span { display: block; height: 100%; border-radius: inherit; background: linear-gradient(90deg, var(--accent), var(--ok)); transition: width .35s ease; }
.logs { display: grid; gap: 8px; border-top: 1px dashed var(--line); padding-top: 10px; }
.logs-head { display: flex; justify-content: space-between; align-items: center; gap: 10px; font-size: 12px; color: var(--muted); }
.logs-head > span { display: inline-flex; align-items: center; gap: 5px; }
.log-list { list-style: none; margin: 0; padding: 0; max-height: 260px; overflow: auto; display: grid; gap: 4px; font-size: 12px; }
.log-list li { display: grid; grid-template-columns: 62px 84px 1fr; gap: 8px; align-items: baseline; padding: 4px 7px; border-radius: 7px; background: rgba(255,255,255,.02); }
.log-list time { color: var(--muted); font-variant-numeric: tabular-nums; }
.log-type { color: var(--accent); white-space: nowrap; }
.log-msg { color: var(--text); word-break: break-word; }
.log-warn { background: rgba(242,193,92,.07) !important; }
.log-warn .log-msg { color: var(--warn); }
.log-error { background: rgba(255,122,138,.07) !important; }
.log-error .log-msg { color: #ffb3bc; }
.status-processing { border-color: rgba(124, 150, 255, .34); color: var(--accent); background: var(--accent-soft); }
.status-done { border-color: rgba(76, 214, 160, .28); color: var(--ok); background: rgba(76, 214, 160, .06); }
.status-failed, .status-cancelled { border-color: rgba(255, 122, 138, .3); color: var(--err); background: rgba(255, 122, 138, .06); }
.status-failed_retryable { border-color: rgba(242, 193, 92, .3); color: var(--warn); background: rgba(242, 193, 92, .06); }
.member-error {
  margin: 0; color: #ffb3bc; font-size: 12px; word-break: break-word;
  background: rgba(255, 122, 138, .06); border: 1px solid rgba(255, 122, 138, .14);
  border-radius: 8px; padding: 8px 10px;
}
.group-actions {
  display: flex; gap: 8px; flex-wrap: wrap;
  border-top: 1px solid var(--line); padding-top: 11px;
}
.group-actions .link { display: inline-flex; align-items: center; gap: 4px; background: none; border: none; color: var(--accent); padding: 0; font-size: 12px; }
.skeleton-list { display: grid; gap: 12px; }
.skeleton {
  height: 112px; border-radius: 14px;
  background: linear-gradient(90deg, var(--skeleton-a), var(--skeleton-b), var(--skeleton-a)); background-size: 200% 100%;
  animation: pulse 1.3s infinite;
}
@keyframes pulse { to { background-position: -200% 0; } }
.error { color: var(--err); font-size: 13px; }
@media (max-width: 760px) {
  .group { padding: 14px; }
  .head-actions { width: 100%; justify-content: space-between; }
  .log-list li { grid-template-columns: 52px 66px 1fr; gap: 6px; }
}
</style>