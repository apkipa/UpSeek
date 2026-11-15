<script setup lang="ts">
import { computed, ref, watch, type Component } from 'vue'
import {
  AudioLines,
  Eye,
  EyeOff,
  KeyRound,
  LoaderCircle,
  PlugZap,
  RefreshCw,
  ScanSearch,
  Sparkles,
  X,
} from '@lucide/vue'
import { api, type AIConfigName, type ProviderConfig, type ProviderModel } from '../../api'
import {
  VISUAL_DIMS,
  capabilitySpec,
  cleanModel,
  defaultNewModel,
  describeAIError,
  driverSpec,
  fieldsForModel,
  isMaskedCredential,
  suggestKeyFromModelId,
  validateModelEntry,
} from '../../aiConfig'
import AlertBanner from '../AlertBanner.vue'
import ToggleSwitch from '../ToggleSwitch.vue'
import { Button } from '../ui/button'
import { Input } from '../ui/input'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '../ui/select'
import { Sheet, SheetClose, SheetContent, SheetDescription, SheetTitle } from '../ui/sheet'

const props = defineProps<{
  open: boolean
  capability: AIConfigName
  mode: 'create' | 'edit'
  initialKey: string
  initialModel: ProviderModel | null
  existingKeys: string[]
  savedMaskedCred: string
  currentlyActive: boolean
  defaultActivate: boolean
}>()

const emit = defineEmits<{
  close: []
  apply: [payload: { key: string; model: ProviderModel; activate: boolean }]
}>()

const draftKey = ref('')
const keyTouched = ref(false)
const draft = ref<ProviderModel>(defaultNewModel('llm'))
const activateAfterApply = ref(false)

const credEditing = ref(false)
const credRevealed = ref(false)

const remoteModels = ref<string[]>([])
const manualModelMode = ref(false)
const loadingModels = ref(false)
const probing = ref(false)
const error = ref('')
const notice = ref('')

const spec = computed(() => capabilitySpec(props.capability))
const drvSpec = computed(() => driverSpec(props.capability, draft.value.driver))
const vis = computed(() => fieldsForModel(props.capability, draft.value))

function headerIcon(name: AIConfigName): Component {
  if (name === 'visual') return ScanSearch
  if (name === 'asr') return AudioLines
  return Sparkles
}

watch(
  () => props.open,
  (open) => {
    if (!open) return
    const src = props.initialModel
      ? (JSON.parse(JSON.stringify(props.initialModel)) as ProviderModel)
      : defaultNewModel(props.capability)
    if (props.capability === 'visual' && !src.dim) src.dim = 2048
    draft.value = src
    draftKey.value = props.initialKey
    keyTouched.value = props.mode === 'edit' || Boolean(props.initialKey)
    activateAfterApply.value = props.mode === 'create' ? props.defaultActivate : false
    credEditing.value = false
    credRevealed.value = false
    remoteModels.value = []
    manualModelMode.value = false
    loadingModels.value = false
    probing.value = false
    error.value = ''
    notice.value = ''
  },
  { immediate: true },
)

const isShowingMaskedReadonly = computed(
  () => isMaskedCredential(draft.value.credential) && !credEditing.value,
)

const modelSelectChoices = computed(() => {
  const cur = (draft.value.model ?? '').trim()
  if (!cur || remoteModels.value.includes(cur)) return remoteModels.value
  return [cur, ...remoteModels.value]
})

function onKeyInput(val: string | number) {
  draftKey.value = String(val)
  keyTouched.value = true
  error.value = ''
  notice.value = ''
}

function onDriverSelect(nextDriver: string) {
  if (props.mode !== 'create') return
  draft.value.driver = nextDriver
  remoteModels.value = []
  manualModelMode.value = false
  if (props.capability === 'visual') {
    if (nextDriver === 'local_python' && !draft.value.endpoint) {
      draft.value.endpoint = 'http://127.0.0.1:8102'
    } else if (nextDriver !== 'local_python' && draft.value.endpoint === 'http://127.0.0.1:8102') {
      draft.value.endpoint = ''
    }
    if (nextDriver === 'bailian') {
      if (!draft.value.batch_size || draft.value.batch_size > 10) draft.value.batch_size = 10
    } else if (!draft.value.batch_size || draft.value.batch_size === 10) {
      draft.value.batch_size = 32
    }
  }
  error.value = ''
  notice.value = ''
}

function onEndpointInput(val: string | number) {
  draft.value.endpoint = String(val)
  error.value = ''
  notice.value = ''
}

function onModelChange(val: string | number) {
  const next = String(val)
  draft.value.model = next
  if (props.mode === 'create' && props.capability === 'llm' && !keyTouched.value) {
    const suggested = suggestKeyFromModelId(next, props.existingKeys)
    if (suggested) draftKey.value = suggested
  }
  error.value = ''
  notice.value = ''
}

function onDimChange(val: string) {
  const n = Number(val)
  if (Number.isFinite(n) && n > 0) draft.value.dim = n
  error.value = ''
  notice.value = ''
}

function onBatchSizeInput(val: string | number) {
  const raw = String(val).trim()
  if (!raw) {
    delete draft.value.batch_size
  } else {
    const n = Number(raw)
    draft.value.batch_size = Number.isFinite(n) ? Math.trunc(n) : undefined
  }
  error.value = ''
  notice.value = ''
}

function startCredentialEdit() {
  credEditing.value = true
  credRevealed.value = false
  draft.value.credential = ''
  error.value = ''
  notice.value = ''
}

function clearCredential() {
  credEditing.value = true
  credRevealed.value = false
  draft.value.credential = ''
  error.value = ''
  notice.value = ''
}

function restoreSavedCredential() {
  if (!props.savedMaskedCred) return
  credEditing.value = false
  credRevealed.value = false
  draft.value.credential = props.savedMaskedCred
  error.value = ''
}

function onCredentialInput(val: string | number) {
  draft.value.credential = String(val)
  error.value = ''
  notice.value = ''
}

async function fetchRemoteModels() {
  const ep = (draft.value.endpoint ?? '').trim()
  if (!ep) {
    error.value = '请先填写 API 地址后再拉取模型列表'
    return
  }
  loadingModels.value = true
  error.value = ''
  notice.value = ''
  try {
    const res = await api.listAIModels(props.capability, {
      model_key: props.mode === 'edit' ? draftKey.value : undefined,
      endpoint: ep,
      credential: draft.value.credential,
    })
    if (!res.models.length) {
      error.value = '远端 /models 返回为空，请直接手动输入模型 ID'
      manualModelMode.value = true
      return
    }
    remoteModels.value = res.models
    manualModelMode.value = false
    if (!(draft.value.model ?? '').trim()) {
      onModelChange(res.models[0])
    }
    notice.value = `已获取 ${res.models.length} 个可用模型`
  } catch (e) {
    error.value = describeAIError(e)
  } finally {
    loadingModels.value = false
  }
}

function validateCurrent(): { key: string; cleaned: ProviderModel } | null {
  let key = draftKey.value.trim()
  if (!key && props.mode === 'create' && props.capability === 'llm' && draft.value.model?.trim()) {
    key = suggestKeyFromModelId(draft.value.model, props.existingKeys)
    if (key) draftKey.value = key
  }
  const msg = validateModelEntry(props.capability, key, draft.value, {
    isCreate: props.mode === 'create',
    existingKeys: props.existingKeys,
  })
  if (msg) {
    error.value = msg
    return null
  }
  return { key, cleaned: cleanModel(props.capability, draft.value) }
}

async function probeDraft() {
  if (probing.value || loadingModels.value) return
  error.value = ''
  notice.value = ''
  const checked = validateCurrent()
  if (!checked) return

  probing.value = true
  try {
    const probeConfig: ProviderConfig = {
      active_model: checked.key,
      models: {
        [checked.key]: checked.cleaned,
      },
    }
    await api.testAIConfig(props.capability, probeConfig)
    notice.value = '连接与模型探测通过'
  } catch (e) {
    error.value = describeAIError(e)
  } finally {
    probing.value = false
  }
}

function submitDrawer() {
  error.value = ''
  const checked = validateCurrent()
  if (!checked) return
  emit('apply', {
    key: checked.key,
    model: checked.cleaned,
    activate: activateAfterApply.value,
  })
}
</script>

<template>
  <Sheet :open="open" @update:open="(v: boolean) => { if (!v && !probing) emit('close') }">
    <SheetContent class="w-[min(460px,100%)]">
      <header class="flex items-center gap-2.5 border-b border-border px-4 py-3.5">
        <span class="grid size-[30px] flex-none place-items-center rounded-[9px] bg-brand-soft text-brand">
          <component :is="headerIcon(capability)" :size="16" />
        </span>
        <div class="grid min-w-0 flex-1 gap-0.5">
          <SheetTitle class="m-0 text-[14px] font-semibold text-foreground">
            {{ mode === 'create' ? spec.addLabel : `编辑 · ${draftKey}` }}
          </SheetTitle>
          <SheetDescription class="m-0 text-[11.5px] text-muted-foreground">
            {{ spec.label }}（{{ spec.configKey }}）
          </SheetDescription>
        </div>
        <SheetClose as-child>
          <Button type="button" variant="ghost" size="icon-sm" :disabled="probing" aria-label="关闭抽屉">
            <X :size="16" />
          </Button>
        </SheetClose>
      </header>

      <form
        id="ai-model-drawer-form"
        class="grid content-start gap-3.5 overflow-y-auto px-4 py-4 [scrollbar-gutter:stable]"
        @submit.prevent="submitDrawer"
      >
        <!-- For Visual & ASR: Key and Driver come first; for LLM: Connection -> Fetch Model -> Key -->
        <template v-if="capability !== 'llm'">
          <div class="grid gap-1.5">
            <span class="text-xs font-medium text-foreground-soft">{{ spec.keyLabel }}</span>
            <Input
              v-if="mode === 'create'"
              :model-value="draftKey"
              :placeholder="spec.keyPlaceholder"
              :aria-label="spec.keyLabel"
              autocomplete="off"
              spellcheck="false"
              @update:model-value="onKeyInput"
            />
            <div
              v-else
              class="flex h-9 items-center rounded-[9px] border border-border bg-secondary/45 px-3 font-mono text-[13px] text-foreground"
            >
              {{ draftKey }}
            </div>
            <span v-if="mode === 'create'" class="text-[11.5px] leading-snug text-muted-foreground">
              {{ spec.keyHint }}
            </span>
          </div>

          <div class="grid gap-1.5">
            <span class="text-xs font-medium text-foreground-soft">驱动协议</span>
            <Select
              v-if="mode === 'create' && spec.drivers.length > 1"
              :model-value="draft.driver"
              @update:model-value="onDriverSelect(String($event))"
            >
              <SelectTrigger aria-label="驱动协议">
                <SelectValue placeholder="选择驱动协议">
                  {{ drvSpec?.label ?? draft.driver }}
                </SelectValue>
              </SelectTrigger>
              <SelectContent>
                <SelectItem v-for="drv in spec.drivers" :key="drv.value" :value="drv.value">
                  {{ drv.label }}
                  <template #meta>
                    <span class="ml-auto font-mono text-[11px] text-muted-foreground">{{ drv.value }}</span>
                  </template>
                </SelectItem>
              </SelectContent>
            </Select>
            <div
              v-else
              class="flex h-9 items-center justify-between rounded-[9px] border border-border bg-secondary/45 px-3 text-[13px] text-foreground"
            >
              <span>{{ drvSpec?.label ?? draft.driver }}</span>
              <code class="font-mono text-[11px] text-muted-foreground">{{ draft.driver }}</code>
            </div>
            <span
              v-if="mode === 'edit' && capability === 'visual'"
              class="text-[11.5px] leading-snug text-muted-foreground"
            >
              已有向量空间不可更换驱动以免污染同一集合；接入异构模型请添加新向量空间。
            </span>
          </div>
        </template>

        <!-- For LLM: explicit read-only protocol indicator (strictly openai_compat) -->
        <div v-else class="flex items-center justify-between rounded-[9px] border border-border bg-secondary/35 px-3 py-2 text-xs">
          <span class="text-muted-foreground">接口协议</span>
          <span class="inline-flex items-center gap-1.5 font-medium text-foreground">
            OpenAI 兼容接口
            <code class="rounded-[4px] border border-border bg-card px-1.5 py-px font-mono text-[11px] text-muted-foreground">
              openai_compat
            </code>
          </span>
        </div>

        <!-- Endpoint -->
        <div v-if="vis.endpoint" class="grid gap-1.5">
          <span class="text-xs font-medium text-foreground-soft">
            {{ drvSpec?.endpointLabel || '服务地址' }}
          </span>
          <Input
            :model-value="draft.endpoint ?? ''"
            :placeholder="drvSpec?.endpointPlaceholder || ''"
            aria-label="服务地址"
            autocomplete="off"
            spellcheck="false"
            @update:model-value="onEndpointInput"
          />
          <span v-if="capability === 'llm'" class="text-[11.5px] leading-snug text-muted-foreground">
            支持根地址或完整前缀（如 /v1、/compatible-mode/v1、/api/v3）。
          </span>
        </div>

        <!-- Credential (placed above Model ID so user can fetch /models right after filling URL + Key) -->
        <div v-if="vis.credential" class="grid gap-1.5">
          <div class="flex items-center justify-between gap-2">
            <span class="text-xs font-medium text-foreground-soft">API 凭据（Bearer Key）</span>
            <Button
              v-if="!isShowingMaskedReadonly && savedMaskedCred"
              type="button"
              variant="link"
              size="inline"
              class="text-xs"
              @click="restoreSavedCredential"
            >
              保留原凭据
            </Button>
          </div>

          <div
            v-if="isShowingMaskedReadonly"
            class="flex h-9 items-center justify-between gap-2 rounded-[9px] border border-border bg-secondary/45 px-3 text-xs"
          >
            <span class="inline-flex min-w-0 items-center gap-1.5 text-foreground">
              <KeyRound :size="13" class="flex-none text-ok" />
              <span class="truncate">已保存凭据（<code class="font-mono">{{ draft.credential }}</code>）</span>
            </span>
            <span class="flex flex-none items-center gap-2">
              <Button type="button" variant="link" size="inline" class="text-xs" @click="startCredentialEdit">
                更换
              </Button>
              <Button
                type="button"
                variant="link"
                size="inline"
                class="text-xs text-muted-foreground hover:text-err"
                @click="clearCredential"
              >
                清空
              </Button>
            </span>
          </div>

          <div v-else class="relative">
            <Input
              type="text"
              :model-value="draft.credential ?? ''"
              placeholder="填写 API Key（本地免鉴权服务可留空）"
              aria-label="API 凭据"
              autocomplete="off"
              autocorrect="off"
              autocapitalize="off"
              spellcheck="false"
              data-1p-ignore
              data-lpignore="true"
              data-form-type="other"
              class="pr-9 font-mono text-xs"
              :class="draft.credential && !credRevealed ? 'secret-disc' : ''"
              @update:model-value="onCredentialInput"
            />
            <button
              v-if="draft.credential"
              type="button"
              class="absolute top-1/2 right-1.5 grid size-6 -translate-y-1/2 place-items-center rounded-[6px] border-0 bg-transparent text-muted-foreground transition-colors hover:bg-hover hover:text-foreground"
              :aria-label="credRevealed ? '隐藏凭据' : '显示凭据'"
              @click="credRevealed = !credRevealed"
            >
              <EyeOff v-if="credRevealed" :size="13" />
              <Eye v-else :size="13" />
            </button>
          </div>
        </div>

        <!-- Model ID (with remote /models dropdown picker for openai_compat) -->
        <div v-if="vis.model" class="grid gap-1.5">
          <div class="flex flex-wrap items-center justify-between gap-2">
            <span class="text-xs font-medium text-foreground-soft">
              {{ drvSpec?.modelLabel || '模型 ID' }}
            </span>
            <div v-if="vis.supportsRemoteModels" class="flex items-center gap-2">
              <Button
                v-if="remoteModels.length > 0"
                type="button"
                variant="link"
                size="inline"
                class="text-xs text-muted-foreground hover:text-foreground"
                @click="manualModelMode = !manualModelMode"
              >
                {{ manualModelMode ? `从列表选择 (${remoteModels.length})` : '手动输入' }}
              </Button>
              <Button
                type="button"
                variant="link"
                size="inline"
                class="text-xs"
                :disabled="loadingModels || probing"
                @click="fetchRemoteModels"
              >
                <RefreshCw :size="12" :class="{ 'animate-spin': loadingModels }" />
                {{ loadingModels ? '拉取中…' : remoteModels.length ? '重新拉取' : '拉取模型列表' }}
              </Button>
            </div>
          </div>

          <Select
            v-if="vis.supportsRemoteModels && remoteModels.length > 0 && !manualModelMode"
            :model-value="draft.model ?? ''"
            @update:model-value="onModelChange(String($event))"
          >
            <SelectTrigger aria-label="选择远端模型 ID">
              <SelectValue placeholder="从远端模型列表中选择">
                {{ draft.model || '选择模型 ID' }}
              </SelectValue>
            </SelectTrigger>
            <SelectContent>
              <SelectItem v-for="mId in modelSelectChoices" :key="mId" :value="mId">
                <span class="font-mono text-[12.5px]">{{ mId }}</span>
              </SelectItem>
            </SelectContent>
          </Select>

          <Input
            v-else
            :model-value="draft.model ?? ''"
            :placeholder="drvSpec?.modelPlaceholder || ''"
            aria-label="模型 ID"
            autocomplete="off"
            spellcheck="false"
            @update:model-value="onModelChange"
          />
        </div>

        <!-- LLM Item Key (auto-derived from Model ID in create mode, customizable) -->
        <div v-if="capability === 'llm'" class="grid gap-1.5">
          <span class="text-xs font-medium text-foreground-soft">{{ spec.keyLabel }}</span>
          <Input
            v-if="mode === 'create'"
            :model-value="draftKey"
            :placeholder="spec.keyPlaceholder"
            :aria-label="spec.keyLabel"
            autocomplete="off"
            spellcheck="false"
            @update:model-value="onKeyInput"
          />
          <div
            v-else
            class="flex h-9 items-center rounded-[9px] border border-border bg-secondary/45 px-3 font-mono text-[13px] text-foreground"
          >
            {{ draftKey }}
          </div>
          <span v-if="mode === 'create'" class="text-[11.5px] leading-snug text-muted-foreground">
            {{ spec.keyHint }}
          </span>
        </div>

        <!-- Visual MRL Dimension -->
        <div v-if="vis.dim" class="grid gap-1.5">
          <span class="text-xs font-medium text-foreground-soft">向量维度（MRL）</span>
          <Select
            :model-value="String(draft.dim || 2048)"
            @update:model-value="onDimChange(String($event))"
          >
            <SelectTrigger aria-label="向量维度">
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectItem v-for="d in VISUAL_DIMS" :key="d" :value="String(d)">
                {{ d === 2048 ? '2048 维（默认全维）' : d + ' 维' }}
              </SelectItem>
            </SelectContent>
          </Select>
        </div>

        <!-- Visual Batch Size -->
        <div v-if="vis.batchSize" class="grid gap-1.5">
          <span class="text-xs font-medium text-foreground-soft">
            单批编码帧数
            <span v-if="draft.driver === 'bailian'" class="font-normal text-muted-foreground">（百炼上限 10）</span>
          </span>
          <Input
            type="number"
            :min="1"
            :max="draft.driver === 'bailian' ? 10 : 256"
            :model-value="draft.batch_size ?? ''"
            :placeholder="draft.driver === 'bailian' ? '默认 10' : '默认 32'"
            aria-label="单批编码帧数"
            @update:model-value="onBatchSizeInput"
          />
        </div>

        <!-- LLM Vision Cover Toggle -->
        <div
          v-if="vis.vision"
          class="flex items-center justify-between gap-3 rounded-[9px] border border-border/80 bg-secondary/25 px-3 py-2.5"
        >
          <div class="grid gap-0.5">
            <span class="text-[13px] font-medium text-foreground">附带视频封面图输入</span>
            <span class="text-xs text-muted-foreground">需所选模型支持多模态图片理解（如 gpt-4o / qwen-vl）</span>
          </div>
          <ToggleSwitch
            :model-value="Boolean(draft.vision)"
            @update:model-value="draft.vision = $event"
          >
            <span class="sr-only">附带视频封面图输入</span>
          </ToggleSwitch>
        </div>

        <!-- Activate immediately toggle -->
        <div
          v-if="mode === 'create' || !currentlyActive"
          class="flex items-center justify-between gap-3 rounded-[9px] border border-border/80 bg-secondary/25 px-3 py-2.5"
        >
          <div class="grid gap-0.5">
            <span class="text-[13px] font-medium text-foreground">设为{{ spec.activeLabel }}</span>
            <span class="text-xs text-muted-foreground">勾选后自动切换上方启用下拉框至此项</span>
          </div>
          <ToggleSwitch
            :model-value="activateAfterApply"
            @update:model-value="activateAfterApply = $event"
          >
            <span class="sr-only">设为当前启用</span>
          </ToggleSwitch>
        </div>

        <AlertBanner v-if="error" tone="err">{{ error }}</AlertBanner>
        <p v-else-if="notice" class="m-0 text-xs text-ok">{{ notice }}</p>
      </form>

      <footer class="flex flex-wrap items-center gap-2 border-t border-border bg-[color:var(--modal-foot-bg)] px-4 py-3">
        <Button
          type="button"
          variant="outline"
          size="sm"
          :disabled="probing || loadingModels"
          @click="probeDraft"
        >
          <LoaderCircle v-if="probing" :size="13" class="animate-spin" />
          <PlugZap v-else :size="13" />
          {{ probing ? '探测中…' : '测试连接' }}
        </Button>

        <div class="ml-auto flex items-center gap-2">
          <Button type="button" variant="outline" size="sm" :disabled="probing" @click="emit('close')">
            取消
          </Button>
          <Button type="submit" form="ai-model-drawer-form" size="sm" :disabled="probing">
            {{ mode === 'create' ? '添加项目' : '完成编辑' }}
          </Button>
        </div>
      </footer>
    </SheetContent>
  </Sheet>
</template>
