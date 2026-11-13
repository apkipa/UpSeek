<script setup lang="ts">
import { computed, nextTick, ref, watch } from "vue"
import CreatorFilterList from "./CreatorFilterList.vue"
import SideDrawer from "./SideDrawer.vue"
import { Input } from "./ui/input"
import { NativeSelect } from "./ui/native-select"
import { CalendarDays, Search, UserRound } from "@lucide/vue"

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

const draft = ref<FilterState>({ creatorId: null, q: "", status: "", platform: "", sort: "newest", fromDate: "", toDate: "" })
const keyword = ref<InstanceType<typeof Input> | null>(null)

const activeCount = computed(() => {
  const d = draft.value
  return (
    (d.creatorId ? 1 : 0) + (d.q.trim() ? 1 : 0) + (d.status ? 1 : 0) + (d.platform ? 1 : 0) +
    (d.sort !== "newest" ? 1 : 0) + (d.fromDate ? 1 : 0) + (d.toDate ? 1 : 0)
  )
})

watch(
  () => props.open,
  (open) => {
    if (!open) return
    draft.value = { ...props.state }
    void nextTick(() => keyword.value?.focus())
  },
  { immediate: true },
)

function reset() {
  draft.value = { creatorId: null, q: "", status: "", platform: "", sort: "newest", fromDate: "", toDate: "" }
}

function apply() {
  emit("apply", { ...draft.value })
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
    <label class="grid gap-1.5">
      <span class="flex items-center gap-1.5 text-[11px] tracking-[0.06em] text-muted-foreground uppercase">
        <Search :size="13" />关键词
      </span>
      <Input
        ref="keyword"
        v-model="draft.q"
        type="search"
        placeholder="标题、分 P、标签"
        @keydown.enter.prevent="apply"
      />
    </label>

    <div class="grid gap-1.5">
      <span class="flex items-center gap-1.5 text-[11px] tracking-[0.06em] text-muted-foreground uppercase">
        <UserRound :size="13" />创作者
      </span>
      <CreatorFilterList v-model="draft.creatorId" :q="draft.q" @open-creator="emit('openCreator', $event)" />
    </div>

    <div class="grid grid-cols-3 gap-2.5 max-[560px]:grid-cols-1">
      <label class="grid gap-1.5">
        <span class="text-[11px] tracking-[0.06em] text-muted-foreground uppercase">平台</span>
        <NativeSelect v-model="draft.platform">
          <option value="">全部平台</option>
          <option v-for="p in platforms" :key="p" :value="p">{{ p }}</option>
        </NativeSelect>
      </label>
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
          <option value="oldest">最早归档</option>
          <option value="updated">最近更新</option>
          <option value="title">标题</option>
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
