# Tasks

## 1. 静态系统提示词模块与工具契约落地

- [x] 1.1 新增 `backend/internal/agent/prompt.go`（抽离无反引号静态 `systemPrompt` 常量与 `buildSystemPrompt()` 装配入口）并更新 `backend/internal/agent/context.go` 调用，补充 `backend/internal/agent/prompt_test.go` 捕获跨步、跨轮、换人接管与切模型后的真实 `ChatRequest` 首消息并验证静态字节稳定及编码后 `messages[0]` 正确，运行 `go -C backend test -race ./internal/agent/...` 通过
- [x] 1.2 完善 `backend/internal/agent/tools.go` 中 5 个授权文件工具的 `Description` 与全部参数 JSON Schema `description`（对齐 200 项列表、16 KiB 无标记截断、字面搜索、256 KiB UTF-8 与空串清空、剥离展示行号、v0 新增草稿及不可读报错版本号规则），在 `prompt_test.go` 中验证 Schema 结构/类型/`required`/`additionalProperties:false`/非空描述、Provider 编码后 `tools[].function` 以及与 `executeTool` 的表驱动参数对照，运行 `go -C backend test -race ./internal/agent/...` 通过
- [x] 1.3 在 `backend/internal/agent/prompt_test.go`（或相邻测试）补充与提示词契约强相关的工具边界回归验证（覆盖超长单行截断边界、v0 新增草稿续改、不可读文件报错含版本、已标删墓碑无版本、`stale main is v0` 及净变更抵消行为），运行 `go -C backend test -race ./internal/agent/...` 通过

## 2. 全量回归与真实模型冒烟验收

- [x] 2.1 核对既有测试（`handoff_test.go`、`loop_test.go`、`agent_test.go`、`changesets_test.go`）与 `MockClient` 兼容性，运行全量后端 `go -C backend test -race ./...` 与前端 `pnpm --dir frontend build` 验证零回归
- [x] 2.2 使用本地可用真实模型档案先核验基础跨轮工具连通性，再按 `design.md` 的 6 组 Evaluation Checklist 执行端到端冒烟验证（记录 `InputTokens`/`CachedTokens`/`StepCount`/工具失败数与观察结果；若遇 DeepSeek 外部协议兼容问题仅记录留作独立专题），并运行 `openspec validate agent-system-prompt --strict` 确认规格校验全绿

## Workflow follow-up

- 待评审通过并合入主干后，按项目习惯归档 `agent-system-prompt` 变更。
