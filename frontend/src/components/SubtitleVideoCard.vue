<script setup lang="ts">
import { computed } from "vue"
import { fmtSeconds, type SubtitleHit, type SubtitleVideo } from "../api"
import { highlightParts, subtitleTrackLabel } from "../videoMeta"
import { Badge } from "./ui/badge"
import VideoCardShell from "./VideoCardShell.vue"
import { AudioLines, Captions, ExternalLink, TextSearch } from "@lucide/vue"

const props = withDefaults(defineProps<{
  video: SubtitleVideo
  showCreator?: boolean
  compact?: boolean
}>(), {
  showCreator: true,
  compact: false,
})

const emit = defineEmits<{
  open: [id: number]
  openCreator: [id: number]
}>()

const renderedHits = computed(() =>
  (props.video.hits ?? []).map((h: SubtitleHit) => ({
    ...h,
    hl: highlightParts(h),
  })),
)

const hasCC = computed(() => renderedHits.value.some((h) => h.track === "cc"))
const hasASR = computed(() => renderedHits.value.some((h) => h.track === "asr"))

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
    :score="video.score"
    :show-creator="showCreator"
    :compact="compact"
    @open="emit('open', $event)"
    @open-creator="emit('openCreator', $event)"
  >
    <div class="flex flex-wrap items-center gap-[5px]">
      <Badge variant="ok" class="px-[7px] py-[2.5px] text-[10.5px] tabular-nums">
        <TextSearch :size="12" />命中 {{ renderedHits.length }} 处台词
      </Badge>
      <Badge v-if="hasCC" class="px-[7px] py-[2.5px] text-[10.5px]">
        <Captions :size="12" />CC
      </Badge>
      <Badge v-if="hasASR" class="px-[7px] py-[2.5px] text-[10.5px]">
        <AudioLines :size="12" />ASR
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
    </template>
  </VideoCardShell>
</template>
