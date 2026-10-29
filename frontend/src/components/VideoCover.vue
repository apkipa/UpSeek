<script setup lang="ts">
import { ref, watch } from 'vue'
import { api } from '../api'

const props = defineProps<{ id: number; ver?: number | null; alt?: string }>()
const failed = ref(false)

// A redo replaces the cover object behind the same video id; resetting on the
// media version keeps a previously broken thumbnail from staying broken.
watch(
  () => [props.id, props.ver],
  () => {
    failed.value = false
  },
)
</script>

<template>
  <img v-if="!failed" class="video-cover" :src="api.cover(id, ver ?? 0)" :alt="alt ?? ''" loading="lazy" @error="failed = true" />
  <div v-else class="video-cover placeholder" aria-hidden="true">无封面</div>
</template>

<style scoped>
.video-cover { display: block; width: 100%; height: 100%; object-fit: cover; background: var(--cover-bg-2); }
.placeholder { display: grid; place-items: center; color: var(--muted); font-size: 12px; }
</style>