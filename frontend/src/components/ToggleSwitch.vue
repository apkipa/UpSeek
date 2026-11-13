<script setup lang="ts">
import type { HTMLAttributes } from "vue"
import { cn } from "@/lib/utils"
import { Switch } from "./ui/switch"

const props = defineProps<{
  modelValue: boolean
  disabled?: boolean
  ariaLabel?: string
  ariaControls?: string
  class?: HTMLAttributes["class"]
}>()
const emit = defineEmits<{ "update:modelValue": [value: boolean] }>()
</script>

<template>
  <label
    v-if="$slots.default"
    :class="cn(
      'inline-flex cursor-pointer items-center gap-2.5 text-left leading-[1.45] select-none has-[[data-disabled]]:cursor-not-allowed has-[[data-disabled]]:opacity-45',
      props.class,
    )"
  >
    <Switch
      :model-value="modelValue"
      :disabled="disabled"
      :aria-label="ariaLabel"
      :aria-controls="ariaControls"
      @update:model-value="emit('update:modelValue', Boolean($event))"
    />
    <span class="min-w-0"><slot /></span>
  </label>
  <Switch
    v-else
    :class="props.class"
    :model-value="modelValue"
    :disabled="disabled"
    :aria-label="ariaLabel"
    :aria-controls="ariaControls"
    @update:model-value="emit('update:modelValue', Boolean($event))"
  />
</template>
