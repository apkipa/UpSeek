<script setup lang="ts">
import type { HTMLAttributes } from 'vue'
import { cn } from '@/lib/utils'

const props = withDefaults(defineProps<{
  active?: boolean
  size?: 'default' | 'sm'
  disabled?: boolean
  class?: HTMLAttributes['class']
}>(), {
  active: false,
  size: 'default',
  disabled: false,
})

const emit = defineEmits<{ click: [event: MouseEvent] }>()
</script>

<template>
  <button
    type="button"
    :disabled="disabled"
    :aria-pressed="active"
    :class="cn(
      'inline-flex cursor-pointer items-center justify-center gap-1.5 rounded-[6px] border font-medium transition-colors outline-none focus-visible:ring-[2px] focus-visible:ring-brand-soft disabled:pointer-events-none disabled:opacity-45',
      size === 'sm' ? 'h-7 px-2.5 text-xs' : 'h-7 px-3 text-[12.5px]',
      active
        ? 'border-brand/35 bg-brand-soft text-foreground shadow-2xs [&_svg]:text-brand'
        : 'border-transparent bg-transparent text-muted-foreground hover:bg-hover hover:text-foreground',
      props.class,
    )"
    @click="emit('click', $event)"
  >
    <slot />
  </button>
</template>
