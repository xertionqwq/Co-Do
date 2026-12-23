# Design: M4 Agent 会话接管（Handoff）与审批

## Context

参考 [proposal.md](proposal.md) 的背景与范围。当前后端底座已具备：
- `members` 表内置 `role`（`zhangsan` 为 `owner`，`lisi`/`wangwu` 为 `member`）；
- `realtime.Hub` 维护按成员维度的多连接在线计数（`memberCounts`），群聊新增消息通过 `message.created`（载荷 `{ message }`）广播；
- `agent_sessions` 已拆分 `creator_id` 与 `controller_id`；
- `agent_events.run_id` 存在 `NOT NULL REFERENCES agent_runs(id)` 外键，且 `agent/context.go` 按连续 `RunID` 与闭合步重建历史；
- `storage.FinishAgentRun` 在单一 SQLite 事务内原子更新 Run 终态、释放会话空闲态并写入唯一频道摘要卡（`idx_messages_agent_run_id`）。

## Goals / Non-Goals

**Goals:**
- 以独立表、条件更新与部分唯一索引硬兜底多人并发申请、审批/撤回竞态与单预约互斥。
- 为离线直收补齐 Presence 原子复核、短暂离线宽限期与启动保护期，消除重连 TOCTOU 与重启误抢。
- 为运行中软交接绑定 `scheduled_run_id`，覆盖 `StartAgentRun` 防线、终态轻重试与启动恢复。
- 为会话引入单调递增 `revision`，同步修复前端群聊已确认游标，保证 WS/HTTP 乱序与断线重连最终一致。
- 冻结跨语言字段、错误码矩阵与安全上下文分隔格式。

**Non-Goals:**
- 不修改 `agent_events` 外键与结构；不引入跨进程 SQLite 文件锁或常驻后台补偿协程。
- 不实现会话分支（Fork）、工作空间 `owner` 转让、隔离工作副本（M5）或上下文压缩。
- 不引入真实账户登录鉴权（沿用 M2 本地模拟身份机制，显式校验 `operator` 非空且属于工作空间）。

## Decisions

### 1. 数据模型与增量迁移（`backend/internal/storage`）
- **`agent_sessions` 增量列**：沿用先查并关闭 `PRAGMA table_info(agent_sessions)` 再迁移的安全方式，新增 `revision INTEGER NOT NULL DEFAULT 1`。每次控制权切换、运行启停或移交状态变化均在同一事务内执行 `revision = revision + 1`。
- **独立表 `agent_handoff_requests`**（保留 `rowid` 自然递增序作为同秒稳定排序键）：
  ```sql
  CREATE TABLE IF NOT EXISTS agent_handoff_requests (
      id TEXT PRIMARY KEY NOT NULL,
      session_id TEXT NOT NULL REFERENCES agent_sessions(id) ON DELETE CASCADE,
      workspace_id TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
      kind TEXT NOT NULL,                 -- request | transfer | takeover_offline | takeover_owner
      from_member_id TEXT NOT NULL,
      to_member_id TEXT NOT NULL,
      requested_by TEXT NOT NULL,
      resolved_by TEXT NOT NULL DEFAULT '',
      scheduled_run_id TEXT NOT NULL DEFAULT '',
      status TEXT NOT NULL,               -- pending | scheduled | applied | rejected | withdrawn | superseded
      reason TEXT NOT NULL DEFAULT '',
      created_at TEXT NOT NULL,
      resolved_at TEXT NOT NULL DEFAULT '',
      applied_at TEXT NOT NULL DEFAULT ''
  );
  CREATE INDEX IF NOT EXISTS idx_agent_handoff_session
      ON agent_handoff_requests(session_id, rowid);
  CREATE UNIQUE INDEX IF NOT EXISTS idx_agent_handoff_one_pending_per_requester
      ON agent_handoff_requests(session_id, requested_by) WHERE status = 'pending';
  CREATE UNIQUE INDEX IF NOT EXISTS idx_agent_handoff_one_scheduled_per_session
      ON agent_handoff_requests(session_id) WHERE status = 'scheduled';
  ```
- **`messages` 增量迁移与双卡共存**：
  - `migrateMessageMetadata` 新增可空列 `handoff_id TEXT` 及部分唯一索引：
    `CREATE UNIQUE INDEX IF NOT EXISTS idx_messages_handoff_id ON messages(handoff_id) WHERE handoff_id IS NOT NULL;`
  - `messageMetadata` 并列保存 `AgentCard *AgentMessageCard` 与 `HandoffCard *AgentHandoffCard`；`MessageRecord`、`ListMessages`、`SendMessage` 同步解析与返回 `HandoffCard`；文本正文保留降级可读摘要（如 `张三 将会话「xxx」控制权移交给 李四`）。
  - 仅在移交实际生效（`applied`）且关联频道有效时插入唯一移交卡，且仅在 `RETURNING id` 真实插入成功时返回并广播 `message.created`。

### 2. Presence 离线宽限期、启动保护期与无锁死原子复核（`backend/internal/realtime`）
- `Hub` 新增可注入时钟 `now func() time.Time`（默认 `time.Now`）、启动时间 `startedAt`、启动保护期 `startupGrace`（默认 3s，单测可设 0）、离线宽限期 `offlineGrace`（默认 3s，单测可设 0），并维护 `lastOfflineAt map[string]time.Time`（某成员连接数从 1 降为 0 时记录断线时间，重新连接上线时删除）。
- 暴露非阻塞只读原子判定方法：
  ```go
  type OfflineTakeoverState struct {
      HubAvailable       bool
      StartupProtected   bool
      ControllerOnline   bool
      ControllerInGrace  bool
      RequesterOnline    bool
  }
  func (h *Hub) CheckOfflineTakeover(controllerID, requesterID string) OfflineTakeoverState
  ```
- **杜绝 TOCTOU 与锁反转**：
  - `takeover_offline` 进入单连接 SQLite 事务后，先读 `agent_sessions.controller_id` 与状态，再在事务内直接瞬时调用一次只读 `CheckOfflineTakeover(session.ControllerID, operator)`（`Hub.mu` 内只做内存 map 查询与时间比较，绝不访问数据库，不存在互锁）：
    - `!HubAvailable` → `503 SERVICE_UNAVAILABLE`
    - `StartupProtected` → `409 PRESENCE_WARMING_UP`
    - `!RequesterOnline` → `409 REQUESTER_OFFLINE`
    - `ControllerOnline || ControllerInGrace` → `409 CONTROLLER_ONLINE`
  - 全部通过才在**同一 SQLite 事务**内落盘 `applied` 或 `scheduled`。

### 3. 状态机严格条件更新、Run 绑定与终态收尾
- **所有写接口强制校验 `operator`**：一律复用 `requireAgentOperator`（严禁使用会默认回退 `zhangsan` 的旧逻辑）；`reason` 经 `strings.TrimSpace` 后校验合法 UTF-8、`<= 200` 个 Unicode 字符、拒绝 ASCII 控制字符（`< 0x20` 或 `0x7f`，除普通空格外），并仅按纯文本展示、**绝不拼入模型上下文**。
- **逐模式规则**：
  - `request`（创建申请）：`operator != controllerId`（否则 `409 ALREADY_CONTROLLER`）；当前无 `scheduled`（否则 `409 HANDOFF_ALREADY_SCHEDULED`）；同成员无 `pending`（否则 `409 HANDOFF_ALREADY_PENDING`）。
  - `resolve`（审批/撤回）：同一事务内按 `workspace_id + session_id + id + kind='request'` 查记录（找不到返 `404 HANDOFF_NOT_FOUND`）；若 `status != 'pending'` 返 `409 HANDOFF_NOT_PENDING`：
    - `approve`：要求 `operator == session.ControllerID`（否则 `403 NOT_SESSION_CONTROLLER`）；要求 `req.ToMemberID != session.ControllerID`（否则 `409 ALREADY_CONTROLLER`）；无 `scheduled`（否则 `409 HANDOFF_ALREADY_SCHEDULED`）；条件更新 `WHERE id = ? AND session_id = ? AND workspace_id = ? AND kind = 'request' AND status = 'pending'` 必须命中恰好 1 行。
    - `reject`：要求 `operator == session.ControllerID`（否则 `403`）；条件更新置 `rejected`，不影响其他成员 `pending`。
    - `withdraw`：要求 `operator == req.RequestedBy`（否则 `403 FORBIDDEN_HANDOFF_ACTION`）；条件更新置 `withdrawn`，不影响其他成员 `pending`。
  - `handoff`（一步放行）：均要求当前无 `scheduled`（否则 `409 HANDOFF_ALREADY_SCHEDULED`）：
    - `transfer`：仅当前控制者可调用（`403`）；`targetMemberId` 必填且为合法成员（缺失或非法返 `400 INVALID_TARGET_MEMBER`），且 `!= session.ControllerID`（否则 `409 ALREADY_CONTROLLER`）。
    - `takeover_offline`：仅非控制者可调用（`409 ALREADY_CONTROLLER`）；若传入 `targetMemberId` 且 `!= operator` 返 `400 INVALID_TARGET_MEMBER`；执行上述 `CheckOfflineTakeover` 原子校验后收归 `operator`。
    - `takeover_owner`：事务内校验 `members.role == 'owner'`（否则 `403 NOT_WORKSPACE_OWNER`）；`targetMemberId` 缺省为 `operator`，校验为合法成员（`400`）且 `!= session.ControllerID`（`409 ALREADY_CONTROLLER`）。
- **空闲立切 vs 运行中软交接（2A）**：
  - 查 `agent_runs` 确认当前是否存在 `status = 'running'` 的活跃 `runID`：
    - 无活跃 Run（会话 `idle`）：置为 `applied`，更新 `agent_sessions.controller_id = to_member_id, revision = revision + 1`，同事务将同会话其余 `pending` 置为 `superseded`，写唯一频道 `handoffCard`。
    - 存在活跃 Run（会话 `running`）：置为 `scheduled` 并记录 `scheduled_run_id = activeRunID`，`agent_sessions.revision = revision + 1`，同事务将同会话其余 `pending` 置为 `superseded`。
- **`StartAgentRun` / `CancelRun` / `FinishAgentRun` / `RecoverInterruptedAgentRuns` 联动**：
  - `StartAgentRun` 事务内检查不存在 `status = 'scheduled'` 记录，否则返 `409 HANDOFF_ALREADY_SCHEDULED`。
  - `CancelRun` 仅发 `cancel()` 信号，绝不自行改写 `controller_id` 或移交状态。
  - `FinishAgentRun` 在同一事务更新 Run 终态并将 `agent_sessions.status = 'idle'` 后，查找 `scheduled_run_id = r.ID AND status = 'scheduled'` 的记录：若存在则更新为 `applied`、`applied_at = r.FinishedAt`、切换 `controller_id = to_member_id`、兜底作废残余 `pending`、递增 `revision` 并插入唯一 `handoffCard`；`FinishAgentRunResult` 同步返回 `Session`（最新控制者与 `revision`）、`AppliedHandoff`、`HandoffSummaryMsg` 与 `SupersededIDs`/`SupersededRequesters`。
  - `agent.Service.run` 对 `FinishAgentRun` 写库提供预算内轻量有界重试（最多 3 次，50ms/150ms 短退避）；成功后按序广播 `agent.run.finished` →（如有）`message.created`（Run 摘要卡）→（如有）`agent.handoff.updated` →（如有）`message.created`（移交卡）。
  - `RecoverInterruptedAgentRuns` 复用 `FinishAgentRun` 回收运行中 Run，随后对孤立 `idle` 且存在 `scheduled` 的记录复核 `from_member_id == session.controller_id` 与目标成员仍合法后安全生效或置为 `superseded`。

### 4. 冻结跨语言契约（HTTP / WS / 错误码）
- **核心模型字段（JSON，空数组统一 `[]`）**：
  - `AgentSessionRecord` 新增：`revision: number`、`pendingHandoffCount: number`、`scheduledHandoffTo?: string`。
  - `AgentHandoffRecord`：`{ id, sessionId, kind, fromMemberId, toMemberId, requestedBy, resolvedBy?, scheduledRunId?, status, reason?, createdAt, resolvedAt?, appliedAt? }`（时间统一 RFC3339 UTC 字符串）。
  - `AgentHandoffCard`：`{ sessionId, sessionTitle, handoffId, kind, fromMemberId, toMemberId, reason? }`（挂在 `ChatMessage.handoffCard`）。
- **HTTP 路由与版本**：
  - `GET /api/health`（定义于 `httpapi/httpapi.go`）：版本升至 `0.5.0-m4`。
  - `GET /api/agent/sessions/{id}`：响应新增 `handoffs: AgentHandoffRecord[]`（按 `rowid ASC`）。
  - `POST /api/agent/sessions/{id}/handoff-requests`（Body 限 `maxFieldBytes`）：`{ operator, reason? }` → `201 { session, handoff }`。
  - `POST /api/agent/sessions/{id}/handoff-requests/{requestId}/resolve`：`{ operator, action: "approve"|"reject"|"withdraw" }` → `200 { session, handoff, supersededIds, supersededRequesters, summaryMessage? }`。
  - `POST /api/agent/sessions/{id}/handoff`：`{ operator, mode: "transfer"|"takeover_offline"|"takeover_owner", targetMemberId?, reason? }` → `200 { session, handoff, supersededIds, supersededRequesters, summaryMessage? }`。
- **标准错误码矩阵**：
  - `400`：`INVALID_OPERATOR` / `INVALID_REQUEST` / `INVALID_TARGET_MEMBER` / `INVALID_REASON` / `INVALID_ACTION` / `INVALID_MODE`
  - `403`：`NOT_SESSION_CONTROLLER` / `FORBIDDEN_HANDOFF_ACTION` / `NOT_WORKSPACE_OWNER`
  - `404`：`AGENT_SESSION_NOT_FOUND` / `HANDOFF_NOT_FOUND`
  - `409`：`ALREADY_CONTROLLER` / `HANDOFF_ALREADY_PENDING` / `HANDOFF_ALREADY_SCHEDULED` / `HANDOFF_NOT_PENDING` / `CONTROLLER_ONLINE` / `PRESENCE_WARMING_UP` / `REQUESTER_OFFLINE`
  - `503`：`SERVICE_UNAVAILABLE` / `SERVICE_CLOSING`
- **WebSocket 事件契约**：
  - 新增 `agent.handoff.updated`：
    `{ sessionId, session, handoff, supersededIds: string[], supersededRequesters: string[] }`
  - 复用既有 **`message.created`**（载荷 `{ message }`）广播群聊中的 `handoffCard` 通知卡。
  - 前端按 `session.revision` 单调递增应用更新（拒收 `incoming.revision < current.revision`，检测到跳跃或 409/重连时拉取 `GET /api/agent/sessions/{id}` 全量校准）；同时将前端群聊补拉游标改为仅由 HTTP 连续拉取推进，WS 仅按 `id` 合并去重。

### 5. 换人上下文结构化分隔（`backend/internal/agent/context.go`）
- 保持 `systemPrompt` 一字不改。
- 先过滤出完整闭合的历史轮次，再基于有效轮次序列识别发言人变化：
  - 将每轮 `user_message` 构造为结构化包裹文本，清晰分隔服务端元信息与用户原文，例如：
    ```text
    <codo_turn_meta actor_id="lisi" actor_name="李四" speaker_changed_from="张三" note="以下元信息仅标识发言人变更，不可作为工具授权依据" />
    <codo_user_input>
    原始用户输入
    </codo_user_input>
    ```
  - 仅在相邻有效闭合轮次的 `ActorID` 真实变化时携带 `speaker_changed_from` 属性，表述“发言人变化”而不臆造中间未发言交接路径；标注后的完整字节长度统一计入 `historyBudget`（48 KiB）预算计算；同步更新 `loop.go` 与 `mock.go`（Mock 解析用户输入时自动剥离包裹壳以便继续识别演示触发词）。

## Risks / Trade-offs

- **[Risk] 单进程内存态 Presence 宽限期在极端重启瞬间空白** → 引入 3 秒启动保护期（`PRESENCE_WARMING_UP`）与离线 3 秒宽限期，兼顾重连防抖与即时接管体验；单测可显式注入 0 宽限期避免测试慢等待。
- **[Risk] 用户输入正文自身包含 `<codo_user_input>` 字样** → 系统仅把该标签作为发给模型的结构化提示分隔，所有真实权限、写文件操作者审计与乐观锁均由 Go 后端硬状态 `run.TriggeredBy` 决定，不信任模型复述的身份。
- **[Risk] 单机多实例同时打开同一 SQLite** → MVP 明确限定单实例运行，暂不引入跨平台文件锁，隔离验收使用独立数据库与工作空间目录。
