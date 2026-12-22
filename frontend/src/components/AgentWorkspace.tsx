import { useEffect, useMemo, useRef, useState, type KeyboardEvent } from 'react';
import {
  formatDateTime,
  type AgentEvent,
  type AgentRun,
  type AgentSession,
  type ChannelInfo,
  type MemberInfo,
  type OnlineMember,
} from '../api/client';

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
  loading: boolean;
  starting: boolean;
  canceling: boolean;
  activeStream: ActiveStreamState | null;
  activeOperator: string;
  members: MemberInfo[];
  onlineMembers: OnlineMember[];
  channels: ChannelInfo[];
  agentProviderLabel: string;
  onStartRun: (sessionId: string, prompt: string) => Promise<boolean>;
  onCancelRun: (runId: string) => Promise<void>;
  onCreateSessionClick: () => void;
  onOpenFileLatest: (path: string) => void;
  onOpenChannel: (channelId: string) => void;
}

const TOOL_LABELS: Record<string, { icon: string; title: string }> = {
  list_files: { icon: '🗂️', title: '列举共享目录' },
  read_file: { icon: '📖', title: '读取共享文件' },
  search_files: { icon: '🔍', title: '搜索文件内容' },
  write_file: { icon: '✏️', title: '写入共享文件' },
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

export function AgentWorkspace({
  session,
  runs,
  events,
  loading,
  starting,
  canceling,
  activeStream,
  activeOperator,
  members,
  onlineMembers,
  channels,
  agentProviderLabel,
  onStartRun,
  onCancelRun,
  onCreateSessionClick,
  onOpenFileLatest,
  onOpenChannel,
}: AgentWorkspaceProps) {
  const [prompt, setPrompt] = useState('');
  const [expandedTools, setExpandedTools] = useState<Record<string, boolean>>({});
  const [expandedReasonings, setExpandedReasonings] = useState<Record<number, boolean>>({});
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

        <div className="flex items-center gap-2">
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

      {/* 非控制者只读围观横幅 */}
      {!isController && (
        <div
          data-testid="agent-readonly-watch-banner"
          className="flex items-center justify-between gap-2 border-b border-sky-400/20 bg-sky-500/10 px-5 py-2 text-xs text-sky-200"
        >
          <span>
            👀 你正在以 <strong>{currentUser?.name ?? activeOperator}</strong> 身份实时围观{' '}
            <strong>{controller?.name ?? session.controllerId}</strong> 的 Agent 会话（只读模式，M4 将开放申请接管控制权）。
          </span>
        </div>
      )}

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
                  onClick={() => setPrompt('请阅读 README.md 并在 docs/agent-note.md 生成一份小组协作笔记')}
                  className="rounded-lg border border-emerald-400/25 bg-emerald-500/10 px-2.5 py-1 text-[11px] text-emerald-200 hover:bg-emerald-500/20"
                >
                  试试：读 README 并生成笔记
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
              const isWriteSuccess =
                ev.toolName === 'write_file' && result && result.toolOk && targetHint && !targetHint.startsWith('关键词:');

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
                      {isWriteSuccess && (
                        <button
                          type="button"
                          data-testid={`agent-open-file-${targetHint}`}
                          onClick={() => onOpenFileLatest(targetHint)}
                          className="rounded-md bg-emerald-400/15 px-2 py-0.5 text-[11px] font-semibold text-emerald-300 transition hover:bg-emerald-400/25"
                        >
                          打开文件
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
                ? `仅当前控制者（${controller?.name ?? session.controllerId}）可发送指令，你当前处于只读围观模式`
                : isRunning
                  ? 'Agent 正在执行中，可随时点击右侧「停止运行」中断...'
                  : '输入任务指令（Enter 发送，Shift+Enter 换行；Agent 可读写共享文件并自动留版本）'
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
    </div>
  );
}
