# Proposal

## Why

当前 Co-Do 的 Agent 会话仅支持“新增”，缺乏重命名、只读归档/恢复与删除能力；随着日常任务与试错会话累积，侧栏会持续膨胀且缺少明确的收尾与只读冻结机制。本次补齐会话完整生命周期管理，同时保证多人协作、运行态锁、未审草稿与群聊历史卡片在并发场景下的严格一致性。

## What Changes

- **正交生命周期数据模型（方案 A）**：保留 `agent_sessions.status` 专管运行态（`idle` / `running`），新增可空列 `archived_at`（只读归档/恢复）与 `deleted_at`（墓碑软删除），不破坏 `messages` 弱引用卡片、`agent_runs` Token 账本与内容寻址对象库 `data/objects/`。
- **后端会话生命周期接口与并发护栏**：
  - 扩展 `GET /api/agent/sessions?scope=active|archived|all`（默认 `active` 保持兼容）；
  - 新增重命名 `PATCH /api/agent/sessions/{id}`（1～64 字符、禁控制字符、同名幂等不改时间、已归档禁重命名）；
  - 新增归档 `POST /api/agent/sessions/{id}/archive`、恢复 `POST /api/agent/sessions/{id}/restore` 与墓碑软删 `DELETE /api/agent/sessions/{id}`（严格 Query 参数）；
  - 全部生命周期写操作要求 `expectedRevision` 必填乐观锁 CAS、仅 `controllerId` 或工作空间 `owner` 可操作、通过受控同步占位复用 `agent.Service.reserve(sessionID)` 与启动/压缩串行化，且实际重命名/归档/恢复/软删除均唯一推进一次 `revision`；
  - 归档与删除时，对预约移交（`scheduled`）、运行中任务（`running`）及未审查草稿（`pending` ChangeSet，方案 1A）一律 `409` 硬拦截，并自动将挂起的 `pending` Handoff 标记为 `superseded`；归档/删除后在释放占位前清理 `readFileState` 内存缓存并广播 `agent.session.updated` / `agent.session.deleted`；
  - 所有业务写入口（Run、取消、压缩、换模型、Handoff、草稿写入与审查、重命名）统一校验未归档且未软删（恢复与归档后删除作为生命周期管理操作按状态矩阵放行）。
- **前端生命周期交互与群聊卡片降级（方案 2A）**：
  - 在 `FileTreeSidebar.tsx` 增加「活跃 / 已归档」筛选切换与会话快捷操作（重命名、归档/恢复、删除二次确认弹窗锁定 `expectedRevision`）；
  - 在 `AgentWorkspace.tsx` 与 `ChangesetReviewPanel.tsx` 为已归档会话展示只读横幅并独立禁用全部业务写操作（保留真实控制者展示、历史回放、Handoff 记录与已合入 ChangeSet Diff 查阅）；
  - 在 `App.tsx` 引入页面内存删除墓碑、`scope=all` 全量列表收敛与关联状态版本门控，经 WebSocket 在多窗口实时同步生命周期变更；
  - 群聊历史卡片点击后先拉取首屏详情再切视图，识别已软删 `404` 时弹友好提示且保留聊天输入草稿不切换当前标签。
- **明确不做（Out of Scope）**：回收站/撤销删除、重命名同步回刷历史群聊卡片标题、`data/objects/` 物理垃圾回收（GC）、批量会话操作、浏览器持久化删除墓碑与额外组合索引。

## Capabilities

### New Capabilities

### Modified Capabilities
- `agent-runtime`: 补齐 Agent 会话重命名、只读归档/恢复、墓碑软删除、列表筛选、业务写与生命周期管理状态矩阵、并发串行与 WS 实时同步及群聊卡片降级规范。

## Impact

- **后端**：`backend/internal/storage/`、`backend/internal/agent/`、`backend/internal/httpapi/` 及对应单元测试/确定性并发测试。
- **前端**：`frontend/src/api/client.ts`、`frontend/src/api/wsClient.ts`、`frontend/src/App.tsx`、`frontend/src/components/FileTreeSidebar.tsx`、`frontend/src/components/AgentWorkspace.tsx`、`frontend/src/components/ChangesetReviewPanel.tsx`（保持 Obsidian & Emerald 视觉体系与现有 `data-testid` 兼容）。
- **不动范围**：不改 `docs/index.html`，不删 `data/objects/`，不提交 `.env`。
