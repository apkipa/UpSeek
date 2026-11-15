<script setup lang="ts">
import { ArrowLeft } from '@lucide/vue'

withDefaults(defineProps<{ label?: string; disabled?: boolean }>(), {
  label: '返回',
  disabled: false,
})
</script>

<template>
  <button
    type="button"
    :disabled="disabled"
    class="group -ml-2 inline-flex h-7 items-center gap-1.5 rounded-[8px] px-2 text-[13px] font-medium text-muted-foreground transition-colors outline-none hover:bg-hover hover:text-foreground focus-visible:ring-[2px] focus-visible:ring-brand-soft disabled:pointer-events-none disabled:opacity-45"
  >
    <ArrowLeft :size="15" class="flex-none transition-transform duration-150 group-hover:-translate-x-0.5" />
    <span>{{ label }}</span>
  </button>
</template>
