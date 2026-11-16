import type { Component } from 'vue'
import { AudioLines, Ban, Captions, Link2, LoaderCircle, ScanSearch, Sparkles, TextSearch, TriangleAlert, Upload } from '@lucide/vue'
import type { SubtitleHit, TrackStatus, Video } from './api'

export type BadgeTone = 'default' | 'ok' | 'run' | 'warn' | 'err' | 'brand' | 'na'

export interface BadgeView {
  text: string
  cls: BadgeTone
  icon: Component
}

export function ingestModeText(mode: string): string {
  if (mode === 'FILE_UPLOAD') return '本地上传'
  if (mode === 'URL_FETCH') return '链接抓取'
  return mode
}

export function ingestModeIcon(mode: string): Component {
  return mode === 'URL_FETCH' ? Link2 : Upload
}

const TASK_TYPE_LABELS: Record<string, string> = {
  FETCH: '媒体抓取',
  DEMUX: '媒体解复用',
  ASR: '语音识别',
  SPRITE: '雪碧图',
  VISUAL: '画面索引',
  SUMMARY: 'AI 导读',
}

const TASK_STATUS_LABELS: Record<string, string> = {
  PROCESSING: '进行中',
  RUNNING: '运行中',
  DONE: '已完成',
  FAILED: '失败',
  FAILED_RETRYABLE: '部分失败',
  CANCELLED: '已取消',
  WAITING: '等待',
  PENDING: '排队',
}

export function taskTypeLabel(type: string): string {
  return TASK_TYPE_LABELS[type.toUpperCase()] ?? type
}

export function taskStatusLabel(status: string): string {
  return TASK_STATUS_LABELS[status.toUpperCase()] ?? status
}

export function taskStatusVariant(status: string): BadgeTone {
  switch (status.toUpperCase()) {
    case 'PROCESSING':
    case 'RUNNING':
      return 'brand'
    case 'DONE':
      return 'ok'
    case 'FAILED':
    case 'CANCELLED':
      return 'err'
    case 'FAILED_RETRYABLE':
      return 'warn'
    default:
      return 'default'
  }
}

function trackBadge(text: string, ready: boolean, icon: Component, toneWhenReady: BadgeTone = 'ok'): BadgeView {
  return { text, cls: ready ? toneWhenReady : 'na', icon }
}

function isReady(status: TrackStatus | undefined): boolean {
  return status === 'READY'
}

export interface VideoBadgeInput {
  media_status: TrackStatus
  cc_status?: TrackStatus
  asr_status?: TrackStatus
  visual_status?: TrackStatus
  visual_state?: string
  summary_status?: TrackStatus
  norm_version?: number
  task_status?: string
}

export function isCancelledVideo(v: Pick<Video, 'media_status' | 'task_status'>): boolean {
  return v.media_status !== 'READY' && v.task_status === 'CANCELLED'
}

export function videoBadges(v: VideoBadgeInput): BadgeView[] {
  if (v.media_status !== 'READY' && v.task_status === 'CANCELLED') {
    return [{ text: '已取消', cls: 'na', icon: Ban }]
  }
  const out: BadgeView[] = []
  const state = (v.task_status || '').toUpperCase()
  if (state === 'PENDING' || state === 'RUNNING' || state === 'WAITING') {
    out.push({ text: '处理中', cls: 'run', icon: LoaderCircle })
  } else if (state === 'FAILED') {
    out.push({ text: '有失败', cls: 'err', icon: TriangleAlert })
  }
  const hasSubtitle = isReady(v.cc_status) || isReady(v.asr_status)
  const visualTone: BadgeTone = v.visual_state === 'OUTDATED' ? 'warn' : 'ok'
  out.push(
    trackBadge('CC', isReady(v.cc_status), Captions),
    trackBadge('ASR', isReady(v.asr_status), AudioLines),
    trackBadge('台词索引', hasSubtitle && (v.norm_version ?? 0) > 0, TextSearch),
    trackBadge('画面索引', isReady(v.visual_status), ScanSearch, visualTone),
    trackBadge('AI 导读', isReady(v.summary_status), Sparkles),
  )
  return out
}

export function subtitleTrackLabel(track: string, spk?: string): string {
  const name = track === 'asr' ? 'ASR' : 'CC'
  return spk ? name + ' · ' + spk : name
}

export interface HighlightParts {
  before: string
  mark: string
  after: string
}

// Go returns rune offsets; slice by code points once per hit so CJK/emoji stay aligned.
export function highlightParts(h: SubtitleHit): HighlightParts {
  const chars = Array.from(h.snippet ?? '')
  const a = Math.max(0, Math.min(h.hl_start ?? 0, chars.length))
  const b = Math.max(a, Math.min(h.hl_end ?? 0, chars.length))
  return {
    before: chars.slice(0, a).join(''),
    mark: chars.slice(a, b).join(''),
    after: chars.slice(b).join(''),
  }
}
