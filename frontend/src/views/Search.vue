<script setup lang="ts">
import { computed, onMounted, reactive, ref } from 'vue'
import { api, fmtSeconds, type SubtitleHit, type SubtitleVideo, type VisualVideo } from '../api'
import { friendlyError } from '../errors'
import SearchFilterDrawer, { type SearchFilterState } from '../components/SearchFilterDrawer.vue'
import Pager from '../components/Pager.vue'
import AlertBanner from '../components/AlertBanner.vue'
import EmptyState from '../components/EmptyState.vue'
import PageHeader from '../components/PageHeader.vue'
import SegmentedBar from '../components/SegmentedBar.vue'
import ToggleSwitch from '../components/ToggleSwitch.vue'
import { Badge } from '../components/ui/badge'
import { Button } from '../components/ui/button'
import { Card } from '../components/ui/card'
import { Input } from '../components/ui/input'
import { Skeleton } from '../components/ui/skeleton'
import { dayEndUnix, dayStartUnix } from '../dates'
import { highlightParts, type HighlightParts } from '../videoMeta'
import { Search as SearchIcon, Captions, AudioLines, ScanSearch, ImagePlus, History, X, LoaderCircle, Gauge, Inbox, SlidersHorizontal } from '@lucide/vue'

const emit = defineEmits<{ openCreator: [id: number]; open: [id: number] }>()

const mode = ref<'subtitle' | 'visual'>('subtitle')
const query = ref('')
const busy = ref(false)
const error = ref('')
type RenderedSubtitleHit = SubtitleHit & { hl: HighlightParts }
type RenderedSubtitleVideo = Omit<SubtitleVideo, 'hits'> & { hits: RenderedSubtitleHit[] }
const subtitleHits = ref<RenderedSubtitleVideo[]>([])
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

const filterOpen = ref(false)
const filterDrawerState = computed<SearchFilterState>(() => ({
  creatorId: Number(filters.creator_id) || null,
  platform: filters.platform,
  track: filters.track,
  videoId: filters.video_item_id,
  fromDate: filters.from_date,
  toDate: filters.to_date,
}))
const filterCount = computed(
  () =>
    (filters.creator_id ? 1 : 0) + (filters.platform ? 1 : 0) + (filters.track ? 1 : 0) +
    (filters.video_item_id ? 1 : 0) + (filters.from_date ? 1 : 0) + (filters.to_date ? 1 : 0),
)

function applyFilters(next: SearchFilterState) {
  filters.creator_id = next.creatorId ? String(next.creatorId) : ''
  filters.platform = next.platform
  filters.track = next.track
  filters.video_item_id = next.videoId
  filters.from_date = next.fromDate
  filters.to_date = next.toDate
  filterOpen.value = false
  // 应用 is a commit, not a draft: re-run so the visible results match the
  // conditions the user just confirmed.
  if (canSearch()) void run(1)
}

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
  if (filters.from_date) out.from_unix = dayStartUnix(filters.from_date)
  if (filters.to_date) out.to_unix = dayEndUnix(filters.to_date)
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
      subtitleHits.value = res.items.map((v) => ({
        ...v,
        hits: v.hits.map((h) => ({ ...h, hl: highlightParts(h) })),
      }))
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
  emit('open', videoId)
}

function openVideo(id: number) {
  emit('open', id)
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
  <div class="grid gap-4" @paste="onPaste">
    <PageHeader title="多模态检索" subtitle="用一句台词、一段描述或一张图片，找到视频里的那一刻。">
      <template #icon><SearchIcon :size="19" /></template>
      <template #actions>
        <span
          v-if="searched && !busy"
          class="inline-flex h-7 items-center gap-1.5 rounded-full border border-border bg-card px-2.5 text-xs text-muted-foreground tabular-nums"
        >
          <Gauge :size="13" />{{ total }} 个视频
        </span>
      </template>
    </PageHeader>

    <div class="flex flex-wrap items-center gap-2 rounded-[13px] border border-border bg-[color:var(--panel-glass-soft)] p-[11px]">
      <SegmentedBar>
        <button
          type="button"
          class="inline-flex h-8 items-center justify-center gap-1.5 rounded-[7px] border px-3 text-[13px] font-medium transition-colors outline-none focus-visible:ring-[2px] focus-visible:ring-brand-soft"
          :class="mode === 'subtitle'
            ? 'border-brand/35 bg-brand-soft text-foreground'
            : 'border-transparent bg-transparent text-muted-foreground hover:text-foreground'"
          @click="switchMode('subtitle')"
        >
          <Captions :size="15" />搜台词
        </button>
        <button
          type="button"
          class="inline-flex h-8 items-center justify-center gap-1.5 rounded-[7px] border px-3 text-[13px] font-medium transition-colors outline-none focus-visible:ring-[2px] focus-visible:ring-brand-soft"
          :class="mode === 'visual'
            ? 'border-brand/35 bg-brand-soft text-foreground'
            : 'border-transparent bg-transparent text-muted-foreground hover:text-foreground'"
          @click="switchMode('visual')"
        >
          <ScanSearch :size="15" />搜画面
        </button>
      </SegmentedBar>

      <div class="relative min-w-[200px] flex-[1_1_200px] max-[760px]:basis-full">
        <SearchIcon :size="16" class="pointer-events-none absolute top-1/2 left-3 -translate-y-1/2 text-muted-foreground" />
        <Input
          v-model="query"
          aria-label="检索台词或画面"
          maxlength="64"
          class="pr-11 pl-9"
          :placeholder="mode === 'subtitle'
            ? '台词、梗、报错码，空格分词'
            : imageData ? '可再补充画面描述（可选）' : '画面描述文本，或粘贴/选择一张图片'"
          @keyup.enter="run(1)"
        />
        <Button
          type="button"
          size="icon-sm"
          class="absolute top-1 right-1 bottom-1 size-auto w-[34px] rounded-[7px] shadow-none"
          :disabled="busy"
          :aria-label="busy ? '检索中' : '检索'"
          :aria-busy="busy"
          @click="run(1)"
        >
          <LoaderCircle v-if="busy" class="animate-spin" :size="15" />
          <SearchIcon v-else :size="15" />
        </Button>
      </div>

      <template v-if="mode === 'visual'">
        <input ref="fileInput" type="file" accept="image/*" class="hidden" @change="onFile">
        <Button type="button" variant="outline" class="max-[760px]:flex-1" :disabled="busy" @click="pickImage">
          <ImagePlus :size="15" />选择图片
        </Button>
      </template>

      <Button
        type="button"
        variant="outline"
        class="max-[760px]:flex-1"
        :class="filterCount > 0 ? 'border-brand/35 bg-brand-soft bg-none text-brand hover:border-brand/45 hover:bg-brand-soft hover:text-brand' : ''"
        @click="filterOpen = true"
      >
        <SlidersHorizontal :size="14" />筛选
        <span
          v-if="filterCount"
          class="inline-grid h-4 min-w-4 place-items-center rounded-full bg-brand px-1 text-[10px] text-background tabular-nums"
        >
          {{ filterCount }}
        </span>
      </Button>

      <Button v-if="hasFilters" type="button" variant="outline" class="text-muted-foreground max-[760px]:flex-1" @click="clearFilters">
        <X :size="14" />清空筛选
      </Button>
    </div>

    <div v-if="recent.length" class="flex flex-wrap items-center gap-2" aria-label="最近检索">
      <span class="inline-flex items-center gap-1 text-[11px] text-muted-foreground"><History :size="14" />最近</span>
      <button
        v-for="r in recent"
        :key="r"
        type="button"
        class="inline-flex h-7 items-center rounded-full border border-border bg-[color:var(--chip-bg)] px-2.5 text-xs text-muted-foreground transition-colors outline-none hover:not-disabled:border-brand/35 hover:not-disabled:bg-brand-soft hover:not-disabled:text-foreground focus-visible:ring-[2px] focus-visible:ring-brand-soft disabled:opacity-45"
        :disabled="busy"
        @click="useRecent(r)"
      >
        {{ r }}
      </button>
      <Button type="button" variant="link" size="inline" class="text-xs" @click="clearRecent">清除</Button>
    </div>

    <div
      v-if="mode === 'visual' && imageData"
      class="flex items-start gap-4 rounded-[13px] border border-border bg-[color:var(--panel-glass-faint)] p-3 max-[760px]:flex-col"
    >
      <div class="relative max-w-[440px] max-[760px]:max-w-full">
        <img
          ref="preview"
          :src="imageData"
          alt="查询图片"
          draggable="false"
          class="block max-w-full rounded-[9px] border border-border select-none"
          @pointerdown.prevent="pointerDown"
          @pointermove.prevent="pointerMove"
          @pointerup="pointerUp"
          @pointercancel="pointerUp"
        >
        <div
          v-if="box"
          class="pointer-events-none absolute rounded-[2px] border-2 border-brand bg-brand/20"
          :style="{ left: box.x + 'px', top: box.y + 'px', width: box.w + 'px', height: box.h + 'px' }"
        />
      </div>
      <div class="grid gap-2">
        <span class="inline-flex items-center gap-1.5 text-[13px] text-foreground">
          <ImagePlus :size="14" class="text-brand" />{{ imageName }}
        </span>
        <p class="m-0 text-[13px] text-muted-foreground">{{ box ? "将检索框选区域" : "在图片上拖拽可框选子图" }}</p>
        <div class="flex flex-wrap gap-3">
          <Button type="button" variant="link" size="inline" class="text-xs" @click="clearCrop"><X :size="13" />取消框选</Button>
          <Button type="button" variant="link" size="inline" class="text-xs text-err hover:text-err" @click="clearImage"><X :size="13" />移除图片</Button>
        </div>
      </div>
    </div>

    <div v-if="mode === 'visual'" class="flex flex-col gap-2.5">
      <ToggleSwitch
        v-model="advancedOpen"
        class="self-start py-0.5 text-[13px] font-medium text-foreground"
        aria-controls="visual-advanced"
      >
        高级搜索
      </ToggleSwitch>
      <div
        v-if="advancedOpen"
        id="visual-advanced"
        class="grid gap-2 rounded-[12px] border border-border bg-[color:var(--panel-glass-soft)] px-4 py-3.5"
      >
        <div class="flex items-baseline justify-between gap-3 text-[12.5px] text-muted-foreground">
          <span>相似度阈值</span>
          <span class="text-base font-semibold text-brand tabular-nums">{{ visualMinScore.toFixed(2) }}</span>
        </div>
        <input
          v-model.number="visualMinScore"
          type="range"
          min="0"
          max="1"
          step="0.01"
          aria-label="画面相似度阈值"
          class="h-5 w-full cursor-pointer accent-brand"
        >
        <div class="flex justify-between gap-2 text-[10.5px] text-muted-foreground">
          <span>0 不过滤</span>
          <span>0.55 推荐</span>
          <span>1 最严格</span>
        </div>
        <p class="m-0 text-[11.5px] leading-normal text-muted-foreground">只保留帧级相似度不低于该值的结果，仅对本次检索生效。</p>
      </div>
    </div>

    <AlertBanner v-if="error" tone="err">
      <span>{{ error }}</span>
      <Button type="button" variant="link" size="inline" @click="run(page)">重试</Button>
    </AlertBanner>

    <EmptyState
      v-if="!busy && !searched && !error"
      title="从一句话开始"
      description="输入台词、梗或报错码；也可以切到「搜画面」，粘贴截图或上传图片后框选区域。"
      class="mt-1.5"
    >
      <template #icon><ScanSearch :size="34" /></template>
      <div class="mt-1 flex flex-wrap justify-center gap-2">
        <button
          type="button"
          class="inline-flex h-8 items-center rounded-full border border-border bg-[color:var(--chip-bg)] px-3 text-xs text-muted-foreground transition-colors hover:border-brand/35 hover:bg-brand-soft hover:text-foreground"
          @click="query = 'Never gonna give you up'; run(1)"
        >
          试试台词检索
        </button>
        <button
          type="button"
          class="inline-flex h-8 items-center rounded-full border border-border bg-[color:var(--chip-bg)] px-3 text-xs text-muted-foreground transition-colors hover:border-brand/35 hover:bg-brand-soft hover:text-foreground"
          @click="switchMode('visual')"
        >
          去搜画面 →
        </button>
      </div>
    </EmptyState>

    <div v-if="busy" class="grid gap-2.5" aria-busy="true">
      <Skeleton v-for="i in 4" :key="i" class="h-24" />
    </div>

    <template v-else-if="mode === 'subtitle'">
      <ul class="m-0 grid list-none gap-2.5 p-0">
        <Card
          v-for="v in subtitleHits"
          :key="v.video_item_id"
          as="li"
          class="px-[18px] py-4"
          :class="hasCover(v.video_item_id, v.cover_key)
            ? 'relative min-h-20 pl-[126px] max-[760px]:pt-[88px] max-[760px]:pl-4'
            : ''"
        >
          <img
            v-if="hasCover(v.video_item_id, v.cover_key)"
            :src="api.cover(v.video_item_id, v.media_ver ?? 0)"
            alt=""
            loading="lazy"
            class="absolute top-3.5 left-3.5 h-[54px] w-24 rounded-[7px] border border-border object-cover max-[760px]:h-[66px] max-[760px]:w-[calc(100%-32px)]"
            @error="coverFailed(v.video_item_id)"
          >
          <header class="flex flex-wrap items-baseline gap-1">
            <a href="#" class="text-[14px] text-foreground hover:text-brand hover:underline" @click.prevent="openVideo(v.video_item_id)">
              <strong>{{ v.title }}</strong>
            </a>
            <span class="text-[13px] text-muted-foreground"> · {{ v.creator_name }}</span>
            <Badge variant="brand" class="ml-auto tabular-nums">
              <Gauge :size="12" />{{ v.score.toFixed(3) }}
            </Badge>
          </header>
          <div v-for="(h, i) in v.hits" :key="i" class="mt-2.5 flex flex-wrap items-center gap-2.5">
            <a
              href="#"
              class="inline-flex items-center gap-1 text-xs text-brand tabular-nums hover:underline"
              @click.prevent="jump(h.jump_url, v.video_item_id)"
            >
              {{ fmtSeconds(h.start_sec) }} - {{ fmtSeconds(h.end_sec) }}
            </a>
            <Badge class="text-[10.5px]">
              <component :is="trackIcon(h.track)" :size="12" />{{ trackLabel(h.track, h.spk) }}
            </Badge>
            <span class="basis-full text-[13px] leading-[1.65] text-foreground-soft">
              {{ h.hl.before }}<mark class="rounded-[2px] bg-brand/30 px-0.5 text-inherit">{{ h.hl.mark }}</mark>{{ h.hl.after }}
            </span>
          </div>
        </Card>
      </ul>
    </template>

    <template v-else-if="mode === 'visual'">
      <ul class="m-0 grid list-none gap-2.5 p-0">
        <Card
          v-for="v in visualHits"
          :key="v.video_item_id"
          as="li"
          class="px-[18px] py-4"
          :class="hasCover(v.video_item_id, v.cover_key)
            ? 'relative min-h-20 pl-[126px] max-[760px]:pt-[88px] max-[760px]:pl-4'
            : ''"
        >
          <img
            v-if="hasCover(v.video_item_id, v.cover_key)"
            :src="api.cover(v.video_item_id, v.media_ver ?? 0)"
            alt=""
            loading="lazy"
            class="absolute top-3.5 left-3.5 h-[54px] w-24 rounded-[7px] border border-border object-cover max-[760px]:h-[66px] max-[760px]:w-[calc(100%-32px)]"
            @error="coverFailed(v.video_item_id)"
          >
          <header class="flex flex-wrap items-baseline gap-1">
            <a href="#" class="text-[14px] text-foreground hover:text-brand hover:underline" @click.prevent="openVideo(v.video_item_id)">
              <strong>{{ v.title }}</strong>
            </a>
            <span class="text-[13px] text-muted-foreground"> · {{ v.creator_name }}</span>
            <Badge variant="brand" class="ml-auto tabular-nums">
              <Gauge :size="12" />{{ v.score.toFixed(3) }}
            </Badge>
          </header>
          <div v-for="(h, i) in v.hits" :key="i" class="mt-2.5 flex flex-wrap items-center gap-2.5">
            <a
              href="#"
              class="inline-flex items-center gap-1 text-xs text-brand tabular-nums hover:underline"
              @click.prevent="jump(h.jump_url, v.video_item_id)"
            >
              <ScanSearch :size="13" />代表帧 {{ fmtSeconds(h.rep_sec) }}
            </a>
            <Badge :title="'该帧与查询向量的相似度：' + h.score.toFixed(4)" class="tabular-nums">
              <Gauge :size="12" />帧 {{ h.score.toFixed(3) }}
            </Badge>
            <details v-if="h.intervals.length > 1" class="inline-flex flex-wrap gap-2 text-xs">
              <summary class="cursor-pointer text-muted-foreground">另有 {{ h.intervals.length - 1 }} 处</summary>
              <span v-for="(iv, j) in h.intervals" :key="j" class="text-muted-foreground tabular-nums">
                {{ fmtSeconds(iv.start_sec) }}-{{ fmtSeconds(iv.end_sec) }}
              </span>
            </details>
          </div>
        </Card>
      </ul>
    </template>

    <p v-if="!busy && searched && filtersDirty" class="m-0 text-[13px] text-muted-foreground">
      关键词或筛选已修改，请先重新检索。
      <Button type="button" variant="link" size="inline" class="ml-1" @click="run(1)">检索当前条件</Button>
    </p>

    <Pager
      v-if="!busy && searched && total > 0"
      :page="page"
      :page-count="pageCount"
      :disabled="busy || filtersDirty"
      @change="run"
    />

    <EmptyState
      v-if="!busy && searched && !subtitleHits.length && !visualHits.length"
      title="没有命中"
      description="可以换个说法，或清空筛选后重试。"
    >
      <template #icon><Inbox :size="28" /></template>
    </EmptyState>

    <SearchFilterDrawer
      :open="filterOpen"
      :state="filterDrawerState"
      :platforms="platforms"
      :track-visible="mode === 'subtitle'"
      @close="filterOpen = false"
      @apply="applyFilters"
      @open-creator="emit('openCreator', $event)"
    />
  </div>
</template>
