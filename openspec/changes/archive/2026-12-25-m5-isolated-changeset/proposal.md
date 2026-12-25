# Proposal

## Why

在 M3 与 M4 中，Agent 的 `write_file` 工具会直接修改主工作空间目录；但在多人共享协作空间中，Agent 产出未经人工审查就直接覆盖团队正式资产存在误改、误删与并发覆盖风险。现在主工作空间的版本快照库（`data/objects/`）、乐观锁与会话控制权移交（M4）已经就绪，正是引入“隔离草稿工作副本 + 变更集（ChangeSet）Diff 审查 + 原子合入”的最佳时机，补齐 MVP 闭环的最后一块核心拼图。

## What Changes

- **隔离虚拟叠加层（1A Overlay）**：为每个 Agent 会话引入按会话隔离的虚拟草稿层（复用 `data/objects/` 不可变内容寻址快照 + SQLite `agent_changesets` / `agent_changeset_items` 表，不整库拷贝磁盘目录）。Agent 的读/列/搜工具统一走“当前会话草稿优先、未改动文件透传主目录”的叠加视图；会话控制权移交（M4）后，新控制者自动继承同一份未合入草稿。
- **BREAKING（Agent 工具写行为变更为草稿态）**：`write_file` 不再直接改写主工作空间文件，也不再在执行期间广播 `file.changed`，而是写入当前会话的待审草稿集；同时新增草稿级 `delete_file` 工具（仅记录删除墓碑，合入前绝不删除主目录文件）。
- **ChangeSet Diff 审查与子集原子合入（2B-Overlay）**：
  - 全工作空间成员均可实时查看会话的待审变更集（`A/M/D` 分类、基线过期预警、逐文件统一行级红绿 Diff）与已提交变更集历史。
  - 仅当前会话控制者或工作空间管理员（`owner`）可执行合入或丢弃；会话运行中（`running`）或存在已预约软交接（`scheduled`）期间禁止合入与丢弃。
  - 支持默认全选或按复选框勾选**子集原子合入**：所选文件在全工作空间单锁内先同步主目录并做全量基线版本预检，全部通过后原子落盘并同事务固化为不可变 `committed` 变更集、升级主库 `file_versions`（`source="agent"`）并向关联频道发送唯一一条轻量「ChangeSet 已合入」状态卡片；若任意文件基线过期或路径冲突则整批拒绝返回 HTTP 409 与完整冲突清单，主目录零半写入。子集合入后未勾选文件保留在当前活跃草稿中继续修改或丢弃。
  - 支持单文件撤销/丢弃草稿及整包丢弃草稿（不触碰主目录，保留对象快照不可变性）。
- **实时同步与前端工作台审查体验**：复用 `/api/ws` 广播 `agent.changeset.updated`（含会话单调递增 `revision` 防乱序），合入成功后广播逐文件 `file.changed` 与频道 `message.created`；前端 Agent 会话页集成变更集审查抽屉/标签区，支持 A/M/D 清单、红绿行级 Diff、子集勾选、基线冲突提示与一键丢弃/合入。
- **不在本变更范围内（Out of Scope）**：三方自动文本合并（Auto-Merge）、二进制/Office 内容级 Diff、会话分叉（Fork）、独立 WSL2/Docker 沙箱执行、宿主机 Shell 命令工具。

## Capabilities

### New Capabilities
- `agent-changeset`: 为共享 Agent 会话提供基于虚拟叠加层的隔离草稿工作副本、变更集（ChangeSet）行级 Diff 实时围观、单文件/整包丢弃、支持子集勾选的单锁基线校验与原子合入主目录、并发冲突清单反馈，以及合入历史留档与关联频道轻量状态卡片。

### Modified Capabilities
- `agent-runtime`: 调整策略 1 安全文件工具集行为——`write_file` 改为写入当前会话隔离草稿并新增草稿级 `delete_file` 工具，同时 `list_files`、`read_file`、`search_files` 改为读取当前会话的草稿叠加视图，合入前不直接修改主工作空间目录。

## Impact

- **后端存储与对象库**：新增 SQLite 表 `agent_changesets`、`agent_changeset_items`，扩展 `messages.changeset_id` 唯一局部索引及 `AgentSessionRecord` 活跃草稿摘要字段；复用现有 `backend/internal/objects` 不可变快照库。
- **后端文件与 Agent 服务**：`backend/internal/filesvc` 新增受单锁保护的批量预检、原子落盘与失败补偿接口；`backend/internal/agent` 改造 4 个既有工具叠加视图、新增 `delete_file` 工具、实现行级 Diff 与 ChangeSet 业务编排，并更新静态 `systemPrompt` 与 Mock 演示流。
- **HTTP API 与 WebSocket 契约**：新增 ChangeSet 查询、Diff 获取、子集/全量原子合入与单文件/整包丢弃接口；扩展 `/api/ws` 广播 `agent.changeset.updated` 事件与频道 `changesetCard` 卡片元数据。
- **前端工作台**：扩展 `frontend/src` 类型与 API 客户端，在 Agent 会话区集成 ChangeSet 审查面板（A/M/D 标记、行级 Diff、复选框子集勾选、单文件丢弃、409 冲突清单展示），在群聊频道支持「ChangeSet 已合入」直达卡片渲染。
- **存量测试对齐**：M3/M4 单元测试中涉及 `write_file` 直接落主目录的断言将同步调整为验证草稿态隔离与合入后生效。
