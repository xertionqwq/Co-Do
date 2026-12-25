# Design

## Context

参见 [proposal.md](proposal.md) 了解背景与动机。本变更建立在现有 M1–M4 技术底座之上：
- 后端为 Go 1.26 单进程服务，SQLite（纯 Go `modernc.org/sqlite`，`SetMaxOpenConns(1)` + WAL + 外键约束）管理元数据，[`backend/internal/objects`](../../../backend/internal/objects/store.go) 已实现按工作空间与 SHA-256 分桶的不可变内容寻址对象快照库 `data/objects/`。
- [`backend/internal/filesvc`](../../../backend/internal/filesvc/filesvc.go) 使用单把工作空间互斥锁 `s.mu` 保护进程内真实磁盘操作与懒同步，所有磁盘路径经由 `safepath.WorkspaceRoot`（`os.Root` + 大小写无关 `PathKey` + 防符号链接/保留名）访问。单向锁序恒为 **`filesvc.mu → 短 SQLite tx`**，事务内严禁反向调用文件服务或再启新事务，`agent.Service.lifecycleMu` 不跨数据库、磁盘 I/O 或广播。
- [`backend/internal/agent`](../../../backend/internal/agent/service.go) 与 [`backend/internal/storage`](../../../backend/internal/storage/handoff.go) 已具备会话运行互斥、控制权移交（含运行中 `scheduled` 软交接）、会话单调递增 `revision`、统一 `/api/ws` 广播及频道 `meta_json` 唯一状态卡机制。注：当前 `operator` 为本地模拟成员身份（非真实认证态），授权校验围绕成员角色与会话控制权展开。

## Goals / Non-Goals

**Goals:**
- 以 **1A 虚拟叠加层（Overlay）** 为每个 Agent 会话提供隔离草稿工作副本，零整目录磁盘复制、天然跨 M4 控制权移交继承。
- 以 **2B-Overlay 子集原子合入** 为核心，支持默认全选或复选框勾选部分文件原子合入（未选文件留存原活跃草稿）、单文件撤销与整包丢弃，并由客户端必填 `expectedRevision` 杜绝合入未经审查的新草稿。
- 保证进程内并发安全：在单锁临界区内全量预检基线与路径冲突，冲突时整批拒绝返 409 并给全量冲突清单（允许 M1 外部改动归档，零 Agent 写入/草稿迁移/频道卡）；落盘后在最终单 SQLite 事务内复核权限/控制权/运行态/预约移交/版本并提交，失败时在释放单锁前尽力逆序补偿恢复磁盘与本批新建空目录。
- 锁死完整的跨语言（Go / TypeScript）数据库表、HTTP API、WebSocket 与频道卡片字段契约。

**Non-Goals:**
- 不实现三方自动合并（Auto-Merge）或在线冲突合并编辑器。
- 不实现 Office / 二进制文件内容级 Diff（二进制删除条目仅展示元数据摘要）。
- 不实现基于独立磁盘 WAL 恢复日志的跨进程崩溃绝对原子恢复（MVP 界定为进程内单锁串行 + 全量预检 + 失败尽力逆序补偿，也不防御宿主机外部编辑器在落盘瞬间的强插写）。
- 不实现会话分叉（Fork）、对象库 GC 或 WSL2/Docker 命令执行沙箱。

## Decisions

### 1. 数据模型与状态机（SQLite 增量迁移）

新增两张核心表，并在 `messages` 表增加 `changeset_id` 唯一局部索引（严禁将 SQLite 隐式 `rowid` 写入普通索引定义）：

```sql
CREATE TABLE IF NOT EXISTS agent_changesets (
    id TEXT PRIMARY KEY NOT NULL,
    session_id TEXT NOT NULL REFERENCES agent_sessions(id) ON DELETE CASCADE,
    workspace_id TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    status TEXT NOT NULL,                 -- 'pending' | 'committed' | 'discarded'
    revision INTEGER NOT NULL DEFAULT 1,  -- 草稿版本号，防审查与提交/丢弃间 TOCTOU
    summary TEXT NOT NULL DEFAULT '',
    created_by TEXT NOT NULL,
    committed_by TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    committed_at TEXT NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_agent_changesets_one_pending
    ON agent_changesets(session_id) WHERE status = 'pending';
CREATE INDEX IF NOT EXISTS idx_agent_changesets_session
    ON agent_changesets(session_id, updated_at DESC, id DESC);

CREATE TABLE IF NOT EXISTS agent_changeset_items (
    id TEXT PRIMARY KEY NOT NULL,
    changeset_id TEXT NOT NULL REFERENCES agent_changesets(id) ON DELETE CASCADE,
    path TEXT NOT NULL,                   -- 规范化相对路径（保留展示大小写）
    path_key TEXT NOT NULL,               -- safepath.PathKey(path)，大小写无关唯一键
    action TEXT NOT NULL,                 -- 'add' | 'modify' | 'delete'
    base_version INTEGER NOT NULL DEFAULT 0,   -- 新建为 0，修改/删除为主目录首次锁定的正整数版本
    base_sha256 TEXT NOT NULL DEFAULT '',      -- 基线快照 SHA-256（add 为空）
    base_size_bytes INTEGER NOT NULL DEFAULT 0,
    draft_sha256 TEXT NOT NULL DEFAULT '',     -- 草稿快照 SHA-256（delete 为空）
    draft_size_bytes INTEGER NOT NULL DEFAULT 0,
    mime_type TEXT NOT NULL DEFAULT 'text/plain; charset=utf-8',
    summary TEXT NOT NULL DEFAULT '',
    last_run_id TEXT NOT NULL DEFAULT '',
    applied_version INTEGER NOT NULL DEFAULT 0, -- 合入成功后主库真实版本号（delete 记录删除前版本）
    updated_by TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    UNIQUE(changeset_id, path_key)
);
CREATE INDEX IF NOT EXISTS idx_agent_changeset_items_cs
    ON agent_changeset_items(changeset_id, path_key ASC);
```

- **增量迁移**：在 `storage.initialize` 中建表建索引，并在 `migrateMessageMetadata` 中幂等补充 `messages.changeset_id TEXT` 列与唯一局部索引 `idx_messages_changeset_id ON messages(changeset_id) WHERE changeset_id IS NOT NULL`。
- **`storage` 单连接事务原语**：因 `SetMaxOpenConns(1)`，必须在 `storage` 抽出仅收 `*sql.Tx` 且不自行 `BeginTx`/`Commit` 的内部文件提交与软删除辅助函数（`commitFileVersionTx`、`markFileDeletedTx`），供批量合入单事务复用，彻底消除单连接自锁风险。
- **`EnsureDefaultReadme` 防复活**：在 `backend/cmd/server/main.go` 启动初始化默认 `README.md` 前，检查数据库 `files` 表是否已有 `readme.md` 记录（含已软删除记录），若存在则跳过自动重建，避免 Agent/成员删除 `README.md` 后服务重启又自动复活。
- **`AgentSessionRecord` 扩展**：新增 `pendingChangeCount`（整型，默认 0）与 `pendingChangesetId`（字符串，`omitempty`），列表查询一次聚合得出。
- **子集分裂与三态收敛不变量**：
  - 每次真实合入都生成唯一、不可变的 `committed` 变更集记录并绑定频道状态卡。按去重规范化后实际命中条数判断是否全集：全集提交直接将原 `pending` 置为 `committed`；真子集提交在同事务创建新 `committed` 变更集并将选中条目转移过去（严格校验迁移行数等于选中条数），未选条目留在原 `pending` 并递增 `changeset.revision`。
  - 当同路径抵消或单文件撤销清空最后一条待审条目时，自动收敛移除/清理空 `pending` 草稿集使 `pending=null`、`pendingChangeCount=0`，且**仍递增 `agent_sessions.revision`** 通知前端同步。用户显式整包丢弃则将 `pending` 置为 `discarded` 并递增 `agent_sessions.revision`。

### 2. 虚拟叠加层（1A Overlay）与统一安全守卫

- **统一敏感路径守卫**：五工具、草稿化简、Diff、合入共用同一路径策略，逐段将 `strings.HasPrefix(part, ".env")` 纳入屏蔽规则（严格覆盖 `.env`、`.env.*`、`.envrc` 等所有 `.env*` 变体），连同 `.git`、`id_rsa*`、`id_ed25519*`、`*.pem`/`*.key`/`*.p12`/`*.pfx` 全部拒绝。
- **服务端可信会话绑定**：`execution.invoke` 向工具执行器直接传入服务端可信的 `(sessionID, runID, operator)`；草稿写入/删除事务内必须校验该 `runID` 仍处于 `running` 状态，防止迟到或已终止运行污染草稿。人工取消 Run 时保留已完成工具写入的草稿；存在 `scheduled` 预约移交期间允许正在跑的原 Run 继续写草稿，直到 `FinishAgentRun` 自动切权后由新控制者审查合入。
- **统一叠加视图合成器**：
  - 在 `agent` 包中构造统一的 `buildOverlaySnapshot(ctx, sessionID)`，先读取主目录文件树与当前会话 `pending` 条目映射，按 `path_key` 完整合成「主目录可见文件 + `modify` 覆盖（即使主目录已外删仍保留草稿条目便于感知冲突） + `add` 虚拟文件与缺失父目录 - `delete` 墓碑」，**合成后再统一做敏感路径过滤、目录优先大小写无关排序与上限截断**。
  - `list_files`：基于合成树输出（上限 200 项），`add` 条目后缀 ` [草稿: 新增]`，`modify` 条目后缀 ` [草稿: 已修改]`。
  - `read_file`：按 `path_key` 优先查草稿；命中 `delete` 返回「文件已在当前会话草稿中标记删除」；命中 `add`/`modify` 从 `objects.Store` 读正文，并与主库当前记录比对，头行返回：
    - 未过期：`version: v<baseVersion> (draft)`（新建时 `version: v0 (draft)`）
    - 已过期：`version: v<baseVersion> (draft; stale, main is v<currentVersion>)` 并附一行提示「主目录已更新，请先由成员撤销该条草稿后再重读主目录」。
  - `search_files`：遍历同一叠加合成树中的文本文件（`add`/`modify` 从 `objects.Store` 读草稿正文，`delete` 跳过），维持 200 文件 / 2 MiB / 30 命中上限。
- **草稿写/删规则与同路径叠加化简**：
  - 单会话草稿上限 `MaxDraftItemsPerSession = 50`，单文本文件上限 `filesvc.MaxAgentTextBytes`（256 KiB），必须有效 UTF-8 且无 `\x00`。
  - **禁止文件与目录互换（双向祖先冲突检查）**：按规范化 `PathKey` 逐段检查，无论是主目录（含已标删墓碑对应路径）还是当前草稿中，严禁出现“路径 `p` 与其任意祖先或后代一个是文件、一个是目录”的冲突。
  - **`write_file(path, content, expectedVersion, summary)`**：
    1. 校验路径、敏感文件、正文合法性及双向祖先冲突，计算 `draftSHA256` 写入 `objects.Store.Put`。
    2. 无既有草稿条目时：调 `filesvc.InspectForAgent(ctx, p)`（单锁懒同步并按磁盘真实拼写返回状态），校验非目录、若存在则非二进制且 `expectedVersion == currentVersion`；若内容与主目录 `currentSHA256` 完全一致则返回「内容与主目录当前版本一致，未产生草稿变更」；否则写入 `add`/`modify` 并锁定 `base_version`/`base_sha256`/`base_size_bytes`。
    3. 已有草稿条目时：
       - `add`：校验 `expectedVersion == 0`，更新 `draft_sha256` 与摘要。
       - `modify`：校验 `expectedVersion == item.BaseVersion`；若 `draftSHA256 == item.BaseSHA256` 则净变更归零移除条目，否则更新 `draft_sha256`。
       - `delete`（原基线 `base_version = N`）：**统一仅接受 `expectedVersion == N`**（避免 `0` 与 `N` 二义性），且**必须先从 `objects.Store` 复核原 `base_sha256` 为可编辑文本文件（非二进制且 ≤ 2 MiB）**——若原基线为二进制文件直接拒绝（严禁借墓碑覆写二进制）；通过后若 `draftSHA256 == item.BaseSHA256` 则净变更归零移除条目，否则恢复为 `modify` 并保持 `base_version = N`。
  - **`delete_file(path, expectedVersion, summary)`**：
    1. 校验路径与敏感文件屏蔽，参数必填 `path`、`expectedVersion`（`>= 0`），可选 `summary`。
    2. 已有草稿条目时：`add` 校验 `expectedVersion == 0` 直接净变更归零移除；`modify` 校验 `expectedVersion == item.BaseVersion` 转为 `delete`（保留 `base_version`/`base_sha256`，清空 `draft_sha256`）；`delete` 提示已标记删除。
    3. 无既有草稿条目时：调 `filesvc.InspectForAgent(ctx, p)`，校验主目录存在活跃常规文件（非目录、非敏感），校验 `expectedVersion == currentVersion`（必须 `> 0`），记录 `delete` 墓碑（二进制文件允许标删或撤销，绝不允许在草稿中改写为文本）。
  - 静态 `systemPrompt` 更新为 5 个文件工具，说明修改/删除进入会话草稿由成员审查合入，过期草稿需先撤销后再重读主目录新版。

### 3. 单锁批量预检、顺序落盘、最终事务复核与尽力补偿（2B-Overlay）

严守单向锁序 **`filesvc.mu → 短 SQLite tx`**：

1. **锁外参数解析与快照校验**：
   - `operator` 必填；`expectedRevision` 必填（`>= 1`）；`paths` 使用自定义 `OptionalPaths` 类型严格区分三种输入：**省略字段**（全选）、**非空字符串数组**（逐个校验合法路径并禁止重复、规范化为 `path_key`）、**`null` / 空数组 `[]` / 非法或重复路径**（一律 HTTP 400）。
   - 读取目标 `pending` 变更集与条目，先在锁外校验所有待合入 `add`/`modify` 的 `draft_sha256` 字节可读且合法 UTF-8，同时校验所有待 `modify`/`delete` 的回滚基线 `base_sha256` 在 `objects.Store` 中完整存在。
2. **进入 `filesvc.Service.ApplyAgentBatch`（持 `filesvc.mu`）**：
   - **短只读事务预核会话与变更集**：确认 `session` 与 `changeset` 归属正确、状态为 `pending`、变更集 `revision == expectedRevision`、会话 `status == "idle"`、无 `scheduled` 移交、`operator` 为当前 `controller_id` 或工作空间 `owner`，并记录当前 `session.revision` 作为最终复核锚点。若 `changeset.revision != expectedRevision` 返回 `ErrChangesetRevisionMismatch`（409）。
   - **全量预检（仅收集冲突，绝不做 Agent 磁盘写删）**：
     - 打开 `safepath.WorkspaceRoot`，按 `path_key` 升序对每个选中条目逐段确认 Windows 真实目录拼写并执行 `syncSingleFileLocked`（允许 M1 外部改动归档）。
     - 校验基线版本、目录/父路径双向冲突（含主目录与本批内部）、敏感路径、非二进制目标（`modify`）；**遇到目录或父路径冲突也转为该条目的冲突记录继续检查剩余条目**，最终汇总全部 `conflicts[]`。
     - 若 `len(conflicts) > 0`，立即释放 `filesvc.mu` 返回 HTTP 409（保证零 Agent 磁盘落盘、零草稿状态迁移、零频道状态卡）。
   - **顺序落盘与回滚凭证记录**：
     - 写前复核每项目标与原快照完整性；记录每步真实创建的新空父目录列表与已改动文件回滚凭证（`add` 记录待删路径；`modify`/`delete` 记录真实原路径、原 `sha256` 及新写入的 `draft_sha256`）。
     - 依次执行磁盘落盘（`add` 用 `WriteFileExclusive`，`modify` 用 `WriteFileAtomic`，`delete` 用 `Remove`）；任一步 I/O 失败立即中止并进入逆序补偿。
   - **最终单 SQLite 事务强复核与提交**：
     - 开启单个 SQLite 写事务：
       1. **重新复核**：`workspace/session/changeset` 归属、`operator` 仍为合法成员且具备 `controller_id` 或 `owner` 权限、无活跃 `running` Run、无 `scheduled` 移交、`changeset.status == 'pending'`、`changeset.revision == expectedRevision`、`session.revision == precheckSessionRevision`；任意不符直接回滚事务并触发磁盘补偿。
       2. 复用事务内原语 `commitFileVersionTx` / `markFileDeletedTx` 更新 `files`、`file_versions`（`source="agent"`、`created_by=operator`）并递增 `workspaces.revision`。
       3. 若选中条数等于当前 `pending` 全部条数：将原 `pending` 更新为 `committed` 并回填每项 `applied_version`；若为真子集：新建 `committed` 变更集记录并将选中项迁移过去（校验迁移行数等于选中数），原 `pending` 保留未选条目并递增 `changeset.revision`。
       4. 递增 `agent_sessions.revision`。
       5. 若 `session.channel_id != ""`：同事务以最终 `committed.id` 写入 `messages`（`ON CONFLICT(changeset_id) WHERE changeset_id IS NOT NULL DO NOTHING RETURNING id`），仅 `RETURNING` 命中行才返回 `summaryMessage`。
     - 若事务提交失败，在释放 `filesvc.mu` 前执行逆序补偿：仅当磁盘当前状态仍匹配本批写入摘要（避免误伤外部新写入）时恢复原文件或删除新建文件，并按深度倒序清理本批新建的空目录，汇总记录任何补偿错误。
3. **锁外广播**：逐文件发 `file.changed`、发 `agent.changeset.updated`，仅当 `summaryMessage != nil` 时发 `message.created`。

### 4. 服务端行级 Diff 引擎与预算

- 新增纯 Go 模块 `backend/internal/agent/diff.go`，在 SQLite 事务外按 `base_sha256` 与 `draft_sha256` 计算统一行级 Diff（上下文前后 3 行）：
  - 预算保护：单边文本上限 `256 KiB`、单边行数上限 `4000` 行、动态规划状态预算上限 `2,000,000` 步；超限或二进制文件自动降级（`isBinary: true` 或 `truncated: true` + `truncatedReason`），零 CPU 尖刺。

### 5. 跨语言契约（HTTP API / WebSocket / 频道卡片）

#### 数据结构契约
- **`AgentSessionRecord` 追加字段**：`pendingChangeCount: number`、`pendingChangesetId?: string`。
- **`AgentChangesetSummary`**：`id`, `sessionId`, `status` (`"pending"|"committed"|"discarded"`), `revision`, `summary`, `createdBy`, `committedBy?`, `createdAt`, `updatedAt`, `committedAt?`, `addedCount`, `modifiedCount`, `deletedCount`, `staleCount`, `items: AgentChangesetItem[]`。
- **`AgentChangesetItem`**：`id`, `changesetId`, `path`, `action` (`"add"|"modify"|"delete"`), `baseVersion`, `baseSha256?`, `baseSizeBytes`, `draftSha256?`, `draftSizeBytes`, `mimeType`, `summary`, `lastRunId`, `appliedVersion?`, `updatedBy`, `updatedAt`, `stale`, `currentVersion`, `currentUpdatedBy?`, `addedLines`, `deletedLines`。
- **`DiffHunk` / `DiffLine`**：`hunks: [{ oldStart, oldLines, newStart, newLines, lines: [{ type: "context"|"add"|"del", oldLine, newLine, text }] }]`。
- **`AppliedFile`**：`{ path, action: "created"|"updated"|"deleted", version }`。
- **`BatchConflictItem`**：`{ path, action, reason, baseVersion, currentVersion, currentUpdatedBy?, currentUpdatedAt?, message }`，其中 `reason` 枚举为 `"version_mismatch" | "already_exists" | "not_found" | "path_conflict" | "binary_target" | "sensitive_path"`。
- **`AgentChangesetCard`**（挂于 `messageMetadata.changesetCard` 与 `MessageRecord.changesetCard`）：`{ sessionId, sessionTitle, changesetId, committedBy, summary, addedCount, modifiedCount, deletedCount, filePaths }`。

#### HTTP API
| 方法与路径 | 权限 | 请求体 / 查询 | 响应与错误码 |
|---|---|---|---|
| `GET /api/agent/sessions/{id}` | 任意成员 | `?afterEventId=&limit=` | 单只读事务返回 `{ session, runs, events, handoffs, pendingChangeset, changesetHistory, hasMore }`（游标仅截断 `events`） |
| `GET /api/agent/sessions/{id}/changesets` | 任意成员 | 无 | `200 { session, pending, history }`；会话不存在返 404 |
| `GET /api/agent/sessions/{id}/changesets/{changesetId}/diff?path=` | 任意成员 | `path` 必填 | `200 { changesetId, changesetRevision, changesetStatus, item, isBinary, truncated, truncatedReason?, addedLines, deletedLines, hunks }`；跨会话 ID 或条目不存在返 404 |
| `POST /api/agent/sessions/{id}/changesets/{changesetId}/commit` | 控制者或 `owner` | `{ operator, expectedRevision, paths?, summary? }` | `200 { session, committed, pending, appliedFiles, summaryMessage? }`；基线/路径冲突返 `409 { error: { code: "CHANGESET_CONFLICT", message }, conflicts: BatchConflictItem[] }`；审查版本过期返 `409 CHANGESET_REVISION_MISMATCH` |
| `POST /api/agent/sessions/{id}/changesets/{changesetId}/discard` | 控制者或 `owner` | `{ operator, expectedRevision, paths? }` | `200 { session, pending, discardedPaths }`；审查版本过期返 `409 CHANGESET_REVISION_MISMATCH` |

统一错误码：`INVALID_OPERATOR` (400)、`INVALID_REQUEST` (400)、`CHANGESET_EMPTY_SELECTION` (400)、`FORBIDDEN_CHANGESET_ACTION` (403)、`AGENT_SESSION_NOT_FOUND` (404)、`CHANGESET_NOT_FOUND` (404)、`CHANGESET_ITEM_NOT_FOUND` (404)、`CHANGESET_NOT_PENDING` (409)、`CHANGESET_REVISION_MISMATCH` (409)、`CHANGESET_CONFLICT` (409)、`AGENT_RUN_IN_PROGRESS` (409)、`HANDOFF_ALREADY_SCHEDULED` (409)。

#### WebSocket 同步与前端防乱序/防抖
- `agent.run.started`：追加 `"session": session`（含最新 `revision`）。
- `agent.changeset.updated`：`{ sessionId, session, pendingChangeset, committedChangeset?, reason }`，其中 `reason` 为 `"draft_updated" | "committed" | "partial_committed" | "item_discarded" | "discarded"`。
- 前端规则：
  - `session.revision` 严格防回退，检测到跳号或 WS 重连时自动调用 `GET /api/agent/sessions/{id}` 补拉完整审查快照；
  - `changesetHistory` 按 `committed.id` 幂等合并去重（防止并发移交导致后到事件丢历史）；
  - 收到 `file.changed` 时：对左侧文件树刷新做 120ms 防抖合并（防 50 文件合入风暴），同时使当前会话 `pendingChangeset` 的 `stale` 状态与已打开 Diff 缓存失效并轻量重拉；
  - 前端 API 客户端扩展解析复数 `conflicts[]` 并结构化展示每条冲突原因。

### 6. Mock 演示流适配
- 多文件演示触发词（如包含「变更集」「多文件」「草稿审查」）**优先级高于**通用「笔记/报告/生成/写入」，一次 Run 确定性完成：`add docs/summary.md`、`modify README.md`，以及若工作区存在 `docs/temp.txt` 则调用 `delete_file` 标记删除。
- 原有笔记演示路径适配 `list_files` 的 `[草稿: ...]` 后缀与 `read_file` 的 `version: vN (draft...)` 头行解析，避免匹配失效。

## Risks / Trade-offs

- **[Risk] Windows 进程外写者占用或进程强杀时无法达到跨进程数据库级 ACID** → **Mitigation**: 明确界定进程内单锁 + 全量预检 + 失败尽力逆序补偿边界；写前验快照完整、补偿前核对摘要、异常记录明确错误；重启后 M1 懒同步自动纳管真实磁盘状态。
- **[Risk] 单文件过大或行数极多导致行级 Diff 阻塞** → **Mitigation**: Diff 在事务外计算，施加 256 KiB / 4000 行 / 200 万步预算硬上限，超限自动降级摘要。
- **[Risk] 丢弃草稿后 `data/objects/` 留存少量未引用快照** → **Mitigation**: 对象库不可变且单文件 ≤ 256 KiB，MVP 阶段保留快照确保绝不误删他处复用对象，后续按需引入离线 GC。

## Migration Plan

- 纯增量 SQLite 迁移（新建两表与索引 + `messages.changeset_id` 幂等补列与唯一局部索引），兼容既有 `data/codo.db` 无需删库。
- `EnsureDefaultReadme` 增加软删除存在检查，向后兼容全新空目录初始化。
