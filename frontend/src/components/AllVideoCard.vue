<script setup lang="ts">
import { computed } from "vue"
import { fmtSeconds, type AllVideoItem, type SubtitleHit } from "../api"
import { highlightParts, subtitleTrackLabel, videoBadges } from "../videoMeta"
import { Badge } from "./ui/badge"
import VideoCardShell from "./VideoCardShell.vue"
import { AudioLines, Captions, ExternalLink } from "@lucide/vue"

const props = withDefaults(defineProps<{
  video: AllVideoItem
  score: number
  showCreator?: boolean
  compact?: boolean
}>(), {
  showCreator: true,
  compact: false,
})

const emit = defineEmits<{
  open: [id: number]
  openCreator: [id: number]
  moreSubtitles: [id: number]
}>()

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
</script>

<template>
  <VideoCardShell
    :video-id="video.video_item_id"
    :title="video.title"
    :part-title="video.part_title"
    :cover-hash="video.cover_hash"
    :creator-id="video.creator_id"
    :creator-name="video.creator_name"
    :ingest-mode="video.ingest_mode"
    :duration-sec="video.duration_sec"
    :pub-time="video.pub_time"
    :score="score"
    :show-creator="showCreator"
    :compact="compact"
    @open="emit('open', $event)"
    @open-creator="emit('openCreator', $event)"
  >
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

    <template v-if="renderedHits.length" #footer>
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
          {{ subtitleTrackLabel(h.track, h.spk) }}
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
    </template>
  </VideoCardShell>
</template>
