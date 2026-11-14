<script setup lang="ts">
import { computed, ref, watch } from "vue"
import { api, type CreatorDetail, type Video } from "../api"
import AlertBanner from "../components/AlertBanner.vue"
import EmptyState from "../components/EmptyState.vue"
import Pager from "../components/Pager.vue"
import VideoRowCard from "../components/VideoRowCard.vue"
import { Badge } from "../components/ui/badge"
import { Button } from "../components/ui/button"
import { Card } from "../components/ui/card"
import { Skeleton } from "../components/ui/skeleton"
import { fmtDay } from "../dates"
import { friendlyError } from "../errors"
import { useRefreshSpin } from "../useRefreshSpin"
import type { BadgeView } from "../videoMeta"
import {
  ArrowLeft, Captions, AudioLines, TextSearch, ScanSearch, Sparkles,
  UserRound, ExternalLink, RefreshCw, Inbox,
} from "@lucide/vue"

const props = defineProps<{ id: number }>()
const emit = defineEmits<{ back: []; open: [id: number] }>()

const PAGE_SIZE = 20
const creator = ref<CreatorDetail | null>(null)
const videos = ref<Video[]>([])
const total = ref(0)
const page = ref(1)
const loading = ref(true)
const error = ref("")
const avatarFailed = ref(false)
let seq = 0

const pageCount = computed(() => Math.max(1, Math.ceil(total.value / PAGE_SIZE)))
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

async function load(target = page.value) {
  const current = ++seq
  loading.value = true
  error.value = ""
  try {
    const [profile, list] = await Promise.all([
      api.creator(props.id),
      api.videos({ creatorId: props.id, page: target, size: PAGE_SIZE, sort: "published" }),
    ])
    if (current !== seq) return
    creator.value = profile
    videos.value = list.items
    total.value = list.total
    page.value = list.page
  } catch (e) {
    if (current === seq) error.value = friendlyError(e)
  } finally {
    if (current === seq) loading.value = false
  }
}

const refreshSpin = useRefreshSpin()
const refreshing = computed(() => refreshSpin.spinning.value)

async function manualRefresh() {
  if (loading.value || refreshing.value) return
  await refreshSpin.run(() => load(page.value))
}

function gotoPage(target: number) {
  if (loading.value || target < 1 || target > pageCount.value || target === page.value) return
  void load(target)
}

function coveragePct(count: number): number {
  const totalVideos = creator.value?.video_count ?? 0
  if (!totalVideos) return 0
  return Math.round((count / totalVideos) * 100)
}

watch(() => props.id, () => {
  avatarFailed.value = false
  void load(1)
}, { immediate: true })

watch(() => creator.value?.avatar_hash, () => {
  avatarFailed.value = false
})
</script>

<template>
  <div class="grid min-w-0 gap-4">
    <Button type="button" variant="ghost" size="sm" class="justify-self-start px-2 text-xs" @click="emit('back')">
      <ArrowLeft :size="15" />返回
    </Button>

    <AlertBanner v-if="error" tone="err">
      <span>{{ error }}</span>
      <Button type="button" variant="link" size="inline" @click="load(page)">重试</Button>
    </AlertBanner>

    <div v-else-if="loading && !creator" class="grid gap-2.5" aria-busy="true">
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
            <UserRound :size="13" />创作者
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

      <section class="grid gap-3">
        <header class="flex items-center justify-between gap-2.5">
          <div>
            <h2 class="m-0 text-[15px] font-semibold">归档视频</h2>
            <p class="mt-0.5 mb-0 text-xs text-muted-foreground">{{ total }} 个条目</p>
          </div>
        </header>

        <ul v-if="videos.length" class="m-0 grid list-none gap-2.5 p-0 [overflow-anchor:none]">
          <VideoRowCard
            v-for="v in videos"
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

        <Pager v-if="total > 0" :page="page" :page-count="pageCount" :disabled="loading" @change="gotoPage" />
      </section>
    </template>
  </div>
</template>
