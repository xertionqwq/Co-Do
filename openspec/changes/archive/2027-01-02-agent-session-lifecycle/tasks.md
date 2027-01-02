# Tasks

## 1. 后端存储层与全写入口守卫

- [x] 1.1 在 `storage` 层完成 `agent_sessions` 的 `archived_at`/`deleted_at` 幂等迁移（`COALESCE` 扫描、恢复写 SQL `NULL`）、`ListAgentSessions` 的 `scope` 筛选，抽出 `supersedePendingHandoffsTx`，实现重命名/归档/恢复/软删除单事务（含权限、必填 `expectedRevision`、单次 `revision+1`、同名不改 `updated_at`、按 `scheduled`→`running`→`pending` ChangeSet 顺序 409 拦截），并补充旧库/重复迁移、NULL 扫描、全 `scope`、CAS 并发与回滚单测（验证：`go test -race ./internal/storage/...` 全绿）。
- [x] 1.2 为全部业务写入口（`checkRunStart`、`UpdateAgentSessionModel`、`handoffSession`、`checkReview`、`GetAgentRunController`、`SaveAgentDraft`）补齐生命周期守卫并安全处理启动异常恢复，同时确保已归档会话详情/历史回放/已提交 Diff 正常可读、墓碑不影响历史消息；补全存储层覆盖测试（验证：`go test -race ./internal/storage/...` 覆盖业务写拦截、内部草稿拒写无版本变更、归档只读回放与异常恢复）。

## 2. 后端服务层、受控占位与 HTTP/WS 接口

- [x] 2.1 在 `agent.Service` 抽取同步占位 helper 复用 `reserve`（严格“先 `releaseStarting` 再 `wg.Done()`”唯一释放），实现 `ListSessions(scope)`、`RenameSession`（严格 UTF-8/控制字符与 1..64 rune 校验）、`ArchiveSession`、`RestoreSession`、`DeleteSession`，在 `readFileState` 增加 `forgetSession`（事务提交后、释放占位前调用），在 `StartRun`/`UpdateSessionModel` 模型解析前优先拦截已删/已归档，并在事务提交后广播 `agent.session.updated`（兼容换模型载荷）与 `agent.session.deleted`；补齐确定性并发测试（暂停模型解析并发归档、压缩并发删、同版本并发归档与删、恢复后旧版本删、占位失败后 `Close()` 无泄漏、合入交错删补偿）（验证：`go test -race ./internal/agent/... ./internal/filesvc/...` 全绿）。
- [x] 2.2 在 `httpapi` 注册 `GET /api/agent/sessions?scope=...`、`PATCH /api/agent/sessions/{id}`、`POST /api/agent/sessions/{id}/archive`、`POST /api/agent/sessions/{id}/restore`、`DELETE /api/agent/sessions/{id}`（严格单值 Query 解析）及全部错误码映射，并补齐 HTTP/WS 集成测试（覆盖 DELETE 缺参/重复键、错误码优先级、缺密钥归档会话、换模型 WS 载荷回归与失败不广播）（验证：`go test -race ./...` 全绿）。

## 3. 前端生命周期交互、多窗口收敛与群聊降级

- [x] 3.1 更新 `frontend/src/api/client.ts` 与 `frontend/src/api/wsClient.ts`，补齐 `archivedAt`、`scope` 列表查询、重命名/归档/恢复/删除客户端方法，以及 `agent.session.updated`（兼容换模型与生命周期载荷）和 `agent.session.deleted` 事件类型（验证：`pnpm --dir frontend build` 零报错）。
- [x] 3.2 更新 `App.tsx`、`FileTreeSidebar.tsx`、`AgentWorkspace.tsx` 与 `ChangesetReviewPanel.tsx`：实现侧栏「活跃 / 已归档」筛选与重命名/归档/恢复/锁定版本的删除二次确认；独立派生 `isArchived` 展示只读横幅并禁用业务写入口（保留历史回放、Diff 与管理恢复/删除）；引入页面内存墓碑、`scope=all` 全量收敛与关联状态版本门控；改造群聊卡片点击为先拉首屏详情成功再切视图并防连点竞态（验证：`pnpm --dir frontend build` 零报错）。

## 4. 前后端联调与真实浏览器验收

- [x] 4.1 启动本地 Go 后端与前端开发服务器，派发浏览器子代理验证重命名、归档只读横幅与恢复、未审草稿 409 拦截、软删除二次确认及旧版本失效、双窗口实时同步与断线重连收敛、群聊卡片点击已删会话保留未发送草稿并优雅提示，确认控制台零报错且全量 `go test -race ./...` 与 `pnpm --dir frontend build` 均通过。
