import { useEffect, useMemo, useRef, useState, type KeyboardEvent } from 'react';
import {
  formatDateTime,
  type AgentChangesetSummary,
  type AgentEvent,
  type AgentHandoffRecord,
  type AgentRun,
  type AgentSession,
  type BatchConflictItem,
  type ChannelInfo,
  type MemberInfo,
  type OnlineMember,
} from '../api/client';
import { ChangesetReviewPanel } from './ChangesetReviewPanel';
import { MarkdownContent } from './MarkdownContent';

export interface ActiveStreamState {
  runId: string;
  step: number;
  content: string;
  reasoning: string;
}

interface AgentWorkspaceProps {
  session: AgentSession | null;
  runs: AgentRun[];
  events: AgentEvent[];
  handoffs: AgentHandoffRecord[];
  pendingChangeset: AgentChangesetSummary | null;
  changesetHistory: AgentChangesetSummary[];
  loading: boolean;
  starting: boolean;
  canceling: boolean;
  handoffBusy: boolean;
  changesetBusy: boolean;
  sessionActionBusy?: boolean;
  changesetConflicts: BatchConflictItem[];
  changesetDiffRefreshToken: number;
  activeStream: ActiveStreamState | null;
  activeOperator: string;
  members: MemberInfo[];
  onlineMembers: OnlineMember[];
  channels: ChannelInfo[];
  agentProviderLabel: string;
  onStartRun: (sessionId: string, prompt: string) => Promise<boolean>;
  onCancelRun: (runId: string) => Promise<void>;
  onRequestHandoff: (sessionId: string, reason: string) => Promise<boolean>;
  onResolveHandoff: (
    sessionId: string,
    requestId: string,
    action: 'approve' | 'reject' | 'withdraw',
  ) => Promise<boolean>;
  onDirectHandoff: (
    sessionId: string,
    mode: 'transfer' | 'takeover_offline' | 'takeover_owner',
    targetMemberId?: string,
    reason?: string,
  ) => Promise<boolean>;
  onRefreshChangesets: (sessionId: string) => void;
  onClearChangesetConflicts: (sessionId: string) => void;
  onCommitChangeset: (
    sessionId: string,
    changesetId: string,
    expectedRevision: number,
    paths?: string[],
    summary?: string,
  ) => Promise<boolean>;
  onDiscardChangeset: (
    sessionId: string,
    changesetId: string,
    expectedRevision: number,
    paths?: string[],
  ) => Promise<boolean>;
  onCreateSessionClick: () => void;
  onRequestRenameSession: (session: AgentSession) => void;
  onArchiveSession: (session: AgentSession) => void;
  onRestoreSession: (session: AgentSession) => void;
  onRequestDeleteSession: (session: AgentSession) => void;
  onOpenFileLatest: (path: string) => void;
  onOpenChannel: (channelId: string) => void;
}

const TOOL_TITLES: Record<string, string> = {
  list_files: '列举叠加目录',
  read_file: '读取工作区/草稿',
  search_files: '搜索叠加内容',
  list_drafts: '查看待审草稿',
  edit_file: '局部编辑草稿',
  write_file: '写入隔离草稿',
  delete_file: '标记删除草稿',
};

/** 将成员主题色（#RRGGBB）转为带透明度的 rgba，供指令卡片底纹与边框复用 */
function hexToRgba(hex: string | undefined, alpha: number): string {
  const cleaned = (hex || '#60a5fa').replace('#', '').trim();
  const normalized =
    cleaned.length === 3
      ? cleaned
          .split('')
          .map((c) => c + c)
          .join('')
      : cleaned;
  if (!/^[0-9a-fA-F]{6}$/.test(normalized)) {
    return `rgba(96, 165, 250, ${alpha})`;
  }
  const r = parseInt(normalized.slice(0, 2), 16);
  const g = parseInt(normalized.slice(2, 4), 16);
  const b = parseInt(normalized.slice(4, 6), 16);
  return `rgba(${r}, ${g}, ${b}, ${alpha})`;
}

function AgentSparkIcon({ className = 'h-3.5 w-3.5' }: { className?: string }) {
  return (
    <svg viewBox="0 0 16 16" fill="none" aria-hidden="true" className={className}>
      <path
        d="M8 1.75 9.6 6.4 14.25 8 9.6 9.6 8 14.25 6.4 9.6 1.75 8 6.4 6.4 8 1.75Z"
        stroke="currentColor"
        strokeWidth="1.45"
        strokeLinejoin="round"
      />
    </svg>
  );
}

function EyeIcon({ className = 'h-3.5 w-3.5' }: { className?: string }) {
  return (
    <svg viewBox="0 0 16 16" fill="none" aria-hidden="true" className={className}>
      <path
        d="M1.75 8s2.3-4.25 6.25-4.25S14.25 8 14.25 8s-2.3 4.25-6.25 4.25S1.75 8 1.75 8Z"
        stroke="currentColor"
        strokeWidth="1.45"
        strokeLinecap="round"
        strokeLinejoin="round"
      />
      <circle cx="8" cy="8" r="1.8" stroke="currentColor" strokeWidth="1.45" />
    </svg>
  );
}

function HandoffIcon({ className = 'h-3.5 w-3.5' }: { className?: string }) {
  return (
    <svg viewBox="0 0 16 16" fill="none" aria-hidden="true" className={className}>
      <path
        d="M3 5.5h9.5m0 0-2.5-2.5m2.5 2.5L10 8M13 10.5H3.5m0 0L6 8m-2.5 2.5L6 13"
        stroke="currentColor"
        strokeWidth="1.45"
        strokeLinecap="round"
        strokeLinejoin="round"
      />
    </svg>
  );
}

function BoltIcon({ className = 'h-3.5 w-3.5' }: { className?: string }) {
  return (
    <svg viewBox="0 0 16 16" fill="none" aria-hidden="true" className={className}>
      <path
        d="M8.9 1.75 3.5 9h4l-.4 5.25L12.5 7h-4l.4-5.25Z"
        stroke="currentColor"
        strokeWidth="1.45"
        strokeLinejoin="round"
      />
    </svg>
  );
}

function ShieldIcon({ className = 'h-3.5 w-3.5' }: { className?: string }) {
  return (
    <svg viewBox="0 0 16 16" fill="none" aria-hidden="true" className={className}>
      <path
        d="M8 1.75 3 3.75v4.1c0 3.15 2.1 5.4 5 6.4 2.9-1 5-3.25 5-6.4v-4.1L8 1.75Z"
        stroke="currentColor"
        strokeWidth="1.45"
        strokeLinejoin="round"
      />
    </svg>
  );
}

function ToolLinearIcon({ toolName }: { toolName?: string }) {
  switch (toolName) {
    case 'list_files':
      return (
        <svg viewBox="0 0 16 16" fill="none" aria-hidden="true" className="h-3.5 w-3.5 shrink-0 text-amber-300/90">
          <path
            d="M2.25 4.25A1.25 1.25 0 0 1 3.5 3h3l1.3 1.5h4.7a1.25 1.25 0 0 1 1.25 1.25v6a1.25 1.25 0 0 1-1.25 1.25h-9a1.25 1.25 0 0 1-1.25-1.25v-7.5Z"
            stroke="currentColor"
            strokeWidth="1.4"
            strokeLinejoin="round"
          />
        </svg>
      );
    case 'read_file':
      return (
        <svg viewBox="0 0 16 16" fill="none" aria-hidden="true" className="h-3.5 w-3.5 shrink-0 text-sky-300/90">
          <path
            d="M4 2.25h5.25L12.5 5.5v8.25H4V2.25Z"
            stroke="currentColor"
            strokeWidth="1.4"
            strokeLinejoin="round"
          />
          <path d="M6 8.25h4.5M6 10.75h3" stroke="currentColor" strokeWidth="1.4" strokeLinecap="round" />
        </svg>
      );
    case 'search_files':
      return (
        <svg viewBox="0 0 16 16" fill="none" aria-hidden="true" className="h-3.5 w-3.5 shrink-0 text-violet-300/90">
          <circle cx="7.25" cy="7.25" r="4.25" stroke="currentColor" strokeWidth="1.4" />
          <path d="m10.5 10.5 3 3" stroke="currentColor" strokeWidth="1.4" strokeLinecap="round" />
        </svg>
      );
    case 'list_drafts':
      return (
        <svg viewBox="0 0 16 16" fill="none" aria-hidden="true" className="h-3.5 w-3.5 shrink-0 text-cyan-300/90">
          <rect x="2.75" y="2.25" width="10.5" height="11.5" rx="1.5" stroke="currentColor" strokeWidth="1.4" />
          <path
            d="M5.25 5.75h5.5M5.25 8.25h5.5M5.25 10.75h3.5"
            stroke="currentColor"
            strokeWidth="1.4"
            strokeLinecap="round"
          />
        </svg>
      );
    case 'edit_file':
      return (
        <svg viewBox="0 0 16 16" fill="none" aria-hidden="true" className="h-3.5 w-3.5 shrink-0 text-emerald-300/90">
          <path
            d="M3 13h10M10.75 2.75a1.4 1.4 0 0 1 2 2L6.6 10.9 4 11.5l.6-2.6 6.15-6.15Z"
            stroke="currentColor"
            strokeWidth="1.4"
            strokeLinecap="round"
            strokeLinejoin="round"
          />
        </svg>
      );
    case 'write_file':
      return (
        <svg viewBox="0 0 16 16" fill="none" aria-hidden="true" className="h-3.5 w-3.5 shrink-0 text-emerald-300/90">
          <path
            d="M11.25 2.75a1.5 1.5 0 0 1 2.12 2.12L6.25 12 3 13l1-3.25 7.25-7Z"
            stroke="currentColor"
            strokeWidth="1.4"
            strokeLinejoin="round"
          />
        </svg>
      );
    case 'delete_file':
      return (
        <svg viewBox="0 0 16 16" fill="none" aria-hidden="true" className="h-3.5 w-3.5 shrink-0 text-rose-300/90">
          <path
            d="M3 4.5h10M6 4.5V3h4v1.5M5 4.5l.6 8.5h4.8l.6-8.5"
            stroke="currentColor"
            strokeWidth="1.4"
            strokeLinecap="round"
            strokeLinejoin="round"
          />
        </svg>
      );
    default:
      return (
        <svg viewBox="0 0 16 16" fill="none" aria-hidden="true" className="h-3.5 w-3.5 shrink-0 text-[#a7b4c6]">
          <path
            d="M9.5 3.25a3.25 3.25 0 0 0-3.1 4.2l-3.4 3.4 1.9 1.9 3.4-3.4a3.25 3.25 0 0 0 4.2-3.1l-1.9 1.9-1.9-1.9 1.9-1.9Z"
            stroke="currentColor"
            strokeWidth="1.35"
            strokeLinejoin="round"
          />
        </svg>
      );
  }
}

function parseToolArgsPath(argsJson?: string): string | null {
  if (!argsJson) return null;
  try {
    const obj = JSON.parse(argsJson) as Record<string, unknown>;
    if (typeof obj.path === 'string' && obj.path.trim()) {
      return obj.path;
    }
  } catch {
    // 原始参数可能不是合法 JSON，忽略提取
  }
  return null;
}

function parseToolPath(argsJson?: string): string | null {
  if (!argsJson) return null;
  try {
    const obj = JSON.parse(argsJson) as Record<string, unknown>;
    if (typeof obj.path === 'string' && obj.path.trim()) {
      return obj.path.trim();
    }
    if (typeof obj.dir === 'string' && obj.dir.trim()) {
      return obj.dir.trim();
    }
    if (typeof obj.query === 'string' && obj.query.trim()) {
      return `关键词: ${obj.query.trim()}`;
    }
  } catch {
    // 原始参数可能不是合法 JSON，忽略提取
  }
  return null;
}

function runStatusBadge(status: string): { label: string; textCls: string } {
  switch (status) {
    case 'running':
      return { label: '运行中', textCls: 'text-emerald-300' };
    case 'completed':
      return { label: '已完成', textCls: 'text-sky-300' };
    case 'canceled':
      return { label: '已取消', textCls: 'text-amber-200' };
    case 'failed':
      return { label: '执行失败', textCls: 'text-rose-300' };
    default:
      return { label: status || '空闲', textCls: 'text-[#a7b4c6]' };
  }
}

function handoffKindLabel(kind: string): string {
  switch (kind) {
    case 'transfer':
      return '主动移交';
    case 'takeover_offline':
      return '离线接管';
    case 'takeover_owner':
      return '管理员收回';
    default:
      return '审批移交';
  }
}

function handoffStatusLabel(status: string): { text: string; textCls: string } {
  switch (status) {
    case 'applied':
      return { text: '已生效', textCls: 'text-emerald-300/90' };
    case 'scheduled':
      return { text: '待运行结束生效', textCls: 'text-sky-300' };
    case 'pending':
      return { text: '待审批', textCls: 'text-amber-200' };
    case 'rejected':
      return { text: '已拒绝', textCls: 'text-rose-300' };
    case 'withdrawn':
      return { text: '已撤回', textCls: 'text-[#8b9bb0]' };
    case 'superseded':
      return { text: '已失效', textCls: 'text-[#8b9bb0]' };
    default:
      return { text: status, textCls: 'text-[#8b9bb0]' };
  }
}

function toTimestampMs(iso?: string): number {
  if (!iso) return 0;
  const ms = Date.parse(iso);
  return Number.isNaN(ms) ? 0 : ms;
}

type TimelineEntry =
  | { type: 'event'; event: AgentEvent; timeMs: number; order: number }
  | { type: 'handoff'; handoff: AgentHandoffRecord; timeMs: number; order: number };

export function AgentWorkspace({
  session,
  runs,
  events,
  handoffs,
  pendingChangeset,
  changesetHistory,
  loading,
  starting,
  canceling,
  handoffBusy,
  changesetBusy,
  sessionActionBusy = false,
  changesetConflicts,
  changesetDiffRefreshToken,
  activeStream,
  activeOperator,
  members,
  onlineMembers,
  channels,
  agentProviderLabel,
  onStartRun,
  onCancelRun,
  onRequestHandoff,
  onResolveHandoff,
  onDirectHandoff,
  onRefreshChangesets,
  onClearChangesetConflicts,
  onCommitChangeset,
  onDiscardChangeset,
  onCreateSessionClick,
  onRequestRenameSession,
  onArchiveSession,
  onRestoreSession,
  onRequestDeleteSession,
  onOpenFileLatest,
  onOpenChannel,
}: AgentWorkspaceProps) {
  const [promptBySession, setPromptBySession] = useState<Record<string, string>>({});
  const [viewMode, setViewMode] = useState<'timeline' | 'changeset'>('timeline');
  const [focusDiffPath, setFocusDiffPath] = useState<string | null>(null);
  const [focusDiffSeq, setFocusDiffSeq] = useState(0);
  const [expandedTools, setExpandedTools] = useState<Record<string, boolean>>({});
  const [expandedReasonings, setExpandedReasonings] = useState<Record<number, boolean>>({});
  const [expandedCompactions, setExpandedCompactions] = useState<Record<number, boolean>>({});
  const [showTransferBox, setShowTransferBox] = useState(false);
  const [transferTarget, setTransferTarget] = useState('');
  const [transferReason, setTransferReason] = useState('');
  const [showRequestBox, setShowRequestBox] = useState(false);
  const [requestReason, setRequestReason] = useState('');
  const [confirmTakeoverMode, setConfirmTakeoverMode] = useState<
    'takeover_offline' | 'takeover_owner' | null
  >(null);
  const [showHandoffHistory, setShowHandoffHistory] = useState(false);
  const [showMobileMeta, setShowMobileMeta] = useState(false);
  const bottomRef = useRef<HTMLDivElement | null>(null);

  const prompt = session ? (promptBySession[session.id] ?? '') : '';
  const setPrompt = (value: string) => {
    if (!session) return;
    const sid = session.id;
    setPromptBySession((prev) => ({ ...prev, [sid]: value }));
  };

  const findMember = (id: string) => members.find((m) => m.id === id);
  const linkedChannel = useMemo(
    () => (session?.channelId ? channels.find((c) => c.id === session.channelId) ?? null : null),
    [channels, session?.channelId],
  );

  // 找出当前运行中或最近一次的 Run；普通任务状态优先参考 maxSteps > 0 的真实任务 Run
  const latestRun = useMemo(() => {
    if (runs.length === 0) return null;
    const running = runs.find((r) => r.status === 'running');
    if (running) return running;
    return runs[runs.length - 1];
  }, [runs]);

  const latestTaskRun = useMemo(() => {
    for (let i = runs.length - 1; i >= 0; i -= 1) {
      if (runs[i].maxSteps > 0) return runs[i];
    }
    return latestRun;
  }, [runs, latestRun]);

  const runningRun = useMemo(
    () => runs.find((r) => r.status === 'running') ?? null,
    [runs],
  );

  const isRunning = session?.status === 'running' || runningRun !== null;
  const isCompactingRunning = isRunning && runningRun?.maxSteps === 0;
  const isArchived = Boolean(session?.archivedAt);
  const isController = session ? session.controllerId === activeOperator : false;
  const canWrite = isController && !isArchived;

  const pendingHandoffs = useMemo(
    () => handoffs.filter((h) => h.status === 'pending'),
    [handoffs],
  );
  const scheduledHandoff = useMemo(
    () => handoffs.find((h) => h.status === 'scheduled') ?? null,
    [handoffs],
  );
  const myPendingHandoff = useMemo(
    () => pendingHandoffs.find((h) => h.requestedBy === activeOperator) ?? null,
    [pendingHandoffs, activeOperator],
  );
  const resolvedHandoffs = useMemo(
    () => handoffs.filter((h) => h.status !== 'pending' && h.status !== 'scheduled'),
    [handoffs],
  );
  const appliedHandoffs = useMemo(
    () => handoffs.filter((h) => h.status === 'applied'),
    [handoffs],
  );
  const otherMembers = useMemo(
    () => (session ? members.filter((m) => m.id !== session.controllerId) : []),
    [members, session],
  );
  const controllerIsOnline = useMemo(
    () =>
      session
        ? onlineMembers.some((om) => om.memberId === session.controllerId && om.connections > 0)
        : false,
    [onlineMembers, session],
  );
  const currentUserIsOwner = useMemo(
    () => members.find((m) => m.id === activeOperator)?.role === 'owner',
    [members, activeOperator],
  );

  // 切换会话、控制权变化或归档状态变化时收起临时交互面板
  useEffect(() => {
    setShowTransferBox(false);
    setShowRequestBox(false);
    setConfirmTakeoverMode(null);
    setTransferReason('');
    setRequestReason('');
  }, [session?.id, session?.controllerId, activeOperator, isArchived]);

  useEffect(() => {
    setViewMode('timeline');
    setFocusDiffPath(null);
    setShowMobileMeta(false);
  }, [session?.id]);

  const pendingChangeCount = pendingChangeset?.items.length ?? session?.pendingChangeCount ?? 0;
  const canManageLifecycle = Boolean(session) && (isController || currentUserIsOwner);
  const canManageChangeset = (isController || currentUserIsOwner) && !isArchived;

  // 把 tool_call 与对应 tool_result 按 (runId, step, toolCallId) 唯一配对，避免跨 Run 编号碰撞
  const makeToolPairKey = (ev: AgentEvent) => `${ev.runId}:${ev.step}:${ev.toolCallId ?? ''}`;

  const toolResultByCallId = useMemo(() => {
    const map = new Map<string, AgentEvent>();
    for (const ev of events) {
      if (ev.kind === 'tool_result' && ev.toolCallId) {
        map.set(makeToolPairKey(ev), ev);
      }
    }
    return map;
  }, [events]);

  const pairedCallIds = useMemo(() => {
    const set = new Set<string>();
    for (const ev of events) {
      if (ev.kind === 'tool_call' && ev.toolCallId) {
        set.add(makeToolPairKey(ev));
      }
    }
    return set;
  }, [events]);

  // 按 Run 原子块 + 实际归属排布已生效的控制权交接分界线：
  // 1. 同一 runId 的所有事件作为不可拆断的原子块（绝不把交接线插进单轮 Run 的指令与回复中间）；
  // 2. 带 scheduledRunId 的预约软交接固定排在对应 Run 块之后；
  // 3. 无 scheduledRunId 的交接若与 Run 同秒，fromMemberId 发起的 Run 排在交接之前，toMemberId 发起的 Run 排在交接之后。
  const timelineEntries = useMemo<TimelineEntry[]>(() => {
    const runById = new Map<string, AgentRun>();
    for (const r of runs) {
      runById.set(r.id, r);
    }

    interface RunBlock {
      runId: string;
      events: AgentEvent[];
      actorId: string;
      startMs: number;
      endMs: number;
    }

    const blocks: RunBlock[] = [];
    const blockByRunId = new Map<string, RunBlock>();

    for (const ev of events) {
      if (ev.kind === 'tool_result' && ev.toolCallId && pairedCallIds.has(makeToolPairKey(ev))) {
        continue;
      }
      const evMs = toTimestampMs(ev.createdAt);
      const existing = ev.runId ? blockByRunId.get(ev.runId) : undefined;
      if (existing) {
        existing.events.push(ev);
        if (ev.kind === 'user_message' && !existing.actorId) {
          existing.actorId = ev.actorId;
        }
        if (evMs > 0) {
          if (existing.startMs === 0 || evMs < existing.startMs) existing.startMs = evMs;
          if (evMs > existing.endMs) existing.endMs = evMs;
        }
      } else {
        const runMeta = ev.runId ? runById.get(ev.runId) : undefined;
        const runStartMs = toTimestampMs(runMeta?.startedAt);
        const runEndMs = toTimestampMs(runMeta?.finishedAt);
        const startMs =
          runStartMs > 0 && evMs > 0 ? Math.min(runStartMs, evMs) : runStartMs || evMs;
        const endMs = Math.max(runEndMs, evMs, startMs);
        const block: RunBlock = {
          runId: ev.runId,
          events: [ev],
          actorId:
            runMeta?.triggeredBy || (ev.kind === 'user_message' ? ev.actorId : '') || ev.actorId,
          startMs,
          endMs,
        };
        blocks.push(block);
        if (ev.runId) {
          blockByRunId.set(ev.runId, block);
        }
      }
    }

    const sortedHandoffs = appliedHandoffs
      .map((h, idx) => ({
        handoff: h,
        timeMs: toTimestampMs(h.appliedAt || h.resolvedAt || h.createdAt),
        order: idx,
      }))
      .sort((a, b) => (a.timeMs !== b.timeMs ? a.timeMs - b.timeMs : a.order - b.order));

    const handoffsBySlot = new Map<number, Array<{ handoff: AgentHandoffRecord; timeMs: number }>>();
    let prevSlot = 0;

    for (const item of sortedHandoffs) {
      const h = item.handoff;
      const t = item.timeMs;
      let slot = blocks.length;
      let matchedScheduled = false;

      if (h.scheduledRunId) {
        const targetIdx = blocks.findIndex((b) => b.runId === h.scheduledRunId);
        if (targetIdx >= 0) {
          slot = targetIdx + 1;
          matchedScheduled = true;
        }
      }

      if (!matchedScheduled) {
        slot = 0;
        for (let i = 0; i < blocks.length; i += 1) {
          const b = blocks[i];
          if (b.endMs < t) {
            slot = i + 1;
            continue;
          }
          if (b.startMs > t) {
            break;
          }
          // 同秒或时间区间覆盖交接时刻：按实际发起归属判定因果先后
          if (b.actorId === h.fromMemberId) {
            slot = i + 1;
            continue;
          }
          if (b.actorId === h.toMemberId) {
            break;
          }
          if (b.endMs <= t) {
            slot = i + 1;
            continue;
          }
          break;
        }
      }

      // 保持已按时间排好序的多次交接单调不倒序
      if (slot < prevSlot) {
        slot = prevSlot;
      }
      prevSlot = slot;

      const list = handoffsBySlot.get(slot) ?? [];
      list.push({ handoff: h, timeMs: t });
      handoffsBySlot.set(slot, list);
    }

    const entries: TimelineEntry[] = [];
    let seq = 0;
    const appendSlotHandoffs = (slotIdx: number) => {
      const list = handoffsBySlot.get(slotIdx);
      if (!list) return;
      for (const item of list) {
        entries.push({
          type: 'handoff',
          handoff: item.handoff,
          timeMs: item.timeMs,
          order: seq++,
        });
      }
    };

    for (let i = 0; i < blocks.length; i += 1) {
      appendSlotHandoffs(i);
      for (const ev of blocks[i].events) {
        entries.push({
          type: 'event',
          event: ev,
          timeMs: toTimestampMs(ev.createdAt),
          order: seq++,
        });
      }
    }
    appendSlotHandoffs(blocks.length);

    return entries;
  }, [events, runs, pairedCallIds, appliedHandoffs]);

  useEffect(() => {
    bottomRef.current?.scrollIntoView({ behavior: 'smooth', block: 'end' });
  }, [events.length, activeStream?.content, activeStream?.reasoning, session?.id]);

  const handleSubmit = async () => {
    if (!session || !isController || isRunning || starting) return;
    const targetSessionId = session.id;
    const submittedRaw = promptBySession[targetSessionId] ?? '';
    const trimmed = submittedRaw.trim();
    if (!trimmed) return;
    const ok = await onStartRun(targetSessionId, trimmed);
    if (ok) {
      setPromptBySession((prev) =>
        prev[targetSessionId] === submittedRaw ? { ...prev, [targetSessionId]: '' } : prev,
      );
    }
  };

  const handleKeyDown = (e: KeyboardEvent<HTMLTextAreaElement>) => {
    if (e.key === 'Enter' && !e.shiftKey) {
      e.preventDefault();
      void handleSubmit();
    }
  };

  if (!session) {
    return (
      <div className="flex flex-1 flex-col items-center justify-center p-8 text-center">
        <div className="max-w-md rounded-2xl border border-dashed border-white/12 bg-[#161c24]/70 p-7">
          <div className="mx-auto flex h-10 w-10 items-center justify-center rounded-xl bg-violet-500/20 text-violet-200">
            <AgentSparkIcon className="h-5 w-5" />
          </div>
          <h2 className="mt-3 text-base font-bold text-[#eef2f6]">Co-Do 共享 Agent 会话</h2>
          <p className="mt-2 text-xs leading-relaxed text-[#9aa7b8]">
            在工作空间里发起一个持久化 Agent 会话：Agent 只能使用策略 1 白名单文件工具读/搜/写共享文件（自动留版本快照），所有在线队友均可毫秒级实时围观。
          </p>
          <button
            type="button"
            data-testid="empty-create-agent-session"
            onClick={onCreateSessionClick}
            className="mt-4 rounded-lg bg-emerald-400 px-4 py-2 text-xs font-bold text-[#052318] transition hover:brightness-110"
          >
            + 创建第一个 Agent 会话
          </button>
        </div>
      </div>
    );
  }

  const controller = findMember(session.controllerId);
  const creator = findMember(session.creatorId);
  const currentUser = findMember(activeOperator);
  const statusInfo = isCompactingRunning
    ? { label: '整理上下文中', textCls: 'text-sky-300' }
    : runStatusBadge(isRunning ? 'running' : latestTaskRun?.status ?? 'idle');

  return (
    <div className="flex min-h-0 flex-1 flex-col overflow-hidden" data-testid="agent-workspace">
      {/* 顶部会话状态头栏（移动端默认精简两行，次级元数据折叠进详情） */}
      <div className="border-b border-white/10 bg-[#11161d] px-4 py-2.5 sm:px-6 sm:py-3">
        <div className="flex flex-wrap items-center justify-between gap-2 sm:gap-3">
          <div className="min-w-0 flex-1">
            <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
              <span className="flex h-6 w-6 shrink-0 items-center justify-center rounded-md bg-violet-500/20 text-violet-200">
                <AgentSparkIcon className="h-3.5 w-3.5" />
              </span>
              <h1
                data-testid="active-agent-session-title"
                title={session.title}
                className="truncate text-sm font-bold text-[#eef2f6]"
              >
                {session.title}
              </h1>
              {isArchived && (
                <span
                  data-testid="agent-session-archived-badge"
                  className="inline-flex items-center rounded-md border border-amber-400/35 bg-amber-500/15 px-1.5 py-0.5 text-[11px] font-semibold text-amber-200"
                >
                  已归档 · 只读
                </span>
              )}
              <span
                data-testid="agent-session-status-badge"
                className={`inline-flex items-center gap-1.5 text-xs font-medium ${statusInfo.textCls}`}
              >
                {isRunning && (
                  <span className="h-1.5 w-1.5 animate-pulse rounded-full bg-emerald-300" />
                )}
                {statusInfo.label}
                {isRunning && !isCompactingRunning && latestRun && latestRun.stepCount > 0 && latestRun.maxSteps > 0
                  ? ` · 第 ${latestRun.stepCount}/${latestRun.maxSteps} 步`
                  : ''}
              </span>
              <span className="hidden font-mono text-[11px] text-[#8b9bb0] sm:inline">
                {session.provider === 'deepseek' ? 'DeepSeek' : '演示 Mock'} ·{' '}
                {session.model || agentProviderLabel}
              </span>
            </div>

            {/* 桌面端直接显示完整元信息；移动端通过详情按钮按需展开 */}
            <div className="mt-1 hidden flex-wrap items-center gap-x-3 gap-y-1 text-xs text-[#8b9bb0] sm:flex">
              <span data-testid="agent-controller-label" className="inline-flex items-center gap-1.5">
                <span>当前控制者：</span>
                <span
                  className="inline-block h-2 w-2 rounded-full"
                  style={{ backgroundColor: controller?.avatarColor ?? '#34d399' }}
                />
                <strong className="text-[#dce3ec]">
                  {controller?.name ?? session.controllerId}
                </strong>
              </span>
              <span>创建者：{creator?.name ?? session.creatorId}</span>
              {linkedChannel && (
                <button
                  type="button"
                  data-testid="agent-linked-channel-btn"
                  onClick={() => onOpenChannel(linkedChannel.id)}
                  className="text-sky-300 hover:underline"
                >
                  关联频道 #{linkedChannel.name}
                </button>
              )}
            </div>
          </div>

          {/* 移动端元数据折叠触发器 */}
          <button
            type="button"
            onClick={() => setShowMobileMeta((v) => !v)}
            aria-expanded={showMobileMeta}
            className="shrink-0 rounded-md border border-white/12 bg-[#161c24] px-2 py-1 text-[11px] font-medium text-[#a7b4c6] sm:hidden"
          >
            {showMobileMeta ? '收起详情 ▴' : '详情 ▾'}
          </button>

          {/* 右侧主切换与操作组 */}
          <div className="flex w-full flex-wrap items-center justify-between gap-2 sm:w-auto sm:justify-end">
            <div className="flex items-center rounded-lg border border-white/10 bg-[#161c24] p-0.5 text-xs">
              <button
                type="button"
                data-testid="agent-view-tab-timeline"
                onClick={() => {
                  setFocusDiffPath(null);
                  setViewMode('timeline');
                }}
                className={`rounded-md px-2.5 py-1 font-semibold transition ${
                  viewMode === 'timeline'
                    ? 'bg-violet-500/25 text-violet-100'
                    : 'text-[#a7b4c6] hover:text-white'
                }`}
              >
                对话轨迹
              </button>
              <button
                type="button"
                data-testid="agent-view-tab-changeset"
                onClick={() => {
                  setFocusDiffPath(null);
                  setViewMode('changeset');
                }}
                className={`flex items-center gap-1 rounded-md px-2.5 py-1 font-semibold transition ${
                  viewMode === 'changeset'
                    ? 'bg-emerald-500/22 text-emerald-200'
                    : 'text-[#a7b4c6] hover:text-white'
                }`}
              >
                <span>变更审查</span>
                {pendingChangeCount > 0 ? (
                  <span
                    data-testid="agent-tab-pending-count"
                    className="rounded-full bg-emerald-400 px-1.5 py-0.2 font-mono text-[11px] font-bold text-[#052318]"
                  >
                    {pendingChangeCount}
                  </span>
                ) : changesetHistory.length > 0 ? (
                  <span className="font-mono text-[11px] text-[#8b9bb0]">
                    ({changesetHistory.length})
                  </span>
                ) : null}
              </button>
            </div>

            <div className="flex flex-wrap items-center gap-1.5">
              {canWrite && !scheduledHandoff && otherMembers.length > 0 && (
                <button
                  type="button"
                  data-testid="btn-open-transfer"
                  disabled={handoffBusy}
                  onClick={() => {
                    setShowTransferBox((v) => !v);
                    if (!transferTarget || transferTarget === session.controllerId) {
                      setTransferTarget(otherMembers[0].id);
                    }
                  }}
                  className="inline-flex items-center gap-1.5 rounded-lg border border-amber-400/35 bg-amber-500/12 px-2.5 py-1 text-xs font-semibold text-amber-200 transition hover:bg-amber-500/20 disabled:opacity-50"
                >
                  <HandoffIcon className="h-3.5 w-3.5" />
                  <span>移交</span>
                </button>
              )}

              {canManageLifecycle && (
                <div
                  data-testid="agent-session-lifecycle-actions"
                  className="flex items-center gap-1"
                >
                  {!isArchived ? (
                    <>
                      <button
                        type="button"
                        data-testid="btn-rename-session"
                        disabled={sessionActionBusy}
                        onClick={() => onRequestRenameSession(session)}
                        className="rounded-lg border border-white/12 bg-[#161c24] px-2 py-1 text-xs font-medium text-[#c9d4e3] transition hover:border-violet-400/40 hover:text-white disabled:opacity-50"
                      >
                        重命名
                      </button>
                      <button
                        type="button"
                        data-testid="btn-archive-session"
                        disabled={sessionActionBusy}
                        onClick={() => onArchiveSession(session)}
                        className="rounded-lg border border-amber-400/28 bg-amber-500/10 px-2 py-1 text-xs font-medium text-amber-200 transition hover:bg-amber-500/20 disabled:opacity-50"
                      >
                        归档
                      </button>
                    </>
                  ) : (
                    <button
                      type="button"
                      data-testid="btn-restore-session"
                      disabled={sessionActionBusy}
                      onClick={() => onRestoreSession(session)}
                      className="rounded-lg border border-emerald-400/35 bg-emerald-500/15 px-2.5 py-1 text-xs font-semibold text-emerald-200 transition hover:bg-emerald-500/25 disabled:opacity-50"
                    >
                      恢复会话
                    </button>
                  )}
                  <button
                    type="button"
                    data-testid="btn-delete-session"
                    disabled={sessionActionBusy}
                    onClick={() => onRequestDeleteSession(session)}
                    className="rounded-lg border border-rose-400/28 bg-rose-500/10 px-2 py-1 text-xs font-medium text-rose-200 transition hover:bg-rose-500/20 disabled:opacity-50"
                  >
                    删除
                  </button>
                </div>
              )}

              {resolvedHandoffs.length > 0 && (
                <button
                  type="button"
                  data-testid="agent-handoff-history-toggle"
                  onClick={() => setShowHandoffHistory((v) => !v)}
                  className="hidden rounded-lg px-2 py-1 text-xs text-[#a7b4c6] transition hover:bg-white/8 hover:text-white sm:inline-flex sm:items-center sm:gap-1"
                >
                  <span>交接 ({resolvedHandoffs.length})</span>
                  <span aria-hidden="true">{showHandoffHistory ? '▾' : '▸'}</span>
                </button>
              )}

              {/* 在线人数与头像锁定不可拆行，彻底避免手机端孤立头像换行 */}
              <div className="inline-flex shrink-0 items-center gap-1.5 whitespace-nowrap">
                <span className="text-xs text-[#8b9bb0]">在线 {onlineMembers.length}</span>
                <div className="flex -space-x-1.5">
                  {onlineMembers.map((om) => {
                    const m = findMember(om.memberId);
                    return (
                      <span
                        key={om.memberId}
                        title={`${m?.name ?? om.memberId}（${om.connections} 个窗口在线）`}
                        className="flex h-6 w-6 items-center justify-center rounded-full border-2 border-[#11161d] text-[11px] font-bold text-[#090d12]"
                        style={{ backgroundColor: m?.avatarColor ?? '#34d399' }}
                      >
                        {(m?.name ?? om.memberId).slice(0, 1)}
                      </span>
                    );
                  })}
                </div>
              </div>
            </div>
          </div>
        </div>

        {/* 移动端按需展开的次级会话元数据 */}
        {showMobileMeta && (
          <div className="mt-2.5 flex flex-wrap items-center gap-x-3 gap-y-1.5 border-t border-white/8 pt-2 text-xs text-[#8b9bb0] sm:hidden">
            <span className="inline-flex items-center gap-1.5">
              <span>控制者：</span>
              <span
                className="inline-block h-2 w-2 rounded-full"
                style={{ backgroundColor: controller?.avatarColor ?? '#34d399' }}
              />
              <strong className="text-[#dce3ec]">{controller?.name ?? session.controllerId}</strong>
            </span>
            <span>创建者：{creator?.name ?? session.creatorId}</span>
            <span className="font-mono text-[11px]">
              {session.provider === 'deepseek' ? 'DeepSeek' : 'Mock'} ·{' '}
              {session.model || agentProviderLabel}
            </span>
            {linkedChannel && (
              <button
                type="button"
                onClick={() => onOpenChannel(linkedChannel.id)}
                className="text-sky-300 hover:underline"
              >
                #{linkedChannel.name}
              </button>
            )}
            {resolvedHandoffs.length > 0 && (
              <button
                type="button"
                onClick={() => setShowHandoffHistory((v) => !v)}
                className="text-[#c9d4e3] underline decoration-white/25 underline-offset-2"
              >
                {showHandoffHistory
                  ? '收起交接记录'
                  : `查看交接记录 (${resolvedHandoffs.length})`}
              </button>
            )}
          </div>
        )}
      </div>

      {/* 已归档只读横幅 */}
      {isArchived && (
        <div
          data-testid="agent-archived-banner"
          className="flex flex-wrap items-center justify-between gap-2 border-b border-amber-400/30 bg-amber-500/10 px-4 py-2.5 text-xs text-amber-100 sm:px-6"
        >
          <div className="min-w-0 flex-1">
            <strong className="text-amber-200">已归档（只读）</strong>
            <span className="ml-2 text-[#dce3ec]">
              可继续浏览历史对话轨迹、交接记录与已合入变更 Diff；禁止发送任务、压缩、换模型、接管移交及修改标题。
            </span>
            {session.archivedAt && (
              <span className="ml-2 font-mono text-[11px] text-amber-200/80">
                归档于 {formatDateTime(session.archivedAt)}
              </span>
            )}
          </div>
          {canManageLifecycle && (
            <div className="flex shrink-0 items-center gap-1.5">
              <button
                type="button"
                data-testid="btn-banner-restore-session"
                disabled={sessionActionBusy}
                onClick={() => onRestoreSession(session)}
                className="rounded-md bg-emerald-400 px-2.5 py-1 text-xs font-bold text-[#052318] transition hover:brightness-110 disabled:opacity-50"
              >
                恢复为活跃
              </button>
            </div>
          )}
        </div>
      )}

      {/* 主动移交下拉面板（当前控制者） */}
      {canWrite && showTransferBox && !scheduledHandoff && otherMembers.length > 0 && (
        <div
          data-testid="agent-transfer-panel"
          className="flex flex-wrap items-center gap-2 border-b border-amber-400/25 bg-[#1b1710] px-4 py-2.5 text-xs sm:px-6"
        >
          <span className="font-semibold text-amber-200">移交给：</span>
          <select
            data-testid="transfer-target-select"
            value={transferTarget || otherMembers[0].id}
            onChange={(e) => setTransferTarget(e.target.value)}
            className="rounded-md border border-white/15 bg-[#0d1117] px-2 py-1 text-xs text-white outline-none focus:border-amber-400/60"
          >
            {otherMembers.map((m) => (
              <option key={m.id} value={m.id}>
                {m.name}
              </option>
            ))}
          </select>
          <input
            type="text"
            data-testid="transfer-reason-input"
            value={transferReason}
            onChange={(e) => setTransferReason(e.target.value)}
            maxLength={200}
            placeholder="可选交接说明（如：实验原理已写完，麻烦补结论）"
            className="min-w-[200px] flex-1 rounded-md border border-white/12 bg-[#0d1117] px-2.5 py-1 text-base text-[#eef2f6] outline-none placeholder:text-[#8b9bb0] focus:border-amber-400/60 sm:text-xs"
          />
          <button
            type="button"
            data-testid="btn-confirm-transfer"
            disabled={handoffBusy}
            onClick={async () => {
              const target = transferTarget || otherMembers[0].id;
              const ok = await onDirectHandoff(session.id, 'transfer', target, transferReason.trim());
              if (ok) {
                setShowTransferBox(false);
                setTransferReason('');
              }
            }}
            className="rounded-md bg-amber-400 px-3 py-1 text-xs font-bold text-[#1f1302] transition hover:brightness-110 disabled:opacity-50"
          >
            {isRunning ? '预约运行后移交' : '确认立即移交'}
          </button>
          <button
            type="button"
            onClick={() => setShowTransferBox(false)}
            className="rounded-md px-2 py-1 text-xs text-[#a7b4c6] hover:bg-white/10"
          >
            取消
          </button>
        </div>
      )}

      {/* 已预约待生效横幅（2A 软交接） */}
      {scheduledHandoff && (
        <div
          data-testid="agent-handoff-scheduled-banner"
          className="flex flex-wrap items-center justify-between gap-2 border-b border-sky-400/30 bg-sky-500/12 px-4 py-2.5 text-xs text-sky-100 sm:px-6"
        >
          <span>
            已批准将控制权由{' '}
            <strong>
              {findMember(scheduledHandoff.fromMemberId)?.name ?? scheduledHandoff.fromMemberId}
            </strong>{' '}
            移交给{' '}
            <strong className="text-emerald-300">
              {findMember(scheduledHandoff.toMemberId)?.name ?? scheduledHandoff.toMemberId}
            </strong>
            （{handoffKindLabel(scheduledHandoff.kind)}）—— 当前任务安全结束后将自动生效
            {scheduledHandoff.toMemberId === activeOperator ? '，届时将自动为你解锁输入栏。' : '。'}
          </span>
        </div>
      )}

      {/* 原控制者待审批列表（支持多人并发申请） */}
      {canWrite && pendingHandoffs.length > 0 && !scheduledHandoff && (
        <div
          data-testid="agent-handoff-approval-bar"
          className="space-y-1.5 border-b border-amber-400/30 bg-amber-500/10 px-4 py-2.5 text-xs sm:px-6"
        >
          <div className="text-xs font-semibold text-amber-200">
            收到 {pendingHandoffs.length} 条会话接管申请（择一同意后其余将自动失效）
          </div>
          {pendingHandoffs.map((req) => {
            const requester = findMember(req.requestedBy);
            return (
              <div
                key={req.id}
                data-testid={`handoff-pending-item-${req.id}`}
                className="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-amber-400/20 bg-[#14120d] px-3 py-2"
              >
                <div className="min-w-0 flex-1">
                  <span className="font-bold text-[#eef2f6]">
                    {requester?.name ?? req.requestedBy}
                  </span>
                  <span className="ml-1.5 text-[#c9d4e3]">申请接管当前会话</span>
                  {req.reason && <span className="ml-2 text-[#a7b4c6]">「{req.reason}」</span>}
                  <span className="ml-2 font-mono text-[11px] text-[#8b9bb0]">
                    {formatDateTime(req.createdAt)}
                  </span>
                </div>
                <div className="flex shrink-0 items-center gap-1.5">
                  <button
                    type="button"
                    data-testid={`btn-approve-handoff-${req.id}`}
                    disabled={handoffBusy}
                    onClick={() => void onResolveHandoff(session.id, req.id, 'approve')}
                    className="rounded-md bg-emerald-400 px-2.5 py-1 text-xs font-bold text-[#052318] transition hover:brightness-110 disabled:opacity-50"
                  >
                    {isRunning ? '同意（运行后生效）' : '同意移交'}
                  </button>
                  <button
                    type="button"
                    data-testid={`btn-reject-handoff-${req.id}`}
                    disabled={handoffBusy}
                    onClick={() => void onResolveHandoff(session.id, req.id, 'reject')}
                    className="rounded-md border border-rose-400/35 bg-rose-500/12 px-2.5 py-1 text-xs font-semibold text-rose-200 transition hover:bg-rose-500/25 disabled:opacity-50"
                  >
                    拒绝
                  </button>
                </div>
              </div>
            );
          })}
        </div>
      )}

      {/* 非控制者只读围观与接管操作栏（已归档时不展示接管按钮） */}
      {!isController && !isArchived && (
        <div
          data-testid="agent-readonly-watch-banner"
          className="space-y-2 border-b border-sky-400/20 bg-sky-500/[0.08] px-4 py-2 text-xs text-sky-100 sm:px-6"
        >
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="flex min-w-0 items-center gap-2">
              <EyeIcon className="h-3.5 w-3.5 shrink-0 text-sky-300" />
              <span className="truncate">
                正在以 <strong className="text-white">{currentUser?.name ?? activeOperator}</strong>{' '}
                围观{' '}
                <strong style={{ color: controller?.avatarColor ?? '#eef2f6' }}>
                  {controller?.name ?? session.controllerId}
                </strong>
                <span className={controllerIsOnline ? 'text-[#9aa7b8]' : 'text-amber-200'}>
                  （{controllerIsOnline ? '在线' : '已离线'}）
                </span>
              </span>
            </div>

            {!scheduledHandoff && (
              <div className="flex flex-wrap items-center gap-2">
                {myPendingHandoff ? (
                  <>
                    <span
                      data-testid="handoff-my-pending-status"
                      className="text-xs font-medium text-amber-200"
                    >
                      已申请接管，等待 {controller?.name ?? session.controllerId} 审批
                    </span>
                    <button
                      type="button"
                      data-testid={`btn-withdraw-handoff-${myPendingHandoff.id}`}
                      disabled={handoffBusy}
                      onClick={() =>
                        void onResolveHandoff(session.id, myPendingHandoff.id, 'withdraw')
                      }
                      className="rounded-md border border-white/15 bg-[#161c24] px-2.5 py-1 text-xs font-medium text-[#c9d4e3] hover:bg-white/10 disabled:opacity-50"
                    >
                      撤回申请
                    </button>
                  </>
                ) : !controllerIsOnline ? (
                  /* 控制者离线时以「立即接管」为主按钮，并保留轻量「申请接管」以兼容离线宽限期 409 场景 */
                  <>
                    <button
                      type="button"
                      data-testid="btn-offline-takeover"
                      disabled={handoffBusy}
                      onClick={() => {
                        setShowRequestBox(false);
                        setConfirmTakeoverMode((m) =>
                          m === 'takeover_offline' ? null : 'takeover_offline',
                        );
                      }}
                      className="inline-flex items-center gap-1.5 rounded-md bg-amber-400 px-3 py-1 text-xs font-bold text-[#1f1302] transition hover:brightness-110 disabled:opacity-50"
                    >
                      <BoltIcon className="h-3.5 w-3.5" />
                      <span>立即接管</span>
                    </button>
                    <button
                      type="button"
                      data-testid="btn-open-request-handoff"
                      disabled={handoffBusy}
                      onClick={() => {
                        setConfirmTakeoverMode(null);
                        setShowRequestBox((v) => !v);
                      }}
                      className="rounded-md px-2 py-1 text-xs font-medium text-sky-300 transition hover:bg-sky-400/12 hover:text-sky-200 disabled:opacity-50"
                    >
                      申请接管
                    </button>
                  </>
                ) : (
                  /* 控制者在线时以「申请接管」为唯一主按钮 */
                  <button
                    type="button"
                    data-testid="btn-open-request-handoff"
                    disabled={handoffBusy}
                    onClick={() => {
                      setConfirmTakeoverMode(null);
                      setShowRequestBox((v) => !v);
                    }}
                    className="rounded-md bg-sky-400 px-3 py-1 text-xs font-bold text-[#061826] transition hover:brightness-110 disabled:opacity-50"
                  >
                    申请接管
                  </button>
                )}

                {currentUserIsOwner && (
                  <button
                    type="button"
                    data-testid="btn-owner-takeover"
                    disabled={handoffBusy}
                    onClick={() => {
                      setShowRequestBox(false);
                      setConfirmTakeoverMode((m) =>
                        m === 'takeover_owner' ? null : 'takeover_owner',
                      );
                    }}
                    className="inline-flex items-center gap-1 rounded-md border border-white/15 bg-transparent px-2.5 py-1 text-xs font-medium text-[#c9d4e3] transition hover:border-rose-400/40 hover:text-rose-200 disabled:opacity-50"
                  >
                    <ShieldIcon className="h-3.5 w-3.5" />
                    <span>管理员收回</span>
                  </button>
                )}
              </div>
            )}
          </div>

          {showRequestBox && !myPendingHandoff && !scheduledHandoff && (
            <div className="flex flex-wrap items-center gap-2 rounded-lg border border-sky-400/25 bg-[#0d1520] p-2">
              <input
                type="text"
                data-testid="handoff-request-reason-input"
                value={requestReason}
                onChange={(e) => setRequestReason(e.target.value)}
                maxLength={200}
                placeholder="可选申请说明（如：我来接着补充实验结论与图表）"
                className="min-w-[200px] flex-1 rounded-md border border-white/12 bg-[#090d12] px-2.5 py-1 text-base text-[#eef2f6] outline-none placeholder:text-[#8b9bb0] focus:border-sky-400/60 sm:text-xs"
              />
              <button
                type="button"
                data-testid="btn-submit-request-handoff"
                disabled={handoffBusy}
                onClick={async () => {
                  const ok = await onRequestHandoff(session.id, requestReason.trim());
                  if (ok) {
                    setShowRequestBox(false);
                    setRequestReason('');
                  }
                }}
                className="rounded-md bg-sky-400 px-3 py-1 text-xs font-bold text-[#061826] transition hover:brightness-110 disabled:opacity-50"
              >
                发送申请
              </button>
              <button
                type="button"
                onClick={() => setShowRequestBox(false)}
                className="rounded-md px-2 py-1 text-xs text-[#a7b4c6] hover:bg-white/10"
              >
                取消
              </button>
            </div>
          )}

          {confirmTakeoverMode && !scheduledHandoff && (
            <div
              data-testid={`confirm-panel-${confirmTakeoverMode}`}
              className="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-amber-400/35 bg-[#1b160d] px-3 py-2 text-xs text-amber-100"
            >
              <span>
                {confirmTakeoverMode === 'takeover_offline'
                  ? `确认直接接管？${controller?.name ?? session.controllerId} 当前离线（若对方刚刷新页面会在短暂宽限期内自动保护）。`
                  : `确认以工作空间管理员身份收回 ${controller?.name ?? session.controllerId} 的会话控制权？`}
              </span>
              <div className="flex items-center gap-1.5">
                <button
                  type="button"
                  data-testid={`btn-confirm-${confirmTakeoverMode}`}
                  disabled={handoffBusy}
                  onClick={async () => {
                    const ok = await onDirectHandoff(session.id, confirmTakeoverMode);
                    if (ok) {
                      setConfirmTakeoverMode(null);
                    }
                  }}
                  className="rounded-md bg-amber-400 px-3 py-1 text-xs font-bold text-[#1f1302] transition hover:brightness-110 disabled:opacity-50"
                >
                  确认接管
                </button>
                <button
                  type="button"
                  onClick={() => setConfirmTakeoverMode(null)}
                  className="rounded-md px-2 py-1 text-xs text-[#a7b4c6] hover:bg-white/10"
                >
                  取消
                </button>
              </div>
            </div>
          )}
        </div>
      )}

      {/* 历史交接审计汇总面板（去重复亮绿胶囊，改为克制语义文字） */}
      {showHandoffHistory && resolvedHandoffs.length > 0 && (
        <div
          data-testid="agent-handoff-history-panel"
          className="max-h-40 space-y-1 overflow-y-auto border-b border-white/10 bg-[#0f141b] px-4 py-2.5 text-xs sm:px-6"
        >
          {resolvedHandoffs.map((h) => {
            const st = handoffStatusLabel(h.status);
            const fromMember = findMember(h.fromMemberId);
            const toMember = findMember(h.toMemberId);
            return (
              <div
                key={h.id}
                data-testid={`handoff-history-item-${h.id}`}
                className="flex flex-wrap items-center justify-between gap-2 rounded-md px-2.5 py-1.5 text-[#d4dde8] hover:bg-white/[0.03]"
              >
                <div className="flex flex-wrap items-center gap-2">
                  <span className={`text-[11px] font-medium ${st.textCls}`}>{st.text}</span>
                  <span className="text-[#8b9bb0]">{handoffKindLabel(h.kind)}</span>
                  <span className="inline-flex items-center gap-1.5">
                    <span style={{ color: fromMember?.avatarColor ?? '#c9d4e3' }}>
                      {fromMember?.name ?? h.fromMemberId}
                    </span>
                    <span className="text-[#8b9bb0]">→</span>
                    <strong style={{ color: toMember?.avatarColor ?? '#eef2f6' }}>
                      {toMember?.name ?? h.toMemberId}
                    </strong>
                  </span>
                  {h.reason && <span className="text-[#a7b4c6]">「{h.reason}」</span>}
                </div>
                <span className="font-mono text-[11px] text-[#8b9bb0]">
                  {formatDateTime(h.appliedAt || h.resolvedAt || h.createdAt)}
                </span>
              </div>
            );
          })}
        </div>
      )}

      {/* 待审变更集快捷横幅（对话轨迹视图下醒目提示） */}
      {viewMode === 'timeline' && pendingChangeset && pendingChangeset.items.length > 0 && (
        <div
          data-testid="agent-pending-changeset-banner"
          className="flex flex-wrap items-center justify-between gap-2 border-b border-emerald-400/30 bg-emerald-500/12 px-4 py-2 text-xs text-emerald-100 sm:px-6"
        >
          <div className="flex flex-wrap items-center gap-2">
            <ShieldIcon className="h-3.5 w-3.5 shrink-0 text-emerald-300" />
            <span>
              本会话有 <strong>{pendingChangeset.items.length}</strong> 项隔离草稿等待审查（主目录尚未改动）：
            </span>
            {pendingChangeset.addedCount > 0 && (
              <span className="font-mono text-[11px] text-emerald-300">
                +{pendingChangeset.addedCount} 新增
              </span>
            )}
            {pendingChangeset.modifiedCount > 0 && (
              <span className="font-mono text-[11px] text-sky-200">
                ~{pendingChangeset.modifiedCount} 修改
              </span>
            )}
            {pendingChangeset.deletedCount > 0 && (
              <span className="font-mono text-[11px] text-rose-300">
                -{pendingChangeset.deletedCount} 删除
              </span>
            )}
            {pendingChangeset.staleCount > 0 && (
              <span className="text-[11px] font-semibold text-amber-200">
                基线过期 {pendingChangeset.staleCount}
              </span>
            )}
          </div>
          <button
            type="button"
            data-testid="btn-open-changeset-review"
            onClick={() => {
              setFocusDiffPath(null);
              setViewMode('changeset');
            }}
            className="rounded-md bg-emerald-400 px-3 py-1 text-xs font-bold text-[#052318] transition hover:brightness-110"
          >
            审查 Diff 并合入 →
          </button>
        </div>
      )}

      {viewMode === 'changeset' ? (
        <ChangesetReviewPanel
          session={session}
          pending={pendingChangeset}
          history={changesetHistory}
          busy={changesetBusy}
          isRunning={isRunning}
          isArchived={isArchived}
          hasScheduledHandoff={Boolean(scheduledHandoff)}
          canManage={canManageChangeset}
          conflicts={changesetConflicts}
          diffRefreshToken={changesetDiffRefreshToken}
          initialSelectedPath={focusDiffPath}
          initialSelectedSeq={focusDiffSeq}
          onClearInitialSelectedPath={() => setFocusDiffPath(null)}
          members={members}
          onRefresh={() => onRefreshChangesets(session.id)}
          onClearConflicts={() => onClearChangesetConflicts(session.id)}
          onCommit={(csId, expectedRev, paths, summary) =>
            onCommitChangeset(session.id, csId, expectedRev, paths, summary)
          }
          onDiscard={(csId, expectedRev, paths) =>
            onDiscardChangeset(session.id, csId, expectedRev, paths)
          }
          onOpenFileLatest={onOpenFileLatest}
        />
      ) : (
        <>
          {/* 执行轨迹时间线（成员专属色指令条 + 内嵌控制权交接分界线 + 实时 Markdown 渲染） */}
          <div
            data-testid="agent-event-timeline"
            className="flex-1 space-y-4 overflow-y-auto px-4 py-4 sm:px-6"
          >
            {loading && timelineEntries.length === 0 ? (
              <div className="py-10 text-center text-xs text-[#8b9bb0]">
                正在加载 Agent 会话轨迹...
              </div>
            ) : timelineEntries.length === 0 && !activeStream ? (
              <div
                data-testid="agent-empty-timeline-card"
                className="mx-auto my-8 max-w-lg rounded-2xl border border-dashed border-white/10 bg-[#161c24]/60 p-6 text-center"
              >
                <div
                  className={`mx-auto flex h-9 w-9 items-center justify-center rounded-xl ${
                    isArchived
                      ? 'bg-amber-500/18 text-amber-200'
                      : 'bg-violet-500/20 text-violet-200'
                  }`}
                >
                  <AgentSparkIcon className="h-4 w-4" />
                </div>
                <div className="mt-2 text-sm font-semibold text-[#eef2f6]">
                  {isArchived ? '该已归档会话暂无对话记录' : '会话已就绪，等待下达任务'}
                </div>
                <p className="mt-1.5 text-xs leading-relaxed text-[#9aa7b8]">
                  {isArchived
                    ? '当前会话处于只读归档状态，不可发送新任务或修改草稿；如需继续对话，请由控制者或管理员先恢复为活跃会话。'
                    : '可以试试让它：「阅读 README.md 并生成 docs/agent-note.md 协作笔记」或「慢速测试」来体验双窗口实时围观与中途停止。'}
                </p>
                {canWrite && (
                  <div className="mt-3 flex flex-wrap justify-center gap-2">
                    <button
                      type="button"
                      onClick={() =>
                        setPrompt(
                          '请做一次多文件变更集草稿审查：新增摘要、更新 README 并清理临时文件',
                        )
                      }
                      className="rounded-lg border border-sky-400/30 bg-sky-500/12 px-2.5 py-1 text-xs text-sky-200 hover:bg-sky-500/22"
                    >
                      试试：多文件草稿审查（A/M/D）
                    </button>
                    <button
                      type="button"
                      onClick={() =>
                        setPrompt('请阅读 README.md 并在 docs/agent-note.md 生成一份小组协作笔记')
                      }
                      className="rounded-lg border border-emerald-400/25 bg-emerald-500/10 px-2.5 py-1 text-xs text-emerald-200 hover:bg-emerald-500/20"
                    >
                      试试：读 README 并生成草稿笔记
                    </button>
                    <button
                      type="button"
                      onClick={() => setPrompt('请帮我列举当前工作空间里的文件并总结项目结构')}
                      className="rounded-lg border border-white/12 bg-[#0d1117] px-2.5 py-1 text-xs text-[#c9d4e3] hover:border-white/25"
                    >
                      试试：总结项目文件结构
                    </button>
                  </div>
                )}
              </div>
            ) : (
              timelineEntries.map((entry, idx) => {
                // ===== 时间线内嵌：控制权移交 / 会话人切换分界线 =====
                if (entry.type === 'handoff') {
                  const h = entry.handoff;
                  const fromMember = findMember(h.fromMemberId);
                  const toMember = findMember(h.toMemberId);
                  const toColor = toMember?.avatarColor ?? '#34d399';
                  const fromColor = fromMember?.avatarColor ?? '#8b9bb0';
                  return (
                    <div
                      key={`handoff-${h.id}`}
                      data-testid={`timeline-handoff-divider-${h.id}`}
                      className="my-2 py-1"
                    >
                      <div className="flex items-center gap-3">
                        <div
                          className="h-px flex-1"
                          style={{
                            background: `linear-gradient(to right, transparent, ${hexToRgba(toColor, 0.35)})`,
                          }}
                        />
                        <div
                          className="inline-flex max-w-full flex-wrap items-center justify-center gap-x-2 gap-y-0.5 rounded-full border px-3 py-1 text-xs"
                          style={{
                            borderColor: hexToRgba(toColor, 0.35),
                            backgroundColor: hexToRgba(toColor, 0.08),
                          }}
                        >
                          <HandoffIcon className="h-3.5 w-3.5 shrink-0 text-[#c9d4e3]" />
                          <span className="inline-flex items-center gap-1.5 font-medium">
                            <span
                              className="inline-block h-2 w-2 rounded-full"
                              style={{ backgroundColor: fromColor }}
                            />
                            <span className="text-[#c9d4e3]">
                              {fromMember?.name ?? h.fromMemberId}
                            </span>
                            <span className="text-[#8b9bb0]">→</span>
                            <span
                              className="inline-block h-2 w-2 rounded-full"
                              style={{ backgroundColor: toColor }}
                            />
                            <strong style={{ color: toColor }}>
                              {toMember?.name ?? h.toMemberId}
                            </strong>
                          </span>
                          <span className="text-[11px] text-[#a7b4c6]">
                            {handoffKindLabel(h.kind)}
                          </span>
                          <span className="font-mono text-[11px] text-[#8b9bb0]">
                            {formatDateTime(h.appliedAt || h.resolvedAt || h.createdAt)}
                          </span>
                        </div>
                        <div
                          className="h-px flex-1"
                          style={{
                            background: `linear-gradient(to left, transparent, ${hexToRgba(toColor, 0.35)})`,
                          }}
                        />
                      </div>
                      {h.reason && (
                        <p className="mt-1 text-center text-[11px] text-[#9aa7b8]">
                          「{h.reason}」
                        </p>
                      )}
                    </div>
                  );
                }

                const ev = entry.event;

                // ===== 成员指令气泡：当前自己靠右，其他队友靠左，均严格绑定成员专属主题色 =====
                if (ev.kind === 'user_message') {
                  const actor = findMember(ev.actorId);
                  const accent = actor?.avatarColor ?? '#60a5fa';
                  const isMine = ev.actorId === activeOperator;
                  const isCurrentCtrl = ev.actorId === session.controllerId;

                  return (
                    <article
                      key={ev.id}
                      data-testid={`agent-event-${ev.id}`}
                      data-actor={ev.actorId}
                      data-side={isMine ? 'right' : 'left'}
                      className={`flex items-start gap-2.5 ${isMine ? 'flex-row-reverse' : ''}`}
                    >
                      <span
                        title={actor?.name ?? ev.actorId}
                        className="mt-0.5 flex h-8 w-8 shrink-0 items-center justify-center rounded-lg text-xs font-bold text-[#090d12]"
                        style={{ backgroundColor: accent }}
                      >
                        {(actor?.name ?? ev.actorId).slice(0, 1)}
                      </span>

                      <div
                        className={`flex min-w-0 max-w-[calc(100%-2.75rem)] flex-col sm:max-w-[min(78%,640px)] ${
                          isMine ? 'items-end' : 'items-start'
                        }`}
                      >
                        <div
                          className={`mb-1 flex flex-wrap items-center gap-x-2 gap-y-0.5 ${
                            isMine ? 'flex-row-reverse' : ''
                          }`}
                        >
                          <span
                            className="text-[13px] font-semibold"
                            style={{ color: accent }}
                          >
                            {actor?.name ?? ev.actorId}
                          </span>
                          {isMine && (
                            <span
                              className="rounded px-1.5 py-0.2 text-[11px] font-semibold"
                              style={{
                                backgroundColor: hexToRgba(accent, 0.2),
                                color: accent,
                              }}
                            >
                              我
                            </span>
                          )}
                          {isCurrentCtrl && !isMine && (
                            <span className="text-[11px] text-[#a7b4c6]">当前控制者</span>
                          )}
                          <span className="font-mono text-[11px] text-[#8b9bb0]">
                            {formatDateTime(ev.createdAt)}
                          </span>
                        </div>

                        <div
                          className={`w-fit max-w-full rounded-2xl px-4 py-2.5 text-left ${
                            isMine ? 'rounded-tr-sm' : 'rounded-tl-sm'
                          }`}
                          style={{
                            backgroundColor: hexToRgba(accent, isMine ? 0.14 : 0.085),
                            boxShadow: `inset 0 0 0 1px ${hexToRgba(accent, isMine ? 0.35 : 0.26)}`,
                          }}
                        >
                          <div className="whitespace-pre-wrap break-words text-[13.5px] leading-[1.65] text-[#f1f5f9]">
                            {ev.content}
                          </div>
                        </div>
                      </div>
                    </article>
                  );
                }

                // ===== 工具调用单行折叠条（桌面单行；移动端上下两行防按钮重叠与路径压零） =====
                if (ev.kind === 'tool_call') {
                  const pairKey = ev.toolCallId ? makeToolPairKey(ev) : '';
                  const result = pairKey ? toolResultByCallId.get(pairKey) : undefined;
                  const toolTitle = TOOL_TITLES[ev.toolName ?? ''] ?? (ev.toolName || '工具调用');
                  const targetHint = parseToolPath(ev.toolArgsJson);
                  const diffTargetPath =
                    ev.toolName === 'write_file' ||
                    ev.toolName === 'edit_file' ||
                    ev.toolName === 'delete_file'
                      ? parseToolArgsPath(ev.toolArgsJson)
                      : null;
                  const cardKey = pairKey || `ev-${ev.id}`;
                  const expanded = Boolean(expandedTools[cardKey]);
                  const isDraftMutateSuccess = Boolean(
                    diffTargetPath && result && result.toolOk,
                  );

                  return (
                    <div
                      key={ev.id}
                      data-testid={`agent-tool-card-${ev.toolName || 'unknown'}`}
                      className="max-w-full sm:max-w-[min(86%,822px)] sm:pl-[42px]"
                    >
                      <div className="rounded-xl border border-white/[0.07] bg-white/[0.03] px-3 py-2 text-xs sm:px-3.5">
                        <div className="flex flex-col gap-2 sm:flex-row sm:items-center sm:justify-between">
                          <button
                            type="button"
                            onClick={() =>
                              setExpandedTools((prev) => ({ ...prev, [cardKey]: !prev[cardKey] }))
                            }
                            className="flex w-full min-w-0 flex-col gap-1 text-left sm:w-auto sm:flex-1 sm:flex-row sm:items-center sm:gap-2"
                          >
                            <span className="flex min-w-0 items-center gap-2 sm:contents">
                              <ToolLinearIcon toolName={ev.toolName} />
                              <span className="shrink-0 whitespace-nowrap font-semibold text-[#eef2f6]">
                                {toolTitle}
                              </span>
                              <span className="min-w-0 truncate font-mono text-[11px] text-[#8b9bb0] sm:shrink-0">
                                {ev.toolName}
                              </span>
                            </span>
                            {targetHint && (
                              <span
                                title={targetHint}
                                className="block max-w-full truncate pl-[22px] font-mono text-[11px] text-sky-300 sm:min-w-0 sm:pl-0"
                              >
                                {targetHint}
                              </span>
                            )}
                            <span className="hidden shrink-0 whitespace-nowrap text-[11px] text-[#8b9bb0] sm:inline">
                              {expanded ? '▾ 收起' : '▸ 详情'}
                            </span>
                          </button>

                          <div className="flex items-center justify-between gap-2 border-t border-white/[0.06] pt-1.5 sm:shrink-0 sm:justify-end sm:gap-2.5 sm:border-t-0 sm:pt-0">
                            <button
                              type="button"
                              onClick={() =>
                                setExpandedTools((prev) => ({ ...prev, [cardKey]: !prev[cardKey] }))
                              }
                              className="inline-flex shrink-0 items-center whitespace-nowrap rounded-md bg-white/[0.05] px-2 py-1 text-[11px] font-medium text-[#b9c6d6] transition hover:bg-white/[0.1] sm:hidden"
                            >
                              {expanded ? '▾ 收起' : '▸ 详情'}
                            </button>

                            <div className="flex min-w-0 items-center gap-2 sm:gap-2.5">
                              {isDraftMutateSuccess && diffTargetPath && (
                                <button
                                  type="button"
                                  data-testid={`agent-view-diff-${diffTargetPath}`}
                                  onClick={() => {
                                    setFocusDiffPath(diffTargetPath);
                                    setFocusDiffSeq((n) => n + 1);
                                    setViewMode('changeset');
                                  }}
                                  className="shrink-0 whitespace-nowrap rounded-md bg-emerald-400/15 px-2.5 py-1 text-xs font-medium text-emerald-300 transition hover:bg-emerald-400/25 sm:py-0.5"
                                >
                                  查看变更 Diff
                                </button>
                              )}
                              {!result ? (
                                <span className="inline-flex shrink-0 items-center gap-1.5 whitespace-nowrap text-[11px] font-medium text-amber-200">
                                  <span className="h-1.5 w-1.5 animate-pulse rounded-full bg-amber-300" />
                                  执行中
                                </span>
                              ) : result.toolOk ? (
                                <span className="shrink-0 whitespace-nowrap text-[11px] font-medium text-emerald-300">
                                  ✓ 成功
                                </span>
                              ) : (
                                <span className="shrink-0 whitespace-nowrap text-[11px] font-medium text-rose-300">
                                  ✕ 已拦截/失败
                                </span>
                              )}
                            </div>
                          </div>
                        </div>

                        {expanded && (
                          <div className="mt-2.5 space-y-2 border-t border-white/8 pt-2">
                            <div>
                              <div className="text-[11px] font-semibold text-[#8b9bb0]">调用参数</div>
                              <pre className="mt-1 max-h-36 overflow-auto rounded-lg bg-[#090d12] p-2.5 font-mono text-[11px] text-[#c9d4e3]">
                                {ev.toolArgsJson || '{}'}
                              </pre>
                            </div>
                            {result && (
                              <div>
                                <div className="text-[11px] font-semibold text-[#8b9bb0]">
                                  工具返回观测
                                </div>
                                <pre className="mt-1 max-h-56 overflow-auto whitespace-pre-wrap break-words rounded-lg bg-[#090d12] p-2.5 font-mono text-[11px] text-[#c9d4e3]">
                                  {result.content}
                                </pre>
                              </div>
                            )}
                          </div>
                        )}
                      </div>
                    </div>
                  );
                }

                // ===== Agent 回复：独立身份靠左微信气泡 + 同轮续步对齐编组 + GFM Markdown 渲染 =====
                if (ev.kind === 'assistant_message') {
                  const hasReasoning = Boolean(ev.reasoning && ev.reasoning.trim());
                  const reasoningOpen = Boolean(expandedReasonings[ev.id]);
                  const prevEntry = idx > 0 ? timelineEntries[idx - 1] : null;
                  const isContinuationInSameRun =
                    prevEntry?.type === 'event' &&
                    prevEntry.event.runId === ev.runId &&
                    (prevEntry.event.kind === 'assistant_message' ||
                      prevEntry.event.kind === 'tool_call');

                  return (
                    <article
                      key={ev.id}
                      data-testid={`agent-assistant-event-${ev.id}`}
                      data-side="left"
                      className="flex items-start gap-2.5"
                    >
                      {isContinuationInSameRun ? (
                        <div className="hidden w-8 shrink-0 sm:block" aria-hidden="true" />
                      ) : (
                        <span
                          title="Co-Do Agent"
                          className="mt-0.5 flex h-8 w-8 shrink-0 items-center justify-center rounded-lg bg-violet-500/20 text-violet-200 ring-1 ring-violet-400/35"
                        >
                          <AgentSparkIcon className="h-4 w-4" />
                        </span>
                      )}

                      <div className="min-w-0 max-w-[calc(100%-2.75rem)] flex-1 sm:max-w-[min(84%,780px)]">
                        <div className="mb-1 flex flex-wrap items-center justify-between gap-2">
                          <div className="flex flex-wrap items-center gap-2">
                            {!isContinuationInSameRun && (
                              <span className="text-[13px] font-semibold text-violet-200">
                                Co-Do Agent
                              </span>
                            )}
                            {ev.step > 0 && (
                              <span className="font-mono text-[11px] text-[#8b9bb0]">
                                Step #{ev.step}
                              </span>
                            )}
                            <span className="font-mono text-[11px] text-[#8b9bb0]">
                              {formatDateTime(ev.createdAt)}
                            </span>
                          </div>
                          {hasReasoning && (
                            <button
                              type="button"
                              onClick={() =>
                                setExpandedReasonings((prev) => ({
                                  ...prev,
                                  [ev.id]: !prev[ev.id],
                                }))
                              }
                              className="rounded px-2 py-0.5 text-xs text-violet-300 transition hover:bg-violet-500/15"
                            >
                              {reasoningOpen ? '收起思考' : '查看思考过程'}
                            </button>
                          )}
                        </div>

                        <div className="rounded-2xl rounded-tl-sm border border-white/10 bg-[#141a23] px-4 py-3">
                          {hasReasoning && reasoningOpen && (
                            <div
                              className={`${
                                ev.content ? 'mb-3' : ''
                              } rounded-lg border-l-2 border-violet-400/40 bg-[#0d1219] p-3`}
                            >
                              <MarkdownContent
                                content={ev.reasoning ?? ''}
                                compact
                                className="max-w-none"
                              />
                            </div>
                          )}

                          {ev.content && (
                            <MarkdownContent content={ev.content} className="max-w-none" />
                          )}
                        </div>
                      </div>
                    </article>
                  );
                }

                // ===== 上下文压缩摘要锚点（默认单行折叠，点击展开查看结构化摘要） =====
                if (ev.kind === 'compaction_summary') {
                  let triggerLabel = '上下文整理';
                  let compactedCount = 0;
                  let focusHint = '';
                  if (ev.toolArgsJson) {
                    try {
                      const meta = JSON.parse(ev.toolArgsJson) as {
                        trigger?: string;
                        compactedEvents?: number;
                        focus?: string;
                      };
                      triggerLabel =
                        meta.trigger === 'manual' ? '手动 /compact 整理' : '自动压缩整理';
                      if (typeof meta.compactedEvents === 'number' && meta.compactedEvents > 0) {
                        compactedCount = meta.compactedEvents;
                      }
                      if (typeof meta.focus === 'string' && meta.focus.trim()) {
                        focusHint = meta.focus.trim();
                      }
                    } catch {
                      // 忽略无法解析的元信息，回落默认展示文案
                    }
                  }
                  const expanded = Boolean(expandedCompactions[ev.id]);

                  return (
                    <div
                      key={ev.id}
                      data-testid={`agent-compaction-event-${ev.id}`}
                      className="max-w-full sm:max-w-[min(86%,822px)] sm:pl-[42px]"
                    >
                      <div className="rounded-xl border border-sky-400/25 bg-sky-500/[0.06] px-3.5 py-2 text-xs">
                        <button
                          type="button"
                          data-testid={`agent-compaction-toggle-${ev.id}`}
                          onClick={() =>
                            setExpandedCompactions((prev) => ({
                              ...prev,
                              [ev.id]: !prev[ev.id],
                            }))
                          }
                          className="flex w-full flex-wrap items-center justify-between gap-2 text-left"
                        >
                          <div className="flex min-w-0 flex-wrap items-center gap-2">
                            <span className="h-1.5 w-1.5 shrink-0 rounded-full bg-sky-300" />
                            <span className="font-semibold text-sky-200">已压缩历史上下文</span>
                            <span className="rounded bg-sky-400/15 px-1.5 py-0.5 text-[11px] text-sky-200">
                              {triggerLabel}
                            </span>
                            {compactedCount > 0 && (
                              <span className="font-mono text-[11px] text-[#9aa7b8]">
                                覆盖 {compactedCount} 条历史事件
                              </span>
                            )}
                            {focusHint && (
                              <span className="max-w-[240px] truncate text-[11px] text-[#9aa7b8]">
                                重点：{focusHint}
                              </span>
                            )}
                          </div>
                          <div className="flex shrink-0 items-center gap-2">
                            <span className="font-mono text-[11px] text-[#8b9bb0]">
                              {formatDateTime(ev.createdAt)}
                            </span>
                            <span className="whitespace-nowrap text-[11px] text-sky-300">
                              {expanded ? '▾ 收起摘要' : '▸ 查看摘要'}
                            </span>
                          </div>
                        </button>

                        {expanded && (
                          <div
                            data-testid={`agent-compaction-body-${ev.id}`}
                            className="mt-2.5 border-t border-sky-400/15 pt-2.5"
                          >
                            <MarkdownContent content={ev.content} compact className="max-w-none" />
                          </div>
                        )}
                      </div>
                    </div>
                  );
                }

                // 孤立的 tool_result 兜底展示
                return (
                  <div
                    key={ev.id}
                    className="max-w-full sm:max-w-[min(86%,822px)] sm:pl-[42px]"
                  >
                    <div className="rounded-lg bg-white/[0.03] px-3.5 py-2 text-xs text-[#9aa7b8]">
                      <span className="font-mono">{ev.toolName || ev.kind}</span>：{ev.content}
                    </div>
                  </div>
                );
              })
            )}

            {/* 实时流式打字机气泡（靠左 Agent 气泡构型，支持增量 Markdown 实时渲染） */}
            {activeStream && (activeStream.content || activeStream.reasoning) && (
              <article
                data-testid="agent-streaming-bubble"
                data-side="left"
                className="flex items-start gap-2.5"
              >
                <span
                  title="Co-Do Agent 正在输出"
                  className="mt-0.5 flex h-8 w-8 shrink-0 items-center justify-center rounded-lg bg-emerald-500/20 text-emerald-300 ring-1 ring-emerald-400/40"
                >
                  <AgentSparkIcon className="h-4 w-4 animate-pulse" />
                </span>

                <div className="min-w-0 max-w-[calc(100%-2.75rem)] flex-1 sm:max-w-[min(84%,780px)]">
                  <div className="mb-1 flex items-center gap-2">
                    <span className="h-2 w-2 animate-pulse rounded-full bg-emerald-400" />
                    <span className="text-xs font-semibold text-emerald-200">
                      Co-Do Agent 正在输出 · Step #{activeStream.step}
                    </span>
                  </div>

                  <div className="rounded-2xl rounded-tl-sm border border-emerald-400/30 bg-[#111b1d] px-4 py-3">
                    {activeStream.reasoning && (
                      <div
                        className={`${
                          activeStream.content ? 'mb-2.5' : ''
                        } rounded-lg border-l-2 border-violet-400/35 bg-[#0b1116]/85 p-2.5`}
                      >
                        <MarkdownContent
                          content={activeStream.reasoning}
                          streaming
                          compact
                          className="max-w-none"
                        />
                      </div>
                    )}
                    {activeStream.content && (
                      <div>
                        <MarkdownContent
                          content={activeStream.content}
                          streaming
                          className="max-w-none"
                        />
                        <span
                          aria-hidden="true"
                          className="mt-1 inline-block h-3.5 w-1.5 animate-pulse rounded-xs bg-emerald-400 align-middle"
                        />
                      </div>
                    )}
                  </div>
                </div>
              </article>
            )}

            {/* 最近一次 Run 若以失败或取消收尾，给出明确提示（压缩 Run 与普通任务文案独立区分） */}
            {!isRunning &&
              (() => {
                const terminalRun =
                  latestRun &&
                  latestRun.maxSteps === 0 &&
                  (latestRun.status === 'failed' || latestRun.status === 'canceled')
                    ? latestRun
                    : latestTaskRun &&
                        (latestTaskRun.status === 'failed' || latestTaskRun.status === 'canceled')
                      ? latestTaskRun
                      : null;
                if (!terminalRun) return null;
                const isCompactRun = terminalRun.maxSteps === 0;
                const prefix = isCompactRun
                  ? terminalRun.status === 'canceled'
                    ? '上下文整理已停止'
                    : '上下文整理未完成'
                  : terminalRun.status === 'canceled'
                    ? '运行已手动停止'
                    : '本次运行未完成';
                return (
                  <div
                    data-testid="agent-run-terminal-notice"
                    className={`rounded-xl border px-4 py-2.5 text-xs ${
                      terminalRun.status === 'canceled'
                        ? 'border-amber-400/30 bg-amber-500/10 text-amber-200'
                        : 'border-rose-400/30 bg-rose-500/10 text-rose-200'
                    }`}
                  >
                    <strong>{prefix}：</strong>
                    <span>
                      {terminalRun.errorMessage ||
                        terminalRun.summary ||
                        '已安全中止并保留上述全部记录'}
                    </span>
                  </div>
                );
              })()}

            <div ref={bottomRef} />
          </div>

          {/* 底部控制区：已归档展示只读归档底栏；控制者展示任务输入框；围观者收窄为只读条 */}
          {isArchived ? (
            <div
              data-testid="agent-archived-footer"
              className="flex h-11 shrink-0 items-center justify-between gap-3 border-t border-amber-400/20 bg-[#11161d] px-4 text-xs text-amber-200/90 sm:px-6"
            >
              <span className="truncate">
                只读归档态 · 当前控制者{' '}
                <strong style={{ color: controller?.avatarColor ?? '#eef2f6' }}>
                  {controller?.name ?? session.controllerId}
                </strong>
                ，无法发送新指令或压缩上下文
              </span>
              {canManageLifecycle && (
                <button
                  type="button"
                  disabled={sessionActionBusy}
                  onClick={() => onRestoreSession(session)}
                  className="shrink-0 rounded-md border border-emerald-400/35 bg-emerald-500/12 px-2.5 py-1 text-[11px] font-semibold text-emerald-200 hover:bg-emerald-500/20 disabled:opacity-50"
                >
                  恢复后继续对话
                </button>
              )}
            </div>
          ) : canWrite ? (
            <div className="border-t border-white/10 bg-[#11161d] px-4 py-3 sm:px-6">
              <div className="flex items-end gap-2">
                <textarea
                  data-testid="agent-prompt-input"
                  value={prompt}
                  onChange={(e) => setPrompt(e.target.value)}
                  onKeyDown={handleKeyDown}
                  rows={2}
                  disabled={isRunning || starting}
                  placeholder={
                    isCompactingRunning
                      ? '正在整理上下文，可点击右侧停止...'
                      : isRunning
                        ? 'Agent 执行中，可点击右侧停止...'
                        : `以 ${currentUser?.name ?? activeOperator} 身份输入任务，或 /compact 整理上下文`
                  }
                  className="min-h-[44px] flex-1 resize-none rounded-xl border border-white/12 bg-[#0d1117] px-3 py-2 text-base text-[#eef2f6] outline-none placeholder:text-[#8b9bb0] focus:border-emerald-400/50 disabled:cursor-not-allowed disabled:opacity-60 sm:text-[13px]"
                />

                {isRunning && runningRun ? (
                  <button
                    type="button"
                    data-testid="agent-cancel-btn"
                    disabled={canceling}
                    onClick={() => void onCancelRun(runningRun.id)}
                    className="h-11 shrink-0 rounded-xl bg-rose-500 px-4 text-xs font-bold text-white transition hover:brightness-110 disabled:cursor-not-allowed disabled:opacity-50"
                  >
                    {canceling ? '停止中...' : '停止运行'}
                  </button>
                ) : (
                  <button
                    type="button"
                    data-testid="agent-send-btn"
                    disabled={starting || !prompt.trim()}
                    onClick={() => void handleSubmit()}
                    className="h-11 shrink-0 rounded-xl bg-emerald-400 px-4 text-xs font-bold text-[#052318] transition hover:brightness-110 disabled:cursor-not-allowed disabled:opacity-50"
                  >
                    {starting ? '启动中...' : '发送任务'}
                  </button>
                )}
              </div>
            </div>
          ) : (
            <div
              data-testid="agent-readonly-footer"
              className="flex h-11 shrink-0 items-center justify-between gap-3 border-t border-white/10 bg-[#11161d] px-4 text-xs text-[#9aa7b8] sm:px-6"
            >
              <span className="flex min-w-0 items-center gap-2 truncate">
                <EyeIcon className="h-3.5 w-3.5 shrink-0 text-sky-300" />
                <span className="truncate">
                  围观模式 · 当前由{' '}
                  <strong style={{ color: controller?.avatarColor ?? '#eef2f6' }}>
                    {controller?.name ?? session.controllerId}
                  </strong>{' '}
                  控制
                </span>
              </span>
              <span className="shrink-0 text-[11px] text-[#8b9bb0]">
                {scheduledHandoff ? '已预约交接' : '可在上方接管后输入'}
              </span>
            </div>
          )}
        </>
      )}
    </div>
  );
}
