<script setup lang="ts">
import type { HTMLAttributes } from 'vue'
import { RefreshCw } from '@lucide/vue'
import { cn } from '@/lib/utils'
import { Button } from './ui/button'

const props = withDefaults(defineProps<{
  spinning?: boolean
  disabled?: boolean
  label?: string
  inline?: boolean
  class?: HTMLAttributes['class']
}>(), {
  spinning: false,
  disabled: false,
  label: '刷新',
  inline: false,
})

const emit = defineEmits<{ click: [event: MouseEvent] }>()
</script>

<template>
  <Button
    type="button"
    :variant="inline ? 'link' : 'outline'"
    :size="inline ? 'inline' : 'icon'"
    :class="cn(inline && 'text-xs', props.class)"
    :disabled="disabled"
    :aria-label="spinning ? '正在刷新' : label"
    :aria-busy="spinning"
    :title="inline ? undefined : '刷新'"
    @click="emit('click', $event)"
  >
    <RefreshCw
      :size="inline ? 12 : 15"
      :class="spinning ? 'animate-[spin_0.6s_linear_infinite] text-brand' : ''"
    />
    <span v-if="inline">刷新</span>
  </Button>
</template>
