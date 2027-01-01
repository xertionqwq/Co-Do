# Tasks

## 1. 超时配置、错误码与契约扩展

- [x] 1.1 在 `backend/internal/agent/types.go`、`errors.go`、`service.go` 扩展四层超时配置与归一化函数（`DefaultRunTimeout=10m`、`DefaultStepTimeout=3m`、`DefaultStreamIdleTimeout=45s`、`DefaultToolTimeout=10s`、`normalizeStreamTimeouts` 统一零值/负值/短值自动缩放与钳位、新增白名单错误码 `STREAM_IDLE_TIMEOUT`，并将 `EventSink.EmitDelta` 接入上下文参数），补全配置归一化与向后兼容单测，运行 `go -C backend test -race ./internal/agent/...` 通过

## 2. 协议感知流式空闲看门狗（OpenAICompatClient）

- [x] 2.1 在 `backend/internal/agent/deepseek.go` 移除 `http.Transport` 固定 `ResponseHeaderTimeout: 30s`，实现单锁绝对 `deadline` + 三态互斥（`active`/`finished`/`timedOut`）且支持受控时钟的 `streamWatchdog`（含 `pause`/`resume` 包裹锁外 `onDelta`），按 SSE 分类表精确区分有效进度、受限保活（含 2xx 首响头续期、`:` 注释、空行、空 `choices:[]`、纯 `usage`、空 delta）与忽略/失败项，并统一 `http.Do` / `statusError`（含 429 读体后）/ `readStream` 三出口错误裁决
- [x] 2.2 在 `backend/internal/agent/timeout_test.go`（并保持 `deepseek_test.go`/`provider_test.go` 兼容）补充确定性单测与 HTTP 测试：覆盖旧 `AfterFunc` 回调与续期交错、到期后迟到帧不得复活、`[DONE]` 与超时双向竞争、共享客户端并发双 Run 隔离、首响头卡死、流中途静默、429 半截 JSON 滞留、重复空 `usage`/空 delta/角色帧无法突破 `StreamKeepAliveMax`、合法多行 JSON 与残缺 JSON、无 `onDelta` 的长工具参数持续续命、以及限额内排队心跳后正常续流，运行 `go -C backend test -race -count=3 ./internal/agent/...` 通过

## 3. Runner 正交阶段计时与同步推流解耦

- [x] 3.1 更新 `backend/internal/agent/loop.go`、`capabilities.go`、`delta.go`：仅对 `StreamChat` 施加 `StepTimeout`（透传 `StreamIdleTimeout`/`StreamKeepAliveMax`）并在 `llmCancel()` 前完成外层与模型超期双快照放行裁决；将 `RecordAssistantStep`、`RecordToolResult` 与工具 `ToolTimeout` 彻底解耦至外层 `runCtx`；修复 `explainMockDenials` 避免遮蔽 `runCtx`；让 `deltaBuffer.add` 的 `waitDeltaSlot` 响应单次请求上下文而 `FinishStepDelta` 仍沿用 `runCtx`
- [x] 3.2 在 `backend/internal/agent/timeout_test.go`、`loop_test.go`、`runtime_test.go` 补充端到端验证：模型流式超期后仍返结果时绝不落库助手步与不执行工具、本地推流限速不误判 `STREAM_IDLE_TIMEOUT` 且取消可打断等待、模型耗时接近 `StepTimeout` 后多工具累计超 `StepTimeout` 仍在剩余 Run 预算内成功、中途触发 `RunTimeout` 停启后续工具、第二步 `STREAM_IDLE_TIMEOUT` 保留第一步 Usage/事件/草稿且 `PendingChangeset` 无意外写入、`CancelRun`/`SERVICE_SHUTDOWN` 停机中断流式与 429 等待及 Mock 安全演示回归，运行 `go -C backend test -race ./internal/agent/...` 通过

## 4. 全量回归与规格校验

- [x] 4.1 运行全量后端竞态测试 `go -C backend test -race -count=1 ./...`、静态检查 `go -C backend vet ./...`、前端构建 `pnpm --dir frontend build` 与 `openspec validate --all --strict`，确认零回归、零竞态且规格校验全绿

## Workflow follow-up

- 待审阅通过并确认后，按项目约定归档 `agent-stream-timeout` 变更并提交合并。
