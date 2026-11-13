<script setup lang="ts">
import type { HTMLAttributes } from "vue"
import { cn } from "@/lib/utils"

const props = defineProps<{ class?: HTMLAttributes["class"] }>()
</script>

<template>
  <div
    :class="cn(
      'inline-flex items-center gap-[3px] rounded-[10px] border border-border bg-input-surface p-[3px]',
      props.class,
    )"
  >
    <slot />
  </div>
</template>
