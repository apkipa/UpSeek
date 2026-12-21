<script setup lang="ts">
import { computed, ref, watch, type Component } from 'vue'
import { AudioLines, Captions, Film, LayoutGrid, LoaderCircle, ScanSearch, Sparkles, Wand2 } from '@lucide/vue'
import type { Snapshot, Video } from '../api'
import { Badge } from './ui/badge'
import { Button } from './ui/button'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from './ui/dialog'

export interface RedoOption {
  target: string
  title: string
  desc: string
  icon: Component
  badge?: { text: string; variant?: 'default' | 'brand' | 'warn' | 'ok' }
  disabledReason?: string
}

const props = defineProps<{
  open: boolean
  video: Video | null
  snapshot: Snapshot | null
  initialTarget?: string
  busy?: boolean
}>()

const emit = defineEmits<{
  close: []
  submit: [target: string]
}>()

const activeTaskTypes = computed(() => {
  const out = new Set<string>()
  for (const t of props.snapshot?.tasks ?? []) {
    if (t.status === 'WAITING' || t.status === 'PENDING' || t.status === 'RUNNING') {
      out.add(t.type)
    }
  }
  return out
})

function hasActiveSlot(types: string[]): boolean {
  return types.some((t) => activeTaskTypes.value.has(t))
}

const options = computed<RedoOption[]>(() => {
  const v = props.video
  if (!v) return []

  const items: RedoOption[] = [
    {
      target: 'visual',
      title: '画面索引',
      desc: '重新解码抽帧并编码至当前启用的向量空间。',
      icon: ScanSearch,
      badge: v.visual_state === 'OUTDATED' ? { text: '空间已过期', variant: 'warn' } : undefined,
      disabledReason: hasActiveSlot(['VISUAL', 'FETCH', 'DEMUX'])
        ? '相关任务运行中'
        : v.media_status !== 'READY'
          ? '媒体尚未就绪'
          : !v.has_video
            ? '无原视频流'
            : undefined,
    },
    {
      target: 'asr',
      title: '语音识别与台词索引',
      desc: '重新运行 ASR 语音转写，并同步更新台词检索索引。',
      icon: AudioLines,
      disabledReason: hasActiveSlot(['ASR', 'FETCH', 'DEMUX', 'SUMMARY'])
        ? '相关任务运行中'
        : v.media_status !== 'READY'
          ? '媒体尚未就绪'
          : undefined,
    },
    {
      target: 'sprite',
      title: '时间轴雪碧图',
      desc: '从已归档原视频流按当前母版配置重新截取悬停预览雪碧图（零外网请求）。',
      icon: LayoutGrid,
      badge: v.has_video && !v.sprite_url && v.sprite_status !== 'EMPTY' ? { text: '待生成' } : undefined,
      disabledReason: hasActiveSlot(['SPRITE', 'FETCH', 'DEMUX', 'SUMMARY'])
        ? '相关任务运行中'
        : v.media_status !== 'READY'
          ? '媒体尚未就绪'
          : !v.has_video
            ? '无原视频流'
            : undefined,
    },
    {
      target: 'index',
      title: '仅重建台词索引',
      desc: '不重跑推理模型，直接从已有 CC / ASR 字幕资产同步重刷检索索引。',
      icon: Captions,
      badge: { text: '同步秒级' },
      disabledReason: hasActiveSlot(['ASR', 'FETCH', 'DEMUX']) ? '相关任务运行中' : undefined,
    },
    {
      target: 'summary',
      title: 'AI 章节导读',
      desc: '基于当前可用字幕与雪碧图画面重新调用导读模型生成摘要与章节。',
      icon: Sparkles,
      disabledReason: hasActiveSlot(['SUMMARY'])
        ? '导读生成中'
        : hasActiveSlot(['FETCH', 'DEMUX', 'ASR', 'SPRITE'])
          ? '相关任务运行中'
          : v.cc_status !== 'READY' && v.asr_status !== 'READY' && v.sprite_status !== 'READY'
            ? '尚无可用字幕或雪碧图'
            : undefined,
    },
  ]

  if (!(v.ingest_mode === 'FILE_UPLOAD' && !v.has_video)) {
    items.push({
      target: 'media',
      title: '媒体与全量索引（不含导读）',
      desc: v.ingest_mode === 'FILE_UPLOAD'
        ? '从已存原片重新解复用音轨与封面，并串联重跑语音识别、雪碧图和画面索引。'
        : '重新拉取源站音视频与 CC 字幕，并串联重跑语音识别、雪碧图和画面索引。',
      icon: Film,
      disabledReason: v.ingest_mode === 'URL_FETCH' && !v.source_url
        ? '缺少源站链接'
        : hasActiveSlot(['FETCH', 'DEMUX', 'ASR', 'SPRITE', 'VISUAL', 'SUMMARY'])
          ? '相关任务运行中'
          : undefined,
    })
  }

  return items
})

const selected = ref('visual')

function pickDefaultTarget(): string {
  const list = options.value
  if (props.initialTarget) {
    const req = list.find((o) => o.target === props.initialTarget && !o.disabledReason)
    if (req) return req.target
  }
  if (props.video?.visual_state === 'OUTDATED') {
    const vis = list.find((o) => o.target === 'visual' && !o.disabledReason)
    if (vis) return vis.target
  }
  const firstEnabled = list.find((o) => !o.disabledReason)
  return firstEnabled?.target ?? list[0]?.target ?? 'visual'
}

watch(
  () => props.open,
  (open) => {
    if (open) selected.value = pickDefaultTarget()
  },
  { immediate: true },
)

const selectedOption = computed(() => options.value.find((o) => o.target === selected.value))
const canSubmit = computed(() => Boolean(selectedOption.value && !selectedOption.value.disabledReason && !props.busy))

function selectOption(opt: RedoOption) {
  if (opt.disabledReason || props.busy) return
  selected.value = opt.target
}

function stepSelection(delta: number) {
  const enabled = options.value.filter((o) => !o.disabledReason)
  if (!enabled.length) return
  const idx = enabled.findIndex((o) => o.target === selected.value)
  const next = enabled[(idx + delta + enabled.length) % enabled.length]
  if (next) selected.value = next.target
}

function onSubmit() {
  if (!canSubmit.value || !selectedOption.value) return
  emit('submit', selectedOption.value.target)
}
</script>

<template>
  <Dialog :open="open" @update:open="(v: boolean) => { if (!v && !busy) emit('close') }">
    <DialogContent class="max-h-[calc(100vh-32px)] w-[min(480px,calc(100%-32px))] max-w-[480px] gap-0 overflow-hidden p-0">
      <form class="grid" @submit.prevent="onSubmit">
        <div class="grid gap-3.5 overflow-y-auto px-6 pt-5 pb-4">
          <DialogHeader class="gap-1.5 space-y-0 text-left">
            <DialogTitle class="flex items-center gap-2 text-[15.5px] font-semibold">
              <span class="inline-grid size-7 flex-none place-items-center rounded-[8px] border border-brand/25 bg-brand-soft text-brand">
                <Wand2 :size="15" />
              </span>
              重做归档产物
            </DialogTitle>
            <DialogDescription class="text-[12.5px] leading-[1.55] text-muted-foreground">
              选择需要重新执行的阶段。新代次完成前，线上仍可正常浏览与检索旧产物。
            </DialogDescription>
          </DialogHeader>

          <div
            role="radiogroup"
            aria-label="重做范围"
            class="grid gap-2"
            @keydown.down.prevent="stepSelection(1)"
            @keydown.up.prevent="stepSelection(-1)"
          >
            <button
              v-for="opt in options"
              :key="opt.target"
              type="button"
              role="radio"
              :aria-checked="selected === opt.target && !opt.disabledReason"
              :aria-disabled="Boolean(opt.disabledReason)"
              :disabled="Boolean(opt.disabledReason) || busy"
              class="flex w-full items-start gap-3 rounded-[10px] border p-3 text-left transition-colors outline-none focus-visible:ring-[3px] focus-visible:ring-brand-soft"
              :class="opt.disabledReason
                ? 'cursor-not-allowed border-border/70 bg-secondary/20 opacity-55'
                : selected === opt.target
                  ? 'border-brand/60 bg-brand-soft/55'
                  : 'border-border bg-secondary/25 hover:border-border-strong hover:bg-secondary/50'"
              @click="selectOption(opt)"
            >
              <span
                class="mt-0.5 grid size-7 flex-none place-items-center rounded-[8px] border transition-colors"
                :class="selected === opt.target && !opt.disabledReason
                  ? 'border-brand/35 bg-brand/15 text-brand'
                  : 'border-border bg-card text-muted-foreground'"
              >
                <component :is="opt.icon" :size="14" />
              </span>

              <span class="grid min-w-0 flex-1 gap-0.5">
                <span class="flex flex-wrap items-center justify-between gap-2">
                  <strong class="text-[13.5px] leading-[1.35] font-semibold text-foreground">{{ opt.title }}</strong>
                  <Badge v-if="opt.disabledReason">{{ opt.disabledReason }}</Badge>
                  <Badge v-else-if="opt.badge" :variant="opt.badge.variant">{{ opt.badge.text }}</Badge>
                </span>
                <span class="text-xs leading-[1.5] text-muted-foreground">{{ opt.desc }}</span>
              </span>
            </button>
          </div>
        </div>

        <DialogFooter class="flex-row flex-wrap items-center justify-end gap-2.5 border-t border-border bg-[color:var(--modal-foot-bg)] px-6 py-3.5">
          <Button type="button" variant="outline" :disabled="busy" @click="emit('close')">
            取消
          </Button>
          <Button type="submit" :disabled="!canSubmit">
            <LoaderCircle v-if="busy" :size="14" class="animate-spin" />
            <Wand2 v-else :size="14" />
            {{ busy ? "提交中…" : "开始重做" }}
          </Button>
        </DialogFooter>
      </form>
    </DialogContent>
  </Dialog>
</template>
