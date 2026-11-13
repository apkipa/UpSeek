<script setup lang="ts">
import type { HTMLAttributes } from "vue"
import { cn } from "@/lib/utils"

const props = defineProps<{ class?: HTMLAttributes["class"] }>()
</script>

<template>
  <div
    data-slot="skeleton"
    :class="cn(
      'rounded-[12px] border border-border bg-[image:linear-gradient(90deg,var(--skeleton-a),var(--skeleton-b),var(--skeleton-a))] bg-[length:200%_100%] [animation:skeleton-shimmer_1.3s_infinite]',
      props.class,
    )"
  />
</template>
