export interface Me {
  id: number
  username: string
  role: string
  status: string
  created_at: string
}

export type TrackStatus = 'PENDING' | 'READY' | 'EMPTY'
export type TaskType = 'FETCH' | 'DEMUX' | 'ASR' | 'SPRITE' | 'VISUAL' | 'SUMMARY'

export interface SpritePageMeta {
  offset: number
  size: number
  width: number
  height: number
  cols: number
  rows: number
  count: number
}

export interface SpriteManifest {
  sprite_url: string
  cache_key: string
  data_base: number
  tile_w: number
  tile_h: number
  cols: number
  rows: number
  timestamps: number[]
  pages: SpritePageMeta[]
}

export interface Creator {
  id: number
  platform: string
  platform_uid: string
  name: string
  avatar_url: string
  space_url: string
  video_count: number
}

export interface CreateCreatorPayload {
  platform?: string
  platform_uid?: string
  name?: string
  space_url?: string
  url?: string
}

export interface CreateCreatorResponse extends Creator {
  existing: boolean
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
  title: string
  part_title: string
  ingest_mode: string
  duration_sec: number
  cover_url: string
  sprite_url?: string
  has_video: boolean
  source_url: string
  description: string | null
  tags?: string[]
  pub_time: string | null
  created_at: string
  updated_at: string
  media_status: TrackStatus
  cc_status: TrackStatus
  asr_status: TrackStatus
  sprite_status?: TrackStatus
  visual_status: TrackStatus
  summary_status: TrackStatus
  norm_version: number
  visual_model: string
  visual_state: string
  task_status: string
}

export interface PreviewItem {
  source_url: string
  source_key: string
  title: string
  part_title: string
  duration_sec: number
  cover_url: string
  owner_name?: string
  owner_uid?: string
  owner_space_url?: string
  archived_video_id?: number
}

export interface PreviewCreator {
  id?: number
  platform: string
  platform_uid?: string
  name: string
  space_url?: string
  avatar_url?: string
}

export interface PreviewExtractResponse {
  platform: string
  limit: number
  creator?: PreviewCreator
  items: PreviewItem[]
}

export interface BatchURLItemResult {
  index: number
  source_url: string
  status: 'created' | 'already_exists' | 'failed'
  id?: number
  group_id?: number
  title?: string
  existing_video_id?: number
  error?: string
  detail?: string
}

export interface BatchCreateVideosResponse {
  results: BatchURLItemResult[]
  created: number
  existing: number
  failed: number
}

export interface ExistingVideoHint {
  id: number
  title: string
  creator_id: number
  creator_name: string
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

export interface TaskSummaryCounts {
  processing: number
  retryable: number
  done: number
  terminal: number
}

export interface TaskPage {
  items: TaskGroup[]
  total: number
  page: number
  size: number
  summary?: TaskSummaryCounts
}

export interface Snapshot {
  video_item_id: number
  duration_sec: number
  has_video?: boolean
  cover_url: string
  sprite_url?: string
  media_status: TrackStatus
  cc_status: TrackStatus
  asr_status: TrackStatus
  sprite_status?: TrackStatus
  visual_status: TrackStatus
  visual_state: string
  visual_model: string
  summary_status: TrackStatus
  norm_version: number
  tracks: Record<string, boolean>
  tasks: TaskRow[]
  group_id: number
  failed_group_id: number
  failed_groups?: number[]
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
  creator_id?: number
  title: string
  part_title?: string
  ingest_mode?: string
  creator_name: string
  platform: string
  duration_sec: number
  pub_time?: string | null
  cover_url: string
  source_url: string
  media_status: TrackStatus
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
  creator_id?: number
  title: string
  part_title?: string
  ingest_mode?: string
  creator_name: string
  platform: string
  duration_sec: number
  pub_time?: string | null
  cover_url: string
  sprite_url?: string
  source_url: string
  media_status: TrackStatus
  score: number
  hits: VisualHit[]
}

export interface AllCounts {
  videos: number
  subtitles: number
  creators: number
}

export interface AllVideoItem {
  video_item_id: number
  creator_id: number
  creator_name: string
  platform: string
  ingest_mode: string
  title: string
  part_title: string
  cover_url: string
  duration_sec: number
  pub_time?: string | null
  source_url: string
  media_status: TrackStatus
  cc_status?: TrackStatus
  asr_status?: TrackStatus
  visual_status?: TrackStatus
  visual_state?: string
  summary_status?: TrackStatus
  norm_version?: number
  task_status?: string
  matched_meta: boolean
  hit_count: number
  hits?: SubtitleHit[]
}

export interface AllItem {
  kind: 'creator' | 'video'
  score: number
  creator?: Creator
  video?: AllVideoItem
}

export interface AllSearchResult {
  items: AllItem[]
  total: number
  counts: AllCounts
  page: number
  size: number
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
  existingVideoId?: number
  existingVideo?: ExistingVideoHint

  constructor(
    message: string,
    code: string,
    fields: SysPatchError[] = [],
    existingVideoId?: number,
    existingVideo?: ExistingVideoHint,
  ) {
    super(message)
    this.name = 'ApiError'
    this.code = code
    this.fields = fields
    this.existingVideoId = existingVideoId
    this.existingVideo = existingVideo
  }
}

async function call<T>(path: string, init?: RequestInit, timeoutOverride?: number): Promise<T> {
  const timeoutMs = timeoutOverride ?? (path.includes('/uploads/') ? 10 * 60_000 : 30_000)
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
      window.dispatchEvent(new CustomEvent('upseek:unauthorized'))
    }
    if (!resp.ok) {
      let code = resp.statusText
      let detail = ''
      let fields: SysPatchError[] = []
      let existingVideoId: number | undefined
      let existingVideo: ExistingVideoHint | undefined
      try {
        const body = await resp.json()
        if (typeof body.error === 'string' && body.error) code = body.error
        if (typeof body.detail === 'string') detail = body.detail
        if (Array.isArray(body.errors)) fields = body.errors as SysPatchError[]
        if (typeof body.existing_video_id === 'number' && body.existing_video_id > 0) {
          existingVideoId = body.existing_video_id
        }
        if (body.existing_video && typeof body.existing_video.id === 'number') {
          existingVideo = body.existing_video as ExistingVideoHint
        }
      } catch {
        // keep the status text
      }
      throw new ApiError(detail ? code + ': ' + detail : code, code, fields, existingVideoId, existingVideo)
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

const jsonInit = (body: unknown, method = 'POST'): RequestInit => ({
  method,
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

export interface SysConfigItem {
  key: string
  value: Record<string, unknown>
  defaultValue: Record<string, unknown>
  isOverridden: boolean
  updatedAt: string | null
  fields: SysFieldSpec[]
}

export interface SysPatchError {
  key: string
  field?: string
  message: string
}

export interface SysConfigPatch {
  upserts?: Record<string, Record<string, unknown>>
  resets?: string[]
}

export interface UploadInitPayload {
  creator_id: number
  source_url?: string
  filename?: string
  file_sha256: string
  total_size: number
  resume_session_id?: string
}

export interface UploadInitResponse {
  session_id: string
  part_size: number
  total_size: number
  total_parts: number
  missing_parts: number[]
  part_urls: Record<string, string>
}

export interface UploadCompletePayload {
  creator_id: number
  title: string
  part_title?: string
  description?: string
  tags?: string[]
  source_url?: string
}

export interface UploadCompleteResponse {
  id: number
  group_id: number
  tasks: Record<string, number>
  video_hash: string
}

export class S3PartUploadError extends Error {
  status: number

  constructor(status: number, message?: string) {
    super(message || `storage_error: S3 part PUT HTTP ${status}`)
    this.name = 'S3PartUploadError'
    this.status = status
  }
}

export async function uploadPartToUrl(
  partUrl: string,
  body: Blob,
  signal?: AbortSignal,
): Promise<{ etag: string }> {
  const timeoutMs = 10 * 60_000
  const controller = new AbortController()
  let timedOut = false
  const timer = setTimeout(() => {
    timedOut = true
    controller.abort()
  }, timeoutMs)
  const forwardAbort = () => controller.abort()
  if (signal) {
    if (signal.aborted) controller.abort()
    else signal.addEventListener('abort', forwardAbort, { once: true })
  }
  try {
    const resp = await fetch(partUrl, {
      method: 'PUT',
      body,
      credentials: 'omit',
      signal: controller.signal,
    })
    if (!resp.ok) {
      throw new S3PartUploadError(resp.status)
    }
    return { etag: resp.headers.get('ETag') ?? '' }
  } catch (e) {
    if (timedOut) throw new Error('分片上传超时，请重试')
    throw e
  } finally {
    clearTimeout(timer)
    signal?.removeEventListener('abort', forwardAbort)
  }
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
  creators: (params: { page?: number; size?: number; q?: string; platform?: string } = {}) => {
    const query = new URLSearchParams({
      page: String(params.page ?? 1),
      size: String(params.size ?? 20),
    })
    if (params.q?.trim()) query.set('q', params.q.trim())
    if (params.platform) query.set('platform', params.platform)
    return call<CreatorPage>('/api/v1/creators?' + query.toString())
  },
  creator: (id: number) => call<CreatorDetail>('/api/v1/creators/' + id),
  createCreator: (body: CreateCreatorPayload, signal?: AbortSignal) =>
    call<CreateCreatorResponse>('/api/v1/creators', { ...jsonInit(body), signal }, 60_000),
  video: (id: number) => call<Video>('/api/v1/videos/' + id),
  snapshot: (id: number) => call<Snapshot>('/api/v1/videos/' + id + '/snapshot'),
  extractPreview: (url: string, limit = 20, signal?: AbortSignal) =>
    call<PreviewExtractResponse>(
      '/api/v1/extract/preview',
      { ...jsonInit({ url, limit }), signal },
      120_000,
    ),
  createVideo: (body: Record<string, unknown>, signal?: AbortSignal) =>
    call<{ id: number; group_id: number; tasks: Record<string, number> }>(
      '/api/v1/videos',
      { ...jsonInit(body), signal },
      120_000,
    ),
  createVideosBatch: (items: { source_url: string; title?: string }[], signal?: AbortSignal) =>
    call<BatchCreateVideosResponse>(
      '/api/v1/videos',
      { ...jsonInit({ mode: 'url', items }), signal },
      180_000,
    ),
  uploadInit: (body: UploadInitPayload, signal?: AbortSignal) =>
    call<UploadInitResponse>(
      '/api/v1/uploads/init',
      { ...jsonInit(body), signal },
    ),
  uploadSignParts: (sessionId: string, parts?: number[], signal?: AbortSignal) =>
    call<{ part_urls: Record<string, string> }>(
      '/api/v1/uploads/' + encodeURIComponent(sessionId) + '/parts',
      { ...jsonInit(parts && parts.length ? { parts } : {}), signal },
    ),
  uploadPartToUrl,
  uploadComplete: (sessionId: string, body: UploadCompletePayload, signal?: AbortSignal) =>
    call<UploadCompleteResponse>('/api/v1/uploads/' + encodeURIComponent(sessionId) + '/complete', {
      ...jsonInit(body),
      signal,
    }),
  uploadAbort: (sessionId: string) =>
    call<{ aborted: boolean }>('/api/v1/uploads/' + encodeURIComponent(sessionId), { method: 'DELETE' }),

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
  cleanupTasks: (scope: 'done' | 'all', videoId?: number) =>
    call<{ deleted_groups: number; deleted_tasks: number }>(
      '/api/v1/tasks/cleanup',
      jsonInit(videoId ? { scope, video_item_id: videoId } : { scope }),
    ),
  retryFailedTasks: (videoId?: number) =>
    call<{ retried_groups: number; reset_tasks: number }>(
      '/api/v1/tasks/retry-failed',
      jsonInit(videoId ? { video_item_id: videoId } : {}),
    ),
  triggerSummary: (id: number) => call<{ group_id: number; task_id: number }>('/api/v1/videos/' + id + '/summary', { method: 'POST' }),
  redoVideo: (id: number, target: string) =>
    call<{ group_id?: number; tasks?: Record<string, number>; reindexed?: number; norm_version?: number }>('/api/v1/videos/' + id + '/redo', jsonInit({ target }), 120_000),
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
    call<{ id: number; status: string; role: string }>('/api/v1/users/' + id, jsonInit(body, 'PATCH')),
  deleteUser: (id: number) => call<{ deleted: number }>('/api/v1/users/' + id, { method: 'DELETE' }),

  aiConfig: () => call<{ configs: AIConfigMap }>('/api/v1/config/ai'),
  putAIConfig: (name: AIConfigName, body: ProviderConfig) =>
    call<{ key: string; config: ProviderConfig }>('/api/v1/config/ai/' + name, jsonInit(body, 'PUT')),
  testAIConfig: (name: AIConfigName, body: ProviderConfig) =>
    call<{ ok: boolean }>('/api/v1/config/ai/' + name + '/test', jsonInit(body)),
  listAIModels: (name: AIConfigName, body: { model_key?: string; endpoint: string; credential?: string }) =>
    call<{ models: string[] }>('/api/v1/config/ai/' + name + '/models', jsonInit(body)),
  sysConfigs: () => call<{ items: SysConfigItem[] }>('/api/v1/config/sys'),
  patchSysConfigs: (body: SysConfigPatch) =>
    call<{ items: SysConfigItem[] }>('/api/v1/config/sys', jsonInit(body, 'PATCH')),

  searchAll: (body: { query: string; filters?: Record<string, unknown>; page?: number }) =>
    call<AllSearchResult>('/api/v1/search/all', jsonInit(body)),
  searchSubtitle: (query: string, page = 1, filters: Record<string, unknown> = {}) =>
    call<Paged<SubtitleVideo>>('/api/v1/search/subtitle', jsonInit({ query, filters, page })),
  searchVisual: (body: { text?: string; image?: string; filters?: Record<string, unknown>; page?: number }) =>
    call<Paged<VisualVideo>>('/api/v1/search/visual', jsonInit(body)),
}

export function fmtSeconds(sec: number): string {
  const s = Math.max(0, Math.floor(sec))
  const m = Math.floor(s / 60)
  const h = Math.floor(m / 60)
  if (h > 0) return String(h).padStart(2, '0') + ':' + String(m % 60).padStart(2, '0') + ':' + String(s % 60).padStart(2, '0')
  return String(m).padStart(2, '0') + ':' + String(s % 60).padStart(2, '0')
}
