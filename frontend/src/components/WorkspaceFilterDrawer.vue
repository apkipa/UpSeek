<script setup lang="ts">
import { computed, ref, watch } from "vue"
import CreatorFilterList from "./CreatorFilterList.vue"
import SideDrawer from "./SideDrawer.vue"
import { Input } from "./ui/input"
import { NativeSelect } from "./ui/native-select"
import { CalendarDays, UserRound } from "@lucide/vue"

export type WorkspaceMode = "videos" | "subtitle" | "visual"

export interface WorkspaceFilterState {
  creatorId: number | null
  platform: string
  status: string
  sort: string
  track: string
  fromDate: string
  toDate: string
}

const props = defineProps<{
  open: boolean
  mode: WorkspaceMode
  state: WorkspaceFilterState
  platforms: string[]
}>()

const emit = defineEmits<{
  close: []
  apply: [state: WorkspaceFilterState]
  openCreator: [id: number]
}>()

const draft = ref<WorkspaceFilterState>({
  creatorId: null,
  platform: "",
  status: "",
  sort: "newest",
  track: "",
  fromDate: "",
  toDate: "",
})

const activeCount = computed(() => {
  const d = draft.value
  let count =
    (d.creatorId ? 1 : 0) +
    (d.platform ? 1 : 0) +
    (d.fromDate ? 1 : 0) +
    (d.toDate ? 1 : 0)
  if (props.mode === "videos") {
    count += (d.status ? 1 : 0) + (d.sort !== "newest" ? 1 : 0)
  } else if (props.mode === "subtitle") {
    count += d.track ? 1 : 0
  }
  return count
})

const subtitleText = computed(() => {
  if (props.mode === "videos") return "创作者、平台、状态与排序"
  if (props.mode === "subtitle") return "创作者、平台、字幕轨与发布时间"
  return "创作者、平台与发布时间"
})

watch(
  () => props.open,
  (open) => {
    if (!open) return
    draft.value = { ...props.state }
  },
  { immediate: true },
)

function reset() {
  draft.value = {
    creatorId: null,
    platform: "",
    status: "",
    sort: "newest",
    track: "",
    fromDate: "",
    toDate: "",
  }
}

function apply() {
  emit("apply", { ...draft.value })
}
</script>

<template>
  <SideDrawer
    :open="open"
    title="筛选条件"
    :subtitle="subtitleText"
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

    <div
      class="grid gap-2.5 max-[560px]:grid-cols-1"
      :class="mode === 'videos' ? 'grid-cols-3' : mode === 'subtitle' ? 'grid-cols-2' : 'grid-cols-1'"
    >
      <label class="grid gap-1.5">
        <span class="text-[11px] tracking-[0.06em] text-muted-foreground uppercase">平台</span>
        <NativeSelect v-model="draft.platform">
          <option value="">全部平台</option>
          <option v-for="p in platforms" :key="p" :value="p">{{ p }}</option>
        </NativeSelect>
      </label>

      <template v-if="mode === 'videos'">
        <label class="grid gap-1.5">
          <span class="text-[11px] tracking-[0.06em] text-muted-foreground uppercase">状态</span>
          <NativeSelect v-model="draft.status">
            <option value="">全部状态</option>
            <option value="ready">已就绪</option>
            <option value="processing">处理中</option>
            <option value="failed">有失败</option>
            <option value="cancelled">已取消</option>
          </NativeSelect>
        </label>
        <label class="grid gap-1.5">
          <span class="text-[11px] tracking-[0.06em] text-muted-foreground uppercase">排序</span>
          <NativeSelect v-model="draft.sort">
            <option value="newest">最新归档</option>
            <option value="published">最新发布</option>
            <option value="oldest">最早归档</option>
            <option value="updated">最近更新</option>
            <option value="title">标题</option>
          </NativeSelect>
        </label>
      </template>

      <label v-else-if="mode === 'subtitle'" class="grid gap-1.5">
        <span class="text-[11px] tracking-[0.06em] text-muted-foreground uppercase">字幕轨</span>
        <NativeSelect v-model="draft.track">
          <option value="">全部字幕轨</option>
          <option value="cc">仅 CC</option>
          <option value="asr">仅 ASR</option>
        </NativeSelect>
      </label>
    </div>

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
