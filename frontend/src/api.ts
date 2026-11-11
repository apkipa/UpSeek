export interface Me {
  id: number
  username: string
  role: string
  status: string
  created_at: string
}

export interface Creator {
  id: number
  platform: string
  platform_uid: string
  name: string
  avatar_key: string
  space_url: string
  video_count: number
}

export interface CreatorPage {
  items: Creator[]
  total: number
  page: number
  size: number
  video_total: number
  platforms: string[]
}

export interface CreatorStats {
  duration_sec: number
  cc_ready: number
  asr_ready: number
  index_ready: number
  visual_ready: number
  summary_ready: number
}

export interface CreatorDetail extends Creator {
  created_at: string
  updated_at: string
  last_archived_at: string | null
  stats: CreatorStats
}

export interface Video {
  id: number
  creator_id: number
  creator_name: string
  creator_space_url: string
  platform: string
  external_id: string
  page_no: number
  title: string
  part_title: string
  ingest_mode: string
  duration_sec: number
  cover_key: string
  source_url: string
  description: string | null
  tags?: string[]
  pub_time: string | null
  created_at: string
  updated_at: string
  media_ver: number | null
  cc_ver: number | null
  asr_ver: number | null
  visual_ver: number | null
  summary_ver: number | null
  norm_version: number
  visual_model: string
  visual_state: string
  task_status: string
}

export interface PreviewItem {
  source_url: string
  external_id: string
  part_id: string
  page_no: number
  title: string
  part_title: string
  duration_sec: number
  cover_url: string
}

export interface TaskRow {
  id: number
  group_id: number
  type: string
  status: string
  retry_count: number
  error_msg: string | null
  progress: number
  progress_text?: string
}

export interface TaskLog {
  id: number
  task_id: number
  type: string
  level: string
  message: string
  created_at: string
}

export interface TaskGroup {
  group_id: number
  video_item_id: number
  entry_type: string
  status: string
  title: string
  creator_name: string
  updated_at: string
  members: TaskRow[]
}

export interface TaskPage {
  items: TaskGroup[]
  total: number
  page: number
  size: number
}

export interface Snapshot {
  video_item_id: number
  group_id: number
  failed_group_id: number
  failed_groups?: number[]
  media_ver: number | null
  cc_ver: number | null
  asr_ver: number | null
  visual_ver: number | null
  summary_ver: number | null
  norm_version: number
  tracks: Record<string, boolean>
  tasks: TaskRow[]
}

export interface SubtitleHit {
  track: string
  start_sec: number
  end_sec: number
  score: number
  snippet: string
  hl_start: number
  hl_end: number
  spk?: string
  jump_url?: string
}

export interface SubtitleVideo {
  video_item_id: number
  title: string
  creator_name: string
  platform: string
  cover_key: string
  source_url: string
  media_ver: number | null
  score: number
  hits: SubtitleHit[]
}

export interface VisualHit {
  rep_sec: number
  intervals: { start_sec: number; end_sec: number }[]
  score: number
  jump_url?: string
}

export interface VisualVideo {
  video_item_id: number
  title: string
  creator_name: string
  platform: string
  cover_key: string
  source_url: string
  media_ver: number | null
  score: number
  hits: VisualHit[]
}

export interface Paged<T> {
  items: T[]
  total: number
  page: number
  size: number
}

export interface SysUser {
  id: number
  username: string
  role: string
  status: string
  created_at: string
}

export interface ProviderModel {
  driver: string
  endpoint?: string
  credential?: string
  model?: string
  dim?: number
  batch_size?: number
  vision?: boolean
}

export interface ProviderConfig {
  active_model: string
  models: Record<string, ProviderModel>
}

export type AIConfigName = 'visual' | 'asr' | 'llm'
export type AIConfigMap = Record<AIConfigName, ProviderConfig | null>

// ApiError keeps the machine-readable code and any field-level rejections, so a
// form can mark the offending control instead of showing one banner for a batch.
export class ApiError extends Error {
  code: string
  fields: SysPatchError[]

  constructor(message: string, code: string, fields: SysPatchError[] = []) {
    super(message)
    this.name = 'ApiError'
    this.code = code
    this.fields = fields
  }
}

async function call<T>(path: string, init?: RequestInit, timeoutOverride?: number): Promise<T> {
  // Upload chunks can legitimately take minutes; control-plane calls must not
  // leave the UI busy forever when a proxy or backend stalls.
  const timeoutMs = timeoutOverride ?? (path.includes('/upload/') ? 10 * 60_000 : 30_000)
  const controller = new AbortController()
  let timedOut = false
  const timer = setTimeout(() => {
    timedOut = true
    controller.abort()
  }, timeoutMs)
  const caller = init?.signal
  const forwardAbort = () => controller.abort()
  if (caller) {
    if (caller.aborted) controller.abort()
    else caller.addEventListener('abort', forwardAbort, { once: true })
  }
  try {
    const resp = await fetch(path, { credentials: 'include', ...init, signal: controller.signal })
    if (resp.status === 401 && !path.includes('/auth/login')) {
      // Requests fail independently; a single session-expiry event lets the shell
      // leave detail/SSE and show the login form once.
      window.dispatchEvent(new CustomEvent('upseek:unauthorized'))
    }
    if (!resp.ok) {
      let code = resp.statusText
      let detail = ''
      let fields: SysPatchError[] = []
      try {
        const body = await resp.json()
        if (typeof body.error === 'string' && body.error) code = body.error
        // Endpoint validation carries the actionable probe reason in detail
        // (for example which model or dimension failed); keep it visible.
        if (typeof body.detail === 'string') detail = body.detail
        if (Array.isArray(body.errors)) fields = body.errors as SysPatchError[]
      } catch {
        // keep the status text
      }
      throw new ApiError(detail ? code + ': ' + detail : code, code, fields)
    }
    return (await resp.json()) as T
  } catch (e) {
    if (timedOut) throw new Error('请求超时，请重试')
    throw e
  } finally {
    clearTimeout(timer)
    caller?.removeEventListener('abort', forwardAbort)
  }
}

const jsonInit = (body: unknown): RequestInit => ({
  method: 'POST',
  headers: { 'Content-Type': 'application/json' },
  body: JSON.stringify(body),
})

/** One field of a sys_config object, as declared by the backend schema. */
export interface SysFieldSpec {
  name: string
  type: 'int' | 'float' | 'bool' | 'string'
  min?: number
  max?: number
  step: number
}

/**
 * One managed sys_config key: the effective value (defaults overlaid by the
 * stored row), those defaults, and whether the row changes anything.
 */
export interface SysConfigItem {
  key: string
  value: Record<string, unknown>
  defaultValue: Record<string, unknown>
  isOverridden: boolean
  updatedAt: string | null
  fields: SysFieldSpec[]
}

/** A rejected key or field in a batch config write. */
export interface SysPatchError {
  key: string
  field?: string
  message: string
}

export interface SysConfigPatch {
  upserts?: Record<string, Record<string, unknown>>
  resets?: string[]
}

export const api = {
  me: () => call<Me>('/api/v1/auth/me'),
  login: (username: string, password: string) =>
    call<{ session_id: string; user: Me }>('/api/v1/auth/login', jsonInit({ username, password })),
  logout: () => call<{ ok: boolean }>('/api/v1/auth/logout', { method: 'POST' }),
  changePassword: (currentPassword: string, newPassword: string) =>
    call<{ ok: boolean; revoked_sessions: number }>('/api/v1/auth/password', jsonInit({ current_password: currentPassword, new_password: newPassword })),
  revokeOtherSessions: () =>
    call<{ ok: boolean; revoked_sessions: number }>('/api/v1/auth/sessions/revoke-others', { method: 'POST' }),

  videos: (params: { page?: number; size?: number; creatorId?: number; q?: string; status?: string; platform?: string; sort?: string; fromUnix?: number; toUnix?: number } = {}) => {
    const query = new URLSearchParams({
      page: String(params.page ?? 1),
      size: String(params.size ?? 20),
    })
    if (params.creatorId) query.set('creator_id', String(params.creatorId))
    if (params.q?.trim()) query.set('q', params.q.trim())
    if (params.status) query.set('status', params.status)
    if (params.platform) query.set('platform', params.platform)
    if (params.sort) query.set('sort', params.sort)
    if (params.fromUnix) query.set('from_unix', String(params.fromUnix))
    if (params.toUnix) query.set('to_unix', String(params.toUnix))
    return call<Paged<Video>>('/api/v1/videos?' + query.toString())
  },
  creators: (params: { page?: number; size?: number; q?: string } = {}) => {
    const query = new URLSearchParams({
      page: String(params.page ?? 1),
      size: String(params.size ?? 20),
    })
    if (params.q?.trim()) query.set('q', params.q.trim())
    return call<CreatorPage>('/api/v1/creators?' + query.toString())
  },
  creator: (id: number) => call<CreatorDetail>('/api/v1/creators/' + id),
  // The browser's <img> request carries the HttpOnly session cookie. The
  // creator updated_at query busts the 5-minute private cache after a redo
  // replaces the avatar object.
  creatorAvatar: (id: number, ver = '') =>
    '/api/v1/creators/' + id + '/avatar' + (ver ? '?v=' + encodeURIComponent(ver) : ''),
  video: (id: number) => call<Video>('/api/v1/videos/' + id),
  // SSE is the live channel; this bounded snapshot is the fallback when the
  // browser cannot keep an EventSource open (proxies, sleep/resume).
  snapshot: (id: number) => call<Snapshot>('/api/v1/videos/' + id + '/snapshot'),
  // The browser's <img> request carries the HttpOnly session cookie; the
  // version query busts the private cover cache when a redo replaces it.
  cover: (id: number, ver = 0) => '/api/v1/videos/' + id + '/cover?v=' + ver,
  // Platform preview and URL ingest include remote metadata calls that can
  // outlive the control-plane budget; aborting at 30s would show a timeout for
  // a request the server may already have committed.
  extractPreview: (url: string, limit = 20) =>
    call<{ platform: string; limit: number; items: PreviewItem[] }>(
      '/api/v1/extract/preview',
      jsonInit({ url, limit }),
      120_000,
    ),
  createVideo: (body: Record<string, unknown>, signal?: AbortSignal) =>
    call<{ id: number; group_id: number; tasks: Record<string, number> }>(
      '/api/v1/videos',
      { ...jsonInit(body), signal },
      120_000,
    ),
  uploadInit: (id: number, sha256: string, size: number, signal?: AbortSignal) =>
    call<{ upload_id: string; part_size: number; total_parts: number; missing_parts: number[] }>(
      '/api/v1/videos/' + id + '/upload/init',
      { ...jsonInit({ file_sha256: sha256, total_size: size }), signal },
    ),
  uploadChunk: (id: number, part: number, body: Blob, signal?: AbortSignal) =>
    call<{ part_number: number; etag: string }>('/api/v1/videos/' + id + '/upload/chunks/' + part, {
      method: 'PUT',
      body,
      signal,
    }),
  uploadComplete: (id: number, signal?: AbortSignal) =>
    call<{ video_id: number; media_ver: number; promoted: string[] }>('/api/v1/videos/' + id + '/upload/complete', {
      method: 'POST',
      signal,
    }),

  summary: (id: number) =>
    call<{ available: boolean; stale?: boolean; summary?: { overall_summary: string; chapters: { start_sec: number; end_sec: number; title: string; summary: string; jump_url?: string }[] } }>(
      '/api/v1/videos/' + id + '/summary',
    ),
  tasks: (params: { videoId?: number; page?: number; size?: number } = {}) => {
    const query = new URLSearchParams({
      page: String(params.page ?? 1),
      size: String(params.size ?? 20),
    })
    if (params.videoId) query.set('video_item_id', String(params.videoId))
    return call<TaskPage>('/api/v1/tasks?' + query.toString())
  },
  taskLogs: (groupId: number, limit = 100) =>
    call<{ group_id: number; items: TaskLog[] }>('/api/v1/tasks/' + groupId + '/logs?limit=' + limit),
  retryTask: (groupId: number) => call<{ group_id: number; reset: number[] }>('/api/v1/tasks/' + groupId + '/retry', { method: 'POST' }),
  cancelTask: (groupId: number) => call<{ group_id: number; cancelled: number }>('/api/v1/tasks/' + groupId + '/cancel', { method: 'POST' }),
  deleteTask: (groupId: number) => call<{ deleted: number }>('/api/v1/tasks/' + groupId, { method: 'DELETE' }),
  triggerSummary: (id: number) => call<{ group_id: number; task_id: number }>('/api/v1/videos/' + id + '/summary', { method: 'POST' }),
  // media 重做会在服务端持锁解析平台元数据，控制面默认 30s 不够。
  redoVideo: (id: number, target: string) =>
    call<{ group_id: number; tasks: Record<string, number> }>('/api/v1/videos/' + id + '/redo', jsonInit({ target }), 120_000),
  deleteVideo: (id: number) => call<{ deleted: number }>('/api/v1/videos/' + id, { method: 'DELETE' }),

  users: (params: { q?: string; page?: number; size?: number } = {}) => {
    const query = new URLSearchParams({
      page: String(params.page ?? 1),
      size: String(params.size ?? 20),
    })
    if (params.q?.trim()) query.set('q', params.q.trim())
    return call<{ items: SysUser[]; total: number; page: number; size: number }>('/api/v1/users?' + query.toString())
  },
  createUser: (body: { username: string; password: string; role: string }) =>
    call<{ id: number; username: string; role: string; status: string }>('/api/v1/users', jsonInit(body)),
  updateUser: (id: number, body: { status?: string; role?: string; password?: string; revoke_sessions?: boolean }) =>
    call<{ id: number; status: string; role: string }>('/api/v1/users/' + id, {
      method: 'PATCH',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(body),
    }),
  deleteUser: (id: number) => call<{ deleted: number }>('/api/v1/users/' + id, { method: 'DELETE' }),

  aiConfig: () => call<{ configs: AIConfigMap }>('/api/v1/config/ai'),
  putAIConfig: (name: AIConfigName, body: ProviderConfig) =>
    call<{ key: string; config: ProviderConfig }>('/api/v1/config/ai/' + name, {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(body),
    }),
  testAIConfig: (name: AIConfigName, body: ProviderConfig) =>
    call<{ ok: boolean }>('/api/v1/config/ai/' + name + '/test', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(body),
    }),
  sysConfigs: () => call<{ items: SysConfigItem[] }>('/api/v1/config/sys'),
  patchSysConfigs: (body: SysConfigPatch) =>
    call<{ items: SysConfigItem[] }>('/api/v1/config/sys', {
      method: 'PATCH',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(body),
    }),

  searchSubtitle: (query: string, page = 1, filters: Record<string, unknown> = {}) =>
    call<Paged<SubtitleVideo>>('/api/v1/search/subtitle', jsonInit({ query, filters, page })),
  searchVisual: (body: { text?: string; image?: string; filters?: Record<string, unknown>; page?: number; min_score?: number }) =>
    call<Paged<VisualVideo>>('/api/v1/search/visual', jsonInit(body)),
}

export function fmtSeconds(sec: number): string {
  const s = Math.max(0, Math.floor(sec))
  const m = Math.floor(s / 60)
  const h = Math.floor(m / 60)
  if (h > 0) return String(h).padStart(2, '0') + ':' + String(m % 60).padStart(2, '0') + ':' + String(s % 60).padStart(2, '0')
  return String(m).padStart(2, '0') + ':' + String(s % 60).padStart(2, '0')
}
