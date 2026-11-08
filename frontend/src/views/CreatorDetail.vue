<script setup lang="ts">
import { computed, ref, watch, type Component } from 'vue'
import { api, fmtSeconds, type CreatorDetail, type Video } from '../api'
import VideoCover from '../components/VideoCover.vue'
import { friendlyError } from '../errors'
import {
  ArrowLeft, CalendarDays, Captions, AudioLines, TextSearch, ScanSearch, Sparkles,
  Film, Clock3, UserRound, ExternalLink, RefreshCw, LoaderCircle, ChevronLeft,
  ChevronRight, Inbox, TriangleAlert,
} from '@lucide/vue'

const props = defineProps<{ id: number }>()
const emit = defineEmits<{ back: []; open: [id: number] }>()

const PAGE_SIZE = 20
const creator = ref<CreatorDetail | null>(null)
const videos = ref<Video[]>([])
const total = ref(0)
const page = ref(1)
const loading = ref(true)
const error = ref('')
const avatarFailed = ref(false)
let seq = 0

const pageCount = computed(() => Math.max(1, Math.ceil(total.value / PAGE_SIZE)))
const initial = computed(() => creator.value?.name.trim().slice(0, 1).toUpperCase() || '?')
const durationText = computed(() => {
  const sec = creator.value?.stats.duration_sec ?? 0
  if (!sec) return '—'
  const hours = Math.floor(sec / 3600)
  const minutes = Math.floor((sec % 3600) / 60)
  if (hours > 0) return hours + ' 小时 ' + minutes + ' 分'
  if (minutes > 0) return minutes + ' 分钟'
  return sec + ' 秒'
})
const lastArchivedText = computed(() => creator.value?.last_archived_at?.slice(0, 10) || '—')

type BadgeView = { text: string; cls: string; icon: Component }
type CoverageView = BadgeView & { value: number }
const coverage = computed<CoverageView[]>(() => {
  const stats = creator.value?.stats
  if (!stats) return []
  return [
    { text: 'CC 字幕', value: stats.cc_ready, icon: Captions },
    { text: 'ASR 转写', value: stats.asr_ready, icon: AudioLines },
    { text: '台词索引', value: stats.index_ready, icon: TextSearch },
    { text: '画面索引', value: stats.visual_ready, icon: ScanSearch },
    { text: 'AI 导读', value: stats.summary_ready, icon: Sparkles },
  ].map((item) => ({ ...item, cls: item.value > 0 ? 'ok' : 'na' }))
})

async function load(target = page.value) {
  const current = ++seq
  loading.value = true
  error.value = ''
  try {
    const [profile, list] = await Promise.all([
      api.creator(props.id),
      api.videos({ creatorId: props.id, page: target, size: PAGE_SIZE, sort: 'published' }),
    ])
    if (current !== seq) return
    creator.value = profile
    videos.value = list.items
    total.value = list.total
    page.value = list.page
  } catch (e) {
    if (current === seq) error.value = friendlyError(e)
  } finally {
    if (current === seq) loading.value = false
  }
}

function gotoPage(target: number) {
  if (loading.value || target < 1 || target > pageCount.value || target === page.value) return
  void load(target)
}

function coveragePct(count: number): number {
  const totalVideos = creator.value?.video_count ?? 0
  if (!totalVideos) return 0
  return Math.round((count / totalVideos) * 100)
}

function modeText(value: string): string {
  if (value === 'FILE_UPLOAD') return '本地上传'
  if (value === 'URL_FETCH') return '链接抓取'
  return value
}

function badges(v: Video): BadgeView[] {
  const out: BadgeView[] = []
  const state = (v.task_status || '').toUpperCase()
  if (state === 'FAILED') out.push({ text: '有失败', cls: 'err', icon: TriangleAlert })
  else if (state === 'PENDING' || state === 'RUNNING' || state === 'WAITING') out.push({ text: '处理中', cls: 'run', icon: LoaderCircle })
  out.push(
    { text: 'CC', cls: v.cc_ver && v.cc_ver > 0 ? 'ok' : 'na', icon: Captions },
    { text: 'ASR', cls: v.asr_ver && v.asr_ver > 0 ? 'ok' : 'na', icon: AudioLines },
    { text: '台词索引', cls: v.norm_version > 0 ? 'ok' : 'na', icon: TextSearch },
    { text: '画面索引', cls: v.visual_ver && v.visual_ver > 0 ? 'ok' : 'na', icon: ScanSearch },
    { text: 'AI 导读', cls: v.summary_ver && v.summary_ver > 0 ? 'ok' : 'na', icon: Sparkles },
  )
  return out
}

watch(() => props.id, () => {
  avatarFailed.value = false
  void load(1)
}, { immediate: true })

watch(() => creator.value?.avatar_key, () => {
  avatarFailed.value = false
})
</script>

<template>
  <div class="creator-page">
    <button class="back-link" type="button" @click="emit('back')">
      <ArrowLeft :size="15" />返回归档库
    </button>

    <p v-if="error" class="error" role="alert">
      {{ error }} <button class="link" type="button" @click="load(page)">重试</button>
    </p>

    <div v-else-if="loading" class="skeleton-list" aria-busy="true">
      <div class="skeleton profile-skeleton"></div>
      <div class="skeleton"></div>
      <div class="skeleton"></div>
    </div>

    <template v-else-if="creator">
      <header class="profile card">
        <span class="avatar" aria-hidden="true">
          <img v-if="creator.avatar_key && !avatarFailed" :src="api.creatorAvatar(creator.id, creator.updated_at)" alt="" @error="avatarFailed = true" />
          <template v-else>{{ initial }}</template>
        </span>
        <div class="identity">
          <span class="eyebrow"><UserRound :size="13" />创作者</span>
          <h1>{{ creator.name }}</h1>
          <div class="meta">
            <span class="badge">{{ creator.platform }}</span>
            <span v-if="creator.platform_uid" class="muted small">UID {{ creator.platform_uid }}</span>
            <a v-if="creator.space_url" :href="creator.space_url" target="_blank" rel="noreferrer" class="space-link">
              平台主页<ExternalLink :size="12" />
            </a>
          </div>
        </div>
        <div class="head-stats">
          <div><strong>{{ creator.video_count }}</strong><span>归档视频</span></div>
          <div><strong>{{ durationText }}</strong><span>总时长</span></div>
          <div><strong>{{ lastArchivedText }}</strong><span>最近归档</span></div>
        </div>
        <button class="refresh" type="button" :disabled="loading" @click="load(page)">
          <RefreshCw :size="14" />刷新
        </button>
      </header>

      <section class="coverage card" aria-label="轨道覆盖情况">
        <header class="section-head">
          <div>
            <h2>轨道覆盖</h2>
            <p class="muted small">已完成的产物数 / 该创作者的归档视频数</p>
          </div>
        </header>
        <div class="coverage-grid">
          <div v-for="item in coverage" :key="item.text" class="coverage-item">
            <span class="coverage-icon" :class="item.cls"><component :is="item.icon" :size="16" /></span>
            <div class="coverage-copy">
              <div class="coverage-line"><strong>{{ item.value }}</strong><span>/ {{ creator.video_count }}</span></div>
              <span class="muted small">{{ item.text }}</span>
            </div>
            <div class="meter" aria-hidden="true"><span :style="{ width: coveragePct(item.value) + '%' }"></span></div>
          </div>
        </div>
      </section>

      <section class="videos">
        <header class="section-head">
          <div>
            <h2>归档视频</h2>
            <p class="muted small">{{ total }} 个条目</p>
          </div>
        </header>

        <ul v-if="videos.length" class="video-list">
          <li
            v-for="v in videos"
            :key="v.id"
            class="video-row"
            role="button"
            tabindex="0"
            @click="emit('open', v.id)"
            @keydown.enter.prevent="emit('open', v.id)"
            @keydown.space.prevent="emit('open', v.id)"
          >
            <div class="thumb">
              <VideoCover v-if="v.cover_key" :id="v.id" :ver="v.media_ver" :alt="v.title" />
              <span v-else class="thumb-empty"><Film :size="20" /></span>
            </div>
            <div class="video-body">
              <div class="title-line">
                <strong>{{ v.title }}</strong>
                <span v-if="v.part_title" class="muted">· {{ v.part_title }}</span>
              </div>
              <div class="meta muted small">
                <span><Clock3 :size="12" />{{ fmtSeconds(v.duration_sec) }}</span>
                <span v-if="v.pub_time"><CalendarDays :size="12" />{{ v.pub_time.slice(0, 10) }}</span>
                <span>{{ modeText(v.ingest_mode) }}</span>
              </div>
              <div class="badges">
                <span v-for="b in badges(v)" :key="b.text" class="badge" :class="b.cls">
                  <component :is="b.icon" :size="12" />{{ b.text }}
                </span>
              </div>
            </div>
            <ChevronRight class="row-arrow" :size="17" />
          </li>
        </ul>

        <div v-else class="empty-state">
          <Inbox :size="28" />
          <strong>还没有归档视频</strong>
          <p>把该创作者的主页链接或视频链接提交归档后，会显示在这里。</p>
        </div>

        <div v-if="pageCount > 1" class="pager">
          <button type="button" :disabled="loading || page <= 1" @click="gotoPage(page - 1)">
            <ChevronLeft :size="14" />上一页
          </button>
          <span class="count-pill">第 {{ page }} / {{ pageCount }} 页</span>
          <button type="button" :disabled="loading || page >= pageCount" @click="gotoPage(page + 1)">
            下一页<ChevronRight :size="14" />
          </button>
        </div>
      </section>
    </template>
  </div>
</template>

<style scoped>
.creator-page { display: grid; gap: 16px; min-width: 0; }
.back-link {
  justify-self: start; display: inline-flex; align-items: center; gap: 5px;
  padding: 4px 2px; border: 0; background: transparent; color: var(--muted); font-size: 12px;
}
.back-link:hover { color: var(--text); }
.error { color: var(--err); font-size: 13px; }
.error .link { color: var(--accent); }
.profile { display: flex; align-items: center; gap: 16px; flex-wrap: wrap; }
.avatar {
  display: grid; place-items: center; width: 64px; height: 64px; flex: 0 0 auto;
  border-radius: 18px; font-size: 26px; font-weight: 650; color: var(--avatar-text);
  background: linear-gradient(145deg, rgba(124, 150, 255, .3), rgba(124, 150, 255, .08));
  border: 1px solid rgba(124, 150, 255, .22);
  box-shadow: inset 0 1px 0 rgba(255, 255, 255, .12);
}
.avatar img { width: 100%; height: 100%; border-radius: inherit; object-fit: cover; }
.identity { display: grid; gap: 5px; min-width: 0; flex: 1 1 260px; }
.eyebrow { display: inline-flex; align-items: center; gap: 5px; color: var(--muted); font-size: 10px; font-weight: 600; letter-spacing: .14em; text-transform: uppercase; }
.identity h1 { margin: 0; font-size: 25px; font-weight: 650; line-height: 1.2; overflow-wrap: anywhere; }
.meta { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
.space-link { display: inline-flex; align-items: center; gap: 3px; color: var(--accent); font-size: 12px; text-decoration: none; }
.space-link:hover { text-decoration: underline; }
.head-stats { display: flex; gap: 18px; margin-left: auto; }
.head-stats div { display: grid; gap: 2px; }
.head-stats strong { font-size: 16px; font-weight: 650; font-variant-numeric: tabular-nums; }
.head-stats span { color: var(--muted); font-size: 11px; }
.refresh {
  display: inline-flex; align-items: center; gap: 5px;
  min-height: 30px; padding: 0 10px; font-size: 12px; color: var(--muted);
}
.coverage .section-head { margin-bottom: 14px; }
.section-head h2 { margin: 0; font-size: 15px; font-weight: 650; }
.section-head p { margin: 3px 0 0; }
.coverage-grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(145px, 1fr)); gap: 10px; }
.coverage-item {
  display: grid; grid-template-columns: 32px minmax(0, 1fr); gap: 9px; align-items: center;
  padding: 10px; border: 1px solid var(--line); border-radius: 10px; background: var(--panel-glass-soft);
}
.coverage-icon { display: grid; place-items: center; width: 32px; height: 32px; border-radius: 9px; color: var(--muted); background: var(--badge-bg); }
.coverage-icon.ok { color: var(--ok); background: rgba(76, 214, 160, .08); }
.coverage-copy { display: grid; gap: 1px; min-width: 0; }
.coverage-line { display: flex; align-items: baseline; gap: 3px; font-variant-numeric: tabular-nums; }
.coverage-line strong { font-size: 16px; font-weight: 650; }
.coverage-line span { color: var(--muted); font-size: 11px; }
.meter { grid-column: 1 / -1; height: 3px; overflow: hidden; border-radius: 999px; background: var(--line); }
.meter span { display: block; height: 100%; border-radius: inherit; background: var(--accent); }
.video-list { list-style: none; margin: 0; padding: 0; display: grid; gap: 9px; }
.video-row {
  display: flex; align-items: center; gap: 14px; min-height: 96px; padding: 10px 12px;
  border: 1px solid var(--line); border-radius: 12px; background: var(--row-bg); cursor: pointer;
  transition: border-color .18s ease, transform .18s ease, box-shadow .18s ease;
}
.video-row:hover, .video-row:focus-visible {
  border-color: rgba(124, 150, 255, .48); outline: none; transform: translateY(-1px);
  box-shadow: var(--row-shadow), 0 0 0 1px rgba(124, 150, 255, .08);
}
.thumb { width: 142px; height: 80px; flex: 0 0 auto; overflow: hidden; border: 1px solid var(--line); border-radius: 8px; background: var(--cover-bg); }
.thumb-empty { display: grid; place-items: center; width: 100%; height: 100%; color: var(--muted); }
.video-body { display: grid; gap: 6px; flex: 1; min-width: 0; }
.title-line { display: flex; gap: 4px; flex-wrap: wrap; align-items: baseline; }
.title-line strong { font-size: 14px; font-weight: 600; line-height: 1.45; overflow-wrap: anywhere; }
.meta { display: flex; gap: 5px 12px; flex-wrap: wrap; }
.meta span { display: inline-flex; align-items: center; gap: 4px; }
.badges { display: flex; gap: 5px; flex-wrap: wrap; }
.badges .badge { padding: 2px 7px; font-size: 10.5px; }
.badges .badge.na { opacity: .55; }
.row-arrow { flex: 0 0 auto; color: var(--muted); transition: color .18s ease, transform .18s ease; }
.video-row:hover .row-arrow { color: var(--accent); transform: translateX(2px); }
.pager { display: flex; align-items: center; justify-content: center; gap: 12px; margin-top: 10px; }
.pager button { min-width: 94px; }
.skeleton-list { display: grid; gap: 10px; }
.skeleton {
  height: 96px; border-radius: 12px; border: 1px solid var(--line);
  background: linear-gradient(90deg, var(--skeleton-a), var(--skeleton-b), var(--skeleton-a));
  background-size: 200% 100%; animation: pulse 1.3s infinite;
}
.profile-skeleton { height: 132px; }
@keyframes pulse { to { background-position: -200% 0; } }
@media (max-width: 860px) {
  .head-stats { width: 100%; margin-left: 0; padding-top: 4px; border-top: 1px solid var(--line); }
  .head-stats div { flex: 1; }
  .refresh { margin-left: auto; }
}
@media (max-width: 560px) {
  .profile { align-items: flex-start; }
  .head-stats { gap: 10px; }
  .head-stats strong { font-size: 14px; }
  .thumb { width: 96px; height: 54px; }
  .video-row { align-items: flex-start; }
  .coverage-grid { grid-template-columns: 1fr; }
}
</style>
