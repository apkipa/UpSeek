<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, type Component } from 'vue'
import { api, fmtSeconds, type Creator, type Video } from '../api'
import VideoCover from '../components/VideoCover.vue'
import { friendlyError } from '../errors'
import { LibraryBig, Search, X, Users, UserRound, Clock3, CalendarDays, Upload, Link2, ChevronLeft, ChevronRight, Inbox, Captions, AudioLines, TextSearch, ScanSearch, Sparkles, Ban, Film, LoaderCircle, TriangleAlert } from '@lucide/vue'

const emit = defineEmits<{ open: [id: number]; openCreator: [id: number] }>()

const PAGE_SIZE = 20
const videos = ref<Video[]>([])
const creators = ref<Creator[]>([])
const creatorTotal = ref(0)
const videoTotal = ref(0)
const platformOptions = ref<string[]>([])
const creatorLoading = ref(false)
const creatorPage = ref(1)
const selected = ref<number | null>(null)
const q = ref('')
const status = ref('')
const platform = ref('')
const sort = ref('newest')
const loading = ref(true)
const total = ref(0)
const page = ref(1)
const error = ref('')
const creatorError = ref('')
let loadSeq = 0
let creatorSeq = 0
let debounceTimer: number | undefined

const platforms = computed(() => platformOptions.value)
const pageCount = computed(() => Math.max(1, Math.ceil(total.value / PAGE_SIZE)))
const creatorPageCount = computed(() => Math.max(1, Math.ceil(creatorTotal.value / PAGE_SIZE)))
const hasFilters = computed(() => Boolean(q.value.trim() || status.value || platform.value || sort.value !== 'newest'))
const emptyText = computed(() => (hasFilters.value || selected.value ? '没有符合筛选条件的条目。' : '还没有归档条目。'))

onMounted(() => {
  void loadCreators()
  void load(1)
})
onUnmounted(() => {
  if (debounceTimer) window.clearTimeout(debounceTimer)
})

// The shell keeps this view mounted with v-show, so a completed upload or a
// deletion in the detail view would otherwise leave stale rows and counts.
async function reload() {
  await Promise.all([loadCreators(creatorPage.value), load(1)])
}
defineExpose({ reload })

async function loadCreators(target = creatorPage.value) {
  const seq = ++creatorSeq
  creatorError.value = ''
  creatorLoading.value = true
  try {
    const res = await api.creators({ page: target, size: PAGE_SIZE })
    if (seq !== creatorSeq) return
    creators.value = res.items
    creatorTotal.value = res.total
    videoTotal.value = res.video_total
    platformOptions.value = res.platforms
    creatorPage.value = res.page
  } catch (e) {
    // The video request below has its own error; keeping this separate prevents
    // a successful reload from hiding a failed creator navigation.
    if (seq !== creatorSeq) return
    creatorError.value = friendlyError(e)
  } finally {
    if (seq === creatorSeq) creatorLoading.value = false
  }
}

function retryCreators() {
  void loadCreators(creatorPage.value)
}

function gotoCreatorPage(target: number) {
  if (creatorLoading.value || target < 1 || target > creatorPageCount.value || target === creatorPage.value) return
  void loadCreators(target)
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
  applyFilters()
}

function select(id: number | null) {
  // Allow retrying the same filter after a failed request; otherwise the only
  // way out of the empty error state is to pick a different creator.
  if (selected.value === id && !error.value) return
  selected.value = id
  void load(1)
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

function creatorInitial(name: string): string {
  return name.trim().slice(0, 1).toUpperCase() || '?'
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
    <aside class="nav" aria-label="创作者筛选">
      <div class="nav-head"><Users :size="14" /><span>创作者</span><span class="nav-total">{{ creatorTotal }}</span></div>
      <button class="creator" :class="{ active: selected === null }" @click="select(null)">
        <span class="creator-avatar all-icon"><Users :size="15" /></span>
        <span class="creator-copy"><span class="name">全部</span><span class="platform">所有创作者</span></span>
        <span class="count">{{ videoTotal }}</span>
      </button>
      <button v-for="c in creators" :key="c.id" class="creator" :class="{ active: selected === c.id }" @click="select(c.id)">
        <span class="creator-avatar">{{ creatorInitial(c.name) }}</span>
        <span class="creator-copy"><span class="name">{{ c.name }}</span><span class="platform">{{ c.platform }}</span></span>
        <span class="count">{{ c.video_count }}</span>
      </button>
      <div v-if="creatorPageCount > 1" class="nav-pager">
        <button
          type="button"
          class="link"
          :disabled="creatorLoading || creatorPage <= 1"
          @click="gotoCreatorPage(creatorPage - 1)"
        >
          <ChevronLeft :size="14" />上一页
        </button>
        <span class="muted small">{{ creatorPage }} / {{ creatorPageCount }}</span>
        <button
          type="button"
          class="link"
          :disabled="creatorLoading || creatorPage >= creatorPageCount"
          @click="gotoCreatorPage(creatorPage + 1)"
        >
          下一页<ChevronRight :size="14" />
        </button>
      </div>
      <p v-if="creatorError" class="error small">
        {{ creatorError }} <button class="link" @click="retryCreators">重试</button>
      </p>
      <p v-else-if="!creators.length && !loading" class="muted small">暂无创作者</p>
    </aside>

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
          <input v-model="q" placeholder="搜索标题、分 P" aria-label="搜索标题" @input="scheduleLoad" />
        </div>
        <select v-model="status" aria-label="状态" @change="applyFilters">
          <option value="">全部状态</option>
          <option value="ready">已就绪</option>
          <option value="processing">处理中</option>
          <option value="failed">有失败</option>
          <option value="cancelled">已取消</option>
        </select>
        <select v-model="platform" aria-label="平台" @change="applyFilters">
          <option value="">全部平台</option>
          <option v-for="p in platforms" :key="p" :value="p">{{ p }}</option>
        </select>
        <select v-model="sort" aria-label="排序" @change="applyFilters">
          <option value="newest">最新归档</option>
          <option value="oldest">最早归档</option>
          <option value="updated">最近更新</option>
          <option value="title">标题</option>
        </select>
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
                <span v-if="v.part_title" class="muted"> · {{ v.part_title }}</span>
              </div>
              <ChevronRight class="row-arrow" :size="17" />
            </div>
            <div class="meta muted small">
              <span><UserRound :size="13" />{{ v.creator_name }}</span>
              <span><component :is="modeIcon(v.ingest_mode)" :size="13" />{{ modeText(v.ingest_mode) }}</span>
              <span><Clock3 :size="13" />{{ fmtSeconds(v.duration_sec) }}</span>
              <span v-if="v.pub_time"><CalendarDays :size="13" />{{ v.pub_time.slice(0, 10) }}</span>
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

      <div v-if="pageCount > 1" class="pager">
        <button type="button" :disabled="loading || page <= 1" @click="gotoPage(page - 1)">
          <ChevronLeft :size="14" />上一页
        </button>
        <span class="count-pill">第 {{ page }} / {{ pageCount }} 页</span>
        <button type="button" :disabled="loading || page >= pageCount" @click="gotoPage(page + 1)">
          下一页<ChevronRight :size="14" />
        </button>
      </div>
    </section>
  </div>
</template>

<style scoped>
.library { display: grid; grid-template-columns: 224px minmax(0, 1fr); gap: 24px; align-items: start; }
.nav {
  display: grid; gap: 4px; position: sticky; top: 20px;
  padding: 9px; border: 1px solid var(--line); border-radius: 14px;
  background: var(--panel-glass);
  box-shadow: 0 1px 0 rgba(255, 255, 255, .02);
}
.nav-head {
  display: flex; align-items: center; gap: 7px;
  padding: 3px 7px 8px; font-size: 10px; font-weight: 600;
  letter-spacing: .13em; text-transform: uppercase; color: var(--muted);
}
.nav-head .nav-total { margin-left: auto; letter-spacing: 0; font-weight: 500; }
.nav button.creator {
  display: grid; grid-template-columns: 28px minmax(0, 1fr) auto;
  align-items: center; gap: 8px; width: 100%; text-align: left;
  padding: 6px 7px; border-color: transparent; background: transparent; border-radius: 9px;
}
.nav button.creator:hover:not(:disabled) { background: var(--hover-soft); border-color: transparent; }
.nav button.creator.active {
  background: var(--accent-soft); border-color: rgba(124, 150, 255, .16); color: var(--text);
  box-shadow: inset 2px 0 0 var(--accent);
}
.creator-avatar {
  display: grid; place-items: center; width: 28px; height: 28px;
  border-radius: 8px; font-size: 11px; font-weight: 650; color: var(--avatar-text);
  background: linear-gradient(145deg, rgba(124, 150, 255, .24), rgba(124, 150, 255, .07));
  border: 1px solid rgba(124, 150, 255, .17);
}
.creator-avatar.all-icon { color: var(--accent); }
.creator-copy { display: grid; gap: 1px; min-width: 0; }
.nav .name { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; font-size: 12.5px; color: var(--text); font-weight: 500; }
.nav .platform { font-size: 10px; color: var(--muted); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.nav .count {
  align-self: center; font-size: 10.5px; font-variant-numeric: tabular-nums;
  color: var(--muted); background: var(--badge-bg);
  padding: 2px 6px; border-radius: 999px;
}
.nav button.active .count { color: var(--accent); background: rgba(124, 150, 255, .13); }
.nav-pager { display: flex; align-items: center; justify-content: space-between; gap: 6px; padding: 6px 3px 1px; }
.nav-pager .link { gap: 2px; padding: 2px 4px; font-size: 11px; }
.nav-pager .link:disabled { opacity: .4; cursor: default; }
.main { display: grid; gap: 16px; min-width: 0; }
.head-actions { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; justify-content: flex-end; }
.creator-link {
  display: inline-flex; align-items: center; gap: 5px; min-height: 28px;
  padding: 0 9px; font-size: 12px; color: var(--accent);
}
.creator-link:hover { background: var(--accent-soft); }
.filters {
  display: flex; gap: 8px; flex-wrap: wrap; align-items: center;
  padding: 11px; border: 1px solid var(--line); border-radius: 13px;
  background: var(--panel-glass-soft);
}
.search-box { flex: 1 1 240px; min-width: 180px; }
.filters select { min-width: 118px; background: var(--panel); }
.clear-btn { color: var(--muted); }
.list { list-style: none; margin: 0; padding: 0; display: grid; gap: 9px; }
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
.pager { display: flex; align-items: center; justify-content: center; gap: 12px; margin-top: 8px; }
.pager button { min-width: 94px; }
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
  .library { grid-template-columns: 1fr; }
  /* A vertical creator list would push the archive below the fold on phones;
     turn it into one horizontally scrollable strip instead. */
  .nav { position: static; display: flex; gap: 6px; overflow-x: auto; padding: 7px; }
  .nav-head { display: none; }
  .nav button.creator { flex: 0 0 172px; }
  .nav-pager { flex: 0 0 auto; flex-direction: column; justify-content: center; padding: 0 4px; }
  .cover-wrap { width: 118px; height: 66px; }
}
@media (max-width: 560px) {
  .row.has-cover { align-items: flex-start; }
  .cover-wrap { width: 96px; height: 54px; }
  .cover-empty small { display: none; }
  .filters { padding: 9px; }
  .search-box { flex-basis: 100%; }
  .filters select { flex: 1 1 30%; min-width: 0; }
}
</style>