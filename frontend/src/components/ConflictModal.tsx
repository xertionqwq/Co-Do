import { formatDateTime, type MemberInfo, type VersionConflictInfo } from '../api/client';

interface ConflictModalProps {
  conflict: VersionConflictInfo;
  message: string;
  members: MemberInfo[];
  canSaveCopy: boolean;
  suggestedCopyPath: string;
  busy: boolean;
  onSaveAsCopy: () => void;
  onReloadLatest: () => void;
  onCancel: () => void;
}

export function ConflictModal({
  conflict,
  message,
  members,
  canSaveCopy,
  suggestedCopyPath,
  busy,
  onSaveAsCopy,
  onReloadLatest,
  onCancel,
}: ConflictModalProps) {
  const updaterName =
    members.find((m) => m.id === conflict.currentUpdatedBy)?.name ?? conflict.currentUpdatedBy;

  return (
    <div
      data-testid="conflict-modal"
      className="fixed inset-0 z-50 flex items-center justify-center bg-black/70 p-4 backdrop-blur-xs"
      role="dialog"
      aria-modal="true"
      aria-labelledby="conflict-modal-title"
    >
      <div className="w-full max-w-lg rounded-2xl border border-amber-400/40 bg-[#11161d] p-5 shadow-2xl">
        <div className="flex items-start justify-between gap-3">
          <div>
            <span className="inline-flex items-center rounded-full border border-amber-400/35 bg-amber-500/15 px-2 py-0.5 font-mono text-[11px] font-semibold text-amber-300">
              HTTP 409 · VERSION_CONFLICT
            </span>
            <h2 id="conflict-modal-title" className="mt-2 text-base font-bold text-[#eef2f6]">
              文件版本冲突，已拦截覆盖
            </h2>
          </div>
          <button
            type="button"
            onClick={onCancel}
            disabled={busy}
            className="rounded-md px-2 py-1 text-xs text-[#9aa7b8] hover:bg-white/10 hover:text-white"
          >
            ✕
          </button>
        </div>

        <p className="mt-2 text-xs leading-relaxed text-[#9aa7b8]">{message}</p>

        <div className="mt-4 grid grid-cols-2 gap-3 text-xs">
          <div className="rounded-xl border border-white/10 bg-[#161c24] p-3">
            <div className="text-[11px] text-[#697689]">你的基准版本</div>
            <div className="mt-1 font-mono text-sm font-bold text-sky-300">
              {conflict.expectedVersion === 0 ? '新建 (v0)' : `v${conflict.expectedVersion}`}
            </div>
            <div className="mt-1 truncate font-mono text-[11px] text-[#9aa7b8]">
              {conflict.path}
            </div>
          </div>

          <div className="rounded-xl border border-amber-400/30 bg-amber-500/10 p-3">
            <div className="text-[11px] text-amber-200/80">服务器当前最新版本</div>
            <div className="mt-1 font-mono text-sm font-bold text-amber-300">
              v{conflict.currentVersion}
            </div>
            <div className="mt-1 truncate text-[11px] text-[#eef2f6]/80">
              {updaterName} · {formatDateTime(conflict.currentUpdatedAt)}
            </div>
          </div>
        </div>

        {canSaveCopy && (
          <div className="mt-3 rounded-lg border border-emerald-400/25 bg-emerald-500/10 px-3 py-2 text-xs text-emerald-200">
            推荐将你的修改另存为冲突副本：
            <span className="ml-1 font-mono font-semibold text-emerald-300">
              {suggestedCopyPath}
            </span>
            ，双方修改均不会丢失。
          </div>
        )}

        <div className="mt-5 flex flex-wrap justify-end gap-2">
          <button
            type="button"
            onClick={onCancel}
            disabled={busy}
            className="rounded-lg border border-white/15 bg-[#161c24] px-3 py-1.5 text-xs font-medium text-[#eef2f6] transition hover:bg-[#1c2430] disabled:opacity-50"
          >
            先留在这里
          </button>
          <button
            type="button"
            data-testid="conflict-reload-btn"
            onClick={onReloadLatest}
            disabled={busy}
            className="rounded-lg border border-amber-400/40 bg-amber-500/15 px-3 py-1.5 text-xs font-semibold text-amber-200 transition hover:bg-amber-500/25 disabled:opacity-50"
          >
            放弃改动并加载 v{conflict.currentVersion}
          </button>
          {canSaveCopy && (
            <button
              type="button"
              data-testid="conflict-save-copy-btn"
              onClick={onSaveAsCopy}
              disabled={busy}
              className="rounded-lg bg-emerald-400 px-3.5 py-1.5 text-xs font-bold text-[#052318] transition hover:brightness-110 disabled:opacity-50"
            >
              {busy ? '保存副本中...' : '保存为冲突副本（推荐）'}
            </button>
          )}
        </div>
      </div>
    </div>
  );
}
