import type { ChangeSet, Worktree, WorktreeAction, WorktreePreview } from './worktree'
// API client for jcode backend — ported from web/src/composables/api.ts.
import type { Activity, ModelsResponse, AgentMode, CustomAgentInfo, ExecResponse, DiffResponse, WorkspaceInfo, GitBranchesResponse, GitCheckoutResponse, TaskItem, TaskMetaPatch, ProjectInfo, MCPListResponse, MCPServerRequest, MCPLoginStatus, BrowseResponse, SSHListResponse, SkillInfo, SlashCommandInfo, TodoItem, Goal, SessionItem, SessionEntry, FileItem, SetupProvider, SetupModel, ProviderDetail, ProviderAdvanced, ProviderToolPolicy, ImageEndpointConfig, CustomModelDetail, ValidateResult, CatalogModel, ModelStateResponse, ChatImage, AskUserAnswer, AskUserRequestData, ApprovalRequestData, RemoteConnectRequest, RemoteConnectResponse, RemoteListDirResponse, RemoteBindResponse, DockerContainersResponse, UsageStats, TaskStats, TokenUpdateData, ApprovalReviewConfig, ApprovalReviewConfigResponse, ArtifactRecord, ArtifactShareResult, ArtifactShareSummary, SessionActivationResponse, WorkspaceKind } from './types'
import type { AuthMethod, ProviderAuthBinding, ProviderAuthFlow, ProviderAuthPollResult, ProviderAuthStatus } from './types'
import type { AutomationItem, AutomationRun, AutomationTemplate, AutomationCreate, Automation, AutomationTarget, AutomationRunState, WaitAction } from './automation'
import { apiBase } from './apiBase'
import { getAuthToken, notifyAuthExpired } from './authToken'

import { sessionControls } from './sessionControl'
import type { ControlAction, SessionControl } from './sessionControl'

interface RequestOptions extends RequestInit {
  /**
   * Skip auto Authorization injection AND the global 401 handler. Used by
   * authVerify, where a 401 means "wrong token typed in the login page" and must
   * surface as an error in that form — not clear the token / re-trigger the gate.
   */
  skipAuth?: boolean
}

export interface APIError extends Error {
  status?: number
  code?: string
  body?: unknown
}

export function isAPIError(error: unknown): error is APIError {
  return error instanceof Error && ('status' in error || 'body' in error)
}

async function responseError(resp: Response, token?: string): Promise<APIError> {
  const body = await resp.json().catch(() => null)
  // A cloud sign-in challenge on a share is independent of the local server
  // session. The message fallback keeps this true with older sidecars.
  if (resp.status === 401 && token !== undefined && body?.code !== 'cloud_login_required' && body?.error !== 'cloud login is required') {
    notifyAuthExpired(token)
  }
  const err = new Error(body?.error || resp.statusText || `HTTP ${resp.status}`) as APIError
  err.status = resp.status
  err.code = typeof body?.code === 'string' ? body.code : undefined
  err.body = body
  return err
}

async function requestResponse(path: string, options?: RequestOptions): Promise<Response> {
  const token = getAuthToken()
  // Normalize to a Headers instance so every HeadersInit form (plain object,
  // Headers, tuple array) is preserved rather than silently dropped.
  const headers = new Headers(options?.headers)
  if (!headers.has('Content-Type')) headers.set('Content-Type', 'application/json')
  if (token && !options?.skipAuth && !headers.has('Authorization')) {
    headers.set('Authorization', `Bearer ${token}`)
  }
  await sessionControls.authorize(path, options?.method || 'GET', options?.body, headers)
  const resp = await fetch(`${apiBase}${path}`, { ...options, headers })
  if (resp.status === 409 && !path.endsWith('/control') && headers.has('X-Jcode-Session')) {
    sessionControls.invalidate(headers.get('X-Jcode-Session')!)
  }
  if (resp.status === 304 && headers.has('If-None-Match')) return resp
  if (!resp.ok) throw await responseError(resp, options?.skipAuth ? undefined : token)
  return resp
}

async function request<T>(path: string, options?: RequestOptions): Promise<T> {
  return (await requestResponse(path, options)).json()
}

// Private, per-page LRU. A hit only saves decoding and transfer: every open
// still passes through the authenticated GET and its durable history barrier.
type CachedHistory = { etag: string; entries: SessionEntry[]; size: number }
const histories = new Map<string, CachedHistory>()
const historyBudget = 16 * 1024 * 1024
let historyBytes = 0
let historyGeneration = 0

export function clearSessionHistoryCache() {
  histories.clear()
  historyBytes = 0
  historyGeneration++
}

function rememberHistory(id: string, next?: CachedHistory) {
  historyBytes -= histories.get(id)?.size ?? 0
  histories.delete(id)
  if (!next || next.size > historyBudget) return
  histories.set(id, next)
  historyBytes += next.size
  while (histories.size > 8 || historyBytes > historyBudget) {
    const [oldest, entry] = histories.entries().next().value!
    histories.delete(oldest)
    historyBytes -= entry.size
  }
}

async function sessionHistory(id: string, signal?: AbortSignal): Promise<SessionEntry[]> {
  const previous = histories.get(id)
  const generation = historyGeneration
  const resp = await requestResponse(`/api/sessions/${encodeURIComponent(id)}`, {
    signal, cache: 'no-store',
    headers: previous && { 'If-None-Match': previous.etag },
  })
  const etag = resp.headers.get('ETag')
  if (resp.status === 304) {
    if (!previous || previous.etag !== etag || generation !== historyGeneration) {
      throw new Error('Invalid conversation history response')
    }
    rememberHistory(id, previous)
    return previous.entries
  }
  const text = await resp.text()
  const entries: SessionEntry[] = JSON.parse(text)
  if (generation === historyGeneration && !signal?.aborted) {
    // Budget by the UTF-16 source size. Older servers have no validator.
    rememberHistory(id, etag ? { etag, entries, size: text.length * 2 } : undefined)
  }
  return entries
}

async function requestBlob(path: string): Promise<Blob> {
  const headers = new Headers()
  const token = getAuthToken()
  if (token) headers.set('Authorization', `Bearer ${token}`)
  const resp = await fetch(`${apiBase}${path}`, { headers, cache: 'no-store' })
  if (!resp.ok) throw await responseError(resp, token)
  return resp.blob()
}

async function requestForm<T>(path: string, form: FormData): Promise<T> {
  const headers = new Headers()
  const token = getAuthToken()
  if (token) headers.set('Authorization', `Bearer ${token}`)
  await sessionControls.authorize(path, 'POST', form, headers)
  const resp = await fetch(`${apiBase}${path}`, { method: 'POST', headers, body: form })
  if (!resp.ok) throw await responseError(resp, token)
  return resp.json()
}

async function requestVoid(path: string, method: string, body?: string): Promise<void> {
  const headers = new Headers()
  const token = getAuthToken()
  if (token) headers.set('Authorization', `Bearer ${token}`)
  if (body !== undefined) headers.set('Content-Type', 'application/json')
  await sessionControls.authorize(path, method, body, headers)
  const resp = await fetch(`${apiBase}${path}`, { method, headers, body })
  if (!resp.ok) throw await responseError(resp, token)
}

export const api = {
  control: (id: string, action: ControlAction, request_id: string | undefined, headers: Headers) =>
    request<SessionControl>('/api/tasks/' + encodeURIComponent(id) + '/control', {
      // A stalled pre-sleep request must not block all future heartbeats.
      signal: AbortSignal.timeout?.(10_000),
      method: 'POST', headers, cache: 'no-store', body: JSON.stringify({ action, request_id }),
    }),
  taskChecks: (session: string, logs: string, signal: AbortSignal) =>
    request<import('./types').CheckReport | null>('/api/tasks/' + encodeURIComponent(session) + '/checks' + (logs ? '?logs=' + encodeURIComponent(logs) : ''), { cache: 'no-store', signal }),
  retryTaskChecks: (session: string, report_id: string) =>
    request<import('./types').CheckReport>('/api/tasks/' + encodeURIComponent(session) + '/checks', {
      method: 'POST', body: JSON.stringify({ report_id }),
    }),
  activities: (session: string) =>
    request<Activity[]>(`/api/tasks/${encodeURIComponent(session)}/activity`, { cache: 'no-store' }),
  activity: (session: string, id: string) =>
    request<Activity>(`/api/tasks/${encodeURIComponent(session)}/activity/${encodeURIComponent(id)}`, { cache: 'no-store' }),
  stopActivity: (session: string, id: string) =>
    request<Activity>(`/api/tasks/${encodeURIComponent(session)}/activity/${encodeURIComponent(id)}/stop`, { method: 'POST' }),
  truncateHistory: (beforeUserMessage: number, taskId?: string) =>
    request<{ status: string; session_id: string }>('/api/history/truncate', {
      method: 'POST',
      body: JSON.stringify({ before_user_message: beforeUserMessage, task_id: taskId }),
    }),
  health: () =>
    request<{ session_control?: number; status: string; version: string; pwd: string; project?: string; workspace_key?: string; workspace_kind?: WorkspaceKind; provider: string; model: string; agent?: string; mode: string; session_id: string; fresh_session?: boolean; recent_project?: string; recent_session_id?: string; recent_workspace_kind?: WorkspaceKind; running: boolean; image_support?: boolean; needs_setup?: boolean; auth_required?: boolean }>(
      '/api/health', { cache: 'no-store', skipAuth: true },
    ),
  // version reports the running jcode build; check=true also asks the server
  // to look up the latest GitHub release (never done implicitly).
  version: (check = false) =>
    request<VersionInfoResponse>(check ? '/api/version?check=1' : '/api/version'),
  // authVerify validates a token typed into the login gate. skipAuth keeps a 401
  // (wrong token) from tripping the global expiry handler — the gate shows it.
  authVerify: (token: string) =>
    request<{ ok: boolean }>('/api/auth/verify', {
      method: 'POST',
      skipAuth: true,
      headers: { Authorization: `Bearer ${token}` },
    }),
  status: (taskId?: string) =>
    request<{
      running: boolean
      ws_clients: number
      pwd: string
      project?: string
      workspace_key?: string
      workspace_kind?: WorkspaceKind
      provider: string
      model: string
      agent?: string
      mode: string
      token?: TokenUpdateData
    }>(`/api/status${taskId ? `?task_id=${encodeURIComponent(taskId)}` : ''}`),
  config: () => request<{ provider: string; model: string; small_model: string; max_iterations: number; language?: string; theme?: string }>('/api/config'),
  setAccountPreferences: (prefs: { language?: string; theme?: string }) =>
    request<{ language: string; theme: string }>('/api/account-preferences', {
      method: 'PATCH',
      body: JSON.stringify(prefs),
    }),
  usageStats: (days = 30) => request<UsageStats>(`/api/usage/stats?days=${days}`),
  sessionSpending: (id: string, detail = false) =>
    request<import('./types').SessionSpending>(`/api/tasks/${encodeURIComponent(id)}/budget${detail ? '?detail=1' : ''}`),
  setSessionLimit: (id: string, limit: number) =>
    request<import('./types').SessionSpending>(`/api/tasks/${encodeURIComponent(id)}/budget?detail=1`, {
      method: 'PATCH', body: JSON.stringify({ limit }),
    }),
  taskStats: (id: string, checkpoint = false) =>
    request<TaskStats>(`/api/tasks/${encodeURIComponent(id)}/stats` + (checkpoint ? '?checkpoint=1' : '')),
  uploadTaskFile: (taskId: string, file: File) => {
    const form = new FormData()
    form.append('file', file, file.name || 'attachment')
    return requestForm<{ path: string; name: string; size: number }>(
      `/api/tasks/${encodeURIComponent(taskId)}/uploads`,
      form,
    )
  },
  todos: (taskId?: string) => request<TodoItem[]>(`/api/todos${taskId ? `?task_id=${encodeURIComponent(taskId)}` : ''}`),
  goal: (taskId?: string) => request<Goal | null>(`/api/goal${taskId ? `?task_id=${encodeURIComponent(taskId)}` : ''}`),
  setGoal: (objective: string, start = true, taskId?: string) =>
    request<Goal>('/api/goal', {
      method: 'POST',
      body: JSON.stringify({ objective, start, task_id: taskId }),
    }),
  clearGoal: (taskId?: string) => request<{ status: string }>(
    `/api/goal${taskId ? `?task_id=${encodeURIComponent(taskId)}` : ''}`,
    { method: 'DELETE' },
  ),
  sessions: () => request<SessionItem[]>('/api/sessions'),
  session: sessionHistory,
  activateSession: (data: { session_id: string; project_path?: string; source?: string; focus?: boolean }, signal?: AbortSignal) =>
    request<SessionActivationResponse>('/api/sessions/activate', {
      method: 'POST',
      body: JSON.stringify(data),
      signal,
    }),
  sessionDeleteImpact: (id: string) =>
    request<{ automations: Array<{ id: string; name: string; human_schedule: string; enabled: boolean }> }>(
      `/api/sessions/${encodeURIComponent(id)}/delete-impact`,
    ),
  deleteSession: (id: string, automationPolicy?: 'delete' | 'detach') => {
    const query = automationPolicy ? `?automation_policy=${automationPolicy}` : ''
    return request<{ status: string }>(`/api/sessions/${encodeURIComponent(id)}${query}`, { method: 'DELETE' })
  },
  newSession: (
    sessionId?: string,
    signal?: AbortSignal,
    workspaceKind?: WorkspaceKind,
    projectPath?: string,
    guard?: { expectedSessionId?: string; requireIdle?: boolean },
  ) =>
    request<{
      status: string
      session_id: string
      /** One-shot resume payload (present when resuming against a current
       *  server): everything the client needs to repaint the conversation —
       *  the raw JSONL entries plus goal/todos/status. `entries` is omitted
       *  if the server could not read the session file (client falls back to
       *  GET /api/sessions/{id}); all fields are absent on older servers. */
      entries?: SessionEntry[] | null
      goal?: Goal | null
      todos?: TodoItem[]
      running?: boolean
      pwd?: string
      project?: string
      workspace_key?: string
      workspace_kind?: WorkspaceKind
      provider?: string
      model?: string
      agent?: string
      mode?: string
      token?: TokenUpdateData
    }>('/api/sessions', {
      method: 'POST',
      body: sessionId || workspaceKind || projectPath || guard?.expectedSessionId !== undefined || guard?.requireIdle
        ? JSON.stringify({
            session_id: sessionId,
            workspace_kind: workspaceKind,
            pwd: projectPath,
            expected_session_id: guard?.expectedSessionId,
            require_idle: guard?.requireIdle,
          })
        : undefined,
      signal,
    }),
  files: (path?: string) => {
    const q = path ? `?path=${encodeURIComponent(path)}` : ''
    return request<FileItem[]>(`/api/files${q}`)
  },
  fileContent: (path: string) =>
    request<{ path: string; content: string }>(`/api/files/content?path=${encodeURIComponent(path)}`),
  artifacts: (taskId: string) =>
    request<ArtifactRecord[]>(`/api/tasks/${encodeURIComponent(taskId)}/artifacts`),
  artifactContent: (taskId: string, artifactId: string) =>
    requestBlob(`/api/tasks/${encodeURIComponent(taskId)}/artifacts/${encodeURIComponent(artifactId)}/content`),
  artifactDownload: (taskId: string, artifactId: string) =>
    requestBlob(`/api/tasks/${encodeURIComponent(taskId)}/artifacts/${encodeURIComponent(artifactId)}/download`),
  artifactDownloadAvailable: async (taskId: string, artifactId: string) => {
    const headers = new Headers()
    const token = getAuthToken()
    if (token) headers.set('Authorization', `Bearer ${token}`)
    const response = await fetch(
      `${apiBase}/api/tasks/${encodeURIComponent(taskId)}/artifacts/${encodeURIComponent(artifactId)}/download`,
      { method: 'HEAD', headers, cache: 'no-store' },
    )
    if (response.status === 401) notifyAuthExpired(token)
    return response.ok
  },
  workspaceFileDownload: (taskId: string, path: string) =>
    requestBlob(`/api/tasks/${encodeURIComponent(taskId)}/files/download?path=${encodeURIComponent(path)}`),
  workspaceFileDownloadAvailable: async (taskId: string, path: string) => {
    const headers = new Headers()
    const token = getAuthToken()
    if (token) headers.set('Authorization', `Bearer ${token}`)
    const response = await fetch(
      `${apiBase}/api/tasks/${encodeURIComponent(taskId)}/files/download?path=${encodeURIComponent(path)}`,
      { method: 'HEAD', headers, cache: 'no-store' },
    )
    if (response.status === 401) notifyAuthExpired(token)
    return response.ok
  },
  markArtifactViewed: (taskId: string, artifactId: string, revision: number) =>
    requestVoid(
      `/api/tasks/${encodeURIComponent(taskId)}/artifacts/viewed`,
      'PATCH',
      JSON.stringify({ artifact_id: artifactId, revision }),
    ),
  createArtifactShare: (taskId: string, artifactId: string, expiresInSeconds: number) =>
    request<ArtifactShareResult>(`/api/tasks/${encodeURIComponent(taskId)}/artifacts/${encodeURIComponent(artifactId)}/shares`, {
      method: 'POST',
      body: JSON.stringify({ expires_in_seconds: expiresInSeconds }),
    }),
  artifactShares: (taskId: string, artifactId: string) =>
    request<ArtifactShareSummary[]>(`/api/tasks/${encodeURIComponent(taskId)}/artifacts/${encodeURIComponent(artifactId)}/shares`),
  revokeArtifactShare: (taskId: string, artifactId: string, shareId: string) =>
    requestVoid(`/api/tasks/${encodeURIComponent(taskId)}/artifacts/${encodeURIComponent(artifactId)}/shares/${encodeURIComponent(shareId)}`, 'DELETE'),
  openArtifact: (taskId: string, artifactId: string) =>
    requestVoid(`/api/tasks/${encodeURIComponent(taskId)}/artifacts/${encodeURIComponent(artifactId)}/open`, 'POST'),
  revealArtifact: (taskId: string, artifactId: string) =>
    requestVoid(`/api/tasks/${encodeURIComponent(taskId)}/artifacts/${encodeURIComponent(artifactId)}/reveal`, 'POST'),
  sessionSearch: (id: string, query: string, cursor?: string) =>
    request<import('./types').HistoryPage>(`/api/tasks/${encodeURIComponent(id)}/sources`, {
      method: 'POST', body: JSON.stringify({ query, cursor }), cache: 'no-store',
    }),
  sessionExcerpt: (id: string, ref: { session: string; entry?: number; offset?: number } | { citation: import('./types').Citation }) =>
    request<import('./types').Excerpt>(`/api/tasks/${encodeURIComponent(id)}/sources`, {
      method: 'POST', body: JSON.stringify(ref), cache: 'no-store',
    }),
  deliveryScope: () => request<{ scope: string }>('/api/chat/delivery', { cache: 'no-store' }),
  receipt: (sessionId: string, id: string) =>
    request<{ scope: string; receipt_key?: string; status: 'missing' | 'received'; ready: boolean; steered: boolean }>(
      '/api/chat/receipt?' + new URLSearchParams({ session_id: sessionId, message_id: id }), { cache: 'no-store' },
    ),
  chat: (message: string, mode?: AgentMode, sessionId?: string, images?: ChatImage[],
    delivery?: { scope: string; message_id: string; steer?: boolean; files?: string[]; review_revision?: string; citation?: import('./types').Citation }) =>
    request<{ status: string; session_id: string; steered?: boolean }>('/api/chat', {
      method: 'POST',
      body: JSON.stringify({
        message,
        mode,
        session_id: sessionId || undefined,
        images: images && images.length > 0 ? images : undefined,
        ...delivery,
      }),
    }),
  approval: (id: string, approved: boolean, approveAll = false, taskId?: string) =>
    request<{ status: string }>('/api/approval', {
      method: 'POST',
      body: JSON.stringify({ id, approved, approve_all: approveAll, task_id: taskId }),
    }),
  approvalOption: (id: string, optionId: string, taskId?: string) =>
    request<{ status: string; resolved_option_id?: string }>('/api/approval', {
      method: 'POST',
      body: JSON.stringify({ id, option_id: optionId, task_id: taskId }),
    }),
  askUser: (id: string, answers: AskUserAnswer[], taskId?: string) =>
    request<{ status: string }>('/api/ask', {
      method: 'POST',
      body: JSON.stringify({ id, answers, task_id: taskId }),
    }),
  askPending: (taskId?: string) => request<AskUserRequestData[]>(
    `/api/ask/pending${taskId ? `?task_id=${encodeURIComponent(taskId)}` : ''}`,
  ),
  approvalPending: (taskId?: string) => request<ApprovalRequestData[]>(
    `/api/approval/pending${taskId ? `?task_id=${encodeURIComponent(taskId)}` : ''}`,
  ),
  models: (taskId?: string) => request<ModelsResponse>(`/api/models${taskId ? `?task_id=${encodeURIComponent(taskId)}` : ''}`),
  agents: (taskId?: string) => request<{ agents: CustomAgentInfo[]; current: string }>(
    `/api/agents${taskId ? `?task_id=${encodeURIComponent(taskId)}` : ''}`,
  ),
  switchAgent: (agent: string, taskId?: string) =>
    request<{ status: string; agent: string; provider?: string; model?: string }>('/api/agent', {
      method: 'POST',
      body: JSON.stringify({ agent, task_id: taskId }),
    }),
  modelProfile: (task: string) =>
    request<import('./modelProfile').ModelProfile>('/api/model-profile?task_id=' + encodeURIComponent(task), { cache: 'no-store' }),
  restrictTool: (task: string, revision: number, tool: string, disable: boolean) =>
    request<{ status: string }>('/api/tool-restriction', {
      method: 'POST', body: JSON.stringify({ task_id: task, revision, tool, disable }),
    }),
  switchModel: (provider: string, model: string, taskId?: string) =>
    request<{ status: string }>('/api/model', {
      method: 'POST',
      body: JSON.stringify({ provider, model, task_id: taskId }),
    }),
  // Set or clear config.small_model (both empty = clear). Persisted server-side;
  // takes effect immediately (subagent "small" alias, session titles).
  setSmallModel: (provider: string, model: string) =>
    request<{ status: string; small_model: string }>('/api/small-model', {
      method: 'POST',
      body: JSON.stringify({ provider, model }),
    }),
  setImageModel: (provider: string, model: string) =>
    request<{ status: string; image_model: string }>('/api/image-model', {
      method: 'POST',
      body: JSON.stringify({ provider, model }),
    }),
  switchMode: (mode: string, taskId?: string) =>
    request<{ status: string; mode: string }>('/api/mode', {
      method: 'POST',
      body: JSON.stringify({ mode, task_id: taskId }),
    }),
  exec: (command: string) =>
    request<ExecResponse>('/api/exec', {
      method: 'POST',
      body: JSON.stringify({ command }),
    }),
  diff: (mode?: string) => {
    const q = mode ? `?mode=${encodeURIComponent(mode)}` : ''
    return request<DiffResponse>(`/api/diff${q}`)
  },
  workspace: (taskId?: string) => {
    const q = taskId ? `?task_id=${encodeURIComponent(taskId)}` : ''
    return request<WorkspaceInfo>(`/api/workspace${q}`)
  },
  reviewSnapshot: (sid: string) => request<import('./review').ReviewSnapshot>(
    `/api/sessions/${encodeURIComponent(sid)}/changes?review=1`, { cache: 'no-store' },
  ),
  worktrees: (sid: string) => request<WorktreePreview>(`/api/tasks/${encodeURIComponent(sid)}/worktrees`, { cache: 'no-store' }),
  worktreeAction: (sid: string, action: WorktreeAction) => request<Worktree>(
    `/api/tasks/${encodeURIComponent(sid)}/worktrees`, { method: 'POST', body: JSON.stringify(action) },
  ),
  worktreeChanges: (sid: string, id: string) => request<ChangeSet>(
    `/api/tasks/${encodeURIComponent(sid)}/worktrees`, { method: 'POST', body: JSON.stringify({ action: 'changes', id }) },
  ),
  gitBranches: (taskId?: string) => request<GitBranchesResponse>(
    `/api/git/branches${taskId ? `?task_id=${encodeURIComponent(taskId)}` : ''}`,
  ),
  gitCheckout: (branch: string, create = false, strategy: '' | 'stash' | 'force' = '', taskId?: string) =>
    request<GitCheckoutResponse>('/api/git/checkout', {
      method: 'POST',
      body: JSON.stringify({ branch, create, strategy, task_id: taskId }),
    }),
  tasks: () => request<TaskItem[]>('/api/tasks'),
  projects: () => request<ProjectInfo[]>('/api/projects'),
  updateTask: (id: string, patch: TaskMetaPatch) =>
    request<TaskItem>(`/api/tasks/${encodeURIComponent(id)}`, {
      method: 'PATCH',
      body: JSON.stringify(patch),
    }),
  mcpList: (taskId?: string | null) => request<MCPListResponse>(taskId ? `/api/mcp?task_id=${encodeURIComponent(taskId)}` : '/api/mcp'),
  mcpRefresh: (name: string) =>
    request<{ ok: boolean }>(`/api/mcp/${encodeURIComponent(name)}/refresh`, { method: 'POST' }),
  mcpToggle: (name: string, enabled: boolean) =>
    request<{ status: string }>(`/api/mcp/${encodeURIComponent(name)}/toggle`, {
      method: 'POST',
      body: JSON.stringify({ enabled }),
    }),
  mcpCreate: (data: MCPServerRequest) =>
    request<{ status: string; name: string }>('/api/mcp/servers', {
      method: 'POST',
      body: JSON.stringify(data),
    }),
  mcpUpdate: (name: string, data: MCPServerRequest) =>
    request<{ status: string; name: string }>(`/api/mcp/servers/${encodeURIComponent(name)}`, {
      method: 'PUT',
      body: JSON.stringify(data),
    }),
  mcpDelete: (name: string) =>
    request<{ status: string }>(`/api/mcp/servers/${encodeURIComponent(name)}`, {
      method: 'DELETE',
    }),
  mcpLogin: (name: string) =>
    request<MCPLoginStatus>(`/api/mcp/${encodeURIComponent(name)}/login`, { method: 'POST' }),
  mcpLoginStatus: (name: string) =>
    request<MCPLoginStatus>(`/api/mcp/${encodeURIComponent(name)}/login/status`),
  browse: (path?: string) => {
    const q = path ? `?path=${encodeURIComponent(path)}` : ''
    return request<BrowseResponse>(`/api/browse${q}`)
  },
  switchProject: (path: string, signal?: AbortSignal) =>
    request<{ status: string; pwd: string; workspace_kind?: WorkspaceKind }>('/api/project/switch', {
      method: 'POST',
      body: JSON.stringify({ path }),
      signal,
    }),
  // Returns the subset of the given local paths that no longer exist on disk, so
  // the workspace picker can hide dead entries. Send local paths only — ssh://
  // labels can't be stat'd server-side.
  validatePaths: (paths: string[]) =>
    request<{ missing: string[] }>('/api/project/validate', {
      method: 'POST',
      body: JSON.stringify({ paths }),
    }),
  ptyCreate: (task?: string) =>
    request<{ id: string }>('/api/pty' + (task ? '?task_id=' + encodeURIComponent(task) : ''), { method: 'POST' }),
  ptyList: (id?: string) =>
    request<{ sessions: string[] }>('/api/pty' + (id ? '?task_id=' + encodeURIComponent(id) : '')),
  ptyKill: (id: string, task?: string) =>
    request<{ status: string }>(`/api/pty/${encodeURIComponent(id)}` + (task ? '?task_id=' + encodeURIComponent(task) : ''), { method: 'DELETE' }),
  approvalMode: (taskId?: string) =>
    request<{ auto_approve: boolean }>(`/api/approval/mode${taskId ? `?task_id=${encodeURIComponent(taskId)}` : ''}`),
  setApprovalMode: (autoApprove: boolean, taskId?: string) =>
    request<{ auto_approve: boolean }>('/api/approval/mode', {
      method: 'POST',
      body: JSON.stringify({ auto_approve: autoApprove, task_id: taskId }),
    }),
  stop: (taskId?: string) =>
    request<{ status: string }>('/api/stop', {
      method: 'POST',
      body: JSON.stringify({ task_id: taskId || '' }),
    }),
  sshList: () =>
    request<SSHListResponse>('/api/ssh'),
  dockerContainers: () =>
    request<DockerContainersResponse>('/api/docker/containers'),

  // Remote connection wizard (SSH)
  remoteConnect: (data: RemoteConnectRequest, signal?: AbortSignal) =>
    request<RemoteConnectResponse>('/api/remote/connect', {
      method: 'POST',
      body: JSON.stringify(data),
      signal,
    }),
  remoteListDir: (connectionId: string, path: string) =>
    request<RemoteListDirResponse>('/api/remote/list-dir', {
      method: 'POST',
      body: JSON.stringify({ connection_id: connectionId, path }),
    }),
  remoteBind: (
    connectionId: string,
    path: string,
    options?: { session_id?: string; focus?: boolean },
    signal?: AbortSignal,
  ) =>
    request<RemoteBindResponse>('/api/remote/bind', {
      method: 'POST',
      body: JSON.stringify({ connection_id: connectionId, path, ...options }),
      signal,
    }),
  remoteCancel: (connectionId: string) =>
    request<{ status: string }>('/api/remote/cancel', {
      method: 'POST',
      body: JSON.stringify({ connection_id: connectionId }),
    }),
  remoteSaveAlias: (name: string, addr: string, path: string) =>
    request<{ status: string }>('/api/remote/save-alias', {
      method: 'POST',
      body: JSON.stringify({ name, addr, path }),
    }),
  remoteSaveDockerAlias: (name: string, container: string, path: string) =>
    request<{ status: string }>('/api/remote/save-docker-alias', {
      method: 'POST',
      body: JSON.stringify({ name, container, path }),
    }),
  skillsList: () =>
    request<SkillInfo[]>('/api/skills'),
  skillToggle: (name: string, enabled: boolean) =>
    request<{ status: string }>(`/api/skills/${encodeURIComponent(name)}/toggle`, {
      method: 'POST',
      body: JSON.stringify({ enabled }),
    }),
  slashCommands: (taskId?: string) => request<SlashCommandInfo[]>(
    `/api/slash-commands${taskId ? `?task_id=${encodeURIComponent(taskId)}` : ''}`,
  ),
  channelStatus: () =>
    request<{ available: boolean; channel?: string; state?: string }>('/api/channel'),
  channelLogin: () =>
    request<{ status: string; qr_content: string }>('/api/channel/login', { method: 'POST' }),
  channelLogout: () =>
    request<{ status: string; state: string }>('/api/channel/logout', { method: 'POST' }),
  channelEnable: () =>
    request<{ status: string; state: string }>('/api/channel/enable', { method: 'POST' }),
  channelDisable: () =>
    request<{ status: string; state: string }>('/api/channel/disable', { method: 'POST' }),
  channelBLEStatus: () =>
    request<{ enabled: boolean; available: boolean }>('/api/channel/ble'),
  setChannelBLE: (enabled: boolean) =>
    request<{ enabled: boolean }>('/api/channel/ble', {
      method: 'POST',
      body: JSON.stringify({ enabled }),
    }),

  // Setup API
  setupProviders: () =>
    request<SetupProvider[]>('/api/setup/providers'),
  setupProviderModels: (providerId: string, binding?: ProviderAuthBinding) => {
    const query = new URLSearchParams()
    if (binding?.method) query.set('auth_method', binding.method)
    if (binding?.account_id) query.set('account_id', binding.account_id)
    const suffix = query.size > 0 ? `?${query.toString()}` : ''
    return request<SetupModel[]>(`/api/setup/providers/${encodeURIComponent(providerId)}/models${suffix}`)
  },
  setupComplete: (data: { provider: string; api_key?: string; auth_binding?: ProviderAuthBinding; model?: string; model_reasoning?: boolean; base_url?: string; name?: string; headers?: Record<string, string> }) =>
    request<{ status: string; provider: string; model: string }>('/api/setup/complete', {
      method: 'POST',
      body: JSON.stringify(data),
    }),
  setupStatus: () =>
    request<{ needs_setup: boolean }>('/api/setup/status'),
  setupValidate: (data: { provider: string; api_key: string; base_url?: string; headers?: Record<string, string> }) =>
    request<ValidateResult>('/api/setup/validate', {
      method: 'POST',
      body: JSON.stringify(data),
    }),

  // Provider management
  listProviders: () =>
    request<ProviderDetail[]>('/api/providers'),
  providerAuthStatus: (method: AuthMethod) =>
    request<ProviderAuthStatus>(`/api/provider-auth/${encodeURIComponent(method)}`),
  startProviderAuth: (method: AuthMethod) =>
    request<ProviderAuthFlow>(`/api/provider-auth/${encodeURIComponent(method)}/start`, {
      method: 'POST',
      body: JSON.stringify({}),
    }),
  pollProviderAuthFlow: (method: AuthMethod, flowId: string) =>
    request<ProviderAuthPollResult>(`/api/provider-auth/${encodeURIComponent(method)}/flows/${encodeURIComponent(flowId)}/poll`, {
      method: 'POST',
    }),
  cancelProviderAuthFlow: (method: AuthMethod, flowId: string) =>
    request<{ status: string }>(`/api/provider-auth/${encodeURIComponent(method)}/flows/${encodeURIComponent(flowId)}`, {
      method: 'DELETE',
    }),
  setProviderAuthDefault: (method: AuthMethod, accountId: string) =>
    request<ProviderAuthStatus>(`/api/provider-auth/${encodeURIComponent(method)}/default`, {
      method: 'POST',
      body: JSON.stringify({ account_id: accountId }),
    }),
  removeProviderAuthAccount: (method: AuthMethod, accountId: string) =>
    request<ProviderAuthStatus>(`/api/provider-auth/${encodeURIComponent(method)}/accounts/${encodeURIComponent(accountId)}`, {
      method: 'DELETE',
    }),
  logoutProviderAuth: (method: AuthMethod) =>
    request<ProviderAuthStatus>(`/api/provider-auth/${encodeURIComponent(method)}`, {
      method: 'DELETE',
    }),
  // vision is deliberately absent: image support is model metadata, and the
  // backend treats an omitted field as "clear the stored override".
  addProvider: (data: { id: string; api_key?: string; auth_binding?: ProviderAuthBinding; name?: string; model?: string; model_reasoning?: boolean; thinking?: boolean; reasoning_effort?: string; provider_tools?: Record<string, ProviderToolPolicy>; image_endpoint?: ImageEndpointConfig } & ProviderAdvanced) =>
    request<{ status: string }>('/api/providers', {
      method: 'POST',
      body: JSON.stringify(data),
    }),
  updateProvider: (id: string, data: {
    api_key?: string
    auth_binding?: ProviderAuthBinding | null
    name?: string
    custom_models?: CustomModelDetail[]
    vision?: boolean
    thinking?: boolean
    reasoning_effort?: string
    provider_tools?: Record<string, ProviderToolPolicy>
    image_endpoint?: ImageEndpointConfig | null
  } & Omit<ProviderAdvanced, 'base_url'> & { base_url?: string | null }) =>
    request<{ status: string }>(`/api/providers/${encodeURIComponent(id)}`, {
      method: 'PUT',
      body: JSON.stringify(data),
    }),
  deleteProvider: (id: string) =>
    request<{ status: string }>(`/api/providers/${encodeURIComponent(id)}`, { method: 'DELETE' }),
  // Browse a provider's model catalog (built-in for registry providers, live
  // /models for custom endpoints). Each entry is flagged added=true when already
  // configured, so the UI renders "+ add" / "✓ added" toggles.
  providerCatalog: (id: string) =>
    request<CatalogModel[]>(`/api/providers/${encodeURIComponent(id)}/models`),

  // Model state
  modelState: () =>
    request<ModelStateResponse>('/api/model-state'),
  toggleFavorite: (provider: string, model: string) =>
    request<{ favorite: boolean }>('/api/model-state/favorite', {
      method: 'POST',
      body: JSON.stringify({ provider, model }),
    }),
  toggleModelEnabled: (provider: string, model: string, enabled: boolean) =>
    request<{ enabled: boolean }>('/api/model-state/enabled', {
      method: 'POST',
      body: JSON.stringify({ provider, model, enabled }),
    }),
  setModelEffort: (provider: string, model: string, effort: string) =>
    request<{ effort: string }>('/api/model-state/effort', {
      method: 'POST',
      body: JSON.stringify({ provider, model, effort }),
    }),

  // Automations
  automations: () => request<AutomationItem[]>('/api/automations'),
  taskAutomations: (session: string) =>
    request<AutomationItem[]>(`/api/automations?owner_session_id=${encodeURIComponent(session)}`),
  automationWait: (id: string, decision: {
    run_id: string
    wait_id: string
    action: WaitAction
    event?: string
    event_id?: string
  }) => request<AutomationRunState>(`/api/automations/${encodeURIComponent(id)}/wait`, {
    method: 'POST', body: JSON.stringify(decision),
  }),
  automationPreview: (data: AutomationCreate) =>
    request<AutomationTarget>('/api/automations/preview', { method: 'POST', body: JSON.stringify(data) }),
  automationCreate: (data: AutomationCreate) =>
    request<AutomationItem>('/api/automations', { method: 'POST', body: JSON.stringify(data) }),
  automationUpdate: (id: string, data: Partial<Automation>) =>
    request<AutomationItem>(`/api/automations/${encodeURIComponent(id)}`, {
      method: 'PUT',
      body: JSON.stringify(data),
    }),
  automationDelete: (id: string) =>
    request<{ status: string }>(`/api/automations/${encodeURIComponent(id)}`, { method: 'DELETE' }),
  automationRunNow: (id: string) =>
    request<{ status: string }>(`/api/automations/${encodeURIComponent(id)}/run`, { method: 'POST' }),
  automationRuns: (automationId?: string) => {
    const q = automationId ? `?automation_id=${encodeURIComponent(automationId)}` : ''
    return request<AutomationRun[]>(`/api/automations/runs${q}`)
  },
  automationTemplates: () => request<AutomationTemplate[]>('/api/automation-templates'),

  // Browser use
  browserStatus: () => request<BrowserStatusResponse>('/api/browser/status'),
  browserSaveConfig: (data: BrowserConfig) =>
    request<{ status: string }>('/api/browser/config', { method: 'POST', body: JSON.stringify(data) }),

  // Computer use
  computerStatus: () => request<ComputerStatusResponse>('/api/computer/status'),
  computerSaveConfig: (data: ComputerConfig) =>
    request<ComputerConfigSaveResponse>('/api/computer/config', { method: 'POST', body: JSON.stringify(data) }),
  computerRequestPermissions: (data: ComputerPermissionRequest) =>
    request<ComputerPermissionRequestResponse>('/api/computer/permissions', { method: 'POST', body: JSON.stringify(data) }),

  // Approval review tuning (Auto session mode)
  approvalReviewConfig: () => request<ApprovalReviewConfigResponse>('/api/approval-review-config'),
  setApprovalReviewConfig: (data: ApprovalReviewConfig) =>
    request<{ status: string }>('/api/approval-review-config', { method: 'POST', body: JSON.stringify(data) }),

  // Progressive tool disclosure
  toolSearchStatus: () => request<ToolSearchStatusResponse>('/api/tool-search/status'),
  toolSearchConfig: (data: ToolSearchConfig) =>
    request<ToolSearchConfigResponse>('/api/tool-search/config', { method: 'POST', body: JSON.stringify(data) }),

  // Developer options (logging + tracing)
  devOptionsStatus: () => request<DevOptionsStatusResponse>('/api/dev-options/status'),
  devOptionsConfig: (data: DevOptionsConfig) =>
    request<DevOptionsConfigResponse>('/api/dev-options/config', { method: 'POST', body: JSON.stringify(data) }),

  // Project memory and background consolidation (Dream)
  memoryStatus: () => request<MemoryStatusResponse>('/api/memory/status'),
  memoryConfig: (data: MemoryConfig) =>
    request<MemoryConfigResponse>('/api/memory/config', { method: 'POST', body: JSON.stringify(data) }),
  memorySync: (project: string) =>
    request<MemoryActionResponse>('/api/memory/sync', { method: 'POST', body: JSON.stringify({ project }) }),
  memoryClear: (project: string) =>
    request<MemoryActionResponse>(`/api/memory?scope=project&project=${encodeURIComponent(project)}`, { method: 'DELETE' }),

  // Cloud relay (device ↔ cloud connection). Save returns the fresh status.
  cloudStatus: () => request<CloudStatusResponse>('/api/cloud/status'),
  cloudSaveConfig: (autoConnect: boolean) =>
    request<CloudStatusResponse>('/api/cloud/config', {
      method: 'POST',
      body: JSON.stringify({ auto_connect: autoConnect }),
    }),
  cloudSetConfigSync: (enabled: boolean) =>
    request<CloudStatusResponse>('/api/cloud/config', {
      method: 'POST',
      body: JSON.stringify({ config_sync: enabled }),
    }),
  cloudConfigSync: () => request<CloudConfigSyncResponse>('/api/cloud/config-sync'),
  cloudSyncProviderConfigs: () =>
    request<{ status: string }>('/api/cloud/config-sync/now', { method: 'POST' }),
  cloudConfigSyncRequests: () =>
    request<CloudConfigSyncRequestsResponse>('/api/cloud/config-sync/requests'),
  cloudApproveConfigSyncDevice: (deviceId: string) =>
    request<{ status: string }>(`/api/cloud/config-sync/requests/${encodeURIComponent(deviceId)}/approve`, { method: 'POST' }),
  cloudDenyConfigSyncDevice: (deviceId: string) =>
    request<{ status: string }>(`/api/cloud/config-sync/requests/${encodeURIComponent(deviceId)}/deny`, { method: 'POST' }),
  cloudRevokeConfigSyncDevice: (deviceId: string) =>
    request<{ status: string }>(`/api/cloud/config-sync/devices/${encodeURIComponent(deviceId)}`, { method: 'DELETE' }),

  // In-app device-code login (M11-W1): start returns the user-facing code +
  // verification URI; poll cloudLoginStatus until success/error/expired.
  cloudLogin: (cloudUrl?: string) =>
    request<CloudLoginStartResponse>('/api/cloud/login', {
      method: 'POST',
      body: JSON.stringify(cloudUrl ? { cloud_url: cloudUrl } : {}),
    }),
  cloudLoginStatus: () => request<CloudLoginStatusResponse>('/api/cloud/login/status'),
  // Logout returns the fresh (logged-out) status.
  cloudLogout: () => request<CloudStatusResponse>('/api/cloud/logout', { method: 'POST' }),
  cloudForget: () => request<CloudStatusResponse>('/api/cloud/forget', { method: 'POST' }),

  // Pairing approvals (pending requests parked by the relay connector).
  cloudPairings: () => request<CloudPairingsResponse>('/api/cloud/pairings'),
  cloudApprovePairing: (id: string) =>
    request<CloudPairingsResponse>(`/api/cloud/pairings/${encodeURIComponent(id)}/approve`, { method: 'POST' }),
  cloudDenyPairing: (id: string) =>
    request<CloudPairingsResponse>(`/api/cloud/pairings/${encodeURIComponent(id)}/deny`, { method: 'POST' }),
  cloudRevokePairing: (id: string) =>
    request<CloudPairingsResponse>(`/api/cloud/pairings/${encodeURIComponent(id)}/revoke`, { method: 'POST' }),
  // Per-session cloud sync switches + the new-session default (M19).
  cloudSync: () => request<CloudSyncResponse>('/api/cloud/sync'),
  cloudSetSyncDefault: (enabled: boolean) =>
    request<CloudSyncResponse>('/api/cloud/sync/default', {
      method: 'POST',
      body: JSON.stringify({ enabled }),
    }),
  cloudSetSessionSync: (sessionId: string, enabled: boolean) =>
    request<CloudSessionSyncResponse>(`/api/cloud/sync/${encodeURIComponent(sessionId)}`, {
      method: 'POST',
      body: JSON.stringify({ enabled }),
    }),
}

export interface CloudStatusResponse {
  logged_in: boolean
  auto_connect: boolean
  config_sync: boolean
  state: 'offline' | 'connecting' | 'online' | 'error'
  device_id?: string
  device_name?: string
  cloud_url?: string
  // Present only when state === 'error'.
  error?: string
}

export interface CloudConfigSyncKeyState {
  state: 'disabled' | 'offline' | 'uninitialized' | 'request_required' | 'waiting' | 'denied' | 'ready'
  key_gen?: number
  status?: string
  updated_at?: string
}

export interface CloudConfigSyncResponse {
  enabled: boolean
  key: CloudConfigSyncKeyState
}

export interface CloudConfigSyncRequest {
  device_id: string
  device_name?: string
  key_gen: number
  status: string
  created_at: string
}

export interface CloudConfigSyncRequestsResponse {
  requests: CloudConfigSyncRequest[]
  devices: CloudConfigSyncRequest[]
}

export interface CloudLoginStartResponse {
  user_code: string
  verification_uri: string
  expires_at: string
}

export interface CloudLoginStatusResponse {
  state: 'idle' | 'pending' | 'success' | 'error' | 'expired'
  user_code?: string
  verification_uri?: string
  expires_at?: string
  error?: string
}

export interface CloudPairingRecord {
  id: string
  label: string
  status: 'pending' | 'approved' | 'denied' | 'expired' | 'revoked'
  created_at: string
  resolved_at?: string
}

export interface CloudPairedInfo {
  pairing_id: string
  label: string
  /** true when approved automatically via a QR offer claim. */
  auto: boolean
  paired_at: string
}

export interface CloudPairingsResponse {
  pairings: CloudPairingRecord[]
  last_paired?: CloudPairedInfo
}

/** GET /api/cloud/sync — per-session sync opt-ins + the new-session default (M19). */
export interface CloudSyncResponse {
  sync_default: boolean
  /** Explicit per-session entries only; a missing session id means "not synced". */
  sessions: Record<string, boolean>
}

export interface CloudSessionSyncResponse {
  session_id: string
  enabled: boolean
}

export interface ToolSearchConfig {
  enabled: boolean
}

export interface ToolSearchStatusResponse {
  available?: boolean
  supported?: boolean
  enabled: boolean
  direct_count?: number
  deferred_count?: number
  mcp_deferred_count?: number
  refresh_warning?: string
  warning?: string
}

export interface ToolSearchConfigResponse extends ToolSearchStatusResponse {
  status?: string
  warning_code?: string
}

export interface DevOptionsConfig {
  logging_enabled?: boolean
  tracing_enabled?: boolean
  langfuse?: {
    host?: string
    public_key?: string
    secret_key?: string
  }
  langfuse_clear?: boolean
}

export interface DevOptionsLangfuseStatus {
  host: string
  public_key: string
  public_key_set: boolean
  secret_key_set: boolean
  default_host: string
}

export interface VersionInfoResponse {
  version: string
  git_commit?: string
  build_time?: string
  checked: boolean
  latest?: string
  release_url?: string
  published_at?: string
  update_available: boolean
  check_error?: string
}

export interface DevOptionsStatusResponse {
  available?: boolean
  logging_enabled: boolean
  tracing_enabled: boolean
  langfuse_configured?: boolean
  langfuse?: DevOptionsLangfuseStatus
}

export interface DevOptionsConfigResponse {
  status?: string
  logging_enabled: boolean
  tracing_enabled: boolean
  restart_required?: boolean
}

export interface MemoryConfig {
  enabled: boolean
  generate: boolean
  /** Empty follows the main chat model. */
  model?: string
  daily_token_budget: number
  cooldown_hours: number
  max_age_days: number
  max_unused_days: number
  phase2_top_n: number
  summary_inject_tokens: number
}

export interface MemoryStatusResponse {
  available?: boolean
  supported?: boolean
  remote?: boolean
  reason?: string
  error?: string
  config?: Partial<MemoryConfig>
  enabled?: boolean
  generate?: boolean
  /** Effective pipeline state after applying the master memory switch. */
  effective_generate?: boolean
  model?: string
  project?: string
  project_root?: string
  memory_path?: string
  running?: boolean
  busy?: boolean
  today_tokens?: number
  daily_token_budget?: number
  notes_count?: number
  inbox_count?: number
  tracked_files?: number
  extracted_count?: number
  failed_count?: number
  summary_size?: number
  summary_bytes?: number
  summary_exists?: boolean
  summary_modified_at?: string
  last_pipeline_at?: string
  last_consolidation_at?: string
  last_consolidation?: string
  last_consolidation_noop?: boolean
  last_consolidation_decisions?: Record<string, number>
  warning?: string
}

export interface MemoryConfigResponse {
  status?: string
  config?: Partial<MemoryConfig>
  warning?: string
  warning_code?: string
}

export interface MemoryActionResponse {
  status?: string
  scope?: string
  running?: boolean
  busy?: boolean
  message?: string
  warning?: string
  warning_code?: string
}

export interface BrowserSitePermission {
  origin: string
  navigate?: string
  interact?: string
}

export interface BrowserConfig {
  enabled: boolean
  backend: string
  chrome_path?: string
  headless?: boolean
  viewport?: string
  approval?: Record<string, string>
  site_permissions?: BrowserSitePermission[]
  dev_mode?: boolean
}

export interface BrowserStatusResponse {
  available: boolean
  status?: {
    enabled: boolean
    backend: string
    chrome_found: boolean
    chrome_path?: string
    chrome_version?: string
    extension_online: boolean
    dev_mode: boolean
  }
  site_permissions?: BrowserSitePermission[]
  approval?: Record<string, string>
}

// ─── computer use ───────────────────────────────────────────────────────────
// Hand-mirrored from Go. Sources, in order of authority:
//   config.ComputerAppPermission / config.ComputerConfig (internal/config/config.go)
//   computer.Status                                      (internal/computer/manager.go)
//   web.handleComputerStatus                             (internal/web/computer.go)
// See internal-doc/computer-use-design.md §5.

/** Per-app override. `tier` may only *tighten* the built-in tier for that app;
 *  the backend (computer.Manager.TierOverrides) drops a row that tries to
 *  loosen one, so the UI must never offer a tier above the built-in default. */
export interface ComputerAppPermission {
  bundle_id: string
  tier?: string // read | click | full; '' = built-in default
  launch?: string // ask | allow
  interact?: string // ask | allow
}

export interface ComputerConfig {
  enabled: boolean
  /** Per-class defaults: 'launch' and 'interact' → 'ask' | 'always_allow'.
   *  Clipboard reads are deliberately absent — they always prompt (design §4.4). */
  approval?: Record<string, string>
  app_permissions?: ComputerAppPermission[]
  max_actions_per_batch?: number
  clipboard_read?: boolean
  clipboard_write?: boolean
  system_key_combos?: boolean
}

export interface ComputerConfigSaveResponse {
  status: string
  config: ComputerConfig
  warning_code?: 'agent_refresh_failed'
}

/** Asks macOS to surface the consent prompt for each grant set to true.
 *  The prompts are system dialogs answered outside this request. */
export interface ComputerPermissionRequest {
  accessibility?: boolean
  screen_recording?: boolean
}

export interface ComputerPermissionRequestResponse {
  status: string
  /** States observed right after asking; 'denied' means 'not granted yet', not 'refused'. */
  accessibility: ComputerPermissionState
  screen_recording: ComputerPermissionState
}

export type ComputerPermissionState = 'granted' | 'denied' | 'unknown'
export type ComputerBlocker = '' | 'disabled' | 'unsupported' | 'no_helper' | 'permissions'

export interface ComputerHelperStatus {
  installed: boolean
  connected: boolean
  version?: string
}

export interface ComputerStatusResponse {
  /** Server-authoritative platform support. Do not infer this from the browser. */
  supported: boolean
  /** GOOS of the jcode server, for example 'darwin', 'linux', or 'windows'. */
  platform: string
  /** Human-readable reason when `supported` is false. */
  reason?: string
  /** Canonical persisted config. The settings page must save this shape back. */
  config: ComputerConfig
  status: {
    enabled: boolean
    /** True only when the native helper and both required TCC grants are ready. */
    available: boolean
    /** The first shut gate: 'disabled' | 'unsupported' | 'no_helper' | 'permissions' | ''. */
    blocker: ComputerBlocker
    detail?: string
    max_batch: number
    /** Built-in tier per configured bundle id, so the UI never reimplements the
     *  rules in internal/computer/tiers.go. Only covers apps that have a config
     *  row; a freshly typed bundle id is absent until the config round-trips. */
    tiers?: Record<string, string>
    helper: ComputerHelperStatus
    accessibility: ComputerPermissionState
    screen_recording: ComputerPermissionState
  }
}
