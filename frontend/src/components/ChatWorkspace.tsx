import { useEffect, useMemo, useRef, useState, type KeyboardEvent } from 'react';
import {
  formatDateTime,
  type ChannelInfo,
  type ChatMessage,
  type MemberInfo,
  type OnlineMember,
  type TreeNode,
} from '../api/client';
import { MarkdownContent } from './MarkdownContent';

interface FlatFileItem {
  path: string;
  name: string;
  version: number;
}

type ChatDisplayItem =
  | { kind: 'message'; msg: ChatMessage }
  | { kind: 'agent_batch'; id: string; msgs: ChatMessage[] };

interface ChatWorkspaceProps {
  channel: ChannelInfo | null;
  messages: ChatMessage[];
  loading: boolean;
  sending: boolean;
  members: MemberInfo[];
  onlineMembers: OnlineMember[];
  activeOperator: string;
  fileTree: TreeNode[];
  onSendMessage: (payload: {
    content: string;
    replyToId?: number | null;
    fileRefs: Array<{ path: string; version?: number }>;
  }) => Promise<boolean>;
  onOpenFileLatest: (path: string) => void;
  onOpenFileSnapshot: (path: string, version: number) => void;
  onOpenAgentSession: (sessionId: string) => void;
}

function flattenFiles(nodes: TreeNode[]): FlatFileItem[] {
  const out: FlatFileItem[] = [];
  const walk = (list: TreeNode[]) => {
    for (const n of list) {
      if (n.type === 'file') {
        out.push({ path: n.path, name: n.name, version: n.version ?? 1 });
      } else if (n.children) {
        walk(n.children);
      }
    }
  };
  walk(nodes);
  return out;
}

/** 将成员主题色（#RRGGBB）转为 rgba，用于本人气泡柔和底色与细描边 */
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

function AgentSparkIcon({ className = 'h-4 w-4' }: { className?: string }) {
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

function PackageIcon({ className = 'h-3.5 w-3.5' }: { className?: string }) {
  return (
    <svg viewBox="0 0 16 16" fill="none" aria-hidden="true" className={className}>
      <path
        d="M8 1.8 13.5 4.9v6.2L8 14.2 2.5 11.1V4.9L8 1.8Z"
        stroke="currentColor"
        strokeWidth="1.4"
        strokeLinejoin="round"
      />
      <path
        d="M2.6 5 8 8l5.4-3M8 8v6.1"
        stroke="currentColor"
        strokeWidth="1.4"
        strokeLinejoin="round"
      />
    </svg>
  );
}

function FileDocIcon({ className = 'h-3.5 w-3.5' }: { className?: string }) {
  return (
    <svg viewBox="0 0 16 16" fill="none" aria-hidden="true" className={className}>
      <path
        d="M4 2.25h5.25L12.5 5.5v8.25H4V2.25Z"
        stroke="currentColor"
        strokeWidth="1.4"
        strokeLinejoin="round"
      />
      <path d="M6 8.25h4.5M6 10.75h3" stroke="currentColor" strokeWidth="1.4" strokeLinecap="round" />
    </svg>
  );
}

function ChatEmptyIcon({ className = 'h-5 w-5' }: { className?: string }) {
  return (
    <svg viewBox="0 0 20 20" fill="none" aria-hidden="true" className={className}>
      <path
        d="M4 5.5A2.5 2.5 0 0 1 6.5 3h7A2.5 2.5 0 0 1 16 5.5v5A2.5 2.5 0 0 1 13.5 13H9l-3.5 3v-3H6.5A2.5 2.5 0 0 1 4 10.5v-5Z"
        stroke="currentColor"
        strokeWidth="1.5"
        strokeLinejoin="round"
      />
    </svg>
  );
}

export function ChatWorkspace({
  channel,
  messages,
  loading,
  sending,
  members,
  onlineMembers,
  activeOperator,
  fileTree,
  onSendMessage,
  onOpenFileLatest,
  onOpenFileSnapshot,
  onOpenAgentSession,
}: ChatWorkspaceProps) {
  const [content, setContent] = useState('');
  const [replyTarget, setReplyTarget] = useState<ChatMessage | null>(null);
  const [selectedRefs, setSelectedRefs] = useState<FlatFileItem[]>([]);
  const [pickerOpen, setPickerOpen] = useState(false);
  const [pickerFilter, setPickerFilter] = useState('');
  const [expandedAgentRuns, setExpandedAgentRuns] = useState<Record<string, boolean>>({});
  const [expandedAgentBatches, setExpandedAgentBatches] = useState<Record<string, boolean>>({});
  const bottomRef = useRef<HTMLDivElement | null>(null);

  /** 将连续出现的 Agent 触发记录折叠为一组，避免多轮调试刷屏淹没人类讨论 */
  const displayItems = useMemo<ChatDisplayItem[]>(() => {
    const result: ChatDisplayItem[] = [];
    for (const msg of messages) {
      if (msg.agentCard) {
        const last = result[result.length - 1];
        if (last && last.kind === 'agent_batch') {
          last.msgs.push(msg);
        } else {
          result.push({
            kind: 'agent_batch',
            id: `batch-${msg.id}`,
            msgs: [msg],
          });
        }
      } else {
        result.push({ kind: 'message', msg });
      }
    }
    return result;
  }, [messages]);

  const allFiles = useMemo(() => flattenFiles(fileTree), [fileTree]);
  const latestVersionMap = useMemo(() => {
    const map = new Map<string, number>();
    for (const f of allFiles) {
      map.set(f.path.toLowerCase(), f.version);
    }
    return map;
  }, [allFiles]);

  const filteredFiles = useMemo(() => {
    const kw = pickerFilter.trim().toLowerCase();
    if (!kw) return allFiles;
    return allFiles.filter(
      (f) => f.path.toLowerCase().includes(kw) || f.name.toLowerCase().includes(kw),
    );
  }, [allFiles, pickerFilter]);

  useEffect(() => {
    setReplyTarget(null);
    setPickerOpen(false);
    setExpandedAgentRuns({});
    setExpandedAgentBatches({});
  }, [channel?.id]);

  useEffect(() => {
    bottomRef.current?.scrollIntoView({ behavior: 'smooth', block: 'end' });
  }, [messages.length, channel?.id]);

  const findMember = (id: string) => members.find((m) => m.id === id);

  const handleToggleRef = (item: FlatFileItem) => {
    setSelectedRefs((prev) => {
      if (prev.some((x) => x.path.toLowerCase() === item.path.toLowerCase())) {
        return prev.filter((x) => x.path.toLowerCase() !== item.path.toLowerCase());
      }
      if (prev.length >= 5) return prev;
      return [...prev, item];
    });
    setPickerOpen(false);
    setPickerFilter('');
  };

  const handleSubmit = async () => {
    if (!channel || sending) return;
    const trimmed = content.trim();
    if (!trimmed && selectedRefs.length === 0) return;

    const ok = await onSendMessage({
      content: trimmed,
      replyToId: replyTarget?.id ?? null,
      fileRefs: selectedRefs.map((r) => ({ path: r.path })),
    });
    if (ok) {
      setContent('');
      setReplyTarget(null);
      setSelectedRefs([]);
      setPickerOpen(false);
    }
  };

  const handleKeyDown = (e: KeyboardEvent<HTMLTextAreaElement>) => {
    if (e.key === '@') {
      setPickerOpen(true);
      setPickerFilter('');
    }
    if (e.key === 'Escape' && pickerOpen) {
      setPickerOpen(false);
    }
    if (e.key === 'Enter' && !e.shiftKey) {
      e.preventDefault();
      void handleSubmit();
    }
  };

  if (!channel) {
    return (
      <div className="flex flex-1 items-center justify-center p-6 text-sm text-[#8b9bb0]">
        请先在左侧选择一个讨论频道
      </div>
    );
  }

  return (
    <div className="flex min-h-0 flex-1 flex-col overflow-hidden">
      {/* 频道头栏 */}
      <div className="flex flex-wrap items-center justify-between gap-3 border-b border-white/10 bg-[#11161d] px-4 py-3 sm:px-6">
        <div className="min-w-0">
          <div className="flex items-center gap-2.5">
            <h1 data-testid="active-channel-name" className="truncate text-sm font-bold text-[#eef2f6]">
              # {channel.name}
            </h1>
            <span className="shrink-0 font-mono text-[11px] text-[#8b9bb0]">
              {messages.length} 条消息
            </span>
          </div>
          {channel.description && (
            <p className="mt-0.5 truncate text-xs text-[#8b9bb0]">{channel.description}</p>
          )}
        </div>

        <div className="flex items-center gap-2" data-testid="channel-online-strip">
          <span className="text-xs text-[#8b9bb0]">在线 {onlineMembers.length} 人</span>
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

      {/* 消息流（微信式左右气泡：当前自己靠右，队友靠左；Agent 过程动态与移交/合入居中轻量展示） */}
      <div
        data-testid="chat-message-list"
        className="flex-1 space-y-3.5 overflow-y-auto px-4 py-4 sm:px-6"
      >
        {loading && messages.length === 0 ? (
          <div className="py-10 text-center text-xs text-[#8b9bb0]">正在加载频道历史消息...</div>
        ) : messages.length === 0 ? (
          <div className="mx-auto my-8 max-w-md rounded-2xl border border-dashed border-white/10 bg-[#161c24]/60 p-6 text-center">
            <div className="mx-auto flex h-10 w-10 items-center justify-center rounded-xl bg-emerald-500/15 text-emerald-300">
              <ChatEmptyIcon className="h-5 w-5" />
            </div>
            <div className="mt-2.5 text-sm font-semibold text-[#eef2f6]">
              欢迎来到 #{channel.name}
            </div>
            <p className="mt-1.5 text-xs leading-relaxed text-[#9aa7b8]">
              在下方输入消息即可向所有在线窗口实时广播；输入{' '}
              <span className="font-mono text-emerald-300">@</span> 或点击「引用文件」可直接嵌入共享文件卡片。
            </p>
          </div>
        ) : (
          displayItems.map((item) => {
            // ===== A. Agent 触发动态：单条居中轻量行，连续多轮自动折叠合并为 1 行 =====
            if (item.kind === 'agent_batch') {
              const renderCompactAgentRow = (msg: ChatMessage, nested = false) => {
                const card = msg.agentCard!;
                const sender = findMember(msg.senderId);
                const senderColor = sender?.avatarColor ?? '#60a5fa';
                const summaryOpen = Boolean(expandedAgentRuns[card.runId]);
                const statusText =
                  card.status === 'completed'
                    ? '已完成'
                    : card.status === 'canceled'
                      ? '已取消'
                      : '执行失败';
                const statusCls =
                  card.status === 'completed'
                    ? 'text-[#9aa7b8]'
                    : card.status === 'canceled'
                      ? 'text-amber-200'
                      : 'text-rose-300';

                return (
                  <div
                    key={msg.id}
                    data-testid={`chat-msg-${msg.id}`}
                    className={
                      nested
                        ? 'rounded-lg bg-black/20 px-3 py-2 text-xs'
                        : 'group w-full max-w-2xl rounded-xl bg-white/[0.035] px-3.5 py-2 text-xs'
                    }
                  >
                    <div
                      data-testid={`agent-summary-card-${card.runId}`}
                      className="flex flex-wrap items-center justify-between gap-x-3 gap-y-1.5"
                    >
                      <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-0.5 text-[#c9d4e3]">
                        <AgentSparkIcon className="h-3.5 w-3.5 shrink-0 text-violet-300" />
                        <span className="font-semibold text-[#eef2f6]">{card.sessionTitle}</span>
                        <span className="text-[11px] text-[#8b9bb0]">
                          由{' '}
                          <span className="font-medium" style={{ color: senderColor }}>
                            {sender?.name ?? msg.senderId}
                          </span>{' '}
                          触发
                        </span>
                        <span className={`text-[11px] font-medium ${statusCls}`}>
                          {statusText}
                        </span>
                        {card.stepCount > 0 && (
                          <span className="font-mono text-[11px] text-[#8b9bb0]">
                            {card.stepCount} 步
                          </span>
                        )}
                      </div>

                      <div className="flex shrink-0 flex-wrap items-center gap-2">
                        <span className="font-mono text-[11px] text-[#8b9bb0]">
                          {formatDateTime(msg.createdAt)}
                        </span>
                        {card.summary && (
                          <button
                            type="button"
                            data-testid={`toggle-agent-summary-${card.runId}`}
                            onClick={() =>
                              setExpandedAgentRuns((prev) => ({
                                ...prev,
                                [card.runId]: !prev[card.runId],
                              }))
                            }
                            className="rounded px-1.5 py-0.5 text-[11px] text-[#a7b4c6] transition hover:bg-white/10 hover:text-white"
                          >
                            {summaryOpen ? '收起摘要 ▴' : '展开摘要 ▾'}
                          </button>
                        )}
                        <button
                          type="button"
                          data-testid={`reply-msg-${msg.id}`}
                          onClick={() => setReplyTarget(msg)}
                          className="rounded px-1.5 py-0.5 text-[11px] text-[#8b9bb0] transition hover:bg-white/10 hover:text-white focus:opacity-100 sm:opacity-0 sm:group-hover:opacity-100"
                        >
                          回复
                        </button>
                        <button
                          type="button"
                          data-testid={`open-agent-session-card-${card.sessionId}`}
                          onClick={() => onOpenAgentSession(card.sessionId)}
                          className="rounded-md bg-violet-500/18 px-2.5 py-1 text-[11px] font-medium text-violet-200 transition hover:bg-violet-500/30"
                        >
                          进入会话
                        </button>
                      </div>
                    </div>

                    {card.summary && summaryOpen && (
                      <div className="mt-2.5 border-t border-white/[0.07] pt-2.5 pl-0 sm:pl-5">
                        <MarkdownContent content={card.summary} compact className="max-w-none" />
                      </div>
                    )}
                  </div>
                );
              };

              // 单条动态：直接渲染 1 行居中轻动态条
              if (item.msgs.length === 1) {
                return (
                  <article key={item.id} className="flex justify-center py-0.5">
                    {renderCompactAgentRow(item.msgs[0], false)}
                  </article>
                );
              }

              // 连续多轮动态：默认合并折成 1 行，展开后再逐轮按需看摘要
              const batchOpen = Boolean(expandedAgentBatches[item.id]);
              const latestMsg = item.msgs[item.msgs.length - 1];
              const latestCard = latestMsg.agentCard!;
              const sessionIds = Array.from(
                new Set(item.msgs.map((m) => m.agentCard!.sessionId)),
              );
              const singleSession = sessionIds.length === 1;
              const actorIds = Array.from(new Set(item.msgs.map((m) => m.senderId)));
              const actorNames = actorIds
                .slice(0, 2)
                .map((id) => findMember(id)?.name ?? id)
                .join('、');
              const actorSuffix = actorIds.length > 2 ? ` 等 ${actorIds.length} 人` : '';
              const latestStatusText =
                latestCard.status === 'completed'
                  ? '已完成'
                  : latestCard.status === 'canceled'
                    ? '已取消'
                    : '执行失败';
              const latestStatusCls =
                latestCard.status === 'completed'
                  ? 'text-[#9aa7b8]'
                  : latestCard.status === 'canceled'
                    ? 'text-amber-200'
                    : 'text-rose-300';

              return (
                <article
                  key={item.id}
                  data-testid={`agent-batch-${item.id}`}
                  className="flex justify-center py-0.5"
                >
                  <div className="w-full max-w-2xl rounded-xl bg-white/[0.035] px-3.5 py-2 text-xs">
                    <div className="flex flex-wrap items-center justify-between gap-x-3 gap-y-1.5">
                      <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-0.5 text-[#c9d4e3]">
                        <AgentSparkIcon className="h-3.5 w-3.5 shrink-0 text-violet-300" />
                        <span className="font-semibold text-[#eef2f6]">
                          {singleSession
                            ? latestCard.sessionTitle
                            : `Agent 动态（${sessionIds.length} 个会话）`}
                        </span>
                        <span className="text-[11px] text-[#9aa7b8]">
                          {actorNames}
                          {actorSuffix} 连续运行{' '}
                          <strong className="font-mono text-[#eef2f6]">{item.msgs.length}</strong>{' '}
                          轮
                        </span>
                        <span className={`text-[11px] font-medium ${latestStatusCls}`}>
                          最新：{latestStatusText}
                        </span>
                      </div>

                      <div className="flex shrink-0 flex-wrap items-center gap-2">
                        <span className="font-mono text-[11px] text-[#8b9bb0]">
                          {formatDateTime(latestMsg.createdAt)}
                        </span>
                        <button
                          type="button"
                          data-testid={`toggle-agent-batch-${item.id}`}
                          onClick={() =>
                            setExpandedAgentBatches((prev) => ({
                              ...prev,
                              [item.id]: !prev[item.id],
                            }))
                          }
                          className="rounded px-2 py-0.5 text-[11px] font-medium text-[#c9d4e3] transition hover:bg-white/10 hover:text-white"
                        >
                          {batchOpen ? `收起 ${item.msgs.length} 轮 ▴` : `展开 ${item.msgs.length} 轮 ▾`}
                        </button>
                        {singleSession && (
                          <button
                            type="button"
                            data-testid={`open-agent-session-card-${latestCard.sessionId}`}
                            onClick={() => onOpenAgentSession(latestCard.sessionId)}
                            className="rounded-md bg-violet-500/18 px-2.5 py-1 text-[11px] font-medium text-violet-200 transition hover:bg-violet-500/30"
                          >
                            进入会话
                          </button>
                        )}
                      </div>
                    </div>

                    {batchOpen && (
                      <div className="mt-2.5 space-y-1.5 border-t border-white/[0.07] pt-2">
                        {item.msgs.map((m) => renderCompactAgentRow(m, true))}
                      </div>
                    )}
                  </div>
                </article>
              );
            }

            // ===== B. 常规消息 / 移交 / ChangeSet 合入 =====
            const msg = item.msg;
            const sender = findMember(msg.senderId);
            const senderColor = sender?.avatarColor ?? '#60a5fa';
            const isMine = msg.senderId === activeOperator;
            const replyAuthor = msg.replyTo ? findMember(msg.replyTo.senderId) : undefined;

            // ===== 1. 系统通知：控制权移交（居中轻量条，不再挂在成员头像下） =====
            if (msg.handoffCard) {
              const fromMember = findMember(msg.handoffCard.fromMemberId);
              const toMember = findMember(msg.handoffCard.toMemberId);
              const kindText =
                msg.handoffCard.kind === 'transfer'
                  ? '主动移交'
                  : msg.handoffCard.kind === 'takeover_offline'
                    ? '离线接管'
                    : msg.handoffCard.kind === 'takeover_owner'
                      ? '管理员收回'
                      : '审批移交';

              return (
                <article
                  key={msg.id}
                  data-testid={`chat-msg-${msg.id}`}
                  className="flex justify-center py-0.5"
                >
                  <div
                    data-testid={`agent-handoff-card-${msg.handoffCard.handoffId}`}
                    className="w-full max-w-2xl rounded-xl bg-white/[0.035] px-3.5 py-2 text-xs"
                  >
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1 text-[#d4dde8]">
                        <HandoffIcon className="h-3.5 w-3.5 shrink-0 text-amber-300" />
                        <span className="font-semibold text-[#eef2f6]">
                          {msg.handoffCard.sessionTitle}
                        </span>
                        <span className="text-[11px] font-medium text-amber-200">{kindText}</span>
                        <span className="text-[#8b9bb0]">·</span>
                        <span>
                          控制权已由{' '}
                          <strong style={{ color: fromMember?.avatarColor ?? '#fcd34d' }}>
                            {fromMember?.name ?? msg.handoffCard.fromMemberId}
                          </strong>{' '}
                          移交给{' '}
                          <strong style={{ color: toMember?.avatarColor ?? '#34d399' }}>
                            {toMember?.name ?? msg.handoffCard.toMemberId}
                          </strong>
                        </span>
                      </div>

                      <div className="flex shrink-0 items-center gap-2">
                        <span className="font-mono text-[11px] text-[#8b9bb0]">
                          {formatDateTime(msg.createdAt)}
                        </span>
                        <button
                          type="button"
                          data-testid={`open-handoff-session-${msg.handoffCard.sessionId}`}
                          onClick={() => onOpenAgentSession(msg.handoffCard!.sessionId)}
                          className="rounded-md bg-amber-400/18 px-2.5 py-1 text-[11px] font-medium text-amber-200 transition hover:bg-amber-400/30"
                        >
                          进入会话
                        </button>
                      </div>
                    </div>

                    {msg.handoffCard.reason && (
                      <p className="mt-1.5 pl-5 break-words text-[11.5px] leading-relaxed text-[#a7b4c6]">
                        说明：{msg.handoffCard.reason}
                      </p>
                    )}
                  </div>
                </article>
              );
            }

            // ===== 2. 系统通知：ChangeSet 已合入（居中轻量条） =====
            if (msg.changesetCard) {
              const committer = findMember(msg.changesetCard.committedBy);
              return (
                <article
                  key={msg.id}
                  data-testid={`chat-msg-${msg.id}`}
                  className="flex justify-center py-0.5"
                >
                  <div
                    data-testid={`agent-changeset-card-${msg.changesetCard.changesetId}`}
                    className="w-full max-w-2xl rounded-xl bg-emerald-500/[0.06] px-3.5 py-2 text-xs"
                  >
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1">
                        <PackageIcon className="h-3.5 w-3.5 shrink-0 text-emerald-300" />
                        <span className="font-semibold text-[#eef2f6]">
                          {msg.changesetCard.sessionTitle}
                        </span>
                        <span className="text-[11px] font-medium text-emerald-300">
                          ChangeSet 已合入
                        </span>
                        <span className="flex items-center gap-1.5 font-mono text-[11px]">
                          {msg.changesetCard.addedCount > 0 && (
                            <span className="text-emerald-300">+{msg.changesetCard.addedCount}</span>
                          )}
                          {msg.changesetCard.modifiedCount > 0 && (
                            <span className="text-sky-200">~{msg.changesetCard.modifiedCount}</span>
                          )}
                          {msg.changesetCard.deletedCount > 0 && (
                            <span className="text-rose-300">-{msg.changesetCard.deletedCount}</span>
                          )}
                        </span>
                      </div>

                      <div className="flex shrink-0 items-center gap-2">
                        <span className="font-mono text-[11px] text-[#8b9bb0]">
                          {formatDateTime(msg.createdAt)}
                        </span>
                        <button
                          type="button"
                          data-testid={`open-changeset-session-${msg.changesetCard.sessionId}`}
                          onClick={() => onOpenAgentSession(msg.changesetCard!.sessionId)}
                          className="rounded-md bg-emerald-400/18 px-2.5 py-1 text-[11px] font-medium text-emerald-200 transition hover:bg-emerald-400/30"
                        >
                          进入会话
                        </button>
                      </div>
                    </div>

                    <p className="mt-1.5 pl-5 text-xs leading-relaxed text-[#d4dde8]">
                      由{' '}
                      <strong style={{ color: committer?.avatarColor ?? '#34d399' }}>
                        {committer?.name ?? msg.changesetCard.committedBy}
                      </strong>{' '}
                      审查并原子合入主工作空间
                      {msg.changesetCard.summary ? `：${msg.changesetCard.summary}` : ''}
                    </p>

                    {msg.changesetCard.filePaths && msg.changesetCard.filePaths.length > 0 && (
                      <div className="mt-2 flex flex-wrap gap-1.5 pl-5">
                        {msg.changesetCard.filePaths.slice(0, 6).map((fp) => (
                          <span
                            key={fp}
                            className="rounded bg-white/[0.06] px-2 py-0.5 font-mono text-[11px] text-[#c9d4e3]"
                          >
                            {fp}
                          </span>
                        ))}
                        {msg.changesetCard.filePaths.length > 6 && (
                          <span className="rounded bg-white/8 px-1.5 py-0.5 text-[11px] text-[#a7b4c6]">
                            +{msg.changesetCard.filePaths.length - 6} 项
                          </span>
                        )}
                      </div>
                    )}
                  </div>
                </article>
              );
            }

            // ===== 3. 普通成员消息：当前自己靠右，其他队友靠左（保持纯文本不走 Markdown） =====
            return (
              <article
                key={msg.id}
                data-testid={`chat-msg-${msg.id}`}
                data-side={isMine ? 'right' : 'left'}
                className={`group flex items-start gap-2.5 ${isMine ? 'flex-row-reverse' : ''}`}
              >
                <span
                  title={sender?.name ?? msg.senderId}
                  className="mt-0.5 flex h-8 w-8 shrink-0 items-center justify-center rounded-lg text-xs font-bold text-[#090d12]"
                  style={{ backgroundColor: senderColor }}
                >
                  {(sender?.name ?? msg.senderId).slice(0, 1)}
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
                      style={{ color: senderColor }}
                    >
                      {sender?.name ?? msg.senderId}
                    </span>
                    {isMine && (
                      <span
                        className="rounded px-1.5 py-0.2 text-[11px] font-semibold"
                        style={{
                          backgroundColor: hexToRgba(senderColor, 0.2),
                          color: senderColor,
                        }}
                      >
                        我
                      </span>
                    )}
                    <span className="font-mono text-[11px] text-[#8b9bb0]">
                      {formatDateTime(msg.createdAt)}
                    </span>
                    <button
                      type="button"
                      data-testid={`reply-msg-${msg.id}`}
                      onClick={() => setReplyTarget(msg)}
                      className="rounded px-1.5 py-0.5 text-[11px] text-[#8b9bb0] transition hover:bg-white/10 hover:text-white focus:opacity-100 sm:opacity-0 sm:group-hover:opacity-100"
                    >
                      回复
                    </button>
                  </div>

                  {/* 微信气泡体 */}
                  <div
                    className={`w-fit max-w-full rounded-2xl px-3.5 py-2.5 text-left ${
                      isMine ? 'rounded-tr-sm' : 'rounded-tl-sm border border-white/10 bg-[#151c25]'
                    }`}
                    style={
                      isMine
                        ? {
                            backgroundColor: hexToRgba(senderColor, 0.14),
                            boxShadow: `inset 0 0 0 1px ${hexToRgba(senderColor, 0.34)}`,
                          }
                        : undefined
                    }
                  >
                    {/* 回复引用条 */}
                    {msg.replyTo && (
                      <div className="mb-2 rounded-r-md border-l-2 border-sky-400/60 bg-black/20 px-2.5 py-1.5 text-xs leading-relaxed text-[#a7b4c6]">
                        <span className="font-semibold text-sky-300">
                          回复 {replyAuthor?.name ?? msg.replyTo.senderId}：
                        </span>
                        <span className="ml-1 break-all">
                          {msg.replyTo.content || '（文件引用消息）'}
                        </span>
                      </div>
                    )}

                    {/* 普通成员纯文本正文 */}
                    {msg.content && (
                      <div className="whitespace-pre-wrap break-words text-[13.5px] leading-[1.65] text-[#eef2f6]">
                        {msg.content}
                      </div>
                    )}

                    {/* 共享文件引用条（双入口：动态最新 + 发送时快照） */}
                    {msg.fileRefs && msg.fileRefs.length > 0 && (
                      <div className={`${msg.content ? 'mt-2.5' : ''} flex flex-wrap gap-2`}>
                        {msg.fileRefs.map((ref) => {
                          const currentLatest = latestVersionMap.get(ref.path.toLowerCase());
                          const hasNewer =
                            currentLatest !== undefined && currentLatest > ref.version;

                          return (
                            <div
                              key={`${ref.path}@v${ref.version}`}
                              data-testid={`file-ref-card-${ref.path}`}
                              className="flex flex-wrap items-center gap-2.5 rounded-lg bg-[#0d1219]/85 px-3 py-2 text-xs ring-1 ring-white/10"
                            >
                              <div className="flex min-w-0 flex-wrap items-center gap-1.5">
                                <FileDocIcon className="h-3.5 w-3.5 shrink-0 text-sky-300" />
                                <span className="font-mono font-semibold text-[#eef2f6]">
                                  {ref.path}
                                </span>
                                <span className="font-mono text-[11px] text-[#9aa7b8]">
                                  发送时 v{ref.version}
                                </span>
                                {hasNewer && (
                                  <span className="font-mono text-[11px] text-emerald-300">
                                    现最新 v{currentLatest}
                                  </span>
                                )}
                              </div>

                              <div className="flex items-center gap-1.5">
                                <button
                                  type="button"
                                  data-testid={`ref-open-latest-${ref.path}`}
                                  onClick={() => onOpenFileLatest(ref.path)}
                                  className="rounded-md bg-emerald-400/15 px-2.5 py-1 text-xs font-medium text-emerald-300 transition hover:bg-emerald-400/25"
                                >
                                  打开最新版
                                </button>
                                <button
                                  type="button"
                                  data-testid={`ref-open-snapshot-${ref.path}-v${ref.version}`}
                                  onClick={() => onOpenFileSnapshot(ref.path, ref.version)}
                                  className="rounded-md bg-white/[0.06] px-2.5 py-1 text-xs font-medium text-[#c9d4e3] transition hover:bg-white/12 hover:text-white"
                                >
                                  看 v{ref.version} 快照
                                </button>
                              </div>
                            </div>
                          );
                        })}
                      </div>
                    )}
                  </div>
                </div>
              </article>
            );
          })
        )}
        <div ref={bottomRef} />
      </div>

      {/* 底部输入区 */}
      <div className="relative border-t border-white/10 bg-[#11161d] px-4 py-3 sm:px-6">
        {/* 文件引用选择器浮层 */}
        {pickerOpen && (
          <div
            data-testid="file-ref-picker"
            className="absolute right-4 bottom-full left-4 z-20 mb-2 max-h-60 overflow-hidden rounded-xl border border-emerald-400/35 bg-[#11161d] shadow-2xl sm:right-6 sm:left-6"
          >
            <div className="flex items-center justify-between border-b border-white/10 px-3 py-2">
              <input
                type="text"
                data-testid="file-ref-search"
                value={pickerFilter}
                onChange={(e) => setPickerFilter(e.target.value)}
                placeholder="搜索共享文件以插入引用（最多 5 个）..."
                autoFocus
                className="flex-1 bg-transparent text-base text-white outline-none placeholder:text-[#8b9bb0] sm:text-xs"
              />
              <button
                type="button"
                onClick={() => setPickerOpen(false)}
                className="ml-2 text-xs text-[#a7b4c6] hover:text-white"
              >
                ✕
              </button>
            </div>
            <div className="max-h-44 overflow-y-auto p-1.5">
              {filteredFiles.length === 0 ? (
                <div className="py-4 text-center text-xs text-[#8b9bb0]">暂无可引用的共享文件</div>
              ) : (
                filteredFiles.map((item) => {
                  const chosen = selectedRefs.some(
                    (x) => x.path.toLowerCase() === item.path.toLowerCase(),
                  );
                  return (
                    <button
                      key={item.path}
                      type="button"
                      data-testid={`pick-file-ref-${item.path}`}
                      onClick={() => handleToggleRef(item)}
                      className={`flex w-full items-center justify-between rounded-lg px-2.5 py-1.5 text-left text-xs transition ${
                        chosen
                          ? 'bg-emerald-500/15 text-emerald-200'
                          : 'text-[#d4dde8] hover:bg-white/8'
                      }`}
                    >
                      <span className="flex min-w-0 items-center gap-1.5 truncate font-mono">
                        <FileDocIcon className="h-3.5 w-3.5 shrink-0 text-sky-300" />
                        <span className="truncate">{item.path}</span>
                      </span>
                      <span className="ml-2 shrink-0 rounded bg-white/8 px-1.5 py-0.5 font-mono text-[11px] text-[#a7b4c6]">
                        v{item.version} {chosen ? '✓' : ''}
                      </span>
                    </button>
                  );
                })
              )}
            </div>
          </div>
        )}

        {/* 待回复提示条 */}
        {replyTarget && (
          <div className="mb-2 flex items-center justify-between rounded-lg border-l-2 border-sky-400/60 bg-sky-500/10 px-3 py-1.5 text-xs text-sky-200">
            <span className="truncate">
              正在回复 <strong>{findMember(replyTarget.senderId)?.name ?? replyTarget.senderId}</strong>：
              {replyTarget.content || '（文件引用消息）'}
            </span>
            <button
              type="button"
              onClick={() => setReplyTarget(null)}
              className="ml-3 shrink-0 text-xs text-sky-300 hover:underline"
            >
              取消回复
            </button>
          </div>
        )}

        {/* 已选待发文件引用 chips */}
        {selectedRefs.length > 0 && (
          <div className="mb-2 flex flex-wrap gap-1.5">
            {selectedRefs.map((ref) => (
              <span
                key={ref.path}
                className="inline-flex items-center gap-1.5 rounded-full border border-emerald-400/35 bg-emerald-500/12 px-2.5 py-0.5 font-mono text-[11px] text-emerald-200"
              >
                <span className="inline-flex items-center gap-1">
                  <FileDocIcon className="h-3 w-3 shrink-0 text-emerald-300" />
                  <span>
                    {ref.path} (v{ref.version})
                  </span>
                </span>
                <button
                  type="button"
                  onClick={() =>
                    setSelectedRefs((prev) => prev.filter((x) => x.path !== ref.path))
                  }
                  className="text-emerald-300 hover:text-white"
                >
                  ✕
                </button>
              </span>
            ))}
          </div>
        )}

        <div className="flex items-end gap-2">
          <button
            type="button"
            data-testid="btn-attach-file-ref"
            onClick={() => setPickerOpen((v) => !v)}
            title="引用工作空间共享文件（也可直接输入 @）"
            className="shrink-0 rounded-lg border border-white/15 bg-[#161c24] px-2.5 py-2 text-xs font-medium text-[#eef2f6] transition hover:border-emerald-400/50 hover:bg-[#1c2430] sm:px-3"
          >
            <span className="hidden sm:inline">@ 引用文件</span>
            <span className="sm:hidden">@ 文件</span>
          </button>

          <textarea
            data-testid="chat-message-input"
            rows={2}
            value={content}
            onChange={(e) => setContent(e.target.value)}
            onKeyDown={handleKeyDown}
            placeholder={`发消息到 #${channel.name}（@ 引用文件）`}
            className="min-h-[44px] flex-1 resize-none rounded-xl border border-white/12 bg-[#090d12] px-3.5 py-2 text-base leading-relaxed text-[#eef2f6] outline-none placeholder:text-[#8b9bb0] focus:border-emerald-400/50 sm:text-[13px]"
          />

          <button
            type="button"
            data-testid="btn-send-message"
            disabled={sending || (!content.trim() && selectedRefs.length === 0)}
            onClick={() => void handleSubmit()}
            className="shrink-0 rounded-xl bg-emerald-400 px-4 py-2.5 text-xs font-bold text-[#052318] transition hover:brightness-110 disabled:opacity-45"
          >
            {sending ? '发送中...' : '发送'}
          </button>
        </div>
      </div>
    </div>
  );
}
