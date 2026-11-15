import type { AIConfigName, ProviderConfig, ProviderModel } from './api'
import { friendlyError } from './errors'

export type VisualDriver = 'local_python' | 'openai_compat' | 'bailian'
export type ASRDriver = 'local_python'
export type LLMDriver = 'openai_compat'
export type RealAIDriver = VisualDriver | ASRDriver | LLMDriver

/** Sentinel SelectItem value representing active_model === "" ("暂不启用") on LLM. */
export const NONE_ACTIVE_SELECT_VALUE = '__none__'

export interface DriverOption {
  value: RealAIDriver
  label: string
  shortLabel: string
  desc: string
  endpointLabel: string
  endpointPlaceholder: string
  modelLabel: string
  modelPlaceholder: string
  modelOptional: boolean
  supportsRemoteModels: boolean
}

export interface AICapabilitySpec {
  key: AIConfigName
  configKey: string
  label: string
  desc: string
  activeLabel: string
  keyLabel: string
  keyPlaceholder: string
  keyHint: string
  addLabel: string
  emptyTableText: string
  drivers: DriverOption[]
}

export const VISUAL_DIMS = [2048, 1024, 512, 256, 128, 64] as const

export const AI_CAPABILITIES: AICapabilitySpec[] = [
  {
    key: 'visual',
    configKey: 'ai.visual.config',
    label: '画面编码',
    desc: '管理视频关键帧向量编码与 Qdrant 向量空间。每个空间标识绑定独立集合 visual_frames_<标识>，切换启用空间后旧归档会标为待重做。',
    activeLabel: '当前启用向量空间',
    keyLabel: '向量空间标识',
    keyPlaceholder: '如 wemm_2b_2048d / qwen3vl_1024d',
    keyHint: '对应独立 Qdrant 集合 visual_frames_<标识>，创建后不可修改驱动以免混写异构向量。',
    addLabel: '添加向量空间',
    emptyTableText: '暂无向量空间配置，请先添加一个向量空间。',
    drivers: [
      {
        value: 'local_python',
        label: '本地 Python 推理',
        shortLabel: '本地 Python',
        desc: '探测 /readyz，调用本地 /v1/embeddings',
        endpointLabel: '服务地址',
        endpointPlaceholder: 'http://127.0.0.1:8102',
        modelLabel: '校验模型名（可选）',
        modelPlaceholder: '如 tencent/WeMM-Embedding-2B（留空不强校验）',
        modelOptional: true,
        supportsRemoteModels: false,
      },
      {
        value: 'openai_compat',
        label: 'OpenAI 兼容多模态向量',
        shortLabel: 'OpenAI 兼容',
        desc: '探测 /models，调用多模态 /embeddings（如硅基流动）',
        endpointLabel: 'API 地址',
        endpointPlaceholder: 'https://api.siliconflow.cn/v1',
        modelLabel: '模型 ID',
        modelPlaceholder: '如 Qwen/Qwen3-VL-Embedding-8B',
        modelOptional: false,
        supportsRemoteModels: true,
      },
      {
        value: 'bailian',
        label: '阿里云百炼多模态向量',
        shortLabel: '百炼向量',
        desc: '自动注入 enable_fusion 标志，单批上限 10 帧',
        endpointLabel: 'API 地址',
        endpointPlaceholder: 'https://dashscope.aliyuncs.com/compatible-mode/v1',
        modelLabel: '模型 ID',
        modelPlaceholder: '如 multimodal-embedding-v1',
        modelOptional: false,
        supportsRemoteModels: false,
      },
    ],
  },
  {
    key: 'asr',
    configKey: 'ai.asr.config',
    label: '语音转写',
    desc: '用于无原生字幕视频的语音识别与说话人切分，仅使用本地 Python 推理协议（探测 /readyz）。',
    activeLabel: '当前启用转写服务',
    keyLabel: '服务标识',
    keyPlaceholder: '如 moss_transcribe',
    keyHint: '用于标识本地 ASR 推理实例。',
    addLabel: '添加转写实例',
    emptyTableText: '暂无语音转写实例，请添加一个本地推理端点。',
    drivers: [
      {
        value: 'local_python',
        label: '本地 Python 推理',
        shortLabel: '本地 Python',
        desc: '探测 /readyz，调用 /v1/asr/transcriptions',
        endpointLabel: '服务地址',
        endpointPlaceholder: 'http://127.0.0.1:8101',
        modelLabel: '校验模型名（可选）',
        modelPlaceholder: '留空仅探测就绪；填写则校验 /readyz 自报模型一致',
        modelOptional: true,
        supportsRemoteModels: false,
      },
    ],
  },
  {
    key: 'llm',
    configKey: 'ai.llm.config',
    label: 'AI 导读模型',
    desc: '通过标准 OpenAI 兼容对话接口（OpenAI / DeepSeek / 百炼兼容模式 / Ollama / vLLM 等）生成摘要与章节时间轴。',
    activeLabel: '当前启用导读模型',
    keyLabel: '项目标识',
    keyPlaceholder: '如 deepseek-chat / qwen-plus',
    keyHint: '在表格与启用下拉框中展示的唯一标识，可由所选模型 ID 自动生成。',
    addLabel: '添加导读模型',
    emptyTableText: '尚未添加导读模型；点击右上角「添加导读模型」接入 OpenAI 兼容端点。',
    drivers: [
      {
        value: 'openai_compat',
        label: 'OpenAI 兼容接口',
        shortLabel: 'OpenAI 兼容',
        desc: '探测 /models，调用 /chat/completions（JSON Schema 输出）',
        endpointLabel: 'API 地址（Base URL）',
        endpointPlaceholder: 'https://api.deepseek.com/v1',
        modelLabel: '模型 ID',
        modelPlaceholder: '可点击上方「拉取模型列表」选择，或直接输入',
        modelOptional: false,
        supportsRemoteModels: true,
      },
    ],
  },
]

export const AI_DEFAULT_CONFIGS: Record<AIConfigName, ProviderConfig> = {
  visual: {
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
  },
  asr: {
    active_model: 'moss_transcribe',
    models: {
      moss_transcribe: {
        driver: 'local_python',
        endpoint: 'http://127.0.0.1:8101',
      },
    },
  },
  llm: {
    active_model: '',
    models: {},
  },
}

export function capabilitySpec(name: AIConfigName): AICapabilitySpec {
  return AI_CAPABILITIES.find((c) => c.key === name) ?? AI_CAPABILITIES[0]
}

export function driverSpec(name: AIConfigName, driver: string): DriverOption | undefined {
  return capabilitySpec(name).drivers.find((d) => d.value === driver)
}

export function driverShortLabel(name: AIConfigName, driver: string): string {
  return driverSpec(name, driver)?.shortLabel ?? driver
}

export function cloneProviderConfig(cfg: ProviderConfig): ProviderConfig {
  return JSON.parse(JSON.stringify(cfg)) as ProviderConfig
}

export function defaultProviderConfig(name: AIConfigName): ProviderConfig {
  return cloneProviderConfig(AI_DEFAULT_CONFIGS[name])
}

export function isMaskedCredential(value: string | undefined): boolean {
  return Boolean(value && value.includes('***'))
}

export interface ModelFieldVisibility {
  endpoint: boolean
  model: boolean
  credential: boolean
  dim: boolean
  batchSize: boolean
  vision: boolean
  supportsRemoteModels: boolean
}

export function fieldsForModel(name: AIConfigName, m: ProviderModel | undefined): ModelFieldVisibility {
  const driver = m?.driver ?? ''
  const drvSpec = driverSpec(name, driver)
  if (name === 'asr') {
    return {
      endpoint: true,
      model: true,
      credential: false,
      dim: false,
      batchSize: false,
      vision: false,
      supportsRemoteModels: false,
    }
  }
  if (name === 'visual') {
    return {
      endpoint: true,
      model: true,
      credential: driver === 'openai_compat' || driver === 'bailian' || Boolean(m?.credential),
      dim: true,
      batchSize: true,
      vision: false,
      supportsRemoteModels: Boolean(drvSpec?.supportsRemoteModels),
    }
  }
  return {
    endpoint: true,
    model: true,
    credential: true,
    dim: false,
    batchSize: false,
    vision: true,
    supportsRemoteModels: true,
  }
}

export function defaultNewModel(name: AIConfigName): ProviderModel {
  if (name === 'visual') {
    return {
      driver: 'local_python',
      endpoint: 'http://127.0.0.1:8102',
      dim: 2048,
      batch_size: 32,
    }
  }
  if (name === 'asr') {
    return {
      driver: 'local_python',
      endpoint: 'http://127.0.0.1:8101',
    }
  }
  return {
    driver: 'openai_compat',
    endpoint: '',
    model: '',
  }
}

/** Configured model rows displayed in the capability table. */
export function tableEntriesFor(cfg: ProviderConfig | null | undefined): [string, ProviderModel][] {
  if (!cfg?.models) return []
  return Object.entries(cfg.models).filter(
    ([, m]) => Boolean(m && typeof m === 'object'),
  )
}

export interface ActiveOption {
  value: string
  label: string
  meta: string
}

/** Options for the top "当前启用..." Select dropdown.
 *  LLM exposes "暂不启用" (mapped to active_model === "") plus all table rows. */
export function activeOptionsFor(name: AIConfigName, cfg: ProviderConfig | null | undefined): ActiveOption[] {
  const out: ActiveOption[] = []
  if (name === 'llm') {
    out.push({ value: NONE_ACTIVE_SELECT_VALUE, label: '暂不启用', meta: '' })
  }

  for (const [key, m] of tableEntriesFor(cfg)) {
    const meta = name === 'llm'
      ? (m.model && m.model !== key ? m.model : 'OpenAI 兼容')
      : name === 'visual'
        ? `${driverShortLabel(name, m.driver)} · ${m.dim || 2048}d`
        : m.endpoint || '本地 Python'
    out.push({ value: key, label: key, meta })
  }
  return out
}

/** Derive a clean table key from a selected remote model ID (e.g. "deepseek-ai/DeepSeek-V3" -> "deepseek-v3"). */
export function suggestKeyFromModelId(modelId: string, existingKeys: string[]): string {
  const tail = modelId.trim().split('/').pop() ?? ''
  const base = tail
    .toLowerCase()
    .replace(/[^a-z0-9._-]+/g, '_')
    .replace(/^_+|_+$/g, '')
    .slice(0, 48)
  if (!base) return ''
  const taken = new Set(existingKeys)
  if (!taken.has(base)) return base
  for (let i = 2; i <= 99; i++) {
    const candidate = `${base}_${i}`
    if (!taken.has(candidate)) return candidate
  }
  return base
}

/** Clean a single model entry according to capability + driver rules. */
export function cleanModel(name: AIConfigName, m: ProviderModel): ProviderModel {
  const driver = (m.driver ?? '').trim()
  const vis = fieldsForModel(name, m)
  const out: ProviderModel = { driver }
  if (vis.endpoint && m.endpoint?.trim()) out.endpoint = m.endpoint.trim()
  if (vis.credential && m.credential?.trim()) out.credential = m.credential.trim()
  if (vis.model && m.model?.trim()) out.model = m.model.trim()
  if (vis.dim) {
    const dim = Number(m.dim)
    if (Number.isFinite(dim) && dim > 0) out.dim = dim
  }
  if (vis.batchSize) {
    const bs = Number(m.batch_size)
    if (Number.isFinite(bs) && bs > 0) out.batch_size = Math.trunc(bs)
  }
  if (vis.vision && m.vision) out.vision = true
  return out
}

/** Serialize a ProviderConfig cleanly. Setting LLM active_model to "" ("暂不启用")
 *  preserves all configured LLM model rows in `models`. */
export function cleanProviderConfig(name: AIConfigName, cfg: ProviderConfig): ProviderConfig {
  const models: Record<string, ProviderModel> = {}
  for (const [key, m] of Object.entries(cfg.models ?? {})) {
    if (!m || typeof m !== 'object') continue
    models[key] = cleanModel(name, m)
  }

  let active = (cfg.active_model ?? '').trim()
  if (name === 'llm') {
    if (!active || !models[active]) {
      active = ''
    }
  } else if (!models[active]) {
    const first = Object.keys(models)[0]
    if (first) active = first
  }

  return {
    active_model: active,
    models,
  }
}

function isHttpEndpoint(raw: string): boolean {
  try {
    const u = new URL(raw)
    return (u.protocol === 'http:' || u.protocol === 'https:') && Boolean(u.host)
  } catch {
    return false
  }
}

export function validateModelEntry(
  name: AIConfigName,
  key: string,
  m: ProviderModel,
  opts: { isCreate?: boolean; existingKeys?: string[] } = {},
): string {
  const spec = capabilitySpec(name)
  const trimmedKey = key.trim()
  if (!trimmedKey) return `请填写${spec.keyLabel}`
  if (!/^[a-zA-Z0-9._-]+$/.test(trimmedKey)) {
    return `${spec.keyLabel}仅允许字母、数字、点、下划线或连字符`
  }
  if (opts.isCreate && opts.existingKeys?.includes(trimmedKey)) {
    return `标识「${trimmedKey}」已存在`
  }

  const driver = (m.driver ?? '').trim()
  const allowedDrivers = new Set<string>(spec.drivers.map((d) => d.value))
  if (!allowedDrivers.has(driver)) {
    return `${spec.label}不支持驱动「${driver || '空'}」（仅允许：${spec.drivers.map((d) => d.value).join(' / ')}）`
  }

  const ep = (m.endpoint ?? '').trim()
  if (!ep) return `请填写「${trimmedKey}」的服务地址`
  if (!isHttpEndpoint(ep)) {
    return `「${trimmedKey}」的服务地址必须是完整的 http:// 或 https:// URL`
  }

  const drvSpec = driverSpec(name, driver)
  if (drvSpec && !drvSpec.modelOptional && !(m.model ?? '').trim()) {
    return `请填写或拉取选择「${trimmedKey}」的模型 ID`
  }

  if (name === 'visual') {
    if (m.dim !== undefined && m.dim !== 0 && !(VISUAL_DIMS as readonly number[]).includes(Number(m.dim))) {
      return `「${trimmedKey}」的向量维度仅支持 64 / 128 / 256 / 512 / 1024 / 2048`
    }
    if (m.batch_size !== undefined && m.batch_size !== 0) {
      const bs = Number(m.batch_size)
      if (!Number.isInteger(bs) || bs < 1) {
        return `「${trimmedKey}」的单批帧数必须是正整数`
      }
      if (driver === 'bailian' && bs > 10) {
        return `阿里云百炼单批上限为 10 帧（当前填写 ${bs}）`
      }
    }
  }
  return ''
}

export interface AIValidationIssue {
  message: string
  modelKey?: string
}

export function validateAIConfig(name: AIConfigName, cfg: ProviderConfig): AIValidationIssue | null {
  const spec = capabilitySpec(name)
  if (!cfg.models || typeof cfg.models !== 'object' || Array.isArray(cfg.models)) {
    return { message: 'models 必须是对象' }
  }
  const entries = Object.entries(cfg.models)
  const active = (cfg.active_model ?? '').trim()

  if (name !== 'llm') {
    if (!entries.length) return { message: '至少需要保留一个模型配置' }
    if (!active) return { message: `请选择${spec.activeLabel}` }
  }
  if (active && !cfg.models[active]) {
    return { message: `当前启用项「${active}」不在已注册列表中` }
  }

  const ordered = active
    ? [[active, cfg.models[active]] as const, ...entries.filter(([k]) => k !== active)]
    : entries

  for (const [key, m] of ordered) {
    if (!m || typeof m !== 'object' || Array.isArray(m)) {
      return { modelKey: key, message: `配置「${key}」格式无效` }
    }
    const err = validateModelEntry(name, key, m)
    if (err) return { modelKey: key, message: err }
  }
  return null
}

/** Turn backend validation / probe rejections into readable Chinese while keeping
 *  actionable endpoint/model diagnostics. */
export function describeAIError(err: unknown): string {
  const raw = err instanceof Error ? err.message : String(err)
  const prefix = 'invalid_config: '
  if (!raw.startsWith(prefix)) return friendlyError(err)

  const detail = raw.slice(prefix.length).trim()
  let m: RegExpMatchArray | null

  if ((m = detail.match(/^probe ([^:]+): (.+)$/))) {
    const [, url, reason] = m
    if (reason.includes('status 401') || reason.includes('status 403')) {
      return `拉取模型列表失败（${url}）：鉴权被拒绝（${reason}），请检查 API 凭据`
    }
    if (reason.includes('connection refused')) {
      return `无法连接端点（${url}）：目标端口拒绝连接`
    }
    return `拉取模型列表失败（${url}）：${reason}`
  }
  if ((m = detail.match(/^model "([^"]+)" probe ([^:]+): (.+)$/))) {
    const [, key, url, reason] = m
    if (reason.includes('status 401') || reason.includes('status 403')) {
      return `探测「${key}」失败（${url}）：鉴权被拒绝（${reason}），请检查 API 凭据`
    }
    if (reason.includes('connection refused')) {
      return `无法连接「${key}」端点（${url}）：目标端口拒绝连接，请确认服务已启动`
    }
    return `探测「${key}」失败（${url}）：${reason}`
  }
  if ((m = detail.match(/^model "([^"]+)" endpoint serves "([^"]+)", config says "([^"]+)"$/))) {
    return `模型名不匹配：端点实际加载为「${m[2]}」，当前填写为「${m[3]}」`
  }
  if ((m = detail.match(/^model "([^"]+)" endpoint \/readyz did not report a model, config says "([^"]+)"$/))) {
    return `端点 /readyz 未返回模型名，无法校验「${m[2]}」（可留空校验模型名）`
  }
  if ((m = detail.match(/^model "([^"]+)" endpoint does not offer "([^"]+)"$/))) {
    return `远端 /models 列表中未找到模型「${m[2]}」，请重新拉取选择或核对模型 ID`
  }
  if ((m = detail.match(/^model "([^"]+)" dim (\d+) is not offered by the endpoint (.+)$/))) {
    return `端点不支持维度 ${m[2]}（服务端支持：${m[3]}）`
  }
  if ((m = detail.match(/^model "([^"]+)" driver "([^"]+)" is not allowed for (.+)$/))) {
    return `配置「${m[1]}」不支持驱动「${m[2]}」`
  }
  if ((m = detail.match(/^model "([^"]+)" needs an endpoint$/))) {
    return `请填写「${m[1]}」的服务地址`
  }
  if ((m = detail.match(/^model "([^"]+)" endpoint "([^"]*)" is not an http\(s\) URL$/))) {
    return `「${m[1]}」的服务地址「${m[2]}」不是合法的 http(s) URL`
  }

  return '配置校验失败：' + detail
}
