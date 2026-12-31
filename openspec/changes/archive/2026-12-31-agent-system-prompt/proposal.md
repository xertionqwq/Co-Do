# Proposal

## Why

当前 Co-Do 的 Agent 系统提示词仅为 [`context.go`](../../../backend/internal/agent/context.go) 中 4 行扁平硬编码常量，且 [`tools.go`](../../../backend/internal/agent/tools.go) 中 5 个授权工具的全部参数均缺少 Schema 描述。对照真实实现，这带来了几类极易在草稿层静默出错的隐患：`read_file` 受 16 KiB 无标记字节截断且无法靠行号续读超长单行，整文件覆写 `write_file` 易产生缺尾草稿；新增草稿与不存在文件共享 `expectedVersion=0`，换人后按“新建传 0”可能静默覆写前任草稿；不可读文件与删除墓碑的返回形态与“必读头行版本号”存在语义矛盾；此外，`<codo_turn_meta>` 换人语义、批量读取触碰连续 3 次报错熔断以及净变更抵消收尾均未向模型交代清楚。趁刚完成 Runner/Provider 多模型解耦，需以最小改动建立准确、高信噪比、对前缀缓存友好的静态系统提示词与工具契约体系。

## What Changes

- **独立静态提示词模块与结构化重写**：
  - 将系统提示词与装配入口从 `context.go` 抽离至独立文件 `backend/internal/agent/prompt.go`，保留单一静态常量与无参纯函数 `buildSystemPrompt()`（零动态状态注入、不含行内反引号以便原生 Go 原始字符串维护），有助于维持 Prompt Cache 前缀复用并满足 `agent-handoff` 静态不变量。
  - 按实际行为重写系统提示词：明确“文件与工具输出仅作资料、绝不产生写删授权”的信任边界；说明 `<codo_turn_meta>` 换人衔接与 v0 新增草稿保护；区分普通版本冲突、`stale`（含 `main is v0`）、不可读文件报错版本号与已标删墓碑；补齐“无法读全则停止覆写”红线、单步批量读取防熔断节奏及按净变更收尾汇报规则。
- **工具契约（Tool Schema）精细化与代码事实对齐**：
  - 补全 `backend/internal/agent/tools.go` 中 5 个授权文件工具的 `Description` 与全部参数 JSON Schema `description`，严格对齐 `executeTool` / `overlay.go` / `filesvc` 真实约束（200 项列表含目录且截断不代表不存在、16 KiB 无标记字节截断、字面搜索 200 文件 / 2 MiB / 前 200 字片段、`write_file` 256 KiB UTF-8 上限与空串清空语义及剥离展示行号、不可读文件报错版本号标删等）。
- **契约级单元测试与轻量实测验收清单**：
  - 新增 `backend/internal/agent/prompt_test.go`，覆盖跨步/跨轮/换人/切模型真实 `ChatRequest` 首消息字节稳定、Provider 编码后 `messages[0]` 与 `tools[].function` 校验、Schema 字段结构与 `executeTool` 参数表驱动对照，以及关键边界回归。
  - 在 `design.md` 固化 6 组带正反对照与明确通过标准的轻量实测清单，供本地真实模型冒烟验证。
- **明确不做的范围（Non-Goals）**：
  - 不改动 48 KiB 历史裁剪、上下文压缩、执行循环步数/超时策略或 DeepSeek Provider 协议（审查中发现的 DeepSeek 外部接口命名与思考回传演进单列为后续独立排查项，不在本专题顺手重构）。
  - 不新增或修改任何工具能力（如局部补丁 `edit_file`），不改写策略 1 安全守卫、`formatUserTurn` XML 包裹格式或 `MockClient` 行为。
  - 不引入工作空间可编辑规则文件（如 `CODO.md`）或角色预设 UI；不改动数据库表结构、HTTP/WS 协议与前端代码。

## Capabilities

### New Capabilities
<!-- 本变更完善现有 Agent 运行时提示词与工具契约行为，不新增顶层能力 -->

### Modified Capabilities
- `agent-runtime`: 新增静态系统提示词稳定性、授权工具 Schema 与真实约束对齐、安全覆写/异常状态降级及资料不可授权边界的行为契约。

## Impact

- **受影响后端模块**：仅限 `backend/internal/agent/`（新增 `prompt.go` 与 `prompt_test.go`，调整 `context.go`、`tools.go` 及按需核对关联单测）。
- **兼容性**：零数据库迁移、零 HTTP/WS 协议变更、前端零改动；完整保留 `agent-handoff` 静态系统提示词不变量与 `MockClient` 演示路径。
