# Tasks

## 1. 存储模型、叠加层草稿与单锁原子落盘

- [x] 1.1 在 `backend/internal/storage` 实现 `agent_changesets`、`agent_changeset_items`（索引不含隐式 `rowid`）与 `messages.changeset_id` 幂等迁移、会话待审计数聚合、`tx` 内无自锁文件提交/软删除原语、同路径草稿叠加化简与活跃 Run 校验、全量与真子集分裂提交及频道唯一 `changesetCard` 状态卡写入，并在 `main.go` 启动初始化 `README.md` 前检查软删除记录防复活；通过 `go test ./internal/storage/...` 验证单 `pending` 约束、子集分裂行数不变量、空草稿收敛与频道防重卡片
- [x] 1.2 在 `backend/internal/filesvc` 新增受单锁保护的 `InspectForAgent`（按真实磁盘拼写懒同步检查）与 `ApplyAgentBatch`（遵循 `filesvc.mu → 短 SQLite tx` 单向锁序、全量基线/目录/父前缀冲突收集、快照完整性预验、顺序落盘、最终事务复核及逐步磁盘 I/O / 写库失败逆序补偿回滚与空目录清理）；通过 `go test ./internal/filesvc/...` 验证整批成功、任一冲突 409 全量清单零 Agent 写入、外部修改先归档再拦截与故障注入回滚

## 2. Agent 叠加视图工具、Diff 引擎与业务编排

- [x] 2.1 在 `backend/internal/agent` 统一 `.env*` 敏感路径守卫与服务端可信 `(sessionID, runID)` 绑定，构建统一叠加视图合成器升级 `list_files`/`read_file`/`search_files`，改造 `write_file` 为隔离草稿写入（含禁止文件目录互换与二进制墓碑覆写防护）并新增草稿级 `delete_file`，更新静态 `systemPrompt` 与 `MockClient`（多文件 A/M/D 触发优先并兼容草稿标注与头行）；实现事务外有界 `diff.go` 纯 Go 行级 Diff 与过期检测、ChangeSet 审查/`expectedRevision` 校验/子集原子合入/单文件与整包丢弃编排及 `agent.changeset.updated`（含 `agent.run.started` 带 `session`）广播；同步更新受影响的 M3/M4 存量单测并通过 `go test -race ./internal/agent/...`

## 3. HTTP 接口契约与服务端集成测试

- [x] 3.1 在 `backend/internal/httpapi` 注册 ChangeSet 列表、逐文件 Diff、子集/全量合入与单文件/整包丢弃路由，严格区分省略 `paths` 与 `paths: null`/空数组/重复路径（400），扩展 `GET /api/agent/sessions/{id}` 单事务返回与 `changesetCard` 序列化，规范 `CHANGESET_REVISION_MISMATCH` 与 409 `conflicts[]` 响应体；通过 `go test -race ./...` 覆盖双会话并发合入 409、并发移交失权回滚、旧 `expectedRevision` 409、运行中/预约移交拦截、二进制墓碑拦截、跨会话 404 与越权 403

## 4. 前端 ChangeSet 审查台与三隔离真机验收

- [x] 4.1 扩展 `frontend/src` 类型、API 客户端（含复数 `conflicts[]` 解析）与 `/api/ws` 增量同步（跳号/重连补拉、`committed.id` 历史去重、`file.changed` 120ms 防抖刷新及 `stale`/Diff 缓存失效），在 Agent 会话区实现 ChangeSet 审查台（待审徽章、A/M/D 中文标记、基线过期预警、统一行级红绿 Diff、复选框子集勾选携带 `expectedRevision` 合入、单文件撤销/整包丢弃、409 冲突清单展示、历史提交视图），在群聊支持「ChangeSet 已合入」直达卡并更新顶栏徽章为 `M5 隔离工作副本与 ChangeSet 审查`；通过 `pnpm --dir frontend build` 验证零报错
- [x] 4.2 在三隔离环境（独立端口 + 显式 `CODO_FRONTEND_PORT` + 独立工作目录/SQLite DB/对象库 + `CODO_AGENT_PROVIDER=mock`，预置确定性 `docs/temp.txt` 测试数据）经 Browser 子代理完成双标签页真机端到端验收：验证 A/M/D 草稿隔离主目录不变、双窗口实时围观 Diff、子集勾选原子合入与未选留存、双会话并发 409 冲突零半写入、单文件撤销/整包丢弃、移交继承草稿及频道唯一合入直达卡，确认控制台与网络零未预期异常
