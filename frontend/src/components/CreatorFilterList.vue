<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch } from "vue"
import { api, type Creator } from "../api"
import { friendlyError } from "../errors"
import Pager from "./Pager.vue"
import { Input } from "./ui/input"
import { Check, ExternalLink, UserRound } from "@lucide/vue"

const props = withDefaults(defineProps<{ modelValue: number | null; q?: string }>(), { q: "" })
const emit = defineEmits<{ "update:modelValue": [value: number | null]; openCreator: [id: number] }>()

const PAGE = 10

const items = ref<Creator[]>([])
const total = ref(0)
const page = ref(1)
const creatorQ = ref("")
const loading = ref(false)
const error = ref("")
const failedAvatars = ref<Record<string, boolean>>({})
let seq = 0
let debounce: number | undefined

const pageCount = computed(() => Math.max(1, Math.ceil(total.value / PAGE)))
const effectiveQ = computed(() => creatorQ.value.trim() || props.q.trim())
const searchVisible = computed(() => creatorQ.value !== "" || total.value > PAGE)

async function load(target = page.value) {
  const cur = ++seq
  loading.value = true
  error.value = ""
  try {
    const res = await api.creators({ page: target, size: PAGE, q: effectiveQ.value })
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
  effectiveQ,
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
  emit("update:modelValue", props.modelValue === id ? null : id)
}
</script>

<template>
  <div class="grid gap-2">
    <Input
      v-if="searchVisible"
      v-model="creatorQ"
      type="search"
      placeholder="搜索创作者名称或 UID"
      aria-label="搜索创作者"
      @keydown.enter.prevent
    />
    <div
      class="grid max-h-[min(46vh,480px)] gap-0.5 overflow-y-auto rounded-[10px] border border-border bg-input-surface p-1 transition-opacity [scrollbar-gutter:stable]"
      :class="{ 'opacity-70': loading }"
    >
      <button
        type="button"
        class="flex min-w-0 flex-1 items-center justify-start gap-2 rounded-[8px] border px-2 py-1.5 text-left transition-colors outline-none focus-visible:ring-[2px] focus-visible:ring-brand-soft"
        :class="modelValue === null ? 'border-brand/20 bg-brand-soft' : 'border-transparent bg-transparent hover:bg-hover-soft'"
        @click="pick(null)"
      >
        <span class="grid size-[26px] flex-none place-items-center rounded-full border border-border bg-secondary text-muted-foreground">
          <UserRound :size="14" />
        </span>
        <span class="min-w-0 text-[12.5px] text-foreground">全部创作者</span>
        <Check v-if="modelValue === null" :size="14" class="ml-auto flex-none text-brand" />
      </button>

      <div v-for="c in items" :key="c.id" class="flex items-center gap-0.5">
        <button
          type="button"
          class="flex min-w-0 flex-1 items-center justify-start gap-2 rounded-[8px] border px-2 py-1.5 text-left transition-colors outline-none focus-visible:ring-[2px] focus-visible:ring-brand-soft"
          :class="modelValue === c.id ? 'border-brand/20 bg-brand-soft' : 'border-transparent bg-transparent hover:bg-hover-soft'"
          @click="pick(c.id)"
        >
          <span class="grid size-[26px] flex-none place-items-center overflow-hidden rounded-full border border-border bg-secondary text-[11px] font-semibold text-[color:var(--avatar-text)]">
            <img
              v-if="c.avatar_hash && !failedAvatars[c.id + ':' + c.avatar_hash]"
              :src="api.creatorAvatar(c.id, c.avatar_hash)"
              alt=""
              loading="lazy"
              class="size-full object-cover"
              @error="failedAvatars[c.id + ':' + c.avatar_hash] = true"
            >
            <template v-else>{{ c.name.slice(0, 1).toUpperCase() }}</template>
          </span>
          <span class="grid min-w-0 gap-px text-[12.5px] text-foreground">
            <span class="truncate">{{ c.name }}</span>
            <small class="text-[10px] text-muted-foreground">{{ c.platform }} · {{ c.video_count }} 个条目</small>
          </span>
          <Check v-if="modelValue === c.id" :size="14" class="ml-auto flex-none text-brand" />
        </button>
        <button
          type="button"
          class="grid size-7 flex-none place-items-center rounded-[7px] text-muted-foreground transition-colors outline-none hover:bg-brand-soft hover:text-brand focus-visible:ring-[2px] focus-visible:ring-brand-soft"
          :aria-label="'进入 ' + c.name + ' 的站内主页'"
          title="站内主页"
          @click.stop="emit('openCreator', c.id)"
        >
          <ExternalLink :size="13" />
        </button>
      </div>

      <p v-if="error" class="px-2 py-1.5 text-[11px] text-err">{{ error }}</p>
      <p v-else-if="!items.length && !loading" class="px-2 py-1.5 text-[11px] text-muted-foreground">没有匹配的创作者</p>
    </div>
    <Pager v-if="total > 0" :page="page" :page-count="pageCount" :disabled="loading" @change="load" />
  </div>
</template>
