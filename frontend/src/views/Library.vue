<script setup lang="ts">
import { computed, onMounted, reactive, ref, watch } from "vue"
import { useRoute, useRouter, type LocationQuery, type LocationQueryRaw } from "vue-router"
import {
  api,
  fmtSeconds,
  type AllCounts,
  type AllItem,
  type Creator,
  type SubtitleHit,
  type SubtitleVideo,
  type Video,
  type VisualVideo,
} from "../api"
import AlertBanner from "../components/AlertBanner.vue"
import AllVideoCard from "../components/AllVideoCard.vue"
import CreatorRowCard from "../components/CreatorRowCard.vue"
import EmptyState from "../components/EmptyState.vue"
import ImageCropDialog, { type CropBox } from "../components/ImageCropDialog.vue"
import PageHeader from "../components/PageHeader.vue"
import Pager from "../components/Pager.vue"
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
  Clock3,
  Crop,
  ExternalLink,
  Film,
  Gauge,
  ImagePlus,
  Inbox,
  Layers,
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

type BrowseTab = "videos" | "creators"
type SearchTab = "all" | "videos" | "subtitle" | "visual" | "creators"

const PAGE_SIZE = 20
const MAX_SEARCH_PAGES = 50
const MAX_IMAGE_BYTES = 10 * 1024 * 1024
const FALLBACK_PLATFORMS = ["bilibili", "youtube", "other"]

const VALID_SEARCH_TABS = new Set<SearchTab>(["all", "videos", "subtitle", "visual", "creators"])
const VALID_STATUSES = new Set(["", "ready", "processing", "failed", "cancelled"])
const VALID_SORTS = new Set(["relevance", "newest", "published", "oldest", "updated", "title"])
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

const browseTab = ref<BrowseTab>("videos")
const searchTab = ref<SearchTab>("all")
const q = ref("")
const activeQuery = ref("")
const videoItemId = ref<number | null>(null)
const platform = ref("")
const status = ref("")
const sort = ref("")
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

const knownCounts = reactive<{
  key: string
  videos: number | null
  subtitles: number | null
  creators: number | null
}>({
  key: "",
  videos: null,
  subtitles: null,
  creators: null,
})

function makeBucket<T>(): TabBucket<T> {
  return {
    items: [],
    total: 0,
    page: 1,
    loading: false,
    error: "",
    searched: false,
    lastRunKey: "",
    seq: 0,
  }
}

const allState = reactive<TabBucket<AllItem>>(makeBucket())
const videosState = reactive<TabBucket<Video>>(makeBucket())
const subtitleState = reactive<TabBucket<RenderedSubtitleVideo>>(makeBucket())
const visualState = reactive<TabBucket<VisualVideo>>(makeBucket())
const creatorsState = reactive<TabBucket<Creator>>(makeBucket())

let suppressRouteSync = false

const isLibraryTabRoute = computed(
  () => route.name === "tab" && (route.params.tab === "library" || !route.params.tab),
)

const isSearching = computed(() => Boolean(activeQuery.value || imageData.value))

const isCreatorsActive = computed(() =>
  isSearching.value ? searchTab.value === "creators" : browseTab.value === "creators",
)

const drawerMode = computed<WorkspaceMode>(() => {
  if (!isSearching.value) return "videos"
  if (searchTab.value === "videos") return "videos"
  if (searchTab.value === "subtitle") return "subtitle"
  if (searchTab.value === "visual") return "visual"
  return "all"
})

const platforms = computed(() =>
  platformOptions.value.length ? platformOptions.value : FALLBACK_PLATFORMS,
)

const activeImagePayload = computed(() => croppedDataUrl.value || imageData.value)
const visualPageScoreRange = computed(() => scoreRangeFromVideos(visualState.items))

const activeBucket = computed(() => {
  if (!isSearching.value) {
    return browseTab.value === "videos" ? videosState : creatorsState
  }
  switch (searchTab.value) {
    case "all":
      return allState
    case "videos":
      return videosState
    case "subtitle":
      return subtitleState
    case "visual":
      return visualState
    case "creators":
      return creatorsState
  }
})

const currentLoading = computed(() => activeBucket.value.loading)
const currentError = computed(() => activeBucket.value.error)
const currentTotal = computed(() => activeBucket.value.total)
const currentPage = computed(() => activeBucket.value.page)
const currentSearched = computed(() => activeBucket.value.searched)

const currentPageCount = computed(() => {
  const raw = Math.max(1, Math.ceil(currentTotal.value / PAGE_SIZE))
  if (!isSearching.value) return raw
  if (searchTab.value === "videos" || searchTab.value === "creators") return raw
  return Math.min(MAX_SEARCH_PAGES, raw)
})

const totalSummaryLabel = computed(() => {
  if (!currentSearched.value) return ""
  if (!isSearching.value) {
    return browseTab.value === "videos"
      ? `${currentTotal.value} 个视频`
      : `${currentTotal.value} 位创作者`
  }
  switch (searchTab.value) {
    case "all":
      return `${currentTotal.value} 项综合结果`
    case "videos":
      return `${currentTotal.value} 个视频`
    case "subtitle":
      return `${currentTotal.value} 个命中视频`
    case "visual":
      return `${currentTotal.value} 个命中视频`
    case "creators":
      return `${currentTotal.value} 位创作者`
  }
})

const countsKey = computed(() =>
  JSON.stringify({
    q: activeQuery.value,
    videoItemId: videoItemId.value,
    platform: platform.value,
    fromDate: fromDate.value,
    toDate: toDate.value,
  }),
)

const tabCounts = computed(() => {
  const match = knownCounts.key === countsKey.value
  return {
    videos: match ? knownCounts.videos : null,
    subtitles: match ? knownCounts.subtitles : null,
    creators: match ? knownCounts.creators : null,
    visual:
      visualState.searched && visualState.lastRunKey === visualRunKey()
        ? visualState.total
        : null,
  }
})

const defaultVideoSort = computed(() => (isSearching.value ? "relevance" : "newest"))
const effectiveVideoSort = computed(() => {
  if (!isSearching.value && sort.value === "relevance") return "newest"
  return sort.value || defaultVideoSort.value
})

const filterDrawerState = computed<WorkspaceFilterState>(() => ({
  platform: platform.value,
  status: status.value,
  sort: effectiveVideoSort.value,
  track: track.value,
  fromDate: fromDate.value,
  toDate: toDate.value,
}))

const filterCount = computed(() => {
  let count =
    (videoItemId.value ? 1 : 0) +
    (platform.value ? 1 : 0) +
    (fromDate.value ? 1 : 0) +
    (toDate.value ? 1 : 0)
  if (drawerMode.value === "videos") {
    count += (status.value ? 1 : 0) + (effectiveVideoSort.value !== defaultVideoSort.value ? 1 : 0)
  } else if (drawerMode.value === "subtitle") {
    count += track.value ? 1 : 0
  }
  return count
})

const isDraftDirty = computed(() => q.value.trim() !== activeQuery.value)

const searchPlaceholder = computed(() => {
  if (imageData.value) {
    return "可补充画面描述文本（可选），按回车检索画面帧"
  }
  return "搜索视频标题、创作者、BV/av 号、台词或画面描述；支持 Ctrl+V 粘贴截图搜帧"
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
  if (isSearching.value) {
    if (activeQuery.value) out.q = activeQuery.value
    if (searchTab.value !== "all") out.mode = searchTab.value
  } else if (browseTab.value === "creators") {
    out.view = "creators"
  }
  if (videoItemId.value) out.video = String(videoItemId.value)
  if (platform.value) out.platform = platform.value
  if (status.value) out.status = status.value
  if (effectiveVideoSort.value !== defaultVideoSort.value) out.sort = effectiveVideoSort.value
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

async function syncUrlQuery(navMode: "push" | "replace" = "replace") {
  if (!isLibraryTabRoute.value) return
  const desired = buildDesiredQuery()
  if (sameRouteQuery(desired, route.query)) return
  suppressRouteSync = true
  try {
    const target = {
      name: "tab",
      params: { tab: "library" },
      query: desired as LocationQueryRaw,
    }
    if (navMode === "push") await router.push(target)
    else await router.replace(target)
  } finally {
    suppressRouteSync = false
  }
}

function redirectLegacyCreatorIfPresent(queryObj: LocationQuery): boolean {
  const legacyCreator = queryPositiveInt(queryObj.creator) ?? queryPositiveInt(queryObj.creator_id)
  if (!legacyCreator) return false
  const nextQuery: Record<string, string> = {}
  for (const [k, v] of Object.entries(queryObj)) {
    if (k === "creator" || k === "creator_id") continue
    const sv = querySingle(v)
    if (sv) nextQuery[k] = sv
  }
  void router.replace({
    name: "creator",
    params: { tab: "library", id: legacyCreator },
    query: nextQuery,
  })
  return true
}

function applyRouteQuery(queryObj: LocationQuery): boolean {
  if (redirectLegacyCreatorIfPresent(queryObj)) return false

  const nextQ = querySingle(queryObj.q)
  const rawMode = querySingle(queryObj.mode) as SearchTab
  const rawView = querySingle(queryObj.view)
  const rawStatus = querySingle(queryObj.status)
  const rawSort = querySingle(queryObj.sort)
  const rawTrack = querySingle(queryObj.track)

  q.value = nextQ
  activeQuery.value = nextQ
  videoItemId.value = queryPositiveInt(queryObj.video)
  platform.value = querySingle(queryObj.platform)
  status.value = VALID_STATUSES.has(rawStatus) ? rawStatus : ""
  sort.value = VALID_SORTS.has(rawSort) ? rawSort : ""
  track.value = VALID_TRACKS.has(rawTrack) ? rawTrack : ""
  fromDate.value = querySingle(queryObj.from)
  toDate.value = querySingle(queryObj.to)

  // Navigating back to bare /library clears any attached image state.
  if (!nextQ && rawMode !== "visual" && imageData.value) {
    clearImageStateOnly()
  }

  if (nextQ || imageData.value) {
    if (VALID_SEARCH_TABS.has(rawMode)) {
      searchTab.value = rawMode
    } else {
      searchTab.value = imageData.value && !nextQ ? "visual" : "all"
    }
  } else {
    browseTab.value = rawView === "creators" ? "creators" : "videos"
    searchTab.value = "all"
  }
  return true
}

function touchKnownCountsKey() {
  const k = countsKey.value
  if (knownCounts.key !== k) {
    knownCounts.key = k
    knownCounts.videos = null
    knownCounts.subtitles = null
    knownCounts.creators = null
  }
}

function updateCountsFromAll(c: AllCounts) {
  touchKnownCountsKey()
  knownCounts.videos = c.videos
  knownCounts.subtitles = c.subtitles
  knownCounts.creators = c.creators
}

function buildContentFilters(targetMode: "all" | "subtitle" | "visual"): Record<string, unknown> {
  const out: Record<string, unknown> = {}
  if (videoItemId.value) out.video_item_id = videoItemId.value
  if (platform.value) out.platform = platform.value
  if (fromDate.value) out.from_unix = dayStartUnix(fromDate.value)
  if (toDate.value) out.to_unix = dayEndUnix(toDate.value)
  if (targetMode === "subtitle" && track.value) out.track = track.value
  return out
}

function allRunKey(): string {
  return JSON.stringify({
    q: activeQuery.value,
    filters: buildContentFilters("all"),
  })
}

function videosRunKey(): string {
  return JSON.stringify({
    q: isSearching.value ? activeQuery.value : "",
    videoItemId: videoItemId.value,
    platform: platform.value,
    status: status.value,
    sort: effectiveVideoSort.value,
    fromDate: fromDate.value,
    toDate: toDate.value,
  })
}

function creatorsRunKey(): string {
  return JSON.stringify({
    q: isSearching.value ? activeQuery.value : "",
    platform: isSearching.value ? platform.value : "",
  })
}

function subtitleRunKey(): string {
  return JSON.stringify({
    q: activeQuery.value,
    filters: buildContentFilters("subtitle"),
  })
}

function visualRunKey(): string {
  return JSON.stringify({
    q: activeQuery.value,
    imageRev: imageData.value ? imageRevision.value : 0,
    filters: buildContentFilters("visual"),
  })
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

async function runAll(targetPage = 1) {
  if (!activeQuery.value) {
    allState.seq++
    allState.loading = false
    allState.error = ""
    allState.searched = false
    allState.lastRunKey = ""
    allState.items = []
    allState.total = 0
    allState.page = 1
    return
  }
  const dateErr = validateDateRange()
  if (dateErr) {
    allState.seq++
    allState.loading = false
    allState.error = dateErr
    return
  }
  const key = allRunKey()
  if (targetPage !== 1 && allState.lastRunKey && key !== allState.lastRunKey) {
    targetPage = 1
  }
  const seq = ++allState.seq
  allState.error = ""
  allState.loading = true
  try {
    const res = await api.searchAll({
      query: activeQuery.value,
      filters: buildContentFilters("all"),
      page: targetPage,
    })
    if (seq !== allState.seq) return
    allState.items = res.items
    allState.total = res.total
    const maxPage = Math.min(MAX_SEARCH_PAGES, Math.max(1, Math.ceil(res.total / PAGE_SIZE)))
    allState.page = Math.min(Math.max(1, targetPage), maxPage)
    allState.searched = true
    allState.lastRunKey = key
    updateCountsFromAll(res.counts)
  } catch (e) {
    if (seq !== allState.seq) return
    allState.error = friendlyError(e)
    allState.items = []
    allState.total = 0
    allState.page = 1
  } finally {
    if (seq === allState.seq) allState.loading = false
  }
}

async function runVideos(targetPage = 1) {
  if (isSearching.value && !activeQuery.value) {
    videosState.seq++
    videosState.loading = false
    videosState.error = ""
    videosState.searched = false
    videosState.lastRunKey = ""
    videosState.items = []
    videosState.total = 0
    videosState.page = 1
    return
  }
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
      q: isSearching.value ? activeQuery.value : "",
      status: status.value,
      platform: platform.value,
      sort: effectiveVideoSort.value,
      fromUnix: dayStartUnix(fromDate.value),
      toUnix: dayEndUnix(toDate.value),
    })
    if (seq !== videosState.seq) return
    videosState.items = res.items
    videosState.total = res.total
    videosState.page = res.page
    videosState.searched = true
    videosState.lastRunKey = key
    if (isSearching.value && !status.value) {
      touchKnownCountsKey()
      knownCounts.videos = res.total
    }
  } catch (e) {
    if (seq === videosState.seq) videosState.error = friendlyError(e)
  } finally {
    if (seq === videosState.seq) videosState.loading = false
  }
}

async function runCreators(targetPage = 1) {
  if (isSearching.value && !activeQuery.value) {
    creatorsState.seq++
    creatorsState.loading = false
    creatorsState.error = ""
    creatorsState.searched = false
    creatorsState.lastRunKey = ""
    creatorsState.items = []
    creatorsState.total = 0
    creatorsState.page = 1
    return
  }
  const key = creatorsRunKey()
  if (targetPage !== 1 && creatorsState.lastRunKey && key !== creatorsState.lastRunKey) {
    targetPage = 1
  }
  const seq = ++creatorsState.seq
  creatorsState.error = ""
  creatorsState.loading = true
  try {
    const res = await api.creators({
      page: targetPage,
      size: PAGE_SIZE,
      q: isSearching.value ? activeQuery.value : undefined,
      platform: isSearching.value && platform.value ? platform.value : undefined,
    })
    if (seq !== creatorsState.seq) return
    if (res.platforms?.length) platformOptions.value = res.platforms
    creatorsState.items = res.items
    creatorsState.total = res.total
    creatorsState.page = res.page
    creatorsState.searched = true
    creatorsState.lastRunKey = key
    if (isSearching.value) {
      touchKnownCountsKey()
      knownCounts.creators = res.total
    }
  } catch (e) {
    if (seq === creatorsState.seq) creatorsState.error = friendlyError(e)
  } finally {
    if (seq === creatorsState.seq) creatorsState.loading = false
  }
}

async function runSubtitle(targetPage = 1) {
  if (!activeQuery.value) {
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
    const res = await api.searchSubtitle(activeQuery.value, targetPage, buildContentFilters("subtitle"))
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
    if (!track.value) {
      touchKnownCountsKey()
      knownCounts.subtitles = res.total
    }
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
  if (!activeQuery.value && !imageData.value) {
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
      text: activeQuery.value,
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
  if (!isSearching.value) {
    return browseTab.value === "videos" ? runVideos(targetPage) : runCreators(targetPage)
  }
  switch (searchTab.value) {
    case "all":
      return runAll(targetPage)
    case "videos":
      return runVideos(targetPage)
    case "subtitle":
      return runSubtitle(targetPage)
    case "visual":
      return runVisual(targetPage)
    case "creators":
      return runCreators(targetPage)
  }
}

/**
 * Lazy per-tab execution: reuses cached in-memory results if the active tab's
 * runKey already matches; never triggers WeMM visual search unless the user is
 * explicitly on [画面帧].
 */
function ensureActiveTabLoaded() {
  if (!isSearching.value) {
    if (browseTab.value === "videos") {
      if (!videosState.searched || videosState.lastRunKey !== videosRunKey()) void runVideos(1)
    } else {
      if (!creatorsState.searched || creatorsState.lastRunKey !== creatorsRunKey()) void runCreators(1)
    }
    return
  }

  switch (searchTab.value) {
    case "all":
      if (!activeQuery.value) {
        allState.searched = false
        allState.items = []
        allState.total = 0
        return
      }
      if (!allState.searched || allState.lastRunKey !== allRunKey()) void runAll(1)
      return
    case "videos":
      if (!activeQuery.value) {
        videosState.searched = false
        videosState.items = []
        videosState.total = 0
        return
      }
      if (!videosState.searched || videosState.lastRunKey !== videosRunKey()) void runVideos(1)
      return
    case "subtitle":
      if (!activeQuery.value) {
        subtitleState.searched = false
        subtitleState.items = []
        subtitleState.total = 0
        return
      }
      if (!subtitleState.searched || subtitleState.lastRunKey !== subtitleRunKey()) void runSubtitle(1)
      return
    case "visual":
      if (!activeQuery.value && !imageData.value) {
        visualState.searched = false
        visualState.items = []
        visualState.total = 0
        return
      }
      if (!visualState.searched || visualState.lastRunKey !== visualRunKey()) void runVisual(1)
      return
    case "creators":
      if (!activeQuery.value) {
        creatorsState.searched = false
        creatorsState.items = []
        creatorsState.total = 0
        return
      }
      if (!creatorsState.searched || creatorsState.lastRunKey !== creatorsRunKey()) void runCreators(1)
      return
  }
}

function submitSearch() {
  const wasSearching = isSearching.value
  const nextQ = q.value.trim()
  q.value = nextQ
  activeQuery.value = nextQ

  if (!nextQ && !imageData.value) {
    searchTab.value = "all"
    void syncUrlQuery(wasSearching ? "push" : "replace")
    ensureActiveTabLoaded()
    return
  }

  if (!wasSearching) {
    searchTab.value = imageData.value && !nextQ ? "visual" : "all"
  } else if (!nextQ && imageData.value) {
    searchTab.value = "visual"
  }

  void syncUrlQuery(wasSearching ? "replace" : "push")
  void runActiveTab(1)
}

function switchBrowseTab(next: BrowseTab) {
  if (next === browseTab.value) return
  browseTab.value = next
  void syncUrlQuery("replace")
  ensureActiveTabLoaded()
}

function switchSearchTab(next: SearchTab) {
  if (next === searchTab.value) return
  searchTab.value = next
  hitsDrawerOpen.value = false
  void syncUrlQuery("replace")
  ensureActiveTabLoaded()
}

function openMoreSubtitlesForVideo(id: number) {
  videoItemId.value = id
  searchTab.value = "subtitle"
  void syncUrlQuery("replace")
  ensureActiveTabLoaded()
}

function openHitsDrawer(video: VisualVideo) {
  activeDrawerVideo.value = video
  hitsDrawerOpen.value = true
}

function applyFilterDrawer(next: WorkspaceFilterState) {
  platform.value = next.platform
  status.value = next.status
  sort.value = next.sort === defaultVideoSort.value ? "" : next.sort
  track.value = next.track
  fromDate.value = next.fromDate
  toDate.value = next.toDate
  filterOpen.value = false
  void syncUrlQuery("replace")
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
  if (!activeQuery.value) {
    searchTab.value = "all"
    void syncUrlQuery("replace")
    ensureActiveTabLoaded()
    return
  }
  if (searchTab.value === "visual") {
    void runVisual(1)
  }
}

function clearSearchQuery() {
  const wasSearching = isSearching.value
  q.value = ""
  activeQuery.value = ""
  if (sort.value === "relevance") sort.value = ""
  clearImageStateOnly()
  hitsDrawerOpen.value = false
  searchTab.value = "all"
  void syncUrlQuery(wasSearching ? "push" : "replace")
  ensureActiveTabLoaded()
}

function clearVideoScope() {
  videoItemId.value = null
  void syncUrlQuery("replace")
  ensureActiveTabLoaded()
}

function resetFilters() {
  videoItemId.value = null
  platform.value = ""
  status.value = ""
  sort.value = ""
  track.value = ""
  fromDate.value = ""
  toDate.value = ""
  void syncUrlQuery("replace")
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
  const wasSearching = isSearching.value
  visualState.error = ""
  try {
    await readImage(file)
    activeQuery.value = q.value.trim()
    searchTab.value = "visual"
    void syncUrlQuery(wasSearching ? "replace" : "push")
    void runVisual(1)
  } catch (e) {
    searchTab.value = "visual"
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
  activeQuery.value = q.value.trim()
  if (searchTab.value !== "visual") {
    searchTab.value = "visual"
    void syncUrlQuery("replace")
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

function tabItemClass(active: boolean): string {
  return [
    "relative -mb-px inline-flex h-10 cursor-pointer items-center gap-1.5 border-b-2 px-1 text-[13.5px] font-medium transition-colors outline-none focus-visible:ring-[2px] focus-visible:ring-brand-soft",
    active
      ? "border-brand text-foreground"
      : "border-transparent text-muted-foreground hover:text-foreground",
  ].join(" ")
}

async function reload() {
  allState.lastRunKey = ""
  videosState.lastRunKey = ""
  subtitleState.lastRunKey = ""
  visualState.lastRunKey = ""
  creatorsState.lastRunKey = ""
  knownCounts.key = ""
  await loadMeta()
  await runActiveTab(currentPage.value || 1)
}
defineExpose({ reload })

watch(
  () => route.fullPath,
  () => {
    if (suppressRouteSync || !isLibraryTabRoute.value) return
    if (applyRouteQuery(route.query)) {
      ensureActiveTabLoaded()
    }
  },
)

onMounted(() => {
  void loadMeta()
  if (isLibraryTabRoute.value) {
    if (!applyRouteQuery(route.query)) return
  }
  ensureActiveTabLoaded()
})
</script>

<template>
  <section class="grid min-w-0 gap-4" @paste="onPaste">
    <PageHeader title="归档库" subtitle="浏览视频与创作者档案，或按标题、台词与画面检索内容">
      <template #icon><LibraryBig :size="19" /></template>
    </PageHeader>

    <!-- Streamlined single-line search bar -->
    <form role="search" class="grid gap-2" @submit.prevent="submitSearch">
      <div class="flex items-center gap-2">
        <div class="relative min-w-0 flex-1">
          <SearchIcon :size="15" class="pointer-events-none absolute top-1/2 left-3.5 -translate-y-1/2 text-muted-foreground" />
          <Input
            v-model="q"
            :placeholder="searchPlaceholder"
            aria-label="搜索归档条目、台词或画面"
            class="h-10 pr-[106px] pl-9"
          />
          <div class="absolute top-1 right-1 bottom-1 flex items-center gap-0.5">
            <button
              v-if="q || activeQuery || imageData"
              type="button"
              class="grid size-7 cursor-pointer place-items-center rounded-[6px] border-0 bg-transparent text-muted-foreground transition-colors hover:bg-hover hover:text-foreground"
              aria-label="清空检索"
              title="清空检索并返回浏览"
              @click="clearSearchQuery"
            >
              <X :size="14" />
            </button>
            <button
              type="button"
              class="grid size-7 cursor-pointer place-items-center rounded-[6px] border-0 bg-transparent text-muted-foreground transition-colors hover:bg-hover hover:text-brand"
              :disabled="currentLoading"
              aria-label="以图搜帧"
              title="选择图片搜画面帧（或直接按 Ctrl+V 粘贴截图）"
              @click="pickImage"
            >
              <ImagePlus :size="15" />
            </button>
            <Button
              type="submit"
              size="icon-sm"
              class="size-8 rounded-[7px] shadow-none"
              :disabled="currentLoading"
              :aria-label="currentLoading ? '检索中' : '执行检索'"
              :aria-busy="currentLoading"
            >
              <LoaderCircle v-if="currentLoading" class="animate-spin" :size="15" />
              <SearchIcon v-else :size="15" />
            </Button>
          </div>
        </div>

        <input ref="fileInput" type="file" accept="image/*" class="hidden" @change="onFileChange">

        <Button
          v-if="!isCreatorsActive"
          type="button"
          variant="outline"
          class="h-10 flex-none px-3"
          :class="filterCount > 0 ? 'border-brand/35 bg-brand-soft bg-none text-brand hover:border-brand/45 hover:bg-brand-soft hover:text-brand' : ''"
          @click="filterOpen = true"
        >
          <SlidersHorizontal :size="14" />
          <span class="max-[480px]:hidden">筛选</span>
          <span
            v-if="filterCount"
            class="inline-grid h-4 min-w-4 place-items-center rounded-full bg-brand px-1 text-[10px] text-background tabular-nums"
          >
            {{ filterCount }}
          </span>
        </Button>
      </div>

      <!-- Attached query image pill / scoped video chip -->
      <div v-if="imageData || videoItemId !== null" class="flex flex-wrap items-center gap-2">
        <div
          v-if="imageData"
          class="inline-flex h-8 max-w-full items-center gap-1.5 rounded-[8px] border border-brand/35 bg-brand-soft px-2 text-xs text-foreground"
        >
          <img
            :src="activeImagePayload"
            alt="查询图片缩略图"
            class="size-5 flex-none rounded-[4px] border border-border object-cover"
          >
          <span class="max-w-[140px] truncate font-medium">{{ imageName }}</span>
          <span v-if="cropBox" class="text-[11px] text-brand">(已裁剪)</span>
          <button
            type="button"
            class="inline-flex h-5 cursor-pointer items-center gap-1 rounded-[5px] border border-brand/30 bg-card px-1.5 text-[11px] text-brand transition-colors hover:bg-brand/15"
            @click="cropDialogOpen = true"
          >
            <Crop :size="11" />裁剪
          </button>
          <button
            type="button"
            class="grid size-5 cursor-pointer place-items-center rounded-[5px] border-0 bg-transparent text-muted-foreground transition-colors hover:bg-hover hover:text-err"
            aria-label="移除查询图片"
            title="移除查询图片"
            @click="clearImage"
          >
            <X :size="13" />
          </button>
        </div>

        <span
          v-if="videoItemId !== null"
          class="inline-flex h-7 items-center gap-1 rounded-full border border-brand/35 bg-brand-soft px-2.5 text-xs text-brand tabular-nums"
        >
          限定视频 #{{ videoItemId }}
          <button
            type="button"
            class="grid size-4 cursor-pointer place-items-center rounded-full border-0 bg-transparent hover:bg-brand/20"
            aria-label="移除单视频限定"
            @click="clearVideoScope"
          >
            <X :size="12" />
          </button>
        </span>
      </div>
    </form>

    <!-- In-place Browse ↔ Search Underline Tab Bar -->
    <div class="flex flex-wrap items-center justify-between gap-3 border-b border-border">
      <div v-if="!isSearching" role="tablist" aria-label="归档浏览维度" class="flex items-center gap-5">
        <button
          type="button"
          role="tab"
          :aria-selected="browseTab === 'videos'"
          :class="tabItemClass(browseTab === 'videos')"
          @click="switchBrowseTab('videos')"
        >
          <Film :size="15" />视频
        </button>
        <button
          type="button"
          role="tab"
          :aria-selected="browseTab === 'creators'"
          :class="tabItemClass(browseTab === 'creators')"
          @click="switchBrowseTab('creators')"
        >
          <UserRound :size="15" />创作者
        </button>
      </div>

      <div v-else role="tablist" aria-label="搜索结果维度" class="flex flex-wrap items-center gap-5 max-[560px]:gap-3.5">
        <button
          type="button"
          role="tab"
          :aria-selected="searchTab === 'all'"
          :class="tabItemClass(searchTab === 'all')"
          @click="switchSearchTab('all')"
        >
          <Layers :size="15" />综合
        </button>
        <button
          type="button"
          role="tab"
          :aria-selected="searchTab === 'videos'"
          :class="tabItemClass(searchTab === 'videos')"
          @click="switchSearchTab('videos')"
        >
          <Film :size="15" />视频
          <span v-if="tabCounts.videos !== null" class="text-xs text-muted-foreground tabular-nums">
            {{ tabCounts.videos }}
          </span>
        </button>
        <button
          type="button"
          role="tab"
          :aria-selected="searchTab === 'subtitle'"
          :class="tabItemClass(searchTab === 'subtitle')"
          @click="switchSearchTab('subtitle')"
        >
          <Captions :size="15" />台词
          <span v-if="tabCounts.subtitles !== null" class="text-xs text-muted-foreground tabular-nums">
            {{ tabCounts.subtitles }}
          </span>
        </button>
        <button
          type="button"
          role="tab"
          :aria-selected="searchTab === 'visual'"
          :class="tabItemClass(searchTab === 'visual')"
          @click="switchSearchTab('visual')"
        >
          <ScanSearch :size="15" />画面帧
          <span v-if="tabCounts.visual !== null" class="text-xs text-muted-foreground tabular-nums">
            {{ tabCounts.visual }}
          </span>
        </button>
        <button
          type="button"
          role="tab"
          :aria-selected="searchTab === 'creators'"
          :class="tabItemClass(searchTab === 'creators')"
          @click="switchSearchTab('creators')"
        >
          <UserRound :size="15" />创作者
          <span v-if="tabCounts.creators !== null" class="text-xs text-muted-foreground tabular-nums">
            {{ tabCounts.creators }}
          </span>
        </button>
      </div>

      <span
        v-if="totalSummaryLabel"
        class="pb-1 text-xs text-muted-foreground tabular-nums transition-opacity max-[560px]:hidden"
        :class="{ 'opacity-55': currentLoading }"
      >
        {{ totalSummaryLabel }}
      </span>
    </div>

    <AlertBanner v-if="currentError" tone="err">
      <span>{{ currentError }}</span>
      <Button type="button" variant="link" size="inline" @click="retryCurrent">重试</Button>
    </AlertBanner>

    <!-- ==================== BROWSE MODE ==================== -->
    <template v-if="!isSearching">
      <!-- Browse Videos -->
      <template v-if="browseTab === 'videos'">
        <div v-if="videosState.loading && !videosState.items.length" class="grid gap-2.5" aria-busy="true">
          <Skeleton v-for="i in 6" :key="i" class="h-[112px]" />
        </div>

        <ul
          v-else-if="videosState.items.length"
          class="m-0 grid list-none gap-2.5 p-0 transition-opacity [overflow-anchor:none]"
          :class="{ 'pointer-events-none opacity-65': videosState.loading }"
          :aria-busy="videosState.loading"
        >
          <VideoRowCard
            v-for="v in videosState.items"
            :key="v.id"
            :video="v"
            @open="emit('open', $event)"
            @open-creator="emit('openCreator', $event)"
          />
        </ul>

        <EmptyState
          v-else-if="!videosState.error"
          :title="filterCount > 0 ? '没有符合筛选条件的视频' : '归档库还是空的'"
          :description="filterCount > 0 ? '可以放宽平台、状态或时间范围后重试。' : '还没有归档视频，点击左侧「新建归档」开始入库。'"
        >
          <template #icon><Inbox :size="30" /></template>
          <Button v-if="filterCount > 0" type="button" variant="outline" size="sm" @click="resetFilters">
            重置筛选
          </Button>
        </EmptyState>
      </template>

      <!-- Browse Creators -->
      <template v-else>
        <div v-if="creatorsState.loading && !creatorsState.items.length" class="grid gap-2.5" aria-busy="true">
          <Skeleton v-for="i in 6" :key="i" class="h-[74px]" />
        </div>

        <ul
          v-else-if="creatorsState.items.length"
          class="m-0 grid list-none gap-2.5 p-0 transition-opacity [overflow-anchor:none]"
          :class="{ 'pointer-events-none opacity-65': creatorsState.loading }"
          :aria-busy="creatorsState.loading"
        >
          <CreatorRowCard
            v-for="c in creatorsState.items"
            :key="c.id"
            :creator="c"
            @open="emit('openCreator', $event)"
          />
        </ul>

        <EmptyState
          v-else-if="!creatorsState.error"
          title="还没有创作者档案"
          description="归档平台视频或新建本地上传时创建的创作者会集中展示在这里。"
        >
          <template #icon><UserRound :size="30" /></template>
        </EmptyState>
      </template>
    </template>

    <!-- ==================== SEARCH MODE ==================== -->
    <template v-else>
      <!-- Search Tab 1: Heterogeneous Mixed Stream [综合] -->
      <template v-if="searchTab === 'all'">
        <div v-if="allState.loading" class="grid gap-2.5" aria-busy="true">
          <Skeleton v-for="i in 5" :key="i" class="h-[108px]" />
        </div>

        <EmptyState
          v-else-if="!activeQuery && imageData"
          title="当前仅附加了查询图片"
          description="图片检索已在「画面帧」就绪；如需检索综合文本结果，请在上方补充关键词并按回车。"
        >
          <template #icon><ScanSearch :size="30" /></template>
          <Button type="button" variant="outline" size="sm" @click="switchSearchTab('visual')">
            查看画面帧结果
          </Button>
        </EmptyState>

        <template v-else-if="allState.items.length">
          <ul class="m-0 grid list-none gap-2.5 p-0">
            <template v-for="item in allState.items" :key="item.kind + ':' + (item.creator?.id ?? item.video?.video_item_id)">
              <CreatorRowCard
                v-if="item.kind === 'creator' && item.creator"
                :creator="item.creator"
                :score="item.score"
                highlight-type
                @open="emit('openCreator', $event)"
              />
              <AllVideoCard
                v-else-if="item.kind === 'video' && item.video"
                :video="item.video"
                :score="item.score"
                @open="emit('open', $event)"
                @open-creator="emit('openCreator', $event)"
                @more-subtitles="openMoreSubtitlesForVideo"
              />
            </template>
          </ul>

          <div
            v-if="activeQuery"
            class="flex flex-wrap items-center justify-between gap-2 rounded-[11px] border border-border/80 bg-[color:var(--panel-glass-soft)] px-3.5 py-2.5 text-xs text-muted-foreground"
          >
            <span>想按画面场景查找（无需命中文字或台词）？</span>
            <Button type="button" variant="outline" size="xs" @click="switchSearchTab('visual')">
              <ScanSearch :size="13" />按画面语义检索「{{ activeQuery }}」
            </Button>
          </div>
        </template>

        <EmptyState
          v-else-if="allState.searched && !allState.error"
          title="没有匹配的文本或台词结果"
          description="未命中相关创作者、视频标题或字幕；你可以直接按画面内容发起视觉语义检索。"
        >
          <template #icon><Inbox :size="28" /></template>
          <Button v-if="activeQuery" type="button" variant="outline" size="sm" @click="switchSearchTab('visual')">
            <ScanSearch :size="14" />按画面语义检索「{{ activeQuery }}」
          </Button>
        </EmptyState>
      </template>

      <!-- Search Tab 2: Videos -->
      <template v-else-if="searchTab === 'videos'">
        <div v-if="videosState.loading" class="grid gap-2.5" aria-busy="true">
          <Skeleton v-for="i in 5" :key="i" class="h-[112px]" />
        </div>

        <EmptyState
          v-else-if="!activeQuery && imageData"
          title="请输入关键词检索视频元数据"
          description="补充标题、标签或 BV/av 号并按回车即可检索视频条目。"
        >
          <template #icon><Film :size="30" /></template>
        </EmptyState>

        <ul v-else-if="videosState.items.length" class="m-0 grid list-none gap-2.5 p-0">
          <VideoRowCard
            v-for="v in videosState.items"
            :key="v.id"
            :video="v"
            @open="emit('open', $event)"
            @open-creator="emit('openCreator', $event)"
          />
        </ul>

        <EmptyState
          v-else-if="videosState.searched && !videosState.error"
          title="没有匹配的视频条目"
          description="未命中标题、标签或来源链接；可切换到「台词」或「画面帧」继续查找。"
        >
          <template #icon><Inbox :size="28" /></template>
        </EmptyState>
      </template>

      <!-- Search Tab 3: Subtitle Snippets -->
      <template v-else-if="searchTab === 'subtitle'">
        <div v-if="subtitleState.loading" class="grid gap-2.5" aria-busy="true">
          <Skeleton v-for="i in 4" :key="i" class="h-24" />
        </div>

        <EmptyState
          v-else-if="!activeQuery && imageData"
          title="请输入台词关键词"
          description="在上方输入框补充台词、梗或报错码并按回车，精确定位 CC 与 ASR 字幕时间窗。"
        >
          <template #icon><Captions :size="30" /></template>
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
              <template v-if="v.creator_name">
                <span class="text-[13px] text-muted-foreground">·</span>
                <button
                  v-if="v.creator_id"
                  type="button"
                  class="cursor-pointer border-0 bg-transparent p-0 text-[13px] text-muted-foreground transition-colors hover:text-brand hover:underline"
                  @click="emit('openCreator', v.creator_id)"
                >
                  {{ v.creator_name }}
                </button>
                <span v-else class="text-[13px] text-muted-foreground">{{ v.creator_name }}</span>
              </template>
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
          description="可以换个关键词，或切换到「画面帧」检索视觉场景。"
        >
          <template #icon><Inbox :size="28" /></template>
        </EmptyState>
      </template>

      <!-- Search Tab 4: On-Demand Visual Frames -->
      <template v-else-if="searchTab === 'visual'">
        <div v-if="visualState.loading" class="grid gap-2.5" aria-busy="true">
          <Skeleton v-for="i in 4" :key="i" class="h-[132px]" />
        </div>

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
              <template v-if="v.creator_name">
                <span class="text-[13px] text-muted-foreground">·</span>
                <button
                  v-if="v.creator_id"
                  type="button"
                  class="cursor-pointer border-0 bg-transparent p-0 text-[13px] text-muted-foreground transition-colors hover:text-brand hover:underline"
                  @click="emit('openCreator', v.creator_id)"
                >
                  {{ v.creator_name }}
                </button>
                <span v-else class="text-[13px] text-muted-foreground">{{ v.creator_name }}</span>
              </template>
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

      <!-- Search Tab 5: Creators -->
      <template v-else>
        <div v-if="creatorsState.loading" class="grid gap-2.5" aria-busy="true">
          <Skeleton v-for="i in 4" :key="i" class="h-[74px]" />
        </div>

        <EmptyState
          v-else-if="!activeQuery && imageData"
          title="请输入创作者名称或 UID"
          description="补充创作者昵称或平台 UID 并按回车即可筛选创作者。"
        >
          <template #icon><UserRound :size="30" /></template>
        </EmptyState>

        <ul v-else-if="creatorsState.items.length" class="m-0 grid list-none gap-2.5 p-0">
          <CreatorRowCard
            v-for="c in creatorsState.items"
            :key="c.id"
            :creator="c"
            @open="emit('openCreator', $event)"
          />
        </ul>

        <EmptyState
          v-else-if="creatorsState.searched && !creatorsState.error"
          title="没有匹配的创作者"
          description="未找到名称或 UID 匹配的创作者档案。"
        >
          <template #icon><Inbox :size="28" /></template>
        </EmptyState>
      </template>
    </template>

    <p v-if="!currentLoading && isSearching && isDraftDirty" class="m-0 text-[13px] text-muted-foreground">
      检索词已变更，按回车或点击重新检索。
      <Button type="button" variant="link" size="inline" class="ml-1" @click="submitSearch">检索当前条件</Button>
    </p>

    <Pager
      v-if="!currentLoading && currentSearched && currentTotal > 0"
      :page="currentPage"
      :page-count="currentPageCount"
      :disabled="currentLoading || isDraftDirty"
      @change="gotoPage"
    />

    <WorkspaceFilterDrawer
      :open="filterOpen"
      :mode="drawerMode"
      :searching="isSearching"
      :state="filterDrawerState"
      :platforms="platforms"
      @close="filterOpen = false"
      @apply="applyFilterDrawer"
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
