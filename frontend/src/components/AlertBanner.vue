<script setup lang="ts">
import type { HTMLAttributes } from "vue"
import { cn } from "@/lib/utils"

const props = withDefaults(defineProps<{
  tone?: "err" | "ok" | "warn"
  class?: HTMLAttributes["class"]
}>(), {
  tone: "err",
})
</script>

<template>
  <div
    :role="tone === 'err' ? 'alert' : 'status'"
    :class="cn(
      'flex flex-wrap items-center justify-between gap-2.5 rounded-[10px] border px-3 py-2.5 text-[12.5px] leading-[1.5]',
      tone === 'err' && 'border-err/25 bg-err/8 text-err',
      tone === 'ok' && 'border-ok/25 bg-ok/8 text-ok',
      tone === 'warn' && 'border-warn/25 bg-warn/8 text-warn',
      props.class,
    )"
  >
    <slot />
  </div>
</template>
