<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import CreatorFilterList from './CreatorFilterList.vue'
import SideDrawer from './SideDrawer.vue'
import { CalendarDays, UserRound } from '@lucide/vue'

export interface SearchFilterState {
  creatorId: number | null
  platform: string
  track: string
  videoId: string
  fromDate: string
  toDate: string
}

const props = defineProps<{ open: boolean; state: SearchFilterState; platforms: string[]; trackVisible: boolean }>()
const emit = defineEmits<{ close: []; apply: [state: SearchFilterState]; openCreator: [id: number] }>()

const draft = ref<SearchFilterState>({ ...props.state })

const activeCount = computed(() => {
  const d = draft.value
  return (
    (d.creatorId ? 1 : 0) + (d.platform ? 1 : 0) + (d.track ? 1 : 0) +
    (d.videoId.trim() ? 1 : 0) + (d.fromDate ? 1 : 0) + (d.toDate ? 1 : 0)
  )
})

watch(
  () => props.open,
  (open) => {
    if (open) draft.value = { ...props.state }
  },
  { immediate: true },
)

function reset() {
  draft.value = { creatorId: null, platform: '', track: '', videoId: '', fromDate: '', toDate: '' }
}

function apply() {
  emit('apply', { ...draft.value })
}
</script>

<template>
  <SideDrawer
    :open="open"
    title="筛选检索"
    subtitle="创作者、站点与时间范围"
    :active-count="activeCount"
    @close="emit('close')"
    @reset="reset"
    @apply="apply"
  >
    <div class="field">
      <span class="label"><UserRound :size="13" />创作者</span>
      <CreatorFilterList v-model="draft.creatorId" @open-creator="emit('openCreator', $event)" />
    </div>

    <div class="row" :class="{ single: !trackVisible }">
      <label class="field">
        <span class="label">平台</span>
        <select v-model="draft.platform">
          <option value="">全部站点</option>
          <option v-for="p in platforms" :key="p" :value="p">{{ p }}</option>
        </select>
      </label>
      <label v-if="trackVisible" class="field">
        <span class="label">字幕轨</span>
        <select v-model="draft.track">
          <option value="">全部字幕轨</option>
          <option value="cc">仅 CC</option>
          <option value="asr">仅 ASR</option>
        </select>
      </label>
    </div>

    <label class="field">
      <span class="label">视频 ID</span>
      <input v-model="draft.videoId" type="number" min="1" step="1" inputmode="numeric" placeholder="只在这个视频里检索" />
    </label>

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
.row { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 10px; }
.row.single { grid-template-columns: minmax(0, 1fr); }
.range { display: grid; grid-template-columns: minmax(0, 1fr) auto minmax(0, 1fr); align-items: center; gap: 8px; }
.dash { color: var(--muted); font-size: 12px; }
@media (max-width: 560px) {
  .row { grid-template-columns: 1fr; }
}
</style>
