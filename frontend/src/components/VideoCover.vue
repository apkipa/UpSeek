<script setup lang="ts">
import { ref, watch } from "vue"
import { api } from "../api"

const props = defineProps<{ id: number; ver?: number | null; alt?: string }>()
const failed = ref(false)

watch(
  () => [props.id, props.ver],
  () => {
    failed.value = false
  },
)
</script>

<template>
  <img
    v-if="!failed"
    class="block h-full w-full bg-[color:var(--cover-bg-2)] object-cover"
    :src="api.cover(id, ver ?? 0)"
    :alt="alt ?? ''"
    loading="lazy"
    @error="failed = true"
  >
  <div
    v-else
    class="grid h-full w-full place-items-center bg-[color:var(--cover-bg-2)] text-xs text-muted-foreground"
    aria-hidden="true"
  >
    无封面
  </div>
</template>
