// 与 openspec/changes/m0-walking-skeleton/design.md 严格对齐的跨语言接口类型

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

export type HealthFetchResult =
  | { kind: 'ok'; data: HealthResponse }
  | { kind: 'degraded'; data: HealthResponse }
  | { kind: 'offline'; reason: string };

export type WorkspaceFetchResult =
  | { kind: 'ok'; data: WorkspaceResponse }
  | { kind: 'api_error'; status: number; code: string; message: string }
  | { kind: 'offline'; reason: string };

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

/**
 * 请求 /api/health，严格区分三态：
 * 1. HTTP 200 -> ok（全部绿灯）
 * 2. HTTP 503 且含合法降级 JSON -> degraded（后端在线，但子项异常）
 * 3. 网络不可达 / 代理 502 / 非 JSON 响应 -> offline（后端离线）
 */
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

/**
 * 请求 /api/workspace 获取默认工作空间与预设成员列表。
 */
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
