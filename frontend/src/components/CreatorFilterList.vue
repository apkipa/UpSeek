<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { api, type Creator } from '../api'
import { friendlyError } from '../errors'
import Pager from './Pager.vue'
import { Check, ExternalLink, UserRound } from '@lucide/vue'

const props = withDefaults(defineProps<{ modelValue: number | null; q?: string }>(), { q: '' })
const emit = defineEmits<{ 'update:modelValue': [value: number | null]; openCreator: [id: number] }>()

// Picking a creator here is a filter condition, not navigation, so the list
// pages on its own instead of following the page being filtered.
const PAGE = 10

const items = ref<Creator[]>([])
const total = ref(0)
const page = ref(1)
const loading = ref(false)
const error = ref('')
let seq = 0
let debounce: number | undefined

const pageCount = computed(() => Math.max(1, Math.ceil(total.value / PAGE)))

async function load(target = page.value) {
  const cur = ++seq
  loading.value = true
  error.value = ''
  try {
    const res = await api.creators({ page: target, size: PAGE, q: props.q })
    if (cur !== seq) return
    items.value = res.items
    total.value = res.total
    page.value = res.page
  } catch (e) {
    if (cur === seq) error.value = friendlyError(e)
  } finally {
    if (cur === seq) loading.value = false
  }
}

watch(
  () => props.q,
  () => {
    if (debounce) window.clearTimeout(debounce)
    debounce = window.setTimeout(() => void load(1), 300)
  },
)
onMounted(() => void load(1))
onUnmounted(() => {
  if (debounce) window.clearTimeout(debounce)
})

function pick(id: number | null) {
  emit('update:modelValue', props.modelValue === id ? null : id)
}
</script>

<template>
  <div class="creator-filter">
    <div class="creator-list" :class="{ loading }">
      <button type="button" class="creator-row" :class="{ active: modelValue === null }" @click="pick(null)">
        <span class="creator-avatar all"><UserRound :size="14" /></span>
        <span class="creator-name">全部创作者</span>
        <Check v-if="modelValue === null" :size="14" class="check" />
      </button>
      <div v-for="c in items" :key="c.id" class="creator-row-wrap">
        <button type="button" class="creator-row" :class="{ active: modelValue === c.id }" @click="pick(c.id)">
          <span class="creator-avatar">{{ c.name.slice(0, 1).toUpperCase() }}</span>
          <span class="creator-name">
            {{ c.name }}
            <small>{{ c.platform }} · {{ c.video_count }} 个条目</small>
          </span>
          <Check v-if="modelValue === c.id" :size="14" class="check" />
        </button>
        <button
          type="button"
          class="creator-link"
          :aria-label="'进入 ' + c.name + ' 的站内主页'"
          title="站内主页"
          @click.stop="emit('openCreator', c.id)"
        >
          <ExternalLink :size="13" />
        </button>
      </div>
      <p v-if="error" class="error small">{{ error }}</p>
      <p v-else-if="!items.length && !loading" class="muted small">没有匹配的创作者</p>
    </div>
    <Pager v-if="total > 0" :page="page" :page-count="pageCount" :disabled="loading" @change="load" />
  </div>
</template>

<style scoped>
.creator-filter { display: grid; gap: 8px; }
.creator-list { display: grid; gap: 2px; max-height: min(46vh, 480px); overflow: auto; padding: 4px; border: 1px solid var(--line); border-radius: 10px; background: var(--input-bg); }
.creator-list.loading { opacity: .7; }
.creator-row-wrap { display: flex; align-items: center; gap: 2px; }
.creator-row {
  display: flex; align-items: center; justify-content: flex-start; gap: 8px; flex: 1; min-width: 0; text-align: left;
  padding: 5px 7px; border-color: transparent; background: transparent; border-radius: 8px;
}
.creator-row:hover:not(:disabled) { background: var(--hover-soft); border-color: transparent; }
.creator-row.active { background: var(--accent-soft); border-color: rgba(124, 150, 255, .18); }
.creator-avatar {
  display: grid; place-items: center; width: 26px; height: 26px; border-radius: 50%; flex: 0 0 auto;
  font-size: 11px; font-weight: 650; color: var(--avatar-text);
  background: var(--panel-2); border: 1px solid var(--line);
}
.creator-avatar.all { color: var(--muted); }
.creator-name { display: grid; gap: 1px; min-width: 0; font-size: 12.5px; }
.creator-name small { font-size: 10px; color: var(--muted); }
.creator-link { display: grid; place-items: center; width: var(--ctl-h-sm); height: var(--ctl-h-sm); min-height: 0; padding: 0; border-radius: 7px; color: var(--muted); border-color: transparent; background: transparent; }
.creator-link:hover:not(:disabled) { color: var(--accent); background: var(--accent-soft); border-color: transparent; }
.check { margin-left: auto; color: var(--accent); flex: 0 0 auto; }
.small { font-size: 11px; }
</style>
