<script setup lang="ts">
import { computed, ref, watch } from "vue"
import CreatorFilterList from "./CreatorFilterList.vue"
import SideDrawer from "./SideDrawer.vue"
import { Input } from "./ui/input"
import { NativeSelect } from "./ui/native-select"
import { CalendarDays, UserRound } from "@lucide/vue"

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
  draft.value = { creatorId: null, platform: "", track: "", videoId: "", fromDate: "", toDate: "" }
}

function apply() {
  emit("apply", { ...draft.value })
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
    <div class="grid gap-1.5">
      <span class="flex items-center gap-1.5 text-[11px] tracking-[0.06em] text-muted-foreground uppercase">
        <UserRound :size="13" />创作者
      </span>
      <CreatorFilterList v-model="draft.creatorId" @open-creator="emit('openCreator', $event)" />
    </div>

    <div class="grid gap-2.5 max-[560px]:grid-cols-1" :class="trackVisible ? 'grid-cols-2' : 'grid-cols-1'">
      <label class="grid gap-1.5">
        <span class="text-[11px] tracking-[0.06em] text-muted-foreground uppercase">平台</span>
        <NativeSelect v-model="draft.platform">
          <option value="">全部站点</option>
          <option v-for="p in platforms" :key="p" :value="p">{{ p }}</option>
        </NativeSelect>
      </label>
      <label v-if="trackVisible" class="grid gap-1.5">
        <span class="text-[11px] tracking-[0.06em] text-muted-foreground uppercase">字幕轨</span>
        <NativeSelect v-model="draft.track">
          <option value="">全部字幕轨</option>
          <option value="cc">仅 CC</option>
          <option value="asr">仅 ASR</option>
        </NativeSelect>
      </label>
    </div>

    <label class="grid gap-1.5">
      <span class="text-[11px] tracking-[0.06em] text-muted-foreground uppercase">视频 ID</span>
      <Input v-model="draft.videoId" type="number" min="1" step="1" inputmode="numeric" placeholder="只在这个视频里检索" />
    </label>

    <div class="grid gap-1.5">
      <span class="flex items-center gap-1.5 text-[11px] tracking-[0.06em] text-muted-foreground uppercase">
        <CalendarDays :size="13" />发布时间
      </span>
      <div class="grid grid-cols-[minmax(0,1fr)_auto_minmax(0,1fr)] items-center gap-2">
        <Input v-model="draft.fromDate" type="date" aria-label="起始日期" title="起始日期" />
        <span class="text-xs text-muted-foreground">—</span>
        <Input v-model="draft.toDate" type="date" aria-label="结束日期" title="结束日期" />
      </div>
    </div>
  </SideDrawer>
</template>
