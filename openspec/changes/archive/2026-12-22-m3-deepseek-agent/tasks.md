# Tasks: M3 DeepSeek Agent 与实时围观

## 1. 配置隔离与 SQLite 持久化地基

- [x] 1.1 扩展 `internal/config` 实现 `LoadWithSecrets()` 将 `DEEPSEEK_API_KEY` 与公开 `Config` 物理隔离，校验 `DEEPSEEK_BASE_URL`（HTTPS、禁内网/userinfo/query/重定向）与 `CODO_AGENT_PROVIDER`（`auto`/`deepseek`/`mock`），补充 `.gitignore` 忽略 `.archify/`（验证：`go test -count=1 ./internal/config` 通过，覆盖脱敏 `String()`、非法提供方与非法 URL 负例）。
- [x] 1.2 在 `internal/storage` 增量建表 `agent_sessions`、`agent_runs`（含 `UNIQUE(session_id) WHERE status='running'` 部分唯一索引）、`agent_events`，先关闭 `PRAGMA table_info(messages)` 再兼容增量迁移 `messages.meta_json` 与 `agent_run_id`（唯一防重卡），实现单事务建 Run、条件更新终态+唯一群聊摘要卡、游标分页查询与崩溃回收及单测（验证：`go test -count=1 ./internal/storage` 通过，覆盖并发建 Run 409、取消不被完成覆盖、唯一摘要卡防重与重启恢复）。

## 2. Go Agent 核心引擎与策略 1 安全文件工具

- [x] 2.1 在 `internal/filesvc` 新增单锁不重入的 `SaveTextAsAgent`（锁内同步、拒目录与二进制覆盖、严格 `expectedVersion` 乐观锁冲突检测、标注 `source="agent"`），在 `internal/agent` 实现 `LLMClient` 适配器接口、纯标准库 DeepSeek SSE 客户端（支持 `content`/`reasoning_content` 回传与分片 `tool_calls` 聚合、拒绝残缺流执行工具、白名单错误脱敏）与永不联网的 `MockClient` 及单测（验证：`go test -count=1 ./internal/filesvc ./internal/agent` 通过，含 `httptest.Server` 真实 SSE、异常 EOF/length 截断拒绝工具、二进制保护与密钥零泄露负例）。
- [x] 2.2 在 `internal/agent` 实现闭合轮次上下文构建器、白名单安全文件工具（`list_files`/`read_file`/`search_files`/`write_file`，统一屏蔽 `.env*`/私钥敏感文件、严格 JSON 对象与指针参数校验、单步最多 8 工具）、单协程 ReAct 循环、四道硬刹车（步数上限、总/单步/工具超时、连续 3 次工具报错熔断、`context` 取消与生命周期锁）、50ms 节流合并 `agent.delta`、`file.changed`（`created`/`updated`）联动与单测（验证：`go test -count=1 ./internal/agent` 通过，覆盖越权/路径穿越/敏感文件/畸形参数拒绝、残缺历史续跑不触发 400、并发启动与取消竞态、步数与连续失败熔断及写入版本冲突）。

## 3. HTTP 接口装配、单实例恢复与有序停机

- [x] 3.1 新增 `internal/httpapi/agent.go` 注册 5 条 `/api/agent/...` 路由（严禁空 `operator` 默认张三、强制 `deepseek` 缺 Key 返 503 不建 Run），升级 `/api/health` 至 `0.4.0-m3` 并回报 `agentProvider`/`agentModel`，更新 `cmd/server/main.go` 先 `net.Listen` 抢占端口再恢复遗留 Run、并在 5 秒停机预算内有序回收活跃 Run 与 HTTP 后再关闭 WS 与 DB，补齐集成单测（验证：`go vet ./...` 与 `go test -count=1 ./...` 全部通过）。

## 4. 前端 Agent 工作台与实时围观

- [x] 4.1 扩展 `frontend/src/api/client.ts` 与 `wsClient.ts` 补齐 Agent 类型与事件，扩展左侧栏（Agent 会话列表/脉冲运行灯/新建弹窗）与 `ChatWorkspace.tsx`（渲染可点击直达会话的 `agentCard` 状态卡），新增 `frontend/src/components/AgentWorkspace.tsx` 并在 `App.tsx` 接入 50ms 流式缓冲合并、按已确认 HTTP 游标分页补拉去重、折叠思考与工具卡片、文件直达、操作者发送/停止与非操作者只读围观（验证：`pnpm --dir frontend build` 零报错通过）。

## 5. 双窗口端到端真机验收

- [x] 5.1 启动本地前后端交由 Browser 子代理执行双标签页端到端验收（验证：窗口 A 创建会话并触发工具读/写文件自动升版本与乐观锁保护、窗口 B 实时围观流式输出与工具轨迹且被限制只读、群聊仅收到唯一 1 条可点击状态卡、另一窗口文件树同步刷新、中途停止运行生效、刷新及断线重连完整回放不丢不重、控制台 0 报错）。
