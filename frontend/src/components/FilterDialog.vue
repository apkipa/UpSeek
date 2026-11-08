<script setup lang="ts">
import { computed, nextTick, onUnmounted, ref, watch } from 'vue'
import { api, type Creator } from '../api'
import { friendlyError } from '../errors'
import { lockBodyScroll, unlockBodyScroll } from '../scrollLock'
import { Check, ChevronLeft, ChevronRight, ExternalLink, Search, SlidersHorizontal, Tag, UserRound, X } from '@lucide/vue'

export interface FilterState {
  creatorId: number | null
  q: string
  status: string
  platform: string
  sort: string
  tags: string[]
}

const props = defineProps<{ open: boolean; state: FilterState; platforms: string[] }>()
const emit = defineEmits<{ close: []; apply: [state: FilterState]; openCreator: [id: number] }>()

// The dialog pages creators separately from the library list: picking a creator
// here is a filter, not navigation.
const CREATOR_PAGE = 10

const draft = ref<FilterState>({ creatorId: null, q: '', status: '', platform: '', sort: 'newest', tags: [] })
const tagInput = ref('')
const keyword = ref<HTMLInputElement | null>(null)
// Tag suggestions are matched by the server, debounced. The fold that decides
// whether a tag matches lives in db.InsertVideoTags; re-implementing it here
// with toLowerCase (full Unicode case mapping) would drift from it on
// characters such as U+0130, so this list never filters on its own.
const tagSuggestions = ref<{ tag: string; count: number }[]>([])
let tagSeq = 0
let tagTimer: number | undefined
const creators = ref<Creator[]>([])
const creatorTotal = ref(0)
const page = ref(1)
const loading = ref(false)
const error = ref('')
let creatorSeq = 0
let debounce: number | undefined

const pageCount = computed(() => Math.max(1, Math.ceil(creatorTotal.value / CREATOR_PAGE)))
const activeCount = computed(() => {
  const d = draft.value
  return (d.creatorId ? 1 : 0) + (d.q.trim() ? 1 : 0) + (d.status ? 1 : 0) + (d.platform ? 1 : 0) + (d.sort !== 'newest' ? 1 : 0) + d.tags.length
})
const pendingTags = computed(() => tagSuggestions.value.filter((s) => !draft.value.tags.includes(s.tag)))

watch(
  () => props.open,
  (open) => {
    if (!open) {
      unlockBodyScroll()
      if (debounce) window.clearTimeout(debounce)
      if (tagTimer) window.clearTimeout(tagTimer)
      return
    }
    draft.value = { ...props.state, tags: [...props.state.tags] }
    tagInput.value = ''
    page.value = 1
    error.value = ''
    lockBodyScroll()
    void loadCreators(1)
    void loadTags()
    // Focus the keyword box so Escape lands on the dialog without a click.
    void nextTick(() => keyword.value?.focus())
  },
  { immediate: true },
)
onUnmounted(() => {
  if (debounce) window.clearTimeout(debounce)
  if (tagTimer) window.clearTimeout(tagTimer)
})

watch(tagInput, () => scheduleTagSearch())

async function loadCreators(target = page.value) {
  const seq = ++creatorSeq
  loading.value = true
  error.value = ''
  try {
    const res = await api.creators({ page: target, size: CREATOR_PAGE, q: draft.value.q })
    if (seq !== creatorSeq) return
    creators.value = res.items
    creatorTotal.value = res.total
    page.value = res.page
  } catch (e) {
    if (seq === creatorSeq) error.value = friendlyError(e)
  } finally {
    if (seq === creatorSeq) loading.value = false
  }
}

async function loadTags(q = '') {
  const seq = ++tagSeq
  try {
    const res = await api.tags({ q, limit: 200 })
    if (seq !== tagSeq) return
    tagSuggestions.value = res.items
  } catch {
    // Suggestions are an enhancement; the free-text tag input still works.
    if (seq === tagSeq) tagSuggestions.value = []
  }
}

function scheduleTagSearch() {
  if (tagTimer) window.clearTimeout(tagTimer)
  tagTimer = window.setTimeout(() => void loadTags(tagInput.value.trim()), 200)
}

function scheduleReload() {
  if (debounce) window.clearTimeout(debounce)
  debounce = window.setTimeout(() => {
    page.value = 1
    void loadCreators(1)
  }, 300)
}

function pickCreator(id: number | null) {
  draft.value.creatorId = draft.value.creatorId === id ? null : id
}

function addTag(raw: string) {
  const tag = raw.trim()
  if (!tag) return
  if (!draft.value.tags.includes(tag)) draft.value.tags = [...draft.value.tags, tag]
  tagInput.value = ''
}

function removeTag(tag: string) {
  draft.value.tags = draft.value.tags.filter((t) => t !== tag)
}

function onTagKey(ev: KeyboardEvent) {
  if (ev.key === 'Enter') {
    ev.preventDefault()
    addTag(tagInput.value)
  } else if (ev.key === 'Backspace' && !tagInput.value && draft.value.tags.length) {
    draft.value.tags = draft.value.tags.slice(0, -1)
  }
}

function reset() {
  draft.value = { creatorId: null, q: '', status: '', platform: '', sort: 'newest', tags: [] }
  tagInput.value = ''
  page.value = 1
  void loadCreators(1)
}

function apply() {
  emit('apply', { ...draft.value, tags: [...draft.value.tags] })
}

function goto(target: number) {
  if (loading.value || target < 1 || target > pageCount.value || target === page.value) return
  void loadCreators(target)
}
</script>

<template>
  <Teleport to="body">
    <Transition name="fade">
      <div v-if="open" class="overlay" @click.self="emit('close')">
        <div class="panel" role="dialog" aria-modal="true" aria-label="筛选归档" @keydown.esc="emit('close')">
          <header class="head">
            <span class="head-icon"><SlidersHorizontal :size="16" /></span>
            <div class="head-copy">
              <strong>筛选归档</strong>
              <small>创作者、标签、状态与排序</small>
            </div>
            <button type="button" class="icon-btn" aria-label="关闭" @click="emit('close')"><X :size="16" /></button>
          </header>

          <div class="body">
            <label class="field">
              <span class="label"><Search :size="13" />关键词</span>
              <input
                ref="keyword"
                v-model="draft.q"
                type="search"
                placeholder="标题、分 P、创作者或标签"
                @input="scheduleReload"
                @keydown.enter.prevent="apply"
              />
            </label>

            <div class="field">
              <span class="label"><Tag :size="13" />标签<span v-if="draft.tags.length" class="hint">需同时满足</span></span>
              <div class="tag-input">
                <span v-for="t in draft.tags" :key="t" class="tag-chip">
                  {{ t }}
                  <button type="button" :aria-label="'移除标签 ' + t" @click="removeTag(t)"><X :size="11" /></button>
                </span>
                <input
                  v-model="tagInput"
                  type="text"
                  :placeholder="draft.tags.length ? '再加一个标签' : '输入标签后回车'"
                  @keydown="onTagKey"
                  @input="scheduleReload"
                />
              </div>
              <div v-if="pendingTags.length" class="suggest">
                <button v-for="s in pendingTags.slice(0, 12)" :key="s.tag" type="button" class="suggest-chip" @click="addTag(s.tag)">
                  {{ s.tag }}<span>{{ s.count }}</span>
                </button>
              </div>
            </div>

            <div class="field">
              <span class="label">
                <UserRound :size="13" />创作者
                <span class="hint">{{ creatorTotal }} 位</span>
              </span>
              <div class="creator-list" :class="{ loading }">
                <button type="button" class="creator-row" :class="{ active: draft.creatorId === null }" @click="pickCreator(null)">
                  <span class="creator-avatar all"><UserRound :size="14" /></span>
                  <span class="creator-name">全部创作者</span>
                  <Check v-if="draft.creatorId === null" :size="14" class="check" />
                </button>
                <div v-for="c in creators" :key="c.id" class="creator-row-wrap">
                  <button type="button" class="creator-row" :class="{ active: draft.creatorId === c.id }" @click="pickCreator(c.id)">
                    <span class="creator-avatar">{{ c.name.slice(0, 1).toUpperCase() }}</span>
                    <span class="creator-name">
                      {{ c.name }}
                      <small>{{ c.platform }} · {{ c.video_count }} 个条目</small>
                    </span>
                    <Check v-if="draft.creatorId === c.id" :size="14" class="check" />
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
                <p v-else-if="!creators.length && !loading" class="muted small">没有匹配的创作者</p>
              </div>
              <div v-if="pageCount > 1" class="pager">
                <button type="button" :disabled="loading || page <= 1" @click="goto(page - 1)"><ChevronLeft :size="13" />上一页</button>
                <span class="muted small">{{ page }} / {{ pageCount }}</span>
                <button type="button" :disabled="loading || page >= pageCount" @click="goto(page + 1)">下一页<ChevronRight :size="13" /></button>
              </div>
            </div>

            <div class="row">
              <label class="field compact">
                <span class="label">平台</span>
                <select v-model="draft.platform">
                  <option value="">全部平台</option>
                  <option v-for="p in platforms" :key="p" :value="p">{{ p }}</option>
                </select>
              </label>
              <label class="field compact">
                <span class="label">状态</span>
                <select v-model="draft.status">
                  <option value="">全部状态</option>
                  <option value="ready">已就绪</option>
                  <option value="processing">处理中</option>
                  <option value="failed">有失败</option>
                  <option value="cancelled">已取消</option>
                </select>
              </label>
              <label class="field compact">
                <span class="label">排序</span>
                <select v-model="draft.sort">
                  <option value="newest">最新归档</option>
                  <option value="oldest">最早归档</option>
                  <option value="updated">最近更新</option>
                  <option value="title">标题</option>
                </select>
              </label>
            </div>
          </div>

          <footer class="foot">
            <button type="button" class="ghost" @click="reset">清空</button>
            <span class="muted small">{{ activeCount }} 项条件</span>
            <button type="button" class="ghost" @click="emit('close')">取消</button>
            <button type="button" class="primary" @click="apply">应用筛选</button>
          </footer>
        </div>
      </div>
    </Transition>
  </Teleport>
</template>

<style scoped>
.overlay {
  position: fixed; inset: 0; z-index: 60; display: grid; place-items: center;
  padding: 20px; background: var(--overlay); backdrop-filter: blur(3px);
}
.panel {
  width: min(560px, 100%); max-height: min(86vh, 760px); display: grid;
  grid-template-rows: auto minmax(0, 1fr) auto;
  border: 1px solid var(--line); border-radius: 16px;
  background: var(--panel); box-shadow: var(--shadow); overflow: hidden;
}
.head { display: flex; align-items: center; gap: 10px; padding: 14px 16px; border-bottom: 1px solid var(--line); }
.head-icon { display: grid; place-items: center; width: 30px; height: 30px; border-radius: 9px; background: var(--accent-soft); color: var(--accent); }
.head-copy { display: grid; gap: 1px; flex: 1; min-width: 0; }
.head-copy strong { font-size: 14px; }
.head-copy small { font-size: 11px; color: var(--muted); }
.icon-btn { display: grid; place-items: center; width: 28px; height: 28px; border-radius: 8px; padding: 0; }
.body { display: grid; gap: 14px; padding: 14px 16px; overflow: auto; }
.field { display: grid; gap: 6px; }
.label { display: flex; align-items: center; gap: 6px; font-size: 11px; letter-spacing: .06em; text-transform: uppercase; color: var(--muted); }
.hint { margin-left: auto; font-size: 10px; letter-spacing: 0; text-transform: none; }
.field input, .field select { width: 100%; }
.tag-input {
  display: flex; flex-wrap: wrap; align-items: center; gap: 6px;
  padding: 6px 8px; border: 1px solid var(--line); border-radius: 10px; background: var(--input-bg);
}
.tag-input input { flex: 1; min-width: 120px; border: 0; background: transparent; padding: 2px 0; }
.tag-chip {
  display: inline-flex; align-items: center; gap: 4px; padding: 2px 6px 2px 8px;
  border-radius: 999px; font-size: 11px; color: var(--accent);
  background: var(--accent-soft); border: 1px solid rgba(124, 150, 255, .22);
}
.tag-chip button { display: grid; place-items: center; padding: 0; border: 0; background: transparent; color: inherit; }
.suggest { display: flex; flex-wrap: wrap; gap: 6px; }
.suggest-chip {
  display: inline-flex; align-items: center; gap: 5px; padding: 3px 8px;
  border-radius: 999px; font-size: 11px; color: var(--muted);
  background: var(--chip-bg); border: 1px solid var(--line);
}
.suggest-chip span { font-size: 10px; opacity: .7; }
.suggest-chip:hover:not(:disabled) { color: var(--text); border-color: var(--line-strong); }
.creator-list { display: grid; gap: 2px; max-height: 220px; overflow: auto; padding: 4px; border: 1px solid var(--line); border-radius: 10px; background: var(--input-bg); }
.creator-list.loading { opacity: .7; }
.creator-row-wrap { display: flex; align-items: center; gap: 2px; }
.creator-row {
  display: flex; align-items: center; gap: 8px; flex: 1; min-width: 0; text-align: left;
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
.creator-link { display: grid; place-items: center; width: 26px; height: 26px; padding: 0; border-radius: 7px; color: var(--muted); border-color: transparent; background: transparent; }
.creator-link:hover:not(:disabled) { color: var(--accent); background: var(--accent-soft); border-color: transparent; }
.check { margin-left: auto; color: var(--accent); flex: 0 0 auto; }
.row { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 10px; }
.foot { display: flex; align-items: center; gap: 8px; padding: 12px 16px; border-top: 1px solid var(--line); }
.foot .ghost { padding: 6px 10px; }
.foot .primary { margin-left: auto; }
.small { font-size: 11px; }
.fade-enter-active, .fade-leave-active { transition: opacity .15s ease; }
.fade-enter-from, .fade-leave-to { opacity: 0; }
@media (max-width: 560px) {
  .row { grid-template-columns: 1fr; }
}
</style>
