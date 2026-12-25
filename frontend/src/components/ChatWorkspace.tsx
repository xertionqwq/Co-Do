import { useEffect, useMemo, useRef, useState, type KeyboardEvent } from 'react';
import {
  formatDateTime,
  type ChannelInfo,
  type ChatMessage,
  type MemberInfo,
  type OnlineMember,
  type TreeNode,
} from '../api/client';

interface FlatFileItem {
  path: string;
  name: string;
  version: number;
}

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
  const bottomRef = useRef<HTMLDivElement | null>(null);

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
      <div className="flex flex-1 items-center justify-center p-6 text-sm text-[#697689]">
        请先在左侧选择一个讨论频道
      </div>
    );
  }

  return (
    <div className="flex min-h-0 flex-1 flex-col overflow-hidden">
      {/* 频道头栏 */}
      <div className="flex flex-wrap items-center justify-between gap-3 border-b border-white/10 bg-[#11161d] px-5 py-3">
        <div className="min-w-0">
          <div className="flex items-center gap-2">
            <h1 data-testid="active-channel-name" className="truncate text-sm font-bold text-[#eef2f6]">
              # {channel.name}
            </h1>
            <span className="rounded-full border border-white/10 bg-[#161c24] px-2 py-0.5 font-mono text-[10px] text-[#9aa7b8]">
              {messages.length} 条消息
            </span>
          </div>
          {channel.description && (
            <p className="mt-0.5 truncate text-xs text-[#697689]">{channel.description}</p>
          )}
        </div>

        <div className="flex items-center gap-2" data-testid="channel-online-strip">
          <span className="text-[11px] text-[#697689]">在线 {onlineMembers.length} 人</span>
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

      {/* 消息流 */}
      <div
        data-testid="chat-message-list"
        className="flex-1 space-y-3 overflow-y-auto px-5 py-4"
      >
        {loading && messages.length === 0 ? (
          <div className="py-10 text-center text-xs text-[#697689]">正在加载频道历史消息...</div>
        ) : messages.length === 0 ? (
          <div className="mx-auto my-8 max-w-md rounded-2xl border border-dashed border-white/10 bg-[#161c24]/60 p-6 text-center">
            <div className="text-xl">💬</div>
            <div className="mt-2 text-sm font-semibold text-[#eef2f6]">
              欢迎来到 #{channel.name}
            </div>
            <p className="mt-1 text-xs leading-relaxed text-[#697689]">
              在下方输入消息即可向所有在线窗口实时广播；输入 <span className="font-mono text-emerald-300">@</span> 或点击「引用文件」可直接嵌入共享文件卡片。
            </p>
          </div>
        ) : (
          messages.map((msg) => {
            const sender = findMember(msg.senderId);
            const isMine = msg.senderId === activeOperator;
            const replyAuthor = msg.replyTo ? findMember(msg.replyTo.senderId) : undefined;

            return (
              <article
                key={msg.id}
                data-testid={`chat-msg-${msg.id}`}
                className={`group rounded-xl border p-3.5 transition ${
                  isMine
                    ? 'border-emerald-400/20 bg-[#142026]'
                    : 'border-white/8 bg-[#161c24]'
                }`}
              >
                <div className="flex items-start justify-between gap-2">
                  <div className="flex items-center gap-2">
                    <span
                      className="flex h-6 w-6 shrink-0 items-center justify-center rounded-md text-xs font-bold text-[#090d12]"
                      style={{ backgroundColor: sender?.avatarColor ?? '#60a5fa' }}
                    >
                      {(sender?.name ?? msg.senderId).slice(0, 1)}
                    </span>
                    <span className="text-xs font-bold text-[#eef2f6]">
                      {sender?.name ?? msg.senderId}
                    </span>
                    {isMine && (
                      <span className="rounded bg-emerald-500/15 px-1.5 py-0.5 text-[10px] text-emerald-300">
                        我
                      </span>
                    )}
                    <span className="text-[11px] text-[#697689]">
                      {formatDateTime(msg.createdAt)}
                    </span>
                  </div>

                  <button
                    type="button"
                    data-testid={`reply-msg-${msg.id}`}
                    onClick={() => setReplyTarget(msg)}
                    className="rounded px-2 py-0.5 text-[11px] text-[#697689] opacity-0 transition hover:bg-white/10 hover:text-white group-hover:opacity-100"
                  >
                    回复
                  </button>
                </div>

                {/* 回复引用条 */}
                {msg.replyTo && (
                  <div className="mt-2 rounded-lg border-l-2 border-sky-400/60 bg-[#0d1117]/70 px-2.5 py-1.5 text-[11px] text-[#9aa7b8]">
                    <span className="font-semibold text-sky-300">
                      回复 {replyAuthor?.name ?? msg.replyTo.senderId}：
                    </span>
                    <span className="ml-1 break-all">
                      {msg.replyTo.content || '（文件引用消息）'}
                    </span>
                  </div>
                )}

                {/* 正文（若带有 agentCard / handoffCard，用轻量状态卡替代普通正文避免冗余） */}
                {msg.agentCard ? (
                  <div
                    data-testid={`agent-summary-card-${msg.agentCard.runId}`}
                    className="mt-2 rounded-xl border border-violet-400/30 bg-[#121723] p-3 text-xs"
                  >
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <div className="flex items-center gap-2">
                        <span>🤖</span>
                        <span className="font-bold text-[#eef2f6]">
                          {msg.agentCard.sessionTitle}
                        </span>
                        <span
                          className={`rounded-full px-2 py-0.5 text-[10px] font-semibold ${
                            msg.agentCard.status === 'completed'
                              ? 'bg-emerald-500/15 text-emerald-300'
                              : msg.agentCard.status === 'canceled'
                                ? 'bg-amber-500/15 text-amber-200'
                                : 'bg-rose-500/15 text-rose-200'
                          }`}
                        >
                          {msg.agentCard.status === 'completed'
                            ? '已完成'
                            : msg.agentCard.status === 'canceled'
                              ? '已取消'
                              : '执行失败'}
                        </span>
                        {msg.agentCard.stepCount > 0 && (
                          <span className="font-mono text-[10px] text-[#9aa7b8]">
                            {msg.agentCard.stepCount} 步
                          </span>
                        )}
                      </div>
                      <button
                        type="button"
                        data-testid={`open-agent-session-card-${msg.agentCard.sessionId}`}
                        onClick={() => onOpenAgentSession(msg.agentCard!.sessionId)}
                        className="rounded-md bg-violet-500/20 px-2.5 py-1 text-[11px] font-semibold text-violet-200 transition hover:bg-violet-500/30"
                      >
                        查看 Agent 会话
                      </button>
                    </div>
                    {msg.agentCard.summary && (
                      <p className="mt-1.5 whitespace-pre-wrap break-words text-[12px] leading-relaxed text-[#c9d4e3]">
                        {msg.agentCard.summary}
                      </p>
                    )}
                  </div>
                ) : msg.handoffCard ? (
                  <div
                    data-testid={`agent-handoff-card-${msg.handoffCard.handoffId}`}
                    className="mt-2 rounded-xl border border-amber-400/30 bg-[#1a1813] p-3 text-xs"
                  >
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <div className="flex flex-wrap items-center gap-2">
                        <span>🤝</span>
                        <span className="font-bold text-[#eef2f6]">
                          {msg.handoffCard.sessionTitle}
                        </span>
                        <span className="rounded-full bg-amber-500/15 px-2 py-0.5 text-[10px] font-semibold text-amber-200">
                          {msg.handoffCard.kind === 'transfer'
                            ? '主动移交'
                            : msg.handoffCard.kind === 'takeover_offline'
                              ? '离线接管'
                              : msg.handoffCard.kind === 'takeover_owner'
                                ? '管理员收回'
                                : '审批移交'}
                        </span>
                      </div>
                      <button
                        type="button"
                        data-testid={`open-handoff-session-${msg.handoffCard.sessionId}`}
                        onClick={() => onOpenAgentSession(msg.handoffCard!.sessionId)}
                        className="rounded-md bg-amber-400/20 px-2.5 py-1 text-[11px] font-semibold text-amber-200 transition hover:bg-amber-400/30"
                      >
                        查看 Agent 会话
                      </button>
                    </div>
                    <p className="mt-1.5 text-[12px] leading-relaxed text-[#e6edf5]">
                      控制权已由{' '}
                      <strong className="text-amber-200">
                        {findMember(msg.handoffCard.fromMemberId)?.name ?? msg.handoffCard.fromMemberId}
                      </strong>{' '}
                      移交给{' '}
                      <strong className="text-emerald-300">
                        {findMember(msg.handoffCard.toMemberId)?.name ?? msg.handoffCard.toMemberId}
                      </strong>
                    </p>
                    {msg.handoffCard.reason && (
                      <p className="mt-1 break-words text-[11px] text-[#9aa7b8]">
                        说明：{msg.handoffCard.reason}
                      </p>
                    )}
                  </div>
                ) : msg.changesetCard ? (
                  <div
                    data-testid={`agent-changeset-card-${msg.changesetCard.changesetId}`}
                    className="mt-2 rounded-xl border border-emerald-400/35 bg-[#101c1a] p-3 text-xs"
                  >
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <div className="flex flex-wrap items-center gap-2">
                        <span>📦</span>
                        <span className="font-bold text-[#eef2f6]">
                          {msg.changesetCard.sessionTitle}
                        </span>
                        <span className="rounded-full bg-emerald-500/20 px-2 py-0.5 text-[10px] font-semibold text-emerald-200">
                          ChangeSet 已合入
                        </span>
                        {msg.changesetCard.addedCount > 0 && (
                          <span className="rounded bg-emerald-500/15 px-1.5 py-0.5 font-mono text-[10px] text-emerald-300">
                            +{msg.changesetCard.addedCount} 新增
                          </span>
                        )}
                        {msg.changesetCard.modifiedCount > 0 && (
                          <span className="rounded bg-sky-500/15 px-1.5 py-0.5 font-mono text-[10px] text-sky-200">
                            ~{msg.changesetCard.modifiedCount} 修改
                          </span>
                        )}
                        {msg.changesetCard.deletedCount > 0 && (
                          <span className="rounded bg-rose-500/15 px-1.5 py-0.5 font-mono text-[10px] text-rose-300">
                            -{msg.changesetCard.deletedCount} 删除
                          </span>
                        )}
                      </div>
                      <button
                        type="button"
                        data-testid={`open-changeset-session-${msg.changesetCard.sessionId}`}
                        onClick={() => onOpenAgentSession(msg.changesetCard!.sessionId)}
                        className="rounded-md bg-emerald-400/20 px-2.5 py-1 text-[11px] font-semibold text-emerald-200 transition hover:bg-emerald-400/30"
                      >
                        查看 Agent 会话
                      </button>
                    </div>
                    <p className="mt-1.5 text-[12px] leading-relaxed text-[#e6edf5]">
                      由{' '}
                      <strong className="text-emerald-300">
                        {findMember(msg.changesetCard.committedBy)?.name ??
                          msg.changesetCard.committedBy}
                      </strong>{' '}
                      审查并原子合入主工作空间
                      {msg.changesetCard.summary ? `：${msg.changesetCard.summary}` : ''}
                    </p>
                    {msg.changesetCard.filePaths && msg.changesetCard.filePaths.length > 0 && (
                      <div className="mt-2 flex flex-wrap gap-1.5">
                        {msg.changesetCard.filePaths.slice(0, 6).map((fp) => (
                          <span
                            key={fp}
                            className="rounded border border-white/10 bg-[#0d1117] px-2 py-0.5 font-mono text-[10px] text-[#c9d4e3]"
                          >
                            {fp}
                          </span>
                        ))}
                        {msg.changesetCard.filePaths.length > 6 && (
                          <span className="rounded bg-white/8 px-1.5 py-0.5 text-[10px] text-[#9aa7b8]">
                            +{msg.changesetCard.filePaths.length - 6} 项
                          </span>
                        )}
                      </div>
                    )}
                  </div>
                ) : (
                  msg.content && (
                    <div className="mt-2 whitespace-pre-wrap break-words text-[13px] leading-relaxed text-[#eef2f6]">
                      {msg.content}
                    </div>
                  )
                )}

                {/* 共享文件引用卡片（双入口：动态最新 + 发送时快照） */}
                {msg.fileRefs && msg.fileRefs.length > 0 && (
                  <div className="mt-2.5 flex flex-wrap gap-2">
                    {msg.fileRefs.map((ref) => {
                      const currentLatest = latestVersionMap.get(ref.path.toLowerCase());
                      const hasNewer =
                        currentLatest !== undefined && currentLatest > ref.version;

                      return (
                        <div
                          key={`${ref.path}@v${ref.version}`}
                          data-testid={`file-ref-card-${ref.path}`}
                          className="flex flex-wrap items-center gap-2 rounded-lg border border-emerald-400/25 bg-[#0d1117] px-3 py-2 text-xs"
                        >
                          <div className="min-w-0">
                            <div className="flex items-center gap-1.5">
                              <span>📄</span>
                              <span className="font-mono font-semibold text-[#eef2f6]">
                                {ref.path}
                              </span>
                              <span className="rounded bg-white/8 px-1.5 py-0.5 font-mono text-[10px] text-[#9aa7b8]">
                                发送时 v{ref.version}
                              </span>
                              {hasNewer && (
                                <span className="rounded bg-emerald-500/15 px-1.5 py-0.5 font-mono text-[10px] text-emerald-300">
                                  现最新 v{currentLatest}
                                </span>
                              )}
                            </div>
                          </div>

                          <div className="flex items-center gap-1.5">
                            <button
                              type="button"
                              data-testid={`ref-open-latest-${ref.path}`}
                              onClick={() => onOpenFileLatest(ref.path)}
                              className="rounded-md bg-emerald-400/15 px-2 py-1 text-[11px] font-semibold text-emerald-300 transition hover:bg-emerald-400/25"
                            >
                              打开最新版
                            </button>
                            <button
                              type="button"
                              data-testid={`ref-open-snapshot-${ref.path}-v${ref.version}`}
                              onClick={() => onOpenFileSnapshot(ref.path, ref.version)}
                              className="rounded-md border border-white/12 bg-[#161c24] px-2 py-1 text-[11px] font-medium text-[#9aa7b8] transition hover:border-amber-400/40 hover:text-amber-200"
                            >
                              看 v{ref.version} 快照
                            </button>
                          </div>
                        </div>
                      );
                    })}
                  </div>
                )}
              </article>
            );
          })
        )}
        <div ref={bottomRef} />
      </div>

      {/* 底部输入区 */}
      <div className="relative border-t border-white/10 bg-[#11161d] px-5 py-3">
        {/* 文件引用选择器浮层 */}
        {pickerOpen && (
          <div
            data-testid="file-ref-picker"
            className="absolute right-5 bottom-full left-5 z-20 mb-2 max-h-60 overflow-hidden rounded-xl border border-emerald-400/35 bg-[#11161d] shadow-2xl"
          >
            <div className="flex items-center justify-between border-b border-white/10 px-3 py-2">
              <input
                type="text"
                data-testid="file-ref-search"
                value={pickerFilter}
                onChange={(e) => setPickerFilter(e.target.value)}
                placeholder="搜索共享文件以插入引用（最多 5 个）..."
                autoFocus
                className="flex-1 bg-transparent text-xs text-white outline-none placeholder:text-[#697689]"
              />
              <button
                type="button"
                onClick={() => setPickerOpen(false)}
                className="ml-2 text-xs text-[#9aa7b8] hover:text-white"
              >
                ✕
              </button>
            </div>
            <div className="max-h-44 overflow-y-auto p-1.5">
              {filteredFiles.length === 0 ? (
                <div className="py-4 text-center text-xs text-[#697689]">暂无可引用的共享文件</div>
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
                          : 'text-[#c9d4e3] hover:bg-white/8'
                      }`}
                    >
                      <span className="truncate font-mono">📄 {item.path}</span>
                      <span className="ml-2 shrink-0 rounded bg-white/8 px-1.5 py-0.5 font-mono text-[10px] text-[#9aa7b8]">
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
          <div className="mb-2 flex items-center justify-between rounded-lg border border-sky-400/30 bg-sky-500/10 px-3 py-1.5 text-xs text-sky-200">
            <span className="truncate">
              正在回复 <strong>{findMember(replyTarget.senderId)?.name ?? replyTarget.senderId}</strong>：
              {replyTarget.content || '（文件引用消息）'}
            </span>
            <button
              type="button"
              onClick={() => setReplyTarget(null)}
              className="ml-3 shrink-0 text-[11px] text-sky-300 hover:underline"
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
                <span>
                  📄 {ref.path} (v{ref.version})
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
            className="shrink-0 rounded-lg border border-white/15 bg-[#161c24] px-3 py-2 text-xs font-medium text-[#eef2f6] transition hover:border-emerald-400/50 hover:bg-[#1c2430]"
          >
            @ 引用文件
          </button>

          <textarea
            data-testid="chat-message-input"
            rows={2}
            value={content}
            onChange={(e) => setContent(e.target.value)}
            onKeyDown={handleKeyDown}
            placeholder={`以 ${findMember(activeOperator)?.name ?? activeOperator} 身份发送到 #${channel.name}（Enter 发送，Shift+Enter 换行，输入 @ 引用共享文件）`}
            className="min-h-[44px] flex-1 resize-none rounded-xl border border-white/12 bg-[#090d12] px-3.5 py-2 text-xs leading-relaxed text-[#eef2f6] outline-none focus:border-emerald-400/50"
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
