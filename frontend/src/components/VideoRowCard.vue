<script setup lang="ts">
import type { Video } from "../api"
import { videoBadges } from "../videoMeta"
import { Badge } from "./ui/badge"
import VideoCardShell from "./VideoCardShell.vue"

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
  <VideoCardShell
    :video-id="video.id"
    :title="video.title"
    :part-title="video.part_title"
    :cover-hash="video.cover_hash"
    :creator-id="video.creator_id"
    :creator-name="video.creator_name"
    :ingest-mode="video.ingest_mode"
    :duration-sec="video.duration_sec"
    :pub-time="video.pub_time"
    :show-creator="showCreator"
    :compact="compact"
    whole-row-clickable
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
  </VideoCardShell>
</template>
