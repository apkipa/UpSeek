<script setup lang="ts">
import type { HTMLAttributes } from "vue"
import { cn } from "@/lib/utils"

const props = defineProps<{
  title: string
  description?: string
  class?: HTMLAttributes["class"]
}>()
</script>

<template>
  <div
    :class="cn(
      'grid justify-items-center gap-2.5 rounded-[14px] border border-dashed border-border bg-surface-empty px-5 py-11 text-center text-muted-foreground',
      props.class,
    )"
  >
    <div v-if="$slots.icon" class="text-muted-foreground/75 [&_svg]:size-7">
      <slot name="icon" />
    </div>
    <strong class="text-[14px] font-semibold text-foreground">{{ title }}</strong>
    <p v-if="description" class="m-0 max-w-[460px] text-[13px] leading-[1.6]">{{ description }}</p>
    <slot />
  </div>
</template>
