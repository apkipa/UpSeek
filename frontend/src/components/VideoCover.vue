<script setup lang="ts">
import { ref, watch } from "vue"
import { Film } from "@lucide/vue"
import { api } from "../api"

const props = withDefaults(defineProps<{
  id: number
  hash?: string | null
  alt?: string
  compact?: boolean
  iconOnly?: boolean
}>(), {
  compact: false,
  iconOnly: false,
})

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
  <span
    v-else
    class="grid h-full w-full place-content-center justify-items-center gap-1.5 bg-[radial-gradient(circle_at_50%_30%,var(--accent-soft),transparent_62%)] text-[10px] tracking-[0.04em] text-muted-foreground"
    aria-hidden="true"
  >
    <Film :size="iconOnly ? 15 : compact ? 20 : 22" />
    <small v-if="!compact && !iconOnly" class="max-[560px]:hidden">封面待生成</small>
  </span>
</template>
