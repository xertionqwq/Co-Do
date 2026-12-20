import { useCallback, useEffect, useRef, useState } from 'react';
import {
  createFolder,
  deleteFileOrFolder,
  fetchFileContent,
  fetchFileTree,
  fetchFileVersions,
  fetchHealth,
  fetchWorkspace,
  restoreFileVersion,
  saveTextFile,
  uploadFile,
  type FileDetail,
  type FileVersion,
  type HealthFetchResult,
  type MemberInfo,
  type TreeNode,
  type VersionConflictInfo,
  type WorkspaceFetchResult,
} from './api/client';
import { ConflictModal } from './components/ConflictModal';
import { FileTreeSidebar } from './components/FileTreeSidebar';
import { FileWorkspace } from './components/FileWorkspace';
import { VersionHistoryPanel } from './components/VersionHistoryPanel';

const ROADMAP = [
  { id: 'M0', label: '极简活骨架', state: 'done' as const },
  { id: 'M1', label: '共享文件与版本', state: 'active' as const },
  { id: 'M2', label: '身份与实时群聊', state: 'next' as const },
  { id: 'M3', label: 'DeepSeek Agent', state: 'todo' as const },
  { id: 'M4', label: '会话接管与审批', state: 'todo' as const },
  { id: 'M5', label: '隔离副本与审查', state: 'todo' as const },
];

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

export default function App() {
  const [health, setHealth] = useState<HealthFetchResult | null>(null);
  const [workspaceRes, setWorkspaceRes] = useState<WorkspaceFetchResult | null>(null);
  const [loadingHealth, setLoadingHealth] = useState(true);
  const [lastChecked, setLastChecked] = useState<string>('');

  // 工作台视图：默认进入 M1 共享文件，保留 M0 系统联调面板随时切回
  const [activeTab, setActiveTab] = useState<'files' | 'system'>('files');
  const [activeOperator, setActiveOperator] = useState<string>('zhangsan');

  // 共享文件树状态
  const [tree, setTree] = useState<TreeNode[]>([]);
  const [totalFiles, setTotalFiles] = useState(0);
  const [treeLoading, setTreeLoading] = useState(false);
  const [treeError, setTreeError] = useState<string | null>(null);

  // 当前打开文件与历史版本状态
  const [selectedPath, setSelectedPath] = useState<string | null>(null);
  const [fileDetail, setFileDetail] = useState<FileDetail | null>(null);
  const [fileLoading, setFileLoading] = useState(false);
  const [fileError, setFileError] = useState<string | null>(null);
  const [versions, setVersions] = useState<FileVersion[]>([]);
  const [versionsLoading, setVersionsLoading] = useState(false);

  // 操作反馈与冲突弹窗
  const [saving, setSaving] = useState(false);
  const [restoringVersion, setRestoringVersion] = useState<number | null>(null);
  const [toast, setToast] = useState<{ kind: 'ok' | 'error'; text: string } | null>(null);
  const [conflictState, setConflictState] = useState<PendingConflictState | null>(null);
  const latestDraftRef = useRef<{ content: string; summary: string }>({ content: '', summary: '' });

  const showToast = useCallback((kind: 'ok' | 'error', text: string) => {
    setToast({ kind, text });
  }, []);

  useEffect(() => {
    if (!toast) return;
    const timer = window.setTimeout(() => setToast(null), 4000);
    return () => window.clearTimeout(timer);
  }, [toast]);

  const workspace = workspaceRes?.kind === 'ok' ? workspaceRes.data.workspace : null;
  const members: MemberInfo[] = workspaceRes?.kind === 'ok' ? workspaceRes.data.members : [];
  const operatorName = members.find((m) => m.id === activeOperator)?.name ?? activeOperator;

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
        if (autoSelectIfEmpty) {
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

  const refreshAll = useCallback(
    async (autoSelect = false) => {
      setLoadingHealth(true);
      const [h, w] = await Promise.all([fetchHealth(), fetchWorkspace()]);
      setHealth(h);
      setWorkspaceRes(w);
      setLastChecked(new Date().toLocaleTimeString('zh-CN', { hour12: false }));
      setLoadingHealth(false);
      if (h.kind === 'ok') {
        await refreshTree(autoSelect);
      }
    },
    [refreshTree],
  );

  useEffect(() => {
    void refreshAll(true);
  }, [refreshAll]);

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
    await Promise.all([refreshAll(false), openFile(res.data.file.path)]);
    return true;
  };

  const handleCreateFolder = async (path: string): Promise<boolean> => {
    const res = await createFolder(path);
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
    await Promise.all([refreshAll(false), openFile(res.data.file.path)]);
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
      await refreshAll(false);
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
    await Promise.all([refreshAll(false), openFile(res.data.file.path)]);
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
    await Promise.all([refreshAll(false), openFile(res.data.file.path)]);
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
    await refreshAll(true);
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
    await Promise.all([refreshAll(false), openFile(res.data.file.path)]);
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
        cls: 'bg-sky-500/15 text-sky-300 border-sky-400/30',
        dot: 'bg-sky-400 animate-pulse',
      };
    }
    if (health?.kind === 'ok') {
      return {
        text: '全链路在线 (200)',
        cls: 'bg-emerald-500/15 text-emerald-300 border-emerald-400/30',
        dot: 'bg-emerald-400',
      };
    }
    if (health?.kind === 'degraded') {
      return {
        text: '服务部分异常 (503 降级)',
        cls: 'bg-amber-500/15 text-amber-300 border-amber-400/40',
        dot: 'bg-amber-400 animate-pulse',
      };
    }
    return {
      text: '后端服务离线',
      cls: 'bg-rose-500/15 text-rose-300 border-rose-400/35',
      dot: 'bg-rose-400',
    };
  })();

  const healthData = health && health.kind !== 'offline' ? health.data : null;

  return (
    <div className="flex h-screen w-screen flex-col overflow-hidden bg-[#0d1117] text-[#eef2f6]">
      {/* 顶栏 */}
      <header className="flex h-12 shrink-0 items-center justify-between border-b border-white/10 bg-[#090d12] px-4">
        <div className="flex items-center gap-2.5">
          <svg width="24" height="24" viewBox="0 0 80 80" aria-hidden="true">
            <rect width="80" height="80" rx="20" fill="#182b30" />
            <rect x="12" y="23" width="36" height="33" rx="9" fill="none" stroke="#a6e7cf" strokeWidth="6" />
            <rect x="32" y="23" width="36" height="33" rx="9" fill="none" stroke="#f1faf5" strokeWidth="6" />
            <circle cx="40" cy="39.5" r="5" fill="#34d399" />
          </svg>
          <span className="text-sm font-bold tracking-tight">Co-Do 库都</span>
          <span className="rounded-full border border-emerald-400/25 bg-emerald-500/10 px-2 py-0.5 text-[11px] font-medium text-emerald-300">
            M1 共享文件与版本
          </span>
        </div>

        <div className="flex items-center gap-2.5">
          <span className="hidden rounded-full border border-white/10 bg-[#161c24] px-2.5 py-1 text-xs text-[#9aa7b8] sm:inline-flex">
            身份：<strong className="ml-1 text-[#eef2f6]">{operatorName}</strong>
          </span>
          <button
            type="button"
            data-testid="overall-status-badge"
            onClick={() => setActiveTab('system')}
            className={`inline-flex items-center gap-1.5 rounded-full border px-2.5 py-1 text-xs font-semibold transition hover:brightness-110 ${overallBadge.cls}`}
          >
            <span className={`h-2 w-2 rounded-full ${overallBadge.dot}`} />
            {overallBadge.text}
          </button>
          <button
            type="button"
            onClick={() => void refreshAll(false)}
            disabled={loadingHealth}
            className="inline-flex items-center gap-1.5 rounded-md border border-white/15 bg-[#161c24] px-3 py-1 text-xs font-medium text-[#eef2f6] transition hover:border-emerald-400/50 hover:bg-[#1c2430] disabled:opacity-50"
          >
            {loadingHealth ? '检测中...' : '↻ 重新检查'}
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

      {/* 三栏主工作台 */}
      <div className="flex min-h-0 flex-1">
        <FileTreeSidebar
          workspace={workspace}
          members={members}
          activeOperator={activeOperator}
          onChangeOperator={setActiveOperator}
          activeTab={activeTab}
          onChangeTab={setActiveTab}
          tree={tree}
          totalFiles={totalFiles}
          treeLoading={treeLoading}
          treeError={treeError}
          selectedPath={selectedPath}
          workspacePathLabel={healthData?.workspaceDir.path ?? 'workspace_data/default'}
          onSelectFile={(p) => void openFile(p)}
          onRefreshTree={() => void refreshTree(false)}
          onCreateFile={handleCreateFile}
          onCreateFolder={handleCreateFolder}
          onUploadFiles={handleUploadFiles}
          onDeleteEmptyDir={handleDeleteEmptyDir}
        />

        {/* 中央工作区 */}
        <main className="flex min-w-0 flex-1 flex-col overflow-hidden">
          {activeTab === 'files' && health?.kind === 'ok' ? (
            <FileWorkspace
              file={fileDetail}
              loading={fileLoading}
              error={fileError}
              saving={saving}
              members={members}
              onSaveText={handleSaveText}
              onUploadNewVersion={handleUploadNewVersion}
              onDeleteFile={handleDeleteCurrentFile}
              onBackToLatest={() => {
                if (fileDetail) void openFile(fileDetail.path);
              }}
              onRestoreViewingVersion={(ver) => void handleRestoreVersion(ver)}
              onDraftChange={(content, summary) => {
                latestDraftRef.current = { content, summary };
              }}
            />
          ) : (
            <div className="flex-1 overflow-y-auto px-6 py-5">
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
                          Go 后端、SQLite（WAL + 外键）、受限工作目录与对象快照库均在线，点击左侧「共享文件」即可操作项目资产。
                        </p>
                      </div>
                      <span className="rounded-md border border-emerald-400/30 bg-[#0d1117]/60 px-2.5 py-1 font-mono text-[11px] text-emerald-300">
                        {health.data.version}
                      </span>
                    </div>
                  </section>
                )}

                {workspaceRes?.kind === 'api_error' && (
                  <section
                    data-testid="workspace-error-banner"
                    className="rounded-xl border border-amber-400/35 bg-amber-500/10 p-3.5 text-xs text-amber-200"
                  >
                    工作空间元数据查询异常（HTTP {workspaceRes.status} · {workspaceRes.code}）：
                    {workspaceRes.message}
                  </section>
                )}

                <section className="grid grid-cols-1 gap-3.5 sm:grid-cols-2">
                  <StatusCard
                    title="Go 后端服务 (net/http)"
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
                        ? `最近响应：${formatTime(healthData.timestamp)}（零 Docker 原生运行）`
                        : '监听 127.0.0.1，经 Vite /api 透明代理'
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
                    detail="纯 Go 驱动 modernc.org/sqlite，承载工作空间、成员与文件版本元数据"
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
                    title="DeepSeek API 凭据状态"
                    status={
                      !healthData
                        ? 'pending'
                        : healthData.deepseekConfigured
                          ? 'ok'
                          : 'neutral'
                    }
                    value={
                      !healthData
                        ? '等待检测'
                        : healthData.deepseekConfigured
                          ? '已配置（就绪）'
                          : '未配置（M3 才启用）'
                    }
                    detail="仅检测 .env 是否存在非空 Key，后端绝不向前端或日志泄露密钥"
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
                                : 'border-white/8 bg-[#11161d] text-[#697689]'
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

        {/* 右侧版本历史栏 */}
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
        />
      </div>

      {/* 底部状态栏 */}
      <footer className="flex h-7 shrink-0 items-center justify-between border-t border-white/10 bg-[#090d12] px-4 text-[11px] text-[#697689]">
        <div className="flex items-center gap-3">
          <span>Co-Do Real App · M1 Shared Files &amp; Versions</span>
          {lastChecked && <span>上次检测：{lastChecked}</span>}
        </div>
        <div className="flex items-center gap-3">
          <span>文件数：{totalFiles}</span>
          <span>{workspace ? `Workspace: ${workspace.name}` : '未连接工作空间'}</span>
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
