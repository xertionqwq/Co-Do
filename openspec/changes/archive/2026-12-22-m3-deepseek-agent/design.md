# Design: M3 DeepSeek Agent 与实时围观

## Context

详见 `proposal.md` 的背景与范围。当前后端为 Windows 原生单进程 Go 1.26 服务，已具备 `safepath` + `filesvc`（`os.Root` 策略 1 安全目录守卫与不可变快照）、`storage`（纯 Go SQLite，WAL + `foreign_keys(1)` + `SetMaxOpenConns(1)`）、`realtime.Hub`（统一 `/api/ws` 64 帧缓冲总线）与 `chatsvc`。

本设计已吸收 Codex 只读架构审查的全部 P0/P1 意见，一次性规避 SQLite 单连接自锁、取消/停机竞态、残缺工具历史触发 400、DeepSeek 思考字段回传、盲写覆盖乐观锁、敏感凭证外发与断线补拉漏事件风险。

## Goals / Non-Goals

**Goals:**
- 落地 `agent_sessions`（含 `creator_id`/`controller_id`）、`agent_runs`（部分唯一索引硬互斥）、`agent_events` 持久化模型与单事务状态机。
- 以 3 方法极简 `LLMClient` 适配器接口隔离模型协议，实现 1A 纯标准库 DeepSeek SSE 客户端 + 永不联网的 `MockClient`。
- 实现按完整闭合轮次重建/裁剪上下文的单协程 ReAct 循环、四道硬刹车与有序 5 秒停机回收。
- 实现 2A 策略 1 白名单文件工具，强制 `expectedVersion` 乐观锁保护、二进制拒覆写、敏感凭证文件拦截与 `filesvc` 单锁原子写入。
- 复用 `/api/ws`（增量字块 50ms 合并防拥塞）、以 HTTP 已确认游标防漏拉、同事务写唯一群聊 `agentCard` 状态卡。

**Non-Goals:**
- 不实现跨成员会话接管申请/审批流（M4）。
- 不实现隔离工作副本与 ChangeSet 逐文件 Diff 审查（M5；当前 2A 直写为经 Owner 确认的 M3 过渡能力，靠 `expectedVersion` 与不可变快照兜底）。
- 不开放任何宿主机 Shell、进程执行或网络抓取工具。
- 不实现向量 RAG、MCP、Skills 或多 Agent 分支（Fork）。

## Decisions

### 1. 模型适配器、配置隔离与安全端点校验（选型 1A）
- **适配器接口**：在 `internal/agent` 定义 3 方法精简接口 `LLMClient`：
  ```go
  type LLMClient interface {
      ProviderName() string
      ModelName() string
      StreamChat(ctx context.Context, req ChatRequest, onDelta func(StreamDelta)) (ChatResult, error)
  }
  ```
- **密钥物理隔离**：公开 `config.Config` **绝不包含** `DEEPSEEK_API_KEY`（只保留 `DeepSeekConfigured bool`、`AgentProvider string`、`AgentModel string`、`DeepSeekBaseURL string`）。新增 `config.LoadWithSecrets()` 返回 `(Config, Secrets, error)`，`Secrets.DeepSeekAPIKey` 仅直接注入 `agent.NewDeepSeekClient`，且 `Secrets` 自定义 `String()`/`GoString()` 返回 `[REDACTED]`。
- **提供方语义（无静默降级）**：
  - `CODO_AGENT_PROVIDER` 仅接受 `auto`（默认）、`deepseek`、`mock`，其他未知值启动直接报错；
  - `auto`：仅在 `DeepSeekAPIKey == ""` 时选 `mock`，有 Key 时固定选 `deepseek`（真实调用失败绝不静默切换 Mock）；
  - `deepseek`：缺 Key 时 `POST /api/agent/sessions/{id}/runs` 直接返 `503 AGENT_NOT_CONFIGURED` 且**不创建 Run**；
  - `mock`：强制本地确定性演示引擎，永不发起网络请求。
- **`DEEPSEEK_BASE_URL` 校验与防 SSRF**：默认 `https://api.deepseek.com`；正式环境强制 `https://`、拒绝 userinfo/query/fragment、拒绝本地回环/私网 IP、HTTP Client 通过 `CheckRedirect` 禁止重定向防泄露 `Authorization` 头、规范拼接 `/chat/completions`（仅单测通过客户端选项允许本地 `httptest.Server`）。
- **DeepSeek SSE 与思考模式协议**：
  - 无全局 `http.Client.Timeout`，超时全交由请求 `ctx`，Transport 设 `DialContext` 与 `ResponseHeaderTimeout`；
  - `bufio.Scanner` 初始 64 KB、上限 1 MB，按 SSE 事件解析，兼容 `:` 注释行、空 `choices`、按 `tool_calls[i].index` 聚合 `id`/`name`/`arguments`；
  - 严格检查 `scanner.Err()`、`finish_reason` 与 `[DONE]`：发生异常 EOF、`length` 截断、`content_filter` 或 `ctx` 取消时**严禁执行半截残缺的 `tool_calls`**；
  - 保留并存储 `reasoning_content`；对思考模式（如 `deepseek-reasoner` 或存在思考内容的工具轮次）按 DeepSeek 规范在多轮工具循环中完整回传当轮 `reasoning_content`；
  - 上游错误按 HTTP 状态码白名单映射中文提示（401 鉴权失败 / 402 余额不足 / 429 频率受限 / 5xx 上游异常），绝不把原始响应体或请求头写入日志、数据库或 WS。

### 2. SQLite 单连接纪律、单事务状态机与进程独占恢复
- **增量建表**（`storage.initialize` 单事务内完成；迁移 `messages` 时先 `rows.Close()` 释放 `PRAGMA table_info(messages)` 再执行 `ALTER TABLE`）：
  - `agent_sessions(id, workspace_id, title, creator_id, controller_id, channel_id, status, provider, model, created_at, updated_at)`
  - `agent_runs(id, session_id, workspace_id, triggered_by, provider, model, status, step_count, max_steps, summary, error_message, started_at, finished_at)`
    - 硬互斥索引：`CREATE UNIQUE INDEX IF NOT EXISTS idx_agent_runs_one_running ON agent_runs(session_id) WHERE status = 'running'`
  - `agent_events(id AUTOINCREMENT, session_id, run_id, step, kind, role, actor_id, content, reasoning, tool_call_id, tool_name, tool_args_json, tool_ok, created_at)`
    - 索引：`idx_agent_events_session_id(session_id, id)`
  - `messages` 兼容增量列：`meta_json TEXT NOT NULL DEFAULT ''`、`agent_run_id TEXT` + 唯一索引 `CREATE UNIQUE INDEX IF NOT EXISTS idx_messages_agent_run_id ON messages(agent_run_id) WHERE agent_run_id IS NOT NULL`（保证同一 Run 绝不重复发群聊摘要卡）。
- **单连接严格事务规则**：
  - 事务内所有查询必须传 `tx`，绝不调用外部 `Store` 方法、`filesvc` 或网络 I/O；
  - **启动 Run 事务**：同事务内校验 `operator == controller_id` → 插入 `agent_runs(running)`（唯一索引冲突映射 `409 AGENT_RUN_IN_PROGRESS`）→ 插入 `user_message` 事件 → 置 `agent_sessions.status='running'`；
  - **终态收尾事务**：Run 协程是唯一终态写入者，同事务内按 `WHERE id = ? AND status = 'running'` 条件更新 `agent_runs` 终态（防迟到完成覆盖取消）→ 置 `agent_sessions.status='idle'` → 若会话关联 `channel_id` 且尚未发卡则插入唯一 `messages` 摘要卡（`sender_id = triggered_by`，`meta_json = {"agentCard": ...}`）；提交后再广播 `agent.run.finished` 与 `message.created`；
  - **进程独占恢复**：`main.go` 先 `net.Listen("tcp", addr)` 抢占端口成功确认单实例后，再执行 `RecoverInterruptedRuns`（复用统一终态事务逻辑回收上次崩溃遗留的 `running` Run，恢复失败直接阻止启动服务）。

### 3. 上下文重建、Run 生命周期与 5 秒有序停机
- **审计事件与模型上下文分离**：
  - `agent_events` 完整保留全部历史（含取消/失败/半截步骤）供前端回放；
  - `buildMessages` 按**完整闭合轮次**组装发给上游的 `messages`：单步工具轮次重建为 1 条 `assistant(tool_calls[])` 紧跟每个 `tool_call_id` 对应的唯一 `tool` 消息；任何未闭合或含非法参数/中断的工具轮次跳过不回放（防上游 400）；
  - 保持固定 `System Prompt` 且历史前缀只增不改（利于 Prompt Caching）；超预算（48 KB）时按整轮从旧到新裁剪，且当前 Run 全量上下文始终保留。
- **Run 生命周期锁（防注册/取消/停机竞态）**：
  - 后台协程继承 `agent.Service` 独立的 `serviceCtx`（绝不绑 `r.Context()`）；
  - 统一 `lifecycleMu` 协调 `closing` 检查、`activeRuns` 预登记与 `wg.Add(1)`：启动入口先检查 `closing` 并预占位 + `wg.Add(1)` → 写库建 Run（失败则撤销占位并 `wg.Done()`）→ 写入真实 `cancel` 并启动 goroutine；
  - `CancelRun` 仅校验 `controller_id` 后触发已登记的 `cancel()`（若已结束幂等返回当前状态），绝不直接改库。
- **5 秒有序优雅停机**（`cmd/server/main.go`）：
  - 收到信号后，在统一 5s 总预算内：
    1. 并行执行 `srv.Shutdown`（停接新 HTTP 请求）与 `agentSvc.Close(shutdownCtx)`（拒绝新 Run、取消全部活跃 Run，并用 `context.WithoutCancel` 绑定剩余停机预算完成终态落盘，等待 `wg` 退出）；
    2. 待 Run 回收与 HTTP 停机完成后，再执行 `hub.Close()` 与 `defer store.Close()`，避免提前关闭 DB/WS 导致终态写入失败或广播丢失。

### 4. 策略 1 安全文件工具与 `filesvc` 单锁联动（选型 2A）
- **敏感凭证屏蔽**：4 个工具共享 `isSensitiveWorkspacePath(relPath)` 过滤规则，统一拒绝访问 `.env`、`.env.*`、`*.pem`、`*.key`、`*.p12`、`*.pfx`、`id_rsa*`、`id_ed25519*` 及 `.git/` 路径（列目录隐藏/标注跳过、读/搜/写直接拒绝）。
- **严格参数校验**：用 `json.Decoder` 解析且禁止尾随字符；仅无参 `list_files` 允许空参数规范化为 `{}`；`write_file` 使用 `Content *string`、`ExpectedVersion *int` 显式区分缺失与空值；`agent_events.tool_args_json` 按纯字符串落盘防畸形 JSON 破坏列表序列化。
- **4 个白名单工具（`switch name`，单步上限 8 次工具调用）**：
  1. `list_files`：调 `filesvc.ListTree(ctx)`，过滤敏感文件，输出最多 200 项的精简树与总文件数。
  2. `read_file`：参数 `{path, startLine?, maxLines?}`，调用现有 **`filesvc.GetContent(ctx, path, 0)`**，检查 `detail.Content != nil`（拒非文本），返回头显式附带当前 `version: vN`（供模型随后 `write_file` 传入 `expectedVersion`），正文带行号截断至 16 KB。
  3. `search_files`：参数 `{query, maxResults?}`，通过 `filesvc.ListTree` 枚举非敏感文本文件，在循环中每次检查 `ctx.Err()`，上限扫描 200 个文件 / 总计 2 MB 文本，最多返回 30 条命中（每行截断 200 字符）。
  4. `write_file`：参数 `{path, content, expectedVersion, summary?}`（`content` 必填且 ≤ 256 KB，非二进制、合法 UTF-8 无 NUL；`expectedVersion` 必填整数 `>= 0`，新建传 `0`，更新传 `read_file` 获取的当前版本号）：
     - 在 `filesvc` 新增单锁内部方法 `SaveTextAsAgent(ctx, SaveTextInput)`：**仅加一次 `s.mu` 不重入**，锁内同步目标路径、拒绝目录与已有二进制文件、严格执行 `state.checkVersion(expectedVersion)`（版本变化返 `ConflictError` 让模型重读，**绝不静默覆盖成员新版本**），成功后生成 `vN+1` 不可变快照并标注 `source = "agent"`；
     - 写入成功后由 `agent` 沿用 M2 约定广播 `file.changed`（`action: "created"` 或 `"updated"`、`path`、`version`、`operator`、`source: "agent"`）。

### 5. HTTP / WS 协议与前端防漏拉合并策略
- **HTTP 路由**（所有写接口严禁空 `operator` 默认回退张三）：
  - `GET /api/health`：版本 `"0.4.0-m3"`，新增 `agentProvider`、`agentModel`。
  - `GET /api/agent/sessions` → `{sessions: AgentSession[]}`
  - `POST /api/agent/sessions`（`{title?, operator, channelId?}`）→ `201 {session}`
  - `GET /api/agent/sessions/{id}?afterEventId=0&limit=200` → `{session, runs, events, hasMore}`
  - `POST /api/agent/sessions/{id}/runs`（`{operator, prompt}`）→ `202 {run, event}`
  - `POST /api/agent/runs/{runId}/cancel`（`{operator}`）→ `200 {runId, status}`
- **WS 事件**（经 `/api/ws`，兼容 M2 信封 `{type, seq, timestamp, payload}`）：
  - `agent.session.created`：`{session}`
  - `agent.run.started`：`{sessionId, run}`
  - `agent.delta`：`{sessionId, runId, step, channel: "content"|"reasoning", delta}`（Go 侧按 **50ms 时间窗 + 最大 1 KB 缓冲** 合并后再推送，终步前强制 flush，绝不挤爆 Hub 64 帧队列）
  - `agent.event`：`{sessionId, runId, event}`（覆盖 `user_message`、`assistant_message`、`tool_call`、`tool_result`）
  - `agent.run.finished`：`{sessionId, run}`
- **前端断线补拉与流式合并**：
  - 前端为每个会话单独维护**已确认的持久化游标 `confirmedEventId`**（仅在 `GET /api/agent/sessions/{id}` 分页补拉成功时推进，绝不因先到 WS 事件跳游标）；
  - 每次 WS `connected`（首连/重连）或切换会话时，按 `confirmedEventId` 循环分页补拉至 `hasMore == false`，与期间暂存的 WS 事件按 `event.id` 去重排序；
  - 临时流式文本按 `(runId, step, channel)` 缓冲；收到对应 `(runId, step)` 的持久化 `assistant_message` 后立即替换并记录已完成 step 集合，拒收迟到 `delta`；收到 `agent.run.finished` 后清空该 Run 的所有临时缓冲。

## Risks / Trade-offs

- **[Risk] 模型在 `write_file` 时未先读文件而填错 `expectedVersion`** → Mitigation：在 `System Prompt` 和 `write_file` 工具 Schema 中明确要求新建传 `0`、修改先调 `read_file` 获取版本号并传入 `expectedVersion`；一旦冲突返回清晰的中文提示含当前最新版本号，模型可立即重读最新内容后再提交。
- **[Risk] 极端停机下某个外部 I/O 在 5 秒内未返回导致终态未写盘** → Mitigation：进程退出时关闭 SQLite 前等待 `agentSvc.Close(ctx)`；若仍超时强制退出，下次重启抢占端口后由 `RecoverInterruptedRuns` 自动清理并补写终态，永不永久锁死会话。
- **[Risk] M3 复用 M1 `filesvc` 的 `sync.Mutex`，并发扫描文件与写入可能短暂排队** → Mitigation：工作空间文本文件工具本身有严格大小和文件数上限（200 文件 / 2 MB 扫描 / 256 KB 写入），在循环步间检查 `ctx.Err()`，单次文件操作毫秒级完成，避免为 M3 过度重写 M1 锁体系。
