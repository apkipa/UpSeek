<script setup lang="ts">
import { computed, ref } from "vue"
import { fmtSeconds, type VisualHit } from "../api"
import { jumpUrlForSec, type ScoreRange } from "../visualHeatmap"
import SegmentedBar from "./SegmentedBar.vue"
import VideoCover from "./VideoCover.vue"
import VisualTimelineBar from "./VisualTimelineBar.vue"
import { Badge } from "./ui/badge"
import { Button } from "./ui/button"
import { Sheet, SheetClose, SheetContent, SheetDescription, SheetTitle } from "./ui/sheet"
import { ExternalLink, Gauge, ScanSearch, X } from "@lucide/vue"

const props = withDefaults(defineProps<{
  open: boolean
  videoId?: number
  coverHash?: string | null
  title: string
  creatorName?: string
  durationSec: number
  hits: VisualHit[]
  scoreRange: ScoreRange
  showOpenVideo?: boolean
}>(), {
  videoId: 0,
  coverHash: "",
  creatorName: "",
  showOpenVideo: true,
})

const emit = defineEmits<{
  close: []
  jump: [payload: { jumpUrl?: string; sec: number }]
  openVideo: []
}>()

const sortBy = ref<"score" | "time">("score")

const sortedHits = computed(() => {
  const copy = [...props.hits]
  if (sortBy.value === "time") {
    copy.sort((a, b) => a.rep_sec - b.rep_sec || b.score - a.score)
  } else {
    copy.sort((a, b) => b.score - a.score || a.rep_sec - b.rep_sec)
  }
  return copy
})

function intervalTarget(hit: VisualHit, iv: { start_sec: number; end_sec: number }) {
  const repInside = hit.rep_sec >= iv.start_sec - 1e-6 && hit.rep_sec <= iv.end_sec + 1e-6
  const sec = repInside ? hit.rep_sec : iv.start_sec
  const jumpUrl = repInside ? hit.jump_url : jumpUrlForSec(hit.jump_url, sec)
  return { jumpUrl, sec }
}
</script>

<template>
  <Sheet :open="open" @update:open="(v: boolean) => { if (!v) emit('close') }">
    <SheetContent class="w-[min(480px,100%)]">
      <header class="flex items-center gap-2.5 border-b border-border px-4 py-3.5">
        <button
          v-if="videoId && showOpenVideo"
          type="button"
          class="h-9 w-16 flex-none cursor-pointer overflow-hidden rounded-[6px] border border-border bg-[color:var(--cover-bg)] p-0 transition-opacity outline-none hover:opacity-90 focus-visible:ring-[2px] focus-visible:ring-brand-soft"
          :aria-label="'打开视频：' + title"
          @click="emit('openVideo')"
        >
          <VideoCover :id="videoId" :hash="coverHash" :alt="title" icon-only />
        </button>
        <span
          v-else-if="videoId"
          class="h-9 w-16 flex-none overflow-hidden rounded-[6px] border border-border bg-[color:var(--cover-bg)]"
        >
          <VideoCover :id="videoId" :hash="coverHash" :alt="title" icon-only />
        </span>
        <span v-else class="grid size-[30px] flex-none place-items-center rounded-[9px] bg-brand-soft text-brand">
          <ScanSearch :size="16" />
        </span>
        <div class="grid min-w-0 flex-1 gap-0.5">
          <SheetTitle class="m-0 truncate text-[14px] font-semibold text-foreground">{{ title }}</SheetTitle>
          <SheetDescription class="m-0 truncate text-[11px] text-muted-foreground">
            <template v-if="creatorName">{{ creatorName }} · </template>
            共 {{ hits.length }} 个代表帧簇 · 时长 {{ fmtSeconds(durationSec) }}
          </SheetDescription>
        </div>
        <SheetClose as-child>
          <Button type="button" variant="ghost" size="icon-sm" aria-label="关闭">
            <X :size="16" />
          </Button>
        </SheetClose>
      </header>

      <div class="grid content-start gap-3 overflow-y-auto px-4 py-3.5 [scrollbar-gutter:stable]">
        <VisualTimelineBar
          v-if="hits.length"
          :hits="hits"
          :duration-sec="durationSec"
          :score-range="scoreRange"
          @jump="emit('jump', $event)"
        />

        <div class="flex items-center justify-between gap-2">
          <span class="text-xs text-muted-foreground">点击时间点直达原片对应秒数</span>
          <SegmentedBar>
            <button
              type="button"
              class="inline-flex h-7 items-center rounded-[6px] border px-2.5 text-xs font-medium transition-colors outline-none"
              :class="sortBy === 'score'
                ? 'border-brand/35 bg-brand-soft text-foreground'
                : 'border-transparent bg-transparent text-muted-foreground hover:text-foreground'"
              @click="sortBy = 'score'"
            >
              按相似度
            </button>
            <button
              type="button"
              class="inline-flex h-7 items-center rounded-[6px] border px-2.5 text-xs font-medium transition-colors outline-none"
              :class="sortBy === 'time'
                ? 'border-brand/35 bg-brand-soft text-foreground'
                : 'border-transparent bg-transparent text-muted-foreground hover:text-foreground'"
              @click="sortBy = 'time'"
            >
              按时间轴
            </button>
          </SegmentedBar>
        </div>

        <ul class="m-0 grid list-none gap-2 p-0">
          <li
            v-for="(h, idx) in sortedHits"
            :key="idx"
            class="grid gap-2 rounded-[10px] border border-border bg-surface-empty px-3 py-2.5"
          >
            <div class="flex items-center justify-between gap-2">
              <a
                href="#"
                class="inline-flex items-center gap-1.5 text-[13px] font-medium text-brand tabular-nums hover:underline"
                @click.prevent="emit('jump', { jumpUrl: h.jump_url, sec: h.rep_sec })"
              >
                <ScanSearch :size="13" />代表帧 {{ fmtSeconds(h.rep_sec) }}
                <ExternalLink v-if="h.jump_url" :size="12" class="opacity-75" />
              </a>
              <Badge variant="brand" class="tabular-nums">
                <Gauge :size="12" />{{ h.score.toFixed(3) }}
              </Badge>
            </div>

            <div v-if="h.intervals.length" class="flex flex-wrap items-center gap-1.5">
              <span class="text-[11px] text-muted-foreground">出现区间：</span>
              <button
                v-for="(iv, j) in h.intervals"
                :key="j"
                type="button"
                class="inline-flex h-6 cursor-pointer items-center rounded-[6px] border border-border bg-card px-2 text-[11px] text-muted-foreground transition-colors tabular-nums hover:border-brand/40 hover:text-brand"
                @click="emit('jump', intervalTarget(h, iv))"
              >
                {{ fmtSeconds(iv.start_sec) }} - {{ fmtSeconds(iv.end_sec) }}
              </button>
            </div>
          </li>
        </ul>
      </div>

      <footer class="flex items-center justify-between gap-2 border-t border-border bg-[color:var(--modal-foot-bg)] px-4 py-3">
        <Button v-if="showOpenVideo" type="button" variant="outline" size="sm" @click="emit('openVideo')">
          打开视频归档详情
        </Button>
        <span v-else />
        <Button type="button" size="sm" @click="emit('close')">关闭</Button>
      </footer>
    </SheetContent>
  </Sheet>
</template>
