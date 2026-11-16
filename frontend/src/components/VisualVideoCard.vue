<script setup lang="ts">
import { fmtSeconds, type VisualVideo } from "../api"
import type { ScoreRange } from "../visualHeatmap"
import { Button } from "./ui/button"
import VideoCardShell from "./VideoCardShell.vue"
import VisualTimelineBar from "./VisualTimelineBar.vue"
import { ExternalLink, List, ScanSearch } from "@lucide/vue"

const props = withDefaults(defineProps<{
  video: VisualVideo
  scoreRange: ScoreRange
  showCreator?: boolean
  compact?: boolean
}>(), {
  showCreator: true,
  compact: false,
})

const emit = defineEmits<{
  open: [id: number]
  openCreator: [id: number]
  openHits: [video: VisualVideo]
}>()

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
    score-title="视频最高命中帧余弦相似度"
    :show-creator="showCreator"
    :compact="compact"
    @open="emit('open', $event)"
    @open-creator="emit('openCreator', $event)"
  >
    <div class="mt-0.5 grid gap-2">
      <VisualTimelineBar
        :video-id="video.video_item_id"
        :sprite-hash="video.sprite_hash"
        :hits="video.hits"
        :duration-sec="video.duration_sec"
        :score-range="scoreRange"
        @jump="jumpTo($event.jumpUrl)"
      />

      <div class="flex flex-wrap items-center justify-between gap-2 text-xs">
        <div class="flex flex-wrap items-center gap-3">
          <a
            v-if="video.hits.length"
            href="#"
            class="inline-flex items-center gap-1 font-medium text-brand tabular-nums hover:underline"
            @click.prevent="jumpTo(video.hits[0].jump_url)"
          >
            <ScanSearch :size="13" />最佳命中 {{ fmtSeconds(video.hits[0].rep_sec) }}
            <ExternalLink v-if="video.hits[0].jump_url" :size="11" class="opacity-75" />
          </a>
          <span class="text-muted-foreground tabular-nums">
            命中 {{ video.hits.length }} 簇
          </span>
        </div>

        <Button
          type="button"
          variant="ghost"
          size="xs"
          class="h-6 px-2 text-xs text-muted-foreground hover:text-foreground"
          @click="emit('openHits', video)"
        >
          <List :size="13" />命中明细 ({{ video.hits.length }})
        </Button>
      </div>
    </div>
  </VideoCardShell>
</template>
