<script setup lang="ts">
import { computed, nextTick, onMounted, onUnmounted, reactive, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { ADMIN_SECTIONS, type AdminSection } from '../routes'
import {
  api,
  ApiError,
  type AIConfigMap,
  type AIConfigName,
  type ProviderConfig,
  type SysConfigItem,
  type SysFieldSpec,
  type SysPatchError,
  type SysUser,
} from '../api'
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
} from '../adminConfig'
import { friendlyError } from '../errors'
import { toast } from '../toast'
import { confirmDialog, promptDialog } from '../dialog'
import { fmtDay } from '../dates'
import ToggleSwitch from '../components/ToggleSwitch.vue'
import Pager from '../components/Pager.vue'
import { Settings2, Users, Cpu, SlidersHorizontal, RefreshCw, LoaderCircle, UserPlus, Search as SearchIcon, PlugZap, Save } from '@lucide/vue'

// 子页在路由里（/admin/users|ai|sys）：刷新、回退和分享链接都落回同一块内容。
const route = useRoute()
const router = useRouter()
const tab = computed<AdminSection>(() => {
  const section = route.params.section as AdminSection | undefined
  return section && ADMIN_SECTIONS.includes(section) ? section : 'users'
})

// Tabs load lazily: opening the user page must not fire nine config probes
// whose 404s are the normal "not configured" signal.
const aiLoaded = ref(false)
const me = ref<{ id: number } | null>(null)
// If /auth/me fails we cannot prove which row is the current account. Lock all
// edits rather than risk demoting or disabling the only remaining admin.
const selfUnknown = ref(false)

const users = ref<SysUser[]>([])
const usersLoading = ref(false)
const usersError = ref('')
const usersNotice = ref('')
const creating = ref(false)
const savingId = ref(0)
const usersQuery = ref('')
const usersPage = ref(1)
const usersTotal = ref(0)
const usersSize = 20
const selectedUser = ref<SysUser | null>(null)
const newPassword = ref('')
const resettingPassword = ref(false)
const revokingUser = ref(false)
const deletingUser = ref(false)
const newUser = reactive({ username: '', password: '', role: 'MEMBER' })
let usersDebounce: number | undefined
let usersSeq = 0
// Original row values drive a partial PATCH: sending an unchanged role makes the
// backend revoke that user's session for no reason.
const userSaved = reactive<Record<number, { status: string; role: string }>>({})

function isCurrent(u: SysUser) {
  return me.value?.id === u.id
}

function isLocked(u: SysUser) {
  return selfUnknown.value || isCurrent(u)
}

function userDirty(u: SysUser) {
  const saved = userSaved[u.id]
  if (!saved) return false
  return saved.status !== u.status || saved.role !== u.role
}

async function loadUsers(page = usersPage.value, force = false) {
  // Reloading the table replaces edited rows with server values; do not throw
  // away a pending role/status change without asking. Explicit actions that
  // already replaced the row (create/delete) pass force.
  if (!force && userDirtyAny()) {
    const reload = await confirmDialog({
      title: '未保存的用户修改',
      message: '刷新会丢弃当前页尚未保存的角色与状态改动。',
      confirmText: '丢弃并刷新',
      danger: true,
    })
    if (!reload) return
  }
  const seq = ++usersSeq
  usersLoading.value = true
  usersError.value = ''
  try {
    const list = await api.users({ q: usersQuery.value, page, size: usersSize })
    if (seq !== usersSeq) return
    users.value = list.items
    usersTotal.value = list.total
    usersPage.value = list.page
    if (selectedUser.value) selectedUser.value = users.value.find((u) => u.id === selectedUser.value?.id) ?? null
    for (const u of users.value) userSaved[u.id] = { status: u.status, role: u.role }
    try {
      const who = await api.me()
      if (seq !== usersSeq) return
      me.value = { id: who.id }
      selfUnknown.value = false
    } catch {
      if (seq !== usersSeq) return
      me.value = null
      selfUnknown.value = true
      usersError.value = '无法确认当前登录账号，用户编辑已锁定；请刷新重试。'
    }
  } catch (e) {
    if (seq !== usersSeq) return
    users.value = []
    usersTotal.value = 0
    selfUnknown.value = true
    usersError.value = friendlyError(e)
  } finally {
    if (seq === usersSeq) usersLoading.value = false
  }
}

function scheduleUserSearch() {
  if (usersDebounce) window.clearTimeout(usersDebounce)
  usersDebounce = window.setTimeout(() => {
    usersPage.value = 1
    void loadUsers(1)
  }, 300)
}

function userPageCount() {
  return Math.max(1, Math.ceil(usersTotal.value / usersSize))
}

function gotoUsersPage(page: number) {
  const next = Math.min(userPageCount(), Math.max(1, page))
  if (next === usersPage.value) return
  void loadUsers(next)
}

function selectUser(u: SysUser) {
  selectedUser.value = u
  newPassword.value = ''
}

async function createUser() {
  usersError.value = ''
  usersNotice.value = ''
  creating.value = true
  try {
    await api.createUser({ ...newUser })
    usersNotice.value = `已创建用户 ${newUser.username}`
    toast('已创建用户 ' + newUser.username, 'ok')
    newUser.username = ''
    newUser.password = ''
    newUser.role = 'MEMBER'
    usersPage.value = 1
    await loadUsers(1, true)
  } catch (e) {
    usersError.value = friendlyError(e)
  } finally {
    creating.value = false
  }
}

async function saveUser(u: SysUser) {
  const saved = userSaved[u.id]
  if (!saved) {
    usersError.value = '原始值尚未加载，请刷新后再保存'
    return
  }
  const body: { status?: string; role?: string } = {}
  if (u.status !== saved.status) body.status = u.status
  if (u.role !== saved.role) body.role = u.role
  if (!body.status && !body.role) {
    usersNotice.value = `${u.username} 没有需要保存的改动`
    return
  }
  const what = [
    body.role ? `角色改为 ${body.role}` : '',
    body.status ? `状态改为 ${body.status}` : '',
  ].filter(Boolean).join('，')
  const apply = await confirmDialog({
    title: '确认修改用户',
    message: `确认修改 ${u.username}：${what}？角色或禁用变更会立即注销该用户的会话。`,
    confirmText: '应用修改',
    danger: body.status === 'DISABLED',
  })
  if (!apply) {
    u.status = saved.status
    u.role = saved.role
    return
  }
  usersError.value = ''
  usersNotice.value = ''
  savingId.value = u.id
  try {
    const res = await api.updateUser(u.id, body)
    // The API returns the effective row, so a partially-sent PATCH cannot leave
    // the table displaying a value the server did not accept.
    u.status = res.status || u.status
    u.role = res.role || u.role
    userSaved[u.id] = { status: u.status, role: u.role }
    usersNotice.value = `已更新 ${u.username}`
  } catch (e) {
    u.status = saved.status
    u.role = saved.role
    usersError.value = friendlyError(e)
  } finally {
    savingId.value = 0
  }
}

async function resetUserPassword() {
  const u = selectedUser.value
  if (!u || isLocked(u)) return
  if (newPassword.value.length < 8) {
    usersError.value = '新密码至少 8 位'
    return
  }
  const reset = await confirmDialog({
    title: '重置密码',
    message: '重置 ' + u.username + ' 的密码？该用户的所有会话会立即失效。',
    confirmText: '重置并注销会话',
    danger: true,
  })
  if (!reset) return
  usersError.value = ''
  resettingPassword.value = true
  try {
    await api.updateUser(u.id, { password: newPassword.value })
    newPassword.value = ''
    usersNotice.value = '已重置 ' + u.username + ' 的密码'
    toast('密码已重置，会话已失效', 'ok')
  } catch (e) {
    usersError.value = friendlyError(e)
  } finally {
    resettingPassword.value = false
  }
}

async function revokeUser() {
  const u = selectedUser.value
  if (!u || isLocked(u)) return
  const revoke = await confirmDialog({
    title: '强制下线',
    message: '强制 ' + u.username + ' 下线？该用户需要重新登录。',
    confirmText: '强制下线',
    danger: true,
  })
  if (!revoke) return
  usersError.value = ''
  revokingUser.value = true
  try {
    await api.updateUser(u.id, { revoke_sessions: true })
    usersNotice.value = '已强制 ' + u.username + ' 下线'
    toast('已强制下线', 'ok')
  } catch (e) {
    usersError.value = friendlyError(e)
  } finally {
    revokingUser.value = false
  }
}

async function deleteUser() {
  const u = selectedUser.value
  if (!u || isLocked(u)) return
  const remove = await confirmDialog({
    title: '删除用户',
    message: '永久删除用户 ' + u.username + '？已归档的视频不会删除，但该账号无法恢复。',
    confirmText: '永久删除',
    danger: true,
  })
  if (!remove) return
  usersError.value = ''
  deletingUser.value = true
  try {
    await api.deleteUser(u.id)
    selectedUser.value = null
    usersNotice.value = '已删除 ' + u.username
    toast('用户已删除', 'ok')
    const remaining = Math.max(0, usersTotal.value - 1)
    const maxPage = Math.max(1, Math.ceil(remaining / usersSize))
    await loadUsers(Math.min(usersPage.value, maxPage), true)
  } catch (e) {
    usersError.value = friendlyError(e)
  } finally {
    deletingUser.value = false
  }
}

const aiNames: { key: AIConfigName; label: string; hint: string }[] = [
  { key: 'visual', label: '画面编码', hint: '写入时校验 active_model、驱动、维度和 /readyz 自报模型。' },
  { key: 'asr', label: '语音转写', hint: 'local_python 驱动，写入时探测 /readyz。' },
  { key: 'llm', label: '摘要模型', hint: 'stub 不需要端点；openai_compat / bailian 需要 endpoint 与模型名。' },
]

const aiDefaults: Record<AIConfigName, string> = {
  visual: JSON.stringify({
    active_model: 'wemm_2b_2048d',
    models: {
      wemm_2b_2048d: {
        driver: 'local_python',
        endpoint: 'http://127.0.0.1:8102',
        model: 'tencent/WeMM-Embedding-2B',
        dim: 2048,
        batch_size: 32,
      },
    },
  }, null, 2),
  asr: JSON.stringify({
    active_model: 'moss_transcribe',
    models: { moss_transcribe: { driver: 'local_python', endpoint: 'http://127.0.0.1:8101' } },
  }, null, 2),
  llm: JSON.stringify({ active_model: 'stub', models: { stub: { driver: 'stub' } } }, null, 2),
}

interface AIDraft {
  text: string
  mode: 'form' | 'json'
  form: ProviderConfig | null
  savedText: string
  saving: boolean
  testing: boolean
  loading: boolean
  missing: boolean
  error: string
  notice: string
}

const ai = reactive<Record<AIConfigName, AIDraft>>({
  visual: { text: aiDefaults.visual, mode: 'form', form: null, savedText: '', saving: false, testing: false, loading: true, missing: false, error: '', notice: '' },
  asr: { text: aiDefaults.asr, mode: 'form', form: null, savedText: '', saving: false, testing: false, loading: true, missing: false, error: '', notice: '' },
  llm: { text: aiDefaults.llm, mode: 'form', form: null, savedText: '', saving: false, testing: false, loading: true, missing: false, error: '', notice: '' },
})
const aiError = ref('')

function safeAI(text: string): ProviderConfig | null {
  try {
    return JSON.parse(text) as ProviderConfig
  } catch {
    return null
  }
}

function canonical(text: string): string {
  try {
    return JSON.stringify(JSON.parse(text))
  } catch {
    return text
  }
}

function aiDirty(name: AIConfigName): boolean {
  const draft = ai[name]
  // An unconfigured provider is shown with the built-in defaults; editing those
  // defaults is still unsaved work and must arm the leave-page guard.
  const baseline = draft.savedText || canonical(aiDefaults[name])
  return canonical(draft.text) !== baseline
}

function aiDirtyAny(): boolean {
  return aiNames.some((n) => aiDirty(n.key))
}

function syncAIForm(name: AIConfigName) {
  const draft = ai[name]
  if (draft.mode === 'form' && draft.form) draft.text = JSON.stringify(draft.form, null, 2)
}

function setAIModelVision(name: AIConfigName, key: string, value: boolean) {
  const draft = ai[name]
  if (!draft.form) return
  draft.form.models[key].vision = value
  syncAIForm(name)
}

function setAIMode(name: AIConfigName, mode: 'form' | 'json') {
  const draft = ai[name]
  if (draft.mode === mode) return
  draft.error = ''
  if (mode === 'form') {
    const parsed = safeAI(draft.text)
    if (!parsed || typeof parsed !== 'object') {
      draft.error = 'JSON 无效，修正后才能切换到表单'
      return
    }
    draft.form = parsed
  } else if (draft.form) {
    draft.text = JSON.stringify(draft.form, null, 2)
  }
  draft.mode = mode
}

async function addAIModel(name: AIConfigName) {
  const draft = ai[name]
  if (!draft.form) return
  const modelName = await promptDialog({
    title: '添加模型',
    label: '模型标识',
    placeholder: '如 wemm_2b_2048d',
    required: true,
    confirmText: '添加',
    validate: (value) => (draft.form?.models[value.trim()] ? '模型 ' + value.trim() + ' 已存在' : ''),
  })
  if (modelName === null) return
  const key = modelName.trim()
  draft.form.models[key] = { driver: 'local_python', endpoint: '', model: '' }
  syncAIForm(name)
}

async function removeAIModel(name: AIConfigName, key: string) {
  const draft = ai[name]
  if (!draft.form) return
  const keys = Object.keys(draft.form.models)
  if (keys.length <= 1) {
    draft.error = '至少保留一个模型'
    return
  }
  const remove = await confirmDialog({
    title: '删除模型',
    message: '从 ' + name + ' 的配置中删除模型 ' + key + '？',
    confirmText: '删除',
    danger: true,
  })
  if (!remove) return
  delete draft.form.models[key]
  if (draft.form.active_model === key) draft.form.active_model = Object.keys(draft.form.models)[0]
  syncAIForm(name)
}

async function resetAI(name: AIConfigName) {
  const reset = await confirmDialog({
    title: '恢复默认配置',
    message: '恢复 ' + name + ' 的默认配置？尚未保存的改动会丢失。',
    confirmText: '恢复默认',
    danger: true,
  })
  if (!reset) return
  const draft = ai[name]
  draft.text = aiDefaults[name]
  draft.form = safeAI(draft.text)
  draft.mode = 'form'
  draft.error = ''
  draft.notice = '已恢复默认值，保存后生效'
}

function formatAI(name: AIConfigName) {
  const draft = ai[name]
  const parsed = safeAI(draft.text)
  if (!parsed) {
    draft.error = 'JSON 无效，无法格式化'
    return
  }
  draft.text = JSON.stringify(parsed, null, 2)
  draft.form = parsed
  draft.error = ''
}

function aiModels(name: AIConfigName) {
  const draft = ai[name]
  const cfg = draft.mode === 'form' && draft.form ? draft.form : safeAI(draft.text)
  if (!cfg) return []
  return Object.entries(cfg.models ?? {}).map(([key, m]) => {
    if (!m || typeof m !== 'object') return { name: key, driver: '?', model: '', dim: 0 }
    return { name: key, driver: m.driver, model: m.model ?? '', dim: m.dim ?? 0 }
  })
}

function aiModelNames(name: AIConfigName): string[] {
  return Object.keys(ai[name].form?.models ?? {})
}

async function loadAI() {
  aiLoaded.value = true
  aiError.value = ''
  for (const n of aiNames) {
    const draft = ai[n.key]
    draft.loading = true
    draft.error = ''
    draft.notice = ''
  }
  try {
    const res = await api.aiConfig()
    const configs = (res.configs ?? {}) as AIConfigMap
    for (const n of aiNames) {
      const cfg = configs[n.key]
      const draft = ai[n.key]
      if (cfg) {
        draft.text = JSON.stringify(cfg, null, 2)
        draft.savedText = canonical(draft.text)
        draft.form = safeAI(draft.text)
        draft.mode = 'form'
        draft.missing = false
      } else {
        // A deleted provider must not leave a stale textarea that a later save
        // would silently resurrect.
        draft.text = aiDefaults[n.key]
        draft.savedText = ''
        draft.form = safeAI(draft.text)
        draft.mode = 'form'
        draft.missing = true
      }
    }
  } catch (e) {
    aiError.value = friendlyError(e)
  } finally {
    for (const n of aiNames) ai[n.key].loading = false
  }
}

function parseAI(name: AIConfigName): ProviderConfig | null {
  const draft = ai[name]
  draft.error = ''
  draft.notice = ''
  let raw: unknown
  try {
    raw = JSON.parse(draft.text)
  } catch (e) {
    draft.error = 'JSON 无效：' + (e as Error).message
    return null
  }
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) {
    draft.error = '配置无效：必须是 JSON 对象'
    return null
  }
  const parsed = raw as ProviderConfig
  if (typeof parsed.active_model !== 'string' || !parsed.active_model.trim()) {
    draft.error = '配置无效：active_model 不能为空'
    return null
  }
  if (!parsed.models || typeof parsed.models !== 'object' || Array.isArray(parsed.models)) {
    draft.error = '配置无效：models 必须是对象'
    return null
  }
  if (!parsed.models[parsed.active_model]) {
    draft.error = `配置无效：active_model "${parsed.active_model}" 不在 models 中`
    return null
  }
  for (const [key, model] of Object.entries(parsed.models)) {
    if (!model || typeof model !== 'object' || Array.isArray(model)) {
      draft.error = `配置无效：models.${key} 必须是对象`
      return null
    }
  }
  return parsed
}

async function saveAI(name: AIConfigName) {
  const draft = ai[name]
  if (draft.loading || draft.saving || aiError.value) return
  const parsed = parseAI(name)
  if (!parsed) return
  draft.saving = true
  try {
    const res = await api.putAIConfig(name, parsed)
    draft.text = JSON.stringify(res.config, null, 2)
    draft.form = res.config
    draft.savedText = canonical(draft.text)
    draft.missing = false
    draft.notice = '已校验并保存'
    aiError.value = ''
    toast('AI 配置已保存', 'ok')
  } catch (e) {
    draft.error = friendlyError(e)
  } finally {
    draft.saving = false
  }
}

async function testAI(name: AIConfigName) {
  const draft = ai[name]
  if (draft.loading || draft.saving || draft.testing || aiError.value) return
  const parsed = parseAI(name)
  if (!parsed) return
  draft.testing = true
  draft.notice = ''
  try {
    await api.testAIConfig(name, parsed)
    draft.notice = '连接测试通过（未保存）'
    toast('连接测试通过', 'ok')
  } catch (e) {
    draft.error = friendlyError(e)
  } finally {
    draft.testing = false
  }
}

function userDirtyAny(): boolean {
  return users.value.some((u) => userDirty(u))
}

function onBeforeUnload(ev: BeforeUnloadEvent) {
  if (!aiDirtyAny() && !userDirtyAny() && !sysDirtyAny()) return
  ev.preventDefault()
  ev.returnValue = ''
}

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

const sysBusy = computed(() => sys.loading || sys.saving)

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

function sysDirtyAny(): boolean {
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

function discardSys() {
  for (const item of sys.items) sys.draft[item.key] = draftOf(item)
  sys.resets = []
  sys.errors = {}
  sys.credEditing = false
  sys.credValue = ''
}

async function saveSys() {
  if (sysBusy.value) return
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

const refreshBusy = computed(() => {
  if (tab.value === 'users') {
    return usersLoading.value || creating.value || savingId.value !== 0 || resettingPassword.value || revokingUser.value || deletingUser.value
  }
  if (tab.value === 'ai') return aiNames.some((n) => ai[n.key].loading || ai[n.key].saving || ai[n.key].testing)
  return sysBusy.value
})

function switchTab(next: AdminSection) {
  if (tab.value === next) return
  void router.push({ name: 'admin-section', params: { tab: 'admin', section: next } })
}

function loadSection(section: AdminSection) {
  if (section === 'ai' && !aiLoaded.value) void loadAI()
  if (section === 'sys' && !sys.loaded) void loadSys()
}

// Back/forward moves between sections without going through switchTab().
watch(tab, loadSection)

async function refresh() {
  if (tab.value === 'users') {
    // loadUsers owns the confirmation because paging/search replace the same
    // edited rows.
    void loadUsers()
    return
  }
  if (tab.value === 'ai') {
    if (aiDirtyAny()) {
      const reload = await confirmDialog({
        title: '未保存的 AI 配置',
        message: 'AI 模型页有未保存的修改，刷新会丢弃这些改动。',
        confirmText: '丢弃并刷新',
        danger: true,
      })
      if (!reload) return
    }
    void loadAI()
    return
  }
  if (sysDirtyAny()) {
    const reload = await confirmDialog({
      title: '未保存的运行配置',
      message: '运行配置页有未保存的修改，刷新会丢弃这些改动。',
      confirmText: '丢弃并刷新',
      danger: true,
    })
    if (!reload) return
  }
  void loadSys()
}

function sectionDirty(section: AdminSection): boolean {
  if (section === 'users') return userDirtyAny()
  if (section === 'ai') return aiDirtyAny()
  return sysDirtyAny()
}

function discardSection(section: AdminSection) {
  if (section === 'users') {
    for (const u of users.value) {
      const saved = userSaved[u.id]
      if (saved) {
        u.status = saved.status
        u.role = saved.role
      }
    }
    return
  }
  if (section === 'ai') {
    for (const n of aiNames) {
      const draft = ai[n.key]
      draft.text = draft.savedText ? JSON.stringify(JSON.parse(draft.savedText), null, 2) : aiDefaults[n.key]
      draft.form = safeAI(draft.text)
      draft.error = ''
      draft.notice = ''
    }
    return
  }
  discardSys()
}

// Admin is rendered under a layout outlet rather than <RouterView>, so router
// guard hooks (onBeforeRouteLeave/Update) never fire here; register a router
// beforeEach guard while mounted so leaving /admin or switching sections asks
// before discarding unsaved work.
let removeRouteGuard: (() => void) | undefined

onMounted(() => {
  void loadUsers()
  // Deep link straight to /admin/ai must load that panel without a tab click.
  loadSection(tab.value)
  window.addEventListener('beforeunload', onBeforeUnload)
  removeRouteGuard = router.beforeEach(async (to, from) => {
    if (from.params.tab !== 'admin') return true
    if (to.params.tab === 'admin') {
      const fromSec = (from.params.section as AdminSection | undefined) ?? 'users'
      const toSec = (to.params.section as AdminSection | undefined) ?? 'users'
      if (fromSec === toSec || !sectionDirty(fromSec)) return true
      const leave = await confirmDialog({
        title: '未保存的修改',
        message: '当前子页还有尚未保存的改动，切换会丢弃这些修改。',
        confirmText: '丢弃并切换',
        danger: true,
      })
      if (!leave) return false
      discardSection(fromSec)
      return true
    }
    if (!userDirtyAny() && !aiDirtyAny() && !sysDirtyAny()) return true
    return await confirmDialog({
      title: '未保存的管理修改',
      message: '当前页面还有尚未保存的改动，离开会丢失这些修改。',
      confirmText: '丢弃并离开',
      danger: true,
    })
  })
})
onUnmounted(() => {
  removeRouteGuard?.()
  window.removeEventListener('beforeunload', onBeforeUnload)
  if (usersDebounce) window.clearTimeout(usersDebounce)
})
</script>

<template>
  <div class="admin page-column">
    <header class="page-head">
      <div class="title">
        <span class="icon-tile"><Settings2 :size="19" /></span>
        <div>
          <h2>管理</h2>
          <p>账号、模型与运行配置</p>
        </div>
      </div>
      <div class="head-actions">
        <div class="seg">
          <button type="button" :class="{ active: tab === 'users' }" @click="switchTab('users')"><Users :size="15" />用户</button>
          <button type="button" :class="{ active: tab === 'ai' }" @click="switchTab('ai')"><Cpu :size="15" />AI 模型</button>
          <button type="button" :class="{ active: tab === 'sys' }" @click="switchTab('sys')"><SlidersHorizontal :size="15" />运行配置</button>
        </div>
        <button type="button" :disabled="refreshBusy" @click="refresh">
          <LoaderCircle v-if="refreshBusy" class="spin" :size="15" />
          <RefreshCw v-else :size="15" />
          {{ refreshBusy ? '刷新中…' : '刷新' }}
        </button>
      </div>
    </header>

    <section v-if="tab === 'users'" class="card">
      <header class="sec-head">
        <h3>用户</h3>
        <span class="muted">{{ usersTotal }} 个账号</span>
      </header>
      <p v-if="usersError" class="error" role="alert">{{ usersError }}</p>
      <p v-if="usersNotice" class="ok">{{ usersNotice }}</p>
      <form class="user-form" @submit.prevent="createUser">
        <label><span>用户名</span><input v-model="newUser.username" autocomplete="off" required maxlength="64" /></label>
        <label><span>初始密码</span><input v-model="newUser.password" type="password" autocomplete="new-password" required minlength="8" /></label>
        <label><span>角色</span>
          <select v-model="newUser.role">
            <option value="VIEWER">VIEWER</option>
            <option value="MEMBER">MEMBER</option>
            <option value="ADMIN">ADMIN</option>
          </select>
        </label>
        <button class="primary" :disabled="creating"><UserPlus :size="14" />{{ creating ? '创建中…' : '创建' }}</button>
      </form>

      <form class="user-tools" @submit.prevent="loadUsers(1)">
        <div class="input-wrap user-search">
          <SearchIcon :size="15" />
          <input v-model="usersQuery" placeholder="搜索用户名" aria-label="搜索用户名" @input="scheduleUserSearch" />
          <button
            type="submit"
            class="search-submit"
            :disabled="usersLoading"
            :aria-label="usersLoading ? '搜索中' : '搜索用户名'"
            :aria-busy="usersLoading"
          >
            <LoaderCircle v-if="usersLoading" class="spin" :size="14" />
            <SearchIcon v-else :size="14" />
          </button>
        </div>
      </form>

      <div v-if="usersLoading" class="skeleton-list" aria-busy="true">
        <div v-for="i in 3" :key="i" class="skeleton"></div>
      </div>
      <div v-else class="table-wrap">
        <table>
          <thead><tr><th>用户名</th><th>角色</th><th>状态</th><th>创建时间</th><th></th></tr></thead>
          <tbody>
            <tr v-for="u in users" :key="u.id" :class="{ selected: selectedUser?.id === u.id }">
              <td>
                <button class="link" @click="selectUser(u)">{{ u.username }}</button>
                <span v-if="isCurrent(u)" class="badge">当前</span>
              </td>
              <td>
                <select v-model="u.role" :disabled="isLocked(u)">
                  <option value="VIEWER">VIEWER</option>
                  <option value="MEMBER">MEMBER</option>
                  <option value="ADMIN">ADMIN</option>
                </select>
              </td>
              <td>
                <select v-model="u.status" :disabled="isLocked(u)">
                  <option value="ACTIVE">ACTIVE</option>
                  <option value="DISABLED">DISABLED</option>
                </select>
              </td>
              <td class="muted">{{ fmtDay(u.created_at) }}</td>
              <td class="right">
                <button :disabled="isLocked(u) || savingId === u.id || !userDirty(u)" @click="saveUser(u)">
                  {{ savingId === u.id ? '保存中…' : userDirty(u) ? '保存' : '无改动' }}
                </button>
                <button class="link" @click="selectUser(u)">管理</button>
              </td>
            </tr>
          </tbody>
        </table>
      </div>
      <p v-if="!usersLoading && !users.length" class="muted">没有匹配的用户。</p>

      <Pager :page="usersPage" :page-count="userPageCount()" :disabled="usersLoading" @change="gotoUsersPage" />

      <div v-if="selectedUser" class="user-detail">
        <header>
          <strong>{{ selectedUser.username }}</strong>
          <button class="link" @click="selectedUser = null">收起</button>
        </header>
        <p v-if="isLocked(selectedUser)" class="muted small">当前登录账号不能在这里重置密码、强制下线或删除。</p>
        <div v-else class="user-actions">
          <label>新密码
            <input v-model="newPassword" type="password" autocomplete="new-password" minlength="8" placeholder="至少 8 位" />
          </label>
          <button :disabled="resettingPassword || newPassword.length < 8" @click="resetUserPassword">
            {{ resettingPassword ? '重置中…' : '重置密码' }}
          </button>
          <button :disabled="revokingUser" @click="revokeUser">{{ revokingUser ? '处理中…' : '强制下线' }}</button>
          <button class="danger" :disabled="deletingUser" @click="deleteUser">{{ deletingUser ? '删除中…' : '删除用户' }}</button>
        </div>
      </div>
      <p class="muted small">当前登录账号的角色与状态不可在这里修改；角色变化、禁用、改密或强制下线会立即注销目标用户的 Redis 会话。</p>
    </section>

    <template v-if="tab === 'ai'">
      <p v-if="aiError" class="error" role="alert">
        {{ aiError }} <button class="link" @click="loadAI">重新加载</button>
      </p>
      <datalist id="ai-drivers">
        <option value="local_python" />
        <option value="openai_compat" />
        <option value="bailian" />
        <option value="stub" />
      </datalist>
      <section v-for="n in aiNames" :key="n.key" class="card">
        <header class="sec-head">
          <h3>{{ n.label }} <span class="muted small">{{ n.key }}</span></h3>
          <span v-if="aiDirty(n.key)" class="badge warn">未保存</span>
          <span v-else-if="ai[n.key].missing" class="badge">未配置 · 默认值</span>
          <span v-else-if="ai[n.key].notice" class="ok small">{{ ai[n.key].notice }}</span>
        </header>
        <p class="muted small">{{ n.hint }} 凭据以 *** 返回，原样保存会复用旧值。</p>
        <div v-if="aiModels(n.key).length" class="badges">
          <span v-for="m in aiModels(n.key)" :key="m.name" class="badge">
            {{ m.name }} · {{ m.driver }}<template v-if="m.dim"> · {{ m.dim }}d</template><template v-if="m.model"> · {{ m.model }}</template>
          </span>
        </div>

        <div class="ai-toolbar">
          <div class="seg">
            <button type="button" :class="{ active: ai[n.key].mode === 'form' }" @click="setAIMode(n.key, 'form')">表单</button>
            <button type="button" :class="{ active: ai[n.key].mode === 'json' }" @click="setAIMode(n.key, 'json')">JSON</button>
          </div>
          <button class="link" @click="formatAI(n.key)">格式化</button>
          <button class="link" @click="resetAI(n.key)">恢复默认</button>
        </div>

        <div v-if="ai[n.key].mode === 'form' && ai[n.key].form" class="ai-form">
          <label class="field">启用模型
            <select v-model="ai[n.key].form!.active_model" @change="syncAIForm(n.key)">
              <option v-for="key in aiModelNames(n.key)" :key="key" :value="key">{{ key }}</option>
            </select>
          </label>
          <div v-for="key in aiModelNames(n.key)" :key="key" class="model-card" :class="{ active: ai[n.key].form!.active_model === key }">
            <header>
              <strong>{{ key }}</strong>
              <button class="link" @click="removeAIModel(n.key, key)">删除模型</button>
            </header>
            <div class="model-grid">
              <label>驱动<input v-model="ai[n.key].form!.models[key].driver" list="ai-drivers" @input="syncAIForm(n.key)" /></label>
              <label>Endpoint<input v-model="ai[n.key].form!.models[key].endpoint" placeholder="http://127.0.0.1:8102" @input="syncAIForm(n.key)" /></label>
              <label>模型名<input v-model="ai[n.key].form!.models[key].model" placeholder="服务端模型 ID" @input="syncAIForm(n.key)" /></label>
              <label>维度<input v-model.number="ai[n.key].form!.models[key].dim" type="number" min="64" max="2048" @input="syncAIForm(n.key)" /></label>
              <label>批大小<input v-model.number="ai[n.key].form!.models[key].batch_size" type="number" min="1" @input="syncAIForm(n.key)" /></label>
              <label>凭据<input v-model="ai[n.key].form!.models[key].credential" type="password" autocomplete="new-password" placeholder="*** 表示保留旧值" @input="syncAIForm(n.key)" /></label>
              <ToggleSwitch
                class="vision-toggle"
                :model-value="Boolean(ai[n.key].form!.models[key].vision)"
                @update:model-value="setAIModelVision(n.key, key, $event)"
              >
                支持视觉
              </ToggleSwitch>
            </div>
          </div>
          <button type="button" class="link" @click="addAIModel(n.key)">＋ 添加模型</button>
        </div>
        <textarea
          v-else
          v-model="ai[n.key].text"
          spellcheck="false"
          aria-label="AI 配置 JSON"
          :disabled="ai[n.key].loading || ai[n.key].saving || Boolean(aiError)"
          @input="ai[n.key].form = safeAI(ai[n.key].text)"
        />

        <p v-if="ai[n.key].loading" class="muted small">加载中…</p>
        <p v-if="ai[n.key].error" class="error" role="alert">{{ ai[n.key].error }}</p>
        <div class="actions">
          <button :disabled="ai[n.key].loading || ai[n.key].saving || ai[n.key].testing || Boolean(aiError)" @click="testAI(n.key)">
            <PlugZap :size="14" />{{ ai[n.key].testing ? '测试中…' : '测试连接' }}
          </button>
          <button class="primary" :disabled="ai[n.key].loading || ai[n.key].saving || ai[n.key].testing || Boolean(aiError)" @click="saveAI(n.key)">
            <Save :size="14" />{{ ai[n.key].saving ? '校验中…' : '校验并保存' }}
          </button>
        </div>
      </section>
    </template>

    <template v-if="tab === 'sys'">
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
                        :disabled="sysBusy"
                        @click="resetSysKey(row.key)"
                      >
                        恢复默认
                      </button>
                      <button
                        v-else-if="sys.resets.includes(row.key)"
                        type="button"
                        class="link cfg-reset-btn"
                        :disabled="sysBusy"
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
                    :disabled="sysBusy"
                    @update:model-value="setSysRatelimit(row.key, $event)"
                  />
                </div>

                <label
                  class="cfg-box cfg-rl-limit"
                  :class="{
                    dirty: !ratelimitOff(sys.draft[row.key]) && fieldDirty(row.key, 'limit'),
                    invalid: Boolean(fieldError(row.key, 'limit')),
                    disabled: sysBusy || ratelimitOff(sys.draft[row.key]),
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
                    :disabled="sysBusy || ratelimitOff(sys.draft[row.key])"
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
                    disabled: sysBusy || ratelimitOff(sys.draft[row.key]),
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
                    :disabled="sysBusy || ratelimitOff(sys.draft[row.key])"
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
                  <button v-if="!sys.credEditing" type="button" :disabled="sysBusy" @click="startCredential">
                    {{ credentialConfigured(itemOf('extractor.bilibili')) ? '更新凭据' : '设置凭据' }}
                  </button>
                  <button
                    v-if="!sys.credEditing && credentialConfigured(itemOf('extractor.bilibili'))"
                    type="button"
                    class="danger"
                    :disabled="sysBusy"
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
                        :disabled="sysBusy"
                        @click="resetSysKey(row.key)"
                      >
                        恢复默认
                      </button>
                      <button
                        v-else-if="sys.resets.includes(row.key)"
                        type="button"
                        class="link cfg-reset-btn"
                        :disabled="sysBusy"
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
                          :disabled="sysBusy"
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
                          disabled: sysBusy,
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
                          :disabled="sysBusy"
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
              <button type="button" class="ghost" :disabled="sys.saving" @click="discardSys">放弃修改</button>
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
  </div>
</template>

<style scoped>
.admin { display: grid; gap: 16px; }
.head-actions { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; justify-content: flex-end; }
.sec-head { display: flex; align-items: center; justify-content: space-between; gap: 10px; }
.sec-head h3 { margin: 0; font-size: 16px; }
.user-form { display: grid; grid-template-columns: 1.2fr 1.2fr 140px auto; gap: 10px; align-items: end; margin: 14px 0 18px; }
.user-form label { display: grid; gap: 4px; font-size: 12px; color: var(--muted); }
.user-form input { font-size: 14px; }
.user-tools { margin: 4px 0 12px; }
.user-search { width: min(360px, 100%); }
.user-search > input { padding-right: 46px; }
.user-search button.search-submit {
  position: absolute; right: 4px; top: 4px; bottom: 4px;
  width: 34px; min-height: 0; height: auto; padding: 0; border-radius: 7px;
  display: grid; place-items: center; border: 0; box-shadow: none;
  background: var(--accent-soft); color: var(--accent);
}
.user-search button.search-submit:hover:not(:disabled) {
  background: rgba(124, 150, 255, .2); color: var(--accent);
}
.table-wrap { overflow-x: auto; }
.user-detail { border: 1px solid var(--line); border-radius: 9px; padding: 12px; margin-top: 12px; display: grid; gap: 10px; }
.user-detail header { display: flex; justify-content: space-between; gap: 10px; }
.user-actions { display: flex; gap: 8px; align-items: end; flex-wrap: wrap; }
.user-actions label { display: grid; gap: 4px; font-size: 12px; color: var(--muted); min-width: 220px; }
tr.selected td { background: rgba(94, 178, 255, .06); }
.link { background: none; border: none; color: var(--accent); cursor: pointer; padding: 0 4px; }
.skeleton-list { display: grid; gap: 8px; }
.skeleton { height: 38px; border-radius: 9px; border: 1px solid var(--line); background: linear-gradient(90deg, var(--skeleton-a), var(--skeleton-b), var(--skeleton-a)); background-size: 200% 100%; animation: pulse 1.3s infinite; }
@keyframes pulse { to { background-position: -200% 0; } }
.badge.warn { color: var(--warn); border-color: rgba(230, 170, 80, .45); }
.ai-toolbar { display: flex; align-items: center; gap: 10px; margin-top: 10px; flex-wrap: wrap; }
.ai-form { display: grid; gap: 10px; margin-top: 10px; }
.model-card { border: 1px solid var(--line); border-radius: 9px; padding: 10px; display: grid; gap: 8px; }
.model-card.active { border-color: rgba(94, 178, 255, .45); }
.model-card header { display: flex; justify-content: space-between; align-items: center; gap: 10px; }
.model-grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(190px, 1fr)); gap: 8px; }
.model-grid label { display: grid; gap: 4px; font-size: 12px; color: var(--muted); }
.vision-toggle { align-self: end; margin-bottom: 1px; }
/* A page flip rebuilds every row, so the element the browser had chosen as its
   scroll anchor is destroyed and anchoring is skipped for that frame. Excluding
   the rows leaves the pager as the only eligible anchor, which keeps it in place
   when the next page is a different height. */
table { width: 100%; border-collapse: collapse; font-size: 14px; }
tbody { overflow-anchor: none; }
th, td { text-align: left; padding: 8px 6px; border-bottom: 1px solid var(--line); vertical-align: middle; }
th { color: var(--muted); font-weight: 500; font-size: 12px; }
td.right { text-align: right; }
td .badge { margin-left: 6px; }
textarea {
  width: 100%; min-height: 190px; resize: vertical; margin-top: 10px;
  background: var(--input-bg); color: var(--text); border: 1px solid var(--line);
  border-radius: 10px; padding: 11px; font: 12px/1.55 ui-monospace, SFMono-Regular, Consolas, monospace;
}
.badges { display: flex; flex-wrap: wrap; gap: 4px; margin-top: 8px; }
.badges .badge { margin: 0; }
.actions { display: flex; align-items: center; gap: 10px; margin-top: 10px; flex-wrap: wrap; }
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
.small { font-size: 12px; }
.error { color: var(--err); }
.ok { color: var(--ok); }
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
  .head-actions { width: 100%; justify-content: space-between; }
  .user-form { grid-template-columns: 1fr; }
  .user-actions label { min-width: 100%; }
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
