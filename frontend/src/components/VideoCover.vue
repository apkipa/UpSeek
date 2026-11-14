<script setup lang="ts">
import { ref, watch } from "vue"
import { api } from "../api"

const props = defineProps<{ id: number; hash?: string | null; alt?: string }>()
const emit = defineEmits<{ error: [] }>()
const failed = ref(false)

watch(
  () => [props.id, props.hash],
  () => {
    failed.value = false
  },
)

function onError() {
  failed.value = true
  emit("error")
}
</script>

<template>
  <img
    v-if="hash && !failed"
    class="block h-full w-full bg-[color:var(--cover-bg-2)] object-cover"
    :src="api.cover(id, hash)"
    :alt="alt ?? ''"
    loading="lazy"
    @error="onError"
  >
  <div
    v-else
    class="grid h-full w-full place-items-center bg-[color:var(--cover-bg-2)] text-xs text-muted-foreground"
    aria-hidden="true"
  >
    无封面
  </div>
</template>
