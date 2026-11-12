<script setup lang="ts">
import { computed, onMounted, reactive, ref } from 'vue'
import { api, type AIConfigMap, type AIConfigName, type ProviderConfig } from '../../api'
import { friendlyError } from '../../errors'
import { toast } from '../../toast'
import { confirmDialog, promptDialog } from '../../dialog'
import ToggleSwitch from '../ToggleSwitch.vue'
import { PlugZap, Save } from '@lucide/vue'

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

function isDirty(): boolean {
  return aiNames.some((n) => aiDirty(n.key))
}

function discard() {
  for (const n of aiNames) {
    const draft = ai[n.key]
    draft.text = draft.savedText ? JSON.stringify(JSON.parse(draft.savedText), null, 2) : aiDefaults[n.key]
    draft.form = safeAI(draft.text)
    draft.error = ''
    draft.notice = ''
  }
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

const busy = computed(() => aiNames.some((n) => ai[n.key].loading || ai[n.key].saving || ai[n.key].testing))

async function refresh() {
  if (isDirty()) {
    const reload = await confirmDialog({
      title: '未保存的 AI 配置',
      message: 'AI 模型页有未保存的修改，刷新会丢弃这些改动。',
      confirmText: '丢弃并刷新',
      danger: true,
    })
    if (!reload) return
  }
  await loadAI()
}

defineExpose({ isDirty, discard, refresh, busy })

onMounted(() => {
  void loadAI()
})
</script>

<template>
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

<style scoped>
.sec-head { display: flex; align-items: center; justify-content: space-between; gap: 10px; }
.sec-head h3 { margin: 0; font-size: 16px; }
.link { background: none; border: none; color: var(--accent); cursor: pointer; padding: 0 4px; }
.badge.warn { color: var(--warn); border-color: rgba(230, 170, 80, .45); }
.ai-toolbar { display: flex; align-items: center; gap: 10px; margin-top: 10px; flex-wrap: wrap; }
.ai-form { display: grid; gap: 10px; margin-top: 10px; }
.model-card { border: 1px solid var(--line); border-radius: 9px; padding: 10px; display: grid; gap: 8px; }
.model-card.active { border-color: rgba(94, 178, 255, .45); }
.model-card header { display: flex; justify-content: space-between; align-items: center; gap: 10px; }
.model-grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(190px, 1fr)); gap: 8px; }
.model-grid label { display: grid; gap: 4px; font-size: 12px; color: var(--muted); }
.vision-toggle { align-self: end; margin-bottom: 1px; }
textarea {
  width: 100%; min-height: 190px; resize: vertical; margin-top: 10px;
  background: var(--input-bg); color: var(--text); border: 1px solid var(--line);
  border-radius: 10px; padding: 11px; font: 12px/1.55 ui-monospace, SFMono-Regular, Consolas, monospace;
}
.badges { display: flex; flex-wrap: wrap; gap: 4px; margin-top: 8px; }
.badges .badge { margin: 0; }
.actions { display: flex; align-items: center; gap: 10px; margin-top: 10px; flex-wrap: wrap; }
.error { color: var(--err); }
.ok { color: var(--ok); }
</style>
