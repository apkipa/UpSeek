<script setup lang="ts">
import { computed, ref, watch } from "vue"
import { fmtSeconds, type SpriteManifest, type VisualHit } from "../api"
import { loadSpriteManifest, resolveSpriteTile, spriteCacheKey } from "../spritePreview"
import { buildTimelineModel, type ScoreRange, type TimelineBin } from "../visualHeatmap"

const props = withDefaults(defineProps<{
  hits: VisualHit[]
  durationSec: number
  scoreRange: ScoreRange
  spriteUrl?: string
  tooltipPlacement?: "top" | "bottom"
}>(), {
  tooltipPlacement: "top",
})

const emit = defineEmits<{
  jump: [payload: { jumpUrl?: string; sec: number }]
}>()

const PREVIEW_W = 176
const PREVIEW_H = 99
const TILE_POPUP_HALF_W = 96
const TEXT_POPUP_HALF_W = 56

const barEl = ref<HTMLElement | null>(null)
const barWidth = ref(0)
const model = computed(() => buildTimelineModel(props.hits, props.durationSec, props.scoreRange))
const activeIndex = ref<number | null>(null)
const manifest = ref<SpriteManifest | null>(null)

let manifestSeq = 0
watch(
  () => props.spriteUrl,
  (url, oldUrl) => {
    if (spriteCacheKey(url ?? "") !== spriteCacheKey(oldUrl ?? "")) {
      manifestSeq++
      manifest.value = null
    } else if (manifest.value && url) {
      manifest.value.sprite_url = url
    }
  },
)

function ensureManifestLoaded() {
  if (manifest.value || !props.spriteUrl) return
  const seq = ++manifestSeq
  const url = props.spriteUrl
  void loadSpriteManifest(url).then((m) => {
    if (seq === manifestSeq) manifest.value = m
  })
}

const activeBin = computed<TimelineBin | null>(() => {
  if (activeIndex.value === null) return null
  const bin = model.value.bins[activeIndex.value]
  return bin && bin.hitCount > 0 ? bin : null
})

const activeTile = computed(() => {
  if (!activeBin.value || !manifest.value) return null
  return resolveSpriteTile(manifest.value, activeBin.value.jumpSec, PREVIEW_W, PREVIEW_H)
})

const tooltipLeft = computed(() => {
  if (!activeBin.value) return "50%"
  const ratio = (activeBin.value.index + 0.5) / model.value.bins.length
  const w = barWidth.value
  const half = activeTile.value ? TILE_POPUP_HALF_W : TEXT_POPUP_HALF_W
  if (w <= 0) {
    const bound = activeTile.value ? 14 : 10
    return Math.min(100 - bound, Math.max(bound, ratio * 100)) + "%"
  }
  if (w <= half * 2) {
    return "50%"
  }
  return `${Math.round(Math.min(w - half, Math.max(half, ratio * w)))}px`
})

function onHoverBin(index: number) {
  if (barEl.value) {
    barWidth.value = barEl.value.getBoundingClientRect().width
  }
  activeIndex.value = index
  ensureManifestLoaded()
}

function selectBin(bin: TimelineBin) {
  if (!bin.hitCount) return
  emit("jump", { jumpUrl: bin.jumpUrl, sec: bin.jumpSec })
}
</script>

<template>
  <div class="grid grid-cols-[auto_minmax(0,1fr)_auto] items-center gap-2 select-none">
    <span class="text-[11px] text-muted-foreground tabular-nums">00:00</span>

    <div
      ref="barEl"
      class="relative flex h-7 items-end rounded-[8px] border border-border bg-surface-empty px-1.5 py-1"
      role="group"
      aria-label="画面命中时间轴热力条"
      @mouseleave="activeIndex = null"
    >
      <div
        v-if="activeBin"
        class="pointer-events-none absolute max-w-full -translate-x-1/2 rounded-[8px] border border-border-strong bg-card text-[11px] whitespace-nowrap text-foreground shadow-[var(--shadow)] tabular-nums"
        :class="[
          activeTile ? 'p-1.5' : 'px-2 py-0.5',
          tooltipPlacement === 'bottom' ? 'top-full z-30 mt-1.5' : 'bottom-full z-20 mb-1.5',
        ]"
        :style="{ left: tooltipLeft }"
      >
        <div
          v-if="activeTile"
          class="mb-1 box-content overflow-hidden rounded-[5px] border border-border/70 bg-[#121214]"
          :style="activeTile.style"
        />
        <div class="flex items-center justify-center gap-0.5 px-0.5">
          <span>{{ fmtSeconds(activeBin.jumpSec) }}</span>
          <span class="text-brand"> · {{ activeBin.maxScore.toFixed(3) }}</span>
          <span v-if="activeBin.hitCount > 1" class="text-muted-foreground"> · {{ activeBin.hitCount }} 处</span>
        </div>
      </div>

      <div class="grid h-full w-full grid-cols-[repeat(96,minmax(0,1fr))] items-end gap-px max-[560px]:gap-0">
        <template v-for="bin in model.bins" :key="bin.index">
          <button
            v-if="bin.hitCount > 0"
            type="button"
            class="group/bin flex h-full w-full cursor-pointer items-end border-0 bg-transparent p-0 outline-none focus-visible:ring-[2px] focus-visible:ring-brand"
            :aria-label="`跳转 ${fmtSeconds(bin.jumpSec)}，相似度 ${bin.maxScore.toFixed(3)}`"
            @mouseenter="onHoverBin(bin.index)"
            @focus="onHoverBin(bin.index)"
            @blur="activeIndex = null"
            @click.stop="selectBin(bin)"
          >
            <span
              class="block w-full rounded-[1.5px] bg-brand transition-[transform,opacity] duration-100 group-hover/bin:scale-y-105 group-hover/bin:!opacity-100"
              :class="bin.norm >= 0.8 ? 'shadow-[0_0_6px_var(--accent-soft)]' : ''"
              :style="{
                height: Math.round(30 + bin.norm * 70) + '%',
                opacity: (0.2 + bin.norm * 0.8).toFixed(2),
              }"
            />
          </button>
          <span
            v-else
            class="block h-[3px] w-full rounded-[1px] bg-border/55"
            aria-hidden="true"
          />
        </template>
      </div>
    </div>

    <span class="text-[11px] text-muted-foreground tabular-nums">{{ fmtSeconds(model.spanSec) }}</span>
  </div>
</template>
