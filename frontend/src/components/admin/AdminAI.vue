<script setup lang="ts">
import { computed, onMounted, reactive, ref, type Component } from 'vue'
import {
  AudioLines,
  Code2,
  KeyRound,
  LoaderCircle,
  Pencil,
  PlugZap,
  Plus,
  RotateCcw,
  Save,
  ScanSearch,
  Sparkles,
  Trash2,
} from '@lucide/vue'
import { api, type AIConfigMap, type AIConfigName, type ProviderConfig, type ProviderModel } from '../../api'
import {
  AI_CAPABILITIES,
  NONE_ACTIVE_SELECT_VALUE,
  activeOptionsFor,
  capabilitySpec,
  cleanProviderConfig,
  cloneProviderConfig,
  defaultProviderConfig,
  describeAIError,
  driverShortLabel,
  isMaskedCredential,
  tableEntriesFor,
  validateAIConfig,
} from '../../aiConfig'
import { friendlyError } from '../../errors'
import { toast } from '../../toast'
import { confirmDialog } from '../../dialog'
import AlertBanner from '../AlertBanner.vue'
import AIModelDrawer from './AIModelDrawer.vue'
import { Badge } from '../ui/badge'
import { Button } from '../ui/button'
import { Card } from '../ui/card'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '../ui/select'
import { Skeleton } from '../ui/skeleton'
import { Textarea } from '../ui/textarea'

interface AIDraft {
  text: string
  mode: 'form' | 'json'
  form: ProviderConfig | null
  savedConfig: ProviderConfig | null
  savedText: string
  saving: boolean
  testing: boolean
  loading: boolean
  missing: boolean
  error: string
  notice: string
}

function sortKeys(val: unknown): unknown {
  if (Array.isArray(val)) return val.map(sortKeys)
  if (val && typeof val === 'object') {
    const out: Record<string, unknown> = {}
    for (const k of Object.keys(val as Record<string, unknown>).sort()) {
      out[k] = sortKeys((val as Record<string, unknown>)[k])
    }
    return out
  }
  return val
}

function canonical(text: string): string {
  try {
    return JSON.stringify(sortKeys(JSON.parse(text)))
  } catch {
    return text
  }
}

function makeDraft(name: AIConfigName): AIDraft {
  const def = cleanProviderConfig(name, defaultProviderConfig(name))
  return {
    text: JSON.stringify(def, null, 2),
    mode: 'form',
    form: def,
    savedConfig: null,
    savedText: '',
    saving: false,
    testing: false,
    loading: true,
    missing: false,
    error: '',
    notice: '',
  }
}

const ai = reactive<Record<AIConfigName, AIDraft>>({
  visual: makeDraft('visual'),
  asr: makeDraft('asr'),
  llm: makeDraft('llm'),
})

const aiError = ref('')

const drawer = reactive<{
  open: boolean
  capability: AIConfigName
  mode: 'create' | 'edit'
  key: string
  model: ProviderModel | null
}>({
  open: false,
  capability: 'llm',
  mode: 'create',
  key: '',
  model: null,
})

function capabilityIcon(name: AIConfigName): Component {
  if (name === 'visual') return ScanSearch
  if (name === 'asr') return AudioLines
  return Sparkles
}

function safeParse(text: string): ProviderConfig | null {
  try {
    const raw = JSON.parse(text) as unknown
    if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return null
    const cfg = raw as ProviderConfig
    if (!cfg.models || typeof cfg.models !== 'object' || Array.isArray(cfg.models)) return null
    return cfg
  } catch {
    return null
  }
}

function syncFormToText(name: AIConfigName) {
  const draft = ai[name]
  if (draft.form) {
    draft.form = cleanProviderConfig(name, draft.form)
    draft.text = JSON.stringify(draft.form, null, 2)
  }
}

function aiDirty(name: AIConfigName): boolean {
  const draft = ai[name]
  const baseline =
    draft.savedText ||
    canonical(JSON.stringify(cleanProviderConfig(name, defaultProviderConfig(name))))
  return canonical(draft.text) !== baseline
}

function isDirty(): boolean {
  return AI_CAPABILITIES.some((c) => aiDirty(c.key))
}

function revertCard(name: AIConfigName) {
  const draft = ai[name]
  const restored = draft.savedConfig
    ? cloneProviderConfig(draft.savedConfig)
    : cleanProviderConfig(name, defaultProviderConfig(name))
  draft.form = restored
  draft.text = JSON.stringify(restored, null, 2)
  draft.mode = 'form'
  draft.error = ''
  draft.notice = ''
  if (drawer.open && drawer.capability === name) drawer.open = false
}

function discard() {
  for (const c of AI_CAPABILITIES) revertCard(c.key)
}

function hasActiveModel(name: AIConfigName): boolean {
  const cfg = ai[name].form
  return Boolean(cfg?.active_model && cfg.models?.[cfg.active_model])
}

function activeSummary(name: AIConfigName): string {
  const cfg = ai[name].form
  if (!cfg) return ''
  if (!cfg.active_model) return '暂未启用'
  const m = cfg.models?.[cfg.active_model]
  if (!m) return cfg.active_model
  if (name === 'llm') return `${cfg.active_model}${m.model && m.model !== cfg.active_model ? ` · ${m.model}` : ''}`
  return `${cfg.active_model} · ${driverShortLabel(name, m.driver)}`
}

function selectValueForActive(name: AIConfigName): string {
  const active = ai[name].form?.active_model ?? ''
  if (name === 'llm' && !active) return NONE_ACTIVE_SELECT_VALUE
  return active
}

function activeOptionLabel(name: AIConfigName): string {
  const cfg = ai[name].form
  if (!cfg) return ''
  const target = selectValueForActive(name)
  const found = activeOptionsFor(name, cfg).find((o) => o.value === target)
  return found?.label ?? cfg.active_model
}

function onActiveSelect(name: AIConfigName, selectedValue: string) {
  const draft = ai[name]
  if (!draft.form || !selectedValue) return
  const nextActive = name === 'llm' && selectedValue === NONE_ACTIVE_SELECT_VALUE ? '' : selectedValue
  if (nextActive && !draft.form.models[nextActive]) return
  draft.form.active_model = nextActive
  draft.error = ''
  draft.notice = ''
  syncFormToText(name)
}

function canDeleteRow(name: AIConfigName): boolean {
  if (name === 'llm') return true
  return tableEntriesFor(ai[name].form).length > 1
}

function savedMaskedCredential(name: AIConfigName, key: string): string {
  const saved = ai[name].savedConfig?.models?.[key]?.credential
  return isMaskedCredential(saved) ? (saved as string) : ''
}

const drawerExistingKeys = computed(() =>
  tableEntriesFor(ai[drawer.capability].form).map(([k]) => k),
)

const drawerSavedMaskedCred = computed(() =>
  drawer.mode === 'edit' ? savedMaskedCredential(drawer.capability, drawer.key) : '',
)

const drawerDefaultActivate = computed(() => {
  const cap = drawer.capability
  const cfg = ai[cap].form
  if (!cfg) return true
  if (cap === 'llm') return !cfg.active_model || tableEntriesFor(cfg).length === 0
  return tableEntriesFor(cfg).length === 0
})

function openCreateDrawer(name: AIConfigName) {
  drawer.capability = name
  drawer.mode = 'create'
  drawer.key = ''
  drawer.model = null
  drawer.open = true
}

function openEditDrawer(name: AIConfigName, key: string) {
  const m = ai[name].form?.models?.[key]
  if (!m) return
  drawer.capability = name
  drawer.mode = 'edit'
  drawer.key = key
  drawer.model = JSON.parse(JSON.stringify(m)) as ProviderModel
  drawer.open = true
}

function onDrawerApply(payload: { key: string; model: ProviderModel; activate: boolean }) {
  const name = drawer.capability
  const draft = ai[name]
  if (!draft.form) return
  draft.form.models[payload.key] = payload.model
  const realCount = tableEntriesFor(draft.form).length
  if (payload.activate || (name !== 'llm' && realCount === 1)) {
    draft.form.active_model = payload.key
  }
  draft.error = ''
  draft.notice =
    drawer.mode === 'create'
      ? `已添加「${payload.key}」，点击下方「校验并保存」后生效`
      : `已更新「${payload.key}」，点击下方「校验并保存」后生效`
  syncFormToText(name)
  drawer.open = false
}

async function removeAIModel(name: AIConfigName, key: string) {
  const draft = ai[name]
  if (!draft.form) return
  if (!canDeleteRow(name)) {
    draft.error = '至少需要保留一个配置项'
    return
  }
  const extraWarn =
    name === 'visual'
      ? '删除空间标识不会物理清理 Qdrant 集合，但使用该空间的旧归档将视为待重做。'
      : name === 'llm' && draft.form.active_model === key
        ? '删除当前启用模型后，AI 导读将切回「暂不启用」。'
        : ''
  const remove = await confirmDialog({
    title: '删除模型项目',
    message: `从「${capabilitySpec(name).label}」中移除「${key}」？${extraWarn ? '\n' + extraWarn : ''}`,
    confirmText: '删除项目',
    danger: true,
  })
  if (!remove) return

  delete draft.form.models[key]
  if (draft.form.active_model === key) {
    const remaining = tableEntriesFor(draft.form)
    draft.form.active_model = name === 'llm' ? '' : (remaining[0]?.[0] ?? '')
  }
  draft.error = ''
  draft.notice = `已移除「${key}」，点击下方「校验并保存」后生效`
  syncFormToText(name)
}

function toggleAIMode(name: AIConfigName) {
  const draft = ai[name]
  draft.error = ''
  if (draft.mode === 'form') {
    syncFormToText(name)
    draft.mode = 'json'
    return
  }
  const parsed = safeParse(draft.text)
  if (!parsed) {
    draft.error = 'JSON 语法或结构无效，修正后才能切回表单视图'
    return
  }
  draft.form = cleanProviderConfig(name, parsed)
  draft.mode = 'form'
}

function formatAI(name: AIConfigName) {
  const draft = ai[name]
  const parsed = safeParse(draft.text)
  if (!parsed) {
    draft.error = 'JSON 无效，无法格式化'
    return
  }
  draft.text = JSON.stringify(parsed, null, 2)
  draft.form = cleanProviderConfig(name, parsed)
  draft.error = ''
}

async function resetAI(name: AIConfigName) {
  const spec = capabilitySpec(name)
  const reset = await confirmDialog({
    title: '恢复内置默认模板',
    message: `将「${spec.label}」填入系统内置默认模板？需点击「校验并保存」后才会写入数据库。`,
    confirmText: '填入默认模板',
    danger: true,
  })
  if (!reset) return
  const draft = ai[name]
  const def = cleanProviderConfig(name, defaultProviderConfig(name))
  draft.form = def
  draft.text = JSON.stringify(def, null, 2)
  draft.mode = 'form'
  draft.error = ''
  draft.notice = '已填入默认模板，保存后生效'
}

async function loadAI() {
  aiError.value = ''
  drawer.open = false
  for (const c of AI_CAPABILITIES) {
    const draft = ai[c.key]
    draft.loading = true
    draft.error = ''
    draft.notice = ''
  }
  try {
    const res = await api.aiConfig()
    const configs = (res.configs ?? {}) as AIConfigMap
    for (const c of AI_CAPABILITIES) {
      const cfg = configs[c.key]
      const draft = ai[c.key]
      if (cfg) {
        const normalized = cleanProviderConfig(c.key, cloneProviderConfig(cfg))
        draft.savedConfig = cloneProviderConfig(normalized)
        draft.form = normalized
        draft.text = JSON.stringify(normalized, null, 2)
        draft.savedText = canonical(draft.text)
        draft.mode = 'form'
        draft.missing = false
      } else {
        const def = cleanProviderConfig(c.key, defaultProviderConfig(c.key))
        draft.savedConfig = null
        draft.form = def
        draft.text = JSON.stringify(def, null, 2)
        draft.savedText = ''
        draft.mode = 'form'
        draft.missing = true
      }
    }
  } catch (e) {
    aiError.value = friendlyError(e)
  } finally {
    for (const c of AI_CAPABILITIES) ai[c.key].loading = false
  }
}

function buildValidatedPayload(name: AIConfigName): ProviderConfig | null {
  const draft = ai[name]
  draft.error = ''
  draft.notice = ''

  let candidate: ProviderConfig | null = null
  if (draft.mode === 'form' && draft.form) {
    candidate = cleanProviderConfig(name, draft.form)
    draft.form = cloneProviderConfig(candidate)
    draft.text = JSON.stringify(candidate, null, 2)
  } else {
    try {
      const raw = JSON.parse(draft.text) as unknown
      if (!raw || typeof raw !== 'object' || Array.isArray(raw)) {
        draft.error = '配置无效：顶层必须是 JSON 对象'
        return null
      }
      candidate = raw as ProviderConfig
    } catch (e) {
      draft.error = 'JSON 语法错误：' + (e as Error).message
      return null
    }
  }

  const issue = validateAIConfig(name, candidate)
  if (issue) {
    draft.error = issue.message
    return null
  }
  return candidate
}

async function saveAI(name: AIConfigName) {
  const draft = ai[name]
  if (draft.loading || draft.saving || aiError.value) return
  const payload = buildValidatedPayload(name)
  if (!payload) return
  draft.saving = true
  try {
    const res = await api.putAIConfig(name, payload)
    const saved = cleanProviderConfig(name, cloneProviderConfig(res.config))
    draft.savedConfig = cloneProviderConfig(saved)
    draft.form = saved
    draft.text = JSON.stringify(saved, null, 2)
    draft.savedText = canonical(draft.text)
    draft.missing = false
    draft.notice = '已校验并保存生效'
    aiError.value = ''
    toast(`「${capabilitySpec(name).label}」配置已保存`, 'ok')
  } catch (e) {
    draft.error = describeAIError(e)
  } finally {
    draft.saving = false
  }
}

async function testAI(name: AIConfigName) {
  const draft = ai[name]
  if (draft.loading || draft.saving || draft.testing || aiError.value) return
  const payload = buildValidatedPayload(name)
  if (!payload) return

  draft.testing = true
  draft.notice = ''
  try {
    await api.testAIConfig(name, payload)
    if (!payload.active_model) {
      draft.notice = '配置结构校验通过（当前未启用导读模型；测试具体模型请点击行内「编辑 → 测试连接」）'
    } else {
      draft.notice = `「${payload.active_model}」连接探测通过（尚未保存）`
      toast('连接测试通过', 'ok')
    }
  } catch (e) {
    draft.error = describeAIError(e)
  } finally {
    draft.testing = false
  }
}

const busy = computed(() =>
  AI_CAPABILITIES.some((c) => ai[c.key].loading || ai[c.key].saving || ai[c.key].testing),
)

async function refresh(): Promise<boolean> {
  if (isDirty()) {
    const reload = await confirmDialog({
      title: '未保存的 AI 配置',
      message: 'AI 模型页有尚未保存的改动，刷新会丢弃这些修改。',
      confirmText: '丢弃并刷新',
      danger: true,
    })
    if (!reload) return false
  }
  await loadAI()
  return true
}

defineExpose({ isDirty, discard, refresh, busy })

onMounted(() => {
  void loadAI()
})
</script>

<template>
  <AlertBanner v-if="aiError" tone="err">
    <span>{{ aiError }}</span>
    <Button type="button" variant="link" size="inline" @click="loadAI">重试</Button>
  </AlertBanner>

  <div v-if="ai.visual.loading && ai.asr.loading && ai.llm.loading && !aiError" class="grid gap-3.5" aria-busy="true">
    <Skeleton v-for="i in 3" :key="i" class="h-[210px] rounded-[14px]" />
  </div>

  <template v-else>
    <Card v-for="spec in AI_CAPABILITIES" :key="spec.key" class="grid min-w-0 gap-3.5 px-5 py-[18px] max-[760px]:p-4">
      <header class="flex flex-wrap items-start justify-between gap-3">
        <div class="grid min-w-0 gap-1">
          <div class="flex flex-wrap items-center gap-2">
            <span class="inline-grid size-7 flex-none place-items-center rounded-[8px] border border-brand/20 bg-brand-soft text-brand">
              <component :is="capabilityIcon(spec.key)" :size="15" />
            </span>
            <h2 class="m-0 text-[15px] leading-[1.3] font-semibold">{{ spec.label }}</h2>
            <code class="rounded-[5px] border border-border bg-secondary px-1.5 py-px font-mono text-[11px] text-muted-foreground">
              {{ spec.configKey }}
            </code>
            <Badge v-if="aiDirty(spec.key)" variant="warn">未保存</Badge>
            <Badge v-else-if="ai[spec.key].missing">未落库 · 默认值</Badge>
            <Badge v-else-if="activeSummary(spec.key)" :variant="hasActiveModel(spec.key) ? 'ok' : 'default'">
              {{ activeSummary(spec.key) }}
            </Badge>
          </div>
          <p class="m-0 text-[12.5px] leading-relaxed text-muted-foreground">{{ spec.desc }}</p>
        </div>

        <div class="flex items-center gap-1.5">
          <Button
            v-if="ai[spec.key].mode === 'json'"
            type="button"
            variant="ghost"
            size="xs"
            class="text-muted-foreground hover:text-foreground"
            @click="formatAI(spec.key)"
          >
            格式化
          </Button>
          <Button
            type="button"
            variant="ghost"
            size="xs"
            class="text-muted-foreground hover:text-foreground"
            @click="toggleAIMode(spec.key)"
          >
            <Code2 :size="13" />
            {{ ai[spec.key].mode === 'form' ? 'JSON 视图' : '返回表单' }}
          </Button>
        </div>
      </header>

      <!-- Form mode: Top active Select dropdown + Model items table -->
      <div v-if="ai[spec.key].mode === 'form' && ai[spec.key].form" class="grid gap-3">
        <div class="flex flex-wrap items-end justify-between gap-3">
          <div class="grid min-w-[220px] flex-1 gap-1.5 sm:max-w-[360px]">
            <span class="text-xs font-medium text-foreground-soft">{{ spec.activeLabel }}</span>
            <Select
              :model-value="selectValueForActive(spec.key)"
              @update:model-value="onActiveSelect(spec.key, String($event))"
            >
              <SelectTrigger :aria-label="spec.activeLabel">
                <SelectValue :placeholder="'选择' + spec.activeLabel">
                  {{ activeOptionLabel(spec.key) }}
                </SelectValue>
              </SelectTrigger>
              <SelectContent>
                <SelectItem
                  v-for="opt in activeOptionsFor(spec.key, ai[spec.key].form)"
                  :key="opt.value"
                  :value="opt.value"
                >
                  <span>{{ opt.label }}</span>
                  <template v-if="opt.meta" #meta>
                    <span class="ml-auto truncate pl-3 font-mono text-[11px] text-muted-foreground">
                      {{ opt.meta }}
                    </span>
                  </template>
                </SelectItem>
              </SelectContent>
            </Select>
          </div>

          <Button type="button" variant="outline" size="sm" @click="openCreateDrawer(spec.key)">
            <Plus :size="14" />
            {{ spec.addLabel }}
          </Button>
        </div>

        <div class="overflow-x-auto rounded-[10px] border border-border">
          <div
            v-if="tableEntriesFor(ai[spec.key].form).length === 0"
            class="flex flex-wrap items-center justify-between gap-2 bg-secondary/20 px-3.5 py-3 text-xs text-muted-foreground"
          >
            <span>{{ spec.emptyTableText }}</span>
            <Button type="button" variant="link" size="inline" class="text-xs" @click="openCreateDrawer(spec.key)">
              + {{ spec.addLabel }}
            </Button>
          </div>

          <table v-else class="w-full border-collapse text-[13px]">
            <thead>
              <tr class="border-b border-border bg-secondary/35 text-left text-xs font-medium text-muted-foreground">
                <th class="px-3 py-2 font-medium">{{ spec.keyLabel }}</th>
                <th v-if="spec.key === 'llm'" class="px-3 py-2 font-medium">模型 ID</th>
                <th v-else class="px-3 py-2 font-medium">驱动</th>
                <th class="px-3 py-2 font-medium">
                  {{ spec.key === 'visual' ? '端点 / 模型' : spec.key === 'asr' ? '服务地址' : 'API 地址' }}
                </th>
                <th class="px-3 py-2 font-medium">
                  {{ spec.key === 'visual' ? '规格' : spec.key === 'asr' ? '校验模型名' : '凭据' }}
                </th>
                <th class="w-28 px-3 py-2 text-right font-medium">操作</th>
              </tr>
            </thead>
            <tbody class="divide-y divide-border">
              <tr
                v-for="[rowKey, row] in tableEntriesFor(ai[spec.key].form)"
                :key="rowKey"
                class="transition-colors"
                :class="ai[spec.key].form!.active_model === rowKey ? 'bg-brand/5' : 'hover:bg-hover-soft/50'"
              >
                <td class="px-3 py-2.5 align-middle">
                  <div class="inline-flex flex-wrap items-center gap-1.5">
                    <code class="font-mono text-xs font-semibold text-foreground">{{ rowKey }}</code>
                    <Badge v-if="ai[spec.key].form!.active_model === rowKey" variant="brand">启用中</Badge>
                  </div>
                </td>

                <!-- Column 2: Model ID (for LLM) or Driver (for Visual / ASR) -->
                <td v-if="spec.key === 'llm'" class="px-3 py-2.5 align-middle">
                  <div class="inline-flex flex-wrap items-center gap-1.5">
                    <code class="font-mono text-xs text-foreground">{{ row.model || '-' }}</code>
                    <Badge v-if="row.vision">视觉封面</Badge>
                  </div>
                </td>
                <td v-else class="px-3 py-2.5 align-middle text-xs text-foreground">
                  {{ driverShortLabel(spec.key, row.driver) }}
                </td>

                <!-- Column 3: Endpoint (plus model subtitle for Visual) -->
                <td class="max-w-[280px] px-3 py-2.5 align-middle">
                  <div class="truncate font-mono text-xs text-foreground" :title="row.endpoint">
                    {{ row.endpoint || '-' }}
                  </div>
                  <div
                    v-if="spec.key === 'visual' && row.model"
                    class="truncate font-mono text-[11px] text-muted-foreground"
                    :title="row.model"
                  >
                    {{ row.model }}
                  </div>
                </td>

                <!-- Column 4: Spec / Model check / Credential -->
                <td class="px-3 py-2.5 align-middle text-xs text-muted-foreground">
                  <template v-if="spec.key === 'visual'">
                    <span class="inline-flex items-center gap-1.5 tabular-nums">
                      <span>{{ row.dim || 2048 }}d · 批 {{ row.batch_size || (row.driver === 'bailian' ? 10 : 32) }}</span>
                      <KeyRound v-if="row.credential" :size="12" class="text-ok" title="已配置 API 凭据" />
                    </span>
                  </template>
                  <template v-else-if="spec.key === 'asr'">
                    <code v-if="row.model" class="font-mono text-xs text-foreground">{{ row.model }}</code>
                    <span v-else>按 /readyz</span>
                  </template>
                  <template v-else>
                    <span v-if="row.credential" class="inline-flex items-center gap-1 text-ok">
                      <KeyRound :size="12" />已配置
                    </span>
                    <span v-else>未设</span>
                  </template>
                </td>

                <!-- Column 5: Actions -->
                <td class="px-3 py-2.5 text-right align-middle">
                  <div class="inline-flex items-center justify-end gap-1">
                    <Button
                      type="button"
                      variant="ghost"
                      size="xs"
                      :aria-label="'编辑 ' + rowKey"
                      @click="openEditDrawer(spec.key, rowKey)"
                    >
                      <Pencil :size="12" />编辑
                    </Button>
                    <Button
                      type="button"
                      variant="ghost"
                      size="xs"
                      class="text-muted-foreground hover:bg-err/10 hover:text-err"
                      :disabled="!canDeleteRow(spec.key)"
                      :aria-label="'删除 ' + rowKey"
                      :title="canDeleteRow(spec.key) ? '删除此项目' : '至少需要保留一个配置项'"
                      @click="removeAIModel(spec.key, rowKey)"
                    >
                      <Trash2 :size="12" />删除
                    </Button>
                  </div>
                </td>
              </tr>
            </tbody>
          </table>
        </div>
      </div>

      <Textarea
        v-else
        v-model="ai[spec.key].text"
        rows="10"
        spellcheck="false"
        class="min-h-[180px] resize-y px-3 py-2.5 font-mono text-xs leading-normal"
        :aria-label="spec.configKey"
      />

      <AlertBanner v-if="ai[spec.key].error" tone="err">{{ ai[spec.key].error }}</AlertBanner>
      <p v-else-if="ai[spec.key].notice" class="m-0 text-xs text-ok">{{ ai[spec.key].notice }}</p>

      <footer class="flex flex-wrap items-center gap-2 border-t border-border/60 pt-2.5">
        <Button
          type="button"
          size="sm"
          :disabled="ai[spec.key].saving || ai[spec.key].testing || Boolean(aiError)"
          @click="saveAI(spec.key)"
        >
          <LoaderCircle v-if="ai[spec.key].saving" :size="14" class="animate-spin" />
          <Save v-else :size="14" />
          {{ ai[spec.key].saving ? '校验保存中…' : '校验并保存' }}
        </Button>

        <Button
          type="button"
          variant="outline"
          size="sm"
          :disabled="ai[spec.key].saving || ai[spec.key].testing || Boolean(aiError) || (ai[spec.key].mode === 'form' && !hasActiveModel(spec.key))"
          @click="testAI(spec.key)"
        >
          <LoaderCircle v-if="ai[spec.key].testing" :size="14" class="animate-spin" />
          <PlugZap v-else :size="14" />
          {{ ai[spec.key].testing ? '探测中…' : '测试当前启用' }}
        </Button>

        <div class="ml-auto flex flex-wrap items-center gap-1.5">
          <Button
            v-if="aiDirty(spec.key)"
            type="button"
            variant="ghost"
            size="xs"
            :disabled="ai[spec.key].saving || ai[spec.key].testing"
            @click="revertCard(spec.key)"
          >
            撤销修改
          </Button>
          <Button
            type="button"
            variant="ghost"
            size="xs"
            class="text-muted-foreground hover:text-foreground"
            :disabled="ai[spec.key].saving || ai[spec.key].testing"
            @click="resetAI(spec.key)"
          >
            <RotateCcw :size="13" />恢复默认模板
          </Button>
        </div>
      </footer>
    </Card>

    <AIModelDrawer
      :open="drawer.open"
      :capability="drawer.capability"
      :mode="drawer.mode"
      :initial-key="drawer.key"
      :initial-model="drawer.model"
      :existing-keys="drawerExistingKeys"
      :saved-masked-cred="drawerSavedMaskedCred"
      :currently-active="ai[drawer.capability].form?.active_model === drawer.key"
      :default-activate="drawerDefaultActivate"
      @close="drawer.open = false"
      @apply="onDrawerApply"
    />
  </template>
</template>
