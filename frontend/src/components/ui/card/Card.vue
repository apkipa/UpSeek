<script setup lang="ts">
import type { HTMLAttributes } from "vue"
import { cn } from "@/lib/utils"

const props = withDefaults(defineProps<{
  as?: string
  class?: HTMLAttributes["class"]
}>(), {
  as: "section",
})
</script>

<template>
  <component
    :is="as"
    data-slot="card"
    :class="cn('rounded-[14px] border border-border bg-card bg-[image:var(--card-bg)] p-[18px] text-card-foreground shadow-[var(--shadow)]', props.class)"
  >
    <slot />
  </component>
</template>
