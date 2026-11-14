<script setup lang="ts">
import { computed, onMounted, reactive, ref, watch } from "vue"
import { useRoute, useRouter, type LocationQuery, type LocationQueryRaw } from "vue-router"
import {
  api,
  fmtSeconds,
  type SubtitleHit,
  type SubtitleVideo,
  type Video,
  type VisualHit,
  type VisualVideo,
} from "../api"
import AlertBanner from "../components/AlertBanner.vue"
import EmptyState from "../components/EmptyState.vue"
import ImageCropDialog, { type CropBox } from "../components/ImageCropDialog.vue"
import PageHeader from "../components/PageHeader.vue"
import Pager from "../components/Pager.vue"
import SegmentedBar from "../components/SegmentedBar.vue"
import VideoCover from "../components/VideoCover.vue"
import VideoRowCard from "../components/VideoRowCard.vue"
import VisualHitsDrawer from "../components/VisualHitsDrawer.vue"
import VisualTimelineBar from "../components/VisualTimelineBar.vue"
import WorkspaceFilterDrawer, {
  type WorkspaceFilterState,
  type WorkspaceMode,
} from "../components/WorkspaceFilterDrawer.vue"
import { Badge } from "../components/ui/badge"
import { Button } from "../components/ui/button"
import { Card } from "../components/ui/card"
import { Input } from "../components/ui/input"
import { Skeleton } from "../components/ui/skeleton"
import { dayEndUnix, dayStartUnix } from "../dates"
import { friendlyError } from "../errors"
import { highlightParts, type HighlightParts } from "../videoMeta"
import { scoreRangeFromVideos } from "../visualHeatmap"
import {
  AudioLines,
  Captions,
  ChevronRight,
  Clock3,
  Crop,
  ExternalLink,
  Film,
  Gauge,
  ImagePlus,
  Inbox,
  LibraryBig,
  List,
  LoaderCircle,
  ScanSearch,
  Search as SearchIcon,
  SlidersHorizontal,
  UserRound,
  X,
} from "@lucide/vue"

const emit = defineEmits<{ open: [id: number]; openCreator: [id: number] }>()

const PAGE_SIZE = 20
const MAX_SEARCH_PAGES = 50
const MAX_IMAGE_BYTES = 10 * 1024 * 1024
const FALLBACK_PLATFORMS = ["bilibili", "youtube", "other"]

const VALID_MODES = new Set<WorkspaceMode>(["videos", "subtitle", "visual"])
const VALID_STATUSES = new Set(["", "ready", "processing", "failed", "cancelled"])
const VALID_SORTS = new Set(["newest", "published", "oldest", "updated", "title"])
const VALID_TRACKS = new Set(["", "cc", "asr"])

type RenderedSubtitleHit = SubtitleHit & { hl: HighlightParts }
type RenderedSubtitleVideo = Omit<SubtitleVideo, "hits"> & { hits: RenderedSubtitleHit[] }

interface TabBucket<T> {
  items: T[]
  total: number
  page: number
  loading: boolean
  error: string
  searched: boolean
  lastRunKey: string
  seq: number
}

const route = useRoute()
const router = useRouter()

const mode = ref<WorkspaceMode>("videos")
const q = ref("")
const creatorId = ref<number | null>(null)
const videoItemId = ref<number | null>(null)
const platform = ref("")
const status = ref("")
const sort = ref("newest")
const track = ref("")
const fromDate = ref("")
const toDate = ref("")

const platformOptions = ref<string[]>([])
const filterOpen = ref(false)
const cropDialogOpen = ref(false)
const fileInput = ref<HTMLInputElement | null>(null)

const imageData = ref("")
const imageName = ref("")
const cropBox = ref<CropBox | null>(null)
const croppedDataUrl = ref("")
const imageRevision = ref(0)

const activeDrawerVideo = ref<VisualVideo | null>(null)
const hitsDrawerOpen = ref(false)
const failedCovers = reactive(new Set<number>())

const videosState = reactive<TabBucket<Video>>({
  items: [],
  total: 0,
  page: 1,
  loading: false,
  error: "",
  searched: false,
  lastRunKey: "",
  seq: 0,
})

const subtitleState = reactive<TabBucket<RenderedSubtitleVideo>>({
  items: [],
  total: 0,
  page: 1,
  loading: false,
  error: "",
  searched: false,
  lastRunKey: "",
  seq: 0,
})

const visualState = reactive<TabBucket<VisualVideo>>({
  items: [],
  total: 0,
  page: 1,
  loading: false,
  error: "",
  searched: false,
  lastRunKey: "",
  seq: 0,
})

let suppressRouteSync = false

const isLibraryTabRoute = computed(
  () => route.name === "tab" && (route.params.tab === "library" || !route.params.tab),
)

const platforms = computed(() =>
  platformOptions.value.length ? platformOptions.value : FALLBACK_PLATFORMS,
)

const activeImagePayload = computed(() => croppedDataUrl.value || imageData.value)
const visualPageScoreRange = computed(() => scoreRangeFromVideos(visualState.items))

const currentLoading = computed(() => {
  if (mode.value === "videos") return videosState.loading
  if (mode.value === "subtitle") return subtitleState.loading
  return visualState.loading
})

const currentError = computed(() => {
  if (mode.value === "videos") return videosState.error
  if (mode.value === "subtitle") return subtitleState.error
  return visualState.error
})

const currentTotal = computed(() => {
  if (mode.value === "videos") return videosState.total
  if (mode.value === "subtitle") return subtitleState.total
  return visualState.total
})

const currentPage = computed(() => {
  if (mode.value === "videos") return videosState.page
  if (mode.value === "subtitle") return subtitleState.page
  return visualState.page
})

const currentSearched = computed(() => {
  if (mode.value === "videos") return videosState.searched
  if (mode.value === "subtitle") return subtitleState.searched
  return visualState.searched
})

const currentPageCount = computed(() => {
  const raw = Math.max(1, Math.ceil(currentTotal.value / PAGE_SIZE))
  return mode.value === "videos" ? raw : Math.min(MAX_SEARCH_PAGES, raw)
})

const filterDrawerState = computed<WorkspaceFilterState>(() => ({
  creatorId: creatorId.value,
  platform: platform.value,
  status: status.value,
  sort: sort.value,
  track: track.value,
  fromDate: fromDate.value,
  toDate: toDate.value,
}))

const filterCount = computed(() => {
  let count =
    (creatorId.value ? 1 : 0) +
    (videoItemId.value ? 1 : 0) +
    (platform.value ? 1 : 0) +
    (fromDate.value ? 1 : 0) +
    (toDate.value ? 1 : 0)
  if (mode.value === "videos") {
    count += (status.value ? 1 : 0) + (sort.value !== "newest" ? 1 : 0)
  } else if (mode.value === "subtitle") {
    count += track.value ? 1 : 0
  }
  return count
})

const hasAnyCriteria = computed(() =>
  Boolean(
    q.value.trim() ||
      imageData.value ||
      creatorId.value ||
      videoItemId.value ||
      platform.value ||
      status.value ||
      sort.value !== "newest" ||
      track.value ||
      fromDate.value ||
      toDate.value,
  ),
)

const isCurrentTabDirty = computed(() => {
  if (mode.value === "videos") {
    return videosState.searched && videosState.lastRunKey !== "" && videosRunKey() !== videosState.lastRunKey
  }
  if (mode.value === "subtitle") {
    return subtitleState.searched && subtitleState.lastRunKey !== "" && subtitleRunKey() !== subtitleState.lastRunKey
  }
  return visualState.searched && visualState.lastRunKey !== "" && visualRunKey() !== visualState.lastRunKey
})

const searchPlaceholder = computed(() => {
  if (mode.value === "videos") {
    return "搜索标题、BV / av / YouTube ID 或粘贴视频链接；也可 Ctrl+V 粘贴截图搜画面"
  }
  if (mode.value === "subtitle") {
    return "输入台词、梗或报错码（空格分词）"
  }
  return imageData.value ? "可补充画面描述文本（可选），按回车检索" : "输入画面描述文本，或点击右侧「按图」/ Ctrl+V 粘贴截图"
})

function querySingle(val: LocationQuery[string] | undefined): string {
  if (typeof val === "string") return val.trim()
  if (Array.isArray(val) && typeof val[0] === "string") return val[0].trim()
  return ""
}

function queryPositiveInt(val: LocationQuery[string] | undefined): number | null {
  const raw = querySingle(val)
  if (!/^\d+$/.test(raw)) return null
  const n = Number(raw)
  return Number.isSafeInteger(n) && n > 0 ? n : null
}

function buildDesiredQuery(): Record<string, string> {
  const out: Record<string, string> = {}
  if (mode.value !== "videos") out.mode = mode.value
  if (q.value.trim()) out.q = q.value.trim()
  if (creatorId.value) out.creator = String(creatorId.value)
  if (videoItemId.value) out.video = String(videoItemId.value)
  if (platform.value) out.platform = platform.value
  if (status.value) out.status = status.value
  if (sort.value && sort.value !== "newest") out.sort = sort.value
  if (track.value) out.track = track.value
  if (fromDate.value) out.from = fromDate.value
  if (toDate.value) out.to = toDate.value
  return out
}

function sameRouteQuery(desired: Record<string, string>, actual: LocationQuery): boolean {
  const keys = new Set([...Object.keys(desired), ...Object.keys(actual)])
  for (const k of keys) {
    if ((desired[k] ?? "") !== querySingle(actual[k])) return false
  }
  return true
}

async function syncUrlQuery() {
  if (!isLibraryTabRoute.value) return
  const desired = buildDesiredQuery()
  if (sameRouteQuery(desired, route.query)) return
  suppressRouteSync = true
  try {
    await router.replace({
      name: "tab",
      params: { tab: "library" },
      query: desired as LocationQueryRaw,
    })
  } finally {
    suppressRouteSync = false
  }
}

function applyRouteQuery(queryObj: LocationQuery) {
  const rawMode = querySingle(queryObj.mode) as WorkspaceMode
  const nextMode: WorkspaceMode = VALID_MODES.has(rawMode) ? rawMode : "videos"
  const rawStatus = querySingle(queryObj.status)
  const rawSort = querySingle(queryObj.sort)
  const rawTrack = querySingle(queryObj.track)

  mode.value = nextMode
  q.value = querySingle(queryObj.q)
  creatorId.value = queryPositiveInt(queryObj.creator)
  videoItemId.value = queryPositiveInt(queryObj.video)
  platform.value = querySingle(queryObj.platform)
  status.value = VALID_STATUSES.has(rawStatus) ? rawStatus : ""
  sort.value = VALID_SORTS.has(rawSort) ? rawSort : "newest"
  track.value = VALID_TRACKS.has(rawTrack) ? rawTrack : ""
  fromDate.value = querySingle(queryObj.from)
  toDate.value = querySingle(queryObj.to)

  // Resetting to bare /library via sidebar navigation clears attached image state.
  if (nextMode === "videos" && Object.keys(queryObj).length === 0 && imageData.value) {
    clearImageStateOnly()
  }
}

function videosRunKey(): string {
  return JSON.stringify({
    q: q.value.trim(),
    creatorId: creatorId.value,
    platform: platform.value,
    status: status.value,
    sort: sort.value,
    fromDate: fromDate.value,
    toDate: toDate.value,
  })
}

function buildContentFilters(targetMode: "subtitle" | "visual"): Record<string, unknown> {
  const out: Record<string, unknown> = {}
  if (creatorId.value) out.creator_id = creatorId.value
  if (videoItemId.value) out.video_item_id = videoItemId.value
  if (platform.value) out.platform = platform.value
  if (fromDate.value) out.from_unix = dayStartUnix(fromDate.value)
  if (toDate.value) out.to_unix = dayEndUnix(toDate.value)
  if (targetMode === "subtitle" && track.value) out.track = track.value
  return out
}

function subtitleRunKey(): string {
  return JSON.stringify({
    q: q.value.trim(),
    filters: buildContentFilters("subtitle"),
  })
}

function visualRunKey(): string {
  return JSON.stringify({
    q: q.value.trim(),
    imageRev: imageData.value ? imageRevision.value : 0,
    filters: buildContentFilters("visual"),
  })
}

function canRunTab(targetMode: WorkspaceMode): boolean {
  if (targetMode === "videos") return true
  if (targetMode === "subtitle") return Boolean(q.value.trim())
  return Boolean(q.value.trim() || imageData.value)
}

function validateDateRange(): string {
  if (fromDate.value && toDate.value && fromDate.value > toDate.value) {
    return "起始日期不能晚于结束日期"
  }
  return ""
}

async function loadMeta() {
  try {
    const res = await api.creators({ page: 1, size: 1 })
    platformOptions.value = res.platforms
  } catch {
    // Platform options fall back cleanly if creator metadata fails.
  }
}

async function runVideos(targetPage = 1) {
  const dateErr = validateDateRange()
  if (dateErr) {
    videosState.seq++
    videosState.loading = false
    videosState.error = dateErr
    return
  }
  const key = videosRunKey()
  if (targetPage !== 1 && videosState.lastRunKey && key !== videosState.lastRunKey) {
    targetPage = 1
  }
  const seq = ++videosState.seq
  videosState.error = ""
  videosState.loading = true
  try {
    const res = await api.videos({
      page: targetPage,
      size: PAGE_SIZE,
      creatorId: creatorId.value ?? undefined,
      q: q.value,
      status: status.value,
      platform: platform.value,
      sort: sort.value,
      fromUnix: dayStartUnix(fromDate.value),
      toUnix: dayEndUnix(toDate.value),
    })
    if (seq !== videosState.seq) return
    videosState.items = res.items
    videosState.total = res.total
    videosState.page = res.page
    videosState.searched = true
    videosState.lastRunKey = key
  } catch (e) {
    if (seq === videosState.seq) videosState.error = friendlyError(e)
  } finally {
    if (seq === videosState.seq) videosState.loading = false
  }
}

async function runSubtitle(targetPage = 1) {
  if (!q.value.trim()) {
    subtitleState.seq++
    subtitleState.loading = false
    subtitleState.error = ""
    subtitleState.searched = false
    subtitleState.lastRunKey = ""
    subtitleState.items = []
    subtitleState.total = 0
    subtitleState.page = 1
    return
  }
  const dateErr = validateDateRange()
  if (dateErr) {
    subtitleState.seq++
    subtitleState.loading = false
    subtitleState.error = dateErr
    return
  }
  const key = subtitleRunKey()
  if (targetPage !== 1 && subtitleState.lastRunKey && key !== subtitleState.lastRunKey) {
    targetPage = 1
  }
  const seq = ++subtitleState.seq
  subtitleState.error = ""
  subtitleState.loading = true
  try {
    const res = await api.searchSubtitle(q.value.trim(), targetPage, buildContentFilters("subtitle"))
    if (seq !== subtitleState.seq) return
    subtitleState.items = res.items.map((v) => ({
      ...v,
      hits: v.hits.map((h) => ({ ...h, hl: highlightParts(h) })),
    }))
    subtitleState.total = res.total
    const maxPage = Math.min(MAX_SEARCH_PAGES, Math.max(1, Math.ceil(res.total / PAGE_SIZE)))
    subtitleState.page = Math.min(Math.max(1, targetPage), maxPage)
    subtitleState.searched = true
    subtitleState.lastRunKey = key
    failedCovers.clear()
  } catch (e) {
    if (seq !== subtitleState.seq) return
    subtitleState.error = friendlyError(e)
    subtitleState.items = []
    subtitleState.total = 0
    subtitleState.page = 1
  } finally {
    if (seq === subtitleState.seq) subtitleState.loading = false
  }
}

async function runVisual(targetPage = 1) {
  if (!q.value.trim() && !imageData.value) {
    visualState.seq++
    visualState.loading = false
    visualState.error = ""
    visualState.searched = false
    visualState.lastRunKey = ""
    visualState.items = []
    visualState.total = 0
    visualState.page = 1
    return
  }
  const dateErr = validateDateRange()
  if (dateErr) {
    visualState.seq++
    visualState.loading = false
    visualState.error = dateErr
    return
  }
  const key = visualRunKey()
  if (targetPage !== 1 && visualState.lastRunKey && key !== visualState.lastRunKey) {
    targetPage = 1
  }
  const seq = ++visualState.seq
  visualState.error = ""
  visualState.loading = true
  hitsDrawerOpen.value = false
  try {
    const res = await api.searchVisual({
      text: q.value.trim(),
      image: activeImagePayload.value || undefined,
      filters: buildContentFilters("visual"),
      page: targetPage,
    })
    if (seq !== visualState.seq) return
    visualState.items = res.items
    visualState.total = res.total
    const maxPage = Math.min(MAX_SEARCH_PAGES, Math.max(1, Math.ceil(res.total / PAGE_SIZE)))
    visualState.page = Math.min(Math.max(1, targetPage), maxPage)
    visualState.searched = true
    visualState.lastRunKey = key
    failedCovers.clear()
  } catch (e) {
    if (seq !== visualState.seq) return
    visualState.error = friendlyError(e)
    visualState.items = []
    visualState.total = 0
    visualState.page = 1
  } finally {
    if (seq === visualState.seq) visualState.loading = false
  }
}

function runActiveTab(targetPage = 1) {
  if (mode.value === "videos") return runVideos(targetPage)
  if (mode.value === "subtitle") return runSubtitle(targetPage)
  return runVisual(targetPage)
}

/**
 * Lazy per-tab execution: reuses cached in-memory results if the active tab's
 * runKey already matches; otherwise triggers ONLY the active tab when valid.
 */
function ensureActiveTabLoaded() {
  if (mode.value === "videos") {
    if (!videosState.searched || videosState.lastRunKey !== videosRunKey()) {
      void runVideos(1)
    }
    return
  }
  if (mode.value === "subtitle") {
    if (!canRunTab("subtitle")) {
      subtitleState.searched = false
      subtitleState.lastRunKey = ""
      subtitleState.items = []
      subtitleState.total = 0
      subtitleState.page = 1
      subtitleState.error = ""
      return
    }
    if (!subtitleState.searched || subtitleState.lastRunKey !== subtitleRunKey()) {
      void runSubtitle(1)
    }
    return
  }
  if (!canRunTab("visual")) {
    visualState.searched = false
    visualState.lastRunKey = ""
    visualState.items = []
    visualState.total = 0
    visualState.page = 1
    visualState.error = ""
    return
  }
  if (!visualState.searched || visualState.lastRunKey !== visualRunKey()) {
    void runVisual(1)
  }
}

function submitSearch() {
  void syncUrlQuery()
  void runActiveTab(1)
}

function openHitsDrawer(video: VisualVideo) {
  activeDrawerVideo.value = video
  hitsDrawerOpen.value = true
}

function switchMode(next: WorkspaceMode) {
  if (next === mode.value) return
  mode.value = next
  hitsDrawerOpen.value = false
  void syncUrlQuery()
  ensureActiveTabLoaded()
}

function applyFilterDrawer(next: WorkspaceFilterState) {
  creatorId.value = next.creatorId
  platform.value = next.platform
  status.value = next.status
  sort.value = next.sort
  track.value = next.track
  fromDate.value = next.fromDate
  toDate.value = next.toDate
  filterOpen.value = false
  void syncUrlQuery()
  ensureActiveTabLoaded()
}

function clearImageStateOnly() {
  imageData.value = ""
  imageName.value = ""
  cropBox.value = null
  croppedDataUrl.value = ""
  imageRevision.value++
}

function clearImage() {
  clearImageStateOnly()
  hitsDrawerOpen.value = false
  if (mode.value === "visual") {
    if (q.value.trim()) void runVisual(1)
    else ensureActiveTabLoaded()
  }
}

function clearVideoScope() {
  videoItemId.value = null
  void syncUrlQuery()
  ensureActiveTabLoaded()
}

function clearAll() {
  q.value = ""
  creatorId.value = null
  videoItemId.value = null
  platform.value = ""
  status.value = ""
  sort.value = "newest"
  track.value = ""
  fromDate.value = ""
  toDate.value = ""
  clearImageStateOnly()
  hitsDrawerOpen.value = false
  void syncUrlQuery()
  ensureActiveTabLoaded()
}

function pickImage() {
  fileInput.value?.click()
}

function readImage(file: File): Promise<void> {
  if (file.size > MAX_IMAGE_BYTES) return Promise.reject(new Error("图片不能超过 10 MB"))
  return new Promise<void>((resolve, reject) => {
    const reader = new FileReader()
    reader.onload = () => {
      imageData.value = String(reader.result ?? "")
      imageName.value = file.name || "粘贴的截图"
      cropBox.value = null
      croppedDataUrl.value = ""
      imageRevision.value++
      resolve()
    }
    reader.onerror = () => reject(reader.error)
    reader.readAsDataURL(file)
  })
}

async function attachImageFile(file: File) {
  visualState.error = ""
  try {
    await readImage(file)
    mode.value = "visual"
    void syncUrlQuery()
    void runVisual(1)
  } catch (e) {
    mode.value = "visual"
    visualState.error = e instanceof Error ? e.message : "图片读取失败"
  }
}

async function onFileChange(event: Event) {
  const input = event.target as HTMLInputElement
  const file = input.files?.[0]
  if (file) await attachImageFile(file)
  input.value = ""
}

async function onPaste(event: ClipboardEvent) {
  const item = Array.from(event.clipboardData?.items ?? []).find((i) => i.type.startsWith("image/"))
  const file = item?.getAsFile()
  if (!file) return
  event.preventDefault()
  await attachImageFile(file)
}

function onApplyCrop(payload: { box: CropBox | null; croppedDataUrl: string }) {
  cropBox.value = payload.box
  croppedDataUrl.value = payload.croppedDataUrl
  cropDialogOpen.value = false
  imageRevision.value++
  if (mode.value !== "visual") {
    mode.value = "visual"
    void syncUrlQuery()
  }
  void runVisual(1)
}

function gotoPage(target: number) {
  if (currentLoading.value || target < 1 || target > currentPageCount.value || target === currentPage.value) return
  void runActiveTab(target)
}

function retryCurrent() {
  void runActiveTab(currentPage.value || 1)
}

function openCreatorFromDrawer(id: number) {
  filterOpen.value = false
  emit("openCreator", id)
}

function openCreatorDetail() {
  if (creatorId.value) emit("openCreator", creatorId.value)
}

function hasCover(id: number, hash: string | null | undefined): boolean {
  return Boolean(hash) && !failedCovers.has(id)
}

function coverFailed(id: number) {
  failedCovers.add(id)
}

function jumpTo(url: string | undefined, fallbackVideoId: number) {
  if (url) {
    window.open(url, "_blank", "noopener,noreferrer")
    return
  }
  emit("open", fallbackVideoId)
}

function trackLabel(t: string, spk?: string): string {
  const name = t === "asr" ? "ASR" : "CC"
  return spk ? name + " · " + spk : name
}

function trackIcon(t: string) {
  return t === "asr" ? AudioLines : Captions
}

async function reload() {
  videosState.lastRunKey = ""
  subtitleState.lastRunKey = ""
  visualState.lastRunKey = ""
  await loadMeta()
  if (mode.value === "videos") {
    await runVideos(videosState.page || 1)
  } else if (canRunTab(mode.value)) {
    await runActiveTab(currentPage.value || 1)
  }
}
defineExpose({ reload })

watch(
  () => route.fullPath,
  () => {
    if (suppressRouteSync || !isLibraryTabRoute.value) return
    applyRouteQuery(route.query)
    ensureActiveTabLoaded()
  },
)

onMounted(() => {
  void loadMeta()
  if (isLibraryTabRoute.value) {
    applyRouteQuery(route.query)
  }
  ensureActiveTabLoaded()
})
</script>

<template>
  <section class="grid min-w-0 gap-4" @paste="onPaste">
    <PageHeader title="归档库" subtitle="浏览视频档案，或按标题、BV/av 号、台词与画面精确定位片段">
      <template #icon><LibraryBig :size="19" /></template>
      <template #actions>
        <Button
          v-if="creatorId !== null"
          type="button"
          variant="outline"
          size="xs"
          class="text-brand hover:bg-brand-soft hover:text-brand"
          @click="openCreatorDetail"
        >
          <UserRound :size="14" />创作者详情<ChevronRight :size="13" />
        </Button>
        <span
          class="inline-flex h-7 items-center gap-1.5 rounded-full border border-border bg-card px-2.5 text-xs text-muted-foreground tabular-nums transition-opacity"
          :class="{ 'opacity-55': currentLoading }"
        >
          <Film v-if="mode === 'videos'" :size="13" />
          <Gauge v-else :size="13" />
          {{ currentSearched ? currentTotal : "—" }} 个{{ mode === "videos" ? "条目" : "视频" }}
        </span>
      </template>
    </PageHeader>

    <!-- Single unified search bar + compact image pill + filter drawer trigger -->
    <form
      role="search"
      class="grid gap-2.5 rounded-[13px] border border-border bg-[color:var(--panel-glass-soft)] p-[11px] max-[560px]:p-2.5"
      @submit.prevent="submitSearch"
    >
      <div class="flex flex-wrap items-center gap-2">
        <div class="relative min-w-[200px] flex-[1_1_260px] max-[760px]:basis-full">
          <SearchIcon :size="15" class="pointer-events-none absolute top-1/2 left-3 -translate-y-1/2 text-muted-foreground" />
          <Input
            v-model="q"
            :placeholder="searchPlaceholder"
            aria-label="搜索归档条目、台词或画面"
            class="pr-11 pl-9"
          />
          <Button
            type="submit"
            size="icon-sm"
            class="absolute top-1 right-1 bottom-1 size-auto w-[34px] rounded-[7px] shadow-none"
            :disabled="currentLoading"
            :aria-label="currentLoading ? '检索中' : '执行检索'"
            :aria-busy="currentLoading"
          >
            <LoaderCircle v-if="currentLoading" class="animate-spin" :size="15" />
            <SearchIcon v-else :size="15" />
          </Button>
        </div>

        <!-- Compact query image pill: whole-image search by default, opt-in modal crop -->
        <div
          v-if="imageData"
          class="inline-flex h-9 max-w-full items-center gap-1.5 rounded-[9px] border border-brand/35 bg-brand-soft px-2 text-xs text-foreground"
        >
          <img
            :src="activeImagePayload"
            alt="查询图片缩略图"
            class="size-6 flex-none rounded-[4px] border border-border object-cover"
          >
          <span class="max-w-[120px] truncate font-medium">{{ imageName }}</span>
          <span v-if="cropBox" class="text-[11px] text-brand">(已裁剪)</span>
          <button
            type="button"
            class="inline-flex h-6 cursor-pointer items-center gap-1 rounded-[5px] border border-brand/30 bg-card px-1.5 text-[11px] text-brand transition-colors hover:bg-brand/15"
            @click="cropDialogOpen = true"
          >
            <Crop :size="12" />裁剪
          </button>
          <button
            type="button"
            class="grid size-5 cursor-pointer place-items-center rounded-[5px] text-muted-foreground transition-colors hover:bg-hover hover:text-err"
            aria-label="移除查询图片"
            title="移除查询图片"
            @click="clearImage"
          >
            <X :size="13" />
          </button>
        </div>

        <input ref="fileInput" type="file" accept="image/*" class="hidden" @change="onFileChange">
        <Button
          type="button"
          variant="outline"
          class="max-[760px]:flex-1"
          :disabled="currentLoading"
          title="选择图片或直接在页面按 Ctrl+V 粘贴截图"
          @click="pickImage"
        >
          <ImagePlus :size="15" />以图搜帧
        </Button>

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

        <Button
          v-if="hasAnyCriteria"
          type="button"
          variant="outline"
          class="text-muted-foreground max-[760px]:flex-1"
          @click="clearAll"
        >
          <X :size="14" />清空
        </Button>
      </div>

      <!-- Mode tabs + active scope chips -->
      <div class="flex flex-wrap items-center justify-between gap-2 border-t border-border/70 pt-2">
        <SegmentedBar>
          <button
            type="button"
            class="inline-flex h-8 cursor-pointer items-center justify-center gap-1.5 rounded-[7px] border px-3 text-[13px] font-medium transition-colors outline-none focus-visible:ring-[2px] focus-visible:ring-brand-soft"
            :class="mode === 'videos'
              ? 'border-brand/35 bg-brand-soft text-foreground'
              : 'border-transparent bg-transparent text-muted-foreground hover:text-foreground'"
            @click="switchMode('videos')"
          >
            <Film :size="15" />视频条目
          </button>
          <button
            type="button"
            class="inline-flex h-8 cursor-pointer items-center justify-center gap-1.5 rounded-[7px] border px-3 text-[13px] font-medium transition-colors outline-none focus-visible:ring-[2px] focus-visible:ring-brand-soft"
            :class="mode === 'subtitle'
              ? 'border-brand/35 bg-brand-soft text-foreground'
              : 'border-transparent bg-transparent text-muted-foreground hover:text-foreground'"
            @click="switchMode('subtitle')"
          >
            <Captions :size="15" />台词片段
          </button>
          <button
            type="button"
            class="inline-flex h-8 cursor-pointer items-center justify-center gap-1.5 rounded-[7px] border px-3 text-[13px] font-medium transition-colors outline-none focus-visible:ring-[2px] focus-visible:ring-brand-soft"
            :class="mode === 'visual'
              ? 'border-brand/35 bg-brand-soft text-foreground'
              : 'border-transparent bg-transparent text-muted-foreground hover:text-foreground'"
            @click="switchMode('visual')"
          >
            <ScanSearch :size="15" />画面帧
          </button>
        </SegmentedBar>

        <div v-if="videoItemId !== null" class="flex flex-wrap items-center gap-1.5">
          <span class="inline-flex h-7 items-center gap-1 rounded-full border border-brand/35 bg-brand-soft px-2.5 text-xs text-brand tabular-nums">
            限定视频 #{{ videoItemId }}
            <button
              type="button"
              class="grid size-4 cursor-pointer place-items-center rounded-full hover:bg-brand/20"
              aria-label="移除单视频限定"
              @click="clearVideoScope"
            >
              <X :size="12" />
            </button>
          </span>
        </div>
      </div>
    </form>

    <AlertBanner v-if="currentError" tone="err">
      <span>{{ currentError }}</span>
      <Button type="button" variant="link" size="inline" @click="retryCurrent">重试</Button>
    </AlertBanner>

    <!-- Tab 1: Videos catalog & metadata search -->
    <template v-if="mode === 'videos'">
      <div v-if="videosState.loading && !videosState.items.length" class="grid gap-2.5" aria-busy="true">
        <Skeleton v-for="i in 6" :key="i" class="h-[112px]" />
      </div>

      <ul
        v-else-if="videosState.items.length"
        class="m-0 grid list-none gap-2.5 p-0 transition-opacity [overflow-anchor:none]"
        :class="{ 'pointer-events-none opacity-65': videosState.loading }"
        :aria-busy="videosState.loading"
      >
        <VideoRowCard v-for="v in videosState.items" :key="v.id" :video="v" @open="emit('open', $event)" />
      </ul>

      <EmptyState
        v-else-if="!videosState.error"
        :title="hasAnyCriteria ? '没有匹配的条目' : '归档库还是空的'"
        :description="hasAnyCriteria ? '没有符合当前关键词或筛选条件的视频条目。' : '还没有归档条目，点击左侧「新建归档」开始入库。'"
      >
        <template #icon><Inbox :size="30" /></template>
        <Button v-if="hasAnyCriteria" type="button" variant="outline" size="sm" @click="clearAll">
          清空条件
        </Button>
      </EmptyState>
    </template>

    <!-- Tab 2: Subtitle full-text snippets -->
    <template v-else-if="mode === 'subtitle'">
      <div v-if="subtitleState.loading" class="grid gap-2.5" aria-busy="true">
        <Skeleton v-for="i in 4" :key="i" class="h-24" />
      </div>

      <EmptyState
        v-else-if="!subtitleState.searched && !subtitleState.error"
        title="检索台词片段"
        description="在上方输入框输入台词、梗或报错码并按回车，精确定位 CC 与 ASR 字幕时间窗。"
      >
        <template #icon><Captions :size="32" /></template>
      </EmptyState>

      <ul v-else-if="subtitleState.items.length" class="m-0 grid list-none gap-2.5 p-0">
        <Card
          v-for="v in subtitleState.items"
          :key="v.video_item_id"
          as="li"
          class="px-[18px] py-4"
          :class="hasCover(v.video_item_id, v.cover_hash)
            ? 'relative min-h-20 pl-[126px] max-[760px]:pt-[88px] max-[760px]:pl-4'
            : ''"
        >
          <div
            v-if="hasCover(v.video_item_id, v.cover_hash)"
            class="absolute top-3.5 left-3.5 h-[54px] w-24 overflow-hidden rounded-[7px] border border-border max-[760px]:h-[66px] max-[760px]:w-[calc(100%-32px)]"
          >
            <VideoCover :id="v.video_item_id" :hash="v.cover_hash" :alt="v.title" @error="coverFailed(v.video_item_id)" />
          </div>
          <header class="flex flex-wrap items-baseline gap-1.5">
            <a href="#" class="text-[14px] text-foreground hover:text-brand hover:underline" @click.prevent="emit('open', v.video_item_id)">
              <strong>{{ v.title }}</strong>
            </a>
            <span class="text-[13px] text-muted-foreground">· {{ v.creator_name }}</span>
            <span v-if="v.duration_sec" class="inline-flex items-center gap-1 text-xs text-muted-foreground tabular-nums">
              · <Clock3 :size="12" />{{ fmtSeconds(v.duration_sec) }}
            </span>
            <Badge variant="brand" class="ml-auto tabular-nums">
              <Gauge :size="12" />{{ v.score.toFixed(3) }}
            </Badge>
          </header>
          <div v-for="(h, i) in v.hits" :key="i" class="mt-2.5 flex flex-wrap items-center gap-2.5">
            <a
              href="#"
              class="inline-flex items-center gap-1 text-xs text-brand tabular-nums hover:underline"
              @click.prevent="jumpTo(h.jump_url, v.video_item_id)"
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

      <EmptyState
        v-else-if="subtitleState.searched && !subtitleState.error"
        title="没有命中台词"
        description="可以换个关键词，或调整筛选条件后重试。"
      >
        <template #icon><Inbox :size="28" /></template>
      </EmptyState>
    </template>

    <!-- Tab 3: Visual frames with horizontal timeline heatmap + details drawer -->
    <template v-else>
      <div v-if="visualState.loading" class="grid gap-2.5" aria-busy="true">
        <Skeleton v-for="i in 4" :key="i" class="h-[132px]" />
      </div>

      <EmptyState
        v-else-if="!visualState.searched && !visualState.error"
        title="检索画面帧"
        description="输入画面描述文本，或点击「以图搜帧」/ 直接按 Ctrl+V 粘贴截图定位视频画面。"
      >
        <template #icon><ScanSearch :size="32" /></template>
      </EmptyState>

      <ul v-else-if="visualState.items.length" class="m-0 grid list-none gap-2.5 p-0">
        <Card
          v-for="v in visualState.items"
          :key="v.video_item_id"
          as="li"
          class="grid gap-2.5 px-[18px] py-3.5"
          :class="hasCover(v.video_item_id, v.cover_hash)
            ? 'relative min-h-[104px] pl-[126px] max-[760px]:pt-[88px] max-[760px]:pl-4'
            : ''"
        >
          <div
            v-if="hasCover(v.video_item_id, v.cover_hash)"
            class="absolute top-3.5 left-3.5 h-[54px] w-24 overflow-hidden rounded-[7px] border border-border max-[760px]:h-[66px] max-[760px]:w-[calc(100%-32px)]"
          >
            <VideoCover :id="v.video_item_id" :hash="v.cover_hash" :alt="v.title" @error="coverFailed(v.video_item_id)" />
          </div>

          <header class="flex flex-wrap items-baseline gap-1.5">
            <a href="#" class="text-[14px] text-foreground hover:text-brand hover:underline" @click.prevent="emit('open', v.video_item_id)">
              <strong>{{ v.title }}</strong>
            </a>
            <span class="text-[13px] text-muted-foreground">· {{ v.creator_name }}</span>
            <Badge variant="brand" class="ml-auto tabular-nums" title="视频最高命中帧余弦相似度">
              <Gauge :size="12" />{{ v.score.toFixed(3) }}
            </Badge>
          </header>

          <VisualTimelineBar
            :hits="v.hits"
            :duration-sec="v.duration_sec"
            :score-range="visualPageScoreRange"
            @jump="jumpTo($event.jumpUrl, v.video_item_id)"
          />

          <div class="flex flex-wrap items-center justify-between gap-2 text-xs">
            <div class="flex flex-wrap items-center gap-3">
              <a
                v-if="v.hits.length"
                href="#"
                class="inline-flex items-center gap-1 font-medium text-brand tabular-nums hover:underline"
                @click.prevent="jumpTo(v.hits[0].jump_url, v.video_item_id)"
              >
                <ScanSearch :size="13" />最佳命中 {{ fmtSeconds(v.hits[0].rep_sec) }}
                <ExternalLink v-if="v.hits[0].jump_url" :size="11" class="opacity-75" />
              </a>
              <span class="text-muted-foreground tabular-nums">
                命中 {{ v.hits.length }} 簇
              </span>
            </div>

            <Button
              type="button"
              variant="ghost"
              size="xs"
              class="h-6 px-2 text-xs text-muted-foreground hover:text-foreground"
              @click="openHitsDrawer(v)"
            >
              <List :size="13" />命中明细 ({{ v.hits.length }})
            </Button>
          </div>
        </Card>
      </ul>

      <EmptyState
        v-else-if="visualState.searched && !visualState.error"
        title="没有命中画面"
        description="当前模型空间下暂无已就绪的画面索引，或筛选条件无匹配视频。"
      >
        <template #icon><Inbox :size="28" /></template>
      </EmptyState>
    </template>

    <p v-if="!currentLoading && currentSearched && isCurrentTabDirty" class="m-0 text-[13px] text-muted-foreground">
      检索词已变更，按回车或点击重新检索。
      <Button type="button" variant="link" size="inline" class="ml-1" @click="submitSearch">检索当前条件</Button>
    </p>

    <Pager
      v-if="!currentLoading && currentSearched && currentTotal > 0"
      :page="currentPage"
      :page-count="currentPageCount"
      :disabled="currentLoading || isCurrentTabDirty"
      @change="gotoPage"
    />

    <WorkspaceFilterDrawer
      :open="filterOpen"
      :mode="mode"
      :state="filterDrawerState"
      :platforms="platforms"
      @close="filterOpen = false"
      @apply="applyFilterDrawer"
      @open-creator="openCreatorFromDrawer"
    />

    <ImageCropDialog
      :open="cropDialogOpen"
      :image-src="imageData"
      :initial-box="cropBox"
      @close="cropDialogOpen = false"
      @apply="onApplyCrop"
    />

    <VisualHitsDrawer
      :open="hitsDrawerOpen"
      :title="activeDrawerVideo?.title ?? ''"
      :creator-name="activeDrawerVideo?.creator_name ?? ''"
      :duration-sec="activeDrawerVideo?.duration_sec ?? 0"
      :hits="activeDrawerVideo?.hits ?? []"
      :score-range="visualPageScoreRange"
      @close="hitsDrawerOpen = false"
      @jump="activeDrawerVideo && jumpTo($event.jumpUrl, activeDrawerVideo.video_item_id)"
      @open-video="if (activeDrawerVideo) { const id = activeDrawerVideo.video_item_id; hitsDrawerOpen = false; emit('open', id) }"
    />
  </section>
</template>
