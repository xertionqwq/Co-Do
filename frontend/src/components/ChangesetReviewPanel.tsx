import { useEffect, useMemo, useState } from 'react';
import {
  fetchAgentChangesetDiff,
  formatBytes,
  formatDateTime,
  type AgentChangesetAction,
  type AgentChangesetDiffResponse,
  type AgentChangesetItem,
  type AgentChangesetSummary,
  type AgentSession,
  type BatchConflictItem,
  type MemberInfo,
} from '../api/client';

interface ChangesetReviewPanelProps {
  session: AgentSession;
  pending: AgentChangesetSummary | null;
  history: AgentChangesetSummary[];
  busy: boolean;
  isRunning: boolean;
  hasScheduledHandoff: boolean;
  canManage: boolean;
  conflicts: BatchConflictItem[];
  diffRefreshToken: number;
  initialSelectedPath?: string | null;
  members: MemberInfo[];
  onRefresh: () => void;
  onClearConflicts: () => void;
  onCommit: (
    changesetId: string,
    expectedRevision: number,
    paths?: string[],
    summary?: string,
  ) => Promise<boolean>;
  onDiscard: (
    changesetId: string,
    expectedRevision: number,
    paths?: string[],
  ) => Promise<boolean>;
  onOpenFileLatest: (path: string) => void;
}

function actionBadge(action: AgentChangesetAction): {
  code: string;
  label: string;
  cls: string;
} {
  switch (action) {
    case 'add':
      return {
        code: 'A',
        label: '新增',
        cls: 'border-emerald-400/40 bg-emerald-500/15 text-emerald-300',
      };
    case 'delete':
      return {
        code: 'D',
        label: '删除',
        cls: 'border-rose-400/40 bg-rose-500/15 text-rose-300',
      };
    default:
      return {
        code: 'M',
        label: '修改',
        cls: 'border-sky-400/40 bg-sky-500/15 text-sky-200',
      };
  }
}

export function ChangesetReviewPanel({
  session,
  pending,
  history,
  busy,
  isRunning,
  hasScheduledHandoff,
  canManage,
  conflicts,
  diffRefreshToken,
  initialSelectedPath,
  members,
  onRefresh,
  onClearConflicts,
  onCommit,
  onDiscard,
  onOpenFileLatest,
}: ChangesetReviewPanelProps) {
  const [subTab, setSubTab] = useState<'pending' | 'history'>(
    pending && pending.items.length > 0 ? 'pending' : history.length > 0 ? 'history' : 'pending',
  );
  const [selectedPaths, setSelectedPaths] = useState<string[]>([]);
  const [activeTarget, setActiveTarget] = useState<{ changesetId: string; path: string } | null>(
    null,
  );
  const [commitSummary, setCommitSummary] = useState('');
  const [confirmDiscardAll, setConfirmDiscardAll] = useState(false);

  const [diffData, setDiffData] = useState<AgentChangesetDiffResponse | null>(null);
  const [diffLoading, setDiffLoading] = useState(false);
  const [diffError, setDiffError] = useState<string | null>(null);

  const findMemberName = (id?: string) =>
    id ? (members.find((m) => m.id === id)?.name ?? id) : '';

  const pendingItems = useMemo(() => pending?.items ?? [], [pending]);

  // 当 pending 条目集合变化时：默认全选，保留用户已有勾选状态，自动勾选新出现路径
  const pendingPathSignature = useMemo(
    () => pendingItems.map((it) => `${it.path}:${it.draftSha256 ?? ''}:${it.action}`).join('|'),
    [pendingItems],
  );

  useEffect(() => {
    if (!pending || pendingItems.length === 0) {
      setSelectedPaths([]);
      setConfirmDiscardAll(false);
      return;
    }
    const validSet = new Set(pendingItems.map((it) => it.path));
    setSelectedPaths((prev) => {
      if (prev.length === 0) {
        return pendingItems.map((it) => it.path);
      }
      const kept = prev.filter((p) => validSet.has(p));
      const keptSet = new Set(kept);
      // 新增的草稿条目默认加入勾选
      const added = pendingItems.map((it) => it.path).filter((p) => !keptSet.has(p));
      return kept.length > 0 ? [...kept, ...added] : pendingItems.map((it) => it.path);
    });
  }, [pending?.id, pendingPathSignature, pending, pendingItems]);

  // 外部指定跳到某个草稿文件 Diff 时自动定位
  useEffect(() => {
    if (!initialSelectedPath || !pending) return;
    const hit = pending.items.find(
      (it) => it.path.toLowerCase() === initialSelectedPath.toLowerCase(),
    );
    if (hit) {
      setSubTab('pending');
      setActiveTarget({ changesetId: pending.id, path: hit.path });
    }
  }, [initialSelectedPath, pending]);

  // 同步派生当前真实有效的预览目标：杜绝切换会话、子集合入或丢弃草稿瞬间对旧目标发起多余 404 Diff 请求
  const effectiveTarget = useMemo<{ changesetId: string; path: string } | null>(() => {
    if (subTab === 'pending') {
      if (!pending || pending.sessionId !== session.id || pendingItems.length === 0) {
        return null;
      }
      if (
        activeTarget &&
        activeTarget.changesetId === pending.id &&
        pendingItems.some((it) => it.path === activeTarget.path)
      ) {
        return activeTarget;
      }
      return { changesetId: pending.id, path: pendingItems[0].path };
    }
    const validHistory = history.filter((cs) => cs.sessionId === session.id && cs.items.length > 0);
    if (validHistory.length === 0) {
      return null;
    }
    if (
      activeTarget &&
      validHistory.some(
        (cs) =>
          cs.id === activeTarget.changesetId &&
          cs.items.some((it) => it.path === activeTarget.path),
      )
    ) {
      return activeTarget;
    }
    return { changesetId: validHistory[0].id, path: validHistory[0].items[0].path };
  }, [subTab, session.id, pending, pendingItems, history, activeTarget]);

  const effectiveTargetCsId = effectiveTarget?.changesetId ?? null;
  const effectiveTargetPath = effectiveTarget?.path ?? null;

  // 拉取当前有效目标的统一行级 Diff（感知 pending.revision 与 file.changed 失效令牌）
  const activeRevision =
    effectiveTargetCsId && pending && effectiveTargetCsId === pending.id ? pending.revision : 0;

  useEffect(() => {
    if (!effectiveTargetCsId || !effectiveTargetPath) {
      setDiffData(null);
      setDiffError(null);
      setDiffLoading(false);
      return;
    }
    let cancelled = false;
    setDiffLoading(true);
    setDiffError(null);
    void fetchAgentChangesetDiff(session.id, effectiveTargetCsId, effectiveTargetPath).then(
      (res) => {
        if (cancelled) return;
        if (res.ok) {
          setDiffData(res.data);
          setDiffError(null);
        } else {
          setDiffData(null);
          setDiffError(res.message);
        }
        setDiffLoading(false);
      },
    );
    return () => {
      cancelled = true;
    };
  }, [session.id, effectiveTargetCsId, effectiveTargetPath, activeRevision, diffRefreshToken]);

  const conflictPathSet = useMemo(
    () => new Set(conflicts.map((c) => c.path.toLowerCase())),
    [conflicts],
  );

  const selectedSet = useMemo(() => new Set(selectedPaths), [selectedPaths]);
  const allChecked = pendingItems.length > 0 && selectedPaths.length === pendingItems.length;
  const mutationBlockedReason = !canManage
    ? '仅当前会话控制者或工作空间管理员可合入或丢弃草稿'
    : isRunning
      ? 'Agent 正在执行中，请等待任务结束后再审查合入'
      : hasScheduledHandoff
        ? '当前存在已预约控制权移交，请等待交接生效后由新控制者合入'
        : null;

  const toggleSelectPath = (path: string) => {
    setSelectedPaths((prev) =>
      prev.includes(path) ? prev.filter((p) => p !== path) : [...prev, path],
    );
  };

  const toggleSelectAll = () => {
    if (allChecked) {
      setSelectedPaths([]);
    } else {
      setSelectedPaths(pendingItems.map((it) => it.path));
    }
  };

  const handleCommitClick = async () => {
    if (!pending || mutationBlockedReason || busy || selectedPaths.length === 0) return;
    // 全选时省略 paths 字段（契约：省略=全选），真子集时显式传选中 paths
    const pathsArg =
      selectedPaths.length === pendingItems.length ? undefined : [...selectedPaths];
    const ok = await onCommit(pending.id, pending.revision, pathsArg, commitSummary);
    if (ok) {
      setCommitSummary('');
      setConfirmDiscardAll(false);
      if (!pathsArg) {
        setSubTab('history');
      }
    }
  };

  const handleDiscardSingle = async (path: string) => {
    if (!pending || mutationBlockedReason || busy) return;
    await onDiscard(pending.id, pending.revision, [path]);
  };

  const handleDiscardAll = async () => {
    if (!pending || mutationBlockedReason || busy) return;
    const ok = await onDiscard(pending.id, pending.revision);
    if (ok) {
      setConfirmDiscardAll(false);
    }
  };

  const handleUncheckConflicts = () => {
    setSelectedPaths((prev) => prev.filter((p) => !conflictPathSet.has(p.toLowerCase())));
    onClearConflicts();
  };

  const renderItemMeta = (item: AgentChangesetItem) => {
    const badge = actionBadge(item.action);
    return (
      <div className="flex flex-wrap items-center gap-1.5">
        <span
          className={`inline-flex items-center rounded border px-1.5 py-0.5 font-mono text-[10px] font-bold ${badge.cls}`}
        >
          {badge.code} {badge.label}
        </span>
        {item.action === 'add' ? (
          <span className="font-mono text-[10px] text-emerald-300">+{item.addedLines} 行</span>
        ) : item.action === 'delete' ? (
          <span className="font-mono text-[10px] text-rose-300">
            基线 v{item.baseVersion}
            {item.deletedLines > 0 ? ` · -${item.deletedLines} 行` : ''}
          </span>
        ) : (
          <span className="font-mono text-[10px] text-[#9aa7b8]">
            v{item.baseVersion} · <span className="text-emerald-300">+{item.addedLines}</span> /{' '}
            <span className="text-rose-300">-{item.deletedLines}</span>
          </span>
        )}
        {item.appliedVersion ? (
          <span className="rounded bg-emerald-500/15 px-1.5 py-0.5 font-mono text-[10px] text-emerald-300">
            已落库 v{item.appliedVersion}
          </span>
        ) : null}
        {item.stale && (
          <span
            data-testid={`changeset-stale-badge-${item.path}`}
            className="rounded border border-amber-400/45 bg-amber-500/20 px-1.5 py-0.5 text-[10px] font-semibold text-amber-200"
          >
            ⚠️ 已过期（主库 v{item.currentVersion}）
          </span>
        )}
      </div>
    );
  };

  return (
    <div
      data-testid="changeset-review-panel"
      className="flex min-h-0 flex-1 flex-col overflow-hidden bg-[#0e131a]"
    >
      {/* 顶部模式栏与统计 */}
      <div className="flex flex-wrap items-center justify-between gap-2 border-b border-white/10 bg-[#121821] px-5 py-2.5">
        <div className="flex items-center gap-2">
          <button
            type="button"
            data-testid="changeset-subtab-pending"
            onClick={() => setSubTab('pending')}
            className={`rounded-lg px-3 py-1 text-xs font-semibold transition ${
              subTab === 'pending'
                ? 'bg-emerald-500/18 text-emerald-200 ring-1 ring-emerald-400/35'
                : 'bg-[#161c24] text-[#9aa7b8] hover:text-white'
            }`}
          >
            待审草稿 ({pendingItems.length})
          </button>
          <button
            type="button"
            data-testid="changeset-subtab-history"
            onClick={() => setSubTab('history')}
            className={`rounded-lg px-3 py-1 text-xs font-semibold transition ${
              subTab === 'history'
                ? 'bg-violet-500/18 text-violet-200 ring-1 ring-violet-400/35'
                : 'bg-[#161c24] text-[#9aa7b8] hover:text-white'
            }`}
          >
            已提交历史 ({history.length})
          </button>
          {subTab === 'pending' && pending && (
            <div className="ml-2 flex flex-wrap items-center gap-1.5 text-[11px]">
              <span
                data-testid="changeset-revision-badge"
                className="rounded border border-white/10 bg-[#0d1117] px-1.5 py-0.5 font-mono text-[10px] text-[#9aa7b8]"
              >
                草稿 rev #{pending.revision}
              </span>
              {pending.addedCount > 0 && (
                <span className="rounded bg-emerald-500/15 px-1.5 py-0.5 text-[10px] font-semibold text-emerald-300">
                  新增 {pending.addedCount}
                </span>
              )}
              {pending.modifiedCount > 0 && (
                <span className="rounded bg-sky-500/15 px-1.5 py-0.5 text-[10px] font-semibold text-sky-200">
                  修改 {pending.modifiedCount}
                </span>
              )}
              {pending.deletedCount > 0 && (
                <span className="rounded bg-rose-500/15 px-1.5 py-0.5 text-[10px] font-semibold text-rose-300">
                  删除 {pending.deletedCount}
                </span>
              )}
              {pending.staleCount > 0 && (
                <span
                  data-testid="changeset-stale-count-badge"
                  className="rounded bg-amber-500/20 px-1.5 py-0.5 text-[10px] font-semibold text-amber-200"
                >
                  基线过期 {pending.staleCount}
                </span>
              )}
            </div>
          )}
        </div>

        <button
          type="button"
          data-testid="btn-refresh-changeset"
          onClick={onRefresh}
          disabled={busy}
          className="rounded-md border border-white/12 bg-[#161c24] px-2.5 py-1 text-[11px] text-[#c9d4e3] transition hover:border-white/25 hover:text-white disabled:opacity-50"
        >
          ↻ 刷新草稿状态
        </button>
      </div>

      {/* 409 批量冲突清单提示条 */}
      {conflicts.length > 0 && (
        <div
          data-testid="changeset-conflicts-banner"
          className="border-b border-rose-400/35 bg-rose-500/12 px-5 py-3 text-xs text-rose-100"
        >
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="font-bold text-rose-200">
              ⚠️ 合入已整批拦截（共 {conflicts.length} 个文件存在冲突，主目录保持零半写入）
            </div>
            <div className="flex items-center gap-2">
              {pending && (
                <button
                  type="button"
                  data-testid="btn-uncheck-conflicts"
                  onClick={handleUncheckConflicts}
                  className="rounded-md bg-amber-400/25 px-2.5 py-1 text-[11px] font-semibold text-amber-100 hover:bg-amber-400/35"
                >
                  取消勾选冲突项
                </button>
              )}
              <button
                type="button"
                onClick={onClearConflicts}
                className="rounded px-2 py-0.5 text-[11px] text-rose-200/80 hover:bg-white/10"
              >
                收起
              </button>
            </div>
          </div>
          <ul className="mt-2 space-y-1 text-[11px]">
            {conflicts.map((c) => (
              <li
                key={`${c.path}-${c.reason}`}
                data-testid={`changeset-conflict-item-${c.path}`}
                className="flex flex-wrap items-center justify-between gap-2 rounded-md border border-rose-400/25 bg-[#1a0f14] px-2.5 py-1.5"
              >
                <span>
                  <span className="font-mono font-semibold text-white">{c.path}</span>
                  <span className="ml-2 text-rose-200">{c.message}</span>
                  {c.currentUpdatedBy && (
                    <span className="ml-2 text-[#9aa7b8]">
                      （最新修改者：{findMemberName(c.currentUpdatedBy)}）
                    </span>
                  )}
                </span>
                {pending && canManage && !mutationBlockedReason && (
                  <button
                    type="button"
                    data-testid={`btn-conflict-discard-${c.path}`}
                    disabled={busy}
                    onClick={() => void handleDiscardSingle(c.path)}
                    className="rounded border border-rose-400/40 bg-rose-500/20 px-2 py-0.5 text-[10px] font-semibold text-rose-100 hover:bg-rose-500/30 disabled:opacity-50"
                  >
                    撤销该草稿
                  </button>
                )}
              </li>
            ))}
          </ul>
        </div>
      )}

      {/* 待审操作控制栏 */}
      {subTab === 'pending' && pending && pendingItems.length > 0 && (
        <div className="flex flex-wrap items-center justify-between gap-2 border-b border-white/10 bg-[#11161d] px-5 py-2.5 text-xs">
          <div className="flex flex-wrap items-center gap-2.5">
            <label className="inline-flex cursor-pointer items-center gap-1.5 text-xs text-[#c9d4e3]">
              <input
                type="checkbox"
                data-testid="changeset-select-all"
                checked={allChecked}
                onChange={toggleSelectAll}
                className="h-3.5 w-3.5 accent-emerald-400"
              />
              <span>
                已选 <strong>{selectedPaths.length}</strong> / {pendingItems.length} 项
              </span>
            </label>
            <input
              type="text"
              data-testid="changeset-commit-summary-input"
              value={commitSummary}
              onChange={(e) => setCommitSummary(e.target.value)}
              disabled={Boolean(mutationBlockedReason) || busy}
              maxLength={120}
              placeholder="可选合入说明（将写入文件版本与频道卡片）"
              className="w-64 rounded-md border border-white/12 bg-[#090d12] px-2.5 py-1 text-xs text-[#eef2f6] outline-none placeholder:text-[#697689] focus:border-emerald-400/50 disabled:opacity-50"
            />
          </div>

          <div className="flex flex-wrap items-center gap-2">
            {mutationBlockedReason && (
              <span
                data-testid="changeset-blocked-hint"
                className="text-[11px] text-amber-200/90"
              >
                🔒 {mutationBlockedReason}
              </span>
            )}

            <button
              type="button"
              data-testid="btn-commit-changeset"
              disabled={Boolean(mutationBlockedReason) || busy || selectedPaths.length === 0}
              onClick={() => void handleCommitClick()}
              className="rounded-lg bg-emerald-400 px-3.5 py-1.5 text-xs font-bold text-[#052318] transition hover:brightness-110 disabled:cursor-not-allowed disabled:opacity-45"
            >
              {busy
                ? '提交中...'
                : selectedPaths.length === pendingItems.length
                  ? `✓ 原子合入全部 (${selectedPaths.length})`
                  : `✓ 合入所选 (${selectedPaths.length}/${pendingItems.length})`}
            </button>

            {!confirmDiscardAll ? (
              <button
                type="button"
                data-testid="btn-discard-all-changeset"
                disabled={Boolean(mutationBlockedReason) || busy}
                onClick={() => setConfirmDiscardAll(true)}
                className="rounded-lg border border-rose-400/35 bg-rose-500/12 px-3 py-1.5 text-xs font-semibold text-rose-200 transition hover:bg-rose-500/22 disabled:cursor-not-allowed disabled:opacity-45"
              >
                整包丢弃
              </button>
            ) : (
              <div className="flex items-center gap-1.5 rounded-lg border border-rose-400/45 bg-rose-500/20 px-2.5 py-1">
                <span className="text-[11px] text-rose-100">确认丢弃全部草稿？</span>
                <button
                  type="button"
                  data-testid="btn-confirm-discard-all"
                  disabled={busy}
                  onClick={() => void handleDiscardAll()}
                  className="rounded bg-rose-500 px-2 py-0.5 text-[11px] font-bold text-white hover:brightness-110"
                >
                  确认丢弃
                </button>
                <button
                  type="button"
                  onClick={() => setConfirmDiscardAll(false)}
                  className="rounded px-1.5 py-0.5 text-[11px] text-rose-100/80 hover:bg-white/10"
                >
                  取消
                </button>
              </div>
            )}
          </div>
        </div>
      )}

      {/* 主体：左清单 + 右红绿行级 Diff */}
      {subTab === 'pending' && (!pending || pendingItems.length === 0) ? (
        <div
          data-testid="changeset-empty-pending"
          className="flex flex-1 flex-col items-center justify-center p-8 text-center"
        >
          <div className="max-w-md rounded-2xl border border-dashed border-white/12 bg-[#161c24]/60 p-6">
            <div className="text-2xl">🛡️</div>
            <div className="mt-2 text-sm font-bold text-[#eef2f6]">当前没有待审查的草稿变更</div>
            <p className="mt-1.5 text-xs leading-relaxed text-[#697689]">
              在「对话轨迹」中让 Agent 写入或删除文件后，所有修改都会先安全落入本会话的隔离叠加层草稿；团队成员可在此查看红绿行级 Diff，勾选确认后再原子合入主目录。
            </p>
          </div>
        </div>
      ) : subTab === 'history' && history.length === 0 ? (
        <div
          data-testid="changeset-empty-history"
          className="flex flex-1 flex-col items-center justify-center p-8 text-center text-xs text-[#697689]"
        >
          本会话暂无已提交的 ChangeSet 历史记录
        </div>
      ) : (
        <div className="flex min-h-0 flex-1 overflow-hidden">
          {/* 左侧文件 / 历史列表 */}
          <div className="w-80 shrink-0 overflow-y-auto border-r border-white/10 bg-[#11161d] p-3">
            {subTab === 'pending' && pending ? (
              <div className="space-y-1.5" data-testid="changeset-pending-list">
                {pendingItems.map((item) => {
                  const isActive =
                    effectiveTarget?.changesetId === pending.id &&
                    effectiveTarget.path === item.path;
                  const checked = selectedSet.has(item.path);
                  const isConflict = conflictPathSet.has(item.path.toLowerCase());
                  return (
                    <div
                      key={item.path}
                      data-testid={`changeset-item-${item.path}`}
                      className={`rounded-xl border p-2.5 transition ${
                        isActive
                          ? 'border-emerald-400/45 bg-emerald-500/10'
                          : isConflict
                            ? 'border-rose-400/45 bg-rose-500/10'
                            : 'border-white/8 bg-[#161c24]/80 hover:border-white/20'
                      }`}
                    >
                      <div className="flex items-start gap-2">
                        <input
                          type="checkbox"
                          data-testid={`changeset-check-${item.path}`}
                          checked={checked}
                          onChange={() => toggleSelectPath(item.path)}
                          className="mt-0.5 h-3.5 w-3.5 shrink-0 accent-emerald-400"
                        />
                        <button
                          type="button"
                          data-testid={`changeset-select-${item.path}`}
                          onClick={() =>
                            setActiveTarget({ changesetId: pending.id, path: item.path })
                          }
                          className="min-w-0 flex-1 text-left"
                        >
                          <div className="truncate font-mono text-xs font-semibold text-[#eef2f6]">
                            {item.path}
                          </div>
                          <div className="mt-1">{renderItemMeta(item)}</div>
                          {item.summary && (
                            <div className="mt-1 truncate text-[11px] text-[#9aa7b8]">
                              {item.summary}
                            </div>
                          )}
                        </button>
                        {canManage && !mutationBlockedReason && (
                          <button
                            type="button"
                            data-testid={`btn-discard-item-${item.path}`}
                            disabled={busy}
                            title="撤销此文件草稿（不影响主目录）"
                            onClick={() => void handleDiscardSingle(item.path)}
                            className="shrink-0 rounded border border-white/12 px-1.5 py-0.5 text-[10px] text-[#9aa7b8] transition hover:border-rose-400/45 hover:bg-rose-500/15 hover:text-rose-200 disabled:opacity-45"
                          >
                            撤销
                          </button>
                        )}
                      </div>
                    </div>
                  );
                })}
              </div>
            ) : (
              <div className="space-y-3" data-testid="changeset-history-list">
                {history.map((cs) => (
                  <div
                    key={cs.id}
                    data-testid={`changeset-history-card-${cs.id}`}
                    className="rounded-xl border border-white/10 bg-[#161c24]/80 p-2.5"
                  >
                    <div className="flex items-center justify-between gap-2 text-[11px]">
                      <span className="rounded bg-emerald-500/15 px-1.5 py-0.5 font-semibold text-emerald-300">
                        已合入
                      </span>
                      <span className="text-[10px] text-[#697689]">
                        {formatDateTime(cs.committedAt || cs.updatedAt)}
                      </span>
                    </div>
                    <div className="mt-1 text-xs font-medium text-[#eef2f6]">
                      {cs.summary || 'ChangeSet 原子合入'}
                    </div>
                    <div className="mt-0.5 text-[10px] text-[#9aa7b8]">
                      合入者：{findMemberName(cs.committedBy || cs.createdBy)} · 新增{' '}
                      {cs.addedCount} / 修改 {cs.modifiedCount} / 删除 {cs.deletedCount}
                    </div>
                    <div className="mt-2 space-y-1">
                      {cs.items.map((item) => {
                        const isActive =
                          effectiveTarget?.changesetId === cs.id &&
                          effectiveTarget.path === item.path;
                        return (
                          <button
                            key={item.id}
                            type="button"
                            data-testid={`changeset-history-item-${cs.id}-${item.path}`}
                            onClick={() => setActiveTarget({ changesetId: cs.id, path: item.path })}
                            className={`flex w-full flex-col rounded-lg border px-2 py-1.5 text-left transition ${
                              isActive
                                ? 'border-violet-400/45 bg-violet-500/12'
                                : 'border-white/6 bg-[#0d1117]/70 hover:border-white/20'
                            }`}
                          >
                            <span className="truncate font-mono text-[11px] text-[#eef2f6]">
                              {item.path}
                            </span>
                            <div className="mt-1">{renderItemMeta(item)}</div>
                          </button>
                        );
                      })}
                    </div>
                  </div>
                ))}
              </div>
            )}
          </div>

          {/* 右侧统一行级红绿 Diff 预览区 */}
          <div
            data-testid="changeset-diff-viewer"
            className="flex min-w-0 flex-1 flex-col overflow-hidden bg-[#0b1017]"
          >
            {!effectiveTarget ? (
              <div className="flex flex-1 items-center justify-center text-xs text-[#697689]">
                请在左侧选择一个文件查看统一行级差异
              </div>
            ) : diffLoading && !diffData ? (
              <div className="flex flex-1 items-center justify-center text-xs text-[#697689]">
                正在计算行级 Diff...
              </div>
            ) : diffError ? (
              <div className="p-5">
                <div className="rounded-xl border border-rose-400/35 bg-rose-500/10 p-4 text-xs text-rose-200">
                  加载差异失败：{diffError}
                </div>
              </div>
            ) : diffData ? (
              <>
                <div className="flex flex-wrap items-center justify-between gap-2 border-b border-white/10 bg-[#121821] px-4 py-2.5">
                  <div className="min-w-0">
                    <div className="flex flex-wrap items-center gap-2">
                      <span className="truncate font-mono text-xs font-bold text-[#eef2f6]">
                        {diffData.item.path}
                      </span>
                      {renderItemMeta(diffData.item)}
                    </div>
                    <div className="mt-1 flex flex-wrap items-center gap-3 text-[11px] text-[#697689]">
                      <span>
                        大小：{formatBytes(diffData.item.baseSizeBytes)} →{' '}
                        {formatBytes(diffData.item.draftSizeBytes)}
                      </span>
                      {diffData.item.summary && <span>说明：{diffData.item.summary}</span>}
                    </div>
                  </div>
                  {diffData.item.action !== 'add' && (
                    <button
                      type="button"
                      onClick={() => onOpenFileLatest(diffData.item.path)}
                      className="rounded-md border border-white/12 bg-[#161c24] px-2.5 py-1 text-[11px] text-[#c9d4e3] hover:border-emerald-400/40 hover:text-emerald-200"
                    >
                      查看主目录当前文件
                    </button>
                  )}
                </div>

                {diffData.item.stale && diffData.changesetStatus === 'pending' && (
                  <div
                    data-testid="changeset-diff-stale-alert"
                    className="border-b border-amber-400/35 bg-amber-500/12 px-4 py-2 text-xs text-amber-100"
                  >
                    ⚠️ 该草稿基于主目录 <strong>v{diffData.item.baseVersion}</strong> 生成，但主目录当前已变为{' '}
                    <strong>v{diffData.item.currentVersion}</strong>
                    {diffData.item.currentUpdatedBy
                      ? `（最近更新：${findMemberName(diffData.item.currentUpdatedBy)}）`
                      : ''}
                    。建议先取消勾选此文件以合入其余草稿，或点击「撤销」后让 Agent 重新读取主目录最新版再修改。
                  </div>
                )}

                <div className="flex-1 overflow-auto p-3 font-mono text-xs">
                  {diffData.isBinary ? (
                    <div className="rounded-xl border border-white/10 bg-[#161c24] p-5 text-center text-xs text-[#9aa7b8]">
                      二进制或非文本文件暂不支持内容级 Diff（动作：
                      {actionBadge(diffData.item.action).label}，原大小{' '}
                      {formatBytes(diffData.item.baseSizeBytes)}）
                    </div>
                  ) : diffData.truncated ? (
                    <div className="rounded-xl border border-amber-400/30 bg-amber-500/10 p-4 text-xs text-amber-200">
                      文件超出精确行级 Diff 计算预算，已降级为摘要模式
                      {diffData.truncatedReason ? `（${diffData.truncatedReason}）` : ''}。
                    </div>
                  ) : diffData.hunks.length === 0 ? (
                    <div className="rounded-xl border border-white/10 bg-[#161c24] p-5 text-center text-xs text-[#9aa7b8]">
                      无文本行差异
                    </div>
                  ) : (
                    <div className="space-y-3">
                      {diffData.hunks.map((hunk, idx) => (
                        <div
                          key={`${hunk.oldStart}-${hunk.newStart}-${idx}`}
                          className="overflow-hidden rounded-lg border border-white/10 bg-[#0d1117]"
                        >
                          <div className="border-b border-white/8 bg-[#161c24] px-3 py-1 text-[11px] text-sky-300/90">
                            @@ -{hunk.oldStart},{hunk.oldLines} +{hunk.newStart},{hunk.newLines} @@
                          </div>
                          <div>
                            {hunk.lines.map((line, lIdx) => {
                              const rowCls =
                                line.type === 'add'
                                  ? 'bg-emerald-500/15 text-emerald-200'
                                  : line.type === 'del'
                                    ? 'bg-rose-500/15 text-rose-200'
                                    : 'text-[#c9d4e3]';
                              const sign =
                                line.type === 'add' ? '+' : line.type === 'del' ? '-' : ' ';
                              return (
                                <div
                                  key={lIdx}
                                  className={`flex leading-5 ${rowCls}`}
                                >
                                  <span className="w-10 shrink-0 select-none border-r border-white/6 px-2 text-right text-[10px] text-[#697689]">
                                    {line.oldLine > 0 ? line.oldLine : ''}
                                  </span>
                                  <span className="w-10 shrink-0 select-none border-r border-white/6 px-2 text-right text-[10px] text-[#697689]">
                                    {line.newLine > 0 ? line.newLine : ''}
                                  </span>
                                  <span className="w-5 shrink-0 select-none text-center font-bold">
                                    {sign}
                                  </span>
                                  <span className="min-w-0 flex-1 whitespace-pre-wrap break-all pr-3">
                                    {line.text}
                                  </span>
                                </div>
                              );
                            })}
                          </div>
                        </div>
                      ))}
                    </div>
                  )}
                </div>
              </>
            ) : null}
          </div>
        </div>
      )}
    </div>
  );
}
