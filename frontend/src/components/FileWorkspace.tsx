import { useEffect, useState, type ChangeEvent } from 'react';
import {
  buildRawFileUrl,
  formatBytes,
  formatDateTime,
  type FileDetail,
  type MemberInfo,
} from '../api/client';

interface FileWorkspaceProps {
  file: FileDetail | null;
  loading: boolean;
  error: string | null;
  saving: boolean;
  members: MemberInfo[];
  versionCount: number;
  versionPanelOpen: boolean;
  onToggleVersionPanel: () => void;
  onSaveText: (content: string, summary: string) => Promise<boolean>;
  onUploadNewVersion: (fileObj: File, summary: string) => Promise<void>;
  onDeleteFile: () => Promise<void>;
  onBackToLatest: () => void;
  onRestoreViewingVersion: (version: number) => void;
  onDraftChange?: (draft: string, summary: string) => void;
  onEditingChange?: (editing: boolean) => void;
}

export function FileWorkspace({
  file,
  loading,
  error,
  saving,
  members,
  versionCount,
  versionPanelOpen,
  onToggleVersionPanel,
  onSaveText,
  onUploadNewVersion,
  onDeleteFile,
  onBackToLatest,
  onRestoreViewingVersion,
  onDraftChange,
  onEditingChange,
}: FileWorkspaceProps) {
  const [editing, setEditing] = useState(false);
  const [draft, setDraft] = useState('');
  const [summary, setSummary] = useState('');

  useEffect(() => {
    onEditingChange?.(editing);
  }, [editing, onEditingChange]);

  useEffect(() => {
    setEditing(false);
    setDraft(file?.content ?? '');
    setSummary('');
    onDraftChange?.(file?.content ?? '', '');
  }, [file?.path, file?.version, file?.sha256]);

  if (loading && !file) {
    return (
      <div className="flex flex-1 items-center justify-center text-sm text-[#8b9bb0]">
        正在加载文件内容...
      </div>
    );
  }

  if (error && !file) {
    return (
      <div className="flex flex-1 items-center justify-center p-6">
        <div className="max-w-md rounded-xl border border-rose-400/35 bg-rose-500/10 p-5 text-center">
          <div className="text-sm font-bold text-rose-300">无法打开文件</div>
          <p className="mt-1.5 text-xs leading-relaxed text-[#eef2f6]/85">{error}</p>
        </div>
      </div>
    );
  }

  if (!file) {
    return (
      <div className="flex flex-1 items-center justify-center p-6">
        <div className="max-w-md rounded-2xl border border-white/10 bg-[#161c24] p-6 text-center">
          <div className="text-2xl">📂</div>
          <h2 className="mt-2 text-base font-bold text-[#eef2f6]">选择一个共享文件开始查看或编辑</h2>
          <p className="mt-2 text-xs leading-relaxed text-[#9aa7b8]">
            左侧展示 <span className="font-mono text-[#eef2f6]">workspace_data/default</span> 真实目录。
            支持新建、在线编辑、上传新版本、历史快照恢复以及并发 409 防覆盖。
          </p>
        </div>
      </div>
    );
  }

  const isHistorical = file.version !== file.latestVersion;
  const updaterName = members.find((m) => m.id === file.updatedBy)?.name ?? file.updatedBy;
  const rawPreviewUrl = buildRawFileUrl(file.path, file.version, false);
  const rawDownloadUrl = buildRawFileUrl(file.path, file.version, true);

  const handleSave = async () => {
    const ok = await onSaveText(draft, summary.trim() || '在线编辑保存');
    if (ok) {
      setEditing(false);
      setSummary('');
    }
  };

  const handleUploadVersion = async (e: ChangeEvent<HTMLInputElement>) => {
    const nextFile = e.target.files?.[0];
    if (nextFile) {
      await onUploadNewVersion(nextFile, `上传新版本（${nextFile.name}）`);
    }
    e.target.value = '';
  };

  return (
    <div className="flex min-h-0 flex-1 flex-col overflow-hidden">
      {/* 文件工具头栏 */}
      <div className="flex flex-wrap items-center justify-between gap-3 border-b border-white/10 bg-[#11161d] px-4 py-3 sm:px-5">
        <div className="min-w-0">
          <div className="flex flex-wrap items-center gap-2">
            <h1
              data-testid="active-file-path"
              className="truncate font-mono text-sm font-bold text-[#eef2f6]"
            >
              {file.path}
            </h1>
            <span
              data-testid="active-file-version"
              className={`shrink-0 rounded-full border px-2 py-0.5 font-mono text-[11px] font-bold ${
                isHistorical
                  ? 'border-amber-400/40 bg-amber-500/15 text-amber-300'
                  : 'border-emerald-400/35 bg-emerald-500/12 text-emerald-300'
              }`}
            >
              v{file.version}
              {isHistorical ? `（历史快照 · 最新 v${file.latestVersion}）` : ' · 最新'}
            </span>
          </div>
          <div className="mt-1 flex flex-wrap items-center gap-x-3 gap-y-1 text-xs text-[#8b9bb0]">
            <span>{formatBytes(file.sizeBytes)}</span>
            <span>更新者：{updaterName}</span>
            <span>{formatDateTime(file.updatedAt)}</span>
            <span className="hidden font-mono sm:inline" title={file.sha256}>
              SHA-256: {file.sha256.slice(0, 10)}
            </span>
          </div>
        </div>

        <div className="flex flex-wrap items-center gap-2">
          {!isHistorical && file.editable && !editing && (
            <button
              type="button"
              data-testid="btn-edit-file"
              onClick={() => {
                setDraft(file.content ?? '');
                onDraftChange?.(file.content ?? '', summary);
                setEditing(true);
              }}
              className="rounded-lg bg-emerald-400 px-3 py-1.5 text-xs font-bold text-[#052318] transition hover:brightness-110"
            >
              ✎ 编辑
            </button>
          )}

          {!isHistorical && (
            <label className="cursor-pointer rounded-lg border border-white/15 bg-[#161c24] px-3 py-1.5 text-xs font-medium text-[#eef2f6] transition hover:border-violet-400/50 hover:bg-[#1c2430]">
              ↑ 上传新版本
              <input
                type="file"
                data-testid="upload-new-version-input"
                className="hidden"
                onChange={(e) => void handleUploadVersion(e)}
              />
            </label>
          )}

          <a
            href={rawDownloadUrl}
            download={file.name}
            data-testid="btn-download-file"
            className="rounded-lg border border-white/15 bg-[#161c24] px-3 py-1.5 text-xs font-medium text-[#eef2f6] transition hover:border-sky-400/50 hover:bg-[#1c2430]"
          >
            ↓ 下载
          </a>

          {!isHistorical && (
            <button
              type="button"
              data-testid="btn-delete-file"
              disabled={saving}
              onClick={() => void onDeleteFile()}
              className="rounded-lg border border-rose-400/35 bg-rose-500/10 px-3 py-1.5 text-xs font-medium text-rose-300 transition hover:bg-rose-500/20 disabled:opacity-50"
            >
              删除
            </button>
          )}

          {/* 全断点可用的版本历史侧栏 / 抽屉开关 */}
          <button
            type="button"
            data-testid="btn-toggle-version-panel"
            aria-expanded={versionPanelOpen}
            aria-label={versionPanelOpen ? '收起版本历史面板' : '展开版本历史面板'}
            onClick={onToggleVersionPanel}
            className={`inline-flex items-center gap-1.5 rounded-lg border px-3 py-1.5 text-xs font-medium transition ${
              versionPanelOpen
                ? 'border-emerald-400/40 bg-emerald-500/15 text-emerald-200 hover:bg-emerald-500/22'
                : 'border-white/15 bg-[#161c24] text-[#eef2f6] hover:border-emerald-400/45 hover:bg-[#1c2430]'
            }`}
          >
            <svg
              width="14"
              height="14"
              viewBox="0 0 16 16"
              fill="none"
              aria-hidden="true"
              className="shrink-0"
            >
              <path
                d="M8 4v4l2.5 1.5M13.5 8a5.5 5.5 0 1 1-1.35-3.6"
                stroke="currentColor"
                strokeWidth="1.4"
                strokeLinecap="round"
                strokeLinejoin="round"
              />
            </svg>
            <span>版本历史</span>
            <span className="rounded bg-white/10 px-1.5 py-0.2 font-mono text-[11px]">
              {versionCount || file.latestVersion}
            </span>
          </button>
        </div>
      </div>

      {/* 历史快照只读横幅 */}
      {isHistorical && (
        <div
          data-testid="historical-banner"
          className="flex flex-wrap items-center justify-between gap-2 border-b border-amber-400/30 bg-amber-500/12 px-4 py-2 text-xs text-amber-200 sm:px-5"
        >
          <span>
            当前正在只读预览历史快照 <strong className="font-mono">v{file.version}</strong>（最新版为{' '}
            <strong className="font-mono">v{file.latestVersion}</strong>）。
          </span>
          <div className="flex items-center gap-2">
            <button
              type="button"
              onClick={onBackToLatest}
              className="rounded-md border border-white/15 bg-[#161c24] px-2.5 py-1 text-xs font-medium text-white hover:bg-[#1c2430]"
            >
              回到最新 v{file.latestVersion}
            </button>
            <button
              type="button"
              data-testid="banner-restore-btn"
              disabled={saving}
              onClick={() => onRestoreViewingVersion(file.version)}
              className="rounded-md bg-amber-400 px-2.5 py-1 text-xs font-bold text-[#241502] hover:brightness-110 disabled:opacity-50"
            >
              恢复为此版本（生成 v{file.latestVersion + 1}）
            </button>
          </div>
        </div>
      )}

      {/* 文件主体内容区 */}
      <div className="flex min-h-0 flex-1 flex-col overflow-auto p-4 sm:p-5">
        {file.editable ? (
          editing ? (
            <div className="flex min-h-0 flex-1 flex-col gap-3">
              <div className="flex flex-wrap items-center gap-2 rounded-xl border border-white/10 bg-[#161c24] p-2.5">
                <input
                  type="text"
                  data-testid="edit-summary-input"
                  value={summary}
                  onChange={(e) => {
                    setSummary(e.target.value);
                    onDraftChange?.(draft, e.target.value);
                  }}
                  placeholder="可选：填写本次修改说明（例如：补充实验结论）"
                  className="min-w-[200px] flex-1 rounded-md border border-white/10 bg-[#0d1117] px-3 py-1.5 text-base text-white outline-none focus:border-emerald-400/50 sm:text-xs"
                />
                <button
                  type="button"
                  onClick={() => {
                    setEditing(false);
                    setDraft(file.content ?? '');
                  }}
                  disabled={saving}
                  className="rounded-md border border-white/15 px-3 py-1.5 text-xs text-[#9aa7b8] hover:bg-white/10 hover:text-white"
                >
                  取消
                </button>
                <button
                  type="button"
                  data-testid="btn-save-file"
                  disabled={saving}
                  onClick={() => void handleSave()}
                  className="rounded-md bg-emerald-400 px-4 py-1.5 text-xs font-bold text-[#052318] transition hover:brightness-110 disabled:opacity-50"
                >
                  {saving ? '保存中...' : `保存为 v${file.latestVersion + 1}`}
                </button>
              </div>

              <textarea
                data-testid="text-editor-textarea"
                value={draft}
                onChange={(e) => {
                  setDraft(e.target.value);
                  onDraftChange?.(e.target.value, summary);
                }}
                onKeyDown={(e) => {
                  if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 's') {
                    e.preventDefault();
                    void handleSave();
                  }
                }}
                spellCheck={false}
                className="min-h-[360px] flex-1 resize-none rounded-xl border border-white/12 bg-[#090d12] p-4 font-mono text-base leading-relaxed text-[#eef2f6] outline-none focus:border-emerald-400/50 sm:text-[13px]"
              />
            </div>
          ) : (
            <pre
              data-testid="text-preview-content"
              className="min-h-[240px] flex-1 overflow-auto rounded-xl border border-white/10 bg-[#090d12] p-4 font-mono text-[13px] leading-relaxed whitespace-pre-wrap break-words text-[#e6edf3]"
            >
              {file.content && file.content.length > 0 ? file.content : '（空文件）'}
            </pre>
          )
        ) : file.kind === 'image' ? (
          <div className="flex flex-1 flex-col items-center justify-center rounded-xl border border-white/10 bg-[#090d12] p-6">
            <img
              src={rawPreviewUrl}
              alt={file.name}
              data-testid="image-preview"
              className="max-h-[65vh] max-w-full rounded-lg border border-white/10 object-contain shadow-lg"
            />
            <p className="mt-3 text-xs text-[#8b9bb0]">
              安全光栅图片内联预览（{file.mimeType} · {formatBytes(file.sizeBytes)}）
            </p>
          </div>
        ) : (
          <div
            data-testid="binary-preview-card"
            className="mx-auto my-auto max-w-lg rounded-2xl border border-white/10 bg-[#161c24] p-6 text-center"
          >
            <div className="text-3xl">📦</div>
            <h3 className="mt-2 text-sm font-bold text-[#eef2f6]">{file.name}</h3>
            <p className="mt-1 text-xs text-[#9aa7b8]">
              类型：{file.mimeType} · 大小：{formatBytes(file.sizeBytes)}
            </p>
            <p className="mt-2 text-xs leading-relaxed text-[#8b9bb0]">
              该文件为二进制或超过 2 MB 文本在线编辑上限，不支持直接编辑正文。你可以下载查看，修改后点击右上角「上传新版本」生成 v{file.latestVersion + 1}。
            </p>
            <div className="mt-4 flex justify-center gap-2">
              <a
                href={rawDownloadUrl}
                download={file.name}
                className="rounded-lg bg-emerald-400 px-4 py-1.5 text-xs font-bold text-[#052318] transition hover:brightness-110"
              >
                下载当前版本（v{file.version}）
              </a>
            </div>
          </div>
        )}
      </div>
    </div>
  );
}
