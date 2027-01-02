import type {
  AgentChangesetSummary,
  AgentEvent,
  AgentHandoffRecord,
  AgentRun,
  AgentSession,
  ChannelInfo,
  ChatMessage,
  OnlineMember,
} from './client';

export type WsConnectionStatus = 'connecting' | 'connected' | 'reconnecting' | 'disconnected';

export interface FileChangedPayload {
  action: 'created' | 'updated' | 'restored' | 'deleted' | 'folder_created';
  path: string;
  version?: number;
  operator: string;
  source?: string;
}

export interface AgentDeltaPayload {
  sessionId: string;
  runId: string;
  step: number;
  channel: 'content' | 'reasoning' | string;
  delta: string;
}

export type RealtimeEvent =
  | {
      type: 'connected';
      seq: number;
      timestamp: string;
      payload: { clientId: string; memberId: string; onlineMembers: OnlineMember[] };
    }
  | {
      type: 'identity.switched';
      seq: number;
      timestamp: string;
      payload: { memberId: string };
    }
  | {
      type: 'presence.updated';
      seq: number;
      timestamp: string;
      payload: { onlineMembers: OnlineMember[] };
    }
  | {
      type: 'channel.created';
      seq: number;
      timestamp: string;
      payload: { channel: ChannelInfo };
    }
  | {
      type: 'message.created';
      seq: number;
      timestamp: string;
      payload: { message: ChatMessage };
    }
  | {
      type: 'file.changed';
      seq: number;
      timestamp: string;
      payload: FileChangedPayload;
    }
  | {
      type: 'agent.session.created';
      seq: number;
      timestamp: string;
      payload: { session: AgentSession };
    }
  | {
      type: 'agent.session.updated';
      seq: number;
      timestamp: string;
      payload: {
        sessionId: string;
        session: AgentSession;
        reason?: 'renamed' | 'archived' | 'restored' | string;
        effectiveOn?: 'immediate' | 'next_run' | string;
        supersededHandoffIds?: string[];
        supersededHandoffRequesters?: string[];
      };
    }
  | {
      type: 'agent.session.deleted';
      seq: number;
      timestamp: string;
      payload: {
        sessionId: string;
        deletedBy: string;
        deletedAt: string;
        revision: number;
        supersededHandoffIds: string[];
        supersededHandoffRequesters: string[];
      };
    }
  | {
      type: 'agent.run.started';
      seq: number;
      timestamp: string;
      payload: { sessionId: string; run: AgentRun; session?: AgentSession };
    }
  | {
      type: 'agent.delta';
      seq: number;
      timestamp: string;
      payload: AgentDeltaPayload;
    }
  | {
      type: 'agent.event';
      seq: number;
      timestamp: string;
      payload: { sessionId: string; runId: string; event: AgentEvent };
    }
  | {
      type: 'agent.run.finished';
      seq: number;
      timestamp: string;
      payload: { sessionId: string; run: AgentRun; session?: AgentSession };
    }
  | {
      type: 'agent.handoff.updated';
      seq: number;
      timestamp: string;
      payload: {
        sessionId: string;
        session: AgentSession;
        handoff: AgentHandoffRecord;
        supersededIds: string[];
        supersededRequesters: string[];
      };
    }
  | {
      type: 'agent.changeset.updated';
      seq: number;
      timestamp: string;
      payload: {
        sessionId: string;
        session: AgentSession;
        pendingChangeset: AgentChangesetSummary | null;
        committedChangeset?: AgentChangesetSummary | null;
        reason:
          | 'draft_updated'
          | 'committed'
          | 'partial_committed'
          | 'item_discarded'
          | 'discarded'
          | string;
      };
    }
  | {
      type: 'error';
      seq: number;
      timestamp: string;
      payload: { code: string; message: string };
    };

export interface WorkspaceWsCallbacks {
  onStatusChange: (status: WsConnectionStatus) => void;
  onEvent: (event: RealtimeEvent) => void;
  onReconnected: () => void;
}

/**
 * 工作空间 WebSocket 客户端：
 * - 支持指数退避自动重连（1s -> 2s -> 4s -> 8s）
 * - 支持在不重连的情况下热切换成员身份（identity.switch）
 * - 区分首次建连与断线重连，便于外层执行消息游标增量补拉与文件树同步
 */
export class WorkspaceWsClient {
  private ws: WebSocket | null = null;
  private memberId: string;
  private callbacks: WorkspaceWsCallbacks;
  private stopped = false;
  private everConnected = false;
  private attempt = 0;
  private reconnectTimer: number | null = null;

  constructor(memberId: string, callbacks: WorkspaceWsCallbacks) {
    this.memberId = memberId;
    this.callbacks = callbacks;
  }

  start(): void {
    this.stopped = false;
    this.connect();
  }

  stop(): void {
    this.stopped = true;
    if (this.reconnectTimer !== null) {
      window.clearTimeout(this.reconnectTimer);
      this.reconnectTimer = null;
    }
    if (this.ws) {
      const sock = this.ws;
      this.ws = null;
      sock.onopen = null;
      sock.onmessage = null;
      sock.onerror = null;
      sock.onclose = null;
      if (sock.readyState === WebSocket.OPEN || sock.readyState === WebSocket.CONNECTING) {
        sock.close(1000, 'client_shutdown');
      }
    }
    this.callbacks.onStatusChange('disconnected');
  }

  switchIdentity(nextMemberId: string): void {
    this.memberId = nextMemberId;
    if (this.ws && this.ws.readyState === WebSocket.OPEN) {
      this.ws.send(
        JSON.stringify({
          type: 'identity.switch',
          payload: { memberId: nextMemberId },
        }),
      );
    }
  }

  private buildUrl(): string {
    const protocol = window.location.protocol === 'https:' ? 'wss:' : 'ws:';
    const params = new URLSearchParams({ memberId: this.memberId });
    return `${protocol}//${window.location.host}/api/ws?${params.toString()}`;
  }

  private connect(): void {
    if (this.stopped) return;
    this.callbacks.onStatusChange(this.everConnected ? 'reconnecting' : 'connecting');

    const sock = new WebSocket(this.buildUrl());
    this.ws = sock;

    sock.onopen = () => {
      if (this.stopped || this.ws !== sock) return;
      const isReconnect = this.everConnected;
      this.everConnected = true;
      this.attempt = 0;
      this.callbacks.onStatusChange('connected');
      if (isReconnect) {
        this.callbacks.onReconnected();
      }
    };

    sock.onmessage = (ev) => {
      if (this.stopped || typeof ev.data !== 'string') return;
      try {
        const parsed = JSON.parse(ev.data) as RealtimeEvent;
        if (parsed && typeof parsed.type === 'string') {
          this.callbacks.onEvent(parsed);
        }
      } catch {
        // 忽略非法 JSON 帧，避免打崩页面
      }
    };

    sock.onerror = () => {
      // onclose 会统一触发重连调度
    };

    sock.onclose = () => {
      if (this.ws === sock) {
        this.ws = null;
      }
      if (this.stopped) return;
      this.callbacks.onStatusChange('reconnecting');
      const delayMs = Math.min(8000, 1000 * Math.pow(2, this.attempt));
      this.attempt = Math.min(this.attempt + 1, 4);
      this.reconnectTimer = window.setTimeout(() => {
        this.reconnectTimer = null;
        this.connect();
      }, delayMs);
    };
  }
}
