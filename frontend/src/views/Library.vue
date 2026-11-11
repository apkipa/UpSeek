<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, type Component } from 'vue'
import { api, fmtSeconds, type Video } from '../api'
import VideoCover from '../components/VideoCover.vue'
import LibraryFilterDrawer, { type FilterState } from '../components/LibraryFilterDrawer.vue'
import Pager from '../components/Pager.vue'
import { friendlyError } from '../errors'
import { dayEndUnix, dayStartUnix, fmtDay } from '../dates'
import { LibraryBig, Search, X, SlidersHorizontal, UserRound, Clock3, CalendarDays, Upload, Link2, ChevronRight, Inbox, Captions, AudioLines, TextSearch, ScanSearch, Sparkles, Ban, Film, LoaderCircle, TriangleAlert } from '@lucide/vue'

const emit = defineEmits<{ open: [id: number]; openCreator: [id: number] }>()

const PAGE_SIZE = 20
const videos = ref<Video[]>([])
const platformOptions = ref<string[]>([])
const filterOpen = ref(false)
const selected = ref<number | null>(null)
const q = ref('')
const status = ref('')
const platform = ref('')
const sort = ref('newest')
const fromDate = ref('')
const toDate = ref('')
const loading = ref(true)
const total = ref(0)
const page = ref(1)
const error = ref('')
let loadSeq = 0
let debounceTimer: number | undefined

const platforms = computed(() => platformOptions.value)
const pageCount = computed(() => Math.max(1, Math.ceil(total.value / PAGE_SIZE)))
const hasFilters = computed(() =>
  Boolean(q.value.trim() || status.value || platform.value || sort.value !== 'newest' || fromDate.value || toDate.value),
)
const filterCount = computed(
  () =>
    (q.value.trim() ? 1 : 0) + (status.value ? 1 : 0) + (platform.value ? 1 : 0) +
    (sort.value !== 'newest' ? 1 : 0) + (selected.value ? 1 : 0) +
    (fromDate.value ? 1 : 0) + (toDate.value ? 1 : 0),
)

const filterState = computed<FilterState>(() => ({
  creatorId: selected.value,
  q: q.value,
  status: status.value,
  platform: platform.value,
  sort: sort.value,
  fromDate: fromDate.value,
  toDate: toDate.value,
}))
const emptyText = computed(() => (hasFilters.value || selected.value ? '没有符合筛选条件的条目。' : '还没有归档条目。'))

onMounted(() => {
  void loadMeta()
  void load(1)
})
onUnmounted(() => {
  if (debounceTimer) window.clearTimeout(debounceTimer)
})

// The shell keeps this view mounted with v-show, so a completed upload or a
// deletion in the detail view would otherwise leave stale rows and counts.
async function reload() {
  await Promise.all([loadMeta(), load(1)])
}
defineExpose({ reload })

// The creator list now lives in the filter dialog; the library only needs the
// platform vocabulary for its own selects, which comes from the same endpoint.
async function loadMeta() {
  try {
    const res = await api.creators({ page: 1, size: 1 })
    platformOptions.value = res.platforms
  } catch {
    // Platform options are optional; a failure must not block the video list.
  }
}

async function load(target = page.value) {
  const seq = ++loadSeq
  error.value = ''
  loading.value = true
  try {
    const list = await api.videos({
      page: target,
      size: PAGE_SIZE,
      creatorId: selected.value ?? undefined,
      q: q.value,
      status: status.value,
      platform: platform.value,
      sort: sort.value,
      fromUnix: dayStartUnix(fromDate.value),
      toUnix: dayEndUnix(toDate.value),
    })
    if (seq !== loadSeq) return
    videos.value = list.items
    total.value = list.total
    page.value = list.page
  } catch (e) {
    if (seq === loadSeq) error.value = friendlyError(e)
  } finally {
    if (seq === loadSeq) loading.value = false
  }
}

function scheduleLoad() {
  if (debounceTimer) window.clearTimeout(debounceTimer)
  debounceTimer = window.setTimeout(() => void load(1), 300)
}

function applyFilters() {
  if (debounceTimer) window.clearTimeout(debounceTimer)
  void load(1)
}

function clearFilters() {
  selected.value = null
  q.value = ''
  status.value = ''
  platform.value = ''
  sort.value = 'newest'
  fromDate.value = ''
  toDate.value = ''
  applyFilters()
}

function applyFilterState(next: FilterState) {
  selected.value = next.creatorId
  q.value = next.q
  status.value = next.status
  platform.value = next.platform
  sort.value = next.sort
  fromDate.value = next.fromDate
  toDate.value = next.toDate
  filterOpen.value = false
  // Applying replaces a pending debounce: the dialog's state is the new truth.
  if (debounceTimer) window.clearTimeout(debounceTimer)
  void load(1)
}

// The dialog's creator rows link straight to the in-site creator page; the
// filter itself stays untouched so the user can come back to it.
function openCreatorFromDrawer(id: number) {
  filterOpen.value = false
  emit('openCreator', id)
}

function gotoPage(target: number) {
  if (loading.value || target < 1 || target > pageCount.value || target === page.value) return
  void load(target)
}

function retryLoad() {
  void load(page.value)
}

function modeText(value: string): string {
  switch (value) {
    case 'FILE_UPLOAD':
      return '本地上传'
    case 'URL_FETCH':
      return '链接抓取'
    default:
      return value
  }
}

function modeIcon(value: string) {
  return value === 'URL_FETCH' ? Link2 : Upload
}

// 0 and NULL both mean "this track has no asset" once the pipeline settles, so
// they stay neutral; only > 0 is lit.
function badge(kind: string, ver: number | null, icon: Component) {
  return { text: kind, cls: ver && ver > 0 ? 'ok' : 'na', icon }
}

function isCancelled(v: Video) {
  return (!v.media_ver || v.media_ver <= 0) && v.task_status === 'CANCELLED'
}

function badges(v: Video) {
  // A cancelled ingest has no track versions at all; five grey badges read as
  // "not processed yet" rather than "this archive was abandoned".
  if (isCancelled(v)) return [{ text: '已取消', cls: 'na', icon: Ban }]
  const out: Array<{ text: string; cls: string; icon: Component }> = []
  const state = (v.task_status || '').toUpperCase()
  if (state === 'PENDING' || state === 'RUNNING' || state === 'WAITING') {
    out.push({ text: '处理中', cls: 'run', icon: LoaderCircle })
  } else if (state === 'FAILED') {
    out.push({ text: '有失败', cls: 'err', icon: TriangleAlert })
  }
  out.push(
    badge('CC', v.cc_ver, Captions),
    badge('ASR', v.asr_ver, AudioLines),
    badge('台词索引', v.norm_version > 0 ? 1 : 0, TextSearch),
    badge('画面索引', v.visual_ver, ScanSearch),
    badge('AI 导读', v.summary_ver, Sparkles),
  )
  return out
}

function open(v: Video) {
  emit('open', v.id)
}

function openCreatorDetail() {
  if (selected.value) emit('openCreator', selected.value)
}
</script>

<template>
  <div class="library">
    <section class="main">
      <header class="page-head">
        <div class="title">
          <span class="icon-tile"><LibraryBig :size="19" /></span>
          <div>
            <h2>归档库</h2>
            <p>收藏、检索与追踪你的视频档案</p>
          </div>
        </div>
        <div class="head-actions">
          <button v-if="selected !== null" type="button" class="creator-link" @click="openCreatorDetail">
            <UserRound :size="14" />创作者详情<ChevronRight :size="13" />
          </button>
          <span v-if="!loading" class="count-pill"><Film :size="13" />{{ total }} 个条目</span>
        </div>
      </header>

      <form class="filters" role="search" @submit.prevent="applyFilters">
        <div class="input-wrap search-box">
          <Search :size="15" />
          <input v-model="q" placeholder="搜索标题、分 P、标签" aria-label="搜索标题" @input="scheduleLoad" />
        </div>
        <button type="button" class="filter-btn" :class="{ active: filterCount > 0 }" @click="filterOpen = true">
          <SlidersHorizontal :size="14" />筛选<span v-if="filterCount" class="filter-count">{{ filterCount }}</span>
        </button>
        <button v-if="hasFilters || selected" type="button" class="clear-btn" @click="clearFilters">
          <X :size="14" />清空筛选
        </button>
      </form>

      <p v-if="error" class="error" role="alert">{{ error }} <button class="link" @click="retryLoad">重试</button></p>

      <div v-if="loading" class="skeleton-list" aria-busy="true">
        <div v-for="i in 6" :key="i" class="skeleton"></div>
      </div>

      <ul v-else-if="videos.length" class="list">
        <li
          v-for="v in videos"
          :key="v.id"
          class="row"
          :class="{ 'has-cover': v.cover_key }"
          role="button"
          tabindex="0"
          @click="open(v)"
          @keydown.enter.prevent="open(v)"
          @keydown.space.prevent="open(v)"
        >
          <div class="cover-wrap">
            <VideoCover v-if="v.cover_key" :id="v.id" :ver="v.media_ver" :alt="v.title" />
            <span v-else class="cover-empty">
              <Film :size="22" />
              <small>封面待生成</small>
            </span>
          </div>
          <div class="body">
            <div class="title-row">
              <div class="title">
                <strong>{{ v.title }}</strong>
                <span v-if="v.part_title && v.part_title !== v.title" class="muted"> · {{ v.part_title }}</span>
              </div>
              <ChevronRight class="row-arrow" :size="17" />
            </div>
            <div class="meta muted small">
              <span><UserRound :size="13" />{{ v.creator_name }}</span>
              <span><component :is="modeIcon(v.ingest_mode)" :size="13" />{{ modeText(v.ingest_mode) }}</span>
              <span><Clock3 :size="13" />{{ fmtSeconds(v.duration_sec) }}</span>
              <span v-if="v.pub_time"><CalendarDays :size="13" />{{ fmtDay(v.pub_time) }}</span>
            </div>
            <div class="badges">
              <span v-for="b in badges(v)" :key="b.text" class="badge" :class="b.cls">
                <component :is="b.icon" :size="13" />{{ b.text }}
              </span>
            </div>
          </div>
        </li>
      </ul>

      <div v-else-if="!error" class="empty-state">
        <Inbox :size="30" />
        <strong>{{ hasFilters || selected ? '没有匹配的条目' : '归档库还是空的' }}</strong>
        <p>{{ emptyText }}</p>
        <button v-if="hasFilters || selected" type="button" class="ghost" @click="clearFilters">清空筛选</button>
      </div>

      <LibraryFilterDrawer
        :open="filterOpen"
        :state="filterState"
        :platforms="platforms"
        @close="filterOpen = false"
        @apply="applyFilterState"
        @open-creator="openCreatorFromDrawer"
      />

      <Pager v-if="total > 0" :page="page" :page-count="pageCount" :disabled="loading" @change="gotoPage" />
    </section>
  </div>
</template>

<style scoped>
.library { display: block; }
.main { display: grid; gap: 16px; min-width: 0; }
.head-actions { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; justify-content: flex-end; }
.creator-link {
  display: inline-flex; align-items: center; gap: 5px; min-height: var(--ctl-h-sm);
  padding: 0 9px; font-size: 12px; color: var(--accent);
}
.creator-link:hover { background: var(--accent-soft); }
.filters {
  display: flex; gap: 8px; flex-wrap: wrap; align-items: center;
  padding: 11px; border: 1px solid var(--line); border-radius: 13px;
  background: var(--panel-glass-soft);
}
.search-box { flex: 1 1 240px; min-width: 180px; }
.filter-btn { display: inline-flex; align-items: center; gap: 6px; padding: 6px 11px; }
.filter-btn.active { color: var(--accent); border-color: rgba(124, 150, 255, .3); background: var(--accent-soft); }
.filter-count {
  display: inline-grid; place-items: center; min-width: 16px; height: 16px; padding: 0 4px;
  border-radius: 999px; font-size: 10px; font-variant-numeric: tabular-nums;
  color: var(--bg); background: var(--accent);
}
.clear-btn { color: var(--muted); }
/* A page flip rebuilds every row, so the element the browser had chosen as its
   scroll anchor is destroyed and anchoring is skipped for that frame. Excluding
   the rows leaves the pager as the only eligible anchor, which keeps it in place
   when the next page is a different height. */
.list { list-style: none; margin: 0; padding: 0; display: grid; gap: 9px; overflow-anchor: none; }
.row {
  position: relative;
  background: var(--row-bg);
  border: 1px solid var(--line); border-radius: 12px;
  padding: 11px 13px; cursor: pointer; display: flex; gap: 15px; align-items: center;
  transition: border-color .18s ease, transform .18s ease, box-shadow .18s ease, background .18s ease;
}
.row { min-height: 114px; }
.row:hover, .row:focus-visible {
  border-color: rgba(124, 150, 255, .48); outline: none;
  transform: translateY(-1px);
  box-shadow: var(--row-shadow), 0 0 0 1px rgba(124, 150, 255, .08);
}
.cover-wrap { width: 166px; height: 93px; flex: none; border-radius: 9px; overflow: hidden; border: 1px solid var(--line); background: var(--cover-bg); }
.cover-empty {
  display: grid; place-items: center; gap: 6px; height: 100%;
  color: var(--muted); font-size: 10px; letter-spacing: .04em;
  background: radial-gradient(circle at 50% 30%, rgba(124, 150, 255, .08), transparent 62%);
}
.body { display: grid; gap: 7px; min-width: 0; flex: 1; }
.title-row { display: flex; align-items: flex-start; gap: 10px; }
.title { display: flex; flex-wrap: wrap; gap: 4px; align-items: baseline; min-width: 0; flex: 1; }
.title strong { overflow-wrap: anywhere; font-size: 14px; font-weight: 600; line-height: 1.45; }
.row-arrow { color: var(--muted); flex: 0 0 auto; margin-top: 2px; transition: color .18s ease, transform .18s ease; }
.row:hover .row-arrow { color: var(--accent); transform: translateX(2px); }
.meta { display: flex; flex-wrap: wrap; gap: 5px 12px; font-size: 11.5px; }
.meta span { display: inline-flex; align-items: center; gap: 5px; }
.meta svg { opacity: .72; flex: 0 0 auto; }
.badges { display: flex; gap: 5px; flex-wrap: wrap; }
.badges .badge { padding: 2px 7px; font-size: 10.5px; }
.error { color: var(--err); font-size: 13px; }
.error .link { color: var(--accent); }
.small { font-size: 12px; }
.skeleton-list { display: grid; gap: 9px; }
.skeleton {
  height: 114px; border-radius: 12px; border: 1px solid var(--line);
  background: linear-gradient(90deg, var(--skeleton-a), var(--skeleton-b), var(--skeleton-a)); background-size: 200% 100%;
  animation: pulse 1.3s infinite;
}
@keyframes pulse { to { background-position: -200% 0; } }
@media (max-width: 940px) {
  .cover-wrap { width: 118px; height: 66px; }
}
@media (max-width: 560px) {
  .row.has-cover { align-items: flex-start; }
  .cover-wrap { width: 96px; height: 54px; }
  .cover-empty small { display: none; }
  .filters { padding: 9px; }
  .search-box { flex-basis: 100%; }
}
</style>