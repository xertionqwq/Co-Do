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
}

const SOURCE_META: Record<VersionSource, { label: string; cls: string }> = {
  sync: { label: '初始纳管', cls: 'bg-sky-500/15 text-sky-300 border-sky-400/25' },
  create: { label: '新建文件', cls: 'bg-emerald-500/15 text-emerald-300 border-emerald-400/25' },
  edit: { label: '在线编辑', cls: 'bg-indigo-500/15 text-indigo-300 border-indigo-400/25' },
  upload: { label: '上传文件', cls: 'bg-violet-500/15 text-violet-300 border-violet-400/25' },
  restore: { label: '历史恢复', cls: 'bg-amber-500/15 text-amber-300 border-amber-400/30' },
  external: { label: '外部修改', cls: 'bg-orange-500/15 text-orange-300 border-orange-400/30' },
  agent: { label: 'Agent 写入', cls: 'bg-fuchsia-500/15 text-fuchsia-300 border-fuchsia-400/30' },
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
}: VersionHistoryPanelProps) {
  const memberName = (id: string) => members.find((m) => m.id === id)?.name ?? id;

  return (
    <aside className="hidden w-80 shrink-0 flex-col border-l border-white/10 bg-[#11161d] lg:flex">
      <div className="flex items-center justify-between border-b border-white/10 px-4 py-3">
        <span className="text-xs font-semibold text-[#eef2f6]">版本历史时间线</span>
        {selectedPath && latestVersion !== null && (
          <span className="rounded-full border border-emerald-400/30 bg-emerald-500/10 px-2 py-0.5 font-mono text-[10px] font-semibold text-emerald-300">
            最新 v{latestVersion}
          </span>
        )}
      </div>

      <div className="flex-1 overflow-y-auto p-3.5">
        {!selectedPath ? (
          <div className="space-y-3 text-xs text-[#9aa7b8]">
            <div className="rounded-lg border border-dashed border-white/10 bg-[#161c24]/60 p-3.5 text-center text-[#697689]">
              在左侧选择一个共享文件，即可查看它的全部版本历史并支持无损恢复。
            </div>
            <div className="rounded-lg border border-white/8 bg-[#161c24] p-3">
              <div className="font-semibold text-[#eef2f6]">🤖 Agent 写入可追溯</div>
              <p className="mt-1 leading-relaxed text-[#697689]">
                Agent 通过受控工具写出的每一次文本更新都会生成独立版本号与不可变快照，随时可在此一键无损恢复。
              </p>
            </div>
          </div>
        ) : loading ? (
          <div className="py-8 text-center text-xs text-[#697689]">正在加载版本历史...</div>
        ) : versions.length === 0 ? (
          <div className="rounded-lg border border-dashed border-white/10 p-4 text-center text-xs text-[#697689]">
            暂无版本记录
          </div>
        ) : (
          <div className="space-y-2.5" data-testid="version-history-list">
            {versions.map((ver) => {
              const isLatest = ver.version === latestVersion;
              const isSelected = ver.version === activeVersion;
              const src = SOURCE_META[ver.source] ?? {
                label: ver.source,
                cls: 'bg-white/5 text-[#9aa7b8] border-white/10',
              };

              return (
                <div
                  key={ver.version}
                  data-testid={`version-item-${ver.version}`}
                  className={`rounded-xl border p-3 transition ${
                    isSelected
                      ? 'border-emerald-400/50 bg-emerald-500/10'
                      : 'border-white/8 bg-[#161c24] hover:border-white/20'
                  }`}
                >
                  <div className="flex items-center justify-between gap-2">
                    <div className="flex items-center gap-1.5">
                      <span className="font-mono text-xs font-bold text-[#eef2f6]">
                        v{ver.version}
                      </span>
                      {isLatest && (
                        <span className="rounded bg-emerald-500/20 px-1.5 py-0.5 text-[10px] font-semibold text-emerald-300">
                          当前
                        </span>
                      )}
                      <span className={`rounded border px-1.5 py-0.5 text-[10px] ${src.cls}`}>
                        {src.label}
                      </span>
                    </div>
                    <span className="font-mono text-[10px] text-[#697689]">
                      {formatBytes(ver.sizeBytes)}
                    </span>
                  </div>

                  <p className="mt-1.5 text-xs leading-relaxed text-[#eef2f6]/90">
                    {ver.summary || '无变更说明'}
                  </p>

                  <div className="mt-2 flex items-center justify-between text-[11px] text-[#697689]">
                    <span>{memberName(ver.createdBy)}</span>
                    <span>{formatDateTime(ver.createdAt)}</span>
                  </div>

                  <div className="mt-2.5 flex items-center gap-2 border-t border-white/8 pt-2">
                    <button
                      type="button"
                      data-testid={`preview-version-${ver.version}`}
                      onClick={() => onSelectVersion(ver.version)}
                      className={`rounded-md px-2 py-1 text-[11px] font-medium transition ${
                        isSelected
                          ? 'bg-emerald-500/20 text-emerald-200'
                          : 'bg-white/5 text-[#9aa7b8] hover:bg-white/10 hover:text-white'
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
                        className="rounded-md border border-amber-400/35 bg-amber-500/12 px-2 py-1 text-[11px] font-medium text-amber-200 transition hover:bg-amber-500/25 disabled:opacity-50"
                      >
                        {restoringVersion === ver.version ? '恢复中...' : '无损恢复此版本'}
                      </button>
                    )}
                  </div>
                </div>
              );
            })}
          </div>
        )}
      </div>

      <div className="border-t border-white/10 bg-[#090d12] px-3.5 py-2.5 text-[11px] text-[#697689]">
        恢复旧版本将生成新版本号（vN+1），历史快照永久保留在 <span className="font-mono">data/objects</span>。
      </div>
    </aside>
  );
}
