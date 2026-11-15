// @vitest-environment happy-dom
import { flushPromises, mount } from '@vue/test-utils'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { api, type AIConfigMap } from './api'
import {
  NONE_ACTIVE_SELECT_VALUE,
  activeOptionsFor,
  capabilitySpec,
  cleanProviderConfig,
  defaultProviderConfig,
  describeAIError,
  fieldsForModel,
  suggestKeyFromModelId,
  tableEntriesFor,
  validateAIConfig,
} from './aiConfig'
import AdminAI from './components/admin/AdminAI.vue'

afterEach(() => {
  vi.restoreAllMocks()
  document.body.innerHTML = ''
})

describe('aiConfig domain logic & strict driver isolation', () => {
  it('isolates allowed drivers strictly per capability with no stub driver', () => {
    expect(capabilitySpec('asr').drivers.map((d) => d.value)).toEqual(['local_python'])
    expect(capabilitySpec('llm').drivers.map((d) => d.value)).toEqual(['openai_compat'])
    expect(capabilitySpec('visual').drivers.map((d) => d.value)).toEqual([
      'local_python',
      'openai_compat',
      'bailian',
    ])

    // Default LLM starts cleanly unconfigured with empty models
    expect(defaultProviderConfig('llm')).toEqual({
      active_model: '',
      models: {},
    })
    expect(validateAIConfig('llm', defaultProviderConfig('llm'))).toBeNull()

    // Cross-stage drivers on LLM must be rejected
    for (const badDriver of ['local_python', 'bailian', 'stub']) {
      expect(
        validateAIConfig('llm', {
          active_model: 'bad',
          models: {
            bad: {
              driver: badDriver,
              endpoint: 'https://api.deepseek.com/v1',
              model: 'deepseek-chat',
            },
          },
        })?.message,
      ).toContain('不支持驱动')
    }

    // Non-local_python drivers on ASR must be rejected
    expect(
      validateAIConfig('asr', {
        active_model: 'cloud_asr',
        models: {
          cloud_asr: {
            driver: 'openai_compat',
            endpoint: 'https://api.openai.com/v1',
            model: 'whisper-1',
          },
        },
      })?.message,
    ).toContain('不支持驱动')
  })

  it('keeps LLM table rows intact when pausing active_model to empty string ("暂不启用")', () => {
    const cfg = cleanProviderConfig('llm', {
      active_model: '',
      models: {
        deepseek: {
          driver: 'openai_compat',
          endpoint: 'https://api.deepseek.com/v1',
          model: 'deepseek-chat',
          credential: 'sk-***',
          vision: false,
        },
      },
    })

    expect(cfg).toEqual({
      active_model: '',
      models: {
        deepseek: {
          driver: 'openai_compat',
          endpoint: 'https://api.deepseek.com/v1',
          model: 'deepseek-chat',
          credential: 'sk-***',
        },
      },
    })

    expect(tableEntriesFor(cfg).map(([k]) => k)).toEqual(['deepseek'])
    expect(activeOptionsFor('llm', cfg).map((o) => o.value)).toEqual([
      NONE_ACTIVE_SELECT_VALUE,
      'deepseek',
    ])
  })

  it('derives clean deduplicated keys from remote model IDs and exposes capability fields', () => {
    expect(suggestKeyFromModelId('deepseek-ai/DeepSeek-V3', [])).toBe('deepseek-v3')
    expect(suggestKeyFromModelId('deepseek-ai/DeepSeek-V3', ['deepseek-v3'])).toBe('deepseek-v3_2')

    expect(fieldsForModel('llm', { driver: 'openai_compat' })).toMatchObject({
      endpoint: true,
      model: true,
      credential: true,
      vision: true,
      dim: false,
      batchSize: false,
      supportsRemoteModels: true,
    })

    const mismatch = describeAIError(
      new Error('invalid_config: model "wemm" endpoint serves "A", config says "B"'),
    )
    expect(mismatch).toContain('A')
    expect(mismatch).toContain('B')
  })
})

describe('AdminAI dropdown + table + drawer workflow', () => {
  it('renders active Select + model table, edits masked rows, and appends models via /models fetch in drawer', async () => {
    const mockConfigs: AIConfigMap = {
      visual: defaultProviderConfig('visual'),
      asr: defaultProviderConfig('asr'),
      llm: {
        active_model: 'deepseek',
        models: {
          deepseek: {
            driver: 'openai_compat',
            endpoint: 'https://api.deepseek.com/v1',
            model: 'deepseek-chat',
            credential: 'sk-***',
          },
        },
      },
    }
    vi.spyOn(api, 'aiConfig').mockResolvedValue({ configs: mockConfigs })
    const testSpy = vi.spyOn(api, 'testAIConfig').mockResolvedValue({ ok: true })
    const listModelsSpy = vi
      .spyOn(api, 'listAIModels')
      .mockResolvedValue({ models: ['Qwen/Qwen2.5-72B-Instruct', 'Qwen/Qwen2.5-VL-72B-Instruct'] })

    const wrapper = mount(AdminAI, { attachTo: document.body })
    await flushPromises()

    // 1. Top LLM active dropdown shows both "暂不启用" and "deepseek" even when "deepseek" is selected
    const llmActiveTrigger = wrapper.get('button[aria-label="当前启用导读模型"]')
    await llmActiveTrigger.trigger('pointerdown', { button: 0, ctrlKey: false })
    await flushPromises()

    const activeOpts = Array.from(document.querySelectorAll('[role="option"]')).map(
      (el) => el.textContent ?? '',
    )
    expect(activeOpts.some((t) => t.includes('暂不启用'))).toBe(true)
    expect(activeOpts.some((t) => t.includes('deepseek'))).toBe(true)

    // 2. Clicking row "编辑" opens drawer with safe read-only masked credential and drawer-level probe
    const editBtn = wrapper.get('button[aria-label="编辑 deepseek"]')
    await editBtn.trigger('click')
    await flushPromises()

    expect(document.body.textContent).toContain('已保存凭据')
    expect(document.body.textContent).toContain('sk-***')

    const drawerProbeBtn = Array.from(document.querySelectorAll('button')).find((b) =>
      (b.textContent ?? '').includes('测试连接'),
    )
    expect(drawerProbeBtn).toBeDefined()
    drawerProbeBtn!.click()
    await flushPromises()

    expect(testSpy).toHaveBeenCalledWith('llm', {
      active_model: 'deepseek',
      models: {
        deepseek: {
          driver: 'openai_compat',
          endpoint: 'https://api.deepseek.com/v1',
          model: 'deepseek-chat',
          credential: 'sk-***',
        },
      },
    })

    // Close edit drawer
    const cancelBtn = Array.from(document.querySelectorAll('button')).find(
      (b) => (b.textContent ?? '').trim() === '取消',
    )
    cancelBtn!.click()
    await flushPromises()

    // 3. Click "添加导读模型", fetch remote /models, and append row to table
    const addLlmBtn = wrapper
      .findAll('button')
      .find((b) => b.text().includes('添加导读模型'))
    expect(addLlmBtn).toBeDefined()
    await addLlmBtn!.trigger('click')
    await flushPromises()

    const endpointInput = document.querySelector('input[aria-label="服务地址"]') as HTMLInputElement
    const credInput = document.querySelector('input[aria-label="API 凭据"]') as HTMLInputElement
    expect(endpointInput).not.toBeNull()
    expect(credInput).not.toBeNull()
    // API key is type="text" with CSS disc masking, never type="password"
    expect(credInput.type).toBe('text')
    expect(credInput.classList.contains('secret-disc')).toBe(false)

    credInput.value = 'sk-test-token'
    credInput.dispatchEvent(new Event('input', { bubbles: true }))
    await flushPromises()
    expect(credInput.classList.contains('secret-disc')).toBe(true)

    endpointInput.value = 'https://api.siliconflow.cn/v1'
    endpointInput.dispatchEvent(new Event('input', { bubbles: true }))
    await flushPromises()

    const fetchBtn = Array.from(document.querySelectorAll('button')).find((b) =>
      (b.textContent ?? '').includes('拉取模型列表'),
    )
    expect(fetchBtn).toBeDefined()
    fetchBtn!.click()
    await flushPromises()

    expect(listModelsSpy).toHaveBeenCalledWith('llm', {
      model_key: undefined,
      endpoint: 'https://api.siliconflow.cn/v1',
      credential: 'sk-test-token',
    })

    // First remote model auto-selected & key auto-derived ("qwen2.5-72b-instruct")
    const keyInput = document.querySelector('input[aria-label="项目标识"]') as HTMLInputElement
    expect(keyInput.value).toBe('qwen2.5-72b-instruct')

    const submitBtn = Array.from(document.querySelectorAll('button')).find((b) =>
      (b.textContent ?? '').includes('添加项目'),
    )
    submitBtn!.click()
    await flushPromises()

    // Table now contains both deepseek and qwen2.5-72b-instruct
    expect(wrapper.text()).toContain('deepseek')
    expect(wrapper.text()).toContain('qwen2.5-72b-instruct')

    wrapper.unmount()
  })
})
