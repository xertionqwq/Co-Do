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
  onOpenFileLatest: (path: string) => void;
  onOpenChannel: (channelId: string) => void;
}

const TOOL_LABELS: Record<string, { icon: string; title: string }> = {
  list_files: { icon: '🗂️', title: '列举叠加目录' },
  read_file: { icon: '📖', title: '读取工作区/草稿' },
  search_files: { icon: '🔍', title: '搜索叠加内容' },
  write_file: { icon: '✏️', title: '写入隔离草稿' },
  delete_file: { icon: '🗑️', title: '标记删除草稿' },
};

function parseToolPath(argsJson?: string): string | null {
  if (!argsJson) return null;
  try {
    const obj = JSON.parse(argsJson) as Record<string, unknown>;
    if (typeof obj.path === 'string' && obj.path.trim()) {
      return obj.path.trim();
    }
    if (typeof obj.query === 'string' && obj.query.trim()) {
      return `关键词: ${obj.query.trim()}`;
    }
  } catch {
    // 原始参数可能不是合法 JSON，忽略提取
  }
  return null;
}

function runStatusBadge(status: string): { label: string; cls: string } {
  switch (status) {
    case 'running':
      return {
        label: '运行中',
        cls: 'border-emerald-400/40 bg-emerald-500/15 text-emerald-300',
      };
    case 'completed':
      return {
        label: '已完成',
        cls: 'border-sky-400/35 bg-sky-500/15 text-sky-200',
      };
    case 'canceled':
      return {
        label: '已取消',
        cls: 'border-amber-400/35 bg-amber-500/15 text-amber-200',
      };
    case 'failed':
      return {
        label: '执行失败',
        cls: 'border-rose-400/35 bg-rose-500/15 text-rose-200',
      };
    default:
      return {
        label: status || '空闲',
        cls: 'border-white/15 bg-white/5 text-[#9aa7b8]',
      };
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
      return '申请接管';
  }
}

function handoffStatusLabel(status: string): { text: string; cls: string } {
  switch (status) {
    case 'applied':
      return { text: '已生效', cls: 'bg-emerald-500/15 text-emerald-300' };
    case 'scheduled':
      return { text: '待运行结束生效', cls: 'bg-sky-500/15 text-sky-200' };
    case 'pending':
      return { text: '待审批', cls: 'bg-amber-500/15 text-amber-200' };
    case 'rejected':
      return { text: '已拒绝', cls: 'bg-rose-500/15 text-rose-300' };
    case 'withdrawn':
      return { text: '已撤回', cls: 'bg-white/10 text-[#9aa7b8]' };
    case 'superseded':
      return { text: '已自动失效', cls: 'bg-white/10 text-[#9aa7b8]' };
    default:
      return { text: status, cls: 'bg-white/10 text-[#9aa7b8]' };
  }
}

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
  onOpenFileLatest,
  onOpenChannel,
}: AgentWorkspaceProps) {
  const [prompt, setPrompt] = useState('');
  const [viewMode, setViewMode] = useState<'timeline' | 'changeset'>('timeline');
  const [focusDiffPath, setFocusDiffPath] = useState<string | null>(null);
  const [expandedTools, setExpandedTools] = useState<Record<string, boolean>>({});
  const [expandedReasonings, setExpandedReasonings] = useState<Record<number, boolean>>({});
  const [showTransferBox, setShowTransferBox] = useState(false);
  const [transferTarget, setTransferTarget] = useState('');
  const [transferReason, setTransferReason] = useState('');
  const [showRequestBox, setShowRequestBox] = useState(false);
  const [requestReason, setRequestReason] = useState('');
  const [confirmTakeoverMode, setConfirmTakeoverMode] = useState<
    'takeover_offline' | 'takeover_owner' | null
  >(null);
  const [showHandoffHistory, setShowHandoffHistory] = useState(false);
  const bottomRef = useRef<HTMLDivElement | null>(null);

  const findMember = (id: string) => members.find((m) => m.id === id);
  const linkedChannel = useMemo(
    () => (session?.channelId ? channels.find((c) => c.id === session.channelId) ?? null : null),
    [channels, session?.channelId],
  );

  // 找出当前运行中或最近一次的 Run
  const latestRun = useMemo(() => {
    if (runs.length === 0) return null;
    const running = runs.find((r) => r.status === 'running');
    if (running) return running;
    return runs[runs.length - 1];
  }, [runs]);

  const runningRun = useMemo(
    () => runs.find((r) => r.status === 'running') ?? null,
    [runs],
  );

  const isRunning = session?.status === 'running' || runningRun !== null;
  const isController = session ? session.controllerId === activeOperator : false;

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
  const otherMembers = useMemo(
    () => (session ? members.filter((m) => m.id !== session.controllerId) : []),
    [members, session],
  );
  const controllerIsOnline = useMemo(
    () => (session ? onlineMembers.some((om) => om.memberId === session.controllerId && om.connections > 0) : false),
    [onlineMembers, session],
  );
  const currentUserIsOwner = useMemo(
    () => members.find((m) => m.id === activeOperator)?.role === 'owner',
    [members, activeOperator],
  );

  // 切换会话或控制权变化时收起临时交互面板
  useEffect(() => {
    setShowTransferBox(false);
    setShowRequestBox(false);
    setConfirmTakeoverMode(null);
    setTransferReason('');
    setRequestReason('');
  }, [session?.id, session?.controllerId, activeOperator]);

  useEffect(() => {
    setViewMode('timeline');
    setFocusDiffPath(null);
  }, [session?.id]);

  const pendingChangeCount = pendingChangeset?.items.length ?? session?.pendingChangeCount ?? 0;
  const canManageChangeset = isController || currentUserIsOwner;

  // 把 tool_call 与对应 tool_result 按 toolCallId 配对，保持时间线紧凑清晰
  const toolResultByCallId = useMemo(() => {
    const map = new Map<string, AgentEvent>();
    for (const ev of events) {
      if (ev.kind === 'tool_result' && ev.toolCallId) {
        map.set(ev.toolCallId, ev);
      }
    }
    return map;
  }, [events]);

  const pairedCallIds = useMemo(() => {
    const set = new Set<string>();
    for (const ev of events) {
      if (ev.kind === 'tool_call' && ev.toolCallId) {
        set.add(ev.toolCallId);
      }
    }
    return set;
  }, [events]);

  useEffect(() => {
    bottomRef.current?.scrollIntoView({ behavior: 'smooth', block: 'end' });
  }, [events.length, activeStream?.content, activeStream?.reasoning, session?.id]);

  const handleSubmit = async () => {
    if (!session || !isController || isRunning || starting) return;
    const trimmed = prompt.trim();
    if (!trimmed) return;
    const ok = await onStartRun(session.id, trimmed);
    if (ok) {
      setPrompt('');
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
          <div className="text-2xl">🤖</div>
          <h2 className="mt-2 text-base font-bold text-[#eef2f6]">Co-Do 共享 Agent 会话</h2>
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
  const statusInfo = runStatusBadge(isRunning ? 'running' : latestRun?.status ?? 'idle');

  return (
    <div className="flex min-h-0 flex-1 flex-col overflow-hidden" data-testid="agent-workspace">
      {/* 顶部会话状态头栏 */}
      <div className="flex flex-wrap items-center justify-between gap-3 border-b border-white/10 bg-[#11161d] px-5 py-3">
        <div className="min-w-0">
          <div className="flex flex-wrap items-center gap-2">
            <span className="text-sm">🤖</span>
            <h1 data-testid="active-agent-session-title" className="truncate text-sm font-bold text-[#eef2f6]">
              {session.title}
            </h1>
            <span
              data-testid="agent-session-status-badge"
              className={`inline-flex items-center gap-1.5 rounded-full border px-2 py-0.5 text-[10px] font-semibold ${statusInfo.cls}`}
            >
              {isRunning && <span className="h-1.5 w-1.5 animate-pulse rounded-full bg-emerald-300" />}
              {statusInfo.label}
              {latestRun && latestRun.stepCount > 0 ? ` · 第 ${latestRun.stepCount}/${latestRun.maxSteps} 步` : ''}
            </span>
            <span className="rounded border border-white/10 bg-[#161c24] px-2 py-0.5 font-mono text-[10px] text-[#9aa7b8]">
              {session.provider === 'deepseek' ? 'DeepSeek' : '演示 Mock'} · {session.model || agentProviderLabel}
            </span>
          </div>
          <div className="mt-1 flex flex-wrap items-center gap-3 text-[11px] text-[#697689]">
            <span data-testid="agent-controller-label">
              当前控制者：<strong className="text-[#c9d4e3]">{controller?.name ?? session.controllerId}</strong>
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

        <div className="flex flex-wrap items-center gap-2">
          <div className="flex items-center rounded-lg border border-white/10 bg-[#161c24] p-0.5 text-[11px]">
            <button
              type="button"
              data-testid="agent-view-tab-timeline"
              onClick={() => setViewMode('timeline')}
              className={`rounded-md px-2.5 py-1 font-semibold transition ${
                viewMode === 'timeline'
                  ? 'bg-violet-500/25 text-violet-100'
                  : 'text-[#9aa7b8] hover:text-white'
              }`}
            >
              对话轨迹
            </button>
            <button
              type="button"
              data-testid="agent-view-tab-changeset"
              onClick={() => setViewMode('changeset')}
              className={`flex items-center gap-1 rounded-md px-2.5 py-1 font-semibold transition ${
                viewMode === 'changeset'
                  ? 'bg-emerald-500/22 text-emerald-200'
                  : 'text-[#9aa7b8] hover:text-white'
              }`}
            >
              <span>变更审查</span>
              {pendingChangeCount > 0 ? (
                <span
                  data-testid="agent-tab-pending-count"
                  className="rounded-full bg-emerald-400 px-1.5 py-0.2 font-mono text-[10px] font-bold text-[#052318]"
                >
                  {pendingChangeCount}
                </span>
              ) : changesetHistory.length > 0 ? (
                <span className="font-mono text-[10px] text-[#697689]">
                  ({changesetHistory.length})
                </span>
              ) : null}
            </button>
          </div>

          {isController && !scheduledHandoff && otherMembers.length > 0 && (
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
              className="rounded-lg border border-amber-400/35 bg-amber-500/12 px-2.5 py-1 text-[11px] font-semibold text-amber-200 transition hover:bg-amber-500/20 disabled:opacity-50"
            >
              🤝 移交控制权
            </button>
          )}
          {resolvedHandoffs.length > 0 && (
            <button
              type="button"
              data-testid="agent-handoff-history-toggle"
              onClick={() => setShowHandoffHistory((v) => !v)}
              className="rounded-lg border border-white/12 bg-[#161c24] px-2 py-1 text-[11px] text-[#9aa7b8] transition hover:border-white/25 hover:text-white"
            >
              交接记录 ({resolvedHandoffs.length}) {showHandoffHistory ? '▾' : '▸'}
            </button>
          )}
          <span className="text-[11px] text-[#697689]">围观在线 {onlineMembers.length} 人</span>
          <div className="flex -space-x-1.5">
            {onlineMembers.map((om) => {
              const m = findMember(om.memberId);
              return (
                <span
                  key={om.memberId}
                  title={`${m?.name ?? om.memberId}（${om.connections} 个窗口在线）`}
                  className="flex h-6 w-6 items-center justify-center rounded-full border-2 border-[#11161d] text-[10px] font-bold text-[#090d12]"
                  style={{ backgroundColor: m?.avatarColor ?? '#34d399' }}
                >
                  {(m?.name ?? om.memberId).slice(0, 1)}
                </span>
              );
            })}
          </div>
        </div>
      </div>

      {/* 主动移交下拉面板（当前控制者） */}
      {isController && showTransferBox && !scheduledHandoff && otherMembers.length > 0 && (
        <div
          data-testid="agent-transfer-panel"
          className="flex flex-wrap items-center gap-2 border-b border-amber-400/25 bg-[#1b1710] px-5 py-2.5 text-xs"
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
            className="min-w-[200px] flex-1 rounded-md border border-white/12 bg-[#0d1117] px-2.5 py-1 text-xs text-[#eef2f6] outline-none placeholder:text-[#697689] focus:border-amber-400/60"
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
            className="rounded-md px-2 py-1 text-xs text-[#9aa7b8] hover:bg-white/10"
          >
            取消
          </button>
        </div>
      )}

      {/* 已预约待生效横幅（2A 软交接） */}
      {scheduledHandoff && (
        <div
          data-testid="agent-handoff-scheduled-banner"
          className="flex flex-wrap items-center justify-between gap-2 border-b border-sky-400/30 bg-sky-500/12 px-5 py-2.5 text-xs text-sky-100"
        >
          <span>
            ⏳ 已批准将控制权由{' '}
            <strong>{findMember(scheduledHandoff.fromMemberId)?.name ?? scheduledHandoff.fromMemberId}</strong>{' '}
            移交给{' '}
            <strong className="text-emerald-300">
              {findMember(scheduledHandoff.toMemberId)?.name ?? scheduledHandoff.toMemberId}
            </strong>
            （{handoffKindLabel(scheduledHandoff.kind)}）—— 当前任务安全结束后将自动生效
            {scheduledHandoff.toMemberId === activeOperator ? '，届时将自动为你解锁输入栏！' : '。'}
          </span>
        </div>
      )}

      {/* 原控制者待审批列表（支持多人并发申请） */}
      {isController && pendingHandoffs.length > 0 && !scheduledHandoff && (
        <div
          data-testid="agent-handoff-approval-bar"
          className="space-y-1.5 border-b border-amber-400/30 bg-amber-500/10 px-5 py-2.5 text-xs"
        >
          <div className="flex items-center justify-between text-[11px] font-semibold text-amber-200">
            <span>🔔 收到 {pendingHandoffs.length} 条会话接管申请（择一同意后其余将自动失效）</span>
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
                  {req.reason && (
                    <span className="ml-2 text-[#9aa7b8]">「{req.reason}」</span>
                  )}
                  <span className="ml-2 text-[10px] text-[#697689]">
                    {formatDateTime(req.createdAt)}
                  </span>
                </div>
                <div className="flex shrink-0 items-center gap-1.5">
                  <button
                    type="button"
                    data-testid={`btn-approve-handoff-${req.id}`}
                    disabled={handoffBusy}
                    onClick={() => void onResolveHandoff(session.id, req.id, 'approve')}
                    className="rounded-md bg-emerald-400 px-2.5 py-1 text-[11px] font-bold text-[#052318] transition hover:brightness-110 disabled:opacity-50"
                  >
                    {isRunning ? '同意（运行后生效）' : '同意移交'}
                  </button>
                  <button
                    type="button"
                    data-testid={`btn-reject-handoff-${req.id}`}
                    disabled={handoffBusy}
                    onClick={() => void onResolveHandoff(session.id, req.id, 'reject')}
                    className="rounded-md border border-rose-400/35 bg-rose-500/12 px-2.5 py-1 text-[11px] font-semibold text-rose-200 transition hover:bg-rose-500/25 disabled:opacity-50"
                  >
                    拒绝
                  </button>
                </div>
              </div>
            );
          })}
        </div>
      )}

      {/* 非控制者只读围观与接管操作栏 */}
      {!isController && (
        <div
          data-testid="agent-readonly-watch-banner"
          className="space-y-2 border-b border-sky-400/20 bg-sky-500/10 px-5 py-2.5 text-xs text-sky-100"
        >
          <div className="flex flex-wrap items-center justify-between gap-2">
            <span>
              👀 你正以 <strong>{currentUser?.name ?? activeOperator}</strong> 身份围观{' '}
              <strong>{controller?.name ?? session.controllerId}</strong> 的会话
              <span
                className={`ml-2 rounded-full px-1.5 py-0.5 text-[10px] font-semibold ${
                  controllerIsOnline
                    ? 'bg-emerald-500/15 text-emerald-300'
                    : 'bg-amber-500/20 text-amber-200'
                }`}
              >
                {controllerIsOnline ? '控制者在线' : '控制者已离线'}
              </span>
            </span>

            {!scheduledHandoff && (
              <div className="flex flex-wrap items-center gap-2">
                {myPendingHandoff ? (
                  <>
                    <span
                      data-testid="handoff-my-pending-status"
                      className="rounded-md border border-amber-400/30 bg-amber-500/15 px-2 py-1 text-[11px] text-amber-200"
                    >
                      ⏳ 已申请接管，等待 {controller?.name ?? session.controllerId} 审批
                    </span>
                    <button
                      type="button"
                      data-testid={`btn-withdraw-handoff-${myPendingHandoff.id}`}
                      disabled={handoffBusy}
                      onClick={() =>
                        void onResolveHandoff(session.id, myPendingHandoff.id, 'withdraw')
                      }
                      className="rounded-md border border-white/15 bg-[#161c24] px-2.5 py-1 text-[11px] font-medium text-[#c9d4e3] hover:bg-white/10 disabled:opacity-50"
                    >
                      撤回申请
                    </button>
                  </>
                ) : (
                  <button
                    type="button"
                    data-testid="btn-open-request-handoff"
                    disabled={handoffBusy}
                    onClick={() => {
                      setConfirmTakeoverMode(null);
                      setShowRequestBox((v) => !v);
                    }}
                    className="rounded-md bg-sky-400 px-3 py-1 text-[11px] font-bold text-[#061826] transition hover:brightness-110 disabled:opacity-50"
                  >
                    申请接管
                  </button>
                )}

                {!controllerIsOnline && (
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
                    className="rounded-md border border-amber-400/45 bg-amber-500/20 px-2.5 py-1 text-[11px] font-bold text-amber-200 transition hover:bg-amber-500/30 disabled:opacity-50"
                  >
                    ⚡ 控制者已离线 · 立即接管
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
                    className="rounded-md border border-rose-400/40 bg-rose-500/15 px-2.5 py-1 text-[11px] font-semibold text-rose-200 transition hover:bg-rose-500/25 disabled:opacity-50"
                  >
                    🛡️ 管理员收回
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
                className="min-w-[200px] flex-1 rounded-md border border-white/12 bg-[#090d12] px-2.5 py-1 text-xs text-[#eef2f6] outline-none placeholder:text-[#697689] focus:border-sky-400/60"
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
                className="rounded-md px-2 py-1 text-xs text-[#9aa7b8] hover:bg-white/10"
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
                  className="rounded-md bg-amber-400 px-3 py-1 text-[11px] font-bold text-[#1f1302] transition hover:brightness-110 disabled:opacity-50"
                >
                  确认接管
                </button>
                <button
                  type="button"
                  onClick={() => setConfirmTakeoverMode(null)}
                  className="rounded-md px-2 py-1 text-[11px] text-[#9aa7b8] hover:bg-white/10"
                >
                  取消
                </button>
              </div>
            </div>
          )}
        </div>
      )}

      {/* 历史交接审计面板（可展开） */}
      {showHandoffHistory && resolvedHandoffs.length > 0 && (
        <div
          data-testid="agent-handoff-history-panel"
          className="max-h-40 space-y-1.5 overflow-y-auto border-b border-white/10 bg-[#0f141b] px-5 py-2.5 text-[11px]"
        >
          {resolvedHandoffs.map((h) => {
            const st = handoffStatusLabel(h.status);
            return (
              <div
                key={h.id}
                data-testid={`handoff-history-item-${h.id}`}
                className="flex flex-wrap items-center justify-between gap-2 rounded-md border border-white/6 bg-[#161c24]/70 px-2.5 py-1.5 text-[#c9d4e3]"
              >
                <div className="flex flex-wrap items-center gap-1.5">
                  <span className={`rounded px-1.5 py-0.5 text-[10px] font-semibold ${st.cls}`}>
                    {st.text}
                  </span>
                  <span className="text-[#9aa7b8]">{handoffKindLabel(h.kind)}</span>
                  <span>
                    {findMember(h.fromMemberId)?.name ?? h.fromMemberId} →{' '}
                    <strong>{findMember(h.toMemberId)?.name ?? h.toMemberId}</strong>
                  </span>
                  {h.reason && <span className="text-[#9aa7b8]">「{h.reason}」</span>}
                </div>
                <span className="text-[10px] text-[#697689]">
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
          className="flex flex-wrap items-center justify-between gap-2 border-b border-emerald-400/30 bg-emerald-500/12 px-5 py-2 text-xs text-emerald-100"
        >
          <div className="flex flex-wrap items-center gap-2">
            <span>🛡️</span>
            <span>
              本会话有 <strong>{pendingChangeset.items.length}</strong> 项隔离草稿等待审查（主目录尚未改动）：
            </span>
            {pendingChangeset.addedCount > 0 && (
              <span className="rounded bg-emerald-500/20 px-1.5 py-0.5 text-[10px] font-semibold text-emerald-200">
                新增 {pendingChangeset.addedCount}
              </span>
            )}
            {pendingChangeset.modifiedCount > 0 && (
              <span className="rounded bg-sky-500/20 px-1.5 py-0.5 text-[10px] font-semibold text-sky-200">
                修改 {pendingChangeset.modifiedCount}
              </span>
            )}
            {pendingChangeset.deletedCount > 0 && (
              <span className="rounded bg-rose-500/20 px-1.5 py-0.5 text-[10px] font-semibold text-rose-200">
                删除 {pendingChangeset.deletedCount}
              </span>
            )}
            {pendingChangeset.staleCount > 0 && (
              <span className="rounded bg-amber-500/25 px-1.5 py-0.5 text-[10px] font-semibold text-amber-200">
                ⚠️ 基线过期 {pendingChangeset.staleCount}
              </span>
            )}
          </div>
          <button
            type="button"
            data-testid="btn-open-changeset-review"
            onClick={() => setViewMode('changeset')}
            className="rounded-md bg-emerald-400 px-3 py-1 text-[11px] font-bold text-[#052318] transition hover:brightness-110"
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
          hasScheduledHandoff={Boolean(scheduledHandoff)}
          canManage={canManageChangeset}
          conflicts={changesetConflicts}
          diffRefreshToken={changesetDiffRefreshToken}
          initialSelectedPath={focusDiffPath}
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
          {/* 执行轨迹时间线 */}
          <div
            data-testid="agent-event-timeline"
            className="flex-1 space-y-3 overflow-y-auto px-5 py-4"
          >
        {loading && events.length === 0 ? (
          <div className="py-10 text-center text-xs text-[#697689]">正在加载 Agent 会话轨迹...</div>
        ) : events.length === 0 && !activeStream ? (
          <div className="mx-auto my-8 max-w-lg rounded-2xl border border-dashed border-white/10 bg-[#161c24]/60 p-6 text-center">
            <div className="text-lg">✨</div>
            <div className="mt-1.5 text-sm font-semibold text-[#eef2f6]">会话已就绪，等待下达任务</div>
            <p className="mt-1.5 text-xs leading-relaxed text-[#697689]">
              可以试试让它：「阅读 README.md 并生成 docs/agent-note.md 协作笔记」或「慢速测试」来体验双窗口实时围观与中途停止。
            </p>
            {isController && (
              <div className="mt-3 flex flex-wrap justify-center gap-2">
                <button
                  type="button"
                  onClick={() =>
                    setPrompt('请做一次多文件变更集草稿审查：新增摘要、更新 README 并清理临时文件')
                  }
                  className="rounded-lg border border-sky-400/30 bg-sky-500/12 px-2.5 py-1 text-[11px] text-sky-200 hover:bg-sky-500/22"
                >
                  试试：多文件草稿审查（A/M/D）
                </button>
                <button
                  type="button"
                  onClick={() => setPrompt('请阅读 README.md 并在 docs/agent-note.md 生成一份小组协作笔记')}
                  className="rounded-lg border border-emerald-400/25 bg-emerald-500/10 px-2.5 py-1 text-[11px] text-emerald-200 hover:bg-emerald-500/20"
                >
                  试试：读 README 并生成草稿笔记
                </button>
                <button
                  type="button"
                  onClick={() => setPrompt('请帮我列举当前工作空间里的文件并总结项目结构')}
                  className="rounded-lg border border-white/12 bg-[#0d1117] px-2.5 py-1 text-[11px] text-[#c9d4e3] hover:border-white/25"
                >
                  试试：总结项目文件结构
                </button>
              </div>
            )}
          </div>
        ) : (
          events.map((ev) => {
            if (ev.kind === 'tool_result' && ev.toolCallId && pairedCallIds.has(ev.toolCallId)) {
              // 已配对折叠进对应 tool_call 卡片，避免重复刷屏
              return null;
            }

            if (ev.kind === 'user_message') {
              const actor = findMember(ev.actorId);
              return (
                <article
                  key={ev.id}
                  data-testid={`agent-event-${ev.id}`}
                  className="rounded-xl border border-emerald-400/25 bg-[#142026] p-3.5"
                >
                  <div className="flex items-center gap-2">
                    <span
                      className="flex h-6 w-6 items-center justify-center rounded-md text-xs font-bold text-[#090d12]"
                      style={{ backgroundColor: actor?.avatarColor ?? '#60a5fa' }}
                    >
                      {(actor?.name ?? ev.actorId).slice(0, 1)}
                    </span>
                    <span className="text-xs font-bold text-[#eef2f6]">
                      {actor?.name ?? ev.actorId}
                    </span>
                    <span className="rounded bg-emerald-500/15 px-1.5 py-0.5 text-[10px] text-emerald-300">
                      任务指令
                    </span>
                    <span className="text-[11px] text-[#697689]">{formatDateTime(ev.createdAt)}</span>
                  </div>
                  <div className="mt-2 whitespace-pre-wrap break-words text-[13px] leading-relaxed text-[#eef2f6]">
                    {ev.content}
                  </div>
                </article>
              );
            }

            if (ev.kind === 'tool_call') {
              const result = ev.toolCallId ? toolResultByCallId.get(ev.toolCallId) : undefined;
              const toolMeta = TOOL_LABELS[ev.toolName ?? ''] ?? {
                icon: '🔧',
                title: ev.toolName || '工具调用',
              };
              const targetHint = parseToolPath(ev.toolArgsJson);
              const cardKey = ev.toolCallId || `ev-${ev.id}`;
              const expanded = Boolean(expandedTools[cardKey]);
              const isDraftMutateSuccess =
                (ev.toolName === 'write_file' || ev.toolName === 'delete_file') &&
                result &&
                result.toolOk &&
                targetHint &&
                !targetHint.startsWith('关键词:');

              return (
                <div
                  key={ev.id}
                  data-testid={`agent-tool-card-${ev.toolName || 'unknown'}`}
                  className="rounded-xl border border-white/10 bg-[#121821] px-3.5 py-2.5 text-xs"
                >
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <button
                      type="button"
                      onClick={() =>
                        setExpandedTools((prev) => ({ ...prev, [cardKey]: !prev[cardKey] }))
                      }
                      className="flex min-w-0 flex-1 items-center gap-2 text-left"
                    >
                      <span>{toolMeta.icon}</span>
                      <span className="shrink-0 whitespace-nowrap font-semibold text-[#eef2f6]">{toolMeta.title}</span>
                      <span className="shrink-0 rounded bg-white/8 px-1.5 py-0.5 font-mono text-[10px] text-[#9aa7b8]">
                        {ev.toolName}
                      </span>
                      {targetHint && (
                        <span className="min-w-0 truncate font-mono text-[11px] text-sky-300">
                          {targetHint}
                        </span>
                      )}
                      <span className="shrink-0 whitespace-nowrap text-[10px] text-[#697689]">
                        {expanded ? '▾ 收起' : '▸ 详情'}
                      </span>
                    </button>

                    <div className="flex items-center gap-2">
                      {isDraftMutateSuccess && (
                        <button
                          type="button"
                          data-testid={`agent-view-diff-${targetHint}`}
                          onClick={() => {
                            setFocusDiffPath(targetHint);
                            setViewMode('changeset');
                          }}
                          className="rounded-md bg-emerald-400/15 px-2 py-0.5 text-[11px] font-semibold text-emerald-300 transition hover:bg-emerald-400/25"
                        >
                          查看变更 Diff
                        </button>
                      )}
                      {!result ? (
                        <span className="inline-flex items-center gap-1 rounded-full border border-amber-400/35 bg-amber-500/10 px-2 py-0.5 text-[10px] text-amber-200">
                          <span className="h-1.5 w-1.5 animate-pulse rounded-full bg-amber-300" />
                          执行中
                        </span>
                      ) : result.toolOk ? (
                        <span className="rounded-full border border-emerald-400/35 bg-emerald-500/10 px-2 py-0.5 text-[10px] text-emerald-300">
                          ✓ 成功
                        </span>
                      ) : (
                        <span className="rounded-full border border-rose-400/35 bg-rose-500/10 px-2 py-0.5 text-[10px] text-rose-300">
                          ✕ 已拦截/失败
                        </span>
                      )}
                    </div>
                  </div>

                  {expanded && (
                    <div className="mt-2.5 space-y-2 border-t border-white/8 pt-2">
                      <div>
                        <div className="text-[10px] font-semibold text-[#697689]">调用参数</div>
                        <pre className="mt-1 max-h-36 overflow-auto rounded-lg bg-[#090d12] p-2 font-mono text-[11px] text-[#c9d4e3]">
                          {ev.toolArgsJson || '{}'}
                        </pre>
                      </div>
                      {result && (
                        <div>
                          <div className="text-[10px] font-semibold text-[#697689]">工具返回观测</div>
                          <pre className="mt-1 max-h-56 overflow-auto whitespace-pre-wrap break-words rounded-lg bg-[#090d12] p-2 font-mono text-[11px] text-[#c9d4e3]">
                            {result.content}
                          </pre>
                        </div>
                      )}
                    </div>
                  )}
                </div>
              );
            }

            if (ev.kind === 'assistant_message') {
              const hasReasoning = Boolean(ev.reasoning && ev.reasoning.trim());
              const reasoningOpen = Boolean(expandedReasonings[ev.id]);
              return (
                <article
                  key={ev.id}
                  data-testid={`agent-assistant-event-${ev.id}`}
                  className="rounded-xl border border-white/10 bg-[#161c24] p-3.5"
                >
                  <div className="flex items-center justify-between gap-2">
                    <div className="flex items-center gap-2">
                      <span className="flex h-6 w-6 items-center justify-center rounded-md bg-violet-500/20 text-xs text-violet-200">
                        🤖
                      </span>
                      <span className="text-xs font-bold text-[#eef2f6]">Co-Do Agent</span>
                      {ev.step > 0 && (
                        <span className="rounded bg-white/8 px-1.5 py-0.5 font-mono text-[10px] text-[#9aa7b8]">
                          Step #{ev.step}
                        </span>
                      )}
                      <span className="text-[11px] text-[#697689]">{formatDateTime(ev.createdAt)}</span>
                    </div>
                    {hasReasoning && (
                      <button
                        type="button"
                        onClick={() =>
                          setExpandedReasonings((prev) => ({ ...prev, [ev.id]: !prev[ev.id] }))
                        }
                        className="rounded px-2 py-0.5 text-[10px] text-violet-300 hover:bg-violet-500/15"
                      >
                        {reasoningOpen ? '收起思考' : '查看思考过程'}
                      </button>
                    )}
                  </div>

                  {hasReasoning && reasoningOpen && (
                    <div className="mt-2 rounded-lg border border-violet-400/20 bg-[#0d1117] p-2.5 text-xs whitespace-pre-wrap text-violet-200/85">
                      {ev.reasoning}
                    </div>
                  )}

                  {ev.content && (
                    <div className="mt-2 whitespace-pre-wrap break-words text-[13px] leading-relaxed text-[#eef2f6]">
                      {ev.content}
                    </div>
                  )}
                </article>
              );
            }

            // 孤立的 tool_result 兜底展示
            return (
              <div
                key={ev.id}
                className="rounded-xl border border-white/8 bg-[#121821] px-3.5 py-2 text-xs text-[#9aa7b8]"
              >
                <span className="font-mono">{ev.toolName || ev.kind}</span>：{ev.content}
              </div>
            );
          })
        )}

        {/* 实时流式打字机气泡 */}
        {activeStream && (activeStream.content || activeStream.reasoning) && (
          <article
            data-testid="agent-streaming-bubble"
            className="rounded-xl border border-emerald-400/35 bg-[#131d24] p-3.5"
          >
            <div className="flex items-center gap-2">
              <span className="h-2 w-2 animate-pulse rounded-full bg-emerald-400" />
              <span className="text-xs font-bold text-emerald-200">
                Co-Do Agent 正在输出（Step #{activeStream.step}）
              </span>
            </div>
            {activeStream.reasoning && (
              <div className="mt-2 rounded-lg border border-violet-400/20 bg-[#0d1117] p-2 text-xs whitespace-pre-wrap text-violet-200/80">
                {activeStream.reasoning}
              </div>
            )}
            {activeStream.content && (
              <div className="mt-2 whitespace-pre-wrap break-words text-[13px] leading-relaxed text-[#eef2f6]">
                {activeStream.content}
                <span className="ml-0.5 inline-block h-3.5 w-1.5 animate-pulse bg-emerald-400 align-middle" />
              </div>
            )}
          </article>
        )}

        {/* 最近一次 Run 若以失败或取消收尾，给出明确提示 */}
        {!isRunning && latestRun && (latestRun.status === 'failed' || latestRun.status === 'canceled') && (
          <div
            data-testid="agent-run-terminal-notice"
            className={`rounded-xl border px-4 py-2.5 text-xs ${
              latestRun.status === 'canceled'
                ? 'border-amber-400/30 bg-amber-500/10 text-amber-200'
                : 'border-rose-400/30 bg-rose-500/10 text-rose-200'
            }`}
          >
            <strong>{latestRun.status === 'canceled' ? '运行已手动停止' : '本次运行未完成'}：</strong>
            <span>{latestRun.errorMessage || latestRun.summary || '已安全中止并保留上述全部记录'}</span>
          </div>
        )}

        <div ref={bottomRef} />
      </div>

      {/* 底部任务输入与停止控制栏 */}
      <div className="border-t border-white/10 bg-[#11161d] px-5 py-3">
        <div className="flex items-end gap-2">
          <textarea
            data-testid="agent-prompt-input"
            value={prompt}
            onChange={(e) => setPrompt(e.target.value)}
            onKeyDown={handleKeyDown}
            rows={2}
            disabled={!isController || isRunning || starting}
            placeholder={
              !isController
                ? `仅当前控制者（${controller?.name ?? session.controllerId}）可发送指令；可在上方申请接管或等待移交`
                : isRunning
                  ? 'Agent 正在执行中，可随时点击右侧「停止运行」中断...'
                  : '输入任务指令（Enter 发送，Shift+Enter 换行；Agent 改动先入隔离草稿，经审查后原子合入）'
            }
            className="min-h-[44px] flex-1 resize-none rounded-xl border border-white/12 bg-[#0d1117] px-3 py-2 text-xs text-[#eef2f6] outline-none placeholder:text-[#697689] focus:border-emerald-400/50 disabled:cursor-not-allowed disabled:opacity-60"
          />

          {isRunning && runningRun ? (
            <button
              type="button"
              data-testid="agent-cancel-btn"
              disabled={!isController || canceling}
              onClick={() => void onCancelRun(runningRun.id)}
              className="h-11 shrink-0 rounded-xl bg-rose-500 px-4 text-xs font-bold text-white transition hover:brightness-110 disabled:cursor-not-allowed disabled:opacity-50"
            >
              {canceling ? '停止中...' : '停止运行'}
            </button>
          ) : (
            <button
              type="button"
              data-testid="agent-send-btn"
              disabled={!isController || starting || !prompt.trim()}
              onClick={() => void handleSubmit()}
              className="h-11 shrink-0 rounded-xl bg-emerald-400 px-4 text-xs font-bold text-[#052318] transition hover:brightness-110 disabled:cursor-not-allowed disabled:opacity-50"
            >
              {starting ? '启动中...' : '发送任务'}
            </button>
          )}
        </div>
      </div>
        </>
      )}
    </div>
  );
}
