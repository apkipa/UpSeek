<script setup lang="ts">
import type { HTMLAttributes } from "vue"
import { ChevronDown } from "@lucide/vue"
import { reactiveOmit, useVModel } from "@vueuse/core"
import { cn } from "@/lib/utils"

defineOptions({ inheritAttrs: false })

const props = defineProps<{
  modelValue?: string | number
  defaultValue?: string | number
  class?: HTMLAttributes["class"]
}>()

const emits = defineEmits<{
  (e: "update:modelValue", payload: string | number): void
}>()

const delegatedAttrs = reactiveOmit(props, "class", "modelValue", "defaultValue")
const modelValue = useVModel(props, "modelValue", emits, {
  defaultValue: props.defaultValue,
})
</script>

<template>
  <div data-slot="native-select-wrapper" :class="cn('group/native-select relative w-full min-w-0 has-[select:disabled]:opacity-50', props.class)">
    <select
      v-bind="{ ...$attrs, ...delegatedAttrs }"
      v-model="modelValue"
      data-slot="native-select"
      class="placeholder:text-muted-foreground h-9 w-full min-w-0 appearance-none rounded-[9px] border border-border bg-input-surface py-1.5 pr-8 pl-3 text-[13px] text-foreground transition-[border-color,box-shadow,background-color] duration-150 outline-none hover:not-disabled:border-border-strong focus-visible:border-brand/75 focus-visible:bg-secondary focus-visible:ring-[3px] focus-visible:ring-brand-soft aria-invalid:border-destructive aria-invalid:ring-[3px] aria-invalid:ring-destructive/15 disabled:pointer-events-none disabled:cursor-not-allowed"
    >
      <slot />
    </select>
    <ChevronDown
      data-slot="native-select-icon"
      aria-hidden="true"
      class="text-muted-foreground pointer-events-none absolute top-1/2 right-2.5 size-3.5 -translate-y-1/2 transition-colors group-hover/native-select:text-foreground"
    />
  </div>
</template>
