import { useCallback, useEffect, useState } from 'react';
import {
  fetchHealth,
  fetchWorkspace,
  type HealthFetchResult,
  type MemberInfo,
  type WorkspaceFetchResult,
} from './api/client';

const ROADMAP = [
  { id: 'M0', label: '极简活骨架', state: 'active' as const },
  { id: 'M1', label: '共享文件与版本', state: 'next' as const },
  { id: 'M2', label: '身份与实时群聊', state: 'todo' as const },
  { id: 'M3', label: 'DeepSeek Agent', state: 'todo' as const },
  { id: 'M4', label: '会话接管与审批', state: 'todo' as const },
  { id: 'M5', label: '隔离副本与审查', state: 'todo' as const },
];

function roleLabel(role: string): string {
  return role === 'owner' ? '组长' : '成员';
}

function formatTime(iso: string): string {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  return d.toLocaleTimeString('zh-CN', { hour12: false });
}

export default function App() {
  const [health, setHealth] = useState<HealthFetchResult | null>(null);
  const [workspaceRes, setWorkspaceRes] = useState<WorkspaceFetchResult | null>(null);
  const [loading, setLoading] = useState(true);
  const [lastChecked, setLastChecked] = useState<string>('');

  const refreshAll = useCallback(async () => {
    setLoading(true);
    const [h, w] = await Promise.all([fetchHealth(), fetchWorkspace()]);
    setHealth(h);
    setWorkspaceRes(w);
    setLastChecked(new Date().toLocaleTimeString('zh-CN', { hour12: false }));
    setLoading(false);
  }, []);

  useEffect(() => {
    void refreshAll();
  }, [refreshAll]);

  const workspace = workspaceRes?.kind === 'ok' ? workspaceRes.data.workspace : null;
  const members: MemberInfo[] = workspaceRes?.kind === 'ok' ? workspaceRes.data.members : [];

  const overallBadge = (() => {
    if (loading && !health) {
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
            M0 活骨架
          </span>
        </div>

        <div className="flex items-center gap-2.5">
          <span
            data-testid="overall-status-badge"
            className={`inline-flex items-center gap-1.5 rounded-full border px-2.5 py-1 text-xs font-semibold ${overallBadge.cls}`}
          >
            <span className={`h-2 w-2 rounded-full ${overallBadge.dot}`} />
            {overallBadge.text}
          </span>
          <button
            type="button"
            onClick={() => void refreshAll()}
            disabled={loading}
            className="inline-flex items-center gap-1.5 rounded-md border border-white/15 bg-[#161c24] px-3 py-1 text-xs font-medium text-[#eef2f6] transition hover:border-emerald-400/50 hover:bg-[#1c2430] disabled:opacity-50"
          >
            {loading ? '检测中...' : '↻ 重新检查'}
          </button>
        </div>
      </header>

      {/* 三栏主工作台 */}
      <div className="flex min-h-0 flex-1">
        {/* 左侧导航栏 */}
        <aside className="flex w-64 shrink-0 flex-col border-r border-white/10 bg-[#11161d]">
          <div className="border-b border-white/10 px-4 py-3">
            <div className="flex items-center justify-between gap-2">
              <span className="truncate text-sm font-bold" data-testid="sidebar-workspace-name">
                {workspace?.name ?? '等待连接工作空间'}
              </span>
              {workspace && (
                <span className="rounded border border-white/10 bg-[#1c2430] px-1.5 py-0.5 font-mono text-[10px] text-[#9aa7b8]">
                  rev #{workspace.revision}
                </span>
              )}
            </div>
            <p className="mt-1 truncate text-xs text-[#697689]">
              {workspace?.description ?? '请确认本地 Go 后端服务已启动'}
            </p>
          </div>

          <div className="flex-1 space-y-5 overflow-y-auto px-3 py-3">
            <div>
              <div className="px-2 text-[11px] font-semibold tracking-wider text-[#697689] uppercase">
                工作空间导航
              </div>
              <div className="mt-1.5 space-y-1">
                <div className="flex items-center justify-between rounded-md bg-emerald-500/12 px-2.5 py-1.5 text-xs font-semibold text-emerald-300">
                  <span>● 系统联调面板</span>
                  <span className="font-mono text-[10px]">M0</span>
                </div>
                <div className="flex items-center justify-between rounded-md px-2.5 py-1.5 text-xs text-[#697689]">
                  <span>📁 共享文件树</span>
                  <span className="rounded bg-white/5 px-1.5 py-0.5 text-[10px]">M1 预告</span>
                </div>
                <div className="flex items-center justify-between rounded-md px-2.5 py-1.5 text-xs text-[#697689]">
                  <span># 小组讨论频道</span>
                  <span className="rounded bg-white/5 px-1.5 py-0.5 text-[10px]">M2 预告</span>
                </div>
              </div>
            </div>

            <div>
              <div className="flex items-center justify-between px-2 text-[11px] font-semibold tracking-wider text-[#697689] uppercase">
                <span>工作空间成员</span>
                <span>{members.length} 人</span>
              </div>
              <div className="mt-2 space-y-1.5" data-testid="member-list">
                {members.length > 0 ? (
                  members.map((m) => (
                    <div
                      key={m.id}
                      className="flex items-center justify-between rounded-md border border-white/5 bg-[#161c24] px-2.5 py-2"
                    >
                      <div className="flex items-center gap-2">
                        <span
                          className="flex h-6 w-6 items-center justify-center rounded-md text-xs font-bold text-[#090d12]"
                          style={{ backgroundColor: m.avatarColor }}
                        >
                          {m.name.slice(0, 1)}
                        </span>
                        <span className="text-xs font-medium text-[#eef2f6]">{m.name}</span>
                      </div>
                      <span className="rounded bg-white/5 px-1.5 py-0.5 text-[10px] text-[#9aa7b8]">
                        {roleLabel(m.role)}
                      </span>
                    </div>
                  ))
                ) : (
                  <div className="rounded-md border border-dashed border-white/10 px-2.5 py-3 text-center text-xs text-[#697689]">
                    暂未加载到成员数据
                  </div>
                )}
              </div>
            </div>
          </div>

          <div className="border-t border-white/10 bg-[#090d12] px-3.5 py-2.5 text-[11px] text-[#697689]">
            <div>策略 1 安全边界：os.Root 目录锁死</div>
            <div className="mt-0.5 font-mono text-[10.5px] text-[#9aa7b8]">
              {healthData?.workspaceDir.path ?? 'workspace_data/default'}
            </div>
          </div>
        </aside>

        {/* 中央主工作区 */}
        <main className="flex min-w-0 flex-1 flex-col overflow-y-auto px-6 py-5">
          <div className="mx-auto w-full max-w-4xl space-y-5">
            {/* 状态横幅：严格区分 离线 vs 503降级 vs 200正常 */}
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
                      提示：请在仓库根目录执行 scripts/dev.ps1 或在 backend/ 运行 go run ./cmd/server
                    </p>
                  </div>
                  <button
                    type="button"
                    onClick={() => void refreshAll()}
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
                    onClick={() => void refreshAll()}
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
                      M0 最小活骨架联调贯通 ✓
                    </h2>
                    <p className="mt-1 text-xs text-[#eef2f6]/80">
                      浏览器已通过 Vite 代理成功连接本地 Go 后端、SQLite 数据库与受限工作目录，后续 M1～M5 将在此骨架上直接生长。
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

            {/* 4 项实时体检卡片 */}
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
                detail="纯 Go 驱动 modernc.org/sqlite，免 CGO 自动建表与幂等初始化"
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

            {/* 默认工作空间概览 */}
            <section className="rounded-xl border border-white/10 bg-[#161c24] p-4">
              <div className="flex flex-wrap items-center justify-between gap-2 border-b border-white/10 pb-3">
                <div>
                  <h3 className="text-sm font-bold text-[#eef2f6]">
                    {workspace ? `当前工作空间：${workspace.name}` : '默认工作空间信息'}
                  </h3>
                  <p className="mt-0.5 text-xs text-[#9aa7b8]">
                    {workspace?.description ?? '数据来自 SQLite workspaces / members 表'}
                  </p>
                </div>
                {workspace && (
                  <span className="rounded-full border border-white/10 bg-[#1c2430] px-2.5 py-0.5 font-mono text-xs text-[#9aa7b8]">
                    id: {workspace.id} · rev #{workspace.revision}
                  </span>
                )}
              </div>

              {/* MVP 垂直路线图 */}
              <div className="mt-4">
                <div className="text-xs font-semibold text-[#9aa7b8]">MVP 垂直里程碑进度</div>
                <div className="mt-2.5 grid grid-cols-2 gap-2 sm:grid-cols-3">
                  {ROADMAP.map((item) => (
                    <div
                      key={item.id}
                      className={`rounded-lg border px-3 py-2 text-xs ${
                        item.state === 'active'
                          ? 'border-emerald-400/40 bg-emerald-500/12 text-emerald-200'
                          : item.state === 'next'
                            ? 'border-sky-400/25 bg-sky-500/5 text-sky-200/90'
                            : 'border-white/8 bg-[#11161d] text-[#697689]'
                      }`}
                    >
                      <div className="font-mono text-[11px] font-bold">{item.id}</div>
                      <div className="mt-0.5">{item.label}</div>
                    </div>
                  ))}
                </div>
              </div>
            </section>
          </div>
        </main>

        {/* 右侧辅助栏占位 */}
        <aside className="hidden w-72 shrink-0 flex-col border-l border-white/10 bg-[#11161d] lg:flex">
          <div className="border-b border-white/10 px-4 py-3 text-xs font-semibold text-[#9aa7b8]">
            Agent 会话 &amp; 动态（占位）
          </div>
          <div className="space-y-3 p-3.5 text-xs text-[#9aa7b8]">
            <div className="rounded-lg border border-white/8 bg-[#161c24] p-3">
              <div className="font-semibold text-[#eef2f6]">🤖 Agent 会话区（M3 / M4）</div>
              <p className="mt-1 leading-relaxed text-[#697689]">
                后续接入 DeepSeek API 后，这里将实时展示团队共享的 Agent 会话、流式工具轨迹与控制权移交按钮。
              </p>
            </div>
            <div className="rounded-lg border border-white/8 bg-[#161c24] p-3">
              <div className="font-semibold text-[#eef2f6]">📋 ChangeSet 变更审查（M5）</div>
              <p className="mt-1 leading-relaxed text-[#697689]">
                Agent 写入隔离副本后，将在中央面板生成真实文件 Diff，经人工确认再原子合入共享目录。
              </p>
            </div>
          </div>
        </aside>
      </div>

      {/* 底部状态栏 */}
      <footer className="flex h-7 shrink-0 items-center justify-between border-t border-white/10 bg-[#090d12] px-4 text-[11px] text-[#697689]">
        <div className="flex items-center gap-3">
          <span>Co-Do Real App · M0 Walking Skeleton</span>
          {lastChecked && <span>上次检测：{lastChecked}</span>}
        </div>
        <div className="flex items-center gap-3">
          <span>{workspace ? `Workspace: ${workspace.name}` : '未连接工作空间'}</span>
        </div>
      </footer>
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
