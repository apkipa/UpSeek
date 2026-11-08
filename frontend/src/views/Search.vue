<script setup lang="ts">
import { computed, onMounted, reactive, ref } from 'vue'
import { api, fmtSeconds, type SubtitleHit, type SubtitleVideo, type VisualVideo } from '../api'
import { friendlyError } from '../errors'
import CreatorPicker from '../components/CreatorPicker.vue'
import { Search as SearchIcon, Captions, AudioLines, ScanSearch, ImagePlus, History, X, LoaderCircle, Gauge, Inbox, ChevronLeft, ChevronRight, SlidersHorizontal } from '@lucide/vue'

const mode = ref<'subtitle' | 'visual'>('subtitle')
const query = ref('')
const busy = ref(false)
const error = ref('')
const subtitleHits = ref<SubtitleVideo[]>([])
const visualHits = ref<VisualVideo[]>([])
const searched = ref(false)
const page = ref(1)
const total = ref(0)
const imageData = ref('')
const imageName = ref('')
const advancedOpen = ref(false)
const visualMinScore = ref(0.55)
const fileInput = ref<HTMLInputElement | null>(null)
const preview = ref<HTMLImageElement | null>(null)
const box = ref<{ x: number; y: number; w: number; h: number } | null>(null)

const failedCovers = reactive(new Set<number>())

const filters = reactive({
  creator_id: '',
  platform: '',
  video_item_id: '',
  from_date: '',
  to_date: '',
  track: '',
})

let drag: { x: number; y: number } | null = null
let runSeq = 0
// Changes to the query, image selection or filters invalidate the page cursor:
// asking for page N of a different result set would silently skip its first
// pages. The key is recorded only after a successful run.
let lastRunKey = ''
const imageRevision = ref(0)

const PAGE_SIZE = 20
const MAX_PAGES = 50
const MAX_IMAGE_BYTES = 10 * 1024 * 1024
const RECENT_KEY = 'upseek.search.recent'
const recent = ref<string[]>([])

function loadRecent() {
  try {
    const raw = localStorage.getItem(RECENT_KEY)
    const list = raw ? (JSON.parse(raw) as unknown) : []
    recent.value = Array.isArray(list) ? list.filter((x): x is string => typeof x === 'string').slice(0, 8) : []
  } catch {
    recent.value = []
  }
}

function remember(queryText: string) {
  const text = queryText.trim()
  if (!text) return
  recent.value = [text, ...recent.value.filter((x) => x !== text)].slice(0, 8)
  try {
    localStorage.setItem(RECENT_KEY, JSON.stringify(recent.value))
  } catch {
    // private mode can refuse storage; the in-memory list still works
  }
}

function clearRecent() {
  recent.value = []
  try {
    localStorage.removeItem(RECENT_KEY)
  } catch {
    // ignore
  }
}
const platforms = ['bilibili', 'youtube', 'douyin', 'other']
const pageCount = computed(() => Math.min(MAX_PAGES, Math.max(1, Math.ceil(total.value / PAGE_SIZE))))

function runKey(): string {
  return JSON.stringify({
    mode: mode.value,
    query: query.value.trim(),
    image: imageRevision.value,
    filters: buildFilters(),
    min_score: mode.value === 'visual' && advancedOpen.value ? visualMinScore.value : null,
  })
}

const filtersDirty = computed(() => searched.value && lastRunKey !== '' && runKey() !== lastRunKey)

const hasFilters = computed(() =>
  Boolean(filters.creator_id || filters.platform || filters.video_item_id || filters.from_date || filters.to_date ||
    (mode.value === 'subtitle' && filters.track)),
)

// A stale cover_key would otherwise render a broken image icon in the results.
function hasCover(id: number, key: string | null) {
  return Boolean(key) && !failedCovers.has(id)
}

function coverFailed(id: number) {
  failedCovers.add(id)
}

onMounted(() => {
  loadRecent()
})

function buildFilters(): Record<string, unknown> {
  const out: Record<string, unknown> = {}
  if (filters.creator_id) out.creator_id = Number(filters.creator_id)
  if (filters.platform) out.platform = filters.platform
  if (filters.video_item_id) out.video_item_id = Number(filters.video_item_id)
  if (filters.from_date) out.from_unix = Math.floor(new Date(filters.from_date + 'T00:00:00').getTime() / 1000)
  if (filters.to_date) out.to_unix = Math.floor(new Date(filters.to_date + 'T23:59:59').getTime() / 1000)
  if (mode.value === 'subtitle' && filters.track) out.track = filters.track
  return out
}

// cropImage extracts the dragged rectangle from the natural-size image so the
// server receives just the selected region (§1.2 视图三).
function cropImage(): string | null {
  const img = preview.value
  const b = box.value
  if (!img || !b || !img.naturalWidth || !img.clientWidth) return null
  // Pointer coordinates include the image border; clientWidth is the content
  // box. Mapping without removing the border shifts the crop by about a pixel
  // and can sample outside the image at the right/bottom edges.
  const rect = img.getBoundingClientRect()
  const borderX = (rect.width - img.clientWidth) / 2
  const borderY = (rect.height - img.clientHeight) / 2
  const x = Math.min(Math.max(b.x - borderX, 0), img.clientWidth)
  const y = Math.min(Math.max(b.y - borderY, 0), img.clientHeight)
  const right = Math.min(Math.max(b.x + b.w - borderX, x), img.clientWidth)
  const bottom = Math.min(Math.max(b.y + b.h - borderY, y), img.clientHeight)
  const sx = (x * img.naturalWidth) / img.clientWidth
  const sy = (y * img.naturalHeight) / img.clientHeight
  const sw = ((right - x) * img.naturalWidth) / img.clientWidth
  const sh = ((bottom - y) * img.naturalHeight) / img.clientHeight
  const canvas = document.createElement('canvas')
  canvas.width = Math.max(1, Math.round(sw))
  canvas.height = Math.max(1, Math.round(sh))
  const ctx = canvas.getContext('2d')
  if (!ctx) return null
  ctx.drawImage(img, sx, sy, sw, sh, 0, 0, canvas.width, canvas.height)
  return canvas.toDataURL('image/png')
}

async function run(target = 1) {
  // Page buttons are disabled while dirty, but Enter/retry or a stale key can
  // still reach here; never request page > 1 for a result set we have not run.
  if (target !== 1 && lastRunKey && runKey() !== lastRunKey) target = 1
  const visual = mode.value === 'visual'
  if (!visual && !query.value.trim()) return
  if (visual && !query.value.trim() && !imageData.value) return
  if (filters.from_date && filters.to_date && filters.from_date > filters.to_date) {
    runSeq++
    busy.value = false
    error.value = '起始日期不能晚于结束日期'
    return
  }
  const rawVideoID = filters.video_item_id.trim()
  if (rawVideoID && (!/^\d+$/.test(rawVideoID) || Number(rawVideoID) <= 0)) {
    // Invalidate any in-flight request: it must not repaint the page while the
    // form is showing a validation error.
    runSeq++
    busy.value = false
    error.value = '视频 ID 需为正整数'
    return
  }
  // Sequence the requests: a slow earlier query must not overwrite the results
  // of a later one, and Enter can fire while the previous request is busy.
  const seq = ++runSeq
  const key = runKey()
  error.value = ''
  busy.value = true
  searched.value = false
  try {
    if (visual) {
      const res = await api.searchVisual({
        text: query.value,
        image: cropImage() ?? imageData.value,
        filters: buildFilters(),
        page: target,
        ...(advancedOpen.value ? { min_score: visualMinScore.value } : {}),
      })
      if (seq !== runSeq) return
      visualHits.value = res.items
      subtitleHits.value = []
      total.value = res.total
    } else {
      const res = await api.searchSubtitle(query.value, target, buildFilters())
      if (seq !== runSeq) return
      subtitleHits.value = res.items
      visualHits.value = []
      total.value = res.total
    }
    // The server clamps its own page bounds; keep the cursor the user sees in
    // the same range so a shortened result set cannot show 第 2 / 1 页.
    page.value = Math.min(Math.max(1, target), pageCount.value)
    searched.value = true
    lastRunKey = key
    remember(query.value)
    // A new result set may reference objects repaired since the previous
    // search; do not carry broken-image suppression across queries.
    failedCovers.clear()
  } catch (e) {
    if (seq !== runSeq) return
    error.value = friendlyError(e)
    subtitleHits.value = []
    visualHits.value = []
    total.value = 0
    page.value = 1
  } finally {
    if (seq === runSeq) busy.value = false
  }
}

function canSearch() {
  return mode.value === 'subtitle' ? Boolean(query.value.trim()) : Boolean(query.value.trim() || imageData.value)
}

function clearFilters() {
  filters.creator_id = ''
  filters.platform = ''
  filters.video_item_id = ''
  filters.from_date = ''
  filters.to_date = ''
  filters.track = ''
  if (!searched.value) return
  if (canSearch()) {
    void run(1)
    return
  }
  // Without a query the previous results cannot be re-filtered; leaving them
  // on screen after "clear filters" would claim a filter state that is gone.
  searched.value = false
  lastRunKey = ''
  subtitleHits.value = []
  visualHits.value = []
  total.value = 0
  page.value = 1
}

function useRecent(text: string) {
  query.value = text
  void run(1)
}

function switchMode(next: 'subtitle' | 'visual') {
  if (next === mode.value) return
  // A response from the previous mode must not populate the new one: it would
  // write the old total/lastRunKey and leave the new mode with a fake pager.
  runSeq++
  busy.value = false
  error.value = ''
  mode.value = next
  if (next === 'visual') filters.track = ''
  searched.value = false
  lastRunKey = ''
  subtitleHits.value = []
  visualHits.value = []
  total.value = 0
  page.value = 1
}

function pickImage() {
  fileInput.value?.click()
}

function readImage(file: File) {
  if (file.size > MAX_IMAGE_BYTES) return Promise.reject(new Error('图片不能超过 10 MB'))
  return new Promise<void>((resolve, reject) => {
    const reader = new FileReader()
    reader.onload = () => {
      imageData.value = String(reader.result ?? '')
      imageName.value = file.name || '粘贴的图片'
      box.value = null
      imageRevision.value++
      resolve()
    }
    reader.onerror = () => reject(reader.error)
    reader.readAsDataURL(file)
  })
}

async function useImageFile(file: File) {
  error.value = ''
  try {
    await readImage(file)
  } catch (e) {
    error.value = e instanceof Error ? e.message : '图片读取失败'
  }
}

async function onFile(event: Event) {
  const input = event.target as HTMLInputElement
  const file = input.files?.[0]
  if (file) await useImageFile(file)
  input.value = ''
}

async function onPaste(event: ClipboardEvent) {
  if (mode.value !== 'visual') return
  const item = Array.from(event.clipboardData?.items ?? []).find((i) => i.type.startsWith('image/'))
  const file = item?.getAsFile()
  if (!file) return
  event.preventDefault()
  await useImageFile(file)
}

function clearImage() {
  imageData.value = ''
  imageName.value = ''
  box.value = null
  imageRevision.value++
}

function clearCrop() {
  box.value = null
  imageRevision.value++
}

function pointerDown(event: PointerEvent) {
  const el = event.currentTarget as HTMLElement
  const rect = el.getBoundingClientRect()
  drag = { x: event.clientX - rect.left, y: event.clientY - rect.top }
  box.value = { x: drag.x, y: drag.y, w: 0, h: 0 }
  el.setPointerCapture(event.pointerId)
}

function pointerMove(event: PointerEvent) {
  if (!drag) return
  const el = event.currentTarget as HTMLElement
  const rect = el.getBoundingClientRect()
  const x = Math.min(Math.max(event.clientX - rect.left, 0), rect.width)
  const y = Math.min(Math.max(event.clientY - rect.top, 0), rect.height)
  box.value = { x: Math.min(drag.x, x), y: Math.min(drag.y, y), w: Math.abs(x - drag.x), h: Math.abs(y - drag.y) }
}

function pointerUp() {
  drag = null
  if (box.value && (box.value.w < 8 || box.value.h < 8)) box.value = null
  // The crop is part of the query even when the source image is unchanged.
  imageRevision.value++
}

function jump(url: string | undefined, videoId: number) {
  if (url) {
    window.open(url, '_blank', 'noopener,noreferrer')
    return
  }
  window.location.hash = '#video=' + videoId
}

function openVideo(id: number) {
  window.location.hash = '#video=' + id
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

function trackLabel(track: string, spk?: string) {
  const name = track === 'asr' ? 'ASR' : 'CC'
  return spk ? name + ' · ' + spk : name
}

function trackIcon(track: string) {
  return track === 'asr' ? AudioLines : Captions
}
</script>

<template>
  <div class="search" @paste="onPaste">
    <header class="page-head">
      <div class="title">
        <span class="icon-tile"><SearchIcon :size="19" /></span>
        <div>
          <h2>多模态检索</h2>
          <p>用一句台词、一段描述或一张图片，找到视频里的那一刻。</p>
        </div>
      </div>
      <span v-if="searched && !busy" class="count-pill"><Gauge :size="13" />{{ total }} 个视频</span>
    </header>

    <div class="tabs">
      <button :class="{ active: mode === 'subtitle' }" @click="switchMode('subtitle')">
        <Captions :size="15" />搜台词
      </button>
      <button :class="{ active: mode === 'visual' }" @click="switchMode('visual')">
        <ScanSearch :size="15" />搜画面
      </button>
    </div>

    <div class="bar">
      <div class="input-wrap query-input">
        <SearchIcon :size="16" />
        <input v-model="query" aria-label="检索台词或画面" maxlength="64" @keyup.enter="run(1)"
               :placeholder="mode === 'subtitle'
                 ? '台词、梗、报错码，空格分词'
                 : imageData ? '可再补充画面描述（可选）' : '画面描述文本，或粘贴/选择一张图片'" />
        <button
          class="primary query-submit"
          :disabled="busy"
          :aria-label="busy ? '检索中' : '检索'"
          :aria-busy="busy"
          @click="run(1)"
        >
          <LoaderCircle v-if="busy" class="spin" :size="16" />
          <SearchIcon v-else :size="16" />
        </button>
      </div>
      <template v-if="mode === 'visual'">
        <input ref="fileInput" type="file" accept="image/*" class="hidden-file" @change="onFile" />
        <button :disabled="busy" @click="pickImage"><ImagePlus :size="15" />选择图片</button>
      </template>
    </div>

    <div v-if="recent.length" class="recent" aria-label="最近检索">
      <span class="recent-label"><History :size="14" />最近</span>
      <button v-for="r in recent" :key="r" class="chip" :disabled="busy" @click="useRecent(r)">{{ r }}</button>
      <button class="link small" @click="clearRecent">清除</button>
    </div>

    <div v-if="mode === 'visual' && imageData" class="crop">
      <div class="crop-frame">
        <img ref="preview" :src="imageData" alt="查询图片" draggable="false"
             @pointerdown.prevent="pointerDown" @pointermove.prevent="pointerMove"
             @pointerup="pointerUp" @pointercancel="pointerUp" />
        <div v-if="box" class="crop-box" :style="{ left: box.x + 'px', top: box.y + 'px', width: box.w + 'px', height: box.h + 'px' }"></div>
      </div>
      <div class="crop-side">
        <span class="crop-name"><ImagePlus :size="14" />{{ imageName }}</span>
        <p class="muted">{{ box ? '将检索框选区域' : '在图片上拖拽可框选子图' }}</p>
        <div class="crop-actions">
          <button class="link" @click="clearCrop"><X :size="13" />取消框选</button>
          <button class="link danger-link" @click="clearImage"><X :size="13" />移除图片</button>
        </div>
      </div>
    </div>

    <div class="filters">
      <span class="filter-label"><SlidersHorizontal :size="14" />筛选</span>
      <CreatorPicker
        :model-value="Number(filters.creator_id) || 0"
        allow-all
        label="按创作者筛选"
        placeholder="搜索创作者"
        @update:model-value="(v) => (filters.creator_id = v ? String(v) : '')"
      />
      <select v-model="filters.platform" aria-label="按平台筛选">
        <option value="">全部站点</option>
        <option v-for="p in platforms" :key="p" :value="p">{{ p }}</option>
      </select>
      <select v-if="mode === 'subtitle'" v-model="filters.track" aria-label="按字幕轨筛选">
        <option value="">全部字幕轨</option>
        <option value="cc">仅 CC</option>
        <option value="asr">仅 ASR</option>
      </select>
      <input v-model="filters.video_item_id" class="num" type="number" min="1" step="1" placeholder="视频 ID" inputmode="numeric" aria-label="按视频 ID 筛选" />
      <input v-model="filters.from_date" type="date" aria-label="起始日期" title="起始日期" />
      <input v-model="filters.to_date" type="date" aria-label="结束日期" title="结束日期" />
      <button v-if="hasFilters" type="button" class="link clear-filters" @click="clearFilters"><X :size="13" />清空筛选</button>
    </div>

    <div v-if="mode === 'visual'" class="advanced">
      <label class="advanced-toggle">
        <input
          v-model="advancedOpen"
          type="checkbox"
          role="switch"
          class="switch-input"
          aria-controls="visual-advanced"
        />
        <span class="switch" aria-hidden="true"></span>
        <span>高级搜索</span>
      </label>
      <div v-if="advancedOpen" id="visual-advanced" class="advanced-panel">
        <div class="advanced-head">
          <span>相似度阈值</span>
          <span class="advanced-value">{{ visualMinScore.toFixed(2) }}</span>
        </div>
        <input
          v-model.number="visualMinScore"
          type="range"
          min="0"
          max="1"
          step="0.01"
          aria-label="画面相似度阈值"
        />
        <div class="advanced-scale">
          <span>0 不过滤</span>
          <span>0.55 推荐</span>
          <span>1 最严格</span>
        </div>
        <p class="muted">只保留帧级相似度不低于该值的结果，仅对本次检索生效。</p>
      </div>
    </div>

    <p v-if="error" class="error" role="alert">{{ error }} <button class="link" @click="run(page)">重试</button></p>

    <div v-if="!busy && !searched && !error" class="empty-state search-intro">
      <ScanSearch :size="34" />
      <strong>从一句话开始</strong>
      <p>输入台词、梗或报错码；也可以切到「搜画面」，粘贴截图或上传图片后框选区域。</p>
      <div class="intro-chips">
        <button type="button" class="chip" @click="query = 'Never gonna give you up'; run(1)">试试台词检索</button>
        <button type="button" class="chip" @click="switchMode('visual')">去搜画面 →</button>
      </div>
    </div>

    <div v-if="busy" class="skeleton-list" aria-busy="true">
      <div v-for="i in 4" :key="i" class="skeleton"></div>
    </div>

    <template v-else-if="mode === 'subtitle'">
      <ul class="results">
        <li v-for="v in subtitleHits" :key="v.video_item_id" class="card" :class="{ 'has-cover': hasCover(v.video_item_id, v.cover_key) }">
          <img v-if="hasCover(v.video_item_id, v.cover_key)" class="thumb" :src="api.cover(v.video_item_id, v.media_ver ?? 0)" alt="" loading="lazy" @error="coverFailed(v.video_item_id)" />
          <header>
            <a href="#" @click.prevent="openVideo(v.video_item_id)"><strong>{{ v.title }}</strong></a>
            <span class="muted"> · {{ v.creator_name }}</span>
            <span class="score"><Gauge :size="13" />{{ v.score.toFixed(3) }}</span>
          </header>
          <div v-for="(h, i) in v.hits" :key="i" class="hit">
            <a href="#" @click.prevent="jump(h.jump_url, v.video_item_id)">{{ fmtSeconds(h.start_sec) }} - {{ fmtSeconds(h.end_sec) }}</a>
            <span class="badge"><component :is="trackIcon(h.track)" :size="13" />{{ trackLabel(h.track, h.spk) }}</span>
            <span class="snip">{{ highlight(h).before }}<mark>{{ highlight(h).mark }}</mark>{{ highlight(h).after }}</span>
          </div>
        </li>
      </ul>
    </template>

    <template v-else-if="mode === 'visual'">
      <ul class="results">
        <li v-for="v in visualHits" :key="v.video_item_id" class="card" :class="{ 'has-cover': hasCover(v.video_item_id, v.cover_key) }">
          <img v-if="hasCover(v.video_item_id, v.cover_key)" class="thumb" :src="api.cover(v.video_item_id, v.media_ver ?? 0)" alt="" loading="lazy" @error="coverFailed(v.video_item_id)" />
          <header>
            <a href="#" @click.prevent="openVideo(v.video_item_id)"><strong>{{ v.title }}</strong></a>
            <span class="muted"> · {{ v.creator_name }}</span>
            <span class="score"><Gauge :size="13" />{{ v.score.toFixed(3) }}</span>
          </header>
          <div v-for="(h, i) in v.hits" :key="i" class="hit">
            <a href="#" @click.prevent="jump(h.jump_url, v.video_item_id)"><ScanSearch :size="13" />代表帧 {{ fmtSeconds(h.rep_sec) }}</a>
            <span class="hit-score" :title="'该帧与查询向量的相似度：' + h.score.toFixed(4)">
              <Gauge :size="12" />帧 {{ h.score.toFixed(3) }}
            </span>
            <details v-if="h.intervals.length > 1" class="intervals">
              <summary>另有 {{ h.intervals.length - 1 }} 处</summary>
              <span v-for="(iv, j) in h.intervals" :key="j" class="muted">
                {{ fmtSeconds(iv.start_sec) }}-{{ fmtSeconds(iv.end_sec) }}
              </span>
            </details>
          </div>
        </li>
      </ul>
    </template>

    <p v-if="!busy && searched && filtersDirty" class="muted dirty-hint">
      关键词或筛选已修改，请先重新检索。
      <button class="link" @click="run(1)">检索当前条件</button>
    </p>

    <div v-if="!busy && searched && total > 0" class="pager">
      <button :disabled="busy || filtersDirty || page <= 1" @click="run(page - 1)"><ChevronLeft :size="14" />上一页</button>
      <span class="count-pill">第 {{ page }} / {{ pageCount }} 页 · 共 {{ total }} 个视频</span>
      <button :disabled="busy || filtersDirty || page >= pageCount" @click="run(page + 1)">下一页<ChevronRight :size="14" /></button>
    </div>

    <div v-if="!busy && searched && !subtitleHits.length && !visualHits.length" class="empty-state">
      <Inbox :size="28" />
      <strong>没有命中</strong>
      <p>可以换个说法，或清空筛选后重试。</p>
    </div>
  </div>
</template>

<style scoped>
.search { display: grid; gap: 16px; }
.tabs {
  display: inline-flex; gap: 3px; width: max-content; padding: 4px;
  border: 1px solid var(--line); border-radius: 11px; background: var(--panel-glass);
}
.tabs button { min-height: 32px; padding: 6px 13px; border: 0; background: transparent; color: var(--muted); }
.tabs button.active {
  background: var(--accent-soft); color: var(--text);
  box-shadow: inset 0 0 0 1px rgba(124, 150, 255, .16);
}
.bar {
  display: flex; gap: 8px; flex-wrap: wrap; align-items: center;
  padding: 11px; border: 1px solid var(--line); border-radius: 13px;
  background: var(--panel-glass-soft);
}
.query-input { flex: 1 1 300px; min-width: 200px; }
.query-input > input { padding-right: 46px; }
.query-input button.query-submit {
  position: absolute; right: 4px; top: 4px; bottom: 4px;
  width: 34px; min-height: 0; height: auto; padding: 0;
  display: grid; place-items: center; border-radius: 7px; box-shadow: none;
}
.bar button { flex: none; white-space: nowrap; }
.hidden-file { display: none; }
.crop {
  display: flex; gap: 16px; align-items: flex-start; padding: 12px;
  border: 1px solid var(--line); border-radius: 13px; background: var(--panel-glass-faint);
}
.crop-frame { position: relative; max-width: 440px; }
.crop-frame img { display: block; max-width: 100%; border-radius: 9px; border: 1px solid var(--line); user-select: none; }
.crop-box { position: absolute; border: 2px solid var(--accent); background: rgba(124, 150, 255, .18); pointer-events: none; border-radius: 2px; }
.crop-side { display: grid; gap: 8px; }
.crop-name { display: inline-flex; align-items: center; gap: 6px; color: var(--text); font-size: 13px; }
.crop-name svg { color: var(--accent); }
.crop-actions { display: flex; gap: 12px; flex-wrap: wrap; }
.crop-actions .link { display: inline-flex; align-items: center; gap: 4px; font-size: 12px; }
.danger-link { color: var(--err) !important; }
.filters {
  display: flex; flex-wrap: wrap; gap: 8px; align-items: center;
  padding: 10px 11px; border: 1px solid var(--line); border-radius: 13px;
  background: var(--panel-glass-soft);
}
.filter-label {
  display: inline-flex; align-items: center; gap: 6px;
  font-size: 10px; font-weight: 600; letter-spacing: .12em; text-transform: uppercase;
  color: var(--muted); padding-right: 2px;
}
.filters :deep(.creator-picker) { min-width: 190px; }
.filters select, .filters input { min-width: 118px; width: auto; background: var(--panel); }
.filters .num { width: 96px; }
.clear-filters { display: inline-flex; align-items: center; gap: 4px; font-size: 12px; }
.advanced { display: flex; flex-direction: column; gap: 9px; }
.advanced-toggle {
  position: relative; align-self: flex-start;
  display: inline-flex; align-items: center; gap: 9px;
  padding: 2px 0; color: var(--text); font-size: 13px; font-weight: 500;
  cursor: pointer; user-select: none;
}
.switch-input { position: absolute; width: 1px; height: 1px; opacity: 0; pointer-events: none; }
.switch {
  position: relative; width: 36px; height: 20px; flex: 0 0 auto;
  border: 1px solid var(--line-strong); border-radius: 999px;
  background: var(--line); transition: background .18s ease, border-color .18s ease;
}
.switch::after {
  content: ""; position: absolute; left: 2px; top: 2px; width: 14px; height: 14px;
  border-radius: 50%; background: #fff; box-shadow: 0 1px 3px rgba(0, 0, 0, .3);
  transition: transform .18s ease;
}
.switch-input:checked + .switch { background: var(--accent); border-color: var(--accent); }
.switch-input:checked + .switch::after { transform: translateX(16px); }
.switch-input:focus-visible + .switch { outline: 2px solid var(--accent); outline-offset: 2px; }
.advanced-panel {
  display: grid; gap: 8px; padding: 13px 15px;
  border: 1px solid var(--line); border-radius: 12px;
  background: var(--panel-glass-soft);
}
.advanced-head { display: flex; align-items: baseline; justify-content: space-between; gap: 12px; font-size: 12.5px; color: var(--muted); }
.advanced-value { color: var(--accent); font-size: 16px; font-weight: 650; font-variant-numeric: tabular-nums; }
.advanced-panel input[type="range"] {
  width: 100%; height: 20px; padding: 0; border: 0; background: transparent;
  accent-color: var(--accent); cursor: pointer;
}
.advanced-panel input[type="range"]:focus { box-shadow: none; }
.advanced-scale { display: flex; justify-content: space-between; gap: 8px; color: var(--muted); font-size: 10.5px; }
.advanced-panel p { margin: 0; font-size: 11.5px; line-height: 1.5; }
.recent { display: flex; gap: 7px; align-items: center; flex-wrap: wrap; }
.recent-label { display: inline-flex; align-items: center; gap: 5px; font-size: 11px; color: var(--muted); }
.chip {
  padding: 3px 9px; border-radius: 999px; font-size: 11.5px; color: var(--muted);
  background: var(--chip-bg); border-color: var(--line);
}
.chip:hover:not(:disabled) { color: var(--text); border-color: var(--line-strong); }
.link { display: inline-flex; align-items: center; gap: 4px; background: none; border: none; color: var(--accent); cursor: pointer; padding: 0; text-align: left; }
.small { font-size: 12px; }
.dirty-hint { flex-basis: 100%; margin: 0; font-size: 13px; }
.pager { display: flex; align-items: center; justify-content: center; gap: 12px; flex-wrap: wrap; margin-top: 4px; }
.pager button { min-width: 94px; }
.skeleton-list { display: grid; gap: 10px; }
.skeleton {
  height: 96px; border-radius: 12px; border: 1px solid var(--line);
  background: linear-gradient(90deg, var(--skeleton-a), var(--skeleton-b), var(--skeleton-a)); background-size: 200% 100%;
  animation: pulse 1.3s infinite;
}
@keyframes pulse { to { background-position: -200% 0; } }
.results { list-style: none; margin: 0; padding: 0; display: grid; gap: 10px; }
.results .card { padding: 16px 18px; }
.results .card.has-cover { position: relative; min-height: 80px; padding-left: 126px; }
.results .thumb { position: absolute; left: 14px; top: 14px; width: 96px; height: 54px; object-fit: cover; border-radius: 7px; border: 1px solid rgba(255, 255, 255, .06); }
.results header { display: flex; justify-content: space-between; align-items: baseline; gap: 12px; flex-wrap: wrap; }
.results header a { color: inherit; text-decoration: none; font-size: 14px; }
.results header a:hover { color: var(--accent); }
.score {
  display: inline-flex; align-items: center; gap: 4px;
  color: var(--accent); font-size: 11px; font-variant-numeric: tabular-nums;
  background: var(--accent-soft); border: 1px solid rgba(124, 150, 255, .16);
  padding: 2px 7px; border-radius: 999px;
}
.hit { margin-top: 9px; display: flex; gap: 9px; align-items: center; flex-wrap: wrap; }
.hit a { display: inline-flex; align-items: center; gap: 4px; color: var(--accent); font-size: 12px; font-variant-numeric: tabular-nums; text-decoration: none; }
.hit .badge { font-size: 10.5px; }
.hit-score {
  display: inline-flex; align-items: center; gap: 3px;
  color: var(--muted); font-size: 10.5px; font-variant-numeric: tabular-nums;
  border: 1px solid var(--line); border-radius: 999px; padding: 1px 7px;
}
.snip { flex-basis: 100%; color: #c4cee2; font-size: 13px; line-height: 1.65; }
.intervals { display: inline-flex; gap: 8px; flex-wrap: wrap; }
.intervals summary { cursor: pointer; color: var(--muted); }
.snip mark { background: rgba(124, 150, 255, .3); color: inherit; border-radius: 2px; padding: 0 1px; }
.error { color: var(--err); font-size: 13px; }
.search-intro { margin-top: 6px; }
.intro-chips { display: flex; gap: 8px; flex-wrap: wrap; justify-content: center; margin-top: 4px; }
.intro-chips .chip { padding: 6px 11px; }
@media (max-width: 760px) {
  .query-input { flex-basis: 100%; }
  .bar button { flex: 1 1 auto; }
  .crop { flex-direction: column; }
  .crop-frame { max-width: 100%; }
  .filters :deep(.creator-picker) { min-width: 0; flex: 1 1 100%; }
  .filters select, .filters input { flex: 1 1 30%; min-width: 0; }
  .results .card.has-cover { padding-left: 16px; padding-top: 84px; }
  .results .thumb { width: calc(100% - 32px); height: 66px; }
}
</style>
