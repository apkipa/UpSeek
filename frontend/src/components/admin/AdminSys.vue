<script setup lang="ts">
import { computed, nextTick, onMounted, reactive, ref } from 'vue'
import { api, ApiError, type SysConfigItem, type SysFieldSpec, type SysPatchError } from '../../api'
import {
  SYS_GROUPS,
  type SysDraft,
  buildPatch,
  credentialConfigured,
  defaultSummaryText,
  defaultsOf,
  describePatchError,
  dirtyKeys,
  draftOf,
  fieldLabel,
  fieldUnit,
  inlineLabel,
  isFieldDirty,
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
import ToggleSwitch from '../ToggleSwitch.vue'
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

function textValue(key: string, field: string): string {
  const value = sys.draft[key]?.[field]
  return typeof value === 'string' ? value : ''
}

const credInputEl = ref<HTMLInputElement | HTMLInputElement[] | null>(null)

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

function rowOverridden(key: string): boolean {
  return Boolean(itemOf(key)?.isOverridden) && !sys.resets.includes(key)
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

async function refresh() {
  if (isDirty()) {
    const reload = await confirmDialog({
      title: '未保存的运行配置',
      message: '运行配置页有未保存的修改，刷新会丢弃这些改动。',
      confirmText: '丢弃并刷新',
      danger: true,
    })
    if (!reload) return
  }
  await loadSys()
}

defineExpose({ isDirty, discard, refresh, busy })

onMounted(() => {
  void loadSys()
})
</script>

<template>
  <p v-if="sys.error" class="error sys-banner" role="alert">
    <span>{{ sys.error }}</span>
    <button type="button" class="link" @click="loadSys">重新加载</button>
  </p>
  <div v-if="sys.loading && !sys.items.length" class="skeleton-list" aria-busy="true">
    <div v-for="i in 4" :key="i" class="skeleton cfg-skeleton" />
  </div>

  <div v-if="sys.items.length" class="cfg" :class="{ 'has-save-bar': sysDirtyCount > 0 }">
    <section v-for="group in SYS_GROUPS" :key="group.id" class="card cfg-group">
      <header class="cfg-head">
        <h3>{{ group.title }}</h3>
        <p>{{ group.desc }}</p>
      </header>

      <div v-if="group.variant === 'ratelimit'" class="cfg-rl">
        <div class="cfg-rl-head" aria-hidden="true">
          <span>作用域</span>
          <span class="col-center">启用</span>
          <span class="col-right">次数上限</span>
          <span class="col-right">时间窗口</span>
        </div>
        <div
          v-for="row in group.rows"
          :key="row.key"
          class="cfg-rl-item"
          :class="{
            'is-off': ratelimitOff(sys.draft[row.key]),
            'is-dirty': rowDirty(row.key),
          }"
        >
          <div class="cfg-rl-row">
            <div class="cfg-info">
              <div class="cfg-title-line">
                <strong>{{ row.title }}</strong>
                <code>{{ row.key }}</code>
                <span v-if="rowOverridden(row.key)" class="cfg-tag">已自定义</span>
                <span v-else-if="sys.resets.includes(row.key)" class="cfg-tag is-reset">待恢复默认</span>
              </div>
              <p class="cfg-desc-line">
                <span>{{ row.desc }}</span>
                <span class="cfg-meta">
                  默认 {{ defaultSummary(row.key) }}
                  <button
                    v-if="rowOverridden(row.key)"
                    type="button"
                    class="link cfg-reset-btn"
                    :disabled="busy"
                    @click="resetSysKey(row.key)"
                  >
                    恢复默认
                  </button>
                  <button
                    v-else-if="sys.resets.includes(row.key)"
                    type="button"
                    class="link cfg-reset-btn"
                    :disabled="busy"
                    @click="undoReset(row.key)"
                  >
                    撤销
                  </button>
                </span>
              </p>
            </div>

            <div class="cfg-rl-toggle">
              <ToggleSwitch
                :model-value="!ratelimitOff(sys.draft[row.key])"
                :aria-label="row.title + '限流'"
                :disabled="busy"
                @update:model-value="setSysRatelimit(row.key, $event)"
              />
            </div>

            <label
              class="cfg-box cfg-rl-limit"
              :class="{
                dirty: !ratelimitOff(sys.draft[row.key]) && fieldDirty(row.key, 'limit'),
                invalid: Boolean(fieldError(row.key, 'limit')),
                disabled: busy || ratelimitOff(sys.draft[row.key]),
              }"
            >
              <span class="cfg-box-prefix rl-mobile-prefix">上限</span>
              <input
                type="number"
                min="0"
                step="1"
                inputmode="numeric"
                :value="textValue(row.key, 'limit')"
                :aria-label="row.title + '次数上限'"
                :aria-invalid="Boolean(fieldError(row.key, 'limit'))"
                :disabled="busy || ratelimitOff(sys.draft[row.key])"
                @input="onSysInput(row.key, 'limit', $event)"
                @keydown.enter.prevent="saveSys"
              />
              <span class="cfg-box-unit">{{ fieldUnit(row.key, 'limit') }}</span>
            </label>

            <label
              class="cfg-box cfg-rl-window"
              :class="{
                dirty: !ratelimitOff(sys.draft[row.key]) && fieldDirty(row.key, 'window_sec'),
                invalid: Boolean(fieldError(row.key, 'window_sec')),
                disabled: busy || ratelimitOff(sys.draft[row.key]),
              }"
            >
              <span class="cfg-box-prefix rl-mobile-prefix">窗口</span>
              <input
                type="number"
                min="1"
                step="1"
                inputmode="numeric"
                :value="textValue(row.key, 'window_sec')"
                :aria-label="row.title + '时间窗口'"
                :aria-invalid="Boolean(fieldError(row.key, 'window_sec'))"
                :disabled="busy || ratelimitOff(sys.draft[row.key])"
                @input="onSysInput(row.key, 'window_sec', $event)"
                @keydown.enter.prevent="saveSys"
              />
              <span class="cfg-box-unit">{{ fieldUnit(row.key, 'window_sec') }}</span>
            </label>
          </div>

          <div v-if="rowErrors(row.key).length" class="cfg-row-errors" role="alert">
            <p v-for="msg in rowErrors(row.key)" :key="msg" class="cfg-err">{{ msg }}</p>
          </div>
        </div>
      </div>

      <div v-else-if="group.variant === 'credential'" class="cfg-cred">
        <div class="cfg-row">
          <div class="cfg-info">
            <div class="cfg-title-line">
              <strong>{{ group.rows[0].title }}</strong>
              <code>{{ group.rows[0].key }}</code>
            </div>
            <p class="cfg-desc-line">
              <span>{{ group.rows[0].desc }}</span>
              <span v-if="itemOf('extractor.bilibili')?.updatedAt" class="cfg-meta">
                更新于 {{ fmtDay(itemOf('extractor.bilibili')?.updatedAt) }}
              </span>
            </p>
          </div>
          <div class="cfg-ctl">
            <div class="cfg-ctl-line">
              <span class="badge" :class="{ ok: credentialConfigured(itemOf('extractor.bilibili')) }">
                {{ credentialConfigured(itemOf('extractor.bilibili')) ? '已配置' : '未配置' }}
              </span>
              <button v-if="!sys.credEditing" type="button" :disabled="busy" @click="startCredential">
                {{ credentialConfigured(itemOf('extractor.bilibili')) ? '更新凭据' : '设置凭据' }}
              </button>
              <button
                v-if="!sys.credEditing && credentialConfigured(itemOf('extractor.bilibili'))"
                type="button"
                class="danger"
                :disabled="busy"
                @click="clearCredential"
              >
                清除
              </button>
            </div>
          </div>
        </div>

        <form v-if="sys.credEditing" class="cfg-cred-drawer" @submit.prevent="saveCredential">
          <input
            ref="credInputEl"
            v-model="sys.credValue"
            class="cfg-secret-input"
            type="password"
            autocomplete="new-password"
            placeholder="粘贴新的 Bilibili SESSDATA 值（回车保存，Esc 取消）"
            aria-label="SESSDATA"
            :disabled="sys.saving"
            @keydown.esc.prevent="cancelCredential"
          />
          <div class="cfg-cred-actions">
            <button type="button" :disabled="sys.saving" @click="cancelCredential">取消</button>
            <button type="submit" class="primary" :disabled="sys.saving || !sys.credValue.trim()">
              {{ sys.saving ? '保存中…' : '保存凭据' }}
            </button>
          </div>
        </form>
        <div v-if="rowError('extractor.bilibili')" class="cfg-row-errors" role="alert">
          <p class="cfg-err">{{ rowError('extractor.bilibili') }}</p>
        </div>
      </div>

      <div v-else class="cfg-list">
        <div
          v-for="row in group.rows"
          :key="row.key"
          class="cfg-item"
          :class="{ 'is-dirty': rowDirty(row.key) }"
        >
          <div class="cfg-row">
            <div class="cfg-info">
              <div class="cfg-title-line">
                <strong>{{ row.title }}</strong>
                <code>{{ row.key }}</code>
                <span v-if="rowOverridden(row.key)" class="cfg-tag">已自定义</span>
                <span v-else-if="sys.resets.includes(row.key)" class="cfg-tag is-reset">待恢复默认</span>
              </div>
              <p class="cfg-desc-line">
                <span>{{ row.desc }}</span>
                <span class="cfg-meta">
                  默认 {{ defaultSummary(row.key) }}
                  <button
                    v-if="rowOverridden(row.key)"
                    type="button"
                    class="link cfg-reset-btn"
                    :disabled="busy"
                    @click="resetSysKey(row.key)"
                  >
                    恢复默认
                  </button>
                  <button
                    v-else-if="sys.resets.includes(row.key)"
                    type="button"
                    class="link cfg-reset-btn"
                    :disabled="busy"
                    @click="undoReset(row.key)"
                  >
                    撤销
                  </button>
                </span>
              </p>
            </div>

            <div class="cfg-ctl">
              <div class="cfg-ctl-line">
                <template v-for="f in specOfKey(row.key)" :key="f.name">
                  <div v-if="f.type === 'bool'" class="cfg-switch-wrap">
                    <span class="cfg-switch-state" :class="{ on: Boolean(sys.draft[row.key]?.[f.name]) }">
                      {{ sys.draft[row.key]?.[f.name] ? '已开启' : '已关闭' }}
                    </span>
                    <ToggleSwitch
                      :model-value="Boolean(sys.draft[row.key]?.[f.name])"
                      :aria-label="row.title"
                      :disabled="busy"
                      @update:model-value="setSysValue(row.key, f.name, $event)"
                    />
                  </div>

                  <label
                    v-else
                    class="cfg-box"
                    :class="{
                      'is-pair': specOfKey(row.key).length > 1,
                      dirty: fieldDirty(row.key, f.name),
                      invalid: Boolean(fieldError(row.key, f.name)),
                      disabled: busy,
                    }"
                  >
                    <span v-if="specOfKey(row.key).length > 1" class="cfg-box-prefix">
                      {{ inlineLabel(row.key, f.name) }}
                    </span>
                    <input
                      type="number"
                      :min="f.min"
                      :max="f.max"
                      :step="f.step"
                      inputmode="numeric"
                      :value="textValue(row.key, f.name)"
                      :aria-label="fieldLabel(row.key, f.name)"
                      :aria-invalid="Boolean(fieldError(row.key, f.name))"
                      :disabled="busy"
                      @input="onSysInput(row.key, f.name, $event)"
                      @keydown.enter.prevent="saveSys"
                    />
                    <span v-if="fieldUnit(row.key, f.name)" class="cfg-box-unit">
                      {{ fieldUnit(row.key, f.name) }}
                    </span>
                  </label>
                </template>
              </div>
            </div>
          </div>

          <div v-if="rowErrors(row.key).length" class="cfg-row-errors" role="alert">
            <p v-for="msg in rowErrors(row.key)" :key="msg" class="cfg-err">{{ msg }}</p>
          </div>
        </div>
      </div>
    </section>

    <div v-if="sysDirtyCount" class="save-dock">
      <div class="save-bar" role="region" aria-label="未保存的配置修改">
        <span class="save-count">
          <i class="save-dot" aria-hidden="true" />
          <strong>{{ sysDirtyCount }}</strong> 项配置待保存
        </span>
        <div class="save-actions">
          <button type="button" class="ghost" :disabled="sys.saving" @click="discard">放弃修改</button>
          <button type="button" class="primary" :disabled="sys.saving" @click="saveSys">
            <LoaderCircle v-if="sys.saving" class="spin" :size="14" />
            <Save v-else :size="14" />
            {{ sys.saving ? '保存中…' : '保存更改' }}
          </button>
        </div>
      </div>
    </div>
  </div>
</template>

<style scoped>
.link { background: none; border: none; color: var(--accent); cursor: pointer; padding: 0 4px; }
.skeleton-list { display: grid; gap: 8px; }
/* Settings groups: two-column rows (copy + metadata on the left, right-anchored
   unified control shells on the right) so controls never float in mid-card with
   dead whitespace to their right, and every card shares one right edge. */
.sys-banner {
  display: flex; align-items: center; justify-content: space-between; gap: 12px;
  margin: 0; padding: 10px 14px; border-radius: 10px;
  border: 1px solid rgba(255, 122, 138, .28); background: rgba(255, 122, 138, .08);
  font-size: 13px;
}
.cfg-skeleton { height: 148px; border-radius: 14px; }
.cfg { display: grid; grid-template-columns: minmax(0, 1fr); gap: 14px; }
.cfg.has-save-bar { padding-bottom: 64px; }
.cfg-group { min-width: 0; padding: 18px 20px; }
.cfg-head { display: grid; gap: 4px; padding-bottom: 14px; }
.cfg-head h3 { margin: 0; font-size: 15px; font-weight: 650; line-height: 1.3; }
.cfg-head p { margin: 0; font-size: 12.5px; line-height: 1.5; color: var(--muted); }

.cfg-item,
.cfg-rl-item,
.cfg-cred {
  border-top: 1px solid var(--line);
  padding: 14px 0;
}
.cfg-list > .cfg-item:last-child,
.cfg-rl > .cfg-rl-item:last-child,
.cfg-group > .cfg-cred:last-child {
  padding-bottom: 2px;
}

.cfg-row {
  display: grid;
  grid-template-columns: minmax(0, 1fr) auto;
  gap: 12px 32px;
  align-items: center;
}

.cfg-info { display: grid; gap: 4px; min-width: 0; }
.cfg-title-line { display: flex; flex-wrap: wrap; align-items: center; gap: 6px 8px; min-width: 0; }
.cfg-title-line strong { font-size: 13.5px; font-weight: 600; line-height: 1.35; color: var(--text); }
.cfg-item.is-dirty .cfg-title-line strong::after,
.cfg-rl-item.is-dirty .cfg-title-line strong::after {
  content: ''; display: inline-block; width: 6px; height: 6px; margin-left: 6px;
  border-radius: 50%; background: var(--accent); vertical-align: 2px;
}
.cfg-title-line code {
  font-family: ui-monospace, SFMono-Regular, Consolas, monospace;
  font-size: 11.5px; line-height: 1.3; color: var(--muted); opacity: .78;
}
.cfg-tag {
  display: inline-flex; align-items: center; height: 20px; padding: 0 7px;
  border-radius: 999px; font-size: 11px; font-weight: 500;
  color: var(--accent); background: var(--accent-soft);
  border: 1px solid rgba(124, 150, 255, .24);
}
.cfg-tag.is-reset {
  color: var(--warn); background: rgba(242, 193, 92, .1);
  border-color: rgba(242, 193, 92, .3);
}

.cfg-desc-line {
  margin: 0; font-size: 12.5px; line-height: 1.55; color: var(--muted);
  display: flex; flex-wrap: wrap; align-items: center; gap: 4px 8px;
}
.cfg-meta {
  display: inline-flex; align-items: center; gap: 6px;
  padding: 1px 7px; border-radius: 6px;
  background: var(--chip-bg); border: 1px solid var(--line);
  font-size: 11.5px; line-height: 1.45; color: var(--muted);
  font-variant-numeric: tabular-nums;
}
.cfg-reset-btn { font-size: 12px; padding: 0; line-height: inherit; }

.cfg-ctl { display: flex; justify-content: flex-end; min-width: 0; }
.cfg-ctl-line { display: flex; flex-wrap: wrap; align-items: center; justify-content: flex-end; gap: 8px 10px; }

/* Unified 36px composite numeric input shell: prefix, tabular right-aligned
   number without browser spin arrows, and unit suffix share one border & focus ring. */
.cfg-box {
  display: inline-flex; align-items: center; gap: 6px;
  height: var(--ctl-h); width: 124px; padding: 0 11px;
  border: 1px solid var(--line); border-radius: var(--ctl-radius);
  background: var(--input-bg);
  cursor: text;
  transition: border-color .16s ease, box-shadow .16s ease, background .16s ease, opacity .16s ease;
}
.cfg-box.is-pair { width: 142px; }
.cfg-box:hover:not(.disabled) { border-color: var(--line-strong); }
.cfg-box:focus-within:not(.disabled) {
  border-color: rgba(124, 150, 255, .72);
  box-shadow: 0 0 0 3px var(--accent-soft);
  background: var(--panel-2);
}
.cfg-box.dirty:not(.disabled) {
  border-color: rgba(124, 150, 255, .62);
  box-shadow: 0 0 0 3px var(--accent-soft);
}
/* Invalid wins over dirty and focus so rings never stack two colours. */
.cfg-box.invalid,
.cfg-box.invalid.dirty,
.cfg-box.invalid:focus-within {
  border-color: rgba(255, 122, 138, .68);
  box-shadow: 0 0 0 3px rgba(255, 122, 138, .14);
}
.cfg-box.disabled { opacity: .48; cursor: not-allowed; background: var(--panel-2); }

.cfg-box input {
  flex: 1 1 auto; min-width: 0; width: 100%; height: 100%;
  padding: 0; border: 0; border-radius: 0; background: transparent; box-shadow: none;
  text-align: right; font-size: 13.5px; font-weight: 500; color: var(--text);
  font-variant-numeric: tabular-nums;
  appearance: textfield; -moz-appearance: textfield;
}
.cfg-box input:hover,
.cfg-box input:focus { border: 0; box-shadow: none; background: transparent; outline: none; }
.cfg-box input:disabled { opacity: 1; cursor: not-allowed; }
.cfg-box input::-webkit-outer-spin-button,
.cfg-box input::-webkit-inner-spin-button {
  -webkit-appearance: none; margin: 0;
}
.cfg-box-prefix,
.cfg-box-unit {
  flex: 0 0 auto; font-size: 12px; color: var(--muted); user-select: none; white-space: nowrap;
}
.rl-mobile-prefix { display: none; }

.cfg-switch-wrap {
  display: inline-flex; align-items: center; gap: 10px;
  min-height: var(--ctl-h);
}
.cfg-switch-state { font-size: 12.5px; color: var(--muted); user-select: none; }
.cfg-switch-state.on { color: var(--text); font-weight: 500; }

/* Ratelimit grid shares the exact same card edges, typography, and .cfg-box
   control shells; its right-most column sits flush with the card edge. */
.cfg-rl-head,
.cfg-rl-row {
  display: grid;
  grid-template-columns: minmax(0, 1fr) 56px 124px 124px;
  gap: 16px;
  align-items: center;
}
.cfg-rl-head {
  padding: 8px 0 10px;
  border-top: 1px solid var(--line);
  font-size: 11.5px; font-weight: 500; color: var(--muted);
}
.cfg-rl-head .col-center { text-align: center; }
.cfg-rl-head .col-right { text-align: right; padding-right: 2px; }
.cfg-rl-toggle { display: flex; justify-content: center; align-items: center; min-height: var(--ctl-h); }
.cfg-rl-limit,
.cfg-rl-window { justify-self: end; }
.cfg-rl-item.is-off .cfg-info { opacity: .66; }

/* Row-level validation messages sit directly beneath the offending control. */
.cfg-row-errors {
  display: grid; gap: 3px; justify-items: end; margin-top: 6px;
}
.cfg-err { margin: 0; font-size: 12px; line-height: 1.4; color: var(--err); }

/* Credential drawer expands cleanly beneath the row across the full card width. */
.cfg-cred-drawer {
  display: flex; align-items: center; gap: 8px;
  margin-top: 12px; padding: 10px 12px;
  border: 1px solid var(--line); border-radius: 10px;
  background: var(--panel-2);
}
.cfg-secret-input { flex: 1 1 auto; min-width: 0; }
.cfg-cred-actions { display: flex; align-items: center; gap: 8px; flex: 0 0 auto; }

/* Centered floating capsule bar: compact enough not to wall off the page, while
   .cfg.has-save-bar reserves bottom clearance so the last card is never covered. */
.save-dock {
  position: sticky; bottom: 18px; z-index: 20;
  display: flex; justify-content: center;
  pointer-events: none;
}
.save-bar {
  pointer-events: auto;
  display: flex; align-items: center; justify-content: space-between; gap: 20px;
  width: min(500px, 100%);
  padding: 8px 10px 8px 16px;
  border: 1px solid var(--line-strong); border-radius: 13px;
  background: var(--panel-glass);
  backdrop-filter: blur(16px); -webkit-backdrop-filter: blur(16px);
  box-shadow: 0 14px 36px rgba(0, 0, 0, .24);
}
.save-count {
  display: inline-flex; align-items: center; gap: 8px;
  font-size: 13px; color: var(--muted); white-space: nowrap;
  font-variant-numeric: tabular-nums;
}
.save-count strong { color: var(--text); font-weight: 650; }
.save-dot {
  width: 7px; height: 7px; border-radius: 50%;
  background: var(--accent); box-shadow: 0 0 0 3px var(--accent-soft);
}
.save-actions { display: flex; align-items: center; gap: 8px; }
code { color: var(--muted); }
.error { color: var(--err); }
.danger { border-color: rgba(226, 86, 79, .55); color: var(--err); }

@media (max-width: 960px) {
  .cfg-rl-head { display: none; }
  .cfg-rl-row {
    grid-template-columns: auto 142px 142px;
    grid-template-areas:
      'info info info'
      'toggle limit window';
    justify-content: space-between;
    row-gap: 10px;
  }
  .cfg-rl-row .cfg-info { grid-area: info; }
  .cfg-rl-toggle { grid-area: toggle; justify-content: flex-start; margin-right: auto; }
  .cfg-rl-limit { grid-area: limit; width: 142px; }
  .cfg-rl-window { grid-area: window; width: 142px; }
  .rl-mobile-prefix { display: inline; }
}

@media (max-width: 760px) {
  .cfg-group { padding: 16px; }
  .cfg-row {
    grid-template-columns: minmax(0, 1fr);
    gap: 10px;
  }
  .cfg-ctl { justify-content: flex-start; }
  .cfg-ctl-line { justify-content: flex-start; }
  .cfg-row-errors { justify-items: start; }
  .cfg-rl-row {
    grid-template-columns: auto minmax(0, 1fr) minmax(0, 1fr);
    gap: 10px;
  }
  .cfg-rl-limit,
  .cfg-rl-window { width: 100%; justify-self: stretch; }
  .cfg-cred-drawer { flex-wrap: wrap; }
  .cfg-secret-input { flex-basis: 100%; }
  .cfg-cred-actions { width: 100%; justify-content: flex-end; }
  .save-bar { width: 100%; gap: 10px; padding: 8px 10px 8px 12px; }
}
</style>
