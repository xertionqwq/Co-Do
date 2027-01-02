// 与 M0/M1/M2 OpenSpec design.md 严格对齐的跨语言 HTTP 接口类型与客户端

export type SubsystemStatus = 'ok' | 'error';

export interface HealthResponse {
  status: 'ok' | 'degraded';
  version: string;
  database: SubsystemStatus;
  workspaceDir: {
    status: SubsystemStatus;
    path: string;
  };
  deepseekConfigured: boolean;
  agentProvider?: string;
  agentModel?: string;
  timestamp: string;
}

export interface WorkspaceInfo {
  id: string;
  name: string;
  description: string;
  revision: number;
}

export interface MemberInfo {
  id: string;
  name: string;
  role: string;
  avatarColor: string;
}

export interface WorkspaceResponse {
  workspace: WorkspaceInfo;
  members: MemberInfo[];
}

export interface ApiErrorResponse {
  error: {
    code: string;
    message: string;
  };
}

export type FileKind = 'text' | 'image' | 'binary';

export type VersionSource = 'sync' | 'create' | 'edit' | 'upload' | 'restore' | 'external' | 'agent';

export interface TreeNode {
  name: string;
  path: string;
  type: 'dir' | 'file';
  version?: number;
  sizeBytes?: number;
  mimeType?: string;
  kind?: FileKind;
  updatedBy?: string;
  updatedAt?: string;
  children?: TreeNode[];
}

export interface FileTreeResponse {
  workspaceId: string;
  items: TreeNode[];
  totalFiles: number;
}

export interface FileDetail {
  path: string;
  name: string;
  version: number;
  latestVersion: number;
  sizeBytes: number;
  sha256: string;
  mimeType: string;
  kind: FileKind;
  editable: boolean;
  updatedBy: string;
  updatedAt: string;
  content?: string;
}

export interface FileVersion {
  version: number;
  sha256: string;
  sizeBytes: number;
  mimeType: string;
  summary: string;
  source: VersionSource;
  createdBy: string;
  createdAt: string;
}

export interface FileVersionsResponse {
  path: string;
  currentVersion: number;
  versions: FileVersion[];
}

export interface VersionConflictInfo {
  path: string;
  expectedVersion: number;
  currentVersion: number;
  currentUpdatedBy: string;
  currentUpdatedAt: string;
}

// ===== M2 频道、群聊消息与实时在线类型 =====

export interface ChannelInfo {
  id: string;
  name: string;
  description: string;
  sortOrder: number;
  createdBy: string;
  createdAt: string;
  messageCount: number;
  lastMessageId: number;
}

export interface MessageFileRef {
  path: string;
  version: number;
}

export interface MessageReplyPreview {
  id: number;
  senderId: string;
  content: string;
}

export interface AgentMessageCard {
  sessionId: string;
  sessionTitle: string;
  runId: string;
  status: 'completed' | 'failed' | 'canceled' | string;
  stepCount: number;
  summary: string;
}

export type AgentHandoffKind =
  | 'request'
  | 'transfer'
  | 'takeover_offline'
  | 'takeover_owner'
  | string;

export type AgentHandoffStatus =
  | 'pending'
  | 'scheduled'
  | 'applied'
  | 'rejected'
  | 'withdrawn'
  | 'superseded'
  | string;

export interface AgentHandoffCard {
  sessionId: string;
  sessionTitle: string;
  handoffId: string;
  kind: AgentHandoffKind;
  fromMemberId: string;
  toMemberId: string;
  reason?: string;
}

// ===== M5 隔离工作副本与 ChangeSet 审查类型 =====

export type AgentChangesetAction = 'add' | 'modify' | 'delete';
export type AgentChangesetStatus = 'pending' | 'committed' | 'discarded';
export type AgentChangesetConflictReason =
  | 'version_mismatch'
  | 'already_exists'
  | 'not_found'
  | 'path_conflict'
  | 'binary_target'
  | 'sensitive_path'
  | string;

export interface AgentChangesetItem {
  id: string;
  changesetId: string;
  path: string;
  action: AgentChangesetAction;
  baseVersion: number;
  baseSha256?: string;
  baseSizeBytes: number;
  draftSha256?: string;
  draftSizeBytes: number;
  mimeType: string;
  summary: string;
  lastRunId: string;
  appliedVersion?: number;
  updatedBy: string;
  updatedAt: string;
  stale: boolean;
  currentVersion: number;
  currentUpdatedBy?: string;
  addedLines: number;
  deletedLines: number;
}

export interface AgentChangesetSummary {
  id: string;
  sessionId: string;
  status: AgentChangesetStatus;
  revision: number;
  summary: string;
  createdBy: string;
  committedBy?: string;
  createdAt: string;
  updatedAt: string;
  committedAt?: string;
  addedCount: number;
  modifiedCount: number;
  deletedCount: number;
  staleCount: number;
  items: AgentChangesetItem[];
}

export interface DiffLine {
  type: 'context' | 'add' | 'del';
  oldLine: number;
  newLine: number;
  text: string;
}

export interface DiffHunk {
  oldStart: number;
  oldLines: number;
  newStart: number;
  newLines: number;
  lines: DiffLine[];
}

export interface AgentChangesetDiffResponse {
  changesetId: string;
  changesetRevision: number;
  changesetStatus: AgentChangesetStatus;
  item: AgentChangesetItem;
  isBinary: boolean;
  truncated: boolean;
  truncatedReason?: string;
  addedLines: number;
  deletedLines: number;
  hunks: DiffHunk[];
}

export interface AppliedFileItem {
  path: string;
  action: 'created' | 'updated' | 'deleted';
  version: number;
}

export interface BatchConflictItem {
  path: string;
  action: AgentChangesetAction;
  reason: AgentChangesetConflictReason;
  baseVersion: number;
  currentVersion: number;
  currentUpdatedBy?: string;
  currentUpdatedAt?: string;
  message: string;
}

export interface AgentChangesetCard {
  sessionId: string;
  sessionTitle: string;
  changesetId: string;
  committedBy: string;
  summary: string;
  addedCount: number;
  modifiedCount: number;
  deletedCount: number;
  filePaths: string[];
}

export interface ChatMessage {
  id: number;
  channelId: string;
  senderId: string;
  content: string;
  replyToId?: number | null;
  replyTo?: MessageReplyPreview | null;
  fileRefs: MessageFileRef[];
  agentCard?: AgentMessageCard | null;
  handoffCard?: AgentHandoffCard | null;
  changesetCard?: AgentChangesetCard | null;
  createdAt: string;
}

// ===== M3/M4 Agent 会话、Run、持久化轨迹与移交类型 =====

export interface AgentSession {
  id: string;
  title: string;
  creatorId: string;
  controllerId: string;
  channelId?: string;
  status: 'idle' | 'running' | string;
  provider: string;
  model: string;
  activeRunProvider?: string;
  activeRunModel?: string;
  revision: number;
  pendingHandoffCount?: number;
  scheduledHandoffTo?: string;
  pendingChangeCount?: number;
  pendingChangesetId?: string;
  archivedAt?: string;
  createdAt: string;
  updatedAt: string;
  lastRunId?: string;
  lastRunStatus?: string;
}

export type AgentSessionScope = 'active' | 'archived' | 'all';

export interface RenameAgentSessionResponse {
  session: AgentSession;
  changed: boolean;
}

export interface ArchiveAgentSessionResponse {
  session: AgentSession;
  supersededHandoffIds: string[];
  supersededHandoffRequesters: string[];
}

export interface RestoreAgentSessionResponse {
  session: AgentSession;
}

export interface DeleteAgentSessionResponse {
  deleted: boolean;
  sessionId: string;
  revision: number;
  deletedAt: string;
  supersededHandoffIds: string[];
  supersededHandoffRequesters: string[];
}

export interface AgentHandoffRecord {
  id: string;
  sessionId: string;
  kind: AgentHandoffKind;
  fromMemberId: string;
  toMemberId: string;
  requestedBy: string;
  resolvedBy?: string;
  scheduledRunId?: string;
  status: AgentHandoffStatus;
  reason?: string;
  createdAt: string;
  resolvedAt?: string;
  appliedAt?: string;
}

export interface AgentRun {
  id: string;
  sessionId: string;
  triggeredBy: string;
  provider: string;
  model: string;
  status: 'running' | 'completed' | 'failed' | 'canceled' | string;
  stepCount: number;
  maxSteps: number;
  summary: string;
  errorMessage?: string;
  startedAt: string;
  finishedAt?: string;
}

export interface AgentEvent {
  id: number;
  sessionId: string;
  runId: string;
  step: number;
  kind:
    | 'user_message'
    | 'assistant_message'
    | 'tool_call'
    | 'tool_result'
    | 'compaction_summary'
    | string;
  role: 'user' | 'assistant' | 'tool' | 'system' | string;
  actorId: string;
  content: string;
  reasoning?: string;
  toolCallId?: string;
  toolName?: string;
  toolArgsJson?: string;
  toolOk: boolean;
  createdAt: string;
}

export interface CompactAgentSessionResponse {
  compacted: boolean;
  session: AgentSession;
  run?: AgentRun;
  event?: AgentEvent;
  message: string;
}

export interface AgentSessionDetailResponse {
  session: AgentSession;
  runs: AgentRun[];
  events: AgentEvent[];
  handoffs: AgentHandoffRecord[];
  pendingChangeset?: AgentChangesetSummary | null;
  changesetHistory?: AgentChangesetSummary[];
  hasMore: boolean;
}

export interface AgentChangesetsListResponse {
  session: AgentSession;
  pending: AgentChangesetSummary | null;
  history: AgentChangesetSummary[];
}

export interface CommitChangesetResponse {
  session: AgentSession;
  committed: AgentChangesetSummary;
  pending: AgentChangesetSummary | null;
  appliedFiles: AppliedFileItem[];
  summaryMessage?: ChatMessage | null;
}

export interface DiscardChangesetResponse {
  session: AgentSession;
  pending: AgentChangesetSummary | null;
  discardedPaths: string[];
}

export interface HandoffMutationResponse {
  session: AgentSession;
  handoff: AgentHandoffRecord;
  supersededIds: string[];
  supersededRequesters: string[];
  summaryMessage?: ChatMessage | null;
}

export interface OnlineMember {
  memberId: string;
  connections: number;
}

export interface MessagesListResponse {
  channelId: string;
  messages: ChatMessage[];
  hasMore: boolean;
}

export type HealthFetchResult =
  | { kind: 'ok'; data: HealthResponse }
  | { kind: 'degraded'; data: HealthResponse }
  | { kind: 'offline'; reason: string };

export type WorkspaceFetchResult =
  | { kind: 'ok'; data: WorkspaceResponse }
  | { kind: 'api_error'; status: number; code: string; message: string }
  | { kind: 'offline'; reason: string };

export type ApiResult<T> =
  | { ok: true; status: number; data: T }
  | {
      ok: false;
      status: number;
      code: string;
      message: string;
      conflict?: VersionConflictInfo;
      conflicts?: BatchConflictItem[];
    };

function isHealthResponse(value: unknown): value is HealthResponse {
  if (!value || typeof value !== 'object') return false;
  const obj = value as Record<string, unknown>;
  const wsDir = obj.workspaceDir as Record<string, unknown> | undefined;
  return (
    (obj.status === 'ok' || obj.status === 'degraded') &&
    typeof obj.version === 'string' &&
    (obj.database === 'ok' || obj.database === 'error') &&
    Boolean(wsDir) &&
    (wsDir?.status === 'ok' || wsDir?.status === 'error') &&
    typeof wsDir?.path === 'string' &&
    typeof obj.deepseekConfigured === 'boolean' &&
    typeof obj.timestamp === 'string'
  );
}

async function requestJson<T>(input: RequestInfo | URL, init?: RequestInit): Promise<ApiResult<T>> {
  try {
    const res = await fetch(input, { cache: 'no-store', ...init });
    const contentType = res.headers.get('content-type') ?? '';
    if (!contentType.includes('application/json')) {
      return {
        ok: false,
        status: res.status,
        code: 'NON_JSON_RESPONSE',
        message: `服务端返回了非 JSON 响应（HTTP ${res.status}）`,
      };
    }
    const body = (await res.json()) as T &
      Partial<ApiErrorResponse> & {
        conflict?: VersionConflictInfo;
        conflicts?: BatchConflictItem[];
      };
    if (res.ok) {
      return { ok: true, status: res.status, data: body };
    }
    return {
      ok: false,
      status: res.status,
      code: body.error?.code ?? 'REQUEST_FAILED',
      message: body.error?.message ?? `请求失败（HTTP ${res.status}）`,
      conflict: body.conflict,
      conflicts: Array.isArray(body.conflicts) ? body.conflicts : undefined,
    };
  } catch {
    return {
      ok: false,
      status: 0,
      code: 'NETWORK_ERROR',
      message: '无法连接到本地 Go 后端服务，请确认服务正在运行。',
    };
  }
}

export async function fetchHealth(): Promise<HealthFetchResult> {
  try {
    const res = await fetch('/api/health', { cache: 'no-store' });
    const contentType = res.headers.get('content-type') ?? '';
    if (!contentType.includes('application/json')) {
      return {
        kind: 'offline',
        reason: `代理返回异常响应（HTTP ${res.status}），请确认 Go 后端已启动。`,
      };
    }

    const body: unknown = await res.json();
    if (!isHealthResponse(body)) {
      return {
        kind: 'offline',
        reason: '健康检查响应格式不符合约定，请确认连接到正确的 Go 后端端口。',
      };
    }

    if (res.status === 200 && body.status === 'ok') {
      return { kind: 'ok', data: body };
    }
    if (res.status === 503 || body.status === 'degraded') {
      return { kind: 'degraded', data: body };
    }
    return {
      kind: 'offline',
      reason: `未预期的健康检查状态（HTTP ${res.status}）。`,
    };
  } catch {
    return {
      kind: 'offline',
      reason: '无法连接到本地 Go 后端（请确认 backend 服务正在运行）。',
    };
  }
}

export async function fetchWorkspace(): Promise<WorkspaceFetchResult> {
  try {
    const res = await fetch('/api/workspace', { cache: 'no-store' });
    const contentType = res.headers.get('content-type') ?? '';
    if (!contentType.includes('application/json')) {
      return {
        kind: 'offline',
        reason: `后端未响应 JSON（HTTP ${res.status}）。`,
      };
    }

    const body = (await res.json()) as WorkspaceResponse & ApiErrorResponse;
    if (res.ok && body.workspace && Array.isArray(body.members)) {
      return { kind: 'ok', data: body };
    }

    if (body.error?.code) {
      return {
        kind: 'api_error',
        status: res.status,
        code: body.error.code,
        message: body.error.message || '工作空间查询失败',
      };
    }

    return {
      kind: 'offline',
      reason: `工作空间接口异常（HTTP ${res.status}）。`,
    };
  } catch {
    return {
      kind: 'offline',
      reason: '无法连接到本地 Go 后端。',
    };
  }
}

// ===== M1 文件接口 =====

export async function fetchFileTree(): Promise<ApiResult<FileTreeResponse>> {
  return requestJson<FileTreeResponse>('/api/files');
}

export async function createFolder(
  path: string,
  operator?: string,
): Promise<ApiResult<{ path: string }>> {
  return requestJson<{ path: string }>('/api/folders', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ path, operator }),
  });
}

export async function fetchFileContent(
  path: string,
  version?: number,
): Promise<ApiResult<{ file: FileDetail }>> {
  const params = new URLSearchParams({ path });
  if (version !== undefined) {
    params.set('version', String(version));
  }
  return requestJson<{ file: FileDetail }>(`/api/files/content?${params.toString()}`);
}

export function buildRawFileUrl(path: string, version?: number, download = false): string {
  const params = new URLSearchParams({ path });
  if (version !== undefined) {
    params.set('version', String(version));
  }
  if (download) {
    params.set('download', '1');
  }
  return `/api/files/raw?${params.toString()}`;
}

export async function saveTextFile(payload: {
  path: string;
  content: string;
  expectedVersion: number;
  summary?: string;
  operator?: string;
}): Promise<ApiResult<{ file: FileDetail }>> {
  return requestJson<{ file: FileDetail }>('/api/files/text', {
    method: 'PUT',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(payload),
  });
}

export async function uploadFile(payload: {
  file: File;
  path?: string;
  dir?: string;
  expectedVersion?: number;
  summary?: string;
  operator?: string;
}): Promise<ApiResult<{ file: FileDetail }>> {
  const form = new FormData();
  form.append('file', payload.file);
  if (payload.path) form.append('path', payload.path);
  if (payload.dir) form.append('dir', payload.dir);
  if (payload.expectedVersion !== undefined) {
    form.append('expectedVersion', String(payload.expectedVersion));
  }
  if (payload.summary) form.append('summary', payload.summary);
  if (payload.operator) form.append('operator', payload.operator);
  return requestJson<{ file: FileDetail }>('/api/files/upload', {
    method: 'POST',
    body: form,
  });
}

export async function fetchFileVersions(path: string): Promise<ApiResult<FileVersionsResponse>> {
  const params = new URLSearchParams({ path });
  return requestJson<FileVersionsResponse>(`/api/files/versions?${params.toString()}`);
}

export async function restoreFileVersion(payload: {
  path: string;
  targetVersion: number;
  expectedVersion: number;
  operator?: string;
}): Promise<ApiResult<{ file: FileDetail }>> {
  return requestJson<{ file: FileDetail }>('/api/files/restore', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(payload),
  });
}

export async function deleteFileOrFolder(
  path: string,
  expectedVersion?: number,
  operator?: string,
): Promise<ApiResult<{ deleted: boolean; path: string }>> {
  const params = new URLSearchParams({ path });
  if (expectedVersion !== undefined && expectedVersion > 0) {
    params.set('expectedVersion', String(expectedVersion));
  }
  if (operator) params.set('operator', operator);
  return requestJson<{ deleted: boolean; path: string }>(`/api/files?${params.toString()}`, {
    method: 'DELETE',
  });
}

// ===== M2 频道、群聊与在线快照接口 =====

export async function fetchChannels(): Promise<ApiResult<{ channels: ChannelInfo[] }>> {
  return requestJson<{ channels: ChannelInfo[] }>('/api/channels');
}

export async function createChannel(payload: {
  name: string;
  description?: string;
  operator?: string;
}): Promise<ApiResult<{ channel: ChannelInfo }>> {
  return requestJson<{ channel: ChannelInfo }>('/api/channels', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(payload),
  });
}

export async function fetchChannelMessages(
  channelId: string,
  opts?: { afterId?: number; limit?: number },
): Promise<ApiResult<MessagesListResponse>> {
  const params = new URLSearchParams({ channelId });
  if (opts?.afterId !== undefined) {
    params.set('afterId', String(opts.afterId));
  }
  if (opts?.limit !== undefined) {
    params.set('limit', String(opts.limit));
  }
  return requestJson<MessagesListResponse>(`/api/channels/messages?${params.toString()}`);
}

export async function sendChannelMessage(payload: {
  channelId: string;
  senderId: string;
  content: string;
  replyToId?: number | null;
  fileRefs?: Array<{ path: string; version?: number }>;
}): Promise<ApiResult<{ message: ChatMessage }>> {
  return requestJson<{ message: ChatMessage }>('/api/channels/messages', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(payload),
  });
}

export async function fetchPresence(): Promise<ApiResult<{ onlineMembers: OnlineMember[] }>> {
  return requestJson<{ onlineMembers: OnlineMember[] }>('/api/presence');
}

// ===== M3 Agent 会话、运行与取消接口 =====

export async function fetchAgentSessions(
  scope?: AgentSessionScope,
): Promise<ApiResult<{ sessions: AgentSession[] }>> {
  const qs = scope ? `?scope=${encodeURIComponent(scope)}` : '';
  return requestJson<{ sessions: AgentSession[] }>(`/api/agent/sessions${qs}`);
}

export async function renameAgentSession(
  sessionId: string,
  payload: { operator: string; title: string; expectedRevision: number },
): Promise<ApiResult<RenameAgentSessionResponse>> {
  return requestJson<RenameAgentSessionResponse>(
    `/api/agent/sessions/${encodeURIComponent(sessionId)}`,
    {
      method: 'PATCH',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload),
    },
  );
}

export async function archiveAgentSession(
  sessionId: string,
  payload: { operator: string; expectedRevision: number },
): Promise<ApiResult<ArchiveAgentSessionResponse>> {
  return requestJson<ArchiveAgentSessionResponse>(
    `/api/agent/sessions/${encodeURIComponent(sessionId)}/archive`,
    {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload),
    },
  );
}

export async function restoreAgentSession(
  sessionId: string,
  payload: { operator: string; expectedRevision: number },
): Promise<ApiResult<RestoreAgentSessionResponse>> {
  return requestJson<RestoreAgentSessionResponse>(
    `/api/agent/sessions/${encodeURIComponent(sessionId)}/restore`,
    {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload),
    },
  );
}

export async function deleteAgentSession(
  sessionId: string,
  payload: { operator: string; expectedRevision: number },
): Promise<ApiResult<DeleteAgentSessionResponse>> {
  const params = new URLSearchParams({
    operator: payload.operator,
    expectedRevision: String(payload.expectedRevision),
  });
  return requestJson<DeleteAgentSessionResponse>(
    `/api/agent/sessions/${encodeURIComponent(sessionId)}?${params.toString()}`,
    { method: 'DELETE' },
  );
}

export async function createAgentSession(payload: {
  title?: string;
  operator: string;
  channelId?: string;
}): Promise<ApiResult<{ session: AgentSession }>> {
  return requestJson<{ session: AgentSession }>('/api/agent/sessions', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(payload),
  });
}

export async function fetchAgentSessionDetail(
  sessionId: string,
  opts?: { afterEventId?: number; limit?: number },
): Promise<ApiResult<AgentSessionDetailResponse>> {
  const params = new URLSearchParams();
  if (opts?.afterEventId !== undefined && opts.afterEventId > 0) {
    params.set('afterEventId', String(opts.afterEventId));
  }
  if (opts?.limit !== undefined) {
    params.set('limit', String(opts.limit));
  }
  const qs = params.toString();
  return requestJson<AgentSessionDetailResponse>(
    `/api/agent/sessions/${encodeURIComponent(sessionId)}${qs ? `?${qs}` : ''}`,
  );
}

export async function startAgentRun(
  sessionId: string,
  payload: { operator: string; prompt: string },
): Promise<ApiResult<{ run: AgentRun; event: AgentEvent }>> {
  return requestJson<{ run: AgentRun; event: AgentEvent }>(
    `/api/agent/sessions/${encodeURIComponent(sessionId)}/runs`,
    {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload),
    },
  );
}

export async function compactAgentSession(
  sessionId: string,
  payload: { operator: string; focus?: string },
): Promise<ApiResult<CompactAgentSessionResponse>> {
  const body: { operator: string; focus?: string } = { operator: payload.operator };
  if (payload.focus) {
    body.focus = payload.focus;
  }
  return requestJson<CompactAgentSessionResponse>(
    `/api/agent/sessions/${encodeURIComponent(sessionId)}/compact`,
    {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(body),
    },
  );
}

export async function cancelAgentRun(
  runId: string,
  operator: string,
): Promise<ApiResult<{ runId: string; status: string }>> {
  return requestJson<{ runId: string; status: string }>(
    `/api/agent/runs/${encodeURIComponent(runId)}/cancel`,
    {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ operator }),
    },
  );
}

// ===== M4 会话接管（Handoff）与审批接口 =====

export async function createAgentHandoffRequest(
  sessionId: string,
  payload: { operator: string; reason?: string },
): Promise<ApiResult<{ session: AgentSession; handoff: AgentHandoffRecord }>> {
  return requestJson<{ session: AgentSession; handoff: AgentHandoffRecord }>(
    `/api/agent/sessions/${encodeURIComponent(sessionId)}/handoff-requests`,
    {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload),
    },
  );
}

export async function resolveAgentHandoffRequest(
  sessionId: string,
  requestId: string,
  payload: { operator: string; action: 'approve' | 'reject' | 'withdraw' },
): Promise<ApiResult<HandoffMutationResponse>> {
  return requestJson<HandoffMutationResponse>(
    `/api/agent/sessions/${encodeURIComponent(sessionId)}/handoff-requests/${encodeURIComponent(requestId)}/resolve`,
    {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload),
    },
  );
}

export async function directAgentHandoff(
  sessionId: string,
  payload: {
    operator: string;
    mode: 'transfer' | 'takeover_offline' | 'takeover_owner';
    targetMemberId?: string;
    reason?: string;
  },
): Promise<ApiResult<HandoffMutationResponse>> {
  return requestJson<HandoffMutationResponse>(
    `/api/agent/sessions/${encodeURIComponent(sessionId)}/handoff`,
    {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload),
    },
  );
}

// ===== M5 ChangeSet 审查、行级 Diff、子集原子合入与丢弃接口 =====

export async function fetchAgentChangesets(
  sessionId: string,
): Promise<ApiResult<AgentChangesetsListResponse>> {
  return requestJson<AgentChangesetsListResponse>(
    `/api/agent/sessions/${encodeURIComponent(sessionId)}/changesets`,
  );
}

export async function fetchAgentChangesetDiff(
  sessionId: string,
  changesetId: string,
  path: string,
): Promise<ApiResult<AgentChangesetDiffResponse>> {
  const params = new URLSearchParams({ path });
  return requestJson<AgentChangesetDiffResponse>(
    `/api/agent/sessions/${encodeURIComponent(sessionId)}/changesets/${encodeURIComponent(changesetId)}/diff?${params.toString()}`,
  );
}

export async function commitAgentChangeset(
  sessionId: string,
  changesetId: string,
  payload: {
    operator: string;
    expectedRevision: number;
    paths?: string[];
    summary?: string;
  },
): Promise<ApiResult<CommitChangesetResponse>> {
  const body: Record<string, unknown> = {
    operator: payload.operator,
    expectedRevision: payload.expectedRevision,
  };
  if (payload.paths !== undefined) {
    body.paths = payload.paths;
  }
  if (payload.summary !== undefined && payload.summary.trim() !== '') {
    body.summary = payload.summary.trim();
  }
  return requestJson<CommitChangesetResponse>(
    `/api/agent/sessions/${encodeURIComponent(sessionId)}/changesets/${encodeURIComponent(changesetId)}/commit`,
    {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(body),
    },
  );
}

export async function discardAgentChangeset(
  sessionId: string,
  changesetId: string,
  payload: {
    operator: string;
    expectedRevision: number;
    paths?: string[];
  },
): Promise<ApiResult<DiscardChangesetResponse>> {
  const body: Record<string, unknown> = {
    operator: payload.operator,
    expectedRevision: payload.expectedRevision,
  };
  if (payload.paths !== undefined) {
    body.paths = payload.paths;
  }
  return requestJson<DiscardChangesetResponse>(
    `/api/agent/sessions/${encodeURIComponent(sessionId)}/changesets/${encodeURIComponent(changesetId)}/discard`,
    {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(body),
    },
  );
}

export function formatBytes(bytes: number): string {
  if (bytes < 1024) return `${bytes} B`;
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`;
  return `${(bytes / (1024 * 1024)).toFixed(2)} MB`;
}

export function formatDateTime(iso: string): string {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  return d.toLocaleString('zh-CN', {
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
    second: '2-digit',
    hour12: false,
  });
}
