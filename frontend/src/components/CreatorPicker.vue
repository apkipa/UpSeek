<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from "vue"
import { api, type Creator } from "../api"
import { friendlyError } from "../errors"
import { Button } from "./ui/button"
import { Input } from "./ui/input"
import { NativeSelect } from "./ui/native-select"
import { Search as SearchIcon, X } from "@lucide/vue"

const props = defineProps<{
  modelValue: number
  label?: string
  allowAll?: boolean
  createLabel?: string
  disabled?: boolean
  autoSelectFirst?: boolean
  placeholder?: string
}>()
const emit = defineEmits<{ "update:modelValue": [value: number] }>()

const PAGE_SIZE = 20
const items = ref<Creator[]>([])
const total = ref(0)
const nextPage = ref(2)
const q = ref("")
const loading = ref(true)
const loadingMore = ref(false)
const failedMore = ref(false)
const error = ref("")
const selected = ref<Creator | null>(null)
let seq = 0
let timer: number | undefined
let autoPicked = false

const extraSelected = computed(() =>
  props.modelValue > 0 &&
  selected.value &&
  selected.value.id === props.modelValue &&
  !items.value.some((c) => c.id === props.modelValue)
    ? selected.value
    : null,
)
const searchVisible = computed(() => q.value !== "" || total.value > PAGE_SIZE)
const moreLabel = computed(() =>
  loadingMore.value
    ? "加载中…"
    : "加载更多（剩余 " + Math.max(0, total.value - items.value.length) + "）",
)

async function ensureSelected(id: number) {
  if (id <= 0) return
  const hit = items.value.find((c) => c.id === id)
  if (hit) {
    selected.value = hit
    return
  }
  if (selected.value?.id === id) return
  try {
    const profile = await api.creator(id)
    if (props.modelValue === id) selected.value = profile
  } catch {
    // Best-effort hydrate for deep-linked or paginated creator IDs.
  }
}

async function load(reset = true) {
  const cur = ++seq
  const page = reset ? 1 : nextPage.value
  if (reset) {
    loading.value = true
    failedMore.value = false
  } else {
    loadingMore.value = true
  }
  error.value = ""
  try {
    const res = await api.creators({ page, size: PAGE_SIZE, q: q.value.trim() })
    if (cur !== seq) return
    items.value = reset ? res.items : items.value.concat(res.items)
    total.value = res.total
    nextPage.value = res.page + 1
    if (props.modelValue > 0) {
      void ensureSelected(props.modelValue)
    } else if (!autoPicked && props.autoSelectFirst && reset && res.items[0]) {
      autoPicked = true
      selected.value = res.items[0]
      emit("update:modelValue", res.items[0].id)
    }
  } catch (e) {
    if (cur !== seq) return
    error.value = friendlyError(e)
    if (reset) {
      items.value = []
      total.value = 0
    } else {
      failedMore.value = true
    }
  } finally {
    if (cur === seq) {
      loading.value = false
      loadingMore.value = false
    }
  }
}

function retry() {
  void load(!failedMore.value)
}

function schedule() {
  if (timer) window.clearTimeout(timer)
  timer = window.setTimeout(() => void load(true), 300)
}

function clearSearch() {
  if (timer) window.clearTimeout(timer)
  q.value = ""
  void load(true)
}

function onSelect(val: string | number) {
  const id = Number(val)
  selected.value = id > 0 ? items.value.find((c) => c.id === id) ?? (selected.value?.id === id ? selected.value : null) : null
  emit("update:modelValue", id)
}

watch(
  () => props.modelValue,
  (id) => {
    if (id <= 0) {
      selected.value = null
      return
    }
    void ensureSelected(id)
  },
)

function selectCreator(c: Creator) {
  autoPicked = true
  selected.value = c
  q.value = ""
  emit("update:modelValue", c.id)
  void load(true)
}

function reload() {
  if (props.modelValue <= 0 && !q.value.trim()) autoPicked = false
  return load(true)
}

onMounted(() => void load(true))
defineExpose({ reload, selectCreator })
onBeforeUnmount(() => {
  if (timer) window.clearTimeout(timer)
})
</script>

<template>
  <div class="grid min-w-0 gap-1.5">
    <div v-if="searchVisible" class="relative min-w-0">
      <SearchIcon :size="14" class="pointer-events-none absolute top-1/2 left-3 -translate-y-1/2 text-muted-foreground" />
      <Input
        v-model="q"
        type="text"
        :placeholder="placeholder || '搜索创作者'"
        :disabled="disabled"
        aria-label="搜索创作者"
        class="pr-8 pl-8"
        @input="schedule"
        @keydown.enter.prevent
      />
      <button
        v-if="q && !disabled"
        type="button"
        aria-label="清空创作者搜索"
        title="清空搜索"
        class="absolute top-1/2 right-1.5 grid size-6 -translate-y-1/2 cursor-pointer place-items-center rounded-[6px] border-0 bg-transparent text-muted-foreground transition-colors hover:bg-hover hover:text-foreground"
        @click="clearSearch"
      >
        <X :size="13" />
      </button>
    </div>
    <NativeSelect
      :model-value="modelValue"
      :disabled="disabled"
      :aria-label="label || '创作者'"
      @update:model-value="onSelect"
    >
      <option v-if="allowAll" :value="0">全部创作者</option>
      <option v-if="createLabel" :value="0">{{ createLabel }}</option>
      <option v-if="extraSelected" :value="extraSelected.id">
        {{ extraSelected.name }}（{{ extraSelected.platform }}）
      </option>
      <option v-for="c in items" :key="c.id" :value="c.id">{{ c.name }}（{{ c.platform }}）</option>
    </NativeSelect>
    <div v-if="error || loading || items.length < total" class="min-h-[18px] text-xs">
      <span v-if="error" class="text-err">
        {{ error }}
        <Button type="button" variant="link" size="inline" class="ml-1 text-xs" @click="retry">重试</Button>
      </span>
      <Button
        v-else-if="!loading && items.length < total"
        type="button"
        variant="link"
        size="inline"
        class="text-xs"
        :disabled="loadingMore"
        @click="load(false)"
      >
        {{ moreLabel }}
      </Button>
      <span v-else-if="loading" class="text-muted-foreground">加载中…</span>
    </div>
  </div>
</template>
