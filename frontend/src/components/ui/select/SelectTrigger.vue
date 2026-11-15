<script setup lang="ts">
import type { SelectTriggerProps } from "reka-ui"
import type { HTMLAttributes } from "vue"
import { ChevronDown } from "@lucide/vue"
import { reactiveOmit } from "@vueuse/core"
import { SelectIcon, SelectTrigger, useForwardProps } from "reka-ui"
import { cn } from "@/lib/utils"

const props = defineProps<SelectTriggerProps & { class?: HTMLAttributes["class"] }>()
const delegatedProps = reactiveOmit(props, "class")
const forwardedProps = useForwardProps(delegatedProps)
</script>

<template>
  <SelectTrigger
    data-slot="select-trigger"
    v-bind="forwardedProps"
    :class="cn(
      'border-border bg-input-surface text-foreground data-[placeholder]:text-muted-foreground/75 hover:not-disabled:border-border-strong focus-visible:border-brand/75 focus-visible:bg-secondary focus-visible:ring-brand-soft aria-invalid:border-destructive aria-invalid:ring-destructive/15 flex h-9 w-full min-w-0 items-center justify-between gap-2 rounded-[9px] border px-3 py-1.5 text-[13px] whitespace-nowrap transition-[border-color,box-shadow,background-color] duration-150 outline-none focus-visible:ring-[3px] aria-invalid:ring-[3px] disabled:pointer-events-none disabled:cursor-not-allowed disabled:opacity-50 [&>span]:min-w-0 [&>span]:truncate',
      props.class,
    )"
  >
    <slot />
    <SelectIcon as-child>
      <ChevronDown class="size-3.5 shrink-0 text-muted-foreground transition-colors" />
    </SelectIcon>
  </SelectTrigger>
</template>
