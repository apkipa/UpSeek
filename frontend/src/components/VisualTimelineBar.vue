<script setup lang="ts">
import { computed, ref } from "vue"
import { fmtSeconds, type VisualHit } from "../api"
import { buildTimelineModel, type ScoreRange, type TimelineBin } from "../visualHeatmap"

const props = defineProps<{
  hits: VisualHit[]
  durationSec: number
  scoreRange: ScoreRange
}>()

const emit = defineEmits<{
  jump: [payload: { jumpUrl?: string; sec: number }]
}>()

const model = computed(() => buildTimelineModel(props.hits, props.durationSec, props.scoreRange))
const activeIndex = ref<number | null>(null)

const activeBin = computed<TimelineBin | null>(() => {
  if (activeIndex.value === null) return null
  const bin = model.value.bins[activeIndex.value]
  return bin && bin.hitCount > 0 ? bin : null
})

const tooltipLeftPct = computed(() => {
  if (!activeBin.value) return 50
  const raw = ((activeBin.value.index + 0.5) / model.value.bins.length) * 100
  return Math.min(90, Math.max(10, raw))
})

function selectBin(bin: TimelineBin) {
  if (!bin.hitCount) return
  emit("jump", { jumpUrl: bin.jumpUrl, sec: bin.jumpSec })
}
</script>

<template>
  <div class="grid grid-cols-[auto_minmax(0,1fr)_auto] items-center gap-2 select-none">
    <span class="text-[11px] text-muted-foreground tabular-nums">00:00</span>

    <div
      class="relative flex h-7 items-end rounded-[8px] border border-border bg-surface-empty px-1.5 py-1"
      role="group"
      aria-label="画面命中时间轴热力条"
      @mouseleave="activeIndex = null"
    >
      <div
        v-if="activeBin"
        class="pointer-events-none absolute -top-7 z-20 -translate-x-1/2 rounded-[6px] border border-border-strong bg-card px-2 py-0.5 text-[11px] whitespace-nowrap text-foreground shadow-[var(--shadow)] tabular-nums"
        :style="{ left: tooltipLeftPct + '%' }"
      >
        {{ fmtSeconds(activeBin.jumpSec) }}
        <span class="text-brand"> · {{ activeBin.maxScore.toFixed(3) }}</span>
        <span v-if="activeBin.hitCount > 1" class="text-muted-foreground"> · {{ activeBin.hitCount }} 处</span>
      </div>

      <div class="grid h-full w-full grid-cols-[repeat(96,minmax(0,1fr))] items-end gap-px max-[560px]:gap-0">
        <template v-for="bin in model.bins" :key="bin.index">
          <button
            v-if="bin.hitCount > 0"
            type="button"
            class="group/bin flex h-full w-full cursor-pointer items-end border-0 bg-transparent p-0 outline-none focus-visible:ring-[2px] focus-visible:ring-brand"
            :aria-label="`跳转 ${fmtSeconds(bin.jumpSec)}，相似度 ${bin.maxScore.toFixed(3)}`"
            @mouseenter="activeIndex = bin.index"
            @focus="activeIndex = bin.index"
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
