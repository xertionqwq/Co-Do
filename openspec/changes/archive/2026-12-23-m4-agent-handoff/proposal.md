# Proposal: M4 Agent 会话接管（Handoff）与审批

## Why

M3 已实现多人实时围观同一个 Agent 会话，但控制权仍停留在初始创建者手中：一旦原控制者临时离开或需要交由队友继续完善工作，其他成员只能重新开一个空白会话并反复解释背景。M4 引入会话控制权移交（Handoff）、多申请审批、离线/管理员防死锁接管以及运行中软交接，让团队真正跑通「张三启动 → 移交或离线 → 李四接管原会话无缝续跑」的核心协作闭环。

## What Changes

- **双向流转与审批机制（方案 1A）**：
  - **主动移交（`transfer`）**：当前控制者可直接指定另一位成员接手控制权，无需对方二次确认。
  - **申请接管与审批（`request`）**：非控制者可发起接管申请并附简短原因；允许多个成员同时保有各自唯一一条待审批申请，原控制者可查看列表并点同意或拒绝，申请人可在审批前主动撤回。
  - **防死锁兜底（`takeover_offline` / `takeover_owner`）**：原控制者离线且超过短暂离线宽限期（基于 M2 WebSocket Presence，且已过服务启动保护期、接管者本人在线）时，任意在线成员可直接接管回本人；工作空间管理员（`owner`）在原控制者在线未响应时亦可强制收回或转交控制权。
- **运行中软交接（方案 2A）**：
  - 会话处于空闲态（`idle`）时，获批或放行的移交立即切换 `controllerId`（`applied`）。
  - 会话处于运行中（`running`）时，先登记唯一一条绑定当前活跃 `scheduled_run_id` 的已批准待生效记录（`scheduled`），绝不强行中断正在进行的推理或工具执行；待对应 Run 到达任意终态（`completed`/`failed`/`canceled` 或崩溃重启恢复）时，由同一数据库事务自动切换控制权并广播全员；`CancelRun` 仅发停止信号，不自行切权。
- **并发互斥、版本防乱序与失效反馈**：
  - 同一会话一旦有某项移交被预约（`scheduled`）或生效（`applied`），同一事务将其余 `pending` 申请自动置为 `superseded`（已失效），通过 WebSocket 即时通知相关申请人「控制权已移交，原申请已失效」。
  - 会话引入单调递增 `revision`，防止 WS 与 HTTP 响应乱序导致前端控制权回退；同时修复前端群聊已确认游标，防止断线重连跳过移交卡。
- **换人上下文感知与轻量频道通知**：
  - 后续向模型构建上下文时，先过滤残缺轮次，再用结构化服务端元信息分隔标注当前发言人及换人提示（不可作为工具授权依据，且字节计入 48 KiB 预算），同时保持静态 `systemPrompt` 不变。
  - 每次控制权真实生效切换（`applied`）时，在同一事务内向关联频道写入唯一一条轻量「控制权移交」状态卡片并通过既有 `message.created` 事件广播（不将待审批/拒绝/撤回记录刷入群聊）。
- **明确不做（留待后续迭代）**：
  - 暂不实现会话分支（Fork）、工作空间管理员头衔转让、跨进程 SQLite 文件锁、Agent 隔离工作副本与 ChangeSet 审查（M5）、`.docx`/`.pdf` 解析或上下文摘要压缩。
  - 备注：M2/M4 身份切换仍属本地模拟身份（客户端自报 `operator`），真实账户鉴权留待后续用户系统迭代。

## Capabilities

### New Capabilities
- `agent-handoff`: 提供 Agent 会话控制权的主动移交、多申请并存审批、离线宽限与管理员防死锁接管、Run 运行中软交接自动生效、并发互斥失效广播、换人上下文标注与频道轻量移交通知卡。

### Modified Capabilities
<!-- 无既有主规格需求变更；既有 agent-runtime 保持按 controllerId 鉴权语义不变 -->

## Impact

- **后端**：
  - `backend/internal/realtime`：扩展线程安全的 Presence 原子只读快照、成员离线宽限期与服务启动保护期检查。
  - `backend/internal/storage`：增量给 `agent_sessions` 新增 `revision`、新建 `agent_handoff_requests` 表（含 `scheduled_run_id`、防重复 `pending` 与单 `scheduled` 部分唯一索引）、增量迁移 `messages.handoff_id` 唯一防重索引并扩展 `MessageRecord.HandoffCard` 与 `FinishAgentRunResult`。
  - `backend/internal/agent`：注入 `PresenceChecker` 与成员名称解析，扩展移交服务编排、终态写库有界重试、WS 广播（`agent.handoff.updated` + 复用 `message.created`）与 `context.go` 换人结构化标注。
  - `backend/internal/httpapi` & `backend/cmd/server/main.go`：装配 Presence、扩展 `GET /api/agent/sessions/{id}` 返回 `handoffs`、新增 3 条移交路由并将 `httpapi/httpapi.go` 健康版本升至 `0.5.0-m4`。
- **前端**：
  - 扩展 `api/client.ts`、`api/wsClient.ts`、`App.tsx`（含 `revision` 乱序防护与群聊确认游标修复）、`FileTreeSidebar.tsx`、`ChatWorkspace.tsx`、`AgentWorkspace.tsx`。
