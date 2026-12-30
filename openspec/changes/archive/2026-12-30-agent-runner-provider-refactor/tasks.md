# Tasks

## 1. 配置三层隔离与 SQLite 账本迁移

- [x] 1.1 在 `backend/internal/config` 实现配置输入、公开 `AgentModelProfile` 与内部 `Secrets` 三层隔离、确定性模式优先级（`mock`/`deepseek`/`auto`，`OPENAI_*` 须显式设 `OPENAI_MODEL`、`CODO_AGENT_MODELS_JSON` 严格校验未知/重复字段与唯一模型 ID）、泛化 `ValidateProviderBaseURL` 及连接期安全拨号校验辅助，并通过 `go test -race ./internal/config/...` 验证多 Key 优先级、强制 Mock 零联网、重复模型拒绝、公开档案脱敏与非法地址拦截
- [x] 1.2 在 `backend/internal/storage` 幂等迁移 `agent_runs` 新增 6 列（`credential_ref` 仅启动写入、`error_code` 与 4 个 token 字段仅首次终态写入），更新会话查询返回 `activeRunProvider`/`activeRunModel`，实现 `StartAgentRun` 版本/模型快照复核、单事务批量写助手步与完整工具调用集合、`UpdateAgentSessionModel`（含控制者/owner 权限、`scheduled` 返 409 与单次 `revision` 递增）及重启恢复写入 `RUN_INTERRUPTED`，并通过 `go test -race ./internal/storage/...` 验证老库迁移、重复打开、PATCH 与 Start/Finish 并发及 `revision` 单次递增

## 2. Runner 与 ToolGateway 双边界解耦

- [x] 2.1 在 `backend/internal/agent` 定义 `Runner`、`EventSink`、`ToolGateway`、`ModelResolver` 接口及 `RunSpec`、`RunOutcome`、`ToolSpec` 结构体，重构 `Service` 为纯协作控制外壳（唯一 `defer` 清理启动占位、事务外解析+事务内复核防快照竞态、按 Run 绑定可即时撤销的 `ToolGateway` 与 `EventSink` 句柄、保留 `NewService` 兼容入口），并通过 `go test -race ./internal/agent/...` 验证阻塞 Resolver 并发切模型、解析失败释放占位、停机登记与取消后立即拒绝迟到调用/事件
- [x] 2.2 实现脱离 `*Service`/`*storage.Store` 的默认 `NativeRunner`（含步顺序 `delta -> flush -> 同事务 assistant+tool_calls -> 授权工具执行`、修复 `deltaBuffer` 取消后残留广播、`ToolGateway.Invoke` 核验授权工具集、迁移 `explainMockDenials` 保持安全演示行为不变），并通过 `go test -race ./internal/agent/...` 验证同步事件顺序、取消窗口拒写草稿与 Mock 第二步解释

## 3. 多模型协议族适配与运行期快照锁定

- [x] 3.1 实现协议族客户端 `OpenAICompatClient`（保留 `NewDeepSeekClient` 兼容构造/类型），支持动态 `ChatRequest.Tools`、显式 `ReasoningMode`/`IncludeUsage`、连接期实际目标 IP 反 SSRF、滑窗防流式密钥前缀提前广播与工具参数解码密钥检查、单步 2 MiB 累计字节上限、双格式 Token `usage` 解析及全量结构化 `*ProviderError`（401/402/429 分类与零自动重试），并通过 `go test -race ./internal/agent/...` 覆盖全部协议边界
- [x] 3.2 实现发送前跨模型历史清洗（按 `ReasoningMode` 处理同轮/同模型/跨模型思考字段剥离，基于 `(runID, step, toolCallID)` 全请求唯一配对清洗工具调用编号）与运行期快照锁定契约（运行中切模型返 `effectiveOn: "next_run"`、活跃 Run 全程用旧快照且终态不覆写新模型、失败/取消保留前序累计 Token 用量），并通过 `go test -race ./internal/agent/...` 验证跨模型续跑、撞车 ID 清洗与运行中切模型并发时序

## 4. HTTP/WS 装配、中文注释精修与全量门禁验收

- [x] 4.1 在 `backend/internal/httpapi` 与 `backend/cmd/server` 装配不可变 `ModelResolver`、修复 `deepseek` 缺 Key 新建会话模型记录、新增 `GET /api/agent/models` 与 `PATCH /api/agent/sessions/{id}/model` 及 `agent.session.updated` 广播（保留 `/api/health` 全部既有字段），并通过 `go test -race ./internal/httpapi/... ./cmd/...` 验证 owner/控制者/围观者权限矩阵、400/403/409/503 错误码与完整 JSON 契约
- [x] 4.2 审阅全量改动并精修关键代码的简体中文注释，运行全量后端 `go test -race ./...`、前端 `pnpm --dir frontend build` 与 `openspec validate agent-runner-provider-refactor --strict` 验收所有门禁绿灯并同步勾选 `tasks.md`
