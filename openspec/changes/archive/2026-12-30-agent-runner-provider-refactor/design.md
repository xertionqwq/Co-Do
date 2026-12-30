# Design

## Context

参见 `proposal.md` 的背景与动机。基于仓库现状与首轮架构审查，核心约束如下：
- `backend/internal/storage/storage.go` 采用单连接纯 Go SQLite（`SetMaxOpenConns(1)`、WAL、每连接外键约束），因此**严禁在持有 SQLite 事务期间调用可能反查 Store 或访问外部资源的 Resolver**。
- `backend/internal/agent/service.go` 现有的 `starting` 占位 channel、生命周期锁、运行协程唯一终态决策与 5 秒优雅停机是已验证的并发基石，重构须完整保留并补齐新失败路径下的清理收口。
- 本期聚焦后端架构解耦与多模型适配，前端维持 JSON 契约向后兼容（特别是 `/api/health` 必须保留 `deepseekConfigured: boolean`）。

## Goals / Non-Goals

**Goals:**
- 按方案 B 在 `backend/internal/agent` 切分 4 个行为接口（`Runner`、`EventSink`、`ToolGateway`、`ModelResolver`）与朴素值对象（`RunSpec`、`RunOutcome`、`ToolSpec`），实现默认内置 `NativeRunner`，使 `Service` 成为纯协作控制外壳。
- 按方案 1 建立三层隔离的配置与多模型协议族适配（配置输入 / 公开 `AgentModelProfile` / 内部 `Secrets`），提供启动时不可变模型目录与 `OpenAICompatClient` + `MockClient` 双驱动。
- 按方案 A 落实“事务外解析 + 事务内复核快照锁定、运行中绝不热切、下轮生效”的状态机契约，以及全量结构化 `errorCode`、Token `usage` 累计与跨模型历史编码清洗。

**Non-Goals:**
- 不改造内置 Go 循环的 48 KiB 裁剪逻辑、两级防幻觉上下文压缩或流空闲心跳策略（留作下一专题）。
- 不实现外部子进程 Runner（Pi / OpenCode）、本地 MCP 代理实现细节、WSL2 沙箱或个人 BYOK 密钥金库；未来外部 Runner 同样须通过按 Run 授权且可即时撤销的 `ToolGateway` 句柄访问草稿。
- 不改前端 React 页面组件（前端中 `provider === 'deepseek'` 文案与 `agent.session.updated` 实时消费及模型选择器 UI 留待后续前端迭代；后端本次已同步提供完整字段与广播）。

## Decisions

### 1. 协作外壳与 `Runner` 的彻底解耦及生命周期防线
- **职责表（禁止 `Runner` 持有 `*Service`、`*storage.Store`、完整 `FileManager` 或 `Secrets`）**：

| 类型 | 定位 | 最小职责 |
|---|---|---|
| `Runner`（接口） | 执行引擎 | 推理循环、上下文组装、工具调用编排、步数/失败熔断、累计 `Usage`，仅与 `RunSpec`、`EventSink`、`ToolGateway` 交互 |
| `RunSpec`（结构体） | 不可变启动快照 | `WorkspaceID`、`SessionID`、`RunID`、`TriggeredBy`、`Model`（已解析公开档案）、`Client`（本轮锁定 `LLMClient`）、`History`、`MemberNames`、`Tools`（能力句柄）、执行超时/步数/熔断限制 |
| `EventSink`（接口） | 同步事件收口 | `EmitDelta(step, delta)`、`FinishStepDelta(step, flush bool)`、`RecordAssistantStep(ctx, step, content, reasoning, calls) ([]AgentEventRecord, error)`、`RecordToolResult(ctx, step, call, output, ok) (AgentEventRecord, error)` |
| `ToolGateway`（接口） | 按 Run 能力句柄 | `Specs() []ToolSpec`（返回独立副本）、`Invoke(ctx, name, rawArgsJSON) (string, error)` |
| `RunOutcome`（结构体） | 同步终态回报 | `Summary`、`StepCount`、`Usage`、`ErrorCode`（正常完成为空） |
| `ModelResolver`（接口） | 模型解析器 | `ListModels() ([]AgentModelProfile, string)`、`DefaultModel() AgentModelProfile`、`Resolve(provider, model string) (ResolvedModel, error)` |
| `Service`（外壳） | 协作与状态机 | 权限与锁校验、启动占位、`ModelResolver` 快照复核、取消/停机、唯一终态事务落库、预约软交接与群聊状态卡 |

- **生命周期与取消即时撤销（修 P0-2 / P1-2 / P1-3）**：
  - `StartRun` 在 `reserve()` 后使用唯一 `defer` 清理路径释放 `starting[sessionID]` 与 `wg.Done()`（仅在成功拉起运行协程时标记移交），杜绝 Resolver 失败导致永久卡死。
  - 外壳为每个 Run 创建的 `ToolGateway` 与 `EventSink` 内部持有不可替换的 `runCtx` 和原子撤销标记 `revoked`：调用方传入的 `ctx` 只能缩短本次操作期限，无法绕过 `runCtx`；`CancelRun`、`Close` 或 `Runner.Run()` 返回瞬间立即标记撤销，**即使数据库仍为 `running`，迟到调用也会在写入 `PutAgentText` 或 SQLite 之前被硬拦截**，同时保留 `SaveAgentDraft` 数据库事务级多重校验作为第二道防线。
  - 正常推理步严格保序：`agent.delta*` → `FinishStepDelta(step, true)` 刷新本步缓冲（取消/失败传 `false` 直接丢弃未刷出增量；`deltaBuffer` 在 `waitDeltaSlot` 返回后二次核对 `ctx.Err()` 与 `closed`）→ **单事务**原子写入 `assistant_message` 与完整 `tool_call` 集合 → 顺序执行已授权工具并写入 `tool_result`。
  - 若 `CancelRun` 命中已移出 `activeRuns` 但尚在终态落盘中的 Run，不误报错误而是返回重查后的真实状态。
  - `explainMockDenials` 迁入 `NativeRunner`，沿用原有行为（3 次越权熔断后本地经 `EventSink` 补充第二步中文说明，终态保持 `failed` 且不再调模型/工具）。

### 2. 配置输入 / 公开档案 / `Secrets` 三层隔离与确定性优先级（修 P0-3 / P1-5 / P1-6 / P2-5）
- **三层数据结构分离**：
  - **配置输入**（仅加载期使用）：`DEEPSEEK_*`、`OPENAI_*`、`CODO_AGENT_MODELS_JSON`（JSON 数组，严格拒绝未知字段、重复字段、重复 `id`、多个 `isDefault` 与非法 URL，报错绝不回显原始 JSON）。
  - **公开 `AgentModelProfile`**（可供 HTTP / 健康接口返回）：`id`（`provider:model`，工作空间内唯一）、`provider`、`model`、`label`、`protocol`（`openai-compat` | `mock`）、`reasoningMode`（`none` | `turn_tools` | `history_all`）、`includeUsage`（内部 `*bool` 区分未设与显式 `false`，对外输出 `bool`）、`contextWindow`（可选 `omitempty`）、`credentialRef`（非敏感别名如 `workspace:deepseek`）、`configured`、`isDefault`。**严禁包含 `apiKeyEnv`、`baseURL` 或任何密钥片段**。
  - **内部 `Secrets`**：`APIKeys map[string]string`（按 `credentialRef` 索引，保留 `json:"-"`、`String()`、`GoString()` 脱敏，同一 `credentialRef` 不允许静默覆盖）。
- **模式与兼容优先级**：
  - 保留“环境变量 > `.env` > 默认值”（含显式空值覆盖 `.env`）规则。
  - `CODO_AGENT_PROVIDER=mock`：强制离线，目录仅含 `mock:mock-co-do`，任何历史会话配置不可绕过联网。
  - `CODO_AGENT_PROVIDER=deepseek`：仅允许 DeepSeek 档案；缺 Key 可启动并在发起 Run 时返 503，且 `CreateSession` 读取 Resolver 默认公开档案（记录为 `deepseek/<model>`，不误记为 `mock`）。
  - `CODO_AGENT_PROVIDER=auto`（默认）：兼容 `DEEPSEEK_API_KEY` 自动启用 DeepSeek；`OPENAI_*` 快捷配置**必须显式设置 `OPENAI_MODEL` 才注册**（防止误用宿主机其他工具遗留的 `OPENAI_API_KEY` 意外联网）；自定义 `CODO_AGENT_MODELS_JSON` 项必须显式指定 `apiKeyEnv`（仅允许白名单后缀如 `*_API_KEY` 且不可为空），不自动借用官方 Key；无任何可用真实档案时默认使用 `mock:mock-co-do`。
- **两层反 SSRF 与密钥防回显（修 P0-3 / P0-4 / P2-6）**：
  - 配置期 `ValidateProviderBaseURL` 继续强制 HTTPS、拒绝 userinfo/query/fragment、本地域名与私网 IP；运行期 `http.Transport.DialContext` 解析目标 DNS 后**校验每个实际连接 IPv4/IPv6 非环回/私网/链路本地/未指定地址**，直连通过检查的 IP 并保留原域名做 TLS 校验；保留禁自动重定向，`AllowInsecureForTest` 仅允许测试代码注入，JSON 配置无跳过字段。
  - `OpenAICompatClient` 流式推送增量前，为正文与思考缓冲保留长度 `len(key)-1` 的尾部滑动保护窗，确认安全后再回调 `onDelta`（防分片前缀提前泄露）；工具调用聚合后同时对原始参数与 JSON 解码后的字符串值做密钥回显检查；单步响应增设累计字节上限（正文 + 思考 + 工具参数总量 2 MiB），超限立即中断并禁执行残缺工具。
  - 所有对外错误收口为受控 `*ProviderError{Code, Message}` 或本地白名单错误，未知底层错误一律脱敏为通用中文提示，不透传给库或广播。

### 3. 运行期快照锁定（方案 A）、事务原子性与权限矩阵（修 P0-1 / P1-4 / P2-2）
- **启动原子一致性（事务外解析 + 事务内复核）**：
  1. `Service.StartRun` 读取会话当前 `(provider, model, revision)`；
  2. 事务外经 `ModelResolver.Resolve(provider, model)` 获取不可变 `ResolvedModel`（若模型未配置直接返 503 且不建 Run）；
  3. 调用 `Store.StartAgentRun` 并传入 `expectedRevision`、`expectedProvider`、`expectedModel`、`credentialRef`；
  4. SQLite 事务内校验控制权、预约移交锁、单 Run 互斥、以及会话 `(revision, provider, model)` 未发生漂移；若恰被并发 `PATCH .../model` 改写则回滚并自动重新解析重试 1 次（仍冲突返 409），彻底保证 **DB 账本模型、`credential_ref` 与实际驱动 `Runner` 的客户端 100% 同一份快照**。
- **权限与状态矩阵（`PATCH /api/agent/sessions/{id}/model`）**：

| 操作者 | `idle` | `running` | `scheduled`（预约移交中） |
|---|---|---|---|
| 当前控制者 | 200 `immediate` | 200 `next_run` | 409 `HANDOFF_ALREADY_SCHEDULED` |
| 非控制者 `owner` | 200 `immediate` | 200 `next_run` | 409 `HANDOFF_ALREADY_SCHEDULED` |
| 普通围观成员 | 403 `FORBIDDEN_MODEL_CHANGE` | 403 | 403 |
| 空或非法成员 | 400 `INVALID_OPERATOR` | 400 | 400 |

- **`revision` 与模型字段不互覆**：
  - `session.provider/model` 永远代表会话默认配置；`run.provider/model` 永远代表本次实际执行快照；会话查询补充可选 `activeRunProvider`、`activeRunModel`（有活跃 Run 时返回）。
  - `PATCH .../model` 成功修改时递增 1 次 `revision` 并广播 `agent.session.updated`；`StartAgentRun` 不覆写 `agent_sessions.provider/model`；`FinishAgentRun` 绝不覆写 `agent_sessions.provider/model`，且沿用现有 `updateHandoffSession` 路径仅递增 1 次 `revision`（不重复递增）。

### 4. 跨模型历史编码清洗、Token 累计与错误码契约（修 P1-7 / P1-8 / P1-9 / P1-10）
- **Reasoning 回传策略（按 `ModelProfile.ReasoningMode` 驱动，不改数据库原文）**：
  - `ChatMessage` 携带来源元信息（`RunID`、`Provider`、`Model`）；
  - `none`：始终省略 `reasoning_content`；
  - `turn_tools`（DeepSeek 思考模型默认）：当前 Run 内工具调用链路步骤回传 `reasoning_content`，跨轮次省略；
  - `history_all`：同 `(provider, model)` 历史步骤保留回传 `reasoning_content`；
  - **跨模型硬规则**：只要历史轮次与当前目标 `(provider, model)` 不一致，一律剥离旧 `reasoning`，防止跨厂商签名/格式 400 报错。
- **跨轮 `tool_call_id` 确定性清洗**：
  - 在真实协议编码层，以 `(runID, step, rawCallID)` 为唯一身份建立单次请求级映射：先收集已合法且不冲突的调用 ID 保留原样，对非法字符（非 `[a-zA-Z0-9_-]`）、超长（>64 字符）或跨轮重复撞车的 ID 确定性分配未占用的 `tc_1`, `tc_2`… 并成对替换 `tool_call` 与 `tool_result`。`MockClient` 保持原始 ID 路径不受影响。
- **Token Usage 采集与累计**：
  - `OpenAICompatClient.consume` 在 `len(packet.Choices) == 0` 提前返回**之前**解析 `usage`（同时支持 OpenAI 独立尾帧与 DeepSeek 随结束帧返回；兼容 `prompt_tokens_details.cached_tokens` / `prompt_cache_hit_tokens` 与 `completion_tokens_details.reasoning_tokens`）；单次模型请求只结算一次，使用非负 `int64`；
  - `NativeRunner` 累加整次 Run 内所有已完成模型请求的 `Usage`，即便后续步骤遭遇 402/取消/熔断也在 `RunOutcome` 中带回已发生消耗并持久化（异常进程崩溃丢失内存中尚未落盘的当轮用量在 MVP 阶段可接受）。
- **全量结构化 `errorCode` 枚举（所有上游错误默认零自动重试）**：
  - `AUTH_FAILED`（401）、`QUOTA_EXHAUSTED`（402 或 429 白名单 `insufficient_quota`）、`RATE_LIMITED`（其余 429）、`UPSTREAM_ERROR`（5xx/4xx 拒单）、`NETWORK_ERROR`（连接失败）、`INVALID_STREAM`（断流/格式异常/超单步字节上限）、`OUTPUT_TRUNCATED`（`finish_reason=length`）、`CONTENT_FILTERED`（`content_filter`）、`RUN_TIMEOUT`、`STEP_TIMEOUT`、`TOOL_TIMEOUT`、`TOOL_FAILURE_LIMIT`、`STEP_LIMIT`、`TOOL_CALL_LIMIT`、`CANCELED`、`SERVICE_SHUTDOWN`、`RUN_INTERRUPTED`（启动恢复）；正常完成为空。

### 5. 跨语言 HTTP / WS 字段契约与 SQLite 迁移（修 P2-2 / P2-4）
- **新增与扩展接口契约**：

| 接口 / 事件 | 请求或载荷字段 | 响应 / 错误码 |
|---|---|---|
| `GET /api/agent/models` | 无 | `200`: `{models: AgentModelProfile[], defaultModelId: string}` |
| `PATCH /api/agent/sessions/{id}/model` | `{operator: string, modelId: string}` | `200`: `{session, effectiveOn: "immediate" \| "next_run"}`；错误：`400 INVALID_OPERATOR / INVALID_MODEL`、`403 FORBIDDEN_MODEL_CHANGE`、`404 AGENT_SESSION_NOT_FOUND`、`409 HANDOFF_ALREADY_SCHEDULED`、`503 AGENT_NOT_CONFIGURED` |
| WS `agent.session.updated` | `{sessionId, session, effectiveOn}` | 携带递增 `session.revision` |
| `AgentSession` 可选新字段 | `activeRunProvider?: string`, `activeRunModel?: string` | 既有字段不变 |
| `AgentRun` 可选新字段 | `credentialRef?: string`, `errorCode?: string`, `inputTokens?: number`, `outputTokens?: number`, `cachedTokens?: number`, `reasoningTokens?: number` | `agent.run.finished` 沿用 `{sessionId, session, run}` |
| `GET /api/health` | 保留全部既有字段（含必需的 `deepseekConfigured: boolean`） | 保持与既有前端和 `httpapi_test.go` 兼容 |

- **SQLite 迁移**：在 `storage.initialize` 单事务内用 `tableColumns(tx, "PRAGMA table_info(agent_runs)")` 逐列幂等 `ALTER TABLE` 添加 `credential_ref`、`error_code`、`input_tokens`、`output_tokens`、`cached_tokens`、`reasoning_tokens`；`credential_ref` 仅在 `StartAgentRun` 写入，`FinishAgentRun` 与重启恢复绝不覆写它。

## Risks / Trade-offs

- **[Risk] 进程异常崩溃会丢失运行中尚未落盘的当轮 Token 统计** → **Mitigation**：单步事件实时落盘，MVP 阶段接受崩溃瞬间丢失未提交终态的当轮内存用量累计，待后续需要精确计费时再扩展按步落库。
- **[Risk] 存量单测夹具直接访问内部字段（如 `f.client`、`g.files`、`Config !=` 比较）** → **Mitigation**：保留存量全部行为断言与安全测试不降级，按需适配测试夹具（如用可阻塞 `ModelResolver` 替身、`reflect.DeepEqual`、保留 `DeepSeekClient` 兼容构造与每 Run 构造 `ToolGateway`）。
- **[Risk] 现有前端 `AgentWorkspace.tsx` 存在 `provider === 'deepseek' ? 'DeepSeek' : '演示 Mock'` 硬编码展示** → **Mitigation**：本轮专注后端架构解耦且不破坏前端构建与 JSON 解析；在交付报告中明确记录该前端单行展示与 `agent.session.updated` 消费项，待下一轮前端模型切换器联动时一并补齐。

## Migration Plan

1. 服务端启动由 `storage.Open` 幂等完成 6 列迁移，老库数据零损。
2. 未配置 `CODO_AGENT_MODELS_JSON` 与 `OPENAI_MODEL` 的既有 `.env` 保持原有 `DEEPSEEK_*` / `CODO_AGENT_PROVIDER` 行为不变。
3. 回滚：独立短命分支开发，合入前可零成本放弃；新增列均带默认值且旧查询显式列举列名，向后无破坏。
