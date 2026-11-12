<script setup lang="ts">
import type { HTMLAttributes } from "vue"
import { useVModel } from "@vueuse/core"
import { cn } from "@/lib/utils"

const props = defineProps<{
  defaultValue?: string | number
  modelValue?: string | number
  class?: HTMLAttributes["class"]
}>()

const emits = defineEmits<{
  (e: "update:modelValue", payload: string | number): void
}>()

const modelValue = useVModel(props, "modelValue", emits, {
  passive: true,
  defaultValue: props.defaultValue,
})
</script>

<template>
  <input
    v-model="modelValue"
    data-slot="input"
    :class="cn(
      'file:text-foreground placeholder:text-muted-foreground/75 selection:bg-primary/30 selection:text-foreground h-9 w-full min-w-0 rounded-[9px] border border-border bg-[color:var(--input-bg)] px-3 py-1.5 text-[13.5px] text-foreground transition-[border-color,box-shadow,background-color] duration-150 outline-none hover:not-disabled:border-[color:var(--line-strong)] file:inline-flex file:h-7 file:border-0 file:bg-transparent file:text-sm file:font-medium disabled:pointer-events-none disabled:cursor-not-allowed disabled:opacity-50',
      'focus-visible:border-[color:rgba(124,150,255,.72)] focus-visible:bg-[color:var(--panel-2)] focus-visible:ring-[3px] focus-visible:ring-[color:var(--accent-soft)]',
      'aria-invalid:border-destructive aria-invalid:ring-[3px] aria-invalid:ring-destructive/15',
      props.class,
    )"
  >
</template>
