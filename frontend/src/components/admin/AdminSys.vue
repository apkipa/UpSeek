<script setup lang="ts">
import { computed, nextTick, onMounted, reactive, ref } from 'vue'
import { api, ApiError, type SysConfigItem, type SysFieldSpec, type SysPatchError } from '../../api'
import {
  SYS_GROUPS,
  type SysDraft,
  buildPatch,
  credentialConfigured,
  defaultSummaryText,
  defaultText,
  defaultsOf,
  describePatchError,
  dirtyKeys,
  draftOf,
  fieldLabel,
  fieldUnit,
  inlineLabel,
  isFieldDefault,
  isFieldDirty,
  isKeyAtDefault,
  keyDirty,
  ratelimitOff,
  validateDraft,
  validateField,
  withRatelimitEnabled,
} from '../../adminConfig'
import { friendlyError } from '../../errors'
import { toast } from '../../toast'
import { confirmDialog } from '../../dialog'
import { fmtDay } from '../../dates'
import AlertBanner from '../AlertBanner.vue'
import ToggleSwitch from '../ToggleSwitch.vue'
import { Badge } from '../ui/badge'
import { Button } from '../ui/button'
import { Card } from '../ui/card'
import { Input } from '../ui/input'
import { Skeleton } from '../ui/skeleton'
import { LoaderCircle, Save } from '@lucide/vue'

interface SysState {
  loaded: boolean
  loading: boolean
  saving: boolean
  error: string
  items: SysConfigItem[]
  draft: SysDraft
  /** Keys the operator asked to fall back to the code default. */
  resets: string[]
  /** "key" or "key.field" → message shown next to the control. */
  errors: Record<string, string>
  credEditing: boolean
  credValue: string
}

// sys_config stores one key per row, but the page is organised by business
// domain (adminConfig.ts) and submits only the keys that changed.
const sys = reactive<SysState>({
  loaded: false,
  loading: false,
  saving: false,
  error: '',
  items: [],
  draft: {},
  resets: [],
  errors: {},
  credEditing: false,
  credValue: '',
})

const busy = computed(() => sys.loading || sys.saving)

function itemOf(key: string): SysConfigItem | undefined {
  return sys.items.find((item) => item.key === key)
}

function specOfKey(key: string): SysFieldSpec[] {
  return itemOf(key)?.fields ?? []
}

function hasStringField(key: string): boolean {
  return specOfKey(key).some((f) => f.type === 'string')
}

function textValue(key: string, field: string): string {
  const value = sys.draft[key]?.[field]
  return typeof value === 'string' ? value : ''
}

const credInputEl = ref<InstanceType<typeof Input> | InstanceType<typeof Input>[] | null>(null)

function boxClass(opts: { dirty: boolean; invalid: boolean; disabled: boolean }): string {
  return [
    'inline-flex h-9 items-center rounded-[9px] border px-2.5 transition-[border-color,box-shadow,background-color] duration-150',
    opts.disabled ? 'pointer-events-none opacity-45' : 'hover:border-border-strong',
    opts.invalid
      ? 'border-err bg-input-surface focus-within:border-err focus-within:ring-[3px] focus-within:ring-err/15'
      : opts.dirty
        ? 'border-warn/55 bg-warn/5 focus-within:border-brand/75 focus-within:bg-secondary focus-within:ring-[3px] focus-within:ring-brand-soft'
        : 'border-border bg-input-surface focus-within:border-brand/75 focus-within:bg-secondary focus-within:ring-[3px] focus-within:ring-brand-soft',
  ].join(' ')
}

function clearErrors(key: string) {
  for (const name of Object.keys(sys.errors)) {
    if (name === key || name.startsWith(key + '.')) delete sys.errors[name]
  }
}

function placeError(error: SysPatchError, message: string) {
  sys.errors[error.field ? error.key + '.' + error.field : error.key] = message
}

function fieldError(key: string, field: string): string {
  return sys.errors[key + '.' + field] ?? ''
}

function rowError(key: string): string {
  return sys.errors[key] ?? ''
}

function rowErrors(key: string): string[] {
  const out: string[] = []
  const top = rowError(key)
  if (top) out.push(top)
  for (const spec of specOfKey(key)) {
    const err = fieldError(key, spec.name)
    if (err) out.push(err)
  }
  return out
}

function fieldDirty(key: string, field: string): boolean {
  if (sys.resets.includes(key)) return false
  const item = itemOf(key)
  return item ? isFieldDirty(item, sys.draft[key], field) : false
}

function fieldDefault(key: string, field: string): boolean {
  const item = itemOf(key)
  return item ? isFieldDefault(item, sys.draft[key], field) : true
}

function defaultFieldText(key: string, field: string): string {
  const item = itemOf(key)
  return item ? defaultText(item, field) : ''
}

function rowOverridden(key: string): boolean {
  return Boolean(itemOf(key)?.isOverridden) && !sys.resets.includes(key)
}

function canResetRow(key: string): boolean {
  if (sys.resets.includes(key)) return false
  const item = itemOf(key)
  return item ? Boolean(item.isOverridden) || !isKeyAtDefault(item, sys.draft[key]) : false
}

function rowDirty(key: string): boolean {
  const item = itemOf(key)
  return item ? keyDirty(item, sys.draft[key], sys.resets) : false
}

function defaultSummary(key: string): string {
  const item = itemOf(key)
  return item ? defaultSummaryText(item) : ''
}

const sysDirtyCount = computed(() => dirtyKeys(sys.items, sys.draft, sys.resets).length)

function isDirty(): boolean {
  return sysDirtyCount.value > 0 || Boolean(sys.credEditing && sys.credValue.trim())
}

function adoptSys(items: SysConfigItem[]) {
  sys.items = items
  const draft: SysDraft = {}
  for (const item of items) draft[item.key] = draftOf(item)
  sys.draft = draft
  sys.resets = []
  sys.errors = {}
}

/** Merge one returned key without touching unsaved edits in the other groups. */
function replaceSysItem(item: SysConfigItem) {
  const index = sys.items.findIndex((existing) => existing.key === item.key)
  if (index >= 0) sys.items[index] = item
  sys.draft[item.key] = draftOf(item)
  sys.resets = sys.resets.filter((key) => key !== item.key)
  clearErrors(item.key)
}

async function loadSys() {
  sys.loading = true
  sys.error = ''
  try {
    const res = await api.sysConfigs()
    adoptSys(res.items)
    sys.credEditing = false
    sys.credValue = ''
    sys.loaded = true
  } catch (e) {
    // Do not offer defaults as editable after a failed read: saving them would
    // overwrite a configuration this session never saw.
    sys.items = []
    sys.loaded = false
    sys.error = friendlyError(e)
  } finally {
    sys.loading = false
  }
}

function setSysValue(key: string, field: string, value: string | boolean) {
  const state = sys.draft[key]
  if (!state) return
  state[field] = value
  sys.resets = sys.resets.filter((item) => item !== key)
  delete sys.errors[key]
  const item = itemOf(key)
  const msg = item ? validateField(item, field, value) : ''
  if (msg) sys.errors[key + '.' + field] = msg
  else delete sys.errors[key + '.' + field]
}

function onSysInput(key: string, field: string, event: Event) {
  setSysValue(key, field, (event.target as HTMLInputElement).value)
}

/** limit=0 is the backend's off switch; turning the scope back on restores the
 *  default count instead of keeping the 0 the operator never meant to use. */
function setSysRatelimit(key: string, on: boolean) {
  const item = itemOf(key)
  if (!item) return
  sys.draft[key] = withRatelimitEnabled(item, sys.draft[key] ?? {}, on)
  clearErrors(key)
  sys.resets = sys.resets.filter((name) => name !== key)
}

function resetSysKey(key: string) {
  const item = itemOf(key)
  if (!item) return
  sys.draft[key] = defaultsOf(item)
  clearErrors(key)
  sys.resets = sys.resets.filter((name) => name !== key)
  if (item.isOverridden) sys.resets.push(key)
}

function resetSysField(key: string, field: string) {
  const item = itemOf(key)
  if (!item) return
  const def = defaultsOf(item)[field]
  if (def !== undefined) setSysValue(key, field, def)
}

function undoReset(key: string) {
  const item = itemOf(key)
  if (!item) return
  sys.resets = sys.resets.filter((name) => name !== key)
  sys.draft[key] = draftOf(item)
  clearErrors(key)
}

function discard() {
  for (const item of sys.items) sys.draft[item.key] = draftOf(item)
  sys.resets = []
  sys.errors = {}
  sys.credEditing = false
  sys.credValue = ''
}

async function saveSys() {
  if (busy.value) return
  sys.error = ''
  sys.errors = {}
  const local = validateDraft(sys.items, sys.draft, sys.resets)
  if (local.length) {
    // Already English-free: the local rule names the control itself.
    for (const error of local) placeError(error, error.message)
    return
  }
  // Only the changed keys travel; a reset key is deleted instead of rewritten so
  // it falls back to the default the schema declares.
  const patch = buildPatch(sys.items, sys.draft, sys.resets)
  if (!patch.upserts && !patch.resets) return
  sys.saving = true
  try {
    const res = await api.patchSysConfigs(patch)
    adoptSys(res.items)
    toast('运行配置已保存', 'ok')
  } catch (e) {
    if (e instanceof ApiError && e.fields.length) {
      for (const error of e.fields) placeError(error, describePatchError(error))
    } else {
      sys.error = friendlyError(e)
    }
  } finally {
    sys.saving = false
  }
}

function startCredential() {
  sys.credEditing = true
  sys.credValue = ''
  delete sys.errors['extractor.bilibili']
  void nextTick(() => {
    const el = Array.isArray(credInputEl.value) ? credInputEl.value[0] : credInputEl.value
    el?.focus()
  })
}

function cancelCredential() {
  sys.credEditing = false
  sys.credValue = ''
}

/** The credential is submitted on its own: a stale `***` would make a shared
 *  save fail with 409 and cancel the numeric edits in the same batch. */
async function submitCredential(body: { upserts?: Record<string, Record<string, unknown>>; resets?: string[] }) {
  sys.saving = true
  sys.error = ''
  try {
    const res = await api.patchSysConfigs(body)
    const item = res.items.find((candidate) => candidate.key === 'extractor.bilibili')
    if (item) replaceSysItem(item)
    return true
  } catch (e) {
    if (e instanceof ApiError && e.fields.length) {
      for (const error of e.fields) placeError(error, describePatchError(error))
    } else {
      sys.error = friendlyError(e)
    }
    return false
  } finally {
    sys.saving = false
  }
}

async function saveCredential() {
  const value = sys.credValue.trim()
  if (!value || sys.saving) return
  if (!(await submitCredential({ upserts: { 'extractor.bilibili': { sessdata: value } } }))) return
  cancelCredential()
  toast('凭据已更新', 'ok')
}

async function clearCredential() {
  if (sys.saving) return
  const clear = await confirmDialog({
    title: '清除凭据',
    message: '清除已配置的 SESSDATA？依赖登录的 B 站字幕与空间列表会立即失效。',
    confirmText: '清除凭据',
    danger: true,
  })
  if (!clear) return
  if (await submitCredential({ resets: ['extractor.bilibili'] })) toast('凭据已清除', 'ok')
}

async function refresh(): Promise<boolean> {
  if (isDirty()) {
    const reload = await confirmDialog({
      title: '未保存的运行配置',
      message: '运行配置页有未保存的修改，刷新会丢弃这些改动。',
      confirmText: '丢弃并刷新',
      danger: true,
    })
    if (!reload) return false
  }
  await loadSys()
  return true
}

defineExpose({ isDirty, discard, refresh, busy })

onMounted(() => {
  void loadSys()
})
</script>

<template>
  <AlertBanner v-if="sys.error" tone="err">
    <span>{{ sys.error }}</span>
    <Button type="button" variant="link" size="inline" @click="loadSys">重试</Button>
  </AlertBanner>

  <div v-if="sys.loading && !sys.items.length" class="grid gap-2.5" aria-busy="true">
    <Skeleton v-for="i in 4" :key="i" class="h-[148px] rounded-[14px]" />
  </div>

  <div v-if="sys.items.length" class="grid grid-cols-1 gap-3.5" :class="{ 'pb-16': sysDirtyCount > 0 }">
    <Card v-for="group in SYS_GROUPS" :key="group.id" class="min-w-0 px-5 py-[18px] max-[760px]:p-4">
      <header class="grid gap-1 pb-3.5">
        <h2 class="m-0 text-[15px] leading-[1.3] font-semibold">{{ group.title }}</h2>
        <p class="m-0 text-[12.5px] leading-normal text-muted-foreground">{{ group.desc }}</p>
      </header>

      <div v-if="group.variant === 'ratelimit'">
        <div
          aria-hidden="true"
          class="grid grid-cols-[minmax(0,1fr)_56px_138px_138px] items-center gap-x-3 pb-2 text-[11px] font-medium tracking-[0.04em] text-muted-foreground max-[960px]:hidden"
        >
          <span>作用域</span>
          <span class="text-center">启用</span>
          <span class="text-right">次数上限</span>
          <span class="text-right">时间窗口</span>
        </div>

        <div
          v-for="row in group.rows"
          :key="row.key"
          class="border-t border-border py-3.5 last:pb-0.5"
        >
          <div class="grid grid-cols-[minmax(0,1fr)_56px_138px_138px] items-center gap-x-3 gap-y-2.5 max-[960px]:grid-cols-[auto_142px_142px] max-[960px]:justify-between max-[760px]:grid-cols-[auto_minmax(0,1fr)_minmax(0,1fr)] max-[760px]:gap-2.5">
            <div class="grid min-w-0 gap-1 max-[960px]:col-span-full">
              <div class="flex flex-wrap items-center gap-2">
                <strong class="text-[13.5px] font-semibold text-foreground">{{ row.title }}</strong>
                <code class="rounded-[5px] border border-border bg-secondary px-1.5 py-px font-mono text-[11px] text-muted-foreground">{{ row.key }}</code>
                <Badge v-if="rowOverridden(row.key)" variant="brand">已自定义</Badge>
                <Badge v-else-if="sys.resets.includes(row.key)" variant="warn">待恢复默认</Badge>
              </div>
              <p class="m-0 flex flex-wrap items-baseline gap-x-2.5 gap-y-1 text-xs leading-relaxed text-muted-foreground">
                <span>{{ row.desc }}</span>
                <span class="inline-flex items-baseline gap-1.5 text-[11.5px] opacity-90">
                  默认 {{ defaultSummary(row.key) }}
                  <Button
                    v-if="canResetRow(row.key)"
                    type="button"
                    variant="link"
                    size="inline"
                    class="text-[11.5px]"
                    :disabled="busy"
                    @click="resetSysKey(row.key)"
                  >
                    恢复默认
                  </Button>
                  <Button
                    v-else-if="sys.resets.includes(row.key)"
                    type="button"
                    variant="link"
                    size="inline"
                    class="text-[11.5px]"
                    :disabled="busy"
                    @click="undoReset(row.key)"
                  >
                    撤销
                  </Button>
                </span>
              </p>
            </div>

            <div class="flex justify-center max-[960px]:mr-auto max-[960px]:justify-start">
              <ToggleSwitch
                :model-value="!ratelimitOff(sys.draft[row.key])"
                :aria-label="row.title + '限流'"
                :disabled="busy"
                @update:model-value="setSysRatelimit(row.key, $event)"
              />
            </div>

            <label
              :class="[
                boxClass({
                  dirty: !ratelimitOff(sys.draft[row.key]) && fieldDirty(row.key, 'limit'),
                  invalid: Boolean(fieldError(row.key, 'limit')),
                  disabled: busy || ratelimitOff(sys.draft[row.key]),
                }),
                'w-full max-[960px]:w-[142px] max-[760px]:w-full',
              ]"
            >
              <span class="mr-1.5 hidden text-[11px] whitespace-nowrap text-muted-foreground select-none max-[960px]:inline">上限</span>
              <input
                type="number"
                min="0"
                step="1"
                inputmode="numeric"
                class="w-full min-w-0 flex-1 bg-transparent text-right text-[13px] text-foreground tabular-nums outline-none [appearance:textfield] [&::-webkit-inner-spin-button]:appearance-none [&::-webkit-outer-spin-button]:appearance-none"
                :value="textValue(row.key, 'limit')"
                :aria-label="row.title + '次数上限'"
                :aria-invalid="Boolean(fieldError(row.key, 'limit'))"
                :disabled="busy || ratelimitOff(sys.draft[row.key])"
                @input="onSysInput(row.key, 'limit', $event)"
                @keydown.enter.prevent="saveSys"
              >
              <span class="ml-1.5 text-[11.5px] whitespace-nowrap text-muted-foreground select-none">{{ fieldUnit(row.key, "limit") }}</span>
            </label>

            <label
              :class="[
                boxClass({
                  dirty: !ratelimitOff(sys.draft[row.key]) && fieldDirty(row.key, 'window_sec'),
                  invalid: Boolean(fieldError(row.key, 'window_sec')),
                  disabled: busy || ratelimitOff(sys.draft[row.key]),
                }),
                'w-full max-[960px]:w-[142px] max-[760px]:w-full',
              ]"
            >
              <span class="mr-1.5 hidden text-[11px] whitespace-nowrap text-muted-foreground select-none max-[960px]:inline">窗口</span>
              <input
                type="number"
                min="1"
                step="1"
                inputmode="numeric"
                class="w-full min-w-0 flex-1 bg-transparent text-right text-[13px] text-foreground tabular-nums outline-none [appearance:textfield] [&::-webkit-inner-spin-button]:appearance-none [&::-webkit-outer-spin-button]:appearance-none"
                :value="textValue(row.key, 'window_sec')"
                :aria-label="row.title + '时间窗口'"
                :aria-invalid="Boolean(fieldError(row.key, 'window_sec'))"
                :disabled="busy || ratelimitOff(sys.draft[row.key])"
                @input="onSysInput(row.key, 'window_sec', $event)"
                @keydown.enter.prevent="saveSys"
              >
              <span class="ml-1.5 text-[11.5px] whitespace-nowrap text-muted-foreground select-none">{{ fieldUnit(row.key, "window_sec") }}</span>
            </label>
          </div>

          <div v-if="rowErrors(row.key).length" class="mt-2 grid justify-items-end gap-1 max-[760px]:justify-items-start" role="alert">
            <p v-for="msg in rowErrors(row.key)" :key="msg" class="m-0 text-xs text-err">{{ msg }}</p>
          </div>
        </div>
      </div>

      <div v-else-if="group.variant === 'credential'" class="border-t border-border py-3.5 last:pb-0.5">
        <div class="grid grid-cols-[minmax(0,1fr)_auto] items-center gap-x-8 gap-y-3 max-[760px]:grid-cols-1">
          <div class="grid min-w-0 gap-1">
            <div class="flex flex-wrap items-center gap-2">
              <strong class="text-[13.5px] font-semibold">{{ group.rows[0].title }}</strong>
              <code class="rounded-[5px] border border-border bg-secondary px-1.5 py-px font-mono text-[11px] text-muted-foreground">{{ group.rows[0].key }}</code>
            </div>
            <p class="m-0 flex flex-wrap items-baseline gap-x-2.5 gap-y-1 text-xs leading-relaxed text-muted-foreground">
              <span>{{ group.rows[0].desc }}</span>
              <span v-if="itemOf('extractor.bilibili')?.updatedAt" class="text-[11.5px] opacity-90">
                更新于 {{ fmtDay(itemOf("extractor.bilibili")?.updatedAt) }}
              </span>
            </p>
          </div>

          <div class="flex flex-wrap items-center justify-end gap-2 max-[760px]:justify-start">
            <Badge :variant="credentialConfigured(itemOf('extractor.bilibili')) ? 'ok' : 'default'">
              {{ credentialConfigured(itemOf("extractor.bilibili")) ? "已配置" : "未配置" }}
            </Badge>
            <Button v-if="!sys.credEditing" type="button" variant="outline" size="sm" :disabled="busy" @click="startCredential">
              {{ credentialConfigured(itemOf("extractor.bilibili")) ? "更新凭据" : "设置凭据" }}
            </Button>
            <Button
              v-if="!sys.credEditing && credentialConfigured(itemOf('extractor.bilibili'))"
              type="button"
              variant="danger-outline"
              size="sm"
              :disabled="busy"
              @click="clearCredential"
            >
              清除
            </Button>
          </div>
        </div>

        <form v-if="sys.credEditing" class="mt-3 flex items-center gap-2.5 max-[760px]:flex-wrap" @submit.prevent="saveCredential">
          <Input
            ref="credInputEl"
            v-model="sys.credValue"
            class="min-w-0 flex-1 font-mono text-xs max-[760px]:basis-full"
            :class="sys.credValue ? 'secret-disc' : ''"
            type="text"
            autocomplete="off"
            autocorrect="off"
            autocapitalize="off"
            spellcheck="false"
            data-1p-ignore
            data-lpignore="true"
            data-form-type="other"
            placeholder="粘贴新的 Bilibili SESSDATA 值（回车保存，Esc 取消）"
            aria-label="SESSDATA"
            :disabled="sys.saving"
            @keydown.esc.prevent="cancelCredential"
          />
          <div class="flex items-center gap-2 max-[760px]:w-full max-[760px]:justify-end">
            <Button type="button" variant="outline" size="sm" :disabled="sys.saving" @click="cancelCredential">取消</Button>
            <Button type="submit" size="sm" :disabled="sys.saving || !sys.credValue.trim()">
              {{ sys.saving ? "保存中…" : "保存凭据" }}
            </Button>
          </div>
        </form>

        <div v-if="rowError('extractor.bilibili')" class="mt-2 grid justify-items-end gap-1 max-[760px]:justify-items-start" role="alert">
          <p class="m-0 text-xs text-err">{{ rowError("extractor.bilibili") }}</p>
        </div>
      </div>

      <div v-else>
        <div
          v-for="row in group.rows"
          :key="row.key"
          class="border-t border-border py-3.5 last:pb-0.5"
        >
          <div
            class="grid items-center gap-x-8 gap-y-3"
            :class="
              hasStringField(row.key)
                ? 'grid-cols-1'
                : specOfKey(row.key).length >= 3
                  ? 'grid-cols-[minmax(240px,1fr)_auto] max-[1080px]:grid-cols-1'
                  : 'grid-cols-[minmax(220px,1fr)_auto] max-[760px]:grid-cols-1'
            "
          >
            <div class="grid min-w-0 gap-1">
              <div class="flex flex-wrap items-center gap-2">
                <strong class="text-[13.5px] font-semibold">{{ row.title }}</strong>
                <code class="rounded-[5px] border border-border bg-secondary px-1.5 py-px font-mono text-[11px] text-muted-foreground">{{ row.key }}</code>
                <Badge v-if="rowOverridden(row.key)" variant="brand">已自定义</Badge>
                <Badge v-else-if="sys.resets.includes(row.key)" variant="warn">待恢复默认</Badge>
              </div>
              <p class="m-0 flex flex-wrap items-baseline gap-x-2.5 gap-y-1 text-xs leading-relaxed text-muted-foreground">
                <span>{{ row.desc }}</span>
                <span class="inline-flex items-baseline gap-1.5 text-[11.5px] opacity-90">
                  默认 {{ defaultSummary(row.key) }}
                  <Button
                    v-if="canResetRow(row.key)"
                    type="button"
                    variant="link"
                    size="inline"
                    class="text-[11.5px]"
                    :disabled="busy"
                    @click="resetSysKey(row.key)"
                  >
                    恢复默认
                  </Button>
                  <Button
                    v-else-if="sys.resets.includes(row.key)"
                    type="button"
                    variant="link"
                    size="inline"
                    class="text-[11.5px]"
                    :disabled="busy"
                    @click="undoReset(row.key)"
                  >
                    撤销
                  </Button>
                </span>
              </p>
            </div>

            <div
              :class="
                hasStringField(row.key)
                  ? 'grid w-full gap-2'
                  : [
                      'flex max-w-full flex-wrap items-center justify-end gap-2',
                      specOfKey(row.key).length >= 3 ? 'max-[1080px]:justify-start' : 'max-[760px]:justify-start',
                    ]
              "
            >
              <template v-for="f in specOfKey(row.key)" :key="f.name">
                <div v-if="f.type === 'bool'" class="inline-flex items-center gap-2.5">
                  <span
                    class="text-xs font-medium"
                    :class="sys.draft[row.key]?.[f.name] ? 'text-brand' : 'text-muted-foreground'"
                  >
                    {{ sys.draft[row.key]?.[f.name] ? "已开启" : "已关闭" }}
                  </span>
                  <ToggleSwitch
                    :model-value="Boolean(sys.draft[row.key]?.[f.name])"
                    :aria-label="row.title"
                    :disabled="busy"
                    @update:model-value="setSysValue(row.key, f.name, $event)"
                  />
                </div>

                <label
                  v-else-if="f.type === 'string'"
                  :class="[
                    boxClass({
                      dirty: fieldDirty(row.key, f.name),
                      invalid: Boolean(fieldError(row.key, f.name)),
                      disabled: busy,
                    }),
                    'w-full',
                  ]"
                >
                  <span class="mr-2.5 w-[76px] shrink-0 text-[11.5px] whitespace-nowrap text-muted-foreground select-none">
                    {{ inlineLabel(row.key, f.name) }}
                  </span>
                  <input
                    type="text"
                    spellcheck="false"
                    autocomplete="off"
                    placeholder="留空表示不附加指令"
                    class="w-full min-w-0 flex-1 bg-transparent text-left font-mono text-[12.5px] text-foreground outline-none placeholder:font-sans placeholder:text-muted-foreground/60"
                    :value="textValue(row.key, f.name)"
                    :aria-label="fieldLabel(row.key, f.name)"
                    :aria-invalid="Boolean(fieldError(row.key, f.name))"
                    :disabled="busy"
                    @input="onSysInput(row.key, f.name, $event)"
                    @keydown.enter.prevent="saveSys"
                  >
                  <button
                    v-if="!fieldDefault(row.key, f.name)"
                    type="button"
                    class="ml-2 shrink-0 rounded px-1.5 py-0.5 text-[11.5px] text-brand transition-colors hover:bg-brand/10 disabled:pointer-events-none disabled:opacity-45"
                    :title="'恢复默认：' + defaultFieldText(row.key, f.name)"
                    :aria-label="'恢复' + fieldLabel(row.key, f.name) + '默认值'"
                    :disabled="busy"
                    @click.stop.prevent="resetSysField(row.key, f.name)"
                  >
                    恢复默认
                  </button>
                </label>

                <label
                  v-else
                  :class="[
                    boxClass({
                      dirty: fieldDirty(row.key, f.name),
                      invalid: Boolean(fieldError(row.key, f.name)),
                      disabled: busy,
                    }),
                    specOfKey(row.key).length > 1 ? 'w-[146px]' : 'w-[138px]',
                  ]"
                >
                  <span v-if="specOfKey(row.key).length > 1" class="mr-1.5 text-[11.5px] whitespace-nowrap text-muted-foreground select-none">
                    {{ inlineLabel(row.key, f.name) }}
                  </span>
                  <input
                    type="number"
                    :min="f.min"
                    :max="f.max"
                    :step="f.step"
                    :inputmode="f.type === 'float' ? 'decimal' : 'numeric'"
                    class="w-full min-w-0 flex-1 bg-transparent text-right text-[13px] text-foreground tabular-nums outline-none [appearance:textfield] [&::-webkit-inner-spin-button]:appearance-none [&::-webkit-outer-spin-button]:appearance-none"
                    :value="textValue(row.key, f.name)"
                    :aria-label="fieldLabel(row.key, f.name)"
                    :aria-invalid="Boolean(fieldError(row.key, f.name))"
                    :disabled="busy"
                    @input="onSysInput(row.key, f.name, $event)"
                    @keydown.enter.prevent="saveSys"
                  >
                  <span v-if="fieldUnit(row.key, f.name)" class="ml-1.5 text-[11.5px] whitespace-nowrap text-muted-foreground select-none">
                    {{ fieldUnit(row.key, f.name) }}
                  </span>
                </label>
              </template>
            </div>
          </div>

          <div v-if="rowErrors(row.key).length" class="mt-2 grid justify-items-end gap-1 max-[760px]:justify-items-start" role="alert">
            <p v-for="msg in rowErrors(row.key)" :key="msg" class="m-0 text-xs text-err">{{ msg }}</p>
          </div>
        </div>
      </div>
    </Card>

    <div v-if="sysDirtyCount" class="pointer-events-none sticky bottom-4 z-30 flex justify-center pt-1">
      <div
        role="region"
        aria-label="未保存的配置修改"
        class="pointer-events-auto flex flex-wrap items-center justify-between gap-4 rounded-[12px] border border-brand/40 bg-[image:var(--banner-bg)] py-2 pr-2.5 pl-4 shadow-[var(--modal-shadow)] backdrop-blur-[14px] max-[760px]:w-full max-[760px]:gap-2.5"
      >
        <span class="inline-flex items-center gap-2 text-[13px] text-foreground">
          <i class="size-2 rounded-full bg-warn shadow-[0_0_0_3px_color-mix(in_oklab,var(--warn)_22%,transparent)]" aria-hidden="true" />
          <strong>{{ sysDirtyCount }}</strong> 项配置待保存
        </span>
        <div class="flex items-center gap-2">
          <Button type="button" variant="ghost" size="sm" :disabled="sys.saving" @click="discard">放弃修改</Button>
          <Button type="button" size="sm" :disabled="sys.saving" @click="saveSys">
            <LoaderCircle v-if="sys.saving" class="animate-spin" :size="14" />
            <Save v-else :size="14" />
            {{ sys.saving ? "保存中…" : "保存更改" }}
          </Button>
        </div>
      </div>
    </div>
  </div>
</template>
