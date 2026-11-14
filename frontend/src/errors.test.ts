import { describe, expect, it } from 'vitest'
import { friendlyError } from './errors'

describe('friendlyError', () => {
  it('translates a known code', () => {
    expect(friendlyError(new Error('unauthorized'))).toBe('登录已过期，请重新登录')
    expect(friendlyError(new Error('duplicate_content'))).toBe('库中已存在相同视频内容')
    expect(friendlyError(new Error('platform_uid_required'))).toBe('平台创作者必须填写平台 UID（或粘贴链接自动解析）')
    expect(friendlyError(new Error('media_not_ready'))).toBe('媒体处理尚未完成，请等待完成后再试')
    expect(friendlyError(new Error('file_too_large'))).toBe('文件超过最大上传限制（32 GiB）')
  })

  it('formats incomplete multipart byte progress', () => {
    expect(friendlyError(new Error('incomplete:8388608/16777216'))).toBe(
      '分片尚未传齐（8388608/16777216 字节），请继续续传',
    )
  })

  it('keeps the detail the API appended after the code', () => {
    expect(friendlyError(new Error('invalid_config: models.visual.dim'))).toBe('配置校验失败（models.visual.dim）')
  })

  it('passes an unknown message through untouched', () => {
    expect(friendlyError(new Error('boom: why'))).toBe('boom: why')
    expect(friendlyError('plain string')).toBe('plain string')
  })
})
