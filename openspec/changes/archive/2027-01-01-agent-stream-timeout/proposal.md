# Proposal

## Why

当前 Co-Do 的 Agent 执行循环使用固定 60 秒墙钟 `StepTimeout` 同时约束「模型流式推理 + 本步全部工具执行」，且 HTTP 传输层写死了 30 秒 `ResponseHeaderTimeout`。这导致两个真实工程问题：一是慢思考或长输出模型（如 DeepSeek Reasoner）在持续吐字时常在第 61 秒被冤杀（Alma PM-787 同类故障），且长推理会挤占后续工具的可用时间；二是遇到网络半开假死流或坏网关无限空心跳时，缺少协议感知的空闲看门狗，无法及时止损。

## What Changes

- **四层正交超时体系**：
  1. **建连与握手层**：保留既有反 SSRF 拨号器（单次拨号尝试 10s）与 `TLSHandshakeTimeout (10s)`，移除固定 `ResponseHeaderTimeout (30s)`，将首响头等待统一纳入流式空闲看门狗管理。
  2. **单次 LLM 请求层**：在 `OpenAICompatClient` 引入基于 `context.WithCancelCause` + `time.AfterFunc`、以单锁绝对截止时间与三态状态机保障无竞态的协议感知流式空闲看门狗（默认 `StreamIdleTimeout = 45s`，保活心跳累计静默上限 `StreamKeepAliveMax = 90s`），并把 `StepTimeout` 默认放宽至 `3m` 作为单次模型请求的硬天花板（仅覆盖 `StreamChat`，不再包含写库与工具调用）。
  3. **单次工具执行层**：`ToolTimeout (10s)` 改为直接基于外层 `runCtx` 独立派生，在剩余总运行预算内与模型流式耗时解耦；同步流式增量推流等待亦响应单次请求取消，并在本地限速期间暂停空闲计时以防误判上游假死。
  4. **整次运行总预算层**：默认 `RunTimeout` 从 `3m` 调整为 `10m` 适配慢思考多步任务，继续支持通过 `Options` 注入短时长用于快速单元测试。
- **精细化受控错误码与完整停机契约**：在白名单错误码中新增 `STREAM_IDLE_TIMEOUT`（“模型响应长时间无输出，已超时中止”），与 `SERVICE_SHUTDOWN`、`CANCELED`、`RUN_TIMEOUT`、`STEP_TIMEOUT`、`TOOL_TIMEOUT` 严格分层区分，保持既有 5 秒优雅停机与资源关闭顺序不变。
- **明确不做（Out of Scope）**：不改数据库表结构、不改前端组件、不改系统提示词/工具 Schema、不改拨号器 DNS 总预算、不在本切片内引入自动重试、熔断分级或上下文压缩。

## Capabilities

### New Capabilities

（无新增独立能力，全部演进归属现有 `agent-runtime` 能力边界。）

### Modified Capabilities

- `agent-runtime`: 升级「步数上限、超时、连续报错熔断与有序停机回收」需求，将混合单步墙钟超时重构为四层正交超时（含协议感知流式空闲看门狗、保活心跳静默上限与独立工具计时），新增 `STREAM_IDLE_TIMEOUT` 白名单错误码，并完整保留 5 秒优雅停机契约。

## Impact

- 后端代码：`backend/internal/agent/{types.go,errors.go,service.go,capabilities.go,delta.go,loop.go,deepseek.go}` 及相关测试（`loop_test.go`、`deepseek_test.go`、`provider_test.go`、`runtime_test.go` 及新增超时专项测试）。
- 契约与兼容：所有既有公开 HTTP/WS 接口结构、`Options` 零值兼容、`/api/health` 字段、静态系统提示词、密钥隔离、零自动重试及既有错误码均保持向后兼容；`agent_runs.error_code` 既有 TEXT 列直接承载 `STREAM_IDLE_TIMEOUT`。
