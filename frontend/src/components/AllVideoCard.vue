<script setup lang="ts">
import { computed, ref, watch } from "vue"
import { fmtSeconds, type AllVideoItem, type SubtitleHit } from "../api"
import { fmtDay } from "../dates"
import { highlightParts, ingestModeIcon, ingestModeText } from "../videoMeta"
import { Badge } from "./ui/badge"
import { Card } from "./ui/card"
import VideoCover from "./VideoCover.vue"
import {
  AudioLines,
  CalendarDays,
  Captions,
  Clock3,
  ExternalLink,
  Film,
  Gauge,
  UserRound,
} from "@lucide/vue"

const props = withDefaults(defineProps<{
  video: AllVideoItem
  score: number
  showCreator?: boolean
}>(), {
  showCreator: true,
})

const emit = defineEmits<{
  open: [id: number]
  openCreator: [id: number]
  moreSubtitles: [id: number]
}>()

const coverFailed = ref(false)
watch(
  () => props.video.cover_hash,
  () => {
    coverFailed.value = false
  },
)

const renderedHits = computed(() =>
  (props.video.hits ?? []).map((h: SubtitleHit) => ({
    ...h,
    hl: highlightParts(h),
  })),
)

const extraHits = computed(() => Math.max(0, props.video.hit_count - renderedHits.value.length))

function jumpTo(url: string | undefined) {
  if (url) {
    window.open(url, "_blank", "noopener,noreferrer")
    return
  }
  emit("open", props.video.video_item_id)
}

function trackLabel(t: string, spk?: string): string {
  const name = t === "asr" ? "ASR" : "CC"
  return spk ? name + " · " + spk : name
}
</script>

<template>
  <Card as="li" class="grid gap-3 px-4 py-3.5">
    <div class="flex items-start gap-3.5 max-[560px]:flex-col">
      <button
        type="button"
        class="h-[72px] w-[128px] flex-none cursor-pointer overflow-hidden rounded-[8px] border border-border bg-[color:var(--cover-bg)] p-0 transition-opacity hover:opacity-90 focus-visible:ring-[2px] focus-visible:ring-brand-soft outline-none max-[560px]:h-[90px] max-[560px]:w-full"
        :aria-label="'打开视频：' + video.title"
        @click="emit('open', video.video_item_id)"
      >
        <VideoCover
          v-if="video.cover_hash && !coverFailed"
          :id="video.video_item_id"
          :hash="video.cover_hash"
          :alt="video.title"
          @error="coverFailed = true"
        />
        <span
          v-else
          class="grid h-full w-full place-content-center justify-items-center gap-1 bg-[radial-gradient(circle_at_50%_30%,var(--accent-soft),transparent_62%)] text-[10px] text-muted-foreground"
        >
          <Film :size="18" />
        </span>
      </button>

      <div class="grid min-w-0 flex-1 gap-1.5">
        <div class="flex flex-wrap items-start gap-2">
          <div class="flex min-w-0 flex-1 flex-wrap items-baseline gap-1.5">
            <a
              href="#"
              class="text-[14.5px] leading-[1.4] font-semibold wrap-anywhere text-foreground hover:text-brand hover:underline"
              @click.prevent="emit('open', video.video_item_id)"
            >
              {{ video.title }}
            </a>
            <span
              v-if="video.part_title && video.part_title !== video.title"
              class="text-[13px] text-muted-foreground"
            >
              · {{ video.part_title }}
            </span>
          </div>
          <Badge variant="brand" class="ml-auto flex-none tabular-nums">
            <Gauge :size="12" />{{ score.toFixed(3) }}
          </Badge>
        </div>

        <div class="flex flex-wrap items-center gap-x-3 gap-y-1 text-xs text-muted-foreground">
          <button
            v-if="showCreator && video.creator_id > 0 && video.creator_name"
            type="button"
            class="inline-flex cursor-pointer items-center gap-1 rounded-[4px] border-0 bg-transparent p-0 text-xs text-muted-foreground transition-colors outline-none hover:text-brand hover:underline focus-visible:ring-[2px] focus-visible:ring-brand-soft"
            @click="emit('openCreator', video.creator_id)"
          >
            <UserRound :size="12" class="opacity-75" />{{ video.creator_name }}
          </button>
          <span v-else-if="showCreator && video.creator_name" class="inline-flex items-center gap-1">
            <UserRound :size="12" class="opacity-75" />{{ video.creator_name }}
          </span>
          <span class="inline-flex items-center gap-1">
            <component :is="ingestModeIcon(video.ingest_mode)" :size="12" class="opacity-75" />
            {{ ingestModeText(video.ingest_mode) }}
          </span>
          <span v-if="video.duration_sec" class="inline-flex items-center gap-1 tabular-nums">
            <Clock3 :size="12" class="opacity-75" />{{ fmtSeconds(video.duration_sec) }}
          </span>
          <span v-if="video.pub_time" class="inline-flex items-center gap-1">
            <CalendarDays :size="12" class="opacity-75" />{{ fmtDay(video.pub_time) }}
          </span>
        </div>
      </div>
    </div>

    <div
      v-if="renderedHits.length"
      class="grid gap-2 border-t border-border/70 pt-2.5"
    >
      <div
        v-for="(h, idx) in renderedHits"
        :key="idx"
        class="flex flex-wrap items-baseline gap-2 text-[13px] leading-[1.6]"
      >
        <a
          href="#"
          class="inline-flex flex-none items-center gap-1 text-xs font-medium text-brand tabular-nums hover:underline"
          @click.prevent="jumpTo(h.jump_url)"
        >
          {{ fmtSeconds(h.start_sec) }} - {{ fmtSeconds(h.end_sec) }}
          <ExternalLink v-if="h.jump_url" :size="10" class="opacity-75" />
        </a>
        <Badge class="flex-none text-[10px]">
          <AudioLines v-if="h.track === 'asr'" :size="11" />
          <Captions v-else :size="11" />
          {{ trackLabel(h.track, h.spk) }}
        </Badge>
        <span class="min-w-[180px] flex-1 text-foreground-soft">
          {{ h.hl.before }}<mark class="rounded-[2px] bg-brand/30 px-0.5 text-inherit">{{ h.hl.mark }}</mark>{{ h.hl.after }}
        </span>
      </div>

      <div v-if="extraHits > 0" class="flex items-center justify-end">
        <button
          type="button"
          class="cursor-pointer border-0 bg-transparent p-0 text-xs text-brand hover:underline"
          @click="emit('moreSubtitles', video.video_item_id)"
        >
          共命中 {{ video.hit_count }} 处台词，查看全部 →
        </button>
      </div>
    </div>
  </Card>
</template>
