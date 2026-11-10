<script setup lang="ts">
import { computed, nextTick, ref, watch } from 'vue'
import CreatorFilterList from './CreatorFilterList.vue'
import SideDrawer from './SideDrawer.vue'
import { CalendarDays, Search, UserRound } from '@lucide/vue'

export interface FilterState {
  creatorId: number | null
  q: string
  status: string
  platform: string
  sort: string
  fromDate: string
  toDate: string
}

const props = defineProps<{ open: boolean; state: FilterState; platforms: string[] }>()
const emit = defineEmits<{ close: []; apply: [state: FilterState]; openCreator: [id: number] }>()

const draft = ref<FilterState>({ creatorId: null, q: '', status: '', platform: '', sort: 'newest', fromDate: '', toDate: '' })
const keyword = ref<HTMLInputElement | null>(null)

const activeCount = computed(() => {
  const d = draft.value
  return (
    (d.creatorId ? 1 : 0) + (d.q.trim() ? 1 : 0) + (d.status ? 1 : 0) + (d.platform ? 1 : 0) +
    (d.sort !== 'newest' ? 1 : 0) + (d.fromDate ? 1 : 0) + (d.toDate ? 1 : 0)
  )
})

watch(
  () => props.open,
  (open) => {
    if (!open) return
    draft.value = { ...props.state }
    // Escape and the first keystroke land in the keyword box without a click.
    void nextTick(() => keyword.value?.focus())
  },
  { immediate: true },
)

function reset() {
  draft.value = { creatorId: null, q: '', status: '', platform: '', sort: 'newest', fromDate: '', toDate: '' }
}

function apply() {
  emit('apply', { ...draft.value })
}
</script>

<template>
  <SideDrawer
    :open="open"
    title="筛选归档"
    subtitle="创作者、状态与排序"
    :active-count="activeCount"
    @close="emit('close')"
    @reset="reset"
    @apply="apply"
  >
    <label class="field">
      <span class="label"><Search :size="13" />关键词</span>
      <input
        ref="keyword"
        v-model="draft.q"
        type="search"
        placeholder="标题、分 P、标签"
        @keydown.enter.prevent="apply"
      />
    </label>

    <div class="field">
      <span class="label"><UserRound :size="13" />创作者</span>
      <CreatorFilterList v-model="draft.creatorId" :q="draft.q" @open-creator="emit('openCreator', $event)" />
    </div>

    <div class="row">
      <label class="field">
        <span class="label">平台</span>
        <select v-model="draft.platform">
          <option value="">全部平台</option>
          <option v-for="p in platforms" :key="p" :value="p">{{ p }}</option>
        </select>
      </label>
      <label class="field">
        <span class="label">状态</span>
        <select v-model="draft.status">
          <option value="">全部状态</option>
          <option value="ready">已就绪</option>
          <option value="processing">处理中</option>
          <option value="failed">有失败</option>
          <option value="cancelled">已取消</option>
        </select>
      </label>
      <label class="field">
        <span class="label">排序</span>
        <select v-model="draft.sort">
          <option value="newest">最新归档</option>
          <option value="oldest">最早归档</option>
          <option value="updated">最近更新</option>
          <option value="title">标题</option>
        </select>
      </label>
    </div>

    <div class="field">
      <span class="label"><CalendarDays :size="13" />发布时间</span>
      <div class="range">
        <input v-model="draft.fromDate" type="date" aria-label="起始日期" title="起始日期" />
        <span class="dash">—</span>
        <input v-model="draft.toDate" type="date" aria-label="结束日期" title="结束日期" />
      </div>
    </div>
  </SideDrawer>
</template>

<style scoped>
.field { display: grid; gap: 6px; }
.label { display: flex; align-items: center; gap: 6px; font-size: 11px; letter-spacing: .06em; text-transform: uppercase; color: var(--muted); }
.row { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 10px; }
.range { display: grid; grid-template-columns: minmax(0, 1fr) auto minmax(0, 1fr); align-items: center; gap: 8px; }
.dash { color: var(--muted); font-size: 12px; }
@media (max-width: 560px) {
  .row { grid-template-columns: 1fr; }
}
</style>
