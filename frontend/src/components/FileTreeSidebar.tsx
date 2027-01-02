import { useEffect, useMemo, useState, type ChangeEvent, type RefObject } from 'react';
import {
  formatBytes,
  type AgentSession,
  type ChannelInfo,
  type MemberInfo,
  type OnlineMember,
  type TreeNode,
  type WorkspaceInfo,
} from '../api/client';

interface FileTreeSidebarProps {
  workspace: WorkspaceInfo | null;
  members: MemberInfo[];
  onlineMembers: OnlineMember[];
  activeOperator: string;
  onChangeOperator: (memberId: string) => void;
  activeTab: 'chat' | 'agent' | 'files' | 'system';
  onChangeTab: (tab: 'chat' | 'agent' | 'files' | 'system') => void;
  // M2 频道
  channels: ChannelInfo[];
  activeChannelId: string | null;
  unreadByChannel: Record<string, number>;
  onSelectChannel: (channelId: string) => void;
  onCreateChannel: (name: string, description: string) => Promise<boolean>;
  // M3 Agent 会话
  agentSessions: AgentSession[];
  activeAgentSessionId: string | null;
  onSelectAgentSession: (sessionId: string) => void;
  onCreateAgentSession: (title: string, channelId: string) => Promise<boolean>;
  onRequestRenameSession: (session: AgentSession) => void;
  onArchiveAgentSession: (session: AgentSession) => void;
  onRestoreAgentSession: (session: AgentSession) => void;
  onRequestDeleteSession: (session: AgentSession) => void;
  sessionActionBusy?: boolean;
  // M1 文件树
  tree: TreeNode[];
  totalFiles: number;
  treeLoading: boolean;
  treeError: string | null;
  selectedPath: string | null;
  workspacePathLabel: string;
  onSelectFile: (path: string) => void;
  onRefreshTree: () => void;
  onCreateFile: (path: string) => Promise<boolean>;
  onCreateFolder: (path: string) => Promise<boolean>;
  onUploadFiles: (files: FileList, dir: string) => Promise<void>;
  onDeleteEmptyDir: (path: string) => Promise<void>;
  // 侧栏 / 抽屉关闭回调
  isDrawer?: boolean;
  onClose?: () => void;
  closeButtonRef?: RefObject<HTMLButtonElement | null>;
}

function roleLabel(role: string): string {
  return role === 'owner' ? '组长' : '成员';
}

function fileIcon(node: TreeNode): string {
  if (node.type === 'dir') return '📁';
  if (node.kind === 'image') return '🖼️';
  if (node.name.endsWith('.md')) return '📝';
  if (/\.(ts|tsx|js|jsx|go|py|cpp|c|h|json|yaml|yml|css|html)$/i.test(node.name)) return '💻';
  return '📄';
}

export function FileTreeSidebar({
  workspace,
  members,
  onlineMembers,
  activeOperator,
  onChangeOperator,
  activeTab,
  onChangeTab,
  channels,
  activeChannelId,
  unreadByChannel,
  onSelectChannel,
  onCreateChannel,
  agentSessions,
  activeAgentSessionId,
  onSelectAgentSession,
  onCreateAgentSession,
  onRequestRenameSession,
  onArchiveAgentSession,
  onRestoreAgentSession,
  onRequestDeleteSession,
  sessionActionBusy = false,
  tree,
  totalFiles,
  treeLoading,
  treeError,
  selectedPath,
  workspacePathLabel,
  onSelectFile,
  onRefreshTree,
  onCreateFile,
  onCreateFolder,
  onUploadFiles,
  onDeleteEmptyDir,
  isDrawer = false,
  onClose,
  closeButtonRef,
}: FileTreeSidebarProps) {
  const [expandedDirs, setExpandedDirs] = useState<Record<string, boolean>>({});
  const [activeDir, setActiveDir] = useState<string>('');
  const [creatingKind, setCreatingKind] = useState<'file' | 'folder' | null>(null);
  const [createInput, setCreateInput] = useState('');
  const [creatingBusy, setCreatingBusy] = useState(false);

  // 分区折叠状态（默认全部展开，方便随时释放垂直空间）
  const [channelsOpen, setChannelsOpen] = useState(true);
  const [agentsOpen, setAgentsOpen] = useState(true);
  const [filesOpen, setFilesOpen] = useState(true);

  // 新建频道内联表单
  const [creatingChannel, setCreatingChannel] = useState(false);
  const [channelNameInput, setChannelNameInput] = useState('');
  const [channelDescInput, setChannelDescInput] = useState('');
  const [channelBusy, setChannelBusy] = useState(false);

  // 新建 Agent 会话内联表单
  const [creatingAgent, setCreatingAgent] = useState(false);
  const [agentTitleInput, setAgentTitleInput] = useState('');
  const [agentChannelInput, setAgentChannelInput] = useState('general');
  const [agentBusy, setAgentBusy] = useState(false);
  const [agentScope, setAgentScope] = useState<'active' | 'archived'>('active');

  const isCurrentOwner = useMemo(
    () => members.find((m) => m.id === activeOperator)?.role === 'owner',
    [members, activeOperator],
  );
  const activeAgentSessions = useMemo(
    () => agentSessions.filter((s) => !s.archivedAt),
    [agentSessions],
  );
  const archivedAgentSessions = useMemo(
    () => agentSessions.filter((s) => Boolean(s.archivedAt)),
    [agentSessions],
  );
  const visibleAgentSessions =
    agentScope === 'active' ? activeAgentSessions : archivedAgentSessions;

  const activeSessionArchived = useMemo(() => {
    if (!activeAgentSessionId) return null;
    const found = agentSessions.find((s) => s.id === activeAgentSessionId);
    return found ? Boolean(found.archivedAt) : null;
  }, [activeAgentSessionId, agentSessions]);

  // 仅在切换选中会话或当前选中会话自身归档态翻转时同步分组，避免其他成员新建/更新会话打断手动筛选
  useEffect(() => {
    if (!activeAgentSessionId || activeSessionArchived === null) return;
    const desired = activeSessionArchived ? 'archived' : 'active';
    setAgentScope((prev) => (prev === desired ? prev : desired));
  }, [activeAgentSessionId, activeSessionArchived]);

  const onlineMap = new Map<string, number>();
  for (const item of onlineMembers) {
    onlineMap.set(item.memberId, item.connections);
  }
  const totalUnread = Object.values(unreadByChannel).reduce((sum, n) => sum + n, 0);
  const runningAgentCount = agentSessions.filter((s) => s.status === 'running').length;

  const toggleDir = (dirPath: string) => {
    setExpandedDirs((prev) => ({ ...prev, [dirPath]: !(prev[dirPath] ?? true) }));
    setActiveDir(dirPath);
  };

  const handleOpenCreate = (kind: 'file' | 'folder') => {
    setFilesOpen(true);
    setCreatingKind(kind);
    const prefix = activeDir ? `${activeDir}/` : '';
    setCreateInput(kind === 'file' ? `${prefix}新笔记.md` : `${prefix}docs`);
  };

  const handleSubmitCreate = async () => {
    const trimmed = createInput.trim();
    if (!trimmed || !creatingKind) return;
    setCreatingBusy(true);
    const ok =
      creatingKind === 'file' ? await onCreateFile(trimmed) : await onCreateFolder(trimmed);
    setCreatingBusy(false);
    if (ok) {
      setCreatingKind(null);
      setCreateInput('');
      if (creatingKind === 'folder') {
        setExpandedDirs((prev) => ({ ...prev, [trimmed]: true }));
        setActiveDir(trimmed);
      }
    }
  };

  const handleSubmitChannel = async () => {
    const name = channelNameInput.trim();
    if (!name) return;
    setChannelBusy(true);
    const ok = await onCreateChannel(name, channelDescInput.trim());
    setChannelBusy(false);
    if (ok) {
      setCreatingChannel(false);
      setChannelNameInput('');
      setChannelDescInput('');
    }
  };

  const handleSubmitAgentSession = async () => {
    setAgentBusy(true);
    const ok = await onCreateAgentSession(agentTitleInput.trim(), agentChannelInput);
    setAgentBusy(false);
    if (ok) {
      setCreatingAgent(false);
      setAgentTitleInput('');
    }
  };

  const handleFileInputChange = async (e: ChangeEvent<HTMLInputElement>) => {
    const files = e.target.files;
    if (files && files.length > 0) {
      await onUploadFiles(files, activeDir);
    }
    e.target.value = '';
  };

  const renderNodes = (nodes: TreeNode[], depth = 0) =>
    nodes.map((node) => {
      if (node.type === 'dir') {
        const isOpen = expandedDirs[node.path] ?? true;
        const isTargetDir = activeDir === node.path;
        const isEmpty = !node.children || node.children.length === 0;
        return (
          <div key={node.path}>
            <div
              className={`group flex items-center justify-between rounded-md py-1.5 pr-2 text-[12.5px] transition ${
                isTargetDir
                  ? 'bg-sky-500/12 text-sky-200'
                  : 'text-[#d4dde8] hover:bg-white/5 hover:text-white'
              }`}
              style={{ paddingLeft: `${8 + depth * 10}px` }}
            >
              <button
                type="button"
                onClick={() => toggleDir(node.path)}
                className="flex min-w-0 flex-1 items-center gap-1.5 text-left"
              >
                <span className="w-3 shrink-0 text-[11px] text-[#8b9bb0]">
                  {isOpen ? '▾' : '▸'}
                </span>
                <span className="shrink-0">{fileIcon(node)}</span>
                <span className="truncate font-medium" title={node.path}>
                  {node.name}
                </span>
              </button>
              {isEmpty && (
                <button
                  type="button"
                  title="删除空目录"
                  data-testid={`delete-dir-${node.path}`}
                  onClick={() => void onDeleteEmptyDir(node.path)}
                  className="hidden rounded px-1.5 py-0.5 text-[11px] text-rose-300/90 hover:bg-rose-500/20 group-hover:inline-block"
                >
                  删
                </button>
              )}
            </div>
            {isOpen && node.children && node.children.length > 0 && (
              <div>{renderNodes(node.children, depth + 1)}</div>
            )}
          </div>
        );
      }

      const isSelected = activeTab === 'files' && selectedPath === node.path;
      return (
        <button
          key={node.path}
          type="button"
          data-testid={`file-node-${node.path}`}
          onClick={() => {
            onChangeTab('files');
            onSelectFile(node.path);
          }}
          className={`flex w-full items-center justify-between gap-1.5 rounded-md py-1.5 pr-2 text-left text-[12.5px] transition ${
            isSelected
              ? 'bg-emerald-500/15 font-semibold text-emerald-200 ring-1 ring-emerald-400/35'
              : 'text-[#d4dde8] hover:bg-white/5 hover:text-white'
          }`}
          style={{ paddingLeft: `${14 + depth * 10}px` }}
        >
          <span className="flex min-w-0 items-center gap-1.5">
            <span className="shrink-0">{fileIcon(node)}</span>
            <span className="truncate" title={node.path}>
              {node.name}
            </span>
          </span>
          <span className="shrink-0 rounded bg-white/8 px-1.5 py-0.5 font-mono text-[11px] text-[#a7b4c6]">
            v{node.version ?? 1}
          </span>
        </button>
      );
    });

  return (
    <aside
      aria-label="工作空间导航侧栏"
      className={`flex h-full shrink-0 flex-col border-r border-white/10 bg-[#11161d] ${
        isDrawer ? 'w-[min(86vw,20rem)] shadow-2xl' : 'w-72'
      }`}
    >
      {/* 工作空间头 */}
      <div className="border-b border-white/10 px-3.5 py-2.5">
        <div className="flex items-center justify-between gap-2">
          <div className="flex min-w-0 items-center gap-2">
            <span className="truncate text-sm font-bold text-[#eef2f6]" data-testid="sidebar-workspace-name">
              {workspace?.name ?? '等待连接工作空间'}
            </span>
            {workspace && (
              <span
                data-testid="workspace-revision-badge"
                className="shrink-0 rounded border border-white/10 bg-[#1c2430] px-1.5 py-0.5 font-mono text-[11px] text-[#a7b4c6]"
              >
                #{workspace.revision}
              </span>
            )}
          </div>
          {isDrawer && onClose && (
            <button
              ref={closeButtonRef}
              type="button"
              data-testid="btn-close-left-drawer"
              onClick={onClose}
              aria-label="关闭导航抽屉"
              className="inline-flex h-7 w-7 shrink-0 items-center justify-center rounded-md text-[#9aa7b8] transition hover:bg-white/10 hover:text-white focus:outline-none focus:ring-2 focus:ring-emerald-400/50"
            >
              <svg width="14" height="14" viewBox="0 0 16 16" fill="none" aria-hidden="true">
                <path
                  d="M4 4l8 8M12 4l-8 8"
                  stroke="currentColor"
                  strokeWidth="1.5"
                  strokeLinecap="round"
                />
              </svg>
            </button>
          )}
        </div>
        <p className="mt-0.5 truncate text-xs text-[#8b9bb0]">
          {workspace?.description ?? '请确认本地 Go 后端服务已启动'}
        </p>
      </div>

      {/* 主视图切换 */}
      <div className="border-b border-white/10 px-2.5 py-2">
        <div className="grid grid-cols-4 gap-1">
          <button
            type="button"
            data-testid="nav-tab-chat"
            onClick={() => onChangeTab('chat')}
            className={`relative rounded-md px-1.5 py-1.5 text-xs font-semibold transition ${
              activeTab === 'chat'
                ? 'bg-emerald-500/16 text-emerald-200 ring-1 ring-emerald-400/35'
                : 'bg-[#161c24] text-[#a7b4c6] hover:text-white'
            }`}
          >
            群聊
            {totalUnread > 0 && (
              <span
                data-testid="nav-chat-unread-badge"
                className="ml-1 rounded-full bg-rose-500 px-1 py-0.2 font-mono text-[10px] font-bold text-white"
              >
                {totalUnread}
              </span>
            )}
          </button>
          <button
            type="button"
            data-testid="nav-tab-agent"
            onClick={() => onChangeTab('agent')}
            className={`relative rounded-md px-1.5 py-1.5 text-xs font-semibold transition ${
              activeTab === 'agent'
                ? 'bg-violet-500/20 text-violet-200 ring-1 ring-violet-400/35'
                : 'bg-[#161c24] text-[#a7b4c6] hover:text-white'
            }`}
          >
            Agent
            {runningAgentCount > 0 && (
              <span
                data-testid="nav-agent-running-dot"
                className="ml-1 inline-block h-1.5 w-1.5 animate-pulse rounded-full bg-emerald-400 align-middle"
              />
            )}
          </button>
          <button
            type="button"
            data-testid="nav-tab-files"
            onClick={() => onChangeTab('files')}
            className={`rounded-md px-1.5 py-1.5 text-xs font-semibold transition ${
              activeTab === 'files'
                ? 'bg-emerald-500/16 text-emerald-200 ring-1 ring-emerald-400/35'
                : 'bg-[#161c24] text-[#a7b4c6] hover:text-white'
            }`}
          >
            文件
          </button>
          <button
            type="button"
            data-testid="nav-tab-system"
            onClick={() => onChangeTab('system')}
            className={`rounded-md px-1.5 py-1.5 text-xs font-semibold transition ${
              activeTab === 'system'
                ? 'bg-emerald-500/16 text-emerald-200 ring-1 ring-emerald-400/35'
                : 'bg-[#161c24] text-[#a7b4c6] hover:text-white'
            }`}
          >
            联调
          </button>
        </div>
      </div>

      {/* 可滚动导航主体：讨论频道 + Agent 会话 + 共享文件树 */}
      <div className="flex min-h-0 flex-1 flex-col overflow-y-auto">
        {/* 讨论频道区块 */}
        <div className="border-b border-white/10 px-2.5 py-2">
          <div className="flex items-center justify-between px-1">
            <button
              type="button"
              onClick={() => setChannelsOpen((v) => !v)}
              aria-expanded={channelsOpen}
              className="flex items-center gap-1 text-xs font-semibold text-[#9aa7b8] hover:text-[#eef2f6]"
            >
              <span className="w-3 text-[11px]">{channelsOpen ? '▾' : '▸'}</span>
              <span>讨论频道 ({channels.length})</span>
            </button>
            <button
              type="button"
              data-testid="btn-new-channel"
              onClick={() => {
                setChannelsOpen(true);
                setCreatingChannel((v) => !v);
              }}
              title="新建讨论频道"
              className="rounded border border-white/12 bg-[#161c24] px-2 py-0.5 text-[11px] font-medium text-[#eef2f6] transition hover:border-emerald-400/45 hover:bg-[#1c2430]"
            >
              + 频道
            </button>
          </div>

          {channelsOpen && (
            <>
              {creatingChannel && (
                <div className="mt-2 rounded-lg border border-white/10 bg-[#161c24] p-2">
                  <input
                    type="text"
                    data-testid="create-channel-name-input"
                    value={channelNameInput}
                    onChange={(e) => setChannelNameInput(e.target.value)}
                    onKeyDown={(e) => {
                      if (e.key === 'Enter') void handleSubmitChannel();
                      if (e.key === 'Escape') setCreatingChannel(false);
                    }}
                    placeholder="频道名称（如：实验答辩）"
                    autoFocus
                    className="w-full rounded border border-white/15 bg-[#0d1117] px-2 py-1 text-base text-white outline-none focus:border-emerald-400/60 sm:text-xs"
                  />
                  <input
                    type="text"
                    data-testid="create-channel-desc-input"
                    value={channelDescInput}
                    onChange={(e) => setChannelDescInput(e.target.value)}
                    onKeyDown={(e) => {
                      if (e.key === 'Enter') void handleSubmitChannel();
                    }}
                    placeholder="可选：频道说明"
                    className="mt-1.5 w-full rounded border border-white/10 bg-[#0d1117] px-2 py-1 text-base text-[#c9d4e3] outline-none focus:border-emerald-400/50 sm:text-xs"
                  />
                  <div className="mt-1.5 flex justify-end gap-1.5">
                    <button
                      type="button"
                      onClick={() => setCreatingChannel(false)}
                      disabled={channelBusy}
                      className="rounded px-2 py-0.5 text-xs text-[#9aa7b8] hover:bg-white/10"
                    >
                      取消
                    </button>
                    <button
                      type="button"
                      data-testid="create-channel-submit"
                      onClick={() => void handleSubmitChannel()}
                      disabled={channelBusy || !channelNameInput.trim()}
                      className="rounded bg-emerald-400 px-2.5 py-0.5 text-xs font-bold text-[#052318] hover:brightness-110 disabled:opacity-50"
                    >
                      {channelBusy ? '创建中...' : '创建'}
                    </button>
                  </div>
                </div>
              )}

              <div className="mt-1.5 space-y-0.5" data-testid="channel-list">
                {channels.map((ch) => {
                  const isSelected = activeTab === 'chat' && activeChannelId === ch.id;
                  const unread = unreadByChannel[ch.id] ?? 0;
                  return (
                    <button
                      key={ch.id}
                      type="button"
                      data-testid={`channel-item-${ch.id}`}
                      onClick={() => onSelectChannel(ch.id)}
                      className={`flex w-full items-center justify-between gap-2 rounded-md px-2 py-1.5 text-left text-[12.5px] transition ${
                        isSelected
                          ? 'bg-emerald-500/15 font-semibold text-emerald-200 ring-1 ring-emerald-400/35'
                          : 'text-[#d4dde8] hover:bg-white/5 hover:text-white'
                      }`}
                    >
                      <span className="truncate">
                        <span className="mr-1 text-[#8b9bb0]">#</span>
                        {ch.name}
                      </span>
                      {unread > 0 ? (
                        <span
                          data-testid={`channel-unread-${ch.id}`}
                          className="shrink-0 rounded-full bg-rose-500 px-1.5 py-0.2 font-mono text-[11px] font-bold text-white"
                        >
                          {unread}
                        </span>
                      ) : ch.messageCount > 0 ? (
                        <span className="shrink-0 font-mono text-[11px] text-[#8b9bb0]">
                          {ch.messageCount}
                        </span>
                      ) : null}
                    </button>
                  );
                })}
              </div>
            </>
          )}
        </div>

        {/* M3 Agent 会话区块 */}
        <div className="border-b border-white/10 px-2.5 py-2">
          <div className="flex items-center justify-between px-1">
            <button
              type="button"
              onClick={() => setAgentsOpen((v) => !v)}
              aria-expanded={agentsOpen}
              className="flex items-center gap-1 text-xs font-semibold text-[#9aa7b8] hover:text-[#eef2f6]"
            >
              <span className="w-3 text-[11px]">{agentsOpen ? '▾' : '▸'}</span>
              <span>Agent 会话 ({activeAgentSessions.length})</span>
            </button>
            <button
              type="button"
              data-testid="btn-new-agent-session"
              onClick={() => {
                setAgentsOpen(true);
                setCreatingAgent((v) => !v);
                if (!agentChannelInput && channels.length > 0) {
                  setAgentChannelInput(channels[0].id);
                }
              }}
              title="新建共享 Agent 会话"
              className="rounded border border-white/12 bg-[#161c24] px-2 py-0.5 text-[11px] font-medium text-[#eef2f6] transition hover:border-violet-400/45 hover:bg-[#1c2430]"
            >
              + 会话
            </button>
          </div>

          {agentsOpen && (
            <>
              {creatingAgent && (
                <div className="mt-2 rounded-lg border border-violet-400/25 bg-[#161c24] p-2">
                  <input
                    type="text"
                    data-testid="create-agent-title-input"
                    value={agentTitleInput}
                    onChange={(e) => setAgentTitleInput(e.target.value)}
                    onKeyDown={(e) => {
                      if (e.key === 'Enter') void handleSubmitAgentSession();
                      if (e.key === 'Escape') setCreatingAgent(false);
                    }}
                    placeholder="会话标题（如：实验报告整理）"
                    autoFocus
                    className="w-full rounded border border-white/15 bg-[#0d1117] px-2 py-1 text-base text-white outline-none focus:border-violet-400/60 sm:text-xs"
                  />
                  <select
                    data-testid="create-agent-channel-select"
                    value={agentChannelInput}
                    onChange={(e) => setAgentChannelInput(e.target.value)}
                    className="mt-1.5 w-full rounded border border-white/10 bg-[#0d1117] px-2 py-1 text-xs text-[#c9d4e3] outline-none focus:border-violet-400/50"
                  >
                    <option value="">不关联频道（仅在会话页查看）</option>
                    {channels.map((ch) => (
                      <option key={ch.id} value={ch.id}>
                        完成时通知 #{ch.name}
                      </option>
                    ))}
                  </select>
                  <div className="mt-1.5 flex justify-end gap-1.5">
                    <button
                      type="button"
                      onClick={() => setCreatingAgent(false)}
                      disabled={agentBusy}
                      className="rounded px-2 py-0.5 text-xs text-[#9aa7b8] hover:bg-white/10"
                    >
                      取消
                    </button>
                    <button
                      type="button"
                      data-testid="create-agent-submit"
                      onClick={() => void handleSubmitAgentSession()}
                      disabled={agentBusy}
                      className="rounded bg-violet-400 px-2.5 py-0.5 text-xs font-bold text-[#090d12] hover:brightness-110 disabled:opacity-50"
                    >
                      {agentBusy ? '创建中...' : '创建'}
                    </button>
                  </div>
                </div>
              )}

              {/* 活跃 / 已归档筛选切换 */}
              <div
                className="mt-1.5 grid grid-cols-2 gap-1 rounded-md border border-white/10 bg-[#0d1117] p-0.5 text-[11px]"
                data-testid="agent-session-scope-tabs"
              >
                <button
                  type="button"
                  data-testid="agent-scope-active"
                  onClick={() => setAgentScope('active')}
                  className={`rounded px-2 py-0.5 font-medium transition ${
                    agentScope === 'active'
                      ? 'bg-violet-500/25 text-violet-100'
                      : 'text-[#8b9bb0] hover:text-[#dce3ec]'
                  }`}
                >
                  活跃 ({activeAgentSessions.length})
                </button>
                <button
                  type="button"
                  data-testid="agent-scope-archived"
                  onClick={() => setAgentScope('archived')}
                  className={`rounded px-2 py-0.5 font-medium transition ${
                    agentScope === 'archived'
                      ? 'bg-amber-500/20 text-amber-100'
                      : 'text-[#8b9bb0] hover:text-[#dce3ec]'
                  }`}
                >
                  已归档 ({archivedAgentSessions.length})
                </button>
              </div>

              <div className="mt-1.5 space-y-0.5" data-testid="agent-session-list">
                {visibleAgentSessions.length === 0 ? (
                  <div
                    data-testid="agent-session-empty"
                    className="rounded-lg border border-dashed border-white/10 px-2.5 py-2.5 text-center text-xs leading-relaxed text-[#8b9bb0]"
                  >
                    {agentScope === 'active'
                      ? archivedAgentSessions.length > 0
                        ? '暂无活跃会话，可切换到「已归档」查阅或点右上角新建'
                        : '暂无会话，点右上角「+ 会话」发起'
                      : '暂无已归档会话'}
                  </div>
                ) : (
                  visibleAgentSessions.map((sess) => {
                    const isSelected = activeTab === 'agent' && activeAgentSessionId === sess.id;
                    const ctrl = members.find((m) => m.id === sess.controllerId);
                    const isArchived = Boolean(sess.archivedAt);
                    const canManage = sess.controllerId === activeOperator || isCurrentOwner;
                    return (
                      <div
                        key={sess.id}
                        className={`group rounded-md transition ${
                          isSelected
                            ? isArchived
                              ? 'bg-amber-500/12 ring-1 ring-amber-400/35'
                              : 'bg-violet-500/18 ring-1 ring-violet-400/40'
                            : 'hover:bg-white/5'
                        }`}
                      >
                        <button
                          type="button"
                          data-testid={`agent-session-item-${sess.id}`}
                          onClick={() => onSelectAgentSession(sess.id)}
                          className={`flex w-full items-center justify-between gap-2 px-2 py-1.5 text-left text-[12.5px] ${
                            isSelected
                              ? isArchived
                                ? 'font-semibold text-amber-100'
                                : 'font-semibold text-violet-100'
                              : isArchived
                                ? 'text-[#9aa7b8] hover:text-[#dce3ec]'
                                : 'text-[#d4dde8] hover:text-white'
                          }`}
                        >
                          <span className="flex min-w-0 items-center gap-1.5">
                            <span
                              className={`h-1.5 w-1.5 shrink-0 rounded-full ${
                                isArchived
                                  ? 'bg-amber-400/65'
                                  : sess.status === 'running'
                                    ? 'animate-pulse bg-emerald-400'
                                    : 'bg-violet-400/60'
                              }`}
                            />
                            <span className="truncate" title={sess.title}>
                              {sess.title}
                            </span>
                          </span>
                          <span className="flex shrink-0 items-center gap-1">
                            {isArchived && (
                              <span
                                data-testid={`agent-session-archived-tag-${sess.id}`}
                                className="rounded bg-amber-500/18 px-1.5 py-0.5 text-[10px] font-medium text-amber-200"
                              >
                                已归档
                              </span>
                            )}
                            {!isArchived && (sess.pendingChangeCount ?? 0) > 0 && (
                              <span
                                data-testid={`agent-session-draft-badge-${sess.id}`}
                                title={`${sess.pendingChangeCount} 项隔离草稿待审查`}
                                className="rounded bg-emerald-500/22 px-1.5 py-0.5 text-[10px] font-bold text-emerald-200"
                              >
                                草稿 {sess.pendingChangeCount}
                              </span>
                            )}
                            {!isArchived && sess.scheduledHandoffTo && (
                              <span
                                data-testid={`agent-session-scheduled-badge-${sess.id}`}
                                title={`运行结束后将自动移交给 ${members.find((m) => m.id === sess.scheduledHandoffTo)?.name ?? sess.scheduledHandoffTo}`}
                                className="rounded bg-sky-500/20 px-1.5 py-0.5 text-[10px] font-semibold text-sky-200"
                              >
                                待交接
                              </span>
                            )}
                            {!isArchived && (sess.pendingHandoffCount ?? 0) > 0 && (
                              <span
                                data-testid={`agent-session-pending-badge-${sess.id}`}
                                title={`${sess.pendingHandoffCount} 条接管申请待审批`}
                                className="rounded bg-amber-500/25 px-1.5 py-0.5 text-[10px] font-bold text-amber-200"
                              >
                                待审 {sess.pendingHandoffCount}
                              </span>
                            )}
                            <span className="rounded bg-white/8 px-1.5 py-0.5 text-[11px] text-[#a7b4c6]">
                              {ctrl?.name ?? sess.controllerId}
                            </span>
                          </span>
                        </button>

                        {canManage && (
                          <div
                            className={`flex items-center justify-end gap-1 border-t border-white/6 px-2 py-1 text-[10.5px] ${
                              isSelected
                                ? 'opacity-100'
                                : 'hidden group-focus-within:flex group-hover:flex'
                            }`}
                          >
                            {!isArchived ? (
                              <>
                                <button
                                  type="button"
                                  data-testid={`sidebar-rename-session-${sess.id}`}
                                  disabled={sessionActionBusy}
                                  onClick={() => onRequestRenameSession(sess)}
                                  className="rounded px-1.5 py-0.5 text-[#a7b4c6] hover:bg-white/10 hover:text-white disabled:opacity-40"
                                >
                                  重命名
                                </button>
                                <button
                                  type="button"
                                  data-testid={`sidebar-archive-session-${sess.id}`}
                                  disabled={sessionActionBusy}
                                  onClick={() => onArchiveAgentSession(sess)}
                                  className="rounded px-1.5 py-0.5 text-amber-200/90 hover:bg-amber-500/15 hover:text-amber-100 disabled:opacity-40"
                                >
                                  归档
                                </button>
                              </>
                            ) : (
                              <button
                                type="button"
                                data-testid={`sidebar-restore-session-${sess.id}`}
                                disabled={sessionActionBusy}
                                onClick={() => onRestoreAgentSession(sess)}
                                className="rounded px-1.5 py-0.5 text-emerald-300 hover:bg-emerald-500/15 hover:text-emerald-200 disabled:opacity-40"
                              >
                                恢复
                              </button>
                            )}
                            <button
                              type="button"
                              data-testid={`sidebar-delete-session-${sess.id}`}
                              disabled={sessionActionBusy}
                              onClick={() => onRequestDeleteSession(sess)}
                              className="rounded px-1.5 py-0.5 text-rose-300/90 hover:bg-rose-500/15 hover:text-rose-200 disabled:opacity-40"
                            >
                              删除
                            </button>
                          </div>
                        )}
                      </div>
                    );
                  })
                )}
              </div>
            </>
          )}
        </div>

        {/* 共享文件树区块 */}
        <div className="flex flex-1 flex-col px-2.5 py-2">
          <div className="flex items-center justify-between px-1">
            <button
              type="button"
              onClick={() => setFilesOpen((v) => !v)}
              aria-expanded={filesOpen}
              className="flex items-center gap-1 text-xs font-semibold text-[#9aa7b8] hover:text-[#eef2f6]"
            >
              <span className="w-3 text-[11px]">{filesOpen ? '▾' : '▸'}</span>
              <span>共享文件 ({totalFiles})</span>
            </button>
            <div className="flex items-center gap-1">
              <button
                type="button"
                data-testid="btn-new-file"
                onClick={() => handleOpenCreate('file')}
                title="新建文本文件"
                className="rounded border border-white/12 bg-[#161c24] px-1.5 py-0.5 text-[11px] font-medium text-[#eef2f6] transition hover:border-emerald-400/45"
              >
                +文件
              </button>
              <button
                type="button"
                data-testid="btn-new-folder"
                onClick={() => handleOpenCreate('folder')}
                title="新建文件夹"
                className="rounded border border-white/12 bg-[#161c24] px-1.5 py-0.5 text-[11px] font-medium text-[#eef2f6] transition hover:border-sky-400/45"
              >
                +目录
              </button>
              <label
                title={activeDir ? `上传到 ${activeDir}/` : '上传到根目录'}
                className="cursor-pointer rounded border border-white/12 bg-[#161c24] px-1.5 py-0.5 text-[11px] font-medium text-[#eef2f6] transition hover:border-violet-400/45"
              >
                ↑
                <input
                  type="file"
                  multiple
                  data-testid="sidebar-upload-input"
                  className="hidden"
                  onChange={(e) => void handleFileInputChange(e)}
                />
              </label>
              <button
                type="button"
                data-testid="btn-refresh-tree"
                onClick={onRefreshTree}
                disabled={treeLoading}
                title="刷新并同步磁盘目录"
                className="rounded px-1.5 py-0.5 text-xs text-[#a7b4c6] hover:bg-white/10 hover:text-white disabled:opacity-50"
              >
                ↻
              </button>
            </div>
          </div>

          {filesOpen && (
            <>
              {activeDir && (
                <div className="mt-1.5 flex items-center justify-between rounded bg-sky-500/12 px-2 py-1 text-[11px] text-sky-200">
                  <span className="truncate font-mono">目标：{activeDir}/</span>
                  <button
                    type="button"
                    onClick={() => setActiveDir('')}
                    className="ml-2 shrink-0 text-sky-300 hover:underline"
                  >
                    回根
                  </button>
                </div>
              )}

              {creatingKind && (
                <div className="mt-1.5 rounded-lg border border-white/10 bg-[#161c24] p-2">
                  <div className="text-[11px] font-semibold text-[#a7b4c6]">
                    {creatingKind === 'file' ? '新建文本文件（如 docs/a.md）' : '新建子目录'}
                  </div>
                  <input
                    type="text"
                    data-testid="create-path-input"
                    value={createInput}
                    onChange={(e) => setCreateInput(e.target.value)}
                    onKeyDown={(e) => {
                      if (e.key === 'Enter') void handleSubmitCreate();
                      if (e.key === 'Escape') setCreatingKind(null);
                    }}
                    autoFocus
                    className="mt-1 w-full rounded border border-white/15 bg-[#0d1117] px-2 py-1 font-mono text-base text-white outline-none focus:border-emerald-400/60 sm:text-xs"
                  />
                  <div className="mt-1.5 flex justify-end gap-1.5">
                    <button
                      type="button"
                      onClick={() => setCreatingKind(null)}
                      disabled={creatingBusy}
                      className="rounded px-2 py-0.5 text-xs text-[#9aa7b8] hover:bg-white/10"
                    >
                      取消
                    </button>
                    <button
                      type="button"
                      data-testid="create-path-submit"
                      onClick={() => void handleSubmitCreate()}
                      disabled={creatingBusy || !createInput.trim()}
                      className="rounded bg-emerald-400 px-2.5 py-0.5 text-xs font-bold text-[#052318] hover:brightness-110 disabled:opacity-50"
                    >
                      {creatingBusy ? '创建中...' : '确定'}
                    </button>
                  </div>
                </div>
              )}

              <div className="mt-1.5 space-y-0.5" data-testid="file-tree">
                {treeError ? (
                  <div className="rounded-lg border border-rose-400/30 bg-rose-500/10 p-2 text-xs text-rose-200">
                    {treeError}
                  </div>
                ) : treeLoading && tree.length === 0 ? (
                  <div className="py-4 text-center text-xs text-[#8b9bb0]">正在同步工作目录...</div>
                ) : tree.length === 0 ? (
                  <div className="rounded-lg border border-dashed border-white/10 px-2 py-4 text-center text-xs text-[#8b9bb0]">
                    暂无文件
                  </div>
                ) : (
                  renderNodes(tree)
                )}
              </div>
            </>
          )}
        </div>
      </div>

      {/* 紧凑单行分段身份切换（保留全量 data-testid 随时可点，较原竖排 3 大卡节省 ~100px 高度） */}
      <div className="border-t border-white/10 px-2.5 py-2">
        <div className="flex items-center justify-between px-0.5 text-[11px] font-semibold text-[#9aa7b8]">
          <span>当前身份</span>
          <span data-testid="online-count-label" className="text-emerald-300">
            {onlineMembers.length}/{members.length} 在线
          </span>
        </div>
        <div className="mt-1.5 grid grid-cols-3 gap-1" data-testid="member-list">
          {members.length > 0 ? (
            members.map((m) => {
              const active = m.id === activeOperator;
              const connCount = onlineMap.get(m.id) ?? 0;
              const isOnline = connCount > 0;

              return (
                <button
                  key={m.id}
                  type="button"
                  data-testid={`operator-${m.id}`}
                  data-online={isOnline ? 'true' : 'false'}
                  title={`${m.name}（${roleLabel(m.role)} · ${isOnline ? `在线 ${connCount} 窗口` : '离线'}）`}
                  onClick={() => onChangeOperator(m.id)}
                  className={`flex min-w-0 items-center justify-center gap-1.5 rounded-md border px-1.5 py-1.5 text-xs transition ${
                    active
                      ? 'border-emerald-400/45 bg-emerald-500/15 font-semibold text-emerald-100'
                      : 'border-white/8 bg-[#161c24] text-[#c9d4e3] hover:border-white/20 hover:text-white'
                  }`}
                >
                  <span className="relative shrink-0">
                    <span
                      className="flex h-4 w-4 items-center justify-center rounded text-[10px] font-bold text-[#090d12]"
                      style={{ backgroundColor: m.avatarColor }}
                    >
                      {m.name.slice(0, 1)}
                    </span>
                    <span
                      data-testid={`presence-dot-${m.id}`}
                      title={isOnline ? `在线（${connCount} 个窗口）` : '离线'}
                      className={`absolute -right-0.5 -bottom-0.5 h-2 w-2 rounded-full ring-1 ring-[#11161d] ${
                        isOnline ? 'bg-emerald-400' : 'bg-[#526072]'
                      }`}
                    />
                  </span>
                  <span className="truncate">{m.name}</span>
                </button>
              );
            })
          ) : (
            <div className="col-span-3 rounded border border-dashed border-white/10 px-2 py-1.5 text-center text-xs text-[#8b9bb0]">
              暂未加载成员
            </div>
          )}
        </div>
      </div>

      {/* 底部目录护栏单行提示 */}
      <div
        title={`os.Root 策略 1 守卫 · 单文件 ${formatBytes(0).replace('0 B', '≤20MB')} · ${workspacePathLabel}`}
        className="flex items-center justify-between gap-2 border-t border-white/10 bg-[#090d12] px-3 py-1.5 text-[11px] text-[#8b9bb0]"
      >
        <span className="truncate font-mono text-[#a7b4c6]">{workspacePathLabel}</span>
        <span className="shrink-0 font-mono text-[#8b9bb0]">≤20MB</span>
      </div>
    </aside>
  );
}
