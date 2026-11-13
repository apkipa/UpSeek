<script setup lang="ts">
import type { HTMLAttributes } from "vue"
import { useVModel } from "@vueuse/core"
import { cn } from "@/lib/utils"

const props = defineProps<{
  class?: HTMLAttributes["class"]
  defaultValue?: string | number
  modelValue?: string | number
}>()

const emits = defineEmits<{
  (e: "update:modelValue", payload: string | number): void
}>()

const modelValue = useVModel(props, "modelValue", emits, {
  defaultValue: props.defaultValue,
})
</script>

<template>
  <textarea
    v-model="modelValue"
    data-slot="textarea"
    :class="cn(
      'placeholder:text-muted-foreground/75 flex min-h-24 w-full rounded-[10px] border border-border bg-input-surface px-3 py-2.5 text-[13px] leading-relaxed text-foreground transition-[border-color,box-shadow,background-color] duration-150 outline-none hover:not-disabled:border-border-strong focus-visible:border-brand/75 focus-visible:bg-secondary focus-visible:ring-[3px] focus-visible:ring-brand-soft aria-invalid:border-destructive aria-invalid:ring-[3px] aria-invalid:ring-destructive/15 disabled:cursor-not-allowed disabled:opacity-50',
      props.class,
    )"
  />
</template>
