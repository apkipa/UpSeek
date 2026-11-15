<script setup lang="ts">
import { fmtSeconds } from "../api"
import { fmtDay } from "../dates"
import { ingestModeIcon, ingestModeText } from "../videoMeta"
import { Badge } from "./ui/badge"
import VideoCover from "./VideoCover.vue"
import { CalendarDays, ChevronRight, Clock3, Gauge, UserRound } from "@lucide/vue"

const props = withDefaults(defineProps<{
  videoId: number
  title: string
  partTitle?: string
  coverHash?: string | null
  creatorId?: number
  creatorName?: string
  ingestMode?: string
  durationSec?: number
  pubTime?: string | null
  score?: number
  scoreTitle?: string
  showCreator?: boolean
  compact?: boolean
  wholeRowClickable?: boolean
}>(), {
  partTitle: "",
  coverHash: "",
  creatorId: 0,
  creatorName: "",
  ingestMode: "",
  pubTime: null,
  showCreator: true,
  compact: false,
  wholeRowClickable: false,
})

const emit = defineEmits<{
  open: [id: number]
  openCreator: [id: number]
}>()

function onRowClick() {
  if (props.wholeRowClickable) {
    emit("open", props.videoId)
  }
}

function onRowKeydown(event: KeyboardEvent) {
  if (!props.wholeRowClickable) return
  if (event.key === "Enter" || event.key === " ") {
    event.preventDefault()
    emit("open", props.videoId)
  }
}
</script>

<template>
  <li
    data-slot="video-card"
    :role="wholeRowClickable ? 'button' : undefined"
    :tabindex="wholeRowClickable ? 0 : undefined"
    class="group relative grid gap-3 rounded-[12px] border border-border bg-[image:var(--row-bg)] px-3.5 py-2.5 transition-[border-color,transform,box-shadow] duration-150 outline-none"
    :class="[
      compact ? 'min-h-24' : 'min-h-[112px]',
      wholeRowClickable
        ? 'cursor-pointer hover:-translate-y-px hover:border-brand/50 hover:shadow-[var(--row-shadow),0_0_0_1px_var(--accent-soft)] focus-visible:-translate-y-px focus-visible:border-brand/55 focus-visible:ring-[3px] focus-visible:ring-brand-soft'
        : 'hover:border-brand/40 hover:shadow-[var(--row-shadow)]',
    ]"
    @click="onRowClick"
    @keydown="onRowKeydown"
  >
    <div class="flex items-start gap-3.5">
      <div
        v-if="wholeRowClickable"
        data-slot="video-cover"
        class="flex-none overflow-hidden rounded-[9px] border border-border bg-[color:var(--cover-bg)] max-[560px]:h-[54px] max-[560px]:w-24"
        :class="compact
          ? 'h-[81px] w-[144px]'
          : 'h-[90px] w-[160px] max-[940px]:h-[68px] max-[940px]:w-[120px]'"
      >
        <VideoCover :id="videoId" :hash="coverHash" :alt="title" :compact="compact" />
      </div>
      <button
        v-else
        type="button"
        data-slot="video-cover"
        class="flex-none cursor-pointer overflow-hidden rounded-[9px] border border-border bg-[color:var(--cover-bg)] p-0 transition-opacity outline-none hover:opacity-90 focus-visible:ring-[2px] focus-visible:ring-brand-soft max-[560px]:h-[54px] max-[560px]:w-24"
        :class="compact
          ? 'h-[81px] w-[144px]'
          : 'h-[90px] w-[160px] max-[940px]:h-[68px] max-[940px]:w-[120px]'"
        :aria-label="'打开视频：' + title"
        @click="emit('open', videoId)"
      >
        <VideoCover :id="videoId" :hash="coverHash" :alt="title" :compact="compact" />
      </button>

      <div class="grid min-w-0 flex-1 gap-1.5 self-center max-[560px]:self-start">
        <div class="flex items-start gap-2.5">
          <div class="flex min-w-0 flex-1 flex-wrap items-baseline gap-1.5">
            <strong
              v-if="wholeRowClickable"
              class="text-[14px] leading-[1.45] font-semibold wrap-anywhere text-foreground transition-colors group-hover:text-brand"
            >
              {{ title }}
            </strong>
            <a
              v-else
              href="#"
              class="text-[14px] leading-[1.45] font-semibold wrap-anywhere text-foreground transition-colors hover:text-brand hover:underline"
              @click.prevent="emit('open', videoId)"
            >
              {{ title }}
            </a>
            <span
              v-if="partTitle && partTitle !== title"
              class="text-[13px] text-muted-foreground"
            >
              · {{ partTitle }}
            </span>
          </div>

          <Badge
            v-if="score !== undefined"
            variant="brand"
            class="ml-auto flex-none tabular-nums"
            :title="scoreTitle"
          >
            <Gauge :size="12" />{{ score.toFixed(3) }}
          </Badge>
          <ChevronRight
            v-else-if="wholeRowClickable"
            :size="17"
            class="mt-0.5 flex-none text-muted-foreground transition-[color,transform] duration-150 group-hover:translate-x-0.5 group-hover:text-brand"
          />
        </div>

        <div class="flex flex-wrap items-center gap-x-3 gap-y-1 text-[11.5px] text-muted-foreground">
          <button
            v-if="showCreator && creatorId && creatorId > 0 && creatorName"
            type="button"
            class="inline-flex cursor-pointer items-center gap-1 rounded-[4px] border-0 bg-transparent p-0 text-[11.5px] text-muted-foreground transition-colors outline-none hover:text-brand hover:underline focus-visible:ring-[2px] focus-visible:ring-brand-soft"
            @click.stop="emit('openCreator', creatorId)"
            @keydown.enter.stop.prevent="emit('openCreator', creatorId)"
            @keydown.space.stop.prevent="emit('openCreator', creatorId)"
          >
            <UserRound :size="13" class="flex-none opacity-75" />{{ creatorName }}
          </button>
          <span v-else-if="showCreator && creatorName" class="inline-flex items-center gap-1">
            <UserRound :size="13" class="flex-none opacity-75" />{{ creatorName }}
          </span>
          <span v-if="ingestMode" class="inline-flex items-center gap-1">
            <component :is="ingestModeIcon(ingestMode)" :size="13" class="flex-none opacity-75" />
            {{ ingestModeText(ingestMode) }}
          </span>
          <span
            v-if="durationSec !== undefined && (wholeRowClickable || durationSec > 0)"
            class="inline-flex items-center gap-1 tabular-nums"
          >
            <Clock3 :size="13" class="flex-none opacity-75" />{{ fmtSeconds(durationSec) }}
          </span>
          <span v-if="pubTime" class="inline-flex items-center gap-1">
            <CalendarDays :size="13" class="flex-none opacity-75" />{{ fmtDay(pubTime) }}
          </span>
        </div>

        <slot />
      </div>
    </div>

    <div
      v-if="$slots.footer"
      class="grid gap-2 border-t border-border/70 pt-2.5"
    >
      <slot name="footer" />
    </div>
  </li>
</template>
