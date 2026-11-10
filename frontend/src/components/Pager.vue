<script setup lang="ts">
import { computed } from 'vue'
import { ChevronLeft, ChevronRight } from '@lucide/vue'
import { pagerSlots } from '../pagerSlots'

const props = withDefaults(defineProps<{ page: number; pageCount: number; disabled?: boolean; summary?: string }>(), {
  disabled: false,
  summary: '',
})
const emit = defineEmits<{ change: [page: number] }>()

// First/last page plus the current page and its neighbours; see pagerSlots for
// how the gaps collapse into an ellipsis.
const slots = computed<(number | null)[]>(() => pagerSlots(props.page, props.pageCount))

function go(target: number) {
  if (props.disabled || target === props.page || target < 1 || target > props.pageCount) return
  emit('change', target)
}
</script>

<template>
  <nav class="pager" aria-label="翻页">
    <button type="button" class="step" :disabled="disabled || page <= 1" @click="go(page - 1)">
      <ChevronLeft :size="14" />上一页
    </button>
    <template v-for="(n, i) in slots" :key="i">
      <span v-if="n === null" class="gap">…</span>
      <button
        v-else
        type="button"
        class="num"
        :class="{ active: n === page }"
        :aria-current="n === page ? 'page' : undefined"
        @click="go(n)"
      >
        {{ n }}
      </button>
    </template>
    <button type="button" class="step" :disabled="disabled || page >= pageCount" @click="go(page + 1)">
      下一页<ChevronRight :size="14" />
    </button>
    <span v-if="summary" class="count-pill">{{ summary }}</span>
  </nav>
</template>

<style scoped>
.pager { display: flex; align-items: center; justify-content: center; gap: 6px; flex-wrap: wrap; margin-top: 8px; }
.step { min-width: 94px; }
.num { min-width: 34px; padding: 0 9px; font-variant-numeric: tabular-nums; }
.num.active { border-color: rgba(124, 150, 255, .45); background: var(--accent-soft); color: var(--accent); font-weight: 650; }
.gap { color: var(--muted); padding: 0 2px; }
</style>
