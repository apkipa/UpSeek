const MESSAGES: Record<string, string> = {
  unauthorized: '登录已过期，请重新登录',
  forbidden: '没有权限执行此操作',
  not_found: '资源不存在或已被删除',
  invalid_id: '参数不合法',
  invalid_request: '请求参数不合法',
  invalid_config: '配置校验失败',
  config_too_large: '配置内容过大',
  stale_config: '配置已变化，请刷新后重试',
  db_error: '服务暂时不可用，请稍后重试',
  storage_error: '对象存储暂时不可用',
  account_disabled: '账号已被禁用',
  username_taken: '用户名已存在',
  cannot_disable_self: '不能禁用当前登录账号',
  cannot_change_own_role: '不能修改当前登录账号的角色',
  tasks_in_flight: '仍有任务在运行，请先取消或等待完成',
  task_in_progress: '同一槽位已有任务在运行',
  slot_busy: '同一任务槽位已有任务在运行',
  media_source_unavailable: '该归档没有可重做的平台源',
  record_already_terminal: '任务已结束，不能重复操作',
  invalid_target: '不支持的重做目标',
  no_subtitles: '还没有可用字幕，无法生成导读',
  upload_session_lost: '上传会话已丢失，请重新上传',
  sha256_mismatch: '文件校验失败，请重传',
  unsupported_platform: '暂不支持这个站点',
  invalid_url: '链接无法解析',
  extractor_error: '源站解析失败，请稍后重试',
  creator_required: '请填写创作者信息',
  creator_not_found: '创作者不存在',
  platform_mismatch: '链接与所选创作者站点不一致',
  already_exists: '这个视频已经归档过了',
  ingest_in_progress: '同一视频正在归档，请稍后刷新',
  superseded: '任务已被更新的派发取代，请刷新',
  cannot_revoke_self: '不能强制下线当前登录账号',
  last_admin: '系统至少需要保留一个 ADMIN 账号',
  weak_password: '密码至少 8 位',
  same_password: '新密码不能与当前密码相同',
  invalid_current_password: '当前密码不正确',
  session_revoke_failed: '无法撤销其他会话，请稍后重试',
  session_error: '登录会话创建失败，请稍后重试',
  use_account_password: '请在“我的账号”中修改自己的密码',
}

// The API already concatenates actionable detail after the code (probe reason,
// field name, ...). Translate the code but keep that detail visible.
export function friendlyError(e: unknown): string {
  const raw = e instanceof Error ? e.message : String(e)
  const sep = raw.indexOf(': ')
  const code = sep >= 0 ? raw.slice(0, sep) : raw
  const detail = sep >= 0 ? raw.slice(sep + 2) : ''
  const zh = MESSAGES[code]
  if (!zh) return raw
  return detail ? zh + '（' + detail + '）' : zh
}
