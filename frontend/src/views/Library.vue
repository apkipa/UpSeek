<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref } from "vue"
import { api, type Video } from "../api"
import AlertBanner from "../components/AlertBanner.vue"
import EmptyState from "../components/EmptyState.vue"
import LibraryFilterDrawer, { type FilterState } from "../components/LibraryFilterDrawer.vue"
import PageHeader from "../components/PageHeader.vue"
import Pager from "../components/Pager.vue"
import VideoRowCard from "../components/VideoRowCard.vue"
import { Button } from "../components/ui/button"
import { Input } from "../components/ui/input"
import { Skeleton } from "../components/ui/skeleton"
import { friendlyError } from "../errors"
import { dayEndUnix, dayStartUnix } from "../dates"
import { LibraryBig, Search, X, SlidersHorizontal, UserRound, ChevronRight, Inbox, Film } from "@lucide/vue"

const emit = defineEmits<{ open: [id: number]; openCreator: [id: number] }>()

const PAGE_SIZE = 20
const videos = ref<Video[]>([])
const platformOptions = ref<string[]>([])
const filterOpen = ref(false)
const selected = ref<number | null>(null)
const q = ref("")
const status = ref("")
const platform = ref("")
const sort = ref("newest")
const fromDate = ref("")
const toDate = ref("")
const loading = ref(true)
const total = ref(0)
const page = ref(1)
const error = ref("")
let loadSeq = 0
let debounceTimer: number | undefined

const platforms = computed(() => platformOptions.value)
const pageCount = computed(() => Math.max(1, Math.ceil(total.value / PAGE_SIZE)))
const hasFilters = computed(() =>
  Boolean(q.value.trim() || status.value || platform.value || sort.value !== "newest" || fromDate.value || toDate.value),
)
const filterCount = computed(
  () =>
    (q.value.trim() ? 1 : 0) + (status.value ? 1 : 0) + (platform.value ? 1 : 0) +
    (sort.value !== "newest" ? 1 : 0) + (selected.value ? 1 : 0) +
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
const emptyText = computed(() => (hasFilters.value || selected.value ? "没有符合筛选条件的条目。" : "还没有归档条目。"))

onMounted(() => {
  void loadMeta()
  void load(1)
})
onUnmounted(() => {
  if (debounceTimer) window.clearTimeout(debounceTimer)
})

async function reload() {
  await Promise.all([loadMeta(), load(1)])
}
defineExpose({ reload })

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
  error.value = ""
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
  q.value = ""
  status.value = ""
  platform.value = ""
  sort.value = "newest"
  fromDate.value = ""
  toDate.value = ""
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
  if (debounceTimer) window.clearTimeout(debounceTimer)
  void load(1)
}

function openCreatorFromDrawer(id: number) {
  filterOpen.value = false
  emit("openCreator", id)
}

function gotoPage(target: number) {
  if (loading.value || target < 1 || target > pageCount.value || target === page.value) return
  void load(target)
}

function retryLoad() {
  void load(page.value)
}

function openCreatorDetail() {
  if (selected.value) emit("openCreator", selected.value)
}
</script>

<template>
  <section class="grid min-w-0 gap-4">
    <PageHeader title="归档库" subtitle="收藏、检索与追踪你的视频档案">
      <template #icon><LibraryBig :size="19" /></template>
      <template #actions>
        <Button
          v-if="selected !== null"
          type="button"
          variant="outline"
          size="xs"
          class="text-brand hover:bg-brand-soft hover:text-brand"
          @click="openCreatorDetail"
        >
          <UserRound :size="14" />创作者详情<ChevronRight :size="13" />
        </Button>
        <span
          v-if="!loading"
          class="inline-flex h-7 items-center gap-1.5 rounded-full border border-border bg-card px-2.5 text-xs text-muted-foreground tabular-nums"
        >
          <Film :size="13" />{{ total }} 个条目
        </span>
      </template>
    </PageHeader>

    <form
      role="search"
      class="flex flex-wrap items-center gap-2 rounded-[13px] border border-border bg-[color:var(--panel-glass-soft)] p-[11px] max-[560px]:p-2.5"
      @submit.prevent="applyFilters"
    >
      <div class="relative min-w-[180px] flex-[1_1_240px] max-[560px]:basis-full">
        <Search :size="15" class="pointer-events-none absolute top-1/2 left-3 -translate-y-1/2 text-muted-foreground" />
        <Input v-model="q" placeholder="搜索标题、分 P、标签" aria-label="搜索标题" class="pl-9" @input="scheduleLoad" />
      </div>
      <Button
        type="button"
        variant="outline"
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
      <Button v-if="hasFilters || selected" type="button" variant="outline" class="text-muted-foreground" @click="clearFilters">
        <X :size="14" />清空筛选
      </Button>
    </form>

    <AlertBanner v-if="error" tone="err">
      <span>{{ error }}</span>
      <Button type="button" variant="link" size="inline" @click="retryLoad">重试</Button>
    </AlertBanner>

    <div v-if="loading && !videos.length" class="grid gap-2.5" aria-busy="true">
      <Skeleton v-for="i in 6" :key="i" class="h-[112px]" />
    </div>

    <ul
      v-else-if="videos.length"
      class="m-0 grid list-none gap-2.5 p-0 transition-opacity [overflow-anchor:none]"
      :class="{ 'pointer-events-none opacity-65': loading }"
      :aria-busy="loading"
    >
      <VideoRowCard v-for="v in videos" :key="v.id" :video="v" @open="emit('open', $event)" />
    </ul>

    <EmptyState v-else-if="!error" :title="hasFilters || selected ? '没有匹配的条目' : '归档库还是空的'" :description="emptyText">
      <template #icon><Inbox :size="30" /></template>
      <Button v-if="hasFilters || selected" type="button" variant="outline" size="sm" @click="clearFilters">
        清空筛选
      </Button>
    </EmptyState>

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
</template>
