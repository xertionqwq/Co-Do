import { useCallback, useEffect, useRef, useState } from 'react';
import {
  cancelAgentRun,
  commitAgentChangeset,
  compactAgentSession,
  createAgentHandoffRequest,
  createAgentSession,
  createChannel,
  createFolder,
  deleteFileOrFolder,
  directAgentHandoff,
  discardAgentChangeset,
  fetchAgentChangesets,
  fetchAgentSessionDetail,
  fetchAgentSessions,
  fetchChannelMessages,
  fetchChannels,
  fetchFileContent,
  fetchFileTree,
  fetchFileVersions,
  fetchHealth,
  fetchPresence,
  fetchWorkspace,
  resolveAgentHandoffRequest,
  restoreFileVersion,
  saveTextFile,
  sendChannelMessage,
  startAgentRun,
  uploadFile,
  type AgentChangesetSummary,
  type AgentEvent,
  type AgentHandoffRecord,
  type AgentRun,
  type AgentSession,
  type BatchConflictItem,
  type ChannelInfo,
  type ChatMessage,
  type FileDetail,
  type FileVersion,
  type HealthFetchResult,
  type MemberInfo,
  type OnlineMember,
  type TreeNode,
  type VersionConflictInfo,
  type WorkspaceFetchResult,
} from './api/client';
import {
  WorkspaceWsClient,
  type RealtimeEvent,
  type WsConnectionStatus,
} from './api/wsClient';
import { AgentWorkspace, type ActiveStreamState } from './components/AgentWorkspace';
import { ChatWorkspace } from './components/ChatWorkspace';
import { ConflictModal } from './components/ConflictModal';
import { FileTreeSidebar } from './components/FileTreeSidebar';
import { FileWorkspace } from './components/FileWorkspace';
import { VersionHistoryPanel } from './components/VersionHistoryPanel';

const OPERATOR_STORAGE_KEY = 'codo.tab.operator';

const ROADMAP: Array<{ id: string; label: string; state: 'done' | 'active' | 'next' }> = [
  { id: 'M0', label: '极简活骨架', state: 'done' },
  { id: 'M1', label: '共享文件与版本', state: 'done' },
  { id: 'M2', label: '身份与实时群聊', state: 'done' },
  { id: 'M3', label: 'DeepSeek Agent', state: 'done' },
  { id: 'M4', label: '会话接管与审批', state: 'done' },
  { id: 'M5', label: '隔离副本与审查', state: 'active' },
];

function loadTabOperator(): string {
  try {
    const saved = window.sessionStorage.getItem(OPERATOR_STORAGE_KEY);
    if (saved && saved.trim()) return saved.trim();
  } catch {
    // 忽略受限存储环境错误
  }
  return 'zhangsan';
}

function saveTabOperator(memberId: string): void {
  try {
    window.sessionStorage.setItem(OPERATOR_STORAGE_KEY, memberId);
  } catch {
    // 忽略受限存储环境错误
  }
}

function formatTime(iso: string): string {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  return d.toLocaleTimeString('zh-CN', { hour12: false });
}

function findFirstFile(nodes: TreeNode[]): string | null {
  for (const n of nodes) {
    if (n.type === 'file') return n.path;
  }
  for (const n of nodes) {
    if (n.type === 'dir' && n.children) {
      const nested = findFirstFile(n.children);
      if (nested) return nested;
    }
  }
  return null;
}

function mergeMessages(existing: ChatMessage[], incoming: ChatMessage[]): ChatMessage[] {
  const byId = new Map<number, ChatMessage>();
  for (const m of existing) byId.set(m.id, m);
  for (const m of incoming) byId.set(m.id, m);
  return Array.from(byId.values()).sort((a, b) => a.id - b.id);
}

function mergeAgentEvents(existing: AgentEvent[], incoming: AgentEvent[]): AgentEvent[] {
  const byId = new Map<number, AgentEvent>();
  for (const ev of existing) byId.set(ev.id, ev);
  for (const ev of incoming) byId.set(ev.id, ev);
  return Array.from(byId.values()).sort((a, b) => a.id - b.id);
}

// 极薄斜杠命令占位：当前仅精确识别 /compact 及空白分隔的可选保留重点，避免误拦路径或普通文本。
function parseCompactCommand(raw: string): { isCompact: boolean; focus: string } {
  const trimmed = raw.trim();
  const match = /^\/compact(?:(?:\s+)([\s\S]*))?$/.exec(trimmed);
  if (!match) {
    return { isCompact: false, focus: '' };
  }
  return { isCompact: true, focus: (match[1] ?? '').trim() };
}

function mergeAgentRuns(existing: AgentRun[], incoming: AgentRun[]): AgentRun[] {
  const byId = new Map<string, AgentRun>();
  for (const r of existing) byId.set(r.id, r);
  for (const r of incoming) {
    const cur = byId.get(r.id);
    if (!cur) {
      byId.set(r.id, r);
      continue;
    }
    // 已进入终态的 Run 拒收迟到的 running 快照，防止 WS 与 HTTP 乱序导致输入框假锁死。
    if (cur.status !== 'running' && r.status === 'running') {
      continue;
    }
    if (cur.status === 'running' && r.status === 'running') {
      byId.set(r.id, { ...r, stepCount: Math.max(cur.stepCount, r.stepCount) });
      continue;
    }
    byId.set(r.id, r);
  }
  return Array.from(byId.values()).sort((a, b) => a.startedAt.localeCompare(b.startedAt));
}

function upsertAgentSession(list: AgentSession[], session: AgentSession): AgentSession[] {
  const existing = list.find((s) => s.id === session.id);
  // 拒收低 revision 快照，防止 WS 与 HTTP 乱序导致控制权回退
  if (existing && (session.revision ?? 0) > 0 && (session.revision ?? 0) < (existing.revision ?? 0)) {
    return list;
  }
  const next = list.filter((s) => s.id !== session.id);
  next.unshift(session);
  return next.sort((a, b) => b.updatedAt.localeCompare(a.updatedAt));
}

function mergeAgentSessionList(
  existing: AgentSession[],
  incoming: AgentSession[],
): AgentSession[] {
  const byId = new Map<string, AgentSession>();
  for (const s of existing) byId.set(s.id, s);
  for (const s of incoming) {
    const cur = byId.get(s.id);
    if (!cur || (s.revision ?? 0) >= (cur.revision ?? 0)) {
      byId.set(s.id, s);
    }
  }
  return Array.from(byId.values()).sort((a, b) => b.updatedAt.localeCompare(a.updatedAt));
}

function mergeAgentHandoffs(
  existing: AgentHandoffRecord[],
  incoming: AgentHandoffRecord[],
  supersededIds?: string[],
): AgentHandoffRecord[] {
  const supSet = supersededIds && supersededIds.length > 0 ? new Set(supersededIds) : null;
  const order: string[] = [];
  const byId = new Map<string, AgentHandoffRecord>();
  for (const h of existing) {
    order.push(h.id);
    byId.set(h.id, supSet?.has(h.id) ? { ...h, status: 'superseded' } : h);
  }
  for (const h of incoming) {
    if (!byId.has(h.id)) order.push(h.id);
    byId.set(h.id, h);
  }
  return order.map((id) => byId.get(id)!);
}

function mergeChangesetHistory(
  existing: AgentChangesetSummary[],
  incoming: AgentChangesetSummary[],
): AgentChangesetSummary[] {
  const byId = new Map<string, AgentChangesetSummary>();
  for (const cs of existing) byId.set(cs.id, cs);
  for (const cs of incoming) byId.set(cs.id, cs);
  return Array.from(byId.values()).sort((a, b) =>
    (b.committedAt || b.updatedAt).localeCompare(a.committedAt || a.updatedAt),
  );
}

function buildConflictCopyPath(origPath: string, operatorName: string): string {
  const slash = origPath.lastIndexOf('/');
  const dir = slash >= 0 ? origPath.slice(0, slash + 1) : '';
  const base = slash >= 0 ? origPath.slice(slash + 1) : origPath;
  const dot = base.lastIndexOf('.');
  const stamp = new Date().toTimeString().slice(0, 8).replace(/:/g, '');
  const tag = `冲突副本-${operatorName}-${stamp}`;
  if (dot > 0) {
    return `${dir}${base.slice(0, dot)} (${tag})${base.slice(dot)}`;
  }
  return `${dir}${base} (${tag})`;
}

interface PendingConflictState {
  info: VersionConflictInfo;
  message: string;
  draftContent?: string;
  draftSummary?: string;
}

function useMediaQuery(query: string): boolean {
  const [matches, setMatches] = useState<boolean>(() => {
    if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') {
      return true;
    }
    return window.matchMedia(query).matches;
  });

  useEffect(() => {
    if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') {
      return;
    }
    const mql = window.matchMedia(query);
    setMatches(mql.matches);
    const handler = (event: MediaQueryListEvent) => setMatches(event.matches);
    mql.addEventListener('change', handler);
    return () => mql.removeEventListener('change', handler);
  }, [query]);

  return matches;
}

export default function App() {
  const [health, setHealth] = useState<HealthFetchResult | null>(null);
  const [workspaceRes, setWorkspaceRes] = useState<WorkspaceFetchResult | null>(null);
  const [loadingHealth, setLoadingHealth] = useState(true);
  const [lastChecked, setLastChecked] = useState<string>('');

  // 标签页级独立身份（sessionStorage 隔离，刷新不丢、双窗口互不串号）
  const [activeOperator, setActiveOperator] = useState<string>(loadTabOperator);
  const [activeTab, setActiveTab] = useState<'chat' | 'agent' | 'files' | 'system'>('chat');

  // 响应式侧栏与抽屉状态（A2 左栏折叠/抽屉 + B1 右栏文件语境折叠/抽屉）
  const isDesktopLeft = useMediaQuery('(min-width: 1024px)');
  const isDesktopRight = useMediaQuery('(min-width: 1280px)');
  const [leftOpenDesktop, setLeftOpenDesktop] = useState(true);
  const [leftDrawerOpen, setLeftDrawerOpen] = useState(false);
  const [rightOpenDesktop, setRightOpenDesktop] = useState(true);
  const [rightDrawerOpen, setRightDrawerOpen] = useState(false);
  const leftToggleBtnRef = useRef<HTMLButtonElement | null>(null);
  const leftDrawerCloseBtnRef = useRef<HTMLButtonElement | null>(null);
  const leftLastTriggerRef = useRef<HTMLElement | null>(null);
  const rightDrawerCloseBtnRef = useRef<HTMLButtonElement | null>(null);
  const rightLastTriggerRef = useRef<HTMLElement | null>(null);

  // 实时 WebSocket 与在线成员
  const [wsStatus, setWsStatus] = useState<WsConnectionStatus>('connecting');
  const [onlineMembers, setOnlineMembers] = useState<OnlineMember[]>([]);
  const wsClientRef = useRef<WorkspaceWsClient | null>(null);

  // M2 频道与消息
  const [channels, setChannels] = useState<ChannelInfo[]>([]);
  const [activeChannelId, setActiveChannelId] = useState<string | null>(null);
  const [messagesByChannel, setMessagesByChannel] = useState<Record<string, ChatMessage[]>>({});
  const [unreadByChannel, setUnreadByChannel] = useState<Record<string, number>>({});
  const [chatLoading, setChatLoading] = useState(false);
  const [chatSending, setChatSending] = useState(false);
  const syncedCursorRef = useRef<Record<string, number>>({});

  // M3/M4 Agent 会话、Run、持久化事件、移交记录与流式缓冲（已确认游标仅由 HTTP 分页补拉推进）
  const [agentSessions, setAgentSessions] = useState<AgentSession[]>([]);
  const [activeAgentSessionId, setActiveAgentSessionId] = useState<string | null>(null);
  const [agentRunsBySession, setAgentRunsBySession] = useState<Record<string, AgentRun[]>>({});
  const [agentEventsBySession, setAgentEventsBySession] = useState<Record<string, AgentEvent[]>>({});
  const [agentHandoffsBySession, setAgentHandoffsBySession] = useState<
    Record<string, AgentHandoffRecord[]>
  >({});
  const [pendingChangesetBySession, setPendingChangesetBySession] = useState<
    Record<string, AgentChangesetSummary | null>
  >({});
  const [changesetHistoryBySession, setChangesetHistoryBySession] = useState<
    Record<string, AgentChangesetSummary[]>
  >({});
  const [changesetConflictsBySession, setChangesetConflictsBySession] = useState<
    Record<string, BatchConflictItem[]>
  >({});
  const [changesetDiffTokenBySession, setChangesetDiffTokenBySession] = useState<
    Record<string, number>
  >({});
  const [changesetBusy, setChangesetBusy] = useState(false);
  const [agentStreamBySession, setAgentStreamBySession] = useState<
    Record<string, ActiveStreamState | null>
  >({});
  const fileChangedDebounceRef = useRef<number | null>(null);
  const pendingChangesetRef = useRef(pendingChangesetBySession);
  pendingChangesetRef.current = pendingChangesetBySession;
  const [agentLoading, setAgentLoading] = useState(false);
  const [agentStartingBySession, setAgentStartingBySession] = useState<Record<string, boolean>>({});
  const [agentCanceling, setAgentCanceling] = useState(false);
  const [handoffBusy, setHandoffBusy] = useState(false);
  const confirmedAgentEventIdRef = useRef<Record<string, number>>({});
  const completedStepKeysRef = useRef<Set<string>>(new Set());

  // M1 共享文件树与详情
  const [tree, setTree] = useState<TreeNode[]>([]);
  const [totalFiles, setTotalFiles] = useState(0);
  const [treeLoading, setTreeLoading] = useState(false);
  const [treeError, setTreeError] = useState<string | null>(null);
  const [selectedPath, setSelectedPath] = useState<string | null>(null);
  const [fileDetail, setFileDetail] = useState<FileDetail | null>(null);
  const [fileLoading, setFileLoading] = useState(false);
  const [fileError, setFileError] = useState<string | null>(null);
  const [versions, setVersions] = useState<FileVersion[]>([]);
  const [versionsLoading, setVersionsLoading] = useState(false);

  // 编辑态追踪（确保 file.changed 实时广播绝不覆盖正在编辑的草稿）
  const isEditingRef = useRef(false);
  const activeTabRef = useRef(activeTab);
  const activeChannelIdRef = useRef(activeChannelId);
  const activeAgentSessionIdRef = useRef(activeAgentSessionId);
  const activeOperatorRef = useRef(activeOperator);
  const agentSessionsRef = useRef(agentSessions);
  const messagesByChannelRef = useRef(messagesByChannel);
  const selectedPathRef = useRef(selectedPath);
  const fileDetailRef = useRef(fileDetail);

  activeTabRef.current = activeTab;
  activeChannelIdRef.current = activeChannelId;
  activeAgentSessionIdRef.current = activeAgentSessionId;
  activeOperatorRef.current = activeOperator;
  agentSessionsRef.current = agentSessions;
  messagesByChannelRef.current = messagesByChannel;
  selectedPathRef.current = selectedPath;
  fileDetailRef.current = fileDetail;

  // 操作反馈与 409 冲突弹窗
  const [saving, setSaving] = useState(false);
  const [restoringVersion, setRestoringVersion] = useState<number | null>(null);
  const [toast, setToast] = useState<{ kind: 'ok' | 'error' | 'info'; text: string } | null>(null);
  const [conflictState, setConflictState] = useState<PendingConflictState | null>(null);

  const showToast = useCallback((kind: 'ok' | 'error' | 'info', text: string) => {
    setToast({ kind, text });
  }, []);

  useEffect(() => {
    if (!toast) return;
    const timer = window.setTimeout(() => setToast(null), 5000);
    return () => window.clearTimeout(timer);
  }, [toast]);

  const workspace = workspaceRes?.kind === 'ok' ? workspaceRes.data.workspace : null;
  const members: MemberInfo[] = workspaceRes?.kind === 'ok' ? workspaceRes.data.members : [];
  const membersRef = useRef<MemberInfo[]>(members);
  membersRef.current = members;
  const operatorName = members.find((m) => m.id === activeOperator)?.name ?? activeOperator;
  const activeChannel = channels.find((c) => c.id === activeChannelId) ?? null;
  const activeAgentSession =
    agentSessions.find((s) => s.id === activeAgentSessionId) ?? null;

  const openFile = useCallback(async (path: string, version?: number) => {
    setSelectedPath(path);
    setFileLoading(true);
    setFileError(null);
    setVersionsLoading(true);

    const [contentRes, versionsRes] = await Promise.all([
      fetchFileContent(path, version),
      fetchFileVersions(path),
    ]);

    if (contentRes.ok) {
      setFileDetail(contentRes.data.file);
    } else {
      setFileDetail(null);
      setFileError(`${contentRes.message}（${contentRes.code}）`);
    }

    if (versionsRes.ok) {
      setVersions(versionsRes.data.versions);
    } else {
      setVersions([]);
    }

    setFileLoading(false);
    setVersionsLoading(false);
  }, []);

  const refreshTree = useCallback(
    async (autoSelectIfEmpty = false) => {
      setTreeLoading(true);
      setTreeError(null);
      const res = await fetchFileTree();
      if (res.ok) {
        setTree(res.data.items);
        setTotalFiles(res.data.totalFiles);
        if (autoSelectIfEmpty && !selectedPathRef.current) {
          const first = findFirstFile(res.data.items);
          if (first) {
            void openFile(first);
          }
        }
      } else {
        setTreeError(res.message);
      }
      setTreeLoading(false);
    },
    [openFile],
  );

  // 拉取频道最新一页消息
  const loadChannelLatest = useCallback(async (channelId: string) => {
    setChatLoading(true);
    const res = await fetchChannelMessages(channelId, { limit: 100 });
    if (res.ok) {
      const list = res.data.messages;
      setMessagesByChannel((prev) => ({
        ...prev,
        [channelId]: mergeMessages(prev[channelId] ?? [], list),
      }));
      if (list.length > 0) {
        const maxId = list[list.length - 1].id;
        syncedCursorRef.current[channelId] = Math.max(
          syncedCursorRef.current[channelId] ?? 0,
          maxId,
        );
      } else if (syncedCursorRef.current[channelId] === undefined) {
        syncedCursorRef.current[channelId] = 0;
      }
    }
    setChatLoading(false);
  }, []);

  // 断线重连后循环增量补拉（防止离线消息超过一页被截断）
  const catchUpChannelMessages = useCallback(async (channelId: string) => {
    const startCursor = syncedCursorRef.current[channelId];
    if (startCursor === undefined) {
      await loadChannelLatest(channelId);
      return;
    }
    let cursor = startCursor;
    for (let page = 0; page < 10; page += 1) {
      const res = await fetchChannelMessages(channelId, { afterId: cursor, limit: 100 });
      if (!res.ok) break;
      const batch = res.data.messages;
      if (batch.length > 0) {
        setMessagesByChannel((prev) => ({
          ...prev,
          [channelId]: mergeMessages(prev[channelId] ?? [], batch),
        }));
        cursor = batch[batch.length - 1].id;
        syncedCursorRef.current[channelId] = Math.max(
          syncedCursorRef.current[channelId] ?? 0,
          cursor,
        );
      }
      if (!res.data.hasMore || batch.length === 0) break;
    }
  }, [loadChannelLatest]);

  const refreshChannels = useCallback(
    async (selectDefaultIfNone = false) => {
      const res = await fetchChannels();
      if (!res.ok) return;
      const list = res.data.channels;
      setChannels(list);
      if (selectDefaultIfNone && !activeChannelIdRef.current && list.length > 0) {
        const firstId = list[0].id;
        setActiveChannelId(firstId);
        void loadChannelLatest(firstId);
      }
    },
    [loadChannelLatest],
  );

  // 按已确认的 HTTP 游标分页补拉 Agent 会话事件，绝不因先到 WS 或同步接口事件跳游标导致漏事件
  const syncAgentSession = useCallback(async (sessionId: string) => {
    setAgentLoading(true);
    let cursor = confirmedAgentEventIdRef.current[sessionId] ?? 0;
    for (let page = 0; page < 500; page += 1) {
      const res = await fetchAgentSessionDetail(sessionId, {
        afterEventId: cursor,
        limit: 200,
      });
      if (!res.ok) break;
      const { session, runs, events, handoffs, pendingChangeset, changesetHistory, hasMore } =
        res.data;
      const existingRev =
        agentSessionsRef.current.find((s) => s.id === sessionId)?.revision ?? 0;
      const acceptSnapshot =
        (session.revision ?? 0) === 0 || (session.revision ?? 0) >= existingRev;
      if (acceptSnapshot) {
        setAgentSessions((prev) => upsertAgentSession(prev, session));
        setAgentHandoffsBySession((prev) => ({
          ...prev,
          [sessionId]: handoffs ?? [],
        }));
        if (pendingChangeset !== undefined) {
          setPendingChangesetBySession((prev) => ({
            ...prev,
            [sessionId]: pendingChangeset ?? null,
          }));
        }
      }
      if (changesetHistory && changesetHistory.length > 0) {
        setChangesetHistoryBySession((prev) => ({
          ...prev,
          [sessionId]: mergeChangesetHistory(prev[sessionId] ?? [], changesetHistory),
        }));
      } else if (acceptSnapshot && changesetHistory !== undefined) {
        setChangesetHistoryBySession((prev) => ({
          ...prev,
          [sessionId]: prev[sessionId] ?? [],
        }));
      }
      setAgentRunsBySession((prev) => ({
        ...prev,
        [sessionId]: mergeAgentRuns(prev[sessionId] ?? [], runs),
      }));
      let nextCursor = cursor;
      if (events.length > 0) {
        for (const ev of events) {
          if (ev.kind === 'assistant_message') {
            completedStepKeysRef.current.add(`${ev.runId}:${ev.step}`);
          }
        }
        setAgentEventsBySession((prev) => ({
          ...prev,
          [sessionId]: mergeAgentEvents(prev[sessionId] ?? [], events),
        }));
        nextCursor = events[events.length - 1].id;
        confirmedAgentEventIdRef.current[sessionId] = Math.max(
          confirmedAgentEventIdRef.current[sessionId] ?? 0,
          nextCursor,
        );
      }
      if (acceptSnapshot && session.status !== 'running') {
        setAgentStreamBySession((prev) => ({ ...prev, [sessionId]: null }));
      }
      if (!hasMore || events.length === 0 || nextCursor <= cursor) break;
      cursor = nextCursor;
    }
    setAgentLoading(false);
  }, []);

  const refreshSessionChangesets = useCallback(async (sessionId: string) => {
    const res = await fetchAgentChangesets(sessionId);
    if (!res.ok) return;
    const { session, pending, history } = res.data;
    const existingRev =
      agentSessionsRef.current.find((s) => s.id === sessionId)?.revision ?? 0;
    const acceptSnapshot =
      (session.revision ?? 0) === 0 || (session.revision ?? 0) >= existingRev;
    if (acceptSnapshot) {
      setAgentSessions((prev) => upsertAgentSession(prev, session));
      setPendingChangesetBySession((prev) => ({ ...prev, [sessionId]: pending ?? null }));
    }
    setChangesetHistoryBySession((prev) => ({
      ...prev,
      [sessionId]: mergeChangesetHistory(prev[sessionId] ?? [], history ?? []),
    }));
    setChangesetDiffTokenBySession((prev) => ({
      ...prev,
      [sessionId]: (prev[sessionId] ?? 0) + 1,
    }));
  }, []);

  const refreshAgentSessions = useCallback(async () => {
    const res = await fetchAgentSessions();
    if (!res.ok) return;
    setAgentSessions((prev) => mergeAgentSessionList(prev, res.data.sessions));
    if (!activeAgentSessionIdRef.current && res.data.sessions.length > 0) {
      const firstId = res.data.sessions[0].id;
      setActiveAgentSessionId(firstId);
      void syncAgentSession(firstId);
    }
  }, [syncAgentSession]);

  const refreshAll = useCallback(
    async (initialLoad = false) => {
      setLoadingHealth(true);
      const [h, w] = await Promise.all([fetchHealth(), fetchWorkspace()]);
      setHealth(h);
      setWorkspaceRes(w);
      setLastChecked(new Date().toLocaleTimeString('zh-CN', { hour12: false }));
      setLoadingHealth(false);
      if (h.kind === 'ok') {
        const presencePromise = fetchPresence().then((pRes) => {
          if (pRes.ok) setOnlineMembers(pRes.data.onlineMembers);
        });
        await Promise.all([
          refreshTree(initialLoad),
          refreshChannels(initialLoad),
          refreshAgentSessions(),
          presencePromise,
        ]);
      }
    },
    [refreshTree, refreshChannels, refreshAgentSessions],
  );

  useEffect(() => {
    void refreshAll(true);
  }, [refreshAll]);

  // 统一处理 WebSocket 实时事件
  const handleWsEvent = useCallback(
    (event: RealtimeEvent) => {
      switch (event.type) {
        case 'connected':
          setOnlineMembers(event.payload.onlineMembers);
          if (activeAgentSessionIdRef.current) {
            void syncAgentSession(activeAgentSessionIdRef.current);
          }
          break;
        case 'presence.updated':
          setOnlineMembers(event.payload.onlineMembers);
          break;
        case 'identity.switched':
          break;
        case 'channel.created': {
          const ch = event.payload.channel;
          setChannels((prev) => (prev.some((x) => x.id === ch.id) ? prev : [...prev, ch]));
          break;
        }
        case 'message.created': {
          const msg = event.payload.message;
          const alreadyExists = (messagesByChannelRef.current[msg.channelId] ?? []).some(
            (m) => m.id === msg.id,
          );
          // 实时消息仅按 ID 合并去重，绝不推进 HTTP 已确认游标，防止断线漏拉移交卡
          setMessagesByChannel((prev) => ({
            ...prev,
            [msg.channelId]: mergeMessages(prev[msg.channelId] ?? [], [msg]),
          }));
          if (!alreadyExists) {
            setChannels((prev) =>
              prev.map((ch) =>
                ch.id === msg.channelId
                  ? {
                      ...ch,
                      messageCount: Math.max(ch.messageCount + 1, 1),
                      lastMessageId: Math.max(ch.lastMessageId, msg.id),
                    }
                  : ch,
              ),
            );
            const isViewingThisChannel =
              activeTabRef.current === 'chat' && activeChannelIdRef.current === msg.channelId;
            if (!isViewingThisChannel) {
              setUnreadByChannel((prev) => ({
                ...prev,
                [msg.channelId]: (prev[msg.channelId] ?? 0) + 1,
              }));
            }
          }
          break;
        }
        case 'file.changed': {
          const payload = event.payload;
          // 120ms 防抖合并批量 file.changed，避免多文件合入时触发全树扫描风暴，并刷新活跃会话草稿过期状态
          if (fileChangedDebounceRef.current !== null) {
            window.clearTimeout(fileChangedDebounceRef.current);
          }
          fileChangedDebounceRef.current = window.setTimeout(() => {
            fileChangedDebounceRef.current = null;
            void refreshTree(false);
            void fetchWorkspace().then((w) => {
              if (w.kind === 'ok') setWorkspaceRes(w);
            });
            const activeSessId = activeAgentSessionIdRef.current;
            if (activeSessId && pendingChangesetRef.current[activeSessId]) {
              void refreshSessionChangesets(activeSessId);
            }
          }, 120);

          const curDetail = fileDetailRef.current;
          if (
            curDetail &&
            curDetail.path.toLowerCase() === payload.path.toLowerCase() &&
            !isEditingRef.current
          ) {
            if (payload.action === 'deleted') {
              setSelectedPath(null);
              setFileDetail(null);
              setVersions([]);
            } else if (curDetail.version === curDetail.latestVersion) {
              // 仅在非编辑态且查看最新版时自动刷新正文与历史时间线
              void openFile(curDetail.path);
            } else {
              // 正在看历史快照时，只更新版本历史列表不切走当前快照
              void fetchFileVersions(curDetail.path).then((vRes) => {
                if (vRes.ok) setVersions(vRes.data.versions);
              });
            }
          }
          break;
        }
        case 'agent.session.created': {
          const sess = event.payload.session;
          setAgentSessions((prev) => upsertAgentSession(prev, sess));
          break;
        }
        case 'agent.run.started': {
          const { sessionId, run, session: startedSession } = event.payload;
          if (startedSession) {
            const prevRev =
              agentSessionsRef.current.find((s) => s.id === sessionId)?.revision ?? 0;
            setAgentSessions((prev) => upsertAgentSession(prev, startedSession));
            if (prevRev > 0 && (startedSession.revision ?? 0) > prevRev + 1) {
              void syncAgentSession(sessionId);
            }
          } else {
            setAgentSessions((prev) =>
              prev.map((s) =>
                s.id === sessionId
                  ? {
                      ...s,
                      status: 'running',
                      provider: run.provider,
                      model: run.model,
                      lastRunId: run.id,
                      lastRunStatus: run.status,
                      updatedAt: run.startedAt,
                    }
                  : s,
              ),
            );
          }
          setAgentRunsBySession((prev) => ({
            ...prev,
            [sessionId]: mergeAgentRuns(prev[sessionId] ?? [], [run]),
          }));
          setAgentStreamBySession((prev) => ({ ...prev, [sessionId]: null }));
          break;
        }
        case 'agent.delta': {
          const { sessionId, runId, step, channel, delta } = event.payload;
          const stepKey = `${runId}:${step}`;
          // 已落盘的完整步骤拒收迟到的流式片段
          if (completedStepKeysRef.current.has(stepKey) || !delta) {
            break;
          }
          setAgentStreamBySession((prev) => {
            const cur = prev[sessionId];
            const base: ActiveStreamState =
              cur && cur.runId === runId && cur.step === step
                ? cur
                : { runId, step, content: '', reasoning: '' };
            return {
              ...prev,
              [sessionId]:
                channel === 'reasoning'
                  ? { ...base, reasoning: base.reasoning + delta }
                  : { ...base, content: base.content + delta },
            };
          });
          break;
        }
        case 'agent.event': {
          const { sessionId, runId, event: ev } = event.payload;
          if (ev.kind === 'assistant_message') {
            completedStepKeysRef.current.add(`${runId}:${ev.step}`);
            setAgentStreamBySession((prev) => {
              const cur = prev[sessionId];
              if (cur && cur.runId === runId && cur.step === ev.step) {
                return { ...prev, [sessionId]: null };
              }
              return prev;
            });
          }
          setAgentEventsBySession((prev) => ({
            ...prev,
            [sessionId]: mergeAgentEvents(prev[sessionId] ?? [], [ev]),
          }));
          if (ev.step > 0) {
            setAgentRunsBySession((prev) => ({
              ...prev,
              [sessionId]: (prev[sessionId] ?? []).map((r) =>
                r.id === runId ? { ...r, stepCount: Math.max(r.stepCount, ev.step) } : r,
              ),
            }));
          }
          break;
        }
        case 'agent.run.finished': {
          const { sessionId, run, session: finishedSession } = event.payload;
          setAgentStreamBySession((prev) => {
            const cur = prev[sessionId];
            if (cur && cur.runId !== run.id) return prev;
            return { ...prev, [sessionId]: null };
          });
          setAgentRunsBySession((prev) => ({
            ...prev,
            [sessionId]: mergeAgentRuns(prev[sessionId] ?? [], [run]),
          }));
          if (finishedSession) {
            setAgentSessions((prev) => upsertAgentSession(prev, finishedSession));
          } else {
            setAgentSessions((prev) =>
              prev.map((s) =>
                s.id === sessionId
                  ? {
                      ...s,
                      status: 'idle',
                      lastRunId: run.id,
                      lastRunStatus: run.status,
                      updatedAt: run.finishedAt || s.updatedAt,
                    }
                  : s,
              ),
            );
          }
          break;
        }
        case 'agent.handoff.updated': {
          const { sessionId, session, handoff, supersededIds, supersededRequesters } =
            event.payload;
          const prevSession = agentSessionsRef.current.find((s) => s.id === sessionId);
          const prevRev = prevSession?.revision ?? 0;
          if ((session.revision ?? 0) > 0 && (session.revision ?? 0) < prevRev) {
            break;
          }
          const skippedRevision = prevRev > 0 && (session.revision ?? 0) > prevRev + 1;
          setAgentSessions((prev) => upsertAgentSession(prev, session));
          setAgentHandoffsBySession((prev) => ({
            ...prev,
            [sessionId]: mergeAgentHandoffs(prev[sessionId] ?? [], [handoff], supersededIds),
          }));

          const me = activeOperatorRef.current;
          const memberName = (id: string) =>
            membersRef.current.find((m) => m.id === id)?.name ?? id;

          if (supersededRequesters?.includes(me)) {
            showToast(
              'info',
              `控制权已移交给 ${memberName(handoff.toMemberId)}，你的原接管申请已自动失效，如需接手可重新申请`,
            );
          } else if (handoff.status === 'applied' && handoff.toMemberId === me) {
            showToast('ok', `你已成为「${session.title}」的当前控制者，已解锁输入`);
          } else if (handoff.status === 'scheduled' && handoff.toMemberId === me) {
            showToast(
              'info',
              `接管已获批：当前运行结束后将自动移交给你（${session.title}）`,
            );
          } else if (handoff.status === 'pending' && session.controllerId === me) {
            showToast(
              'info',
              `${memberName(handoff.requestedBy)} 申请接管会话「${session.title}」`,
            );
          } else if (handoff.status === 'rejected' && handoff.requestedBy === me) {
            showToast(
              'info',
              `${memberName(handoff.resolvedBy || session.controllerId)} 拒绝了你对「${session.title}」的接管申请`,
            );
          }

          if (skippedRevision) {
            void syncAgentSession(sessionId);
          }
          break;
        }
        case 'agent.changeset.updated': {
          const { sessionId, session, pendingChangeset, committedChangeset, reason } =
            event.payload;
          const prevRev =
            agentSessionsRef.current.find((s) => s.id === sessionId)?.revision ?? 0;
          // 已提交历史按 committed.id 始终幂等合并，防止高 revision 移交先到时丢失历史卡片
          if (committedChangeset) {
            setChangesetHistoryBySession((prev) => ({
              ...prev,
              [sessionId]: mergeChangesetHistory(prev[sessionId] ?? [], [committedChangeset]),
            }));
          }
          if ((session.revision ?? 0) > 0 && (session.revision ?? 0) < prevRev) {
            break;
          }
          const skippedRevision = prevRev > 0 && (session.revision ?? 0) > prevRev + 1;
          setAgentSessions((prev) => upsertAgentSession(prev, session));
          setPendingChangesetBySession((prev) => ({
            ...prev,
            [sessionId]: pendingChangeset ?? null,
          }));
          setChangesetDiffTokenBySession((prev) => ({
            ...prev,
            [sessionId]: (prev[sessionId] ?? 0) + 1,
          }));
          if (reason === 'committed' || reason === 'partial_committed') {
            setChangesetConflictsBySession((prev) => ({ ...prev, [sessionId]: [] }));
          }
          if (skippedRevision) {
            void syncAgentSession(sessionId);
          }
          break;
        }
        case 'error':
          showToast('error', `实时通道提示：${event.payload.message}`);
          break;
      }
    },
    [openFile, refreshSessionChangesets, refreshTree, showToast, syncAgentSession],
  );

  const handleWsEventRef = useRef(handleWsEvent);
  handleWsEventRef.current = handleWsEvent;

  const handleReconnected = useCallback(() => {
    void refreshChannels(false);
    void refreshTree(false);
    void refreshAgentSessions();
    const chId = activeChannelIdRef.current;
    if (chId) {
      void catchUpChannelMessages(chId);
    }
    const sessId = activeAgentSessionIdRef.current;
    if (sessId) {
      void syncAgentSession(sessId);
    }
  }, [catchUpChannelMessages, refreshAgentSessions, refreshChannels, refreshTree, syncAgentSession]);

  const handleReconnectedRef = useRef(handleReconnected);
  handleReconnectedRef.current = handleReconnected;

  // 建立全生命周期 WebSocket 连接
  useEffect(() => {
    const client = new WorkspaceWsClient(activeOperator, {
      onStatusChange: setWsStatus,
      onEvent: (ev) => handleWsEventRef.current(ev),
      onReconnected: () => handleReconnectedRef.current(),
    });
    wsClientRef.current = client;
    client.start();
    return () => {
      if (fileChangedDebounceRef.current !== null) {
        window.clearTimeout(fileChangedDebounceRef.current);
        fileChangedDebounceRef.current = null;
      }
      client.stop();
      wsClientRef.current = null;
    };
    // 仅在挂载时初始化，切换身份走 switchIdentity 热切换而不重连
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  const handleChangeOperator = (nextMemberId: string) => {
    setActiveOperator(nextMemberId);
    saveTabOperator(nextMemberId);
    wsClientRef.current?.switchIdentity(nextMemberId);
  };

  // 视口切换到桌面端或离开文件视图时，自动清理抽屉态
  useEffect(() => {
    if (isDesktopLeft && leftDrawerOpen) {
      setLeftDrawerOpen(false);
    }
  }, [isDesktopLeft, leftDrawerOpen]);

  useEffect(() => {
    if ((isDesktopRight || activeTab !== 'files') && rightDrawerOpen) {
      setRightDrawerOpen(false);
    }
  }, [isDesktopRight, activeTab, rightDrawerOpen]);

  const openLeftDrawer = useCallback(() => {
    leftLastTriggerRef.current =
      (document.activeElement as HTMLElement | null) ?? leftToggleBtnRef.current;
    setRightDrawerOpen(false);
    setLeftDrawerOpen(true);
    window.requestAnimationFrame(() => {
      leftDrawerCloseBtnRef.current?.focus();
    });
  }, []);

  const closeLeftDrawer = useCallback((restoreFocus = true) => {
    setLeftDrawerOpen(false);
    if (restoreFocus) {
      window.requestAnimationFrame(() => {
        (leftLastTriggerRef.current ?? leftToggleBtnRef.current)?.focus();
      });
    }
  }, []);

  const openRightDrawer = useCallback(() => {
    rightLastTriggerRef.current = document.activeElement as HTMLElement | null;
    setLeftDrawerOpen(false);
    setRightDrawerOpen(true);
    window.requestAnimationFrame(() => {
      rightDrawerCloseBtnRef.current?.focus();
    });
  }, []);

  const closeRightDrawer = useCallback((restoreFocus = true) => {
    setRightDrawerOpen(false);
    if (restoreFocus) {
      window.requestAnimationFrame(() => {
        rightLastTriggerRef.current?.focus();
      });
    }
  }, []);

  // 全局 Esc 关闭当前打开的抽屉并归还焦点
  useEffect(() => {
    if (!leftDrawerOpen && !rightDrawerOpen) return;
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key !== 'Escape') return;
      event.preventDefault();
      if (rightDrawerOpen) {
        closeRightDrawer(true);
      } else if (leftDrawerOpen) {
        closeLeftDrawer(true);
      }
    };
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, [leftDrawerOpen, rightDrawerOpen, closeLeftDrawer, closeRightDrawer]);

  const handleToggleLeftSidebar = useCallback(() => {
    if (isDesktopLeft) {
      setLeftOpenDesktop((prev) => !prev);
    } else if (leftDrawerOpen) {
      closeLeftDrawer(true);
    } else {
      openLeftDrawer();
    }
  }, [isDesktopLeft, leftDrawerOpen, openLeftDrawer, closeLeftDrawer]);

  const handleToggleRightPanel = useCallback(() => {
    if (isDesktopRight) {
      setRightOpenDesktop((prev) => !prev);
    } else if (rightDrawerOpen) {
      closeRightDrawer(true);
    } else {
      openRightDrawer();
    }
  }, [isDesktopRight, rightDrawerOpen, openRightDrawer, closeRightDrawer]);

  const handleSelectChannel = (channelId: string) => {
    setActiveTab('chat');
    setActiveChannelId(channelId);
    if (!isDesktopLeft) closeLeftDrawer(false);
    setUnreadByChannel((prev) => {
      if (!prev[channelId]) return prev;
      const next = { ...prev };
      delete next[channelId];
      return next;
    });
    if (syncedCursorRef.current[channelId] === undefined) {
      void loadChannelLatest(channelId);
    } else {
      void catchUpChannelMessages(channelId);
    }
  };

  const handleCreateChannel = async (name: string, description: string): Promise<boolean> => {
    const res = await createChannel({ name, description, operator: activeOperator });
    if (!res.ok) {
      showToast('error', `新建频道失败：${res.message}`);
      return false;
    }
    const ch = res.data.channel;
    setChannels((prev) => (prev.some((x) => x.id === ch.id) ? prev : [...prev, ch]));
    handleSelectChannel(ch.id);
    showToast('ok', `已新建频道 #${ch.name}`);
    return true;
  };

  const handleSendMessage = async (payload: {
    content: string;
    replyToId?: number | null;
    fileRefs: Array<{ path: string; version?: number }>;
  }): Promise<boolean> => {
    if (!activeChannelId) return false;
    setChatSending(true);
    const res = await sendChannelMessage({
      channelId: activeChannelId,
      senderId: activeOperator,
      content: payload.content,
      replyToId: payload.replyToId,
      fileRefs: payload.fileRefs,
    });
    setChatSending(false);
    if (!res.ok) {
      showToast('error', `发送失败：${res.message}`);
      return false;
    }
    const msg = res.data.message;
    // 发送响应仅按 ID 合并，不推进已确认游标，避免跳过同期落库的系统移交卡
    setMessagesByChannel((prev) => ({
      ...prev,
      [msg.channelId]: mergeMessages(prev[msg.channelId] ?? [], [msg]),
    }));
    return true;
  };

  const handleOpenFileFromChat = (path: string, version?: number) => {
    setActiveTab('files');
    void openFile(path, version);
  };

  // ===== M3 Agent 会话操作 =====

  const handleSelectAgentSession = (sessionId: string) => {
    setActiveTab('agent');
    setActiveAgentSessionId(sessionId);
    if (!isDesktopLeft) closeLeftDrawer(false);
    void syncAgentSession(sessionId);
  };

  const handleCreateAgentSession = async (title: string, channelId: string): Promise<boolean> => {
    const res = await createAgentSession({
      title: title || undefined,
      operator: activeOperator,
      channelId: channelId || undefined,
    });
    if (!res.ok) {
      showToast('error', `创建 Agent 会话失败：${res.message}`);
      return false;
    }
    const sess = res.data.session;
    setAgentSessions((prev) => upsertAgentSession(prev, sess));
    setActiveAgentSessionId(sess.id);
    setActiveTab('agent');
    void syncAgentSession(sess.id);
    showToast('ok', `已创建 Agent 会话「${sess.title}」`);
    return true;
  };

  const handleStartAgentRun = async (sessionId: string, prompt: string): Promise<boolean> => {
    const cmd = parseCompactCommand(prompt);
    setAgentStartingBySession((prev) => ({ ...prev, [sessionId]: true }));
    if (cmd.isCompact) {
      const res = await compactAgentSession(sessionId, {
        operator: activeOperator,
        focus: cmd.focus || undefined,
      });
      setAgentStartingBySession((prev) => {
        const next = { ...prev };
        delete next[sessionId];
        return next;
      });
      if (!res.ok) {
        showToast('error', `整理上下文失败：${res.message}`);
        if (res.status === 409) void syncAgentSession(sessionId);
        return false;
      }
      const { compacted, session: nextSession, run, event, message } = res.data;
      setAgentSessions((prev) => upsertAgentSession(prev, nextSession));
      if (compacted) {
        if (run) {
          setAgentRunsBySession((prev) => ({
            ...prev,
            [sessionId]: mergeAgentRuns(prev[sessionId] ?? [], [run]),
          }));
        }
        // 仅按事件 ID 合并去重，绝不推进 confirmedAgentEventIdRef，避免重连补拉漏掉前序事件。
        if (event) {
          setAgentEventsBySession((prev) => ({
            ...prev,
            [sessionId]: mergeAgentEvents(prev[sessionId] ?? [], [event]),
          }));
        }
        showToast('ok', message || '已整理会话上下文');
      } else {
        showToast('info', message || '没有需要压缩的新历史');
      }
      return true;
    }

    const res = await startAgentRun(sessionId, { operator: activeOperator, prompt });
    setAgentStartingBySession((prev) => {
      const next = { ...prev };
      delete next[sessionId];
      return next;
    });
    if (!res.ok) {
      showToast('error', `启动 Agent 失败：${res.message}`);
      return false;
    }
    const { run, event } = res.data;
    setAgentRunsBySession((prev) => ({
      ...prev,
      [sessionId]: mergeAgentRuns(prev[sessionId] ?? [], [run]),
    }));
    setAgentEventsBySession((prev) => ({
      ...prev,
      [sessionId]: mergeAgentEvents(prev[sessionId] ?? [], [event]),
    }));
    setAgentSessions((prev) =>
      prev.map((s) =>
        s.id === sessionId
          ? { ...s, status: 'running', lastRunId: run.id, lastRunStatus: run.status }
          : s,
      ),
    );
    return true;
  };

  const handleCancelAgentRun = async (runId: string) => {
    setAgentCanceling(true);
    const res = await cancelAgentRun(runId, activeOperator);
    setAgentCanceling(false);
    if (!res.ok) {
      showToast('error', `停止运行失败：${res.message}`);
      return;
    }
    showToast('ok', '已发送停止指令，等待 Agent 安全收尾');
  };

  // ===== M4 会话接管（Handoff）与审批操作 =====

  const applyHandoffMutation = useCallback(
    (
      sessionId: string,
      data: {
        session: AgentSession;
        handoff: AgentHandoffRecord;
        supersededIds?: string[];
        summaryMessage?: ChatMessage | null;
      },
    ) => {
      setAgentSessions((prev) => upsertAgentSession(prev, data.session));
      setAgentHandoffsBySession((prev) => ({
        ...prev,
        [sessionId]: mergeAgentHandoffs(
          prev[sessionId] ?? [],
          [data.handoff],
          data.supersededIds,
        ),
      }));
      if (data.summaryMessage) {
        const msg = data.summaryMessage;
        setMessagesByChannel((prev) => ({
          ...prev,
          [msg.channelId]: mergeMessages(prev[msg.channelId] ?? [], [msg]),
        }));
      }
    },
    [],
  );

  const handleRequestHandoff = async (sessionId: string, reason: string): Promise<boolean> => {
    setHandoffBusy(true);
    const res = await createAgentHandoffRequest(sessionId, {
      operator: activeOperator,
      reason: reason || undefined,
    });
    setHandoffBusy(false);
    if (!res.ok) {
      showToast('error', `申请接管失败：${res.message}`);
      if (res.status === 409) void syncAgentSession(sessionId);
      return false;
    }
    applyHandoffMutation(sessionId, res.data);
    showToast('ok', '已发送接管申请，等待当前控制者审批');
    return true;
  };

  const handleResolveHandoff = async (
    sessionId: string,
    requestId: string,
    action: 'approve' | 'reject' | 'withdraw',
  ): Promise<boolean> => {
    setHandoffBusy(true);
    const res = await resolveAgentHandoffRequest(sessionId, requestId, {
      operator: activeOperator,
      action,
    });
    setHandoffBusy(false);
    if (!res.ok) {
      showToast('error', `处理申请失败：${res.message}`);
      if (res.status === 409) void syncAgentSession(sessionId);
      return false;
    }
    applyHandoffMutation(sessionId, res.data);
    if (action === 'approve') {
      const targetName =
        members.find((m) => m.id === res.data.handoff.toMemberId)?.name ??
        res.data.handoff.toMemberId;
      showToast(
        'ok',
        res.data.handoff.status === 'scheduled'
          ? `已同意移交给 ${targetName}，将在当前任务结束后自动生效`
          : `已将控制权移交给 ${targetName}`,
      );
    } else if (action === 'reject') {
      showToast('info', '已拒绝该接管申请');
    } else {
      showToast('info', '已撤回你的接管申请');
    }
    return true;
  };

  const handleDirectHandoff = async (
    sessionId: string,
    mode: 'transfer' | 'takeover_offline' | 'takeover_owner',
    targetMemberId?: string,
    reason?: string,
  ): Promise<boolean> => {
    setHandoffBusy(true);
    const res = await directAgentHandoff(sessionId, {
      operator: activeOperator,
      mode,
      targetMemberId: targetMemberId || undefined,
      reason: reason || undefined,
    });
    setHandoffBusy(false);
    if (!res.ok) {
      showToast('error', `控制权移交失败：${res.message}`);
      if (res.status === 409) void syncAgentSession(sessionId);
      return false;
    }
    applyHandoffMutation(sessionId, res.data);
    const targetName =
      members.find((m) => m.id === res.data.handoff.toMemberId)?.name ??
      res.data.handoff.toMemberId;
    if (res.data.handoff.status === 'scheduled') {
      showToast('info', `已预约移交给 ${targetName}，当前运行结束后自动生效`);
    } else if (mode === 'takeover_offline') {
      showToast('ok', '原控制者已离线，你已成功接管会话控制权');
    } else if (mode === 'takeover_owner') {
      showToast('ok', `已以管理员身份将控制权收回至 ${targetName}`);
    } else {
      showToast('ok', `已主动将控制权移交给 ${targetName}`);
    }
    return true;
  };

  // ===== M5 ChangeSet 审查、合入与丢弃操作 =====

  const handleCommitChangeset = async (
    sessionId: string,
    changesetId: string,
    expectedRevision: number,
    paths?: string[],
    summary?: string,
  ): Promise<boolean> => {
    setChangesetBusy(true);
    const res = await commitAgentChangeset(sessionId, changesetId, {
      operator: activeOperator,
      expectedRevision,
      paths,
      summary,
    });
    setChangesetBusy(false);

    if (!res.ok) {
      if (res.status === 409 && res.code === 'CHANGESET_CONFLICT' && res.conflicts) {
        setChangesetConflictsBySession((prev) => ({ ...prev, [sessionId]: res.conflicts ?? [] }));
        showToast(
          'error',
          `合入被整批拦截：${res.conflicts.length} 个文件与主目录冲突，已保留零半写入`,
        );
        void refreshSessionChangesets(sessionId);
        return false;
      }
      if (res.status === 409 && res.code === 'CHANGESET_REVISION_MISMATCH') {
        showToast('info', '草稿内容已更新，已为你刷新最新差异，请确认后再提交');
        void refreshSessionChangesets(sessionId);
        return false;
      }
      showToast('error', `合入失败：${res.message}`);
      if (res.status === 409) {
        void syncAgentSession(sessionId);
      }
      return false;
    }

    const { session, committed, pending, appliedFiles, summaryMessage } = res.data;
    setAgentSessions((prev) => upsertAgentSession(prev, session));
    setPendingChangesetBySession((prev) => ({ ...prev, [sessionId]: pending ?? null }));
    setChangesetHistoryBySession((prev) => ({
      ...prev,
      [sessionId]: mergeChangesetHistory(prev[sessionId] ?? [], [committed]),
    }));
    setChangesetConflictsBySession((prev) => ({ ...prev, [sessionId]: [] }));
    if (summaryMessage) {
      setMessagesByChannel((prev) => ({
        ...prev,
        [summaryMessage.channelId]: mergeMessages(prev[summaryMessage.channelId] ?? [], [
          summaryMessage,
        ]),
      }));
    }
    showToast(
      'ok',
      pending && pending.items.length > 0
        ? `已原子合入 ${appliedFiles.length} 个文件，其余 ${pending.items.length} 项保留在草稿中`
        : `已原子合入全部 ${appliedFiles.length} 个文件至主工作空间`,
    );
    void refreshTree(false);
    return true;
  };

  const handleDiscardChangeset = async (
    sessionId: string,
    changesetId: string,
    expectedRevision: number,
    paths?: string[],
  ): Promise<boolean> => {
    setChangesetBusy(true);
    const res = await discardAgentChangeset(sessionId, changesetId, {
      operator: activeOperator,
      expectedRevision,
      paths,
    });
    setChangesetBusy(false);

    if (!res.ok) {
      if (res.status === 409 && res.code === 'CHANGESET_REVISION_MISMATCH') {
        showToast('info', '草稿已更新，已为你刷新最新列表，请确认后再丢弃');
        void refreshSessionChangesets(sessionId);
        return false;
      }
      showToast('error', `丢弃草稿失败：${res.message}`);
      if (res.status === 409) {
        void syncAgentSession(sessionId);
      }
      return false;
    }

    const { session, pending, discardedPaths } = res.data;
    setAgentSessions((prev) => upsertAgentSession(prev, session));
    setPendingChangesetBySession((prev) => ({ ...prev, [sessionId]: pending ?? null }));
    if (discardedPaths && discardedPaths.length > 0) {
      const removedSet = new Set(discardedPaths.map((p) => p.toLowerCase()));
      setChangesetConflictsBySession((prev) => ({
        ...prev,
        [sessionId]: (prev[sessionId] ?? []).filter((c) => !removedSet.has(c.path.toLowerCase())),
      }));
    }
    showToast(
      'info',
      paths && paths.length > 0
        ? `已撤销 ${discardedPaths.length} 项草稿（主目录未变动）`
        : '已整包丢弃全部草稿（主目录未变动）',
    );
    return true;
  };

  // ===== M1 文件操作 =====

  const handleCreateFile = async (path: string): Promise<boolean> => {
    const res = await saveTextFile({
      path,
      content: `# ${path.split('/').pop() ?? path}\n`,
      expectedVersion: 0,
      summary: '创建新文件',
      operator: activeOperator,
    });
    if (!res.ok) {
      if (res.status === 409 && res.conflict) {
        setConflictState({ info: res.conflict, message: res.message });
      } else {
        showToast('error', `新建失败：${res.message}`);
      }
      return false;
    }
    showToast('ok', `已创建 ${res.data.file.path}（v${res.data.file.version}）`);
    setActiveTab('files');
    await Promise.all([refreshTree(false), openFile(res.data.file.path)]);
    return true;
  };

  const handleCreateFolder = async (path: string): Promise<boolean> => {
    const res = await createFolder(path, activeOperator);
    if (!res.ok) {
      showToast('error', `新建目录失败：${res.message}`);
      return false;
    }
    showToast('ok', `已新建目录 ${res.data.path}`);
    await refreshTree(false);
    return true;
  };

  const handleSaveText = async (content: string, summary: string): Promise<boolean> => {
    if (!fileDetail) return false;
    setSaving(true);
    const res = await saveTextFile({
      path: fileDetail.path,
      content,
      expectedVersion: fileDetail.latestVersion,
      summary,
      operator: activeOperator,
    });
    setSaving(false);

    if (!res.ok) {
      if (res.status === 409 && res.conflict) {
        setConflictState({
          info: res.conflict,
          message: res.message,
          draftContent: content,
          draftSummary: summary,
        });
      } else {
        showToast('error', `保存失败：${res.message}`);
      }
      return false;
    }

    showToast('ok', `已保存 ${res.data.file.path} → v${res.data.file.version}`);
    await Promise.all([refreshTree(false), openFile(res.data.file.path)]);
    return true;
  };

  const handleUploadFiles = async (files: FileList, dir: string) => {
    let successCount = 0;
    let lastUploadedPath: string | null = null;
    for (const f of Array.from(files)) {
      const res = await uploadFile({
        file: f,
        dir: dir || undefined,
        expectedVersion: 0,
        summary: `上传文件（${f.name}）`,
        operator: activeOperator,
      });
      if (res.ok) {
        successCount += 1;
        lastUploadedPath = res.data.file.path;
      } else if (res.status === 409 && res.conflict) {
        setConflictState({ info: res.conflict, message: res.message });
      } else {
        showToast('error', `上传 ${f.name} 失败：${res.message}`);
      }
    }
    if (successCount > 0) {
      showToast('ok', `已上传 ${successCount} 个文件`);
      await refreshTree(false);
      if (lastUploadedPath) {
        setActiveTab('files');
        await openFile(lastUploadedPath);
      }
    }
  };

  const handleUploadNewVersion = async (fileObj: File, summary: string) => {
    if (!fileDetail) return;
    setSaving(true);
    const res = await uploadFile({
      file: fileObj,
      path: fileDetail.path,
      expectedVersion: fileDetail.latestVersion,
      summary,
      operator: activeOperator,
    });
    setSaving(false);

    if (!res.ok) {
      if (res.status === 409 && res.conflict) {
        setConflictState({ info: res.conflict, message: res.message });
      } else {
        showToast('error', `上传新版本失败：${res.message}`);
      }
      return;
    }
    showToast('ok', `${res.data.file.path} 已更新至 v${res.data.file.version}`);
    await Promise.all([refreshTree(false), openFile(res.data.file.path)]);
  };

  const handleRestoreVersion = async (targetVersion: number) => {
    if (!fileDetail) return;
    setRestoringVersion(targetVersion);
    setSaving(true);
    const res = await restoreFileVersion({
      path: fileDetail.path,
      targetVersion,
      expectedVersion: fileDetail.latestVersion,
      operator: activeOperator,
    });
    setRestoringVersion(null);
    setSaving(false);

    if (!res.ok) {
      if (res.status === 409 && res.conflict) {
        setConflictState({ info: res.conflict, message: res.message });
      } else {
        showToast('error', `恢复失败：${res.message}`);
      }
      return;
    }
    showToast('ok', `已从 v${targetVersion} 无损恢复，生成 v${res.data.file.version}`);
    await Promise.all([refreshTree(false), openFile(res.data.file.path)]);
  };

  const handleDeleteCurrentFile = async () => {
    if (!fileDetail) return;
    setSaving(true);
    const targetPath = fileDetail.path;
    const res = await deleteFileOrFolder(targetPath, fileDetail.latestVersion, activeOperator);
    setSaving(false);

    if (!res.ok) {
      if (res.status === 409 && res.conflict) {
        setConflictState({ info: res.conflict, message: res.message });
      } else {
        showToast('error', `删除失败：${res.message}`);
      }
      return;
    }

    showToast('ok', `已删除 ${targetPath}`);
    setSelectedPath(null);
    setFileDetail(null);
    setVersions([]);
    await refreshTree(true);
  };

  const handleDeleteEmptyDir = async (dirPath: string) => {
    const res = await deleteFileOrFolder(dirPath, undefined, activeOperator);
    if (!res.ok) {
      showToast('error', `删除目录失败：${res.message}`);
      return;
    }
    showToast('ok', `已删除空目录 ${dirPath}`);
    await refreshTree(false);
  };

  const suggestedCopyPath = conflictState
    ? buildConflictCopyPath(conflictState.info.path, operatorName)
    : '';

  const handleConflictSaveCopy = async () => {
    if (!conflictState || conflictState.draftContent === undefined) return;
    setSaving(true);
    const res = await saveTextFile({
      path: suggestedCopyPath,
      content: conflictState.draftContent,
      expectedVersion: 0,
      summary: `来自 ${conflictState.info.path} 的冲突副本（原基准 v${conflictState.info.expectedVersion}）`,
      operator: activeOperator,
    });
    setSaving(false);

    if (!res.ok) {
      showToast('error', `保存冲突副本失败：${res.message}`);
      return;
    }
    setConflictState(null);
    showToast('ok', `已保存冲突副本 ${res.data.file.path}（v1），双方改动均保留`);
    await Promise.all([refreshTree(false), openFile(res.data.file.path)]);
  };

  const handleConflictReloadLatest = async () => {
    if (!conflictState) return;
    const target = conflictState.info.path;
    setConflictState(null);
    await Promise.all([refreshTree(false), openFile(target)]);
    showToast('ok', `已重新加载 ${target} 最新版本`);
  };

  const overallBadge = (() => {
    if (loadingHealth && !health) {
      return {
        text: '正在连接后端...',
        shortText: '连接中',
        cls: 'bg-sky-500/15 text-sky-300 border-sky-400/30',
        dot: 'bg-sky-400 animate-pulse',
      };
    }
    if (health?.kind === 'ok') {
      return {
        text: '全链路在线 (200)',
        shortText: '在线',
        cls: 'bg-emerald-500/15 text-emerald-300 border-emerald-400/30',
        dot: 'bg-emerald-400',
      };
    }
    if (health?.kind === 'degraded') {
      return {
        text: '服务部分异常 (503 降级)',
        shortText: '降级',
        cls: 'bg-amber-500/15 text-amber-300 border-amber-400/40',
        dot: 'bg-amber-400 animate-pulse',
      };
    }
    return {
      text: '后端服务离线',
      shortText: '离线',
      cls: 'bg-rose-500/15 text-rose-300 border-rose-400/35',
      dot: 'bg-rose-400',
    };
  })();

  const wsBadge = {
    connected: {
      text: 'WS 实时在线',
      shortText: 'WS',
      cls: 'border-emerald-400/30 bg-emerald-500/10 text-emerald-300',
      dot: 'bg-emerald-400',
    },
    connecting: {
      text: 'WS 连接中...',
      shortText: 'WS',
      cls: 'border-sky-400/30 bg-sky-500/10 text-sky-300',
      dot: 'bg-sky-400 animate-pulse',
    },
    reconnecting: {
      text: 'WS 自动重连中',
      shortText: '重连',
      cls: 'border-amber-400/35 bg-amber-500/12 text-amber-300',
      dot: 'bg-amber-400 animate-pulse',
    },
    disconnected: {
      text: 'WS 已断开',
      shortText: '断开',
      cls: 'border-rose-400/35 bg-rose-500/10 text-rose-300',
      dot: 'bg-rose-400',
    },
  }[wsStatus];

  const healthData = health && health.kind !== 'offline' ? health.data : null;
  const isLeftOpen = isDesktopLeft ? leftOpenDesktop : leftDrawerOpen;
  const isRightContextActive = activeTab === 'files' && Boolean(selectedPath);
  const isRightOpen = isRightContextActive && (isDesktopRight ? rightOpenDesktop : rightDrawerOpen);

  const sidebarNode = (
    <FileTreeSidebar
      workspace={workspace}
      members={members}
      onlineMembers={onlineMembers}
      activeOperator={activeOperator}
      onChangeOperator={handleChangeOperator}
      activeTab={activeTab}
      onChangeTab={(tab) => {
        setActiveTab(tab);
        if (!isDesktopLeft) closeLeftDrawer(false);
        if (tab === 'chat' && activeChannelId) {
          setUnreadByChannel((prev) => {
            if (!prev[activeChannelId]) return prev;
            const next = { ...prev };
            delete next[activeChannelId];
            return next;
          });
        }
      }}
      channels={channels}
      activeChannelId={activeChannelId}
      unreadByChannel={unreadByChannel}
      onSelectChannel={handleSelectChannel}
      onCreateChannel={handleCreateChannel}
      agentSessions={agentSessions}
      activeAgentSessionId={activeAgentSessionId}
      onSelectAgentSession={handleSelectAgentSession}
      onCreateAgentSession={handleCreateAgentSession}
      tree={tree}
      totalFiles={totalFiles}
      treeLoading={treeLoading}
      treeError={treeError}
      selectedPath={selectedPath}
      workspacePathLabel={healthData?.workspaceDir.path ?? 'workspace_data/default'}
      onSelectFile={(p) => {
        if (!isDesktopLeft) closeLeftDrawer(false);
        void openFile(p);
      }}
      onRefreshTree={() => void refreshTree(false)}
      onCreateFile={handleCreateFile}
      onCreateFolder={handleCreateFolder}
      onUploadFiles={handleUploadFiles}
      onDeleteEmptyDir={handleDeleteEmptyDir}
      isDrawer={!isDesktopLeft}
      onClose={!isDesktopLeft ? () => closeLeftDrawer(true) : undefined}
      closeButtonRef={!isDesktopLeft ? leftDrawerCloseBtnRef : undefined}
    />
  );

  const versionPanelNode = (
    <VersionHistoryPanel
      selectedPath={activeTab === 'files' ? selectedPath : null}
      activeVersion={fileDetail?.version ?? null}
      latestVersion={fileDetail?.latestVersion ?? null}
      versions={versions}
      loading={versionsLoading}
      restoringVersion={restoringVersion}
      members={members}
      onSelectVersion={(ver) => {
        if (selectedPath) void openFile(selectedPath, ver);
      }}
      onRestoreVersion={(ver) => void handleRestoreVersion(ver)}
      isDrawer={!isDesktopRight}
      onClose={
        isDesktopRight
          ? () => setRightOpenDesktop(false)
          : () => closeRightDrawer(true)
      }
      closeButtonRef={!isDesktopRight ? rightDrawerCloseBtnRef : undefined}
    />
  );

  return (
    <div className="flex h-screen w-screen flex-col overflow-hidden bg-[#0d1117] text-[#eef2f6]">
      {/* 顶栏 */}
      <header className="flex h-12 shrink-0 items-center justify-between gap-2 border-b border-white/10 bg-[#090d12] px-2.5 sm:px-4">
        <div className="flex min-w-0 items-center gap-2">
          <button
            ref={leftToggleBtnRef}
            type="button"
            data-testid="btn-toggle-left-sidebar"
            aria-expanded={isLeftOpen}
            aria-label={isLeftOpen ? '收起工作空间导航栏' : '展开工作空间导航栏'}
            title={isLeftOpen ? '收起左侧导航栏' : '展开左侧导航栏'}
            onClick={handleToggleLeftSidebar}
            className={`inline-flex h-8 w-8 shrink-0 items-center justify-center rounded-md border transition focus:outline-none focus:ring-2 focus:ring-emerald-400/50 ${
              isLeftOpen
                ? 'border-emerald-400/35 bg-emerald-500/12 text-emerald-200 hover:bg-emerald-500/20'
                : 'border-white/12 bg-[#161c24] text-[#c9d4e3] hover:border-white/25 hover:text-white'
            }`}
          >
            <svg width="16" height="16" viewBox="0 0 16 16" fill="none" aria-hidden="true">
              <rect x="1.75" y="2.5" width="12.5" height="11" rx="2" stroke="currentColor" strokeWidth="1.4" />
              <path d="M5.75 2.5v11" stroke="currentColor" strokeWidth="1.4" />
            </svg>
          </button>

          <svg width="24" height="24" viewBox="0 0 80 80" aria-hidden="true" className="shrink-0">
            <rect width="80" height="80" rx="20" fill="#182b30" />
            <rect x="12" y="23" width="36" height="33" rx="9" fill="none" stroke="#a6e7cf" strokeWidth="6" />
            <rect x="32" y="23" width="36" height="33" rx="9" fill="none" stroke="#f1faf5" strokeWidth="6" />
            <circle cx="40" cy="39.5" r="5" fill="#34d399" />
          </svg>
          <span className="truncate whitespace-nowrap text-sm font-bold tracking-tight">
            Co-Do 库都
          </span>
        </div>

        <div className="flex shrink-0 items-center gap-1.5 sm:gap-2">
          <span
            data-testid="header-operator-badge"
            className="hidden whitespace-nowrap rounded-full border border-white/10 bg-[#161c24] px-2.5 py-1 text-xs text-[#a7b4c6] md:inline-flex"
          >
            身份：<strong className="ml-1 text-[#eef2f6]">{operatorName}</strong>
          </span>
          <span
            data-testid="ws-status-badge"
            title={wsBadge.text}
            className={`inline-flex items-center gap-1.5 whitespace-nowrap rounded-full border px-2 py-1 text-[11px] font-semibold sm:px-2.5 ${wsBadge.cls}`}
          >
            <span className={`h-1.5 w-1.5 shrink-0 rounded-full ${wsBadge.dot}`} />
            <span className="hidden sm:inline">{wsBadge.text}</span>
            <span className="sm:hidden">{wsBadge.shortText}</span>
          </span>
          <button
            type="button"
            data-testid="overall-status-badge"
            title={overallBadge.text}
            onClick={() => setActiveTab('system')}
            className={`inline-flex items-center gap-1.5 whitespace-nowrap rounded-full border px-2 py-1 text-[11px] font-semibold transition hover:brightness-110 sm:px-2.5 sm:text-xs ${overallBadge.cls}`}
          >
            <span className={`h-2 w-2 shrink-0 rounded-full ${overallBadge.dot}`} />
            <span className="hidden lg:inline">{overallBadge.text}</span>
            <span className="lg:hidden">{overallBadge.shortText}</span>
          </button>
          <button
            type="button"
            onClick={() => void refreshAll(false)}
            disabled={loadingHealth}
            aria-label="刷新连接与目录状态"
            title="刷新连接与目录状态"
            className="inline-flex h-8 w-8 shrink-0 items-center justify-center rounded-md border border-white/15 bg-[#161c24] text-xs font-medium text-[#eef2f6] transition hover:border-emerald-400/50 hover:bg-[#1c2430] disabled:opacity-50"
          >
            {loadingHealth ? '…' : '↻'}
          </button>
        </div>
      </header>

      {/* 顶部全局 Toast */}
      {toast && (
        <div
          data-testid="toast-banner"
          className={`flex items-center justify-between border-b px-4 py-2 text-xs font-medium ${
            toast.kind === 'ok'
              ? 'border-emerald-400/30 bg-emerald-500/12 text-emerald-200'
              : toast.kind === 'info'
                ? 'border-amber-400/35 bg-amber-500/15 text-amber-200'
                : 'border-rose-400/35 bg-rose-500/15 text-rose-200'
          }`}
        >
          <span>{toast.text}</span>
          <button
            type="button"
            onClick={() => setToast(null)}
            className="ml-4 text-[11px] opacity-75 hover:opacity-100"
          >
            ✕
          </button>
        </div>
      )}

      {/* 三栏主工作台（桌面端平滑折叠，窄屏端自动切换为无障碍覆盖抽屉） */}
      <div className="flex min-h-0 flex-1 overflow-hidden">
        {isDesktopLeft && (
          <div
            data-testid="left-sidebar-slot"
            data-open={leftOpenDesktop ? 'true' : 'false'}
            aria-hidden={!leftOpenDesktop}
            inert={!leftOpenDesktop}
            className="codo-sidebar-slot codo-sidebar-slot-left"
          >
            <div className="codo-sidebar-inner">{sidebarNode}</div>
          </div>
        )}

        {/* 中央工作区 */}
        <main className="flex min-w-0 flex-1 flex-col overflow-hidden">
          {activeTab === 'chat' && health?.kind === 'ok' ? (
            <ChatWorkspace
              channel={activeChannel}
              messages={activeChannelId ? (messagesByChannel[activeChannelId] ?? []) : []}
              loading={chatLoading}
              sending={chatSending}
              members={members}
              onlineMembers={onlineMembers}
              activeOperator={activeOperator}
              fileTree={tree}
              onSendMessage={handleSendMessage}
              onOpenFileLatest={(p) => handleOpenFileFromChat(p)}
              onOpenFileSnapshot={(p, v) => handleOpenFileFromChat(p, v)}
              onOpenAgentSession={handleSelectAgentSession}
            />
          ) : activeTab === 'agent' && health?.kind === 'ok' ? (
            <AgentWorkspace
              session={activeAgentSession}
              runs={activeAgentSessionId ? (agentRunsBySession[activeAgentSessionId] ?? []) : []}
              events={
                activeAgentSessionId ? (agentEventsBySession[activeAgentSessionId] ?? []) : []
              }
              handoffs={
                activeAgentSessionId ? (agentHandoffsBySession[activeAgentSessionId] ?? []) : []
              }
              pendingChangeset={
                activeAgentSessionId ? (pendingChangesetBySession[activeAgentSessionId] ?? null) : null
              }
              changesetHistory={
                activeAgentSessionId ? (changesetHistoryBySession[activeAgentSessionId] ?? []) : []
              }
              loading={agentLoading}
              starting={Boolean(activeAgentSessionId && agentStartingBySession[activeAgentSessionId])}
              canceling={agentCanceling}
              handoffBusy={handoffBusy}
              changesetBusy={changesetBusy}
              changesetConflicts={
                activeAgentSessionId ? (changesetConflictsBySession[activeAgentSessionId] ?? []) : []
              }
              changesetDiffRefreshToken={
                activeAgentSessionId ? (changesetDiffTokenBySession[activeAgentSessionId] ?? 0) : 0
              }
              activeStream={
                activeAgentSessionId ? (agentStreamBySession[activeAgentSessionId] ?? null) : null
              }
              activeOperator={activeOperator}
              members={members}
              onlineMembers={onlineMembers}
              channels={channels}
              agentProviderLabel={healthData?.agentModel ?? 'mock-co-do'}
              onStartRun={handleStartAgentRun}
              onCancelRun={handleCancelAgentRun}
              onRequestHandoff={handleRequestHandoff}
              onResolveHandoff={handleResolveHandoff}
              onDirectHandoff={handleDirectHandoff}
              onRefreshChangesets={(sid) => void refreshSessionChangesets(sid)}
              onClearChangesetConflicts={(sid) =>
                setChangesetConflictsBySession((prev) => ({ ...prev, [sid]: [] }))
              }
              onCommitChangeset={handleCommitChangeset}
              onDiscardChangeset={handleDiscardChangeset}
              onCreateSessionClick={() => void handleCreateAgentSession('协作任务会话', activeChannelId ?? 'general')}
              onOpenFileLatest={(p) => handleOpenFileFromChat(p)}
              onOpenChannel={handleSelectChannel}
            />
          ) : activeTab === 'files' && health?.kind === 'ok' ? (
            <FileWorkspace
              file={fileDetail}
              loading={fileLoading}
              error={fileError}
              saving={saving}
              members={members}
              versionCount={versions.length}
              versionPanelOpen={isRightOpen}
              onToggleVersionPanel={handleToggleRightPanel}
              onSaveText={handleSaveText}
              onUploadNewVersion={handleUploadNewVersion}
              onDeleteFile={handleDeleteCurrentFile}
              onBackToLatest={() => {
                if (fileDetail) void openFile(fileDetail.path);
              }}
              onRestoreViewingVersion={(ver) => void handleRestoreVersion(ver)}
              onEditingChange={(ed) => {
                isEditingRef.current = ed;
              }}
            />
          ) : (
            <div className="flex-1 overflow-y-auto px-4 py-5 sm:px-6">
              <div className="mx-auto w-full max-w-4xl space-y-5">
                {health?.kind === 'offline' && (
                  <section
                    data-testid="offline-banner"
                    className="rounded-xl border border-rose-400/40 bg-rose-500/10 p-4"
                  >
                    <div className="flex flex-wrap items-center justify-between gap-3">
                      <div>
                        <h2 className="text-sm font-bold text-rose-300">后端服务离线（无法连接）</h2>
                        <p className="mt-1 text-xs text-[#eef2f6]/80">{health.reason}</p>
                        <p className="mt-1.5 font-mono text-[11px] text-[#9aa7b8]">
                          提示：请在仓库根目录执行 scripts/dev.ps1 启动本地前后端
                        </p>
                      </div>
                      <button
                        type="button"
                        onClick={() => void refreshAll(true)}
                        className="rounded-md bg-rose-400 px-3.5 py-1.5 text-xs font-bold text-[#1f060a] transition hover:brightness-110"
                      >
                        重新检查连接
                      </button>
                    </div>
                  </section>
                )}

                {health?.kind === 'degraded' && (
                  <section
                    data-testid="degraded-banner"
                    className="rounded-xl border border-amber-400/45 bg-amber-500/10 p-4"
                  >
                    <div className="flex flex-wrap items-center justify-between gap-3">
                      <div>
                        <h2 className="text-sm font-bold text-amber-300">
                          服务部分异常（HTTP 503 降级）
                        </h2>
                        <p className="mt-1 text-xs text-[#eef2f6]/85">
                          Go 后端进程在线，但以下关键依赖检查未通过：
                          {health.data.database === 'error' && (
                            <span className="ml-2 rounded bg-rose-500/20 px-1.5 py-0.5 font-semibold text-rose-300">
                              SQLite 数据库异常
                            </span>
                          )}
                          {health.data.workspaceDir.status === 'error' && (
                            <span className="ml-2 rounded bg-rose-500/20 px-1.5 py-0.5 font-semibold text-rose-300">
                              共享工作目录不可访问/不可写
                            </span>
                          )}
                        </p>
                      </div>
                      <button
                        type="button"
                        onClick={() => void refreshAll(true)}
                        className="rounded-md bg-amber-400 px-3.5 py-1.5 text-xs font-bold text-[#241502] transition hover:brightness-110"
                      >
                        重新探测
                      </button>
                    </div>
                  </section>
                )}

                {health?.kind === 'ok' && (
                  <section
                    data-testid="healthy-banner"
                    className="rounded-xl border border-emerald-400/30 bg-emerald-500/10 p-4"
                  >
                    <div className="flex flex-wrap items-center justify-between gap-3">
                      <div>
                        <h2 className="text-sm font-bold text-emerald-300">
                          系统联调全链路正常 ✓
                        </h2>
                        <p className="mt-1 text-xs text-[#eef2f6]/80">
                          Go 后端、SQLite（WAL + 外键）、受限工作目录、对象快照库与 WebSocket 实时事件总线均在线。
                        </p>
                      </div>
                      <span className="rounded-md border border-emerald-400/30 bg-[#0d1117]/60 px-2.5 py-1 font-mono text-[11px] text-emerald-300">
                        {health.data.version}
                      </span>
                    </div>
                  </section>
                )}

                <section className="grid grid-cols-1 gap-3.5 sm:grid-cols-2">
                  <StatusCard
                    title="Go 后端服务 & WebSocket 总线"
                    status={health?.kind === 'offline' ? 'error' : health ? 'ok' : 'pending'}
                    value={
                      health?.kind === 'offline'
                        ? '离线'
                        : healthData
                          ? `在线 · ${healthData.version}`
                          : '检测中...'
                    }
                    detail={
                      healthData
                        ? `最近响应：${formatTime(healthData.timestamp)} · 实时通道：${wsBadge.text}`
                        : '监听 127.0.0.1，经 Vite /api + ws 透明代理'
                    }
                  />
                  <StatusCard
                    title="SQLite 本地数据库"
                    status={
                      !healthData ? 'pending' : healthData.database === 'ok' ? 'ok' : 'error'
                    }
                    value={
                      !healthData
                        ? '等待检测'
                        : healthData.database === 'ok'
                          ? '连通正常 (WAL + 外键)'
                          : '连接或查询异常'
                    }
                    detail="承载工作空间、成员、文件版本、频道与持久化群聊消息"
                  />
                  <StatusCard
                    title="共享工作目录 (策略 1)"
                    status={
                      !healthData
                        ? 'pending'
                        : healthData.workspaceDir.status === 'ok'
                          ? 'ok'
                          : 'error'
                    }
                    value={
                      !healthData
                        ? '等待检测'
                        : healthData.workspaceDir.status === 'ok'
                          ? '可读可写 (os.Root 守卫)'
                          : '目录缺失或不可写'
                    }
                    detail={`相对路径：${healthData?.workspaceDir.path ?? 'workspace_data/default'}`}
                  />
                  <StatusCard
                    title="Agent 运行引擎与密钥状态"
                    status={
                      !healthData
                        ? 'pending'
                        : healthData.agentProvider === 'deepseek' && !healthData.deepseekConfigured
                          ? 'error'
                          : 'ok'
                    }
                    value={
                      !healthData
                        ? '等待检测'
                        : healthData.agentProvider === 'deepseek'
                          ? `DeepSeek (${healthData.agentModel || 'deepseek-chat'})`
                          : `内置演示 Mock (${healthData.agentModel || 'mock-co-do'})`
                    }
                    detail={
                      healthData?.deepseekConfigured
                        ? '已检测到 .env 密钥（物理隔离，后端绝不向前端或日志泄露）'
                        : '未配置 Key 时在 auto 模式自动走 Mock 引擎，可完整体验流式围观与文件工具'
                    }
                  />
                </section>

                <section className="rounded-xl border border-white/10 bg-[#161c24] p-4">
                  <div className="text-xs font-semibold text-[#9aa7b8]">MVP 垂直里程碑进度</div>
                  <div className="mt-2.5 grid grid-cols-2 gap-2 sm:grid-cols-3">
                    {ROADMAP.map((item) => (
                      <div
                        key={item.id}
                        className={`rounded-lg border px-3 py-2 text-xs ${
                          item.state === 'active'
                            ? 'border-emerald-400/45 bg-emerald-500/12 text-emerald-200'
                            : item.state === 'done'
                              ? 'border-emerald-400/20 bg-emerald-500/5 text-emerald-300/80'
                              : item.state === 'next'
                                ? 'border-sky-400/25 bg-sky-500/5 text-sky-200/90'
                                : 'border-white/8 bg-[#11161d] text-[#8b9bb0]'
                        }`}
                      >
                        <div className="font-mono text-[11px] font-bold">
                          {item.id} {item.state === 'done' ? '✓' : ''}
                        </div>
                        <div className="mt-0.5">{item.label}</div>
                      </div>
                    ))}
                  </div>
                </section>
              </div>
            </div>
          )}
        </main>

        {/* 右侧版本历史栏（B1：仅文件视图出现；桌面端平滑折叠，窄屏端走右侧抽屉） */}
        {activeTab === 'files' && isDesktopRight && (
          <div
            data-testid="right-sidebar-slot"
            data-open={isRightOpen ? 'true' : 'false'}
            aria-hidden={!isRightOpen}
            inert={!isRightOpen}
            className="codo-sidebar-slot codo-sidebar-slot-right"
          >
            <div className="codo-sidebar-inner">{versionPanelNode}</div>
          </div>
        )}
      </div>

      {/* 窄屏/手机端左侧导航覆盖抽屉（<1024px） */}
      {!isDesktopLeft && (
        <div
          data-testid="left-sidebar-drawer"
          data-open={leftDrawerOpen ? 'true' : 'false'}
          role="dialog"
          aria-modal={leftDrawerOpen ? 'true' : undefined}
          aria-label="工作空间导航抽屉"
          aria-hidden={!leftDrawerOpen}
          inert={!leftDrawerOpen}
          className="codo-drawer-root"
        >
          <button
            type="button"
            aria-label="关闭工作空间导航抽屉"
            className="codo-drawer-backdrop"
            onClick={() => closeLeftDrawer(true)}
          />
          <div className="codo-drawer-panel-left">{sidebarNode}</div>
        </div>
      )}

      {/* 窄屏/中屏右侧版本历史覆盖抽屉（文件视图且 <1280px） */}
      {activeTab === 'files' && !isDesktopRight && (
        <div
          data-testid="right-sidebar-drawer"
          data-open={rightDrawerOpen ? 'true' : 'false'}
          role="dialog"
          aria-modal={rightDrawerOpen ? 'true' : undefined}
          aria-label="版本历史抽屉"
          aria-hidden={!rightDrawerOpen}
          inert={!rightDrawerOpen}
          className="codo-drawer-root"
        >
          <button
            type="button"
            aria-label="关闭版本历史抽屉"
            className="codo-drawer-backdrop"
            onClick={() => closeRightDrawer(true)}
          />
          <div className="codo-drawer-panel-right">{versionPanelNode}</div>
        </div>
      )}

      {/* 底部状态栏（单行不折行，移动端精简展示） */}
      <footer className="flex h-7 shrink-0 items-center justify-between gap-3 overflow-hidden border-t border-white/10 bg-[#090d12] px-3 text-[11px] whitespace-nowrap text-[#8b9bb0] sm:px-4">
        <div className="flex min-w-0 items-center gap-3">
          <span className="truncate font-medium text-[#a7b4c6]">
            {workspace ? workspace.name : '未连接工作空间'}
          </span>
          {lastChecked && (
            <span className="hidden md:inline">上次检测：{lastChecked}</span>
          )}
        </div>
        <div className="flex shrink-0 items-center gap-3">
          <span>在线 {onlineMembers.length}</span>
          <span className="hidden sm:inline">会话 {agentSessions.length}</span>
          <span className="hidden sm:inline">频道 {channels.length}</span>
          <span>文件 {totalFiles}</span>
        </div>
      </footer>

      {/* 409 版本冲突弹窗 */}
      {conflictState && (
        <ConflictModal
          conflict={conflictState.info}
          message={conflictState.message}
          members={members}
          canSaveCopy={conflictState.draftContent !== undefined}
          suggestedCopyPath={suggestedCopyPath}
          busy={saving}
          onSaveAsCopy={() => void handleConflictSaveCopy()}
          onReloadLatest={() => void handleConflictReloadLatest()}
          onCancel={() => setConflictState(null)}
        />
      )}
    </div>
  );
}

function StatusCard({
  title,
  status,
  value,
  detail,
}: {
  title: string;
  status: 'ok' | 'error' | 'neutral' | 'pending';
  value: string;
  detail: string;
}) {
  const pill = {
    ok: { text: 'OK', cls: 'bg-emerald-500/15 text-emerald-300 border-emerald-400/30' },
    error: { text: 'ERROR', cls: 'bg-rose-500/15 text-rose-300 border-rose-400/35' },
    neutral: { text: 'OPTIONAL', cls: 'bg-white/5 text-[#9aa7b8] border-white/10' },
    pending: { text: 'CHECK', cls: 'bg-sky-500/15 text-sky-300 border-sky-400/30' },
  }[status];

  return (
    <div className="rounded-xl border border-white/10 bg-[#161c24] p-4">
      <div className="flex items-center justify-between gap-2">
        <span className="text-xs font-medium text-[#9aa7b8]">{title}</span>
        <span className={`rounded-full border px-2 py-0.5 font-mono text-[10px] font-bold ${pill.cls}`}>
          {pill.text}
        </span>
      </div>
      <div className="mt-2 text-sm font-bold text-[#eef2f6]">{value}</div>
      <div className="mt-1 text-xs leading-relaxed text-[#697689]">{detail}</div>
    </div>
  );
}
