import { useEffect, useMemo, useRef, useState, type FormEvent } from 'react';
import type { AgentSession } from '../api/client';

export interface SessionLifecycleDialogTarget {
  mode: 'rename' | 'delete';
  sessionId: string;
  sessionTitle: string;
  operator: string;
  expectedRevision: number;
  isArchived: boolean;
}

interface SessionLifecycleModalProps {
  target: SessionLifecycleDialogTarget | null;
  liveSession: AgentSession | null;
  activeOperator: string;
  busy: boolean;
  onClose: () => void;
  onRefreshTarget: (next: SessionLifecycleDialogTarget) => void;
  onSubmitRename: (
    sessionId: string,
    title: string,
    expectedRevision: number,
  ) => Promise<boolean>;
  onSubmitDelete: (sessionId: string, expectedRevision: number) => Promise<boolean>;
}

const CONTROL_CHAR_RE = /[\u0000-\u001f\u007f-\u009f]/;

/** 按 Unicode 码点计数，与后端 Go utf8.RuneCountInString 保持一致 */
function countRunes(text: string): number {
  return Array.from(text).length;
}

export function SessionLifecycleModal({
  target,
  liveSession,
  activeOperator,
  busy,
  onClose,
  onRefreshTarget,
  onSubmitRename,
  onSubmitDelete,
}: SessionLifecycleModalProps) {
  const [titleInput, setTitleInput] = useState('');
  const inputRef = useRef<HTMLInputElement | null>(null);
  const cancelBtnRef = useRef<HTMLButtonElement | null>(null);
  const prevFocusRef = useRef<HTMLElement | null>(null);

  useEffect(() => {
    if (!target) return;
    prevFocusRef.current = document.activeElement as HTMLElement | null;
    if (target.mode === 'rename') {
      setTitleInput(target.sessionTitle);
      window.setTimeout(() => {
        inputRef.current?.focus();
        inputRef.current?.select();
      }, 0);
    } else {
      window.setTimeout(() => {
        cancelBtnRef.current?.focus();
      }, 0);
    }
    return () => {
      prevFocusRef.current?.focus?.();
    };
  }, [target]);

  useEffect(() => {
    if (!target) return;
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape' && !busy) {
        e.preventDefault();
        onClose();
      }
    };
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, [target, busy, onClose]);

  const invalidationReason = useMemo(() => {
    if (!target) return null;
    if (!liveSession) {
      return '该会话已被删除，原操作已失效。';
    }
    if (activeOperator !== target.operator) {
      return '当前操作身份已切换，原确认已失效，请重新核对身份后再操作。';
    }
    if (target.mode === 'rename' && liveSession.archivedAt) {
      return '该会话已被归档，已归档会话禁止重命名。';
    }
    if (liveSession.revision !== target.expectedRevision) {
      const stateHint =
        Boolean(liveSession.archivedAt) !== target.isArchived
          ? liveSession.archivedAt
            ? '（状态已变为已归档）'
            : '（状态已恢复为活跃）'
          : '';
      return `会话状态或版本已变更（v${target.expectedRevision} → v${liveSession.revision}）${stateHint}，原确认已失效。`;
    }
    return null;
  }, [target, liveSession, activeOperator]);

  if (!target) return null;

  const canRefreshLock =
    Boolean(liveSession) &&
    !(target.mode === 'rename' && Boolean(liveSession?.archivedAt));

  const trimmedTitle = titleInput.trim();
  const runeCount = countRunes(trimmedTitle);
  const titleError =
    target.mode !== 'rename'
      ? null
      : CONTROL_CHAR_RE.test(titleInput)
        ? '会话标题不能包含换行或控制字符'
        : runeCount === 0
          ? '会话标题不能为空'
          : runeCount > 64
            ? `会话标题不能超过 64 个字符（当前 ${runeCount}）`
            : null;

  const handleRefreshLock = () => {
    if (!liveSession || !canRefreshLock) return;
    onRefreshTarget({
      mode: target.mode,
      sessionId: liveSession.id,
      sessionTitle: liveSession.title,
      operator: activeOperator,
      expectedRevision: liveSession.revision,
      isArchived: Boolean(liveSession.archivedAt),
    });
  };

  const handleSubmit = async (e: FormEvent) => {
    e.preventDefault();
    if (busy || invalidationReason) return;
    if (target.mode === 'rename') {
      if (titleError) return;
      const ok = await onSubmitRename(target.sessionId, titleInput, target.expectedRevision);
      if (ok) onClose();
    } else {
      const ok = await onSubmitDelete(target.sessionId, target.expectedRevision);
      if (ok) onClose();
    }
  };

  return (
    <div
      data-testid="session-lifecycle-modal"
      role="dialog"
      aria-modal="true"
      aria-labelledby="session-lifecycle-modal-title"
      className="fixed inset-0 z-50 flex items-center justify-center bg-black/70 p-4 backdrop-blur-xs"
      onClick={(e) => {
        if (e.target === e.currentTarget && !busy) onClose();
      }}
    >
      <div className="w-full max-w-md rounded-2xl border border-white/15 bg-[#11161d] p-5 shadow-2xl">
        <div className="flex items-start justify-between gap-3">
          <div>
            <h2
              id="session-lifecycle-modal-title"
              className="text-sm font-bold text-[#eef2f6]"
            >
              {target.mode === 'rename' ? '重命名 Agent 会话' : '确认删除 Agent 会话'}
            </h2>
            <p className="mt-1 text-xs text-[#8b9bb0]">
              锁定快照：
              <span className="font-mono text-[#c9d4e3]">v{target.expectedRevision}</span>
              {target.isArchived ? ' · 已归档' : ' · 活跃'}
            </p>
          </div>
          <button
            type="button"
            onClick={onClose}
            disabled={busy}
            aria-label="关闭弹窗"
            className="rounded-md px-2 py-1 text-xs text-[#8b9bb0] hover:bg-white/10 hover:text-white disabled:opacity-50"
          >
            ✕
          </button>
        </div>

        {invalidationReason && (
          <div
            data-testid="session-modal-stale-warning"
            className="mt-3 rounded-xl border border-amber-400/35 bg-amber-500/12 px-3 py-2.5 text-xs leading-relaxed text-amber-200"
          >
            <div>{invalidationReason}</div>
            {canRefreshLock && (
              <button
                type="button"
                data-testid="btn-session-modal-refresh-lock"
                onClick={handleRefreshLock}
                className="mt-2 rounded-md border border-amber-300/40 bg-amber-400/20 px-2.5 py-1 text-[11px] font-semibold text-amber-100 hover:bg-amber-400/30"
              >
                按最新状态（v{liveSession?.revision}）重新核对
              </button>
            )}
          </div>
        )}

        <form onSubmit={(e) => void handleSubmit(e)} className="mt-4">
          {target.mode === 'rename' ? (
            <div>
              <div className="mb-1.5 flex items-center justify-between text-xs">
                <label htmlFor="session-rename-input" className="text-[#c9d4e3]">
                  新会话标题
                </label>
                <span
                  data-testid="session-rename-counter"
                  className={`font-mono text-[11px] ${
                    runeCount > 64 ? 'text-rose-300' : 'text-[#8b9bb0]'
                  }`}
                >
                  {runeCount}/64
                </span>
              </div>
              <input
                ref={inputRef}
                id="session-rename-input"
                type="text"
                data-testid="session-rename-input"
                value={titleInput}
                onChange={(e) => setTitleInput(e.target.value)}
                disabled={busy || Boolean(invalidationReason)}
                placeholder="输入 1~64 个字符的会话标题"
                className="w-full rounded-lg border border-white/15 bg-[#090d12] px-3 py-2 text-sm text-[#eef2f6] outline-none placeholder:text-[#6e7d91] focus:border-violet-400/60 disabled:opacity-50"
              />
              {titleError && (
                <p data-testid="session-rename-error" className="mt-1.5 text-xs text-rose-300">
                  {titleError}
                </p>
              )}
            </div>
          ) : (
            <div className="space-y-2.5 text-xs leading-relaxed text-[#c9d4e3]">
              <p>
                即将删除会话{' '}
                <strong className="text-[#eef2f6]">「{target.sessionTitle}」</strong>。
              </p>
              <div className="rounded-xl border border-rose-400/25 bg-rose-500/8 px-3 py-2.5 text-[11.5px] text-rose-100/90">
                <ul className="list-disc space-y-1 pl-4">
                  <li>删除后会话将从侧栏移除且不可恢复，挂起的接管申请会自动失效。</li>
                  <li>若会话正在运行、存在预约交接或未审查草稿，服务端将拦截本次删除。</li>
                  <li>历史群聊摘要卡片与已提交主目录文件不会受影响。</li>
                </ul>
              </div>
            </div>
          )}

          <div className="mt-5 flex items-center justify-end gap-2">
            <button
              ref={cancelBtnRef}
              type="button"
              data-testid="session-modal-cancel"
              onClick={onClose}
              disabled={busy}
              className="rounded-lg border border-white/12 bg-[#161c24] px-3.5 py-1.5 text-xs font-medium text-[#c9d4e3] hover:bg-white/10 disabled:opacity-50"
            >
              取消
            </button>
            {target.mode === 'rename' ? (
              <button
                type="submit"
                data-testid="session-rename-submit"
                disabled={busy || Boolean(invalidationReason) || Boolean(titleError)}
                className="rounded-lg bg-violet-400 px-3.5 py-1.5 text-xs font-bold text-[#090d12] transition hover:brightness-110 disabled:cursor-not-allowed disabled:opacity-45"
              >
                {busy ? '保存中...' : '保存标题'}
              </button>
            ) : (
              <button
                type="submit"
                data-testid="session-delete-confirm"
                disabled={busy || Boolean(invalidationReason)}
                className="rounded-lg bg-rose-500 px-3.5 py-1.5 text-xs font-bold text-white transition hover:brightness-110 disabled:cursor-not-allowed disabled:opacity-45"
              >
                {busy ? '删除中...' : '确认删除'}
              </button>
            )}
          </div>
        </form>
      </div>
    </div>
  );
}
