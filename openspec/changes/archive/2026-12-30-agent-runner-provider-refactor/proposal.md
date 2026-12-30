# Proposal

## Why

当前 Co-Do 的协作控制外壳（[`service.go`](../../../backend/internal/agent/service.go)）与内置 Go 推理循环（[`loop.go`](../../../backend/internal/agent/loop.go)）、全局工具定义（[`tools.go`](../../../backend/internal/agent/tools.go)）及单一 DeepSeek 客户端（[`deepseek.go`](../../../backend/internal/agent/deepseek.go)）紧密耦合，导致既难以平滑演进多模型 Provider 与用量审计，也无法在不改动团队协作外壳的前提下为未来外接执行引擎（如 Pi / OpenCode / WSL2 沙箱）留出清晰边界。本变更在保留现有零拷贝 Overlay 草稿与全套 M0–M5 协作能力的基础上，完成后端核心边界解耦与多模型协议适配。

## What Changes

- **执行内核与受控工具双边界解耦（方案 B）**：
  - 在 `backend/internal/agent` 抽离 `Runner`、`EventSink`、`ToolGateway` 与 `ModelResolver` 四个核心接口及朴素数据结构（`RunSpec`、`RunOutcome`、`ToolSpec`），将现有内置 Go 循环封装为默认实现 `NativeRunner`，明确禁止 `Runner` 持有 `*Service`、`*storage.Store`、完整 `FileManager` 或 `Secrets`。
  - `ToolGateway` 与 `EventSink` 按单次 Run 绑定不可替换的 Run 生命周期上下文与活跃身份，取消、停机或 Runner 返回时立即撤销能力，堵住取消信号与数据库终态提交之间的窗口。
- **多模型协议族适配与凭证隔离（方案 1）**：
  - 引入启动时构建的不可变模型目录与公开模型档案 `AgentModelProfile`（与配置输入、内部 `Secrets` 映射三者严格物理隔离），通过 `openai-compat` 协议族驱动通吃 DeepSeek 与通用 OpenAI 兼容服务，`mock` 保持永不联网演示。
  - 移除全局写死工具表与模型名子串猜测，补齐连接期真实目标 IP 反 SSRF 校验、流式尾部防密钥前缀提前广播、工具参数解码密钥检查及单步响应累计字节上限。
  - 发送前编码层按模型档案驱动 `ReasoningMode`（跨模型或不同提供方一律剥离旧思考文本）并基于 `(runID, step, toolCallID)` 对历史工具调用编号做确定性配对清洗，不篡改数据库原文。
- **会话模型切换与运行中不可热切契约（方案 A）**：
  - 新增 `GET /api/agent/models`（公开模型目录，不含密钥与内网配置）与 `PATCH /api/agent/sessions/{id}/model`（仅当前控制者或工作空间管理员可切换，预约移交锁定期返 409，成功后递增 `revision` 并广播 `agent.session.updated`）。
  - 明确 **Run 启动时经“事务外解析 + 事务内复核版本与模型”快照锁定 `(ModelProfile, CredentialRef, LLMClient)`，运行期间绝不热切换正在执行任务的模型或 API 凭证**；运行中切默认模型返回 `effectiveOn: "next_run"` 且 Run 终态绝不覆写会话新模型。
- **结构化中断错误码与 Token 用量账本**：
  - 幂等迁移 `agent_runs` 表，新增 `credential_ref`（仅启动写入）、`error_code`（覆盖全量终态来源）及 `input_tokens`、`output_tokens`、`cached_tokens`、`reasoning_tokens`（整次 Run 按已完成模型请求累计并在失败/取消时保留）。
  - 所有上游请求默认零自动重试，401/402 等确定性错误立刻以结构化 `errorCode` 熔断，完整保留前序闭合事件与会话隔离草稿。
- **明确不做的范围（Non-Goals）**：
  - 不改造内置 Go 循环的 48 KiB 裁剪策略、两级防幻觉上下文压缩或流空闲心跳策略（留作下一独立专题）。
  - 不实现外部子进程 Runner（Pi/OpenCode）、本地 MCP 代理部署细节或个人 BYOK 密钥金库，本轮也不改前端 UI 页面（保持现有 JSON 结构向后兼容，前端模型文案与切换器留待前端联动迭代）。

## Capabilities

### New Capabilities
<!-- 本变更增强现有 Agent 运行时契约，不拆出冗余新顶层能力 -->

### Modified Capabilities
- `agent-runtime`: 升级多模型 Provider 协议族配置、安全边界与账本字段、新增会话模型查询/切换及运行期快照锁定契约、补齐跨模型历史兼容与执行内核/工具网关职责解耦。

## Impact

- **受影响后端模块**：`backend/internal/config`、`backend/internal/storage`、`backend/internal/agent`、`backend/internal/httpapi`、`backend/cmd/server`。
- **数据库兼容**：通过既有幂等 `ALTER TABLE` 在 `agent_runs` 新增 6 个带默认值列，老数据库平滑无损升级。
- **跨语言契约**：既有 REST 与 WebSocket 字段保持向后兼容（含 `/api/health` 既有字段 `deepseekConfigured`），新增 `GET /api/agent/models`、`PATCH /api/agent/sessions/{id}/model`、`agent.session.updated` 广播及 `AgentSession`/`AgentRun` 可选增量字段；前端构建零破坏。
