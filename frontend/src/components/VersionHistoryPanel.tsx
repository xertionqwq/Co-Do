import type { RefObject } from 'react';
import {
  formatBytes,
  formatDateTime,
  type FileVersion,
  type MemberInfo,
  type VersionSource,
} from '../api/client';

interface VersionHistoryPanelProps {
  selectedPath: string | null;
  activeVersion: number | null;
  latestVersion: number | null;
  versions: FileVersion[];
  loading: boolean;
  restoringVersion: number | null;
  members: MemberInfo[];
  onSelectVersion: (version: number) => void;
  onRestoreVersion: (targetVersion: number) => void;
  onClose?: () => void;
  closeButtonRef?: RefObject<HTMLButtonElement | null>;
  isDrawer?: boolean;
}

const SOURCE_META: Record<VersionSource, { label: string; accentCls: string }> = {
  sync: { label: '初始纳管', accentCls: 'text-[#9aa7b8]' },
  create: { label: '新建文件', accentCls: 'text-[#9aa7b8]' },
  edit: { label: '在线编辑', accentCls: 'text-[#9aa7b8]' },
  upload: { label: '上传文件', accentCls: 'text-[#9aa7b8]' },
  restore: { label: '历史恢复', accentCls: 'text-amber-300' },
  external: { label: '外部修改', accentCls: 'text-orange-300' },
  agent: { label: 'Agent 写入', accentCls: 'text-violet-300' },
};

export function VersionHistoryPanel({
  selectedPath,
  activeVersion,
  latestVersion,
  versions,
  loading,
  restoringVersion,
  members,
  onSelectVersion,
  onRestoreVersion,
  onClose,
  closeButtonRef,
  isDrawer = false,
}: VersionHistoryPanelProps) {
  const memberName = (id: string) => members.find((m) => m.id === id)?.name ?? id;

  return (
    <aside
      aria-label="版本历史时间线"
      className={`flex h-full shrink-0 flex-col border-l border-white/10 bg-[#11161d] ${
        isDrawer ? 'w-[min(90vw,21rem)] shadow-2xl' : 'w-80'
      }`}
    >
      {/* 头部：标题 + 最新版本标 + 收起按钮 */}
      <div className="flex items-center justify-between gap-2 border-b border-white/10 px-4 py-3">
        <div className="flex min-w-0 items-center gap-2">
          <span className="truncate text-[13px] font-semibold text-[#eef2f6]">版本历史</span>
          {selectedPath && latestVersion !== null && (
            <span className="shrink-0 rounded-full border border-emerald-400/30 bg-emerald-500/12 px-2 py-0.5 font-mono text-[11px] font-semibold text-emerald-300">
              v{latestVersion}
            </span>
          )}
        </div>
        {onClose && (
          <button
            ref={closeButtonRef}
            type="button"
            data-testid="btn-close-version-panel"
            onClick={onClose}
            aria-label={isDrawer ? '关闭版本历史抽屉' : '收起版本历史侧栏'}
            title={isDrawer ? '关闭 (Esc)' : '收起右侧栏'}
            className="inline-flex h-7 w-7 shrink-0 items-center justify-center rounded-md text-[#9aa7b8] transition hover:bg-white/10 hover:text-white focus:outline-none focus:ring-2 focus:ring-emerald-400/50"
          >
            <svg width="14" height="14" viewBox="0 0 16 16" fill="none" aria-hidden="true">
              {isDrawer ? (
                <path
                  d="M4 4l8 8M12 4l-8 8"
                  stroke="currentColor"
                  strokeWidth="1.5"
                  strokeLinecap="round"
                />
              ) : (
                <path
                  d="M6 3.5L10.5 8 6 12.5"
                  stroke="currentColor"
                  strokeWidth="1.6"
                  strokeLinecap="round"
                  strokeLinejoin="round"
                />
              )}
            </svg>
          </button>
        )}
      </div>

      {/* 主体：清爽时间线列表（用块不用框，减少重描边卡片墙与重复彩色标签） */}
      <div className="flex-1 overflow-y-auto px-3 py-3">
        {!selectedPath ? (
          <div className="rounded-lg border border-dashed border-white/10 bg-[#161c24]/50 p-4 text-center text-xs leading-relaxed text-[#9aa7b8]">
            在左侧选择一个共享文件，即可查看它的版本时间线并随时无损恢复。
          </div>
        ) : loading ? (
          <div className="py-8 text-center text-xs text-[#8b9bb0]">正在加载版本历史...</div>
        ) : versions.length === 0 ? (
          <div className="rounded-lg border border-dashed border-white/10 p-4 text-center text-xs leading-relaxed text-[#8b9bb0]">
            暂无版本记录
          </div>
        ) : (
          <div className="divide-y divide-white/8" data-testid="version-history-list">
            {versions.map((ver) => {
              const isLatest = ver.version === latestVersion;
              const isSelected = ver.version === activeVersion;
              const src = SOURCE_META[ver.source] ?? {
                label: ver.source,
                accentCls: 'text-[#9aa7b8]',
              };

              return (
                <div
                  key={ver.version}
                  data-testid={`version-item-${ver.version}`}
                  className={`relative rounded-lg px-3 py-3 transition ${
                    isSelected
                      ? 'bg-emerald-500/12 ring-1 ring-emerald-400/35'
                      : 'hover:bg-white/[0.035]'
                  }`}
                >
                  {/* 左侧时间线细指示条 */}
                  {isSelected && (
                    <span
                      aria-hidden="true"
                      className="absolute top-3 bottom-3 left-0.5 w-0.5 rounded-full bg-emerald-400"
                    />
                  )}

                  <div className="flex items-center justify-between gap-2">
                    <div className="flex min-w-0 items-center gap-2">
                      <span className="font-mono text-[13px] font-bold text-[#eef2f6]">
                        v{ver.version}
                      </span>
                      {isLatest && (
                        <span className="rounded bg-emerald-500/20 px-1.5 py-0.5 text-[11px] font-semibold text-emerald-300">
                          当前
                        </span>
                      )}
                      <span className={`truncate text-[11px] font-medium ${src.accentCls}`}>
                        {src.label}
                      </span>
                    </div>
                    <span className="shrink-0 font-mono text-[11px] text-[#8b9bb0]">
                      {formatBytes(ver.sizeBytes)}
                    </span>
                  </div>

                  <p className="mt-1.5 text-xs leading-relaxed text-[#dce3ec]">
                    {ver.summary || '无变更说明'}
                  </p>

                  <div className="mt-1.5 flex items-center justify-between gap-2 text-[11px] text-[#8b9bb0]">
                    <span className="truncate">{memberName(ver.createdBy)}</span>
                    <span className="shrink-0">{formatDateTime(ver.createdAt)}</span>
                  </div>

                  <div className="mt-2.5 flex flex-wrap items-center gap-2">
                    <button
                      type="button"
                      data-testid={`preview-version-${ver.version}`}
                      onClick={() => onSelectVersion(ver.version)}
                      className={`rounded-md px-2.5 py-1 text-xs font-medium transition ${
                        isSelected
                          ? 'bg-emerald-500/22 text-emerald-200'
                          : 'bg-white/[0.06] text-[#c9d4e3] hover:bg-white/12 hover:text-white'
                      }`}
                    >
                      {isSelected ? '正在查看' : '查看快照'}
                    </button>
                    {!isLatest && (
                      <button
                        type="button"
                        data-testid={`restore-version-${ver.version}`}
                        disabled={restoringVersion !== null}
                        onClick={() => onRestoreVersion(ver.version)}
                        className="rounded-md border border-amber-400/35 bg-amber-500/12 px-2.5 py-1 text-xs font-medium text-amber-200 transition hover:bg-amber-500/24 disabled:opacity-50"
                      >
                        {restoringVersion === ver.version ? '恢复中...' : '无损恢复'}
                      </button>
                    )}
                  </div>
                </div>
              );
            })}
          </div>
        )}
      </div>

      <div className="border-t border-white/10 bg-[#090d12] px-4 py-2.5 text-[11px] leading-relaxed text-[#8b9bb0]">
        恢复旧版本将生成新版本号（vN+1），历史快照永久保留在{' '}
        <span className="font-mono text-[#c9d4e3]">data/objects</span>。
      </div>
    </aside>
  );
}
