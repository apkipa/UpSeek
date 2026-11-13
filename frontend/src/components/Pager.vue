<script setup lang="ts">
import { computed } from "vue"
import { ChevronLeft, ChevronRight } from "@lucide/vue"
import { pagerSlots } from "../pagerSlots"
import { Button } from "./ui/button"

const props = withDefaults(defineProps<{ page: number; pageCount: number; disabled?: boolean; summary?: string }>(), {
  disabled: false,
  summary: "",
})
const emit = defineEmits<{ change: [page: number] }>()

const slots = computed<(number | null)[]>(() => pagerSlots(props.page, props.pageCount))

function go(target: number) {
  if (props.disabled || target === props.page || target < 1 || target > props.pageCount) return
  emit("change", target)
}
</script>

<template>
  <nav class="mt-2 flex flex-wrap items-center justify-center gap-1.5" aria-label="翻页">
    <Button type="button" variant="outline" class="min-w-[92px]" :disabled="disabled || page <= 1" @click="go(page - 1)">
      <ChevronLeft :size="14" />上一页
    </Button>
    <template v-for="(n, i) in slots" :key="i">
      <span v-if="n === null" class="px-0.5 text-muted-foreground">…</span>
      <Button
        v-else
        type="button"
        variant="outline"
        class="min-w-[34px] px-2.5 tabular-nums"
        :class="n === page ? 'border-brand/45 bg-brand-soft bg-none font-semibold text-brand hover:border-brand/55 hover:bg-brand-soft hover:text-brand' : ''"
        :aria-current="n === page ? 'page' : undefined"
        :disabled="disabled"
        @click="go(n)"
      >
        {{ n }}
      </Button>
    </template>
    <Button type="button" variant="outline" class="min-w-[92px]" :disabled="disabled || page >= pageCount" @click="go(page + 1)">
      下一页<ChevronRight :size="14" />
    </Button>
    <span
      v-if="summary"
      class="inline-flex h-7 items-center gap-1.5 rounded-full border border-border bg-card px-2.5 text-xs text-muted-foreground tabular-nums"
    >
      {{ summary }}
    </span>
  </nav>
</template>
