# Tasks: M4 Agent 会话接管（Handoff）与审批

## 1. 在线宽限检查与 SQLite 移交持久化地基

- [x] 1.1 在 `internal/realtime` 新增线程安全、非阻塞的 `CheckOfflineTakeover(controllerID, requesterID string)`（含可注入时钟、启动保护期、成员离线宽限期与 Hub 关闭检测）并补齐单测（验证：`go test -count=1 ./internal/realtime` 通过，覆盖多连接上线、断线宽限期内拒绝、过宽限期放行、重连清零宽限期、启动保护期与 Hub 关闭拦截）。
- [x] 1.2 在 `internal/storage` 增量迁移 `agent_sessions.revision` 与 `messages.handoff_id`（唯一防重索引），新建 `agent_handoff_requests` 表（含 `scheduled_run_id`、防重复 `pending` 与单 `scheduled` 部分唯一索引），扩展 `AgentSessionRecord`（`revision` / `pendingHandoffCount` / `scheduledHandoffTo`）、`MessageRecord.HandoffCard`（含 `ListMessages` 读取）与 `FinishAgentRunResult`，实现申请/审批/撤回（严格条件更新命中 1 行）、主动移交、离线直收（事务内 Presence 原子复核）、管理员强收、`StartAgentRun` 拒绝 `scheduled` 及 `FinishAgentRun` / `RecoverInterruptedAgentRuns` 同事务生效 `scheduled` 并写唯一移交卡与全量单测（验证：`go test -count=1 ./internal/storage` 通过，覆盖多人并发申请与 `superseded`、审批与撤回竞争、审批与终态双顺序收敛、离线重连抢占拦截、孤立预约恢复、重复恢复幂等及摘要卡与移交卡共存）。

## 2. Agent 移交编排、换人上下文标注与 HTTP 装配

- [x] 2.1 在 `internal/agent` 注入 `PresenceChecker` 与工作空间成员名称映射，实现移交服务编排（`agent.handoff.updated` 与复用既有 `message.created` 广播）、`FinishAgentRun` 预算内有界重试与双卡广播、取消仅发信号不自行切权，并升级 `context.go` 在保持静态 `systemPrompt` 不变前提下先过滤残缺轮次再用结构化分隔标注发言人及切换提示（计入 48 KiB 预算、不拼入 `reason`、同步适配 `mock.go`）及单测（验证：`go test -count=1 ./internal/agent` 通过，覆盖离线直收/重连拒绝、运行中软交接完成与取消自动切权、换人多轮上下文构造、预算裁剪与静态提示词不漂移）。
- [x] 2.2 在 `internal/httpapi/agent.go`、`internal/httpapi/httpapi.go`（版本升至 `0.5.0-m4`）、`internal/httpapi/httpapi_test.go` 与 `cmd/server/main.go` 装配 Presence 注入、扩展 `GET /api/agent/sessions/{id}` 返回 `handoffs` 并新增 3 条移交路由（强制非空 `operator` 与完整 400/403/404/409/503 错误码映射），补齐集成单测（验证：`go vet ./...` 与 `go test -count=1 ./...` 全部通过）。

## 3. 前端会话接管工作台、防乱序同步与群聊移交卡

- [x] 3.1 扩展 `frontend/src/api/{client.ts,wsClient.ts}` 冻结移交类型、3 个 HTTP 请求方法、`handoffCard` 与 `agent.handoff.updated`（复用既有 `message.created`），更新 `App.tsx`（按 `session.revision` 防旧状态回退、发现版本跳跃/409/重连自动重拉、修复群聊已确认游标防断线漏卡、收到 `superseded` 弹温和失效提示、路线图更新 M4 状态）、`FileTreeSidebar.tsx`（会话列表待审角标与预约标识）、`ChatWorkspace.tsx`（渲染可点击直达会话的「控制权移交」卡片）与 `AgentWorkspace.tsx`（主动移交下拉、多申请审批列表、申请/撤回、离线一键接管确认、管理员强收、运行中预约横幅及交接历史）（验证：`pnpm --dir frontend build` 零报错通过）。

## 4. 多标签页真机端到端浏览器验收

- [x] 4.1 启动隔离端口（独立 DB 与工作区目录）本地前后端交由 Browser 子代理执行多标签页（张三/李四/王五）端到端验收（验证：李四与王五并发申请 → 张三同意李四后王五实时收到失效提示且按钮恢复；运行中同意软交接 → Run 结束自动切权且李四继承上下文续跑；张三关闭标签页过宽限期离线后李四一键离线接管；管理员强收在线成员；关联频道同时正确显示 Run 摘要卡与唯一「控制权移交」直达卡；刷新页面一致且控制台 0 报错）。
