import { useState, type ChangeEvent } from 'react';
import {
  formatBytes,
  type MemberInfo,
  type TreeNode,
  type WorkspaceInfo,
} from '../api/client';

interface FileTreeSidebarProps {
  workspace: WorkspaceInfo | null;
  members: MemberInfo[];
  activeOperator: string;
  onChangeOperator: (memberId: string) => void;
  activeTab: 'files' | 'system';
  onChangeTab: (tab: 'files' | 'system') => void;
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
  activeOperator,
  onChangeOperator,
  activeTab,
  onChangeTab,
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
}: FileTreeSidebarProps) {
  const [expandedDirs, setExpandedDirs] = useState<Record<string, boolean>>({});
  const [activeDir, setActiveDir] = useState<string>('');
  const [creatingKind, setCreatingKind] = useState<'file' | 'folder' | null>(null);
  const [createInput, setCreateInput] = useState('');
  const [creatingBusy, setCreatingBusy] = useState(false);

  const toggleDir = (dirPath: string) => {
    setExpandedDirs((prev) => ({ ...prev, [dirPath]: !(prev[dirPath] ?? true) }));
    setActiveDir(dirPath);
  };

  const handleOpenCreate = (kind: 'file' | 'folder') => {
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
              className={`group flex items-center justify-between rounded-md px-2 py-1.5 text-xs transition ${
                isTargetDir
                  ? 'bg-sky-500/12 text-sky-200'
                  : 'text-[#c9d4e3] hover:bg-white/5 hover:text-white'
              }`}
              style={{ paddingLeft: `${8 + depth * 14}px` }}
            >
              <button
                type="button"
                onClick={() => toggleDir(node.path)}
                className="flex min-w-0 flex-1 items-center gap-1.5 text-left"
              >
                <span className="w-3 text-[10px] text-[#697689]">{isOpen ? '▾' : '▸'}</span>
                <span>{fileIcon(node)}</span>
                <span className="truncate font-medium">{node.name}</span>
              </button>
              {isEmpty && (
                <button
                  type="button"
                  title="删除空目录"
                  data-testid={`delete-dir-${node.path}`}
                  onClick={() => void onDeleteEmptyDir(node.path)}
                  className="hidden rounded px-1 text-[10px] text-rose-300/80 hover:bg-rose-500/20 group-hover:inline-block"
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
          className={`flex w-full items-center justify-between gap-2 rounded-md px-2 py-1.5 text-left text-xs transition ${
            isSelected
              ? 'bg-emerald-500/15 font-semibold text-emerald-200 ring-1 ring-emerald-400/35'
              : 'text-[#c9d4e3] hover:bg-white/5 hover:text-white'
          }`}
          style={{ paddingLeft: `${18 + depth * 14}px` }}
        >
          <span className="flex min-w-0 items-center gap-1.5">
            <span>{fileIcon(node)}</span>
            <span className="truncate" title={node.path}>
              {node.name}
            </span>
          </span>
          <span className="shrink-0 rounded bg-white/8 px-1.5 py-0.5 font-mono text-[10px] text-[#9aa7b8]">
            v{node.version ?? 1}
          </span>
        </button>
      );
    });

  return (
    <aside className="flex w-72 shrink-0 flex-col border-r border-white/10 bg-[#11161d]">
      {/* 工作空间头 */}
      <div className="border-b border-white/10 px-4 py-3">
        <div className="flex items-center justify-between gap-2">
          <span className="truncate text-sm font-bold" data-testid="sidebar-workspace-name">
            {workspace?.name ?? '等待连接工作空间'}
          </span>
          {workspace && (
            <span
              data-testid="workspace-revision-badge"
              className="rounded border border-white/10 bg-[#1c2430] px-1.5 py-0.5 font-mono text-[10px] text-[#9aa7b8]"
            >
              rev #{workspace.revision}
            </span>
          )}
        </div>
        <p className="mt-1 truncate text-xs text-[#697689]">
          {workspace?.description ?? '请确认本地 Go 后端服务已启动'}
        </p>
      </div>

      {/* 主视图切换 */}
      <div className="border-b border-white/10 px-3 py-2">
        <div className="grid grid-cols-2 gap-1.5">
          <button
            type="button"
            data-testid="nav-tab-files"
            onClick={() => onChangeTab('files')}
            className={`rounded-md px-2.5 py-1.5 text-xs font-semibold transition ${
              activeTab === 'files'
                ? 'bg-emerald-500/15 text-emerald-300 ring-1 ring-emerald-400/30'
                : 'bg-[#161c24] text-[#9aa7b8] hover:text-white'
            }`}
          >
            📁 共享文件 ({totalFiles})
          </button>
          <button
            type="button"
            data-testid="nav-tab-system"
            onClick={() => onChangeTab('system')}
            className={`rounded-md px-2.5 py-1.5 text-xs font-semibold transition ${
              activeTab === 'system'
                ? 'bg-emerald-500/15 text-emerald-300 ring-1 ring-emerald-400/30'
                : 'bg-[#161c24] text-[#9aa7b8] hover:text-white'
            }`}
          >
            ● 系统联调
          </button>
        </div>
      </div>

      {/* 共享文件树区 */}
      <div className="flex min-h-0 flex-1 flex-col overflow-hidden">
        <div className="flex items-center justify-between border-b border-white/5 px-3 py-2">
          <div className="flex items-center gap-1">
            <button
              type="button"
              data-testid="btn-new-file"
              onClick={() => handleOpenCreate('file')}
              title="新建文本文件"
              className="rounded border border-white/10 bg-[#161c24] px-2 py-1 text-[11px] font-medium text-[#eef2f6] transition hover:border-emerald-400/40 hover:bg-[#1c2430]"
            >
              + 文件
            </button>
            <button
              type="button"
              data-testid="btn-new-folder"
              onClick={() => handleOpenCreate('folder')}
              title="新建文件夹"
              className="rounded border border-white/10 bg-[#161c24] px-2 py-1 text-[11px] font-medium text-[#eef2f6] transition hover:border-sky-400/40 hover:bg-[#1c2430]"
            >
              + 目录
            </button>
            <label
              title={activeDir ? `上传到 ${activeDir}/` : '上传到根目录'}
              className="cursor-pointer rounded border border-white/10 bg-[#161c24] px-2 py-1 text-[11px] font-medium text-[#eef2f6] transition hover:border-violet-400/40 hover:bg-[#1c2430]"
            >
              ↑ 上传
              <input
                type="file"
                multiple
                data-testid="sidebar-upload-input"
                className="hidden"
                onChange={(e) => void handleFileInputChange(e)}
              />
            </label>
          </div>

          <button
            type="button"
            data-testid="btn-refresh-tree"
            onClick={onRefreshTree}
            disabled={treeLoading}
            title="刷新并同步磁盘目录"
            className="rounded px-1.5 py-1 text-xs text-[#9aa7b8] transition hover:bg-white/10 hover:text-white disabled:opacity-50"
          >
            ↻
          </button>
        </div>

        {activeDir && (
          <div className="flex items-center justify-between border-b border-white/5 bg-sky-500/8 px-3 py-1 text-[11px] text-sky-200">
            <span className="truncate font-mono">目标目录：{activeDir}/</span>
            <button
              type="button"
              onClick={() => setActiveDir('')}
              className="ml-2 shrink-0 text-[10px] text-sky-300 hover:underline"
            >
              回根目录
            </button>
          </div>
        )}

        {creatingKind && (
          <div className="border-b border-white/10 bg-[#161c24] p-2.5">
            <div className="text-[11px] font-semibold text-[#9aa7b8]">
              {creatingKind === 'file' ? '新建文本文件（支持路径如 docs/a.md）' : '新建子目录'}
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
              className="mt-1.5 w-full rounded-md border border-white/15 bg-[#0d1117] px-2.5 py-1.5 font-mono text-xs text-white outline-none focus:border-emerald-400/60"
            />
            <div className="mt-2 flex justify-end gap-1.5">
              <button
                type="button"
                onClick={() => setCreatingKind(null)}
                disabled={creatingBusy}
                className="rounded px-2 py-1 text-[11px] text-[#9aa7b8] hover:bg-white/10"
              >
                取消
              </button>
              <button
                type="button"
                data-testid="create-path-submit"
                onClick={() => void handleSubmitCreate()}
                disabled={creatingBusy || !createInput.trim()}
                className="rounded bg-emerald-400 px-2.5 py-1 text-[11px] font-bold text-[#052318] hover:brightness-110 disabled:opacity-50"
              >
                {creatingBusy ? '创建中...' : '确定'}
              </button>
            </div>
          </div>
        )}

        {/* 文件树主体 */}
        <div className="flex-1 space-y-0.5 overflow-y-auto px-2 py-2" data-testid="file-tree">
          {treeError ? (
            <div className="rounded-lg border border-rose-400/30 bg-rose-500/10 p-2.5 text-xs text-rose-200">
              {treeError}
            </div>
          ) : treeLoading && tree.length === 0 ? (
            <div className="py-6 text-center text-xs text-[#697689]">正在同步工作目录...</div>
          ) : tree.length === 0 ? (
            <div className="rounded-lg border border-dashed border-white/10 px-3 py-6 text-center text-xs text-[#697689]">
              工作目录暂无文件，点击上方「+ 文件」或「↑ 上传」开始协作
            </div>
          ) : (
            renderNodes(tree)
          )}
        </div>
      </div>

      {/* 当前操作身份（为 M2 铺路，方便 M1 双标签页测多人版本与冲突） */}
      <div className="border-t border-white/10 px-3 py-2.5">
        <div className="flex items-center justify-between text-[11px] font-semibold text-[#697689]">
          <span>当前操作身份（M1 模拟）</span>
          <span>{members.length} 人</span>
        </div>
        <div className="mt-1.5 space-y-1" data-testid="member-list">
          {members.length > 0 ? (
            members.map((m) => {
              const active = m.id === activeOperator;
              return (
                <button
                  key={m.id}
                  type="button"
                  data-testid={`operator-${m.id}`}
                  onClick={() => onChangeOperator(m.id)}
                  className={`flex w-full items-center justify-between rounded-md border px-2 py-1.5 text-left transition ${
                    active
                      ? 'border-emerald-400/45 bg-emerald-500/12'
                      : 'border-white/5 bg-[#161c24] hover:border-white/15'
                  }`}
                >
                  <div className="flex items-center gap-2">
                    <span
                      className="flex h-5 w-5 items-center justify-center rounded text-[11px] font-bold text-[#090d12]"
                      style={{ backgroundColor: m.avatarColor }}
                    >
                      {m.name.slice(0, 1)}
                    </span>
                    <span className="text-xs font-medium text-[#eef2f6]">{m.name}</span>
                  </div>
                  <span
                    className={`rounded px-1.5 py-0.5 text-[10px] ${
                      active
                        ? 'bg-emerald-500/20 font-semibold text-emerald-300'
                        : 'bg-white/5 text-[#9aa7b8]'
                    }`}
                  >
                    {active ? '当前' : roleLabel(m.role)}
                  </span>
                </button>
              );
            })
          ) : (
            <div className="rounded border border-dashed border-white/10 px-2 py-2 text-center text-[11px] text-[#697689]">
              暂未加载成员
            </div>
          )}
        </div>
      </div>

      {/* 底部目录护栏提示 */}
      <div className="border-t border-white/10 bg-[#090d12] px-3.5 py-2 text-[10.5px] text-[#697689]">
        <div className="flex items-center justify-between">
          <span>os.Root 策略 1 守卫</span>
          <span className="font-mono text-[#9aa7b8]">{formatBytes(0).replace('0 B', '≤20MB')}</span>
        </div>
        <div className="mt-0.5 truncate font-mono text-[#9aa7b8]">{workspacePathLabel}</div>
      </div>
    </aside>
  );
}
