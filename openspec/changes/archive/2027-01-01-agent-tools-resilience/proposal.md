# Proposal

## Why

当前 Co-Do 的 Agent 文件工具仅支持全文件替换（`write_file`）且 `read_file` 无截断标记、缺少草稿清单透视，导致修改大文件时被迫全文续读并整篇回写，极易撑爆上下文、截断毁文件或误改前任草稿；同时执行循环对所有工具报错一视同仁计入连续失败熔断（导致 `#2` 遗留的“连读不可读文件误触熔断”问题），且 `MaxSteps=8` 撞墙时直接硬失败 `STEP_LIMIT`，用户体验割裂。

## What Changes

- **工具层升级（5 工具 → 7 工具，保持精简静态前缀）**：
  - 新增 **`edit_file`**：基于字面严格唯一锚点（`Index`/`LastIndex` 防重叠匹配）的局部原子编辑（`edits: [{oldText, newText}]`），编辑快照与草稿保存事务原子绑定（封堵 TOCTOU 并在事务内复核已有草稿 `stale`），支持纯 CRLF 文件行尾兜底与嵌套 JSON 严格校验，返回准确变更统计（含净变更抵消与 Diff 降级处理）。
  - 新增 **`list_drafts`**：先同步主目录状态再返回当前会话待审草稿清单（路径、动作、基线版本、`+增/-删` 行数、`stale` 告警与截断摘要），补齐 Handoff 换人交接视野。
  - 增强 **`read_file`**：统一逻辑行语义，保留首行 `version: vN` 兼容格式，新增总行数/当前行区间/总字节数/末尾换行元数据及 16 KiB/`maxLines`/单行超限显式截断与续读提示（保留 16 KiB 安全分页，不预检报错）。
  - 增强 **`list_files`**：新增可选 `dir` 子目录边界过滤参数（支持虚拟草稿目录，过滤后再截断 200 项）。
- **Co-Do 适配版轻量 `readFileState`（可见证据门控 + 四重守卫去重）**：
  - 在 `Service` 维护按会话隔离的有界轻量读指纹 LRU（不存正文、以 `(baseVersion, currentVersion, sha256, isDraft, stale)` 替代 `mtime`，记录完整返回行区间支持分页读全，不把行内截断末行计入完整覆盖），并严格绑定冻结的当前可见请求 `visibleEventIDs`：
    - **分级先读后写硬门控**：纯新建不存在路径 `write_file(v0)` 免读直写；`edit_file` 要求具备可见的当前指纹读取证据（允许局部读，拦截同一步首次读+盲写）；覆写已有文件或续改新增草稿的 `write_file` 要求具备可见的完整读全证据；标删已有文本保留原基线完整读取证据以维持文本墓碑恢复能力，二进制墓碑仍硬禁止。
    - **重复读安全去重**：仅在指纹未变、`!stale`、区间被完整覆盖、原正文事件仍在当前可见上下文且未因编辑失配失效时返回精简去重提示。
- **执行循环容错升级**：
  - **工具三级熔断**：L1 可预期业务观测失败保持 `hardFailures` 不变（不增也不清零）并计入 L2；L2 针对 L1 合法调用按语义规范化指纹拦截原地无进展重复盲撞（达 2 次熔断）；L3 安全违规/畸形参数/底层 IO 故障仅计 `hardFailures`（达 3 次 `TOOL_FAILURE_LIMIT`，不参与 L2，完整保住既有安全测试）。
  - **步数预算与最后一步无工具软收尾**：默认 `MaxSteps` 统一提升至 `12`（含存储层回退默认值，不迁移表结构）；当 `step == MaxSteps` 且前序已调过工具时撤掉 `Tools` 并走软收尾汇总（不改 `messages[0]`、不写脏 SQLite），正常产出非空文本则 `completed`，返回空白/仅思考或违规工具调用时拒执行并落 `STEP_LIMIT`。
- **提示词与 Mock 契约同步**：更新 `prompt.go`（保持静态无反引号，补充 7 工具、优先 `edit_file`、仅在用户要求时使用 Emoji、无工具时汇总收尾规则）与 `mock.go`（正确解析新版 `read_file` 元数据、去重回执及软收尾模式），同步更新受影响测试。
- **明确不做（Out of Scope）**：不修改 SQLite 表结构（不做 `DEFAULT 8` 迁移），不新增全局大锁/正则或模糊编辑/持久化读缓存，不实现两级上下文压缩（留作下一刀），不修改前端组件。

## Capabilities

### New Capabilities

（无新增独立能力，全部演进归属既有 `agent-runtime` 能力边界。）

### Modified Capabilities

- `agent-runtime`: 升级「策略 1 安全文件工具白名单、乐观锁保护与敏感文件拦截」「步数上限、超时、连续报错熔断与有序停机回收」和「静态系统提示词与授权工具契约协同」三项需求，纳入 7 工具契约、轻量指纹可见证据门控与去重、工具三级熔断与最后一步无工具软收尾，同时完整保留原有安全与停机约束。

## Impact

- 后端代码：`backend/internal/agent/{types.go,prompt.go,tools.go,overlay.go,readstate.go(新增),capabilities.go,context.go,service.go,loop.go,mock.go,changesets.go}`、`backend/internal/storage/{drafts.go,agent.go}` 及相关测试（`prompt_test.go`、`agent_test.go`、`changesets_test.go`、`loop_test.go`、`deepseek_test.go`、`handoff_test.go`、`history_test.go`、`runtime_test.go`、`timeout_test.go`、`storage/agent_test.go` 与新增专项测试）。
- 契约与兼容：不修改数据库表结构、HTTP/WS 响应结构或前端代码；保持静态 `messages[0]`、四层正交超时、密钥隔离、零自动重试、残缺工具不执行与底层 `executeTool` 无状态测试兼容。
