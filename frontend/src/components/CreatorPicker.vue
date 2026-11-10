<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { api, type Creator } from '../api'
import { friendlyError } from '../errors'

const props = defineProps<{
  modelValue: number
  label?: string
  allowAll?: boolean
  createLabel?: string
  disabled?: boolean
  autoSelectFirst?: boolean
  placeholder?: string
}>()
const emit = defineEmits<{ 'update:modelValue': [value: number] }>()

const PAGE_SIZE = 20
const items = ref<Creator[]>([])
const total = ref(0)
const nextPage = ref(2)
const q = ref('')
const loading = ref(true)
const loadingMore = ref(false)
const failedMore = ref(false)
const error = ref('')
const selected = ref<Creator | null>(null)
let seq = 0
let timer: number | undefined
let autoPicked = false

// Keep the current choice visible when a search narrows the server-side page,
// otherwise the select would silently fall back to its first option.
const extraSelected = computed(() =>
  props.modelValue > 0 && selected.value && !items.value.some((c) => c.id === props.modelValue)
    ? selected.value
    : null,
)
// A handful of creators does not need a second search box; the input only
// appears once the result set no longer fits one server page.
const searchVisible = computed(() => q.value !== '' || total.value > PAGE_SIZE)
const moreLabel = computed(() =>
  loadingMore.value
    ? '加载中…'
    : '加载更多（剩余 ' + Math.max(0, total.value - items.value.length) + '）',
)

async function load(reset = true) {
  const cur = ++seq
  const page = reset ? 1 : nextPage.value
  if (reset) {
    loading.value = true
    failedMore.value = false
  } else {
    loadingMore.value = true
  }
  error.value = ''
  try {
    const res = await api.creators({ page, size: PAGE_SIZE, q: q.value.trim() })
    if (cur !== seq) return
    items.value = reset ? res.items : items.value.concat(res.items)
    total.value = res.total
    nextPage.value = res.page + 1
    if (props.modelValue > 0) {
      const hit = items.value.find((c) => c.id === props.modelValue)
      if (hit) selected.value = hit
    } else if (!autoPicked && props.autoSelectFirst && reset && res.items[0]) {
      // Opening the drawer with no prior choice should offer a real creator
      // instead of silently defaulting to the create-new form.
      autoPicked = true
      selected.value = res.items[0]
      emit('update:modelValue', res.items[0].id)
    }
  } catch (e) {
    if (cur !== seq) return
    error.value = friendlyError(e)
    if (reset) {
      items.value = []
      total.value = 0
    } else {
      // Keep the accepted prefix of the list; a retry should resume the same
      // page instead of throwing away creators the user already scrolled past.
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

function onChange(e: Event) {
  const id = Number((e.target as HTMLSelectElement).value)
  selected.value = id > 0 ? items.value.find((c) => c.id === id) ?? selected.value : null
  emit('update:modelValue', id)
}

watch(
  () => props.modelValue,
  (id) => {
    if (id <= 0) {
      selected.value = null
      return
    }
    const hit = items.value.find((c) => c.id === id)
    if (hit) selected.value = hit
  },
)

onMounted(() => void load(true))
defineExpose({ reload: () => load(true) })
onBeforeUnmount(() => {
  if (timer) window.clearTimeout(timer)
})
</script>

<template>
  <div class="creator-picker">
    <input
      v-if="searchVisible"
      v-model="q"
      type="search"
      class="cp-search"
      :placeholder="placeholder || '搜索创作者'"
      :disabled="disabled"
      aria-label="搜索创作者"
      @input="schedule"
      @keydown.enter.prevent
    />
    <select
      class="cp-select"
      :value="modelValue"
      :disabled="disabled"
      :aria-label="label || '创作者'"
      @change="onChange"
    >
      <option v-if="allowAll" :value="0">全部创作者</option>
      <option v-if="createLabel" :value="0">{{ createLabel }}</option>
      <option v-if="extraSelected" :value="extraSelected.id">
        {{ extraSelected.name }}（{{ extraSelected.platform }}）
      </option>
      <option v-for="c in items" :key="c.id" :value="c.id">{{ c.name }}（{{ c.platform }}）</option>
    </select>
    <div class="cp-foot" :class="{ 'is-empty': !error && !loading && items.length >= total }">
      <span v-if="error" class="error">
        {{ error }}
        <button type="button" class="link" @click="retry">重试</button>
      </span>
      <button
        v-else-if="!loading && items.length < total"
        type="button"
        class="link"
        :disabled="loadingMore"
        @click="load(false)"
      >
        {{ moreLabel }}
      </button>
      <span v-else-if="loading" class="muted">加载中…</span>
    </div>
  </div>
</template>

<style scoped>
.creator-picker { display: grid; gap: 4px; min-width: 0; }
.cp-search, .cp-select { width: 100%; min-width: 0; }
.cp-foot { min-height: 18px; }
/* An empty foot only reserved height; hide it so the picker matches the height of
   the select/input it sits next to. */
.cp-foot.is-empty { display: none; }
.cp-foot .error, .cp-foot .muted { font-size: 12px; }
.cp-foot .link { background: none; border: none; color: var(--accent); cursor: pointer; padding: 0; font-size: 12px; }
</style>
