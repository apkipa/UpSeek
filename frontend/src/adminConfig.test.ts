import { describe, expect, it } from 'vitest'
import type { SysConfigItem } from './api'
import {
  buildPatch,
  credentialConfigured,
  defaultSummaryText,
  defaultText,
  defaultsOf,
  describePatchError,
  dirtyFields,
  dirtyKeys,
  draftOf,
  fieldUnit,
  inlineLabel,
  isFieldDefault,
  isFieldDirty,
  isKeyAtDefault,
  ratelimitOff,
  validateDraft,
  validateField,
  withRatelimitEnabled,
} from './adminConfig'

const subtitle: SysConfigItem = {
  key: 'search.subtitle.m',
  value: { m: 2000 },
  defaultValue: { m: 2000 },
  isOverridden: false,
  updatedAt: null,
  fields: [{ name: 'm', type: 'int', min: 1, step: 1 }],
}

const visualK: SysConfigItem = {
  key: 'search.visual.k',
  value: { k: 1000 },
  defaultValue: { k: 1000 },
  isOverridden: false,
  updatedAt: null,
  fields: [{ name: 'k', type: 'int', min: 1, step: 1 }],
}

const retention: SysConfigItem = {
  key: 'task.retention',
  value: { done_days: 30, failed_days: 90 },
  defaultValue: { done_days: 30, failed_days: 90 },
  isOverridden: false,
  updatedAt: null,
  fields: [
    { name: 'done_days', type: 'int', min: 1, step: 1 },
    { name: 'failed_days', type: 'int', min: 1, step: 1 },
  ],
}

const login: SysConfigItem = {
  key: 'ratelimit.login',
  value: { limit: 20, window_sec: 60 },
  defaultValue: { limit: 20, window_sec: 60 },
  isOverridden: false,
  updatedAt: null,
  fields: [
    { name: 'limit', type: 'int', min: 0, step: 1 },
    { name: 'window_sec', type: 'int', min: 1, step: 1 },
  ],
}

const auto: SysConfigItem = {
  key: 'summary.auto',
  value: { enabled: false },
  defaultValue: { enabled: false },
  isOverridden: false,
  updatedAt: null,
  fields: [{ name: 'enabled', type: 'bool', step: 1 }],
}

const credential: SysConfigItem = {
  key: 'extractor.bilibili',
  value: { sessdata: '***' },
  defaultValue: { sessdata: '' },
  isOverridden: true,
  updatedAt: '2026-11-11T09:30:00Z',
  fields: [{ name: 'sessdata', type: 'string', step: 1 }],
}

describe('draft state', () => {
  it('renders numbers as input text and booleans as booleans', () => {
    expect(draftOf(subtitle)).toEqual({ m: '2000' })
    expect(draftOf(auto)).toEqual({ enabled: false })
    expect(defaultsOf(login)).toEqual({ limit: '20', window_sec: '60' })
  })

  it('prints unit-aware default hints and row summaries', () => {
    expect(defaultText(subtitle, 'm')).toBe('2000')
    expect(defaultText(visualK, 'k')).toBe('1000 帧')
    expect(defaultText(auto, 'enabled')).toBe('关闭')
    expect(defaultSummaryText(retention)).toBe('成功 30 天 · 失败 90 天')
    expect(defaultSummaryText(login)).toBe('20 次 / 60 秒')

    const visualFrames: SysConfigItem = {
      key: 'visual.frames',
      value: { mad_threshold: 3, max_gap_sec: 10, cluster_tau: 0.96 },
      defaultValue: { mad_threshold: 3, max_gap_sec: 10, cluster_tau: 0.96 },
      isOverridden: false,
      updatedAt: null,
      fields: [
        { name: 'mad_threshold', type: 'float', min: 0.5, max: 15, step: 0.5 },
        { name: 'max_gap_sec', type: 'int', min: 2, max: 60, step: 1 },
        { name: 'cluster_tau', type: 'float', min: 0.85, max: 0.995, step: 0.005 },
      ],
    }
    expect(defaultSummaryText(visualFrames)).toBe('MAD 3 · 间隔 10 秒 · 聚簇 τ 0.96')
    expect(isFieldDirty(visualFrames, { mad_threshold: '3.0', max_gap_sec: '10', cluster_tau: '0.96' }, 'mad_threshold')).toBe(false)
    expect(validateField(visualFrames, 'cluster_tau', '0.999')).toBe('聚簇阈值 不能大于 0.995')
  })

  it('compares trimmed text, so re-typing a value is not a change', () => {
    expect(isFieldDirty(subtitle, { m: ' 2000 ' }, 'm')).toBe(false)
    expect(isFieldDirty(subtitle, { m: '3500' }, 'm')).toBe(true)
    expect(isFieldDirty(login, { limit: '20', window_sec: '60' }, 'window_sec')).toBe(false)
  })

  it('counts changed keys independently of multi-field edits and includes pending resets', () => {
    const overridden = { ...subtitle, value: { m: 2000 }, isOverridden: true }
    expect(
      dirtyKeys(
        [overridden, login],
        {
          [overridden.key]: { m: '2000' },
          [login.key]: { limit: '10', window_sec: '120' },
        },
        [overridden.key],
      ),
    ).toEqual(['search.subtitle.m', 'ratelimit.login'])

    const changes = dirtyFields([subtitle, login], {
      [subtitle.key]: { m: '3500' },
      [login.key]: { limit: '0', window_sec: '60' },
    })
    expect(changes).toEqual([
      { key: 'search.subtitle.m', field: 'm' },
      { key: 'ratelimit.login', field: 'limit' },
    ])
  })
})

describe('control labels', () => {
  it('carries the unit of the setting', () => {
    expect(fieldUnit('task.retention', 'done_days')).toBe('天')
    expect(fieldUnit('ratelimit.login', 'window_sec')).toBe('秒')
    expect(fieldUnit('search.subtitle.candidates', 'c')).toBe('轨')
    expect(fieldUnit('search.subtitle.m', 'm')).toBe('')
  })

  it('adds an inline label only where a key holds several numbers', () => {
    expect(inlineLabel('task.retention', 'failed_days')).toBe('失败')
    expect(inlineLabel('search.subtitle.m', 'm')).toBe('Top-M')
  })
})

describe('buildPatch', () => {
  it('sends nothing when nothing changed', () => {
    expect(buildPatch([subtitle], { [subtitle.key]: { m: '2000' } }, [])).toEqual({})
  })

  it('sends the whole object for a changed key', () => {
    const patch = buildPatch([login], { [login.key]: { limit: '0', window_sec: '60' } }, [])
    expect(patch).toEqual({ upserts: { 'ratelimit.login': { limit: 0, window_sec: 60 } } })
  })

  it('resets a key instead of writing it, even if its draft was edited', () => {
    const patch = buildPatch([subtitle], { [subtitle.key]: { m: '3500' } }, [subtitle.key])
    expect(patch).toEqual({ resets: ['search.subtitle.m'] })
  })
})

describe('validateDraft & validateField', () => {
  it('accepts untouched and valid values', () => {
    expect(validateDraft([subtitle, login], {
      [subtitle.key]: { m: '2000' },
      [login.key]: { limit: '0', window_sec: '60' },
    })).toEqual([])
  })

  it('names the Chinese label and the broken rule', () => {
    expect(validateField(subtitle, 'm', '')).toBe('Top-M 不能为空')
    const errors = validateDraft([subtitle], { [subtitle.key]: { m: '' } })
    expect(errors).toEqual([{ key: 'search.subtitle.m', field: 'm', message: 'Top-M 不能为空' }])
    expect(validateDraft([subtitle], { [subtitle.key]: { m: '1.5' } })[0].message).toBe('Top-M 必须是整数')
    expect(validateDraft([subtitle], { [subtitle.key]: { m: '0' } })[0].message).toBe('Top-M 不能小于 1')
  })

  it('skips draft validation for keys marked for reset', () => {
    const overridden = { ...subtitle, value: { m: 3000 }, isOverridden: true }
    expect(validateDraft([overridden], { [overridden.key]: { m: '' } }, [overridden.key])).toEqual([])
  })

  it('checks the schema maximum', () => {
    const ratio: SysConfigItem = {
      key: 'test.ratio',
      value: { ratio: 0.5 },
      defaultValue: { ratio: 0.5 },
      isOverridden: false,
      updatedAt: null,
      fields: [{ name: 'ratio', type: 'float', min: 0, max: 1, step: 0.01 }],
    }
    expect(validateDraft([ratio], { [ratio.key]: { ratio: '1.2' } })[0].message).toBe('ratio 不能大于 1')
  })
})

describe('server rejections', () => {
  it('keeps the field label and translates the rule', () => {
    expect(describePatchError({ key: 'task.retention', field: 'failed_days', message: 'must be >= 1' })).toBe(
      '失败保留天数 不能小于 1',
    )
    expect(describePatchError({ key: 'task.retention', field: 'done_days', message: 'is required' })).toBe(
      '成功保留天数 不能为空',
    )
  })

  it('falls back to the row title for a key-level rejection', () => {
    expect(describePatchError({ key: 'extractor.bilibili', message: 'is not a managed config key' })).toBe(
      'B 站凭据 不是可管理的配置项',
    )
  })
})

describe('ratelimit switch', () => {
  it('treats limit 0 as off, but keeps an empty string editable so validation can report it', () => {
    expect(ratelimitOff({ limit: '0', window_sec: '60' })).toBe(true)
    expect(ratelimitOff({ limit: '', window_sec: '60' })).toBe(false)
    expect(ratelimitOff({ limit: '20', window_sec: '60' })).toBe(false)
  })

  it('writes 0 when turned off and the default when turned back on', () => {
    expect(withRatelimitEnabled(login, draftOf(login), false)).toEqual({ limit: '0', window_sec: '60' })
    expect(withRatelimitEnabled(login, { limit: '0', window_sec: '60' }, true)).toEqual({ limit: '20', window_sec: '60' })
  })
})

describe('credential state', () => {
  it('counts a masked, overridden row as configured', () => {
    expect(credentialConfigured(credential)).toBe(true)
    expect(credentialConfigured({ ...credential, isOverridden: false })).toBe(false)
    expect(credentialConfigured({ ...credential, value: { sessdata: '' } })).toBe(false)
  })
})

describe('visual query prompts', () => {
  const prompts: SysConfigItem = {
    key: 'search.visual.prompts',
    value: {
      text: 'Find the video frame that matches this description:',
      image: 'Describe the visual content of this video frame.',
      image_text: 'Find the video frame that contains this cropped region and matches this description:',
    },
    defaultValue: {
      text: 'Find the video frame that matches this description:',
      image: 'Describe the visual content of this video frame.',
      image_text: 'Find the video frame that contains this cropped region and matches this description:',
    },
    isOverridden: false,
    updatedAt: null,
    fields: [
      { name: 'text', type: 'string', step: 1 },
      { name: 'image', type: 'string', step: 1 },
      { name: 'image_text', type: 'string', step: 1 },
    ],
  }

  it('uses a concise default summary and preserves empty strings in patches', () => {
    expect(defaultSummaryText(prompts)).toBe('内置三态指令')
    expect(inlineLabel(prompts.key, 'image')).toBe('纯图 / 裁剪')

    const baseDraft = draftOf(prompts)
    expect(isFieldDirty(prompts, { ...baseDraft, text: `  ${baseDraft.text}  ` }, 'text')).toBe(false)
    expect(isFieldDirty(prompts, { ...baseDraft, image: '' }, 'image')).toBe(true)

    const patch = buildPatch(
      [prompts],
      {
        [prompts.key]: {
          text: '  Custom query:  ',
          image: '',
          image_text: baseDraft.image_text,
        },
      },
      [],
    )
    expect(patch).toEqual({
      upserts: {
        'search.visual.prompts': {
          text: 'Custom query:',
          image: '',
          image_text: 'Find the video frame that contains this cropped region and matches this description:',
        },
      },
    })
  })

  it('tracks per-field defaults and turns a full restore on an overridden key into a reset', () => {
    const baseDraft = draftOf(prompts)
    expect(isFieldDefault(prompts, baseDraft, 'text')).toBe(true)
    expect(isFieldDefault(prompts, { ...baseDraft, text: `  ${baseDraft.text} ` }, 'text')).toBe(true)
    expect(isFieldDefault(prompts, { ...baseDraft, image: '' }, 'image')).toBe(false)
    expect(isKeyAtDefault(prompts, baseDraft)).toBe(true)
    expect(isKeyAtDefault(prompts, { ...baseDraft, text: 'Custom:' })).toBe(false)

    const overridden: SysConfigItem = {
      ...prompts,
      value: {
        text: 'Custom query:',
        image: '',
        image_text: prompts.defaultValue.image_text,
      },
      isOverridden: true,
    }
    expect(buildPatch([overridden], { [overridden.key]: defaultsOf(overridden) }, [])).toEqual({
      resets: ['search.visual.prompts'],
    })
    expect(
      buildPatch(
        [overridden],
        { [overridden.key]: { ...draftOf(overridden), image: overridden.defaultValue.image as string } },
        [],
      ),
    ).toEqual({
      upserts: {
        'search.visual.prompts': {
          text: 'Custom query:',
          image: 'Describe the visual content of this video frame.',
          image_text: 'Find the video frame that contains this cropped region and matches this description:',
        },
      },
    })
  })
})
