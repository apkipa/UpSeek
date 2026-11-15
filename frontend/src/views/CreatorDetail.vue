<script setup lang="ts">
import { computed, reactive, ref, watch } from "vue"
import { useRoute, useRouter, type LocationQuery, type LocationQueryRaw } from "vue-router"
import {
  api,
  fmtSeconds,
  type AllItem,
  type CreatorDetail,
  type SubtitleHit,
  type SubtitleVideo,
  type Video,
  type VisualVideo,
} from "../api"
import AlertBanner from "../components/AlertBanner.vue"
import AllVideoCard from "../components/AllVideoCard.vue"
import EmptyState from "../components/EmptyState.vue"
import ImageCropDialog, { type CropBox } from "../components/ImageCropDialog.vue"
import Pager from "../components/Pager.vue"
import VideoCover from "../components/VideoCover.vue"
import VideoRowCard from "../components/VideoRowCard.vue"
import VisualHitsDrawer from "../components/VisualHitsDrawer.vue"
import VisualTimelineBar from "../components/VisualTimelineBar.vue"
import { Badge } from "../components/ui/badge"
import { Button } from "../components/ui/button"
import { Card } from "../components/ui/card"
import { Input } from "../components/ui/input"
import { Skeleton } from "../components/ui/skeleton"
import { fmtDay } from "../dates"
import { friendlyError } from "../errors"
import { useRefreshSpin } from "../useRefreshSpin"
import { highlightParts, type BadgeView, type HighlightParts } from "../videoMeta"
import { scoreRangeFromVideos } from "../visualHeatmap"
import {
  ArrowLeft,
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
  List,
  LoaderCircle,
  RefreshCw,
  ScanSearch,
  Search as SearchIcon,
  Sparkles,
  TextSearch,
  UserRound,
  X,
} from "@lucide/vue"

const props = defineProps<{ id: number }>()
const emit = defineEmits<{ back: []; open: [id: number] }>()

type CreatorSearchTab = "all" | "videos" | "subtitle" | "visual"
const VALID_TABS = new Set<CreatorSearchTab>(["all", "videos", "subtitle", "visual"])
const PAGE_SIZE = 20
const MAX_SEARCH_PAGES = 50
const MAX_IMAGE_BYTES = 10 * 1024 * 1024

type RenderedSubtitleHit = SubtitleHit & { hl: HighlightParts }
type RenderedSubtitleVideo = Omit<SubtitleVideo, "hits"> & { hits: RenderedSubtitleHit[] }

interface Bucket<T> {
  items: T[]
  total: number
  page: number
  loading: boolean
  error: string
  searched: boolean
  lastRunKey: string
  seq: number
}

function makeBucket<T>(): Bucket<T> {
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

const route = useRoute()
const router = useRouter()

const creator = ref<CreatorDetail | null>(null)
const profileLoading = ref(true)
const profileError = ref("")
const avatarFailed = ref(false)
let profileSeq = 0

const q = ref("")
const activeQuery = ref("")
const searchTab = ref<CreatorSearchTab>("all")

const fileInput = ref<HTMLInputElement | null>(null)
const cropDialogOpen = ref(false)
const imageData = ref("")
const imageName = ref("")
const cropBox = ref<CropBox | null>(null)
const croppedDataUrl = ref("")
const imageRevision = ref(0)

const activeDrawerVideo = ref<VisualVideo | null>(null)
const hitsDrawerOpen = ref(false)
const failedCovers = reactive(new Set<number>())

const allState = reactive<Bucket<AllItem>>(makeBucket())
const videosState = reactive<Bucket<Video>>(makeBucket())
const subtitleState = reactive<Bucket<RenderedSubtitleVideo>>(makeBucket())
const visualState = reactive<Bucket<VisualVideo>>(makeBucket())

const knownCounts = reactive<{ key: string; videos: number | null; subtitles: number | null }>({
  key: "",
  videos: null,
  subtitles: null,
})

let suppressRouteSync = false

const isSearching = computed(() => Boolean(activeQuery.value || imageData.value))
const activeImagePayload = computed(() => croppedDataUrl.value || imageData.value)
const visualPageScoreRange = computed(() => scoreRangeFromVideos(visualState.items))
const isDraftDirty = computed(() => q.value.trim() !== activeQuery.value)

const activeBucket = computed(() => {
  if (!isSearching.value) return videosState
  switch (searchTab.value) {
    case "all":
      return allState
    case "videos":
      return videosState
    case "subtitle":
      return subtitleState
    case "visual":
      return visualState
  }
})

const currentLoading = computed(() => activeBucket.value.loading)
const currentError = computed(() => activeBucket.value.error)
const currentTotal = computed(() => activeBucket.value.total)
const currentPage = computed(() => activeBucket.value.page)
const currentSearched = computed(() => activeBucket.value.searched)
const currentPageCount = computed(() => {
  const raw = Math.max(1, Math.ceil(currentTotal.value / PAGE_SIZE))
  if (!isSearching.value || searchTab.value === "videos") return raw
  return Math.min(MAX_SEARCH_PAGES, raw)
})

const countsKey = computed(() => `${props.id}:${activeQuery.value}`)
const tabCounts = computed(() => {
  const match = knownCounts.key === countsKey.value
  return {
    videos: match ? knownCounts.videos : null,
    subtitles: match ? knownCounts.subtitles : null,
    visual:
      visualState.searched && visualState.lastRunKey === visualRunKey()
        ? visualState.total
        : null,
  }
})

const initial = computed(() => creator.value?.name.trim().slice(0, 1).toUpperCase() || "?")
const durationText = computed(() => {
  const sec = creator.value?.stats.duration_sec ?? 0
  if (!sec) return "—"
  const hours = Math.floor(sec / 3600)
  const minutes = Math.floor((sec % 3600) / 60)
  if (hours > 0) return hours + " 小时 " + minutes + " 分"
  if (minutes > 0) return minutes + " 分钟"
  return sec + " 秒"
})
const lastArchivedText = computed(() => fmtDay(creator.value?.last_archived_at))

type CoverageView = BadgeView & { value: number }
const coverage = computed<CoverageView[]>(() => {
  const stats = creator.value?.stats
  if (!stats) return []
  return [
    { text: "CC 字幕", value: stats.cc_ready, icon: Captions },
    { text: "ASR 转写", value: stats.asr_ready, icon: AudioLines },
    { text: "台词索引", value: stats.index_ready, icon: TextSearch },
    { text: "画面索引", value: stats.visual_ready, icon: ScanSearch },
    { text: "AI 导读", value: stats.summary_ready, icon: Sparkles },
  ].map((item) => ({ ...item, cls: item.value > 0 ? "ok" : "na" }))
})

function coveragePct(count: number): number {
  const totalVideos = creator.value?.video_count ?? 0
  if (!totalVideos) return 0
  return Math.round((count / totalVideos) * 100)
}

function querySingle(val: LocationQuery[string] | undefined): string {
  if (typeof val === "string") return val.trim()
  if (Array.isArray(val) && typeof val[0] === "string") return val[0].trim()
  return ""
}

async function syncUrlQuery(navMode: "push" | "replace" = "replace") {
  if (route.name !== "creator") return
  const desired: Record<string, string> = {}
  if (isSearching.value) {
    if (activeQuery.value) desired.q = activeQuery.value
    if (searchTab.value !== "all") desired.mode = searchTab.value
  }
  const keys = new Set([...Object.keys(desired), ...Object.keys(route.query)])
  let same = true
  for (const k of keys) {
    if ((desired[k] ?? "") !== querySingle(route.query[k])) {
      same = false
      break
    }
  }
  if (same) return
  suppressRouteSync = true
  try {
    const target = {
      name: "creator",
      params: route.params,
      query: desired as LocationQueryRaw,
    }
    if (navMode === "push") await router.push(target)
    else await router.replace(target)
  } finally {
    suppressRouteSync = false
  }
}

function applyRouteQuery(queryObj: LocationQuery) {
  const nextQ = querySingle(queryObj.q)
  const rawMode = querySingle(queryObj.mode) as CreatorSearchTab
  q.value = nextQ
  activeQuery.value = nextQ
  if (!nextQ && rawMode !== "visual" && imageData.value) {
    clearImageStateOnly()
  }
  if (nextQ || imageData.value) {
    searchTab.value = VALID_TABS.has(rawMode) ? rawMode : imageData.value && !nextQ ? "visual" : "all"
  } else {
    searchTab.value = "all"
  }
}

function touchKnownCounts() {
  if (knownCounts.key !== countsKey.value) {
    knownCounts.key = countsKey.value
    knownCounts.videos = null
    knownCounts.subtitles = null
  }
}

function allRunKey() {
  return `${props.id}:all:${activeQuery.value}`
}
function videosRunKey() {
  return `${props.id}:videos:${isSearching.value ? activeQuery.value : ""}`
}
function subtitleRunKey() {
  return `${props.id}:sub:${activeQuery.value}`
}
function visualRunKey() {
  return `${props.id}:vis:${activeQuery.value}:${imageData.value ? imageRevision.value : 0}`
}

async function loadProfile() {
  const current = ++profileSeq
  profileLoading.value = true
  profileError.value = ""
  try {
    const res = await api.creator(props.id)
    if (current !== profileSeq) return
    creator.value = res
  } catch (e) {
    if (current === profileSeq) profileError.value = friendlyError(e)
  } finally {
    if (current === profileSeq) profileLoading.value = false
  }
}

async function runAll(targetPage = 1) {
  if (!activeQuery.value) return
  const key = allRunKey()
  if (targetPage !== 1 && allState.lastRunKey && key !== allState.lastRunKey) targetPage = 1
  const seq = ++allState.seq
  allState.error = ""
  allState.loading = true
  try {
    const res = await api.searchAll({
      query: activeQuery.value,
      filters: { creator_id: props.id },
      page: targetPage,
    })
    if (seq !== allState.seq) return
    allState.items = res.items
    allState.total = res.total
    const maxPage = Math.min(MAX_SEARCH_PAGES, Math.max(1, Math.ceil(res.total / PAGE_SIZE)))
    allState.page = Math.min(Math.max(1, targetPage), maxPage)
    allState.searched = true
    allState.lastRunKey = key
    touchKnownCounts()
    knownCounts.videos = res.counts.videos
    knownCounts.subtitles = res.counts.subtitles
  } catch (e) {
    if (seq === allState.seq) allState.error = friendlyError(e)
  } finally {
    if (seq === allState.seq) allState.loading = false
  }
}

async function runVideos(targetPage = 1) {
  if (isSearching.value && !activeQuery.value) return
  const key = videosRunKey()
  if (targetPage !== 1 && videosState.lastRunKey && key !== videosState.lastRunKey) targetPage = 1
  const seq = ++videosState.seq
  videosState.error = ""
  videosState.loading = true
  try {
    const res = await api.videos({
      creatorId: props.id,
      page: targetPage,
      size: PAGE_SIZE,
      q: isSearching.value ? activeQuery.value : "",
      sort: isSearching.value ? "relevance" : "published",
    })
    if (seq !== videosState.seq) return
    videosState.items = res.items
    videosState.total = res.total
    videosState.page = res.page
    videosState.searched = true
    videosState.lastRunKey = key
    if (isSearching.value) {
      touchKnownCounts()
      knownCounts.videos = res.total
    }
  } catch (e) {
    if (seq === videosState.seq) videosState.error = friendlyError(e)
  } finally {
    if (seq === videosState.seq) videosState.loading = false
  }
}

async function runSubtitle(targetPage = 1) {
  if (!activeQuery.value) return
  const key = subtitleRunKey()
  if (targetPage !== 1 && subtitleState.lastRunKey && key !== subtitleState.lastRunKey) targetPage = 1
  const seq = ++subtitleState.seq
  subtitleState.error = ""
  subtitleState.loading = true
  try {
    const res = await api.searchSubtitle(activeQuery.value, targetPage, { creator_id: props.id })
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
    touchKnownCounts()
    knownCounts.subtitles = res.total
    failedCovers.clear()
  } catch (e) {
    if (seq === subtitleState.seq) subtitleState.error = friendlyError(e)
  } finally {
    if (seq === subtitleState.seq) subtitleState.loading = false
  }
}

async function runVisual(targetPage = 1) {
  if (!activeQuery.value && !imageData.value) return
  const key = visualRunKey()
  if (targetPage !== 1 && visualState.lastRunKey && key !== visualState.lastRunKey) targetPage = 1
  const seq = ++visualState.seq
  visualState.error = ""
  visualState.loading = true
  hitsDrawerOpen.value = false
  try {
    const res = await api.searchVisual({
      text: activeQuery.value,
      image: activeImagePayload.value || undefined,
      filters: { creator_id: props.id },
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
    if (seq === visualState.seq) visualState.error = friendlyError(e)
  } finally {
    if (seq === visualState.seq) visualState.loading = false
  }
}

function runActiveTab(targetPage = 1) {
  if (!isSearching.value) return runVideos(targetPage)
  switch (searchTab.value) {
    case "all":
      return runAll(targetPage)
    case "videos":
      return runVideos(targetPage)
    case "subtitle":
      return runSubtitle(targetPage)
    case "visual":
      return runVisual(targetPage)
  }
}

function ensureActiveTabLoaded() {
  if (!isSearching.value) {
    if (!videosState.searched || videosState.lastRunKey !== videosRunKey()) void runVideos(1)
    return
  }
  switch (searchTab.value) {
    case "all":
      if (activeQuery.value && (!allState.searched || allState.lastRunKey !== allRunKey())) void runAll(1)
      return
    case "videos":
      if (activeQuery.value && (!videosState.searched || videosState.lastRunKey !== videosRunKey())) void runVideos(1)
      return
    case "subtitle":
      if (activeQuery.value && (!subtitleState.searched || subtitleState.lastRunKey !== subtitleRunKey())) void runSubtitle(1)
      return
    case "visual":
      if ((activeQuery.value || imageData.value) && (!visualState.searched || visualState.lastRunKey !== visualRunKey())) void runVisual(1)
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

function switchTab(next: CreatorSearchTab) {
  if (next === searchTab.value) return
  searchTab.value = next
  hitsDrawerOpen.value = false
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
  if (searchTab.value === "visual") void runVisual(1)
}

function clearSearchQuery() {
  const wasSearching = isSearching.value
  q.value = ""
  activeQuery.value = ""
  clearImageStateOnly()
  hitsDrawerOpen.value = false
  searchTab.value = "all"
  void syncUrlQuery(wasSearching ? "push" : "replace")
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

function openHitsDrawer(video: VisualVideo) {
  activeDrawerVideo.value = video
  hitsDrawerOpen.value = true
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

function tabItemClass(active: boolean): string {
  return [
    "relative -mb-px inline-flex h-10 cursor-pointer items-center gap-1.5 border-b-2 px-1 text-[13.5px] font-medium transition-colors outline-none focus-visible:ring-[2px] focus-visible:ring-brand-soft",
    active
      ? "border-brand text-foreground"
      : "border-transparent text-muted-foreground hover:text-foreground",
  ].join(" ")
}

const refreshSpin = useRefreshSpin()
const refreshing = computed(() => refreshSpin.spinning.value)

async function manualRefresh() {
  if (profileLoading.value || refreshing.value) return
  allState.lastRunKey = ""
  videosState.lastRunKey = ""
  subtitleState.lastRunKey = ""
  visualState.lastRunKey = ""
  knownCounts.key = ""
  await refreshSpin.run(async () => {
    await Promise.all([loadProfile(), runActiveTab(currentPage.value || 1)])
  })
}

function gotoPage(target: number) {
  if (currentLoading.value || target < 1 || target > currentPageCount.value || target === currentPage.value) return
  void runActiveTab(target)
}

watch(
  () => props.id,
  () => {
    avatarFailed.value = false
    allState.lastRunKey = ""
    videosState.lastRunKey = ""
    subtitleState.lastRunKey = ""
    visualState.lastRunKey = ""
    knownCounts.key = ""
    applyRouteQuery(route.query)
    void loadProfile()
    ensureActiveTabLoaded()
  },
  { immediate: true },
)

watch(
  () => route.fullPath,
  () => {
    if (suppressRouteSync || route.name !== "creator") return
    applyRouteQuery(route.query)
    ensureActiveTabLoaded()
  },
)

watch(
  () => creator.value?.avatar_hash,
  () => {
    avatarFailed.value = false
  },
)
</script>

<template>
  <div class="grid min-w-0 gap-4" @paste="onPaste">
    <Button type="button" variant="ghost" size="sm" class="justify-self-start px-2 text-xs" @click="emit('back')">
      <ArrowLeft :size="15" />返回
    </Button>

    <AlertBanner v-if="profileError" tone="err">
      <span>{{ profileError }}</span>
      <Button type="button" variant="link" size="inline" @click="loadProfile">重试</Button>
    </AlertBanner>

    <div v-else-if="profileLoading && !creator" class="grid gap-2.5" aria-busy="true">
      <Skeleton class="h-[132px]" />
      <Skeleton class="h-24" />
      <Skeleton class="h-24" />
    </div>

    <template v-else-if="creator">
      <Card as="header" class="flex flex-wrap items-center gap-4 max-[560px]:items-start">
        <span
          class="grid size-16 flex-none place-items-center overflow-hidden rounded-[18px] border border-brand/22 bg-[image:linear-gradient(145deg,rgba(124,150,255,.3),rgba(124,150,255,.08))] text-[26px] font-semibold text-[color:var(--avatar-text)] shadow-[inset_0_1px_0_rgba(255,255,255,.12)]"
          aria-hidden="true"
        >
          <img
            v-if="creator.avatar_hash && !avatarFailed"
            :src="api.creatorAvatar(creator.id, creator.avatar_hash)"
            alt=""
            class="size-full object-cover"
            @error="avatarFailed = true"
          >
          <template v-else>{{ initial }}</template>
        </span>

        <div class="grid min-w-0 flex-[1_1_260px] gap-1.5">
          <span class="inline-flex items-center gap-1 text-[10px] font-semibold tracking-[0.14em] text-muted-foreground uppercase">
            <UserRound :size="13" />创作者空间
          </span>
          <h1 class="m-0 text-[25px] leading-[1.2] font-semibold wrap-anywhere">{{ creator.name }}</h1>
          <div class="flex flex-wrap items-center gap-2">
            <Badge>{{ creator.platform }}</Badge>
            <span v-if="creator.platform_uid" class="text-xs text-muted-foreground">UID {{ creator.platform_uid }}</span>
            <a
              v-if="creator.space_url && /^https?:\/\//i.test(creator.space_url)"
              :href="creator.space_url"
              target="_blank"
              rel="noreferrer"
              class="inline-flex items-center gap-1 text-xs text-brand hover:underline"
            >
              平台主页<ExternalLink :size="12" />
            </a>
          </div>
        </div>

        <div class="ml-auto flex gap-[18px] max-[860px]:ml-0 max-[860px]:w-full max-[860px]:border-t max-[860px]:border-border max-[860px]:pt-2 max-[560px]:gap-2.5">
          <div class="grid gap-0.5 max-[860px]:flex-1">
            <strong class="text-base font-semibold tabular-nums max-[560px]:text-sm">{{ creator.video_count }}</strong>
            <span class="text-[11px] text-muted-foreground">归档视频</span>
          </div>
          <div class="grid gap-0.5 max-[860px]:flex-1">
            <strong class="text-base font-semibold tabular-nums max-[560px]:text-sm">{{ durationText }}</strong>
            <span class="text-[11px] text-muted-foreground">总时长</span>
          </div>
          <div class="grid gap-0.5 max-[860px]:flex-1">
            <strong class="text-base font-semibold tabular-nums max-[560px]:text-sm">{{ lastArchivedText }}</strong>
            <span class="text-[11px] text-muted-foreground">最近归档</span>
          </div>
        </div>

        <Button
          type="button"
          variant="outline"
          size="icon"
          class="max-[860px]:ml-auto"
          :aria-label="refreshing ? '正在刷新' : '刷新创作者数据'"
          :aria-busy="refreshing"
          title="刷新"
          @click="manualRefresh"
        >
          <RefreshCw :size="15" :class="refreshing ? 'animate-[spin_0.6s_linear_infinite] text-brand' : ''" />
        </Button>
      </Card>

      <Card aria-label="轨道覆盖情况">
        <header class="mb-3.5">
          <h2 class="m-0 text-[15px] font-semibold">轨道覆盖</h2>
          <p class="mt-1 mb-0 text-xs text-muted-foreground">已完成的产物数 / 该创作者的归档视频数</p>
        </header>
        <div class="grid grid-cols-[repeat(auto-fit,minmax(145px,1fr))] gap-2.5 max-[560px]:grid-cols-1">
          <div
            v-for="item in coverage"
            :key="item.text"
            class="grid grid-cols-[32px_minmax(0,1fr)] items-center gap-2.5 rounded-[10px] border border-border bg-[color:var(--panel-glass-soft)] p-2.5"
          >
            <span
              class="grid size-8 place-items-center rounded-[9px]"
              :class="item.cls === 'ok' ? 'bg-ok/10 text-ok' : 'bg-surface-subtle text-muted-foreground'"
            >
              <component :is="item.icon" :size="16" />
            </span>
            <div class="grid min-w-0 gap-px">
              <div class="flex items-baseline gap-1 tabular-nums">
                <strong class="text-base font-semibold">{{ item.value }}</strong>
                <span class="text-[11px] text-muted-foreground">/ {{ creator.video_count }}</span>
              </div>
              <span class="text-xs text-muted-foreground">{{ item.text }}</span>
            </div>
            <div class="col-span-full h-[3px] overflow-hidden rounded-full bg-border" aria-hidden="true">
              <span class="block h-full rounded-full bg-brand" :style="{ width: coveragePct(item.value) + '%' }" />
            </div>
          </div>
        </div>
      </Card>

      <!-- Creator-scoped search bar & Browse ↔ Search results -->
      <section class="grid gap-3.5">
        <form role="search" class="grid gap-2" @submit.prevent="submitSearch">
          <div class="relative min-w-0">
            <SearchIcon :size="15" class="pointer-events-none absolute top-1/2 left-3.5 -translate-y-1/2 text-muted-foreground" />
            <Input
              v-model="q"
              :placeholder="imageData ? '可补充画面描述文本（可选），按回车检索' : '在该创作者的归档中搜索标题、台词或画面描述；支持 Ctrl+V 粘贴截图搜帧'"
              aria-label="检索该创作者的视频、台词或画面"
              class="h-10 pr-[106px] pl-9"
            />
            <div class="absolute top-1 right-1 bottom-1 flex items-center gap-0.5">
              <button
                v-if="q || activeQuery || imageData"
                type="button"
                class="grid size-7 cursor-pointer place-items-center rounded-[6px] border-0 bg-transparent text-muted-foreground transition-colors hover:bg-hover hover:text-foreground"
                aria-label="清空创作者内检索"
                @click="clearSearchQuery"
              >
                <X :size="14" />
              </button>
              <button
                type="button"
                class="grid size-7 cursor-pointer place-items-center rounded-[6px] border-0 bg-transparent text-muted-foreground transition-colors hover:bg-hover hover:text-brand"
                :disabled="currentLoading"
                aria-label="以图搜帧"
                title="选择图片或按 Ctrl+V 粘贴截图搜帧"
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
              >
                <LoaderCircle v-if="currentLoading" class="animate-spin" :size="15" />
                <SearchIcon v-else :size="15" />
              </Button>
            </div>
          </div>

          <input ref="fileInput" type="file" accept="image/*" class="hidden" @change="onFileChange">

          <div v-if="imageData" class="flex flex-wrap items-center gap-2">
            <div class="inline-flex h-8 max-w-full items-center gap-1.5 rounded-[8px] border border-brand/35 bg-brand-soft px-2 text-xs text-foreground">
              <img :src="activeImagePayload" alt="查询图片缩略图" class="size-5 flex-none rounded-[4px] border border-border object-cover">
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
                @click="clearImage"
              >
                <X :size="13" />
              </button>
            </div>
          </div>
        </form>

        <div class="flex flex-wrap items-center justify-between gap-3 border-b border-border">
          <div v-if="!isSearching" class="flex items-center">
            <span :class="tabItemClass(true)">
              <Film :size="15" />归档视频
            </span>
          </div>

          <div v-else role="tablist" aria-label="创作者内检索维度" class="flex flex-wrap items-center gap-5">
            <button type="button" role="tab" :aria-selected="searchTab === 'all'" :class="tabItemClass(searchTab === 'all')" @click="switchTab('all')">
              <Layers :size="15" />综合
            </button>
            <button type="button" role="tab" :aria-selected="searchTab === 'videos'" :class="tabItemClass(searchTab === 'videos')" @click="switchTab('videos')">
              <Film :size="15" />视频
              <span v-if="tabCounts.videos !== null" class="text-xs text-muted-foreground tabular-nums">{{ tabCounts.videos }}</span>
            </button>
            <button type="button" role="tab" :aria-selected="searchTab === 'subtitle'" :class="tabItemClass(searchTab === 'subtitle')" @click="switchTab('subtitle')">
              <Captions :size="15" />台词
              <span v-if="tabCounts.subtitles !== null" class="text-xs text-muted-foreground tabular-nums">{{ tabCounts.subtitles }}</span>
            </button>
            <button type="button" role="tab" :aria-selected="searchTab === 'visual'" :class="tabItemClass(searchTab === 'visual')" @click="switchTab('visual')">
              <ScanSearch :size="15" />画面帧
              <span v-if="tabCounts.visual !== null" class="text-xs text-muted-foreground tabular-nums">{{ tabCounts.visual }}</span>
            </button>
          </div>

          <span v-if="currentSearched" class="pb-1 text-xs text-muted-foreground tabular-nums">
            {{ currentTotal }} 个视频
          </span>
        </div>

        <AlertBanner v-if="currentError" tone="err">
          <span>{{ currentError }}</span>
          <Button type="button" variant="link" size="inline" @click="runActiveTab(currentPage || 1)">重试</Button>
        </AlertBanner>

        <!-- Browse creator's archived videos -->
        <template v-if="!isSearching">
          <div v-if="videosState.loading && !videosState.items.length" class="grid gap-2.5" aria-busy="true">
            <Skeleton v-for="i in 4" :key="i" class="h-24" />
          </div>

          <ul v-else-if="videosState.items.length" class="m-0 grid list-none gap-2.5 p-0 [overflow-anchor:none]">
            <VideoRowCard
              v-for="v in videosState.items"
              :key="v.id"
              :video="v"
              :show-creator="false"
              compact
              @open="emit('open', $event)"
            />
          </ul>

          <EmptyState v-else title="还没有归档视频" description="把该创作者的主页链接或视频链接提交归档后，会显示在这里。">
            <template #icon><Inbox :size="28" /></template>
          </EmptyState>
        </template>

        <!-- Scoped Search Results -->
        <template v-else>
          <template v-if="searchTab === 'all'">
            <div v-if="allState.loading" class="grid gap-2.5" aria-busy="true">
              <Skeleton v-for="i in 4" :key="i" class="h-24" />
            </div>

            <EmptyState
              v-else-if="!activeQuery && imageData"
              title="当前仅附加了查询图片"
              description="图片检索已在「画面帧」就绪；如需检索综合文本结果，请补充关键词并按回车。"
            >
              <template #icon><ScanSearch :size="28" /></template>
              <Button type="button" variant="outline" size="sm" @click="switchTab('visual')">查看画面帧结果</Button>
            </EmptyState>

            <template v-else-if="allState.items.length">
              <ul class="m-0 grid list-none gap-2.5 p-0">
                <template v-for="item in allState.items" :key="item.video?.video_item_id ?? item.score">
                  <AllVideoCard
                    v-if="item.kind === 'video' && item.video"
                    :video="item.video"
                    :score="item.score"
                    :show-creator="false"
                    @open="emit('open', $event)"
                    @more-subtitles="switchTab('subtitle')"
                  />
                </template>
              </ul>

              <div
                v-if="activeQuery"
                class="flex flex-wrap items-center justify-between gap-2 rounded-[11px] border border-border/80 bg-[color:var(--panel-glass-soft)] px-3.5 py-2.5 text-xs text-muted-foreground"
              >
                <span>想在该创作者视频中按画面内容查找？</span>
                <Button type="button" variant="outline" size="xs" @click="switchTab('visual')">
                  <ScanSearch :size="13" />按画面语义检索「{{ activeQuery }}」
                </Button>
              </div>
            </template>

            <EmptyState
              v-else-if="allState.searched && !allState.error"
              title="没有匹配的文本或台词结果"
              description="该创作者下未命中相关标题或字幕；可直接按画面语义检索。"
            >
              <template #icon><Inbox :size="28" /></template>
              <Button v-if="activeQuery" type="button" variant="outline" size="sm" @click="switchTab('visual')">
                <ScanSearch :size="14" />按画面语义检索「{{ activeQuery }}」
              </Button>
            </EmptyState>
          </template>

          <template v-else-if="searchTab === 'videos'">
            <div v-if="videosState.loading" class="grid gap-2.5" aria-busy="true">
              <Skeleton v-for="i in 4" :key="i" class="h-24" />
            </div>
            <ul v-else-if="videosState.items.length" class="m-0 grid list-none gap-2.5 p-0">
              <VideoRowCard
                v-for="v in videosState.items"
                :key="v.id"
                :video="v"
                :show-creator="false"
                compact
                @open="emit('open', $event)"
              />
            </ul>
            <EmptyState v-else-if="videosState.searched && !videosState.error" title="没有匹配的视频条目" description="可切换到「台词」或「画面帧」继续查找。">
              <template #icon><Inbox :size="28" /></template>
            </EmptyState>
          </template>

          <template v-else-if="searchTab === 'subtitle'">
            <div v-if="subtitleState.loading" class="grid gap-2.5" aria-busy="true">
              <Skeleton v-for="i in 4" :key="i" class="h-24" />
            </div>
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
                    <AudioLines v-if="h.track === 'asr'" :size="12" />
                    <Captions v-else :size="12" />
                    {{ trackLabel(h.track, h.spk) }}
                  </Badge>
                  <span class="basis-full text-[13px] leading-[1.65] text-foreground-soft">
                    {{ h.hl.before }}<mark class="rounded-[2px] bg-brand/30 px-0.5 text-inherit">{{ h.hl.mark }}</mark>{{ h.hl.after }}
                  </span>
                </div>
              </Card>
            </ul>
            <EmptyState v-else-if="subtitleState.searched && !subtitleState.error" title="没有命中台词" description="该创作者下暂无匹配的台词片段。">
              <template #icon><Inbox :size="28" /></template>
            </EmptyState>
          </template>

          <template v-else>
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
                  <Badge variant="brand" class="ml-auto tabular-nums">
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
                    <span class="text-muted-foreground tabular-nums">命中 {{ v.hits.length }} 簇</span>
                  </div>
                  <Button type="button" variant="ghost" size="xs" class="h-6 px-2 text-xs text-muted-foreground hover:text-foreground" @click="openHitsDrawer(v)">
                    <List :size="13" />命中明细 ({{ v.hits.length }})
                  </Button>
                </div>
              </Card>
            </ul>
            <EmptyState v-else-if="visualState.searched && !visualState.error" title="没有命中画面" description="该创作者下暂无匹配的画面索引。">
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
      </section>
    </template>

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
      :creator-name="creator?.name ?? ''"
      :duration-sec="activeDrawerVideo?.duration_sec ?? 0"
      :hits="activeDrawerVideo?.hits ?? []"
      :score-range="visualPageScoreRange"
      @close="hitsDrawerOpen = false"
      @jump="activeDrawerVideo && jumpTo($event.jumpUrl, activeDrawerVideo.video_item_id)"
      @open-video="if (activeDrawerVideo) { const id = activeDrawerVideo.video_item_id; hitsDrawerOpen = false; emit('open', id) }"
    />
  </div>
</template>
