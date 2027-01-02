# Design

## Context

详见 [proposal.md](proposal.md) 动机。仓库使用单连接 SQLite（`MaxOpenConns(1)` + WAL + 外键开启），`agent_sessions` 已有 `status`（`idle`/`running`）与 `revision` 字段；`agent.Service` 已有按会话串行化的 `reserve(ctx, sessionID)` 占位闸门（附带 `wg.Add(1)`）；前端 `App.tsx` 按 `session.revision` 防旧快照回写，会话侧栏位于 `FileTreeSidebar.tsx`。

## Goals / Non-Goals

**Goals:**
- 以正交可空时间戳（`archived_at`、`deleted_at`）实现只读归档/恢复与墓碑软删除，所有实际生命周期变更唯一递增一次 `revision` 并更新 `updated_at`。
- 用受控同步占位 helper 复用 `reserve` 并保证释放顺序与 `wg.Done()` 唯一性，在 SQLite 单事务内终局裁决并发冲突。
- 固定前后端 HTTP / WS 协议、状态矩阵、错误码优先级，并在前端补齐页面内存墓碑、`scope=all` 全量收敛、关联状态版本门控与安全卡片导航。

**Non-Goals:**
- 不做回收站/软删恢复；不回刷历史 `messages.meta_json` 标题；不做 `data/objects/` 物理 GC；不做批量管理；不给换模型/Handoff/审查/取消加 `reserve`；不建额外生命周期组合索引；不持久化浏览器删除墓碑；不做强制丢弃 `pending` 草稿（遵循方案 1A）。

## Decisions

### 1. 数据模型、幂等迁移与公共查询边界
- 在 `storage.go` `initialize()` 同一迁移事务中通过 `tableColumns` 分别检测并幂等添加：`ALTER TABLE agent_sessions ADD COLUMN archived_at TEXT`、`ALTER TABLE agent_sessions ADD COLUMN deleted_at TEXT`（默认 SQL `NULL`）。恢复归档时必须写 SQL `NULL`（严禁空串）。
- `AgentSessionRecord` 新增 `ArchivedAt string \`json:"archivedAt,omitempty"\``。
- `agentSessionsSQL` 同步在 `SELECT` 中增加 `COALESCE(s.archived_at, '')`（同步调整 `scanAgentSession`），并在 `WHERE` 中**仅追加** `AND s.deleted_at IS NULL`；`archived_at` 筛选仅在 `ListAgentSessions(ctx, workspaceID, scope)` 中按 `scope` 追加（`active` 加 `AND s.archived_at IS NULL`，`archived` 加 `AND s.archived_at IS NOT NULL`，`all` 不额外过滤）。

### 2. 状态转换矩阵、版本号与错误码契约（Go / TS 严格对齐）

#### 2.1 状态允许矩阵（假定基础参数、权限、乐观锁均合法）
| 操作 | 活跃空闲 | 活跃运行中 | 已归档 | 已软删 | 成功后 `revision` / `updated_at` |
| :--- | :--- | :--- | :--- | :--- | :--- |
| 详情、事件回放、已提交 Diff | 允许 | 允许 | 允许 | 404 | 不变 |
| 启动 Run / 手动压缩 | 允许 | 409 | 409 | 404 | Run 正常逻辑 |
| 取消 Run（`CancelRun`） | 幂等返回 | 取消运行 | 409 | 404 | 不变 / 终态逻辑 |
| 切换模型 | 允许 | `next_run` | 409 | 404 | +1 / 更新 |
| Handoff 申请/审批/直接移交 | 允许 | 预约规则 | 409 | 404 | +1 / 更新 |
| 草稿审查（Commit/Discard） | 允许 | 409 | 409 | 404 | +1 / 更新 |
| 重命名（实际改名 / 同名幂等） | 允许 | 允许 | 409 | 404 | 改名 +1 更新 / 同名不变 |
| 归档 | 无预约与草稿时允许 | 409 | 409 | 404 | +1 / 更新 |
| 恢复 | 409 | 409 | 允许 | 404 | +1 / 更新 |
| 软删除 | 无预约与草稿时允许 | 409 | 无预约与草稿时允许 | 404 | +1 / 更新 |

#### 2.2 HTTP 契约与严格参数校验
| 接口 | 入参 | 成功响应 |
| :--- | :--- | :--- |
| `GET /api/agent/sessions` | query `scope=active\|archived\|all`（省略默认 `active`，非法返 `400 INVALID_REQUEST`） | `200 { sessions }` |
| `PATCH /api/agent/sessions/{id}` | JSON `{ operator, title, expectedRevision }`（复用严格 UTF-8/代理项校验） | `200 { session, changed }` |
| `POST /api/agent/sessions/{id}/archive` | JSON `{ operator, expectedRevision }` | `200 { session, supersededHandoffIds, supersededHandoffRequesters }` |
| `POST /api/agent/sessions/{id}/restore` | JSON `{ operator, expectedRevision }` | `200 { session }` |
| `DELETE /api/agent/sessions/{id}` | Query `?operator=<id>&expectedRevision=<n>`（`url.ParseQuery` 严格单值，重复键返 `400 INVALID_REQUEST`，缺/空 `operator` 返 `400 INVALID_OPERATOR`，缺/非正整数/溢出 `expectedRevision` 返 `400 INVALID_REVISION`） | `200 { deleted: true, sessionId, revision, deletedAt, supersededHandoffIds, supersededHandoffRequesters }` |

- **重命名标题校验**：原始字符串必须为合法 UTF-8、无非法代理项且不含任何控制字符（`unicode.IsControl(r)`）；随后 `strings.TrimSpace` 后长度须为 `1..64` 个 Unicode rune，违规返 `400 INVALID_TITLE`。
- **单事务校验顺序（固定）**：`isClosing()`（503）→ 基础入参（400）→ 获取同步占位 → 成员存在（400）→ 读取未软删会话（404 `AGENT_SESSION_NOT_FOUND`）→ 权限 `operator == controller_id || role == 'owner'`（403 `FORBIDDEN_SESSION_ACTION`）→ 乐观锁 `revision == expectedRevision`（409 `AGENT_SESSION_CHANGED`，错误文案泛化为通用会话版本冲突提示）→ 生命周期与业务冲突：
  - 重命名：已归档返 `409 AGENT_SESSION_ARCHIVED` → 同名直接返回 `changed: false`（不改 `revision`/`updated_at`、不广播）。
  - 归档：已归档返 `409 AGENT_SESSION_ARCHIVED` → `scheduled` Handoff（`409 HANDOFF_ALREADY_SCHEDULED`）→ `running` Run（`409 AGENT_RUN_IN_PROGRESS`）→ 存在 `status='pending'` 的 `agent_changesets` 行（`409 AGENT_PENDING_CHANGESET`，直接按表存在性判断而非仅看计数）。
  - 恢复：未归档返 `409 AGENT_SESSION_NOT_ARCHIVED`。
  - 软删除：`scheduled` Handoff → `running` Run → `pending` ChangeSet（允许对已归档会话直接软删）。

### 3. 并发闸门、事务拆分与全写入口护栏
- **受控同步占位 helper**：在 `agent.Service` 抽取仅供同步生命周期操作使用的 `withSessionReservation(ctx, sessionID, fn)`：仅在 `reserve` 成功后注册唯一一次 `defer`（先 `releaseStarting(sessionID)`，再 `wg.Done()`）；绝不注册到 `activeRuns`，绝不在持有 `lifecycleMu` 时做 I/O 或广播。事务提交后、释放占位前执行 `s.reads.forgetSession(sessionID)`（重命名与恢复不清理缓存）。
- **独立 Handoff 失效函数**：从 `handoff.go` 抽出 `supersedePendingHandoffsTx(ctx, tx, workspaceID, sessionID, operator, now)`，不复用会再次推进版本并重读会话的 `advanceSession`/`updateHandoffSession`。软删使用 `UPDATE ... SET deleted_at=?, updated_at=?, revision=revision+1 ... RETURNING revision` 直接取得新版本。
- **全写入口与模型解析前移**：
  - `StartRun` 获取 `snapshot` 后先判 `snapshot.ArchivedAt != ""` 返 `ErrAgentSessionArchived`（优先于 `resolveSnapshot` 的 `503`），并在事务内复核；
  - `UpdateSessionModel` 先确认会话未软删（404）且未归档（409），活跃会话继续保持原有未知模型 `400`、缺密钥 `503`、运行中 `next_run` 行为；
  - `GetAgentRunController` 补充读取会话 `archived_at`/`deleted_at`，使 `CancelRun` 对已软删返 `404 AGENT_SESSION_NOT_FOUND`、已归档返 `409 AGENT_SESSION_ARCHIVED`（不给 `CancelRun` 加 `reserve`）；
  - `checkRunStart`、`handoffSession`、`checkReview` 统一拦截 `ArchivedAt != ""`；`SaveAgentDraft` SQL 追加 `AND a.archived_at IS NULL AND a.deleted_at IS NULL`；
  - `recoverOrphanHandoffs` 过滤 `deleted_at IS NULL AND archived_at IS NULL`；`FinishAgentRun` 若遇到异常的已删会话行安全收尾 Run 而不因重读墓碑回滚导致启动失败。

### 4. WebSocket 载荷兼容与前端状态收敛（方案 2A）
- **WS 事件兼容**：
  - 换模型广播保持原有 `{ sessionId, session, effectiveOn }` 不变（兼容既有 `DeepEqual` 测试）；
  - 重命名 / 归档 / 恢复广播 `agent.session.updated`：`{ sessionId, session, reason: "renamed"|"archived"|"restored", supersededHandoffIds?, supersededHandoffRequesters? }`；
  - 软删除广播 `agent.session.deleted`：`{ sessionId, deletedBy, deletedAt, revision, supersededHandoffIds, supersededHandoffRequesters }`。
- **前端内存墓碑与全量收敛（`App.tsx`）**：
  - 页面生命周期内维护 `deletedSessionIdsRef: Set<string>`，收到 `agent.session.deleted`、`DELETE` 成功或明确 `404 AGENT_SESSION_NOT_FOUND` 时登记墓碑并清理全部会话关联状态 map；所有写路径统一拒收墓碑会话。
  - `refreshAgentSessions()` 请求 `GET /api/agent/sessions?scope=all` 并附带递增序号，在首次加载、WS `connected` 与断线重连时收敛移除服务端已不存在的会话（保留请求发出后新建会话，请求失败不清空）。
  - 关联状态门控：`applyHandoffMutation`、`handleCommitChangeset`、`handleDiscardChangeset` 等受 `revision >= existingRev` 保护（保留同版本互补信息）；迟到 `startAgentRun` 202 不把已归档/已删/已有更终态 Run 的会话改回 `running`。
  - 归档收到 `supersededHandoffIds` 时更新本地申请态并按需刷新 Handoff，区分归档/删除提示文案；不强制把文件/群聊标签下的用户切走。
- **UI 组件与安全卡片导航**：
  - `FileTreeSidebar.tsx`：侧栏提供「活跃 / 已归档」切换与每条会话操作入口（重命名、归档/恢复、删除）；确认弹窗/重命名绑定打开时的 `{ sessionId, operator, expectedRevision }`，身份切换或会话版本变更时立即失效提示。
  - `AgentWorkspace.tsx` & `ChangesetReviewPanel.tsx`：独立派生 `isArchived`、`canWrite`、`canManageLifecycle`（不篡改 `isController`），归档时展示只读横幅、自动收起移交面板、禁用全部业务写操作并保留回放与已提交 Diff。
  - 群聊历史卡片四类入口共用 `onOpenAgentSession`：先查内存墓碑 → 先请求首屏详情 → 遇 `404` 登记墓碑并弹 Toast 提示、**不切换标签且保留未发送群聊草稿**；成功且导航序号仍为最新时再切视图并续拉分页。

## Risks / Trade-offs

- **旧单测断言 `ErrAgentSnapshotChanged` 文案** → 修改文案时核对现有测试并在必要时保持兼容或同步更新断言。
- **单连接 SQLite 事务内重入死锁** → 所有存储层生命周期事务严格只使用传入 `tx`，严禁在事务内调用会新开查询/事务的 `Store` 方法。
- **合入落盘与并发丢弃+删除交错** → 依赖 `checkReview` 最终事务校验失败触发既有文件补偿，通过确定性并发单测验证零半写入与零错误卡片。
