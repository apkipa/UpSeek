<script setup lang="ts">
import { fmtSeconds, type Video } from "../api"
import { fmtDay } from "../dates"
import { ingestModeIcon, ingestModeText, videoBadges } from "../videoMeta"
import { Badge } from "./ui/badge"
import VideoCover from "./VideoCover.vue"
import { CalendarDays, ChevronRight, Clock3, Film, UserRound } from "@lucide/vue"

withDefaults(defineProps<{
  video: Video
  showCreator?: boolean
  compact?: boolean
}>(), {
  showCreator: true,
  compact: false,
})

const emit = defineEmits<{ open: [id: number]; openCreator: [id: number] }>()
</script>

<template>
  <li
    role="button"
    tabindex="0"
    class="group relative flex cursor-pointer items-center gap-3.5 rounded-[12px] border border-border bg-[image:var(--row-bg)] px-3.5 py-2.5 transition-[border-color,transform,box-shadow] duration-150 outline-none hover:-translate-y-px hover:border-brand/50 hover:shadow-[var(--row-shadow),0_0_0_1px_var(--accent-soft)] focus-visible:-translate-y-px focus-visible:border-brand/55 focus-visible:ring-[3px] focus-visible:ring-brand-soft max-[560px]:items-start"
    :class="compact ? 'min-h-24' : 'min-h-[112px]'"
    @click="emit('open', video.id)"
    @keydown.enter.prevent="emit('open', video.id)"
    @keydown.space.prevent="emit('open', video.id)"
  >
    <div
      class="flex-none overflow-hidden rounded-[9px] border border-border bg-[color:var(--cover-bg)] max-[560px]:h-[54px] max-[560px]:w-24"
      :class="compact
        ? 'h-20 w-[142px]'
        : 'h-[93px] w-[166px] max-[940px]:h-[66px] max-[940px]:w-[118px]'"
    >
      <VideoCover v-if="video.cover_hash" :id="video.id" :hash="video.cover_hash" :alt="video.title" />
      <span
        v-else
        class="grid h-full w-full place-content-center justify-items-center gap-1.5 bg-[radial-gradient(circle_at_50%_30%,var(--accent-soft),transparent_62%)] text-[10px] tracking-[0.04em] text-muted-foreground"
      >
        <Film :size="compact ? 20 : 22" />
        <small v-if="!compact" class="max-[560px]:hidden">封面待生成</small>
      </span>
    </div>

    <div class="grid min-w-0 flex-1 gap-1.5">
      <div class="flex items-start gap-2.5">
        <div class="flex min-w-0 flex-1 flex-wrap items-baseline gap-1">
          <strong class="text-[14px] leading-[1.45] font-semibold wrap-anywhere text-foreground">
            {{ video.title }}
          </strong>
          <span
            v-if="video.part_title && video.part_title !== video.title"
            class="text-[13px] text-muted-foreground"
          >
            · {{ video.part_title }}
          </span>
        </div>
        <ChevronRight
          :size="17"
          class="mt-0.5 flex-none text-muted-foreground transition-[color,transform] duration-150 group-hover:translate-x-0.5 group-hover:text-brand"
        />
      </div>

      <div class="flex flex-wrap gap-x-3 gap-y-1 text-[11.5px] text-muted-foreground">
        <button
          v-if="showCreator && video.creator_id > 0"
          type="button"
          class="inline-flex cursor-pointer items-center gap-1 rounded-[4px] border-0 bg-transparent p-0 text-[11.5px] text-muted-foreground transition-colors outline-none hover:text-brand hover:underline focus-visible:ring-[2px] focus-visible:ring-brand-soft"
          @click.stop="emit('openCreator', video.creator_id)"
          @keydown.enter.stop.prevent="emit('openCreator', video.creator_id)"
          @keydown.space.stop.prevent="emit('openCreator', video.creator_id)"
        >
          <UserRound :size="13" class="flex-none opacity-75" />{{ video.creator_name }}
        </button>
        <span v-else-if="showCreator" class="inline-flex items-center gap-1">
          <UserRound :size="13" class="flex-none opacity-75" />{{ video.creator_name }}
        </span>
        <span class="inline-flex items-center gap-1">
          <component :is="ingestModeIcon(video.ingest_mode)" :size="13" class="flex-none opacity-75" />
          {{ ingestModeText(video.ingest_mode) }}
        </span>
        <span class="inline-flex items-center gap-1">
          <Clock3 :size="13" class="flex-none opacity-75" />{{ fmtSeconds(video.duration_sec) }}
        </span>
        <span v-if="video.pub_time" class="inline-flex items-center gap-1">
          <CalendarDays :size="13" class="flex-none opacity-75" />{{ fmtDay(video.pub_time) }}
        </span>
      </div>

      <div class="flex flex-wrap gap-[5px]">
        <Badge
          v-for="b in videoBadges(video)"
          :key="b.text"
          :variant="b.cls || 'default'"
          class="px-[7px] py-[2.5px] text-[10.5px]"
        >
          <component :is="b.icon" :size="12" />{{ b.text }}
        </Badge>
      </div>
    </div>
  </li>
</template>
