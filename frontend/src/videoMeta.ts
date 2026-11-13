import type { Component } from 'vue'
import { AudioLines, Ban, Captions, Link2, LoaderCircle, ScanSearch, Sparkles, TextSearch, TriangleAlert, Upload } from '@lucide/vue'
import type { SubtitleHit, Video } from './api'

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

function trackBadge(text: string, ver: number | null, icon: Component): BadgeView {
  return { text, cls: ver && ver > 0 ? 'ok' : 'na', icon }
}

export function isCancelledVideo(v: Video): boolean {
  return (!v.media_ver || v.media_ver <= 0) && v.task_status === 'CANCELLED'
}

// 0 and NULL both mean "this track has no asset" once the pipeline settles, so
// they stay neutral; only > 0 is lit. A cancelled ingest has no track versions
// at all, so show one explicit badge instead of five grey placeholders.
export function videoBadges(v: Video): BadgeView[] {
  if (isCancelledVideo(v)) return [{ text: '已取消', cls: 'na', icon: Ban }]
  const out: BadgeView[] = []
  const state = (v.task_status || '').toUpperCase()
  if (state === 'PENDING' || state === 'RUNNING' || state === 'WAITING') {
    out.push({ text: '处理中', cls: 'run', icon: LoaderCircle })
  } else if (state === 'FAILED') {
    out.push({ text: '有失败', cls: 'err', icon: TriangleAlert })
  }
  out.push(
    trackBadge('CC', v.cc_ver, Captions),
    trackBadge('ASR', v.asr_ver, AudioLines),
    trackBadge('台词索引', v.norm_version > 0 ? 1 : 0, TextSearch),
    trackBadge('画面索引', v.visual_ver, ScanSearch),
    trackBadge('AI 导读', v.summary_ver, Sparkles),
  )
  return out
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
