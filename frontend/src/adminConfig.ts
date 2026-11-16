import type { SysConfigItem, SysConfigPatch, SysFieldSpec, SysPatchError } from './api'

export type DraftValue = string | boolean
export type SysDraft = Record<string, Record<string, DraftValue>>

export interface SysRowSpec {
  key: string
  title: string
  desc: string
}

export interface SysGroupSpec {
  id: string
  title: string
  desc: string
  /** fields renders one control per declared field; ratelimit folds four keys
   *  into one aligned list; credential owns the masked SESSDATA flow. */
  variant: 'fields' | 'ratelimit' | 'credential'
  rows: SysRowSpec[]
}

// The page groups keys by business domain instead of mirroring the table: the
// storage stays one row per key, the screen is what an operator reasons about.
export const SYS_GROUPS: SysGroupSpec[] = [
  {
    id: 'search',
    title: '检索参数',
    desc: '检索链路上的候选规模与查询编码指令，保存后立即生效。',
    variant: 'fields',
    rows: [
      { key: 'search.subtitle.candidates', title: '台词粗排候选数', desc: 'Bleve BM25 第一阶段取回的候选字幕轨上限（50 ~ 5000），越大长尾召回越全。' },
      { key: 'search.subtitle.m', title: '台词检索 Top-M', desc: '全部候选命中归组前的全局上限，不是单视频窗口。' },
      { key: 'search.visual.k', title: '画面检索候选帧', desc: 'Qdrant 单次查询取回的帧数，再按视频分组去重。' },
      {
        key: 'search.visual.prompts',
        title: '画面检索查询 Prompt',
        desc: '纯文本、纯图（含局部裁剪）与图文融合三态查询各自的编码指令；留空表示不附加指令，仅作用于查询侧，无需重建向量索引。',
      },
    ],
  },
  {
    id: 'archive',
    title: '归档、抽帧与任务',
    desc: '视觉锚点抽帧聚簇、时间轴雪碧图采样、多模态导读重拼、自动导读与历史任务保留周期。',
    variant: 'fields',
    rows: [
      { key: 'summary.auto', title: '自动生成 AI 导读', desc: '开启后新归档任务在同一组里追加 SUMMARY，等语音识别与雪碧图完成后自动执行。' },
      { key: 'visual.frames', title: '画面索引抽帧与聚簇', desc: '静帧灰度差阈值与最长静态间隔控制送入向量模型的帧密度，聚簇阈值控制代表帧合并粒度（新归档与重做画面索引生效）。' },
      { key: 'sprite.master', title: '母版雪碧图采样', desc: '固定 10×10（单格 320×180）；最小步长防短视频冗余，最大页数封顶超长视频体积（修改后重做雪碧图生效）。' },
      { key: 'summary.sprite', title: 'AI 导读雪碧图重采样', desc: '激活视觉 LLM 时从母版等距挑格重拼 Contact Sheet（最多张数设为 0 时仅传封面图）。' },
      { key: 'task.retention', title: '任务记录保留', desc: '按组清理已结束任务；存在运行中成员时跳过该组。天数必须大于等于 1。' },
    ],
  },
  {
    id: 'ratelimit',
    title: '接口限流',
    desc: '固定窗口计数，各作用域独立生效；关闭表示不限制请求次数。',
    variant: 'ratelimit',
    rows: [
      { key: 'ratelimit.login', title: '登录', desc: '按来源 IP 计数，防密码爆破。' },
      { key: 'ratelimit.search', title: '检索', desc: '按账号计数；台词与画面检索共用。' },
      { key: 'ratelimit.ingest', title: '归档', desc: '按账号计数；链接预览与创建条目共用。' },
      { key: 'ratelimit.summary', title: '导读', desc: '按账号计数；手动生成 AI 导读。' },
    ],
  },
  {
    id: 'credential',
    title: '第三方凭据',
    desc: '凭据单独提交，不随批量保存。',
    variant: 'credential',
    rows: [
      { key: 'extractor.bilibili', title: 'B 站凭据', desc: 'SESSDATA 用于空间投稿列表和需要登录的字幕；未配置时这两类请求会被跳过。' },
    ],
  },
]

const FIELD_LABELS: Record<string, string> = {
  'search.subtitle.candidates.c': '候选轨数',
  'search.subtitle.m.m': 'Top-M',
  'search.visual.k.k': '候选帧数',
  'search.visual.prompts.text': '纯文本指令',
  'search.visual.prompts.image': '纯图指令',
  'search.visual.prompts.image_text': '图文融合指令',
  'summary.auto.enabled': '启用',
  'visual.frames.mad_threshold': '灰度差阈值',
  'visual.frames.max_gap_sec': '最长间隔',
  'visual.frames.cluster_tau': '聚簇阈值',
  'sprite.master.min_interval_sec': '最小步长',
  'sprite.master.max_sheets': '最大页数',
  'summary.sprite.min_interval_sec': '最小步长',
  'summary.sprite.cols': '列数',
  'summary.sprite.rows': '行数',
  'summary.sprite.max_sheets': '最多张数',
  'task.retention.done_days': '成功保留天数',
  'task.retention.failed_days': '失败保留天数',
  'ratelimit.login.limit': '次数上限',
  'ratelimit.login.window_sec': '窗口（秒）',
  'ratelimit.search.limit': '次数上限',
  'ratelimit.search.window_sec': '窗口（秒）',
  'ratelimit.ingest.limit': '次数上限',
  'ratelimit.ingest.window_sec': '窗口（秒）',
  'ratelimit.summary.limit': '次数上限',
  'ratelimit.summary.window_sec': '窗口（秒）',
  'extractor.bilibili.sessdata': 'SESSDATA',
}

export function fieldLabel(key: string, field: string): string {
  return FIELD_LABELS[key + '.' + field] ?? field
}

const FIELD_UNITS: Record<string, string> = {
  'search.subtitle.candidates.c': '轨',
  'search.visual.k.k': '帧',
  'visual.frames.max_gap_sec': '秒',
  'sprite.master.min_interval_sec': '秒',
  'sprite.master.max_sheets': '页',
  'summary.sprite.min_interval_sec': '秒',
  'summary.sprite.cols': '列',
  'summary.sprite.rows': '行',
  'summary.sprite.max_sheets': '张',
  'task.retention.done_days': '天',
  'task.retention.failed_days': '天',
  'ratelimit.login.limit': '次',
  'ratelimit.login.window_sec': '秒',
  'ratelimit.search.limit': '次',
  'ratelimit.search.window_sec': '秒',
  'ratelimit.ingest.limit': '次',
  'ratelimit.ingest.window_sec': '秒',
  'ratelimit.summary.limit': '次',
  'ratelimit.summary.window_sec': '秒',
}

export function fieldUnit(key: string, field: string): string {
  return FIELD_UNITS[key + '.' + field] ?? ''
}

// Only a key with more than one number needs an inline prefix; a single field
// repeats its own row title otherwise.
const INLINE_LABELS: Record<string, string> = {
  'search.visual.prompts.text': '纯文本',
  'search.visual.prompts.image': '纯图 / 裁剪',
  'search.visual.prompts.image_text': '图文融合',
  'visual.frames.mad_threshold': 'MAD',
  'visual.frames.max_gap_sec': '间隔',
  'visual.frames.cluster_tau': '聚簇 τ',
  'sprite.master.min_interval_sec': '最小步长',
  'sprite.master.max_sheets': '上限',
  'summary.sprite.min_interval_sec': '最小步长',
  'summary.sprite.cols': '列',
  'summary.sprite.rows': '行',
  'summary.sprite.max_sheets': '上限',
  'task.retention.done_days': '成功',
  'task.retention.failed_days': '失败',
}

export function inlineLabel(key: string, field: string): string {
  return INLINE_LABELS[key + '.' + field] ?? fieldLabel(key, field)
}

export function rowSpec(key: string): SysRowSpec | undefined {
  for (const group of SYS_GROUPS) {
    const row = group.rows.find((r) => r.key === key)
    if (row) return row
  }
  return undefined
}

/** Text a number input shows for a stored/default value. */
function asText(value: unknown): string {
  if (typeof value === 'number') return Number.isFinite(value) ? String(value) : ''
  if (value === null || value === undefined) return ''
  return String(value)
}

/** Draft state for one key: numbers as the text the input renders. */
export function draftOf(item: SysConfigItem): Record<string, DraftValue> {
  const out: Record<string, DraftValue> = {}
  for (const field of item.fields) {
    const value = item.value[field.name]
    out[field.name] = field.type === 'bool' ? Boolean(value) : asText(value)
  }
  return out
}

export function defaultsOf(item: SysConfigItem): Record<string, DraftValue> {
  const out: Record<string, DraftValue> = {}
  for (const field of item.fields) {
    const value = item.defaultValue[field.name]
    out[field.name] = field.type === 'bool' ? Boolean(value) : asText(value)
  }
  return out
}

/** Default hint text for one field, including its unit when present. */
export function defaultText(item: SysConfigItem, field: string): string {
  const spec = item.fields.find((f) => f.name === field)
  const value = item.defaultValue[field]
  if (spec?.type === 'bool') return value ? '开启' : '关闭'
  const text = asText(value)
  const unit = fieldUnit(item.key, field)
  return unit ? text + ' ' + unit : text
}

/** Readable default summary for a whole setting row (e.g. "成功 30 天 · 失败 90 天" or "20 次 / 60 秒"). */
export function defaultSummaryText(item: SysConfigItem): string {
  if (item.key.startsWith('ratelimit.')) {
    const limit = Number(item.defaultValue.limit)
    if (limit <= 0) return '关闭'
    return defaultText(item, 'limit') + ' / ' + defaultText(item, 'window_sec')
  }
  if (item.fields.some((field) => field.type === 'string')) return '内置三态指令'
  if (item.fields.length > 1) {
    return item.fields
      .map((field) => inlineLabel(item.key, field.name) + ' ' + defaultText(item, field.name))
      .join(' · ')
  }
  return item.fields.map((field) => defaultText(item, field.name)).join(' / ')
}

function sameValue(field: SysFieldSpec, a: DraftValue | undefined, b: DraftValue | undefined): boolean {
  if (field.type === 'bool') return Boolean(a) === Boolean(b)
  if (field.type === 'float') {
    const ta = asText(a).trim()
    const tb = asText(b).trim()
    if (ta !== '' && tb !== '') {
      const na = Number(ta)
      const nb = Number(tb)
      if (Number.isFinite(na) && Number.isFinite(nb)) return na === nb
    }
  }
  return asText(a).trim() === asText(b).trim()
}

export function isFieldDefault(item: SysConfigItem, draft: Record<string, DraftValue> | undefined, field: string): boolean {
  if (!draft) return true
  const spec = item.fields.find((f) => f.name === field)
  if (!spec) return true
  return sameValue(spec, draft[field], defaultsOf(item)[field])
}

export function isKeyAtDefault(item: SysConfigItem, draft: Record<string, DraftValue> | undefined): boolean {
  if (!draft) return true
  return item.fields.every((f) => isFieldDefault(item, draft, f.name))
}

export function isFieldDirty(item: SysConfigItem, draft: Record<string, DraftValue> | undefined, field: string): boolean {
  if (!draft) return false
  const spec = item.fields.find((f) => f.name === field)
  if (!spec) return false
  const base = draftOf(item)[field]
  return !sameValue(spec, draft[field], base)
}

export function keyDirty(item: SysConfigItem, draft: Record<string, DraftValue> | undefined, resets: string[] = []): boolean {
  if (resets.includes(item.key)) return Boolean(item.isOverridden)
  if (!draft) return false
  return item.fields.some((f) => isFieldDirty(item, draft, f.name))
}

export function dirtyKeys(items: SysConfigItem[], draft: SysDraft, resets: string[] = []): string[] {
  const out: string[] = []
  for (const item of items) {
    if (keyDirty(item, draft[item.key], resets)) out.push(item.key)
  }
  return out
}

export function dirtyFields(items: SysConfigItem[], draft: SysDraft): { key: string; field: string }[] {
  const out: { key: string; field: string }[] = []
  for (const item of items) {
    for (const field of item.fields) {
      if (isFieldDirty(item, draft[item.key], field.name)) out.push({ key: item.key, field: field.name })
    }
  }
  return out
}

/** Object sent for one key: the whole object, because a partial one would let a
 *  sibling fall back to its default. Values are typed from the schema, not from
 *  what the input happened to hold. */
export function valueOfDraft(item: SysConfigItem, draft: Record<string, DraftValue>): Record<string, unknown> {
  const out: Record<string, unknown> = {}
  for (const field of item.fields) {
    const raw = draft[field.name]
    if (field.type === 'bool') out[field.name] = Boolean(raw)
    else if (field.type === 'string') out[field.name] = asText(raw).trim()
    else out[field.name] = Number(asText(raw).trim())
  }
  return out
}

/** Patch for the changed keys only; a key the operator reset is deleted
 *  instead of rewritten, so it falls back to the code default. */
export function buildPatch(items: SysConfigItem[], draft: SysDraft, resets: string[]): SysConfigPatch {
  const patch: SysConfigPatch = {}
  const upserts: Record<string, Record<string, unknown>> = {}
  const resetSet = new Set(resets)
  for (const item of items) {
    if (resetSet.has(item.key)) continue
    const state = draft[item.key]
    if (!state || !keyDirty(item, state)) continue
    if (item.isOverridden && isKeyAtDefault(item, state)) {
      resetSet.add(item.key)
      continue
    }
    upserts[item.key] = valueOfDraft(item, state)
  }
  if (Object.keys(upserts).length) patch.upserts = upserts
  if (resetSet.size) patch.resets = [...resetSet]
  return patch
}

export function validateField(item: SysConfigItem, fieldName: string, raw: DraftValue | undefined): string {
  const spec = item.fields.find((f) => f.name === fieldName)
  if (!spec || spec.type === 'bool' || spec.type === 'string') return ''
  const label = fieldLabel(item.key, spec.name)
  const text = asText(raw).trim()
  if (!text) return label + ' 不能为空'
  const n = Number(text)
  if (!Number.isFinite(n)) return label + ' 必须是数字'
  if (spec.type === 'int' && !Number.isInteger(n)) return label + ' 必须是整数'
  if (spec.min !== undefined && n < spec.min) return label + ' 不能小于 ' + spec.min
  if (spec.max !== undefined && n > spec.max) return label + ' 不能大于 ' + spec.max
  return ''
}

/** Local check before a save: only the keys about to be submitted are checked,
 *  so an untouched key never blocks the batch. Reset keys fall back to server
 *  defaults and skip draft checks. */
export function validateDraft(items: SysConfigItem[], draft: SysDraft, resets: string[] = []): SysPatchError[] {
  const out: SysPatchError[] = []
  for (const item of items) {
    if (resets.includes(item.key)) continue
    const state = draft[item.key]
    if (!state || !keyDirty(item, state)) continue
    for (const spec of item.fields) {
      const message = validateField(item, spec.name, state[spec.name])
      if (message) out.push({ key: item.key, field: spec.name, message })
    }
  }
  return out
}

const RULES: [RegExp, string][] = [
  [/^must be >= (.+)$/, '不能小于 $1'],
  [/^must be <= (.+)$/, '不能大于 $1'],
  [/^must be an integer$/, '必须是整数'],
  [/^must be a number$/, '必须是数字'],
  [/^must be a boolean$/, '必须是开关值'],
  [/^must be a string$/, '必须是文本'],
  [/^must be a bool$/, '必须是开关值'],
  [/^is required$/, '不能为空'],
  [/^is not a field of this key$/, '不是这个配置项的字段'],
  [/^is not a managed config key$/, '不是可管理的配置项'],
  [/^cannot be written and reset in the same request$/, '不能同时保存和恢复默认'],
]

/** Turn a backend rejection into a Chinese line for the owning control. */
export function describePatchError(error: SysPatchError): string {
  const label = error.field ? fieldLabel(error.key, error.field) : rowSpec(error.key)?.title ?? error.key
  for (const [pattern, zh] of RULES) {
    if (pattern.test(error.message)) return label + ' ' + error.message.replace(pattern, zh)
  }
  return label + ': ' + error.message
}

/** limit = 0 is the backend's off switch, not a magic number the page invents. */
export function ratelimitOff(draft: Record<string, DraftValue> | undefined): boolean {
  if (!draft) return false
  const text = asText(draft.limit).trim()
  if (!text) return false
  return Number(text) <= 0
}

/** Turning the scope back on restores the default limit: 0 is not a count the
 *  operator meant to keep, and leaving it would keep the rule disabled. */
export function withRatelimitEnabled(
  item: SysConfigItem,
  draft: Record<string, DraftValue>,
  on: boolean,
): Record<string, DraftValue> {
  return { ...draft, limit: on ? asText(item.defaultValue.limit) : '0' }
}

export function credentialConfigured(item: SysConfigItem | undefined): boolean {
  return Boolean(item?.isOverridden && item.value.sessdata === '***')
}
