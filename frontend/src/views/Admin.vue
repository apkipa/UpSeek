<script setup lang="ts">
import { computed, onMounted, onUnmounted, reactive, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { ADMIN_SECTIONS, type AdminSection } from '../routes'
import {
  api,
  type AIConfigMap,
  type AIConfigName,
  type ProviderConfig,
  type SysUser,
} from '../api'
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
const sysLoaded = ref(false)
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

interface FieldDef {
  name: string
  label: string
  type: 'bool' | 'number' | 'text' | 'password'
  def: string | number | boolean
  min?: number
  max?: number
  step?: number
  hint?: string
}

interface SysCard {
  key: string
  title: string
  desc: string
  fields: FieldDef[]
}

const sysCards: SysCard[] = [
  {
    key: 'summary.auto',
    title: '自动生成 AI 导读',
    desc: '开启后新归档任务在同一组里追加 SUMMARY，等待画面索引与台词索引完成。',
    fields: [{ name: 'enabled', label: '启用', type: 'bool', def: false }],
  },
  {
    key: 'task.retention',
    title: '任务保留',
    desc: '按组清理已结束任务；存在运行中成员时跳过该组。天数必须大于等于 1。',
    fields: [
      { name: 'done_days', label: '成功保留天数', type: 'number', def: 30, min: 1 },
      { name: 'failed_days', label: '失败保留天数', type: 'number', def: 90, min: 1 },
    ],
  },
  {
    key: 'search.subtitle.m',
    title: '台词检索 Top-M',
    desc: '全部候选命中归组前的全局 Top-M 上限，不是单视频窗口。',
    fields: [{ name: 'm', label: 'Top-M', type: 'number', def: 2000, min: 1 }],
  },
  {
    key: 'search.visual.k',
    title: '画面检索 K',
    desc: 'Qdrant 单次查询返回的候选帧数量，再按视频分组去重；必须大于等于 1。',
    fields: [{ name: 'k', label: '候选帧数', type: 'number', def: 4000, min: 1 }],
  },
  {
    key: 'search.visual.min_score',
    title: '画面检索最低相似度',
    desc: '帧级相似度低于该值时丢弃，再按视频归组；0 表示不过滤，当前模型建议 0.55。',
    fields: [{ name: 'min_score', label: '最低相似度', type: 'number', def: 0.55, min: 0, max: 1, step: 0.01 }],
  },
  {
    key: 'ratelimit.login',
    title: '登录限流',
    desc: '固定窗口计数；limit=0 表示关闭该作用域，负数不允许。',
    fields: [
      { name: 'limit', label: '次数', type: 'number', def: 20, min: 0 },
      { name: 'window_sec', label: '窗口（秒）', type: 'number', def: 60, min: 1 },
    ],
  },
  {
    key: 'ratelimit.search',
    title: '检索限流',
    desc: '台词与画面检索共用同一作用域；limit=0 表示关闭。',
    fields: [
      { name: 'limit', label: '次数', type: 'number', def: 60, min: 0 },
      { name: 'window_sec', label: '窗口（秒）', type: 'number', def: 60, min: 1 },
    ],
  },
  {
    key: 'ratelimit.ingest',
    title: '归档限流',
    desc: '链接预览与创建条目共用同一作用域；limit=0 表示关闭。',
    fields: [
      { name: 'limit', label: '次数', type: 'number', def: 10, min: 0 },
      { name: 'window_sec', label: '窗口（秒）', type: 'number', def: 60, min: 1 },
    ],
  },
  {
    key: 'ratelimit.summary',
    title: '导读限流',
    desc: '手动生成 AI 导读的调用频率；limit=0 表示关闭。',
    fields: [
      { name: 'limit', label: '次数', type: 'number', def: 5, min: 0 },
      { name: 'window_sec', label: '窗口（秒）', type: 'number', def: 60, min: 1 },
    ],
  },
  {
    key: 'extractor.bilibili',
    title: 'B 站凭据',
    desc: 'SESSDATA 用于空间投稿列表和需要登录的字幕；*** 表示已配置，保存原值会复用旧凭据。',
    fields: [{ name: 'sessdata', label: 'SESSDATA', type: 'password', def: '', hint: '输入新值覆盖；要移除凭据请点击“清除凭据”。' }],
  },
]

const sysValues = reactive<Record<string, Record<string, string | number | boolean>>>({})
const sysBaseline = reactive<Record<string, string>>({})
interface SysMeta {
  saving: boolean
  loading: boolean
  error: string
  notice: string
  missing: boolean
  ready: boolean
}
const sysMeta = reactive<Record<string, SysMeta>>({})

function initSys() {
  for (const card of sysCards) {
    sysValues[card.key] = {}
    sysMeta[card.key] = { saving: false, loading: true, error: '', notice: '', missing: false, ready: false }
    for (const f of card.fields) sysValues[card.key][f.name] = f.def
  }
}

function sysSnapshot(card: SysCard): string {
  return JSON.stringify(card.fields.map((f) => sysValues[card.key][f.name] ?? null))
}

function sysDirty(card: SysCard): boolean {
  if (!sysValues[card.key] || !sysBaseline[card.key]) return false
  return sysSnapshot(card) !== sysBaseline[card.key]
}

function sysDirtyAny(): boolean {
  return sysCards.some(sysDirty)
}

function resetSysCard(card: SysCard) {
  for (const f of card.fields) sysValues[card.key][f.name] = f.def
}

function applySysConfig(card: SysCard, cfg: Record<string, unknown>) {
  for (const f of card.fields) {
    const v = cfg[f.name]
    if (v === undefined || v === null) continue
    if (f.type === 'number') {
      const n = Number(v)
      sysValues[card.key][f.name] = Number.isFinite(n) ? n : f.def
    } else if (f.type === 'bool') {
      sysValues[card.key][f.name] = Boolean(v)
    } else {
      sysValues[card.key][f.name] = String(v)
    }
  }
}

async function loadSysCard(card: SysCard) {
  const meta = sysMeta[card.key]
  meta.loading = true
  meta.error = ''
  meta.notice = ''
  meta.missing = false
  meta.ready = false
  try {
    const res = await api.sysConfig(card.key)
    applySysConfig(card, (res.config ?? {}) as Record<string, unknown>)
    meta.ready = true
    sysBaseline[card.key] = sysSnapshot(card)
  } catch (e) {
    if ((e as Error).message === 'not_found') {
      resetSysCard(card)
      meta.missing = true
      meta.ready = true
      sysBaseline[card.key] = sysSnapshot(card)
    } else {
      // Do not present stale/default values as editable after a read failure:
      // saving them could overwrite a real configuration.
      meta.error = (e as Error).message
      meta.ready = false
      delete sysBaseline[card.key]
    }
  } finally {
    meta.loading = false
  }
}

async function loadSys() {
  sysLoaded.value = true
  // Mark every card busy up front: a refresh must not leave later cards
  // editable while earlier requests are still in flight.
  for (const card of sysCards) {
    const meta = sysMeta[card.key]
    meta.loading = true
    meta.error = ''
    meta.notice = ''
    meta.missing = false
    meta.ready = false
  }
  await Promise.all(sysCards.map((card) => loadSysCard(card)))
}

async function saveSys(card: SysCard) {
  const meta = sysMeta[card.key]
  if (meta.loading || !meta.ready || meta.saving) return
  meta.error = ''
  meta.notice = ''
  const body: Record<string, unknown> = {}
  let written = 0
  for (const f of card.fields) {
    const v = sysValues[card.key][f.name]
    if (f.type === 'number') {
      if (String(v ?? '').trim() === '') {
        meta.error = f.label + ' 不能为空'
        return
      }
      const n = Number(v)
      if ((f.step === undefined || f.step >= 1) && !Number.isInteger(n)) {
        meta.error = f.label + ' 必须是整数'
        return
      }
      if (f.min !== undefined && n < f.min) {
        meta.error = `${f.label} 必须大于等于 ${f.min}`
        return
      }
      if (f.max !== undefined && n > f.max) {
        meta.error = `${f.label} 必须小于等于 ${f.max}`
        return
      }
      body[f.name] = n
      written++
    } else if (f.type === 'bool') {
      body[f.name] = Boolean(v)
      written++
    } else if (f.type === 'password' && String(v ?? '') === '') {
      // Empty password means "keep the old value"; use the explicit clear
      // button to remove a credential.
      continue
    } else {
      body[f.name] = String(v)
      written++
    }
  }
  if (written === 0) {
    meta.notice = '没有需要保存的改动（凭据留空表示保留旧值）'
    return
  }
  meta.saving = true
  try {
    const res = await api.putSysConfig(card.key, body)
    applySysConfig(card, res.config)
    sysBaseline[card.key] = sysSnapshot(card)
    meta.notice = '已保存'
    meta.missing = false
    meta.ready = true
  } catch (e) {
    meta.error = (e as Error).message
  } finally {
    meta.saving = false
  }
}

async function clearSecret(card: SysCard) {
  const meta = sysMeta[card.key]
  if (meta.loading || meta.saving || !meta.ready) return
  const clear = await confirmDialog({
    title: '清除凭据',
    message: '清除已配置的 SESSDATA？依赖登录的 B 站字幕与空间列表会立即失效。',
    confirmText: '清除凭据',
    danger: true,
  })
  if (!clear) return
  meta.error = ''
  meta.notice = ''
  meta.saving = true
  try {
    const res = await api.putSysConfig(card.key, { sessdata: '' })
    const raw = res.config['sessdata']
    sysValues[card.key]['sessdata'] = typeof raw === 'string' ? raw : ''
    sysBaseline[card.key] = sysSnapshot(card)
    meta.missing = false
    meta.ready = true
    meta.notice = '已清除凭据'
  } catch (e) {
    meta.error = (e as Error).message
  } finally {
    meta.saving = false
  }
}

const refreshBusy = computed(() => {
  if (tab.value === 'users') {
    return usersLoading.value || creating.value || savingId.value !== 0 || resettingPassword.value || revokingUser.value || deletingUser.value
  }
  if (tab.value === 'ai') return aiNames.some((n) => ai[n.key].loading || ai[n.key].saving || ai[n.key].testing)
  return sysCards.some((c) => sysMeta[c.key]?.loading || sysMeta[c.key]?.saving)
})

function switchTab(next: AdminSection) {
  if (tab.value === next) return
  void router.push({ name: 'admin-section', params: { tab: 'admin', section: next } })
}

function loadSection(section: AdminSection) {
  if (section === 'ai' && !aiLoaded.value) void loadAI()
  if (section === 'sys' && !sysLoaded.value) void loadSys()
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

onMounted(() => {
  initSys()
  void loadUsers()
  // Deep link straight to /admin/ai must load that panel without a tab click.
  loadSection(tab.value)
  window.addEventListener('beforeunload', onBeforeUnload)
})
onUnmounted(() => {
  window.removeEventListener('beforeunload', onBeforeUnload)
  if (usersDebounce) window.clearTimeout(usersDebounce)
})
</script>

<template>
  <div class="admin">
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
      <div class="sys-grid">
        <section v-for="card in sysCards" :key="card.key" class="card">
          <header class="sec-head">
            <h3>{{ card.title }}</h3>
            <span v-if="sysDirty(card)" class="badge warn">未保存</span>
            <span v-else-if="sysMeta[card.key].missing" class="badge">未配置 · 默认值</span>
            <span v-else-if="sysMeta[card.key].loading" class="muted small">加载中…</span>
          </header>
          <p class="muted small">{{ card.desc }} <code>{{ card.key }}</code></p>
          <div v-for="f in card.fields" :key="f.name" class="field">
            <span>{{ f.label }}</span>
            <ToggleSwitch
              v-if="f.type === 'bool'"
              class="field-toggle"
              :model-value="Boolean(sysValues[card.key][f.name])"
              :aria-label="f.label"
              :disabled="sysMeta[card.key].loading || !sysMeta[card.key].ready"
              @update:model-value="sysValues[card.key][f.name] = $event"
            />
            <input
              v-else
              v-model="sysValues[card.key][f.name]"
              :type="f.type === 'password' ? 'password' : f.type === 'number' ? 'number' : 'text'"
              :autocomplete="f.type === 'password' ? 'new-password' : 'off'"
              :min="f.type === 'number' ? f.min : undefined"
              :max="f.type === 'number' ? f.max : undefined"
              :step="f.type === 'number' ? (f.step ?? 1) : undefined"
              :disabled="sysMeta[card.key].loading || !sysMeta[card.key].ready"
            />
          </div>
          <p v-if="card.fields.some((f) => f.hint)" class="muted small">
            {{ card.fields.find((f) => f.hint)?.hint }}
          </p>
          <p v-if="sysMeta[card.key].error" class="error">{{ sysMeta[card.key].error }}</p>
          <div class="actions">
            <button v-if="sysMeta[card.key].error" class="link" :disabled="sysMeta[card.key].loading" @click="loadSysCard(card)">重新加载</button>
            <button class="primary" :disabled="sysMeta[card.key].loading || !sysMeta[card.key].ready || sysMeta[card.key].saving" @click="saveSys(card)">
              <Save :size="14" />{{ sysMeta[card.key].saving ? '保存中…' : '保存' }}
            </button>
            <button v-if="card.key === 'extractor.bilibili'" class="danger" :disabled="sysMeta[card.key].loading || !sysMeta[card.key].ready || sysMeta[card.key].saving" @click="clearSecret(card)">
              清除凭据
            </button>
            <span v-if="sysMeta[card.key].notice" class="ok small">{{ sysMeta[card.key].notice }}</span>
          </div>
        </section>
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
.field-toggle { justify-self: start; }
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
.sys-grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(320px, 1fr)); gap: 12px; }
.field { display: grid; grid-template-columns: 150px 1fr; align-items: center; gap: 10px; margin-top: 10px; font-size: 13px; }
code { color: var(--muted); }
.small { font-size: 12px; }
.error { color: var(--err); }
.ok { color: var(--ok); }
.danger { border-color: rgba(226, 86, 79, .55); color: var(--err); }
@media (max-width: 760px) {
  .head-actions { width: 100%; justify-content: space-between; }
  .user-form { grid-template-columns: 1fr; }
  .field { grid-template-columns: 1fr; }
  .user-actions label { min-width: 100%; }
}
</style>
