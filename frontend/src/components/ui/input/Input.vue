<script setup lang="ts">
import type { HTMLAttributes } from "vue"
import { ref } from "vue"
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
  defaultValue: props.defaultValue,
})

const el = ref<HTMLInputElement | null>(null)
defineExpose({
  focus: () => el.value?.focus(),
  select: () => el.value?.select(),
  el,
})
</script>

<template>
  <input
    ref="el"
    v-model="modelValue"
    data-slot="input"
    :class="cn(
      'file:text-foreground placeholder:text-muted-foreground/75 selection:bg-primary/30 selection:text-foreground h-9 w-full min-w-0 rounded-[9px] border border-border bg-input-surface px-3 py-1.5 text-[13px] text-foreground transition-[border-color,box-shadow,background-color] duration-150 outline-none hover:not-disabled:border-border-strong file:inline-flex file:h-7 file:border-0 file:bg-transparent file:text-sm file:font-medium disabled:pointer-events-none disabled:cursor-not-allowed disabled:opacity-50',
      'focus-visible:border-brand/75 focus-visible:bg-secondary focus-visible:ring-[3px] focus-visible:ring-brand-soft',
      'aria-invalid:border-destructive aria-invalid:ring-[3px] aria-invalid:ring-destructive/15',
      props.class,
    )"
  >
</template>
