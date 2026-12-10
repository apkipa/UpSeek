<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { ExternalLink } from '@lucide/vue'
import { fmtSeconds, type SpriteManifest } from '../api'
import { isHttpUrl } from '../lib/utils'
import { buildSourceJumpUrl, loadSpriteManifest, resolveSpriteTile, spriteCacheKey } from '../spritePreview'

const props = defineProps<{
  spriteUrl: string
  durationSec: number
  platform?: string
  sourceUrl?: string
  chapters?: { start_sec: number; end_sec: number; title: string; jump_url?: string }[]
}>()

const PREVIEW_W = 208
const PREVIEW_H = 117
// Half-width of popup card (208px tile + 2px tile border + 12px padding + 2px card border = 224px).
const POPUP_HALF_W = 112

const barEl = ref<HTMLElement | null>(null)
const manifest = ref<SpriteManifest | null>(null)
const hoverRatio = ref<number | null>(null)
const hoverBarWidth = ref(0)

let loadSeq = 0
watch(
  () => props.spriteUrl,
  async (url, oldUrl) => {
    const seq = ++loadSeq
    if (spriteCacheKey(url) !== spriteCacheKey(oldUrl ?? '')) {
      hoverRatio.value = null
    }
    if (!url) {
      manifest.value = null
      return
    }
    const m = await loadSpriteManifest(url)
    if (seq === loadSeq) {
      manifest.value = m
    }
  },
  { immediate: true },
)

const effectiveDuration = computed(() => {
  const lastTS = manifest.value?.timestamps[manifest.value.timestamps.length - 1] ?? 0
  return Math.max(props.durationSec || 0, lastTS)
})

const canJump = computed(() => isHttpUrl(props.sourceUrl ?? ''))

const hoverSec = computed<number | null>(() => {
  if (hoverRatio.value === null || effectiveDuration.value <= 0) return null
  return hoverRatio.value * effectiveDuration.value
})

const activeTile = computed(() => {
  if (hoverSec.value === null || !manifest.value) return null
  return resolveSpriteTile(manifest.value, hoverSec.value, PREVIEW_W, PREVIEW_H)
})

const activeChapter = computed(() => {
  const sec = hoverSec.value
  const list = props.chapters
  if (sec === null || !list?.length) return null
  for (let i = list.length - 1; i >= 0; i--) {
    const c = list[i]
    if (sec >= c.start_sec && (c.end_sec <= c.start_sec || sec <= c.end_sec + 0.5)) {
      return c
    }
  }
  return null
})

const chapterTicks = computed(() => {
  const dur = effectiveDuration.value
  const list = props.chapters
  if (dur <= 0 || !list || list.length < 2) return []
  return list
    .map((c) => c.start_sec)
    .filter((s) => s > 0.5 && s < dur - 0.5)
    .map((s) => Math.min(99.5, Math.max(0.5, (s / dur) * 100)))
})

const popupLeft = computed(() => {
  const r = hoverRatio.value
  if (r === null) return '50%'
  const w = hoverBarWidth.value
  if (w <= 0) {
    return Math.min(88, Math.max(12, r * 100)) + '%'
  }
  if (w <= POPUP_HALF_W * 2) {
    return '50%'
  }
  const px = Math.min(w - POPUP_HALF_W, Math.max(POPUP_HALF_W, r * w))
  return `${Math.round(px)}px`
})

function updateClientX(clientX: number) {
  const el = barEl.value
  if (!el) return
  const rect = el.getBoundingClientRect()
  if (rect.width <= 0) return
  hoverBarWidth.value = rect.width
  const r = (clientX - rect.left) / rect.width
  hoverRatio.value = Math.min(1, Math.max(0, r))
}

function updatePointer(ev: MouseEvent) {
  updateClientX(ev.clientX)
}

function onTouchScrub(ev: TouchEvent) {
  const t = ev.touches[0]
  if (t) updateClientX(t.clientX)
}

function clearPointer() {
  hoverRatio.value = null
}

function onBarClick(ev: MouseEvent) {
  updatePointer(ev)
  if (!canJump.value || hoverSec.value === null) return
  const url = buildSourceJumpUrl(props.platform ?? '', props.sourceUrl ?? '', hoverSec.value)
  if (url) window.open(url, '_blank', 'noopener,noreferrer')
}
</script>

<template>
  <div
    v-if="manifest && effectiveDuration > 0"
    class="grid grid-cols-[auto_minmax(0,1fr)_auto] items-center gap-2.5 select-none"
    data-testid="video-timeline-scrubber"
  >
    <span class="text-[11px] text-muted-foreground tabular-nums">00:00</span>

    <div
      ref="barEl"
      class="group/scrub relative flex h-6 items-center"
      :class="canJump ? 'cursor-pointer' : 'cursor-crosshair'"
      role="group"
      aria-label="视频时间轴画面预览"
      @mousemove="updatePointer"
      @mouseenter="updatePointer"
      @mouseleave="clearPointer"
      @touchstart.passive="onTouchScrub"
      @touchmove.passive="onTouchScrub"
      @touchend="clearPointer"
      @touchcancel="clearPointer"
      @click="onBarClick"
    >
      <!-- Floating frame preview card -->
      <div
        v-if="hoverSec !== null && activeTile"
        class="pointer-events-none absolute bottom-full z-30 mb-2 max-w-full -translate-x-1/2 rounded-[9px] border border-border-strong bg-card p-1.5 shadow-[var(--shadow)]"
        :style="{ left: popupLeft }"
      >
        <div
          class="relative box-content overflow-hidden rounded-[6px] border border-border/70 bg-[#121214]"
          :style="activeTile.style"
        >
          <span
            class="absolute right-1.5 bottom-1.5 inline-flex items-center gap-1 rounded-[4px] bg-black/75 px-1.5 py-0.5 text-[11px] leading-none font-medium text-white tabular-nums backdrop-blur-xs"
          >
            {{ fmtSeconds(hoverSec) }}
            <ExternalLink v-if="canJump" :size="10" class="opacity-80" />
          </span>
        </div>
        <p
          v-if="activeChapter"
          class="m-0 mt-1 max-w-[208px] truncate px-0.5 text-[11px] font-medium text-foreground"
        >
          {{ activeChapter.title }}
        </p>
      </div>

      <!-- Track rail -->
      <div class="relative h-2 w-full overflow-hidden rounded-full border border-border/80 bg-surface-empty transition-[height] duration-100 group-hover/scrub:h-2.5">
        <div
          v-if="hoverRatio !== null"
          class="h-full bg-brand/55"
          :style="{ width: (hoverRatio * 100).toFixed(2) + '%' }"
        />
        <span
          v-for="(pct, idx) in chapterTicks"
          :key="idx"
          class="pointer-events-none absolute top-0 bottom-0 w-[1.5px] bg-background/90"
          :style="{ left: pct + '%' }"
          aria-hidden="true"
        />
      </div>

      <!-- Cursor thumb -->
      <span
        v-if="hoverRatio !== null"
        class="pointer-events-none absolute top-1/2 size-3 -translate-x-1/2 -translate-y-1/2 rounded-full border-2 border-background bg-brand shadow-xs"
        :style="{ left: (hoverRatio * 100).toFixed(2) + '%' }"
        aria-hidden="true"
      />
    </div>

    <span class="text-[11px] text-muted-foreground tabular-nums">{{ fmtSeconds(effectiveDuration) }}</span>
  </div>
</template>
