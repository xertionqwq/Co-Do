# Design: Agent 四层正交超时与协议感知流式空闲看门狗

## Context

详见 [proposal.md](./proposal.md) 的背景说明。当前实现集中在 `backend/internal/agent/`：
- `deepseek.go` 的 `OpenAICompatClient` 在 `http.Transport` 固定了 `ResponseHeaderTimeout: 30s`，并在 `readStream` 用 `bufio.Scanner` 阻塞读取 `resp.Body`，缺少流式空闲超时。
- `loop.go` 的 `NativeRunner.Run` 为每步派生单一 `stepCtx`（默认 `60s`），同时包住 `StreamChat`、落库 `RecordAssistantStep` 和本步全部工具调用（最多 8 个）。
- `delta.go` 的同步推流通过 `waitDeltaSlot` 共享突发限流额度，当前仅等待 `a.runCtx`，未感知单次模型请求取消。
- `OpenAICompatClient` 由 `ModelResolver` 启动时一次性构造并跨并发 Run 复用，不能将请求级超时状态保存在共享客户端字段上。

## Goals / Non-Goals

**Goals:**
- 将超时重构为四层正交边界：建连/TLS、单次 LLM 请求（流式空闲看门狗 + 单次请求硬上限）、剩余 Run 预算内独立计时的工具执行、整次 Run 总预算。
- 流式空闲看门狗对 SSE 协议有感知，用单锁绝对截止时间与三态互斥裁决消除 `AfterFunc.Reset` 旧回调误杀、超期复活与 `[DONE]`/超时双向竞态。
- 严格零 goroutine 泄漏、零数据竞态（`go test -race` 通过），保留全部既有红线（静态 `messages[0]`、密钥防泄露、零自动重试、残缺工具不执行、5 秒停机回收）。

**Non-Goals:**
- 不引入任何上游自动重试、不引入额外读协程、不修改共享连接池的 `net.Conn.SetReadDeadline`、不新增第五层 `DatabaseTimeout`。
- 不改造 `config.DialProviderContext` 现有单次拨号 10s 机制，不追求识别伪装成有效输出的语义级恶意流。
- 不修改 SQLite Schema、HTTP/WS 响应结构、前端组件、系统提示词或工具 Schema。

## Decisions

### 1. 看门狗状态机：单锁绝对 `deadline` + 三态互斥（消除 `AfterFunc.Reset` 与 `[DONE]` 竞态）

在 `OpenAICompatClient.StreamChat` 入口基于父 `ctx` 派生 `streamCtx, cancel := context.WithCancelCause(ctx)` 并挂入 `http.NewRequestWithContext`，由轻量 `streamWatchdog`（支持可注入时钟 `now func() time.Time` 以便确定性单测）通过单个 `time.AfterFunc` 驱动取消。

**核心并发不变量（单把 `sync.Mutex` 保护全部状态）**：
- **三态互斥**：`watchdogActive`、`watchdogFinished`、`watchdogTimedOut`。终态不可逆：`timedOut` 绝不可转为 `finished`，`finished` 绝不可被迟到回调转为 `timedOut`。
- **绝对截止时间防旧回调误杀**：锁内维护 `lastProgress`、`deadline`（初始 `now + idleTimeout`）和 `paused` 标记。
  - `fire()`（`AfterFunc` 回调）：加锁后若 `state != watchdogActive || paused || now.Before(deadline)` 则直接退出（彻底消除 Go `Timer.Reset` 返回 `false` 后已启动旧回调误杀新一轮计时）；否则置 `state = watchdogTimedOut` 并在锁外/标记后调用 `cancel(errStreamIdle)`。
  - `onProgress()`：加锁后若 `state != watchdogActive` 返回 `false`；若 `!now.Before(deadline)`（定时器已到期但回调调度延迟）立即转 `watchdogTimedOut` 并取消，禁止超期复活；否则更新 `lastProgress = now`、`deadline = now + idleTimeout` 并 `timer.Reset(idleTimeout)`。
  - `onKeepAlive()`：同样先检活跃态与 `!now.Before(deadline)`；计算 `next := min(now+idleTimeout, lastProgress+keepAliveMax)`；若 `!next.After(now)` 立即转 `watchdogTimedOut` 并取消；否则更新 `deadline = next` 并 `timer.Reset(next.Sub(now))`。
  - `finish()`（收到 `[DONE]` 时调用）：锁内若 `state != watchdogActive || !now.Before(deadline)`，转/保持 `watchdogTimedOut` 并返回 `false`；否则置 `state = watchdogFinished`、`timer.Stop()` 并返回 `true`。此后继续执行既有 `pending`、`finish_reason`、工具集合与密钥回显校验。
  - `pause()` / `resume()`（包裹同步 `onDelta` 回调）：进入 `onDelta` 前先完成本帧校验与 `onProgress()`，然后锁内设 `paused = true` 并 `timer.Stop()`（绝不在持锁时调 `onDelta`）；`onDelta` 返回后若仍为 `watchdogActive`，`resume()` 置 `paused = false`、以当前时刻重新给足 `idleTimeout`（重置 `lastProgress = now`、`deadline = now + idleTimeout` 并 `timer.Reset(idleTimeout)`）。本地限速期间外层 `llmCtx`（`StepTimeout`）与 `runCtx` 依然兜底。
  - `stop()`（`defer` 清理）：锁内若仍 `watchdogActive` 置 `watchdogFinished` 并 `timer.Stop()`，保证不泄漏定时器。

**备选方案与取舍**：放弃独立读协程 + `select`（易 goroutine 泄漏且不管首响头）与 `net.Conn.SetReadDeadline`（污染连接池且无法区分保活心跳）。

### 2. 参数透传与统一归一化

在 `Options`、`RunSpec`、`ChatRequest` 新增 `StreamIdleTimeout`、`StreamKeepAliveMax`，由 `Service` 和 `OpenAICompatClient` 共用同一个纯函数 `normalizeStreamTimeouts(idle, keepAliveMax)`：
- `idle <= 0` → 回退 `DefaultStreamIdleTimeout (45s)`；
- `keepAliveMax <= 0` → 自动设为 `2 * idle`（默认 `90s`；单测传 `50ms` 时自动缩放到 `100ms`）；
- `0 < keepAliveMax < idle` → 钳位为 `idle`。
- 其余 `RunTimeout`（默认 `10m`）、`StepTimeout`（默认 `3m`）、`ToolTimeout`（默认 `10s`）延续 `<= 0` 回退默认值，不强制层间固定大小顺序，方便独立单测。

### 3. SSE 协议精确分类表（杜绝伪进度与空行误判）

| 输入事件 | 分类 | 对 `lastProgress` / 计时器影响 |
| :--- | :--- | :--- |
| HTTP 2xx 响应头到达 | 受限保活 | 不更新 `lastProgress`，按 `onKeepAlive()` 续期一次（防 44s 收响应头 46s 到首帧误杀） |
| 非空 `content` / 非空 `reasoning_content`（不 `TrimSpace`，保留合法空格/缩进） | 真实进度 | `onProgress()` 更新 `lastProgress` 与 `deadline` |
| 合法且含非空 `id`/`name`/`arguments` 的 `tool_calls` 分片 | 真实进度 | `onProgress()` 更新 `lastProgress` 与 `deadline` |
| 首次合法 `finish_reason`（`"stop"` / `"tool_calls"`） | 真实进度 | `onProgress()` 更新 `lastProgress` 与 `deadline` |
| `data: [DONE]` | 流结束 | `finish()` 锁内竞争进入 `finished` 并停止计时 |
| `:` 开头 SSE 注释、无待拼 JSON 时的空行 | 受限保活 | `onKeepAlive()`（受 `keepAliveMax` 约束，不更新 `lastProgress`） |
| `{"choices":[]}`、纯 `usage` 帧、空 `delta:{}`/仅 `role`/空串/`null` 思考、仅含合法 `index` 的空工具分片 | 受限保活 | 照常采集 `usage`（保留尾帧统计覆盖语义），但仅走 `onKeepAlive()`，绝不重置 `lastProgress` |
| `event:`、`id:`、`retry:`、未知字段、尚未拼完整的多行 JSON 中间行 | 忽略/等待 | 不续期 |
| 未完成 JSON 遇空行（检查必在空行保活之前）、非法工具索引/错误包/超字节上限/`length`/`content_filter` | 立即失败 | 立即返回既有白名单错误 |

### 4. 三出口统一错误裁决、四层正交边界与同步推流取消

- **`OpenAICompatClient.StreamChat` 统一收尾裁决**：`http.Do`、`statusError`（读完 429 64 KiB 限制错误体后）与 `readStream` 三条路径共用收尾错误裁决（在 `defer cancel(nil)` 前快照原因）：
  1. 若父 `ctx.Err() != nil` → 返回 `ctx.Err()`（保持直接调 `StreamChat` 时 `errors.Is(err, context.Canceled)` 成立）；
  2. 若 `watchdog.isTimedOut()` → 返回 `providerError("STREAM_IDLE_TIMEOUT")`；
  3. 其余维持既有 `NETWORK_ERROR` / HTTP 状态码 / `INVALID_STREAM` / `OUTPUT_TRUNCATED` / `CONTENT_FILTERED` 映射。
- **第 1 层（传输层）**：保留反 SSRF 拨号器（单次拨号尝试 10s）与 `TLSHandshakeTimeout: 10s`、`IdleConnTimeout: 90s`；移除固定 `ResponseHeaderTimeout: 30s`（设为 `0`）。
- **第 2/3/4 层（`NativeRunner` 与 `Service`）**：
  - `NativeRunner.next(ctx)` 接收外层 `runCtx`，仅对 `StreamChat` 派生 `llmCtx, llmCancel := context.WithTimeout(ctx, x.StepTimeout)`，并将 `StreamIdleTimeout`/`StreamKeepAliveMax` 填入 `ChatRequest`。
  - `StreamChat` 返回后、**调用 `llmCancel()` 之前**，先快照 `runErr := ctx.Err()`、`llmExpired := llmCtx.Err() != nil || !time.Now().Before(llmDeadline)`，再释放 `llmCancel()`。只有在 `runErr == nil && !llmExpired && err == nil` 且结果完整合法时，才允许累计 `Usage`、执行 `FinishStepDelta(step, true)`、`RecordAssistantStep(ctx, ...)` 及后续工具调用。
  - `EventSink.EmitDelta` 接收调用上下文（`EmitDelta(ctx context.Context, step int, delta StreamDelta)`），`deltaBuffer.add` 在 `waitDeltaSlot` 期间使用 `a.operation(caller)` 等待，确保 `llmCtx` 到期或取消时立即唤醒不阻塞；而定时刷新与成功后的 `FinishStepDelta(step, true)` 仍用 `a.runCtx` 完成尾增量刷新。
  - `RecordAssistantStep`、`RecordToolResult` 与每个 `x.invoke(ctx, call)`（独立派生 `ToolTimeout = 10s`）均直接基于外层 `runCtx`（不另加 `DatabaseTimeout`）。`explainMockDenials` 保留 `runCtx` 不遮蔽，仅对 `streamMock` 派生 `mockCtx`，成功解释用 `runCtx` 落库，解释失败保持原始 `TOOL_FAILURE_LIMIT`。
- **全局分层终态裁决顺序**（唯一由 `Service.run` 锁内裁决，保留 5 秒优雅停机与独立 2 秒终态写库预算）：
  1. 服务正在关闭且外层已取消 → `canceled` / `SERVICE_SHUTDOWN`
  2. 终态决定前已生效的人工取消 → `canceled` / `CANCELED`
  3. 外层运行总超时 → `failed` / `RUN_TIMEOUT`
  4. 模型单次请求硬上限 → `failed` / `STEP_TIMEOUT`（文案保留“单步”兼容既有断言）
  5. 流式空闲看门狗超时 → `failed` / `STREAM_IDLE_TIMEOUT`（`模型响应长时间无输出，已超时中止`）
  6. 工具独立超时 → `failed` / `TOOL_TIMEOUT`

## Risks / Trade-offs

- **[Risk] DeepSeek 等上游高峰期排队超过 90 秒保活上限** → 属于 Co-Do 主动选择的资源预算取舍，防止僵尸流无界占用连接；后续如有需要可开放配置项调大 `StreamKeepAliveMax`。
- **[Risk] 既有测试直接调用内部方法 `readStream`/`consume`（如 `provider_test.go`）** → 保留内部兼容封装或同步更新测试，确保所有既有单测无缝编译与通过。
- **[Risk] 本地 `waitDeltaSlot` 限速期间暂停空闲计时后是否可能无限挂起** → `llmCtx`（`StepTimeout`）与外层 `runCtx`（`RunTimeout` / `Cancel`）均未被暂停且通过 `EmitDelta(llmCtx, ...)` 直达 `waitDeltaSlot`，仍提供硬上限兜底。
