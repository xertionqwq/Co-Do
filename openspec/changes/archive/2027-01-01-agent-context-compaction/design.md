# Design

## Context

详见 `proposal.md` 的背景说明。本设计严格遵守既有架构红线：
- SQLite `agent_events.run_id` 具备 `NOT NULL REFERENCES agent_runs(id) ON DELETE CASCADE` 外键，`agent_runs` 具备部分唯一索引 `idx_agent_runs_one_running`；本变更零数据库表迁移。
- 既有主规格要求 `messages[0]` 静态系统提示词字节级稳定、密钥三层隔离、5 秒优雅停机回收、`GET /api/agent/models` 响应结构向后兼容，以及 `NativeRunner` 不持有 `*Service` / `*storage.Store` / 密钥的边界隔离。
- 第一刀已建立基于 `visibleEventIDs` 的 `readFileState` 读写证据门控（含 `write_file`/`edit_file` 产生的等价证据 `writeProof`）与四重守卫去重。

## Goals / Non-Goals

**Goals:**
- 用三级静态上下文窗口解析 + 未校准原估与实测 `InputTokens` 比例校准取代硬编码 `48 KiB` 字节预算。
- 在 `NativeRunner` 每次运行的 `execution` 私有状态内实现 L1 滞回微压缩、L2 持久化摘要锚点、L3 闭合硬裁剪与读写证据撤销闭环。
- 在 `Service` / `storage` / `httpapi` 以 `max_steps = 0` 独占压缩 Run 实现解耦的 `CompactSession` 与 `POST /api/agent/sessions/{id}/compact`，并完成前端极薄 `/compact` 分发、锚点折叠条与终态/游标一致性加固。

**Non-Goals:**
- 不新增表或字段，不做 SQLite 迁移。
- 不引入第三方 Tokenizer 库，不做启动期在线 `/models` 窗口探测。
- 不实现完整斜杠命令注册表、多命令体系或前端 `/` 自动补全弹层（由 GitHub Issue #3 独立承接）。
- 不新增独立压缩按钮，不重构 `AgentWorkspace` 整体布局与主题。

## Decisions

### 1. 三级静态窗口解析、预算计算与双轨校准
- **保持公开目录兼容性**：`AgentModelProfile.ContextWindow` 保留显式配置原义（不回填默认值，确保 `GET /api/agent/models` 既有 10/11 字段契约与档案相等性断言零破坏）。新增纯函数 `EffectiveContextWindow(p AgentModelProfile) int`：
  1. 若 `p.ContextWindow > 0`，直接使用；
  2. 否则匹配内置静态表（`deepseek-chat`/`deepseek-reasoner`: `128000`；`gpt-4o`/`gpt-4.1`: `128000`；`o1`/`o3`/`o4-mini`: `200000`；`claude-*`: `200000`；`mock-co-do`: `64000`）；
  3. 其余未知模型保守兜底 `32768`。
- **可用输入预算（严禁虚造正预算）**：
  - `outputReserve = min(clamp(window/4, 1024, 16384), window/3)`（允许测试通过小窗口档案精确触发压缩，且不为极小窗口导致负数反转）；
  - `fixedOverhead` 精确估算本次实际发送的 `messages[0]` 静态系统提示词 + 当前工具表 JSON Schema 包装开销（仅扣一次）；
  - `inputBudget = window - outputReserve - fixedOverhead`。若 `inputBudget <= 0`，表示窗口本身连固定开销都无法承载，直接进入超窗终止返回 `CONTEXT_TOO_LONG`（绝不用 `max(256, ...)` 伪造假预算）。
- **纯 Go 估算与实测校准**：
  - 字符保守估算：ASCII 按 `ceil(asciiBytes/3.5)`，非 ASCII 按 `ceil(nonASCIIRunes*1.5)`，加上消息角色/工具调用结构开销；**仅计入经跨模型编码规则实际会发送的 `Reasoning` 字段**，防止对被剥离的旧思考高估；
  - 同 Run 内 `execution` 维护 `rawEstAtLastReq`（上一份普通推理请求的**未校准原始总估算**，含固定开销）与 `tokenScale`（初始 `1.0`）；当普通推理收到 `result.Usage.InputTokens > 0` 时更新 `tokenScale = clamp(float64(actual)/float64(rawEstAtLastReq), 0.85, 2.5)`，避免用已校准值反算引起振荡；L2 无工具摘要的 Usage 只计账单，不污染普通推理的 `tokenScale`。

### 2. 零表迁移持久化锚点、严格重建不变量与跨人衔接
- **独立控制事件（`Step = 0`）**：`compaction_summary` 统一以 `Step = 0`、`Role = "system"`、`ActorID = "agent"` 写入 `agent_events`，摘要正文在 `Content`，严格 JSON 元数据在 `ToolArgsJSON`：
  ```json
  {"version":1,"cutoffEventId":123,"trigger":"auto","compactedEvents":18,"focus":""}
  ```
  - 上下文构建前，**先分离所有 `compaction_summary` 事件与普通事件**，确保锚点绝不进入 `closedStep` 分组也不通过 `MAX(step_count, ?)` 污染运行步数。
- **切分与连续压缩不变量**：
  - 为每个闭合步记录 `{firstID, lastID, messages, toolOKs}` 边界（修复无工具最终回复无 ID 边界的问题）；
  - `cutoffEventId` 指向**已被摘要覆盖的最后一个普通事件 ID**，必须严格落在某完整闭合步或完整轮次的末尾；锚点自身 `event.ID` 仅用于判定“最新一条合法锚点”；
  - 元数据损坏、未来 ID 或指向不完整半步的锚点一律跳过并安全回退至上一合法锚点；
  - 连续压缩时，新摘要必须同时输入**上一条有效摘要 + 新增待压缩区间**，且新 `cutoffEventId > 旧 cutoffEventId`；
  - **换人衔接 `prevActor` 不变量**：先遍历全量历史过滤残缺轮次，基于真实 `user_message.ActorID` 计算并注入所有轮次的 `<codo_turn_meta speaker_changed_from="...">`（压缩 Run、摘要锚点与确认消息不更新 `prevActor`），之后再应用 `cutoffEventId` 切分与裁剪。
- **严格角色交替注入（兼容 DeepSeek-Reasoner 与末步收尾）**：
  - `messages[0]` 永远保持静态系统提示词字节不变；
  - 存在合法锚点时，紧跟 `messages[0]` 注入合成角色对（使用独立合成身份，不带历史 `RunID` / `Reasoning` / `ToolCalls`，保留真实消息原有 `RunID`/`Step`/`ToolCallID` 供 `wireIDs` 清洗）：
    1. `role: "user"`：`<codo_compaction_summary>...</codo_compaction_summary>`（声明仅为历史摘要与压缩时刻已知草稿快照，不代表新任务或写删授权，实时草稿以 `list_drafts` 为准）；
    2. `role: "assistant"`：固定简短确认句。
  - 跨 `cutoffEventId` 的历史轮次与当前轮：保留该轮原始 `user_message` 一次 + 所有 `step.lastID > cutoffEventId` 的完整闭合步，绝不丢失该轮最终回复；
  - 末步软收尾：若拟追加 `budgetReminder` 时末尾消息已为 `role: "user"`（例如残缺步骤被丢弃），则将 `<codo_budget_notice>` 附入该 `user` 消息副本，杜绝连续两个 `user` 角色；正常 `tool → user(budgetReminder)` 路径保持不变。

### 3. L1 滞回微压缩、P0 读写证据撤销闭环与 L2/L3/L4 防线
- **L1 滞回微压缩（70% → 45%，状态隔离在 `execution`）**：
  - `NativeRunner` 保持无状态；单调推进的 `microCompactCutoffID int64` 保存在 `execution` 内，按配对工具步结果事件 ID 推进；
  - 保护窗口：按**真实完整工具步**倒数保护最近 `2` 步（及 `<= 512` 字节短观测）；
  - 每步先对 `<= microCompactCutoffID` 的既有候选重新应用折叠（防抖保 Prefix Cache），再校验水位；若 `>= 70%` 才继续向后推进 `microCompactCutoffID` 批量折叠直至 `<= 45%` 或无候选；
  - 折叠对象（仅改发给模型的副本，不改 DB）：
    1. 保护区前的大体积只读工具结果（`read_file`/`search_files`/`list_files`/`list_drafts` > 512 B）→ 单行结构化占位符（保留路径、版本、区间与原字节数）；
    2. 保护区前且**配对 `tool_result.ToolOK == true`** 的旧 `write_file` 参数中解码后 `content > 512 B` → 严格校验顶层 JSON（跳过非法/重复键/非字符串），仅替换 `content` 为简短占位说明，保持合法 JSON 对象。
- **P0 读写证据撤销闭环（解决盲写漏洞）**：
  - 折叠 `read_file` 输出时，清除其 `resultID`；
  - **折叠旧 `write_file.arguments.content` 时，必须同时清除其配对 `tool_result` 的 `resultID`**，撤销其写入等价证据资格；
  - **`readFileState` 中的 `writeProof` 扩展来源依赖**：`edit_file` 继承此前整读资格（`full`）时，记录所依赖的源读取/写入事件 ID 列表；判定 `full` 有效时必须校验全部来源依赖事件仍在当前 `visibleEventIDs` 中（一旦原始 `read_file` 被折叠或 L3 裁掉，继承的整读资格立刻失效，要求重读）；
  - **唯一冻结时机**：完整执行 `锚点重建 → L1 → 必要时 L2 并重建 → L3 → 组装最终普通推理请求` 后，基于最终请求实际存活的 `resultID` 提取唯一 `visibleEventIDs` 并调用一次 `forStep(visible)`；摘要请求绝不调用 `forStep`。
- **L2 自动摘要与错误降级矩阵**：
  - 触发：经 L1 后仍 `>= 85%`，且本 Run **已发起 L2 尝试次数 `< 2`**（无论成败均计数），且存在最新锚点之后、最近 2 步热区之前的完整闭合可压缩内容；
  - 独立摘要预算与 `Purpose = "compaction"`：`ChatRequest` 新增内部字段 `Purpose string`（不序列化到上游 JSON），`MockClient` 优先按 `Purpose == "compaction"` 返回含 `<identifiers>` 的确定性离线摘要，不与末步无工具软收尾混淆；摘要请求不带工具表、使用独立预算，仅将装得下的最早完整闭合前缀连同上一有效摘要送入模型，并**只按实际送入内容推进 `cutoffEventId`**；接受的摘要正文上限 4000 字符；
  - `EventSink` 新增 `RecordCompaction(ctx context.Context, content, metaJSON string) (storage.AgentEventRecord, error)`：复用 `runAccess.operation(caller)` 撤销守卫，固定 `Step = 0`，成功提交后立即广播 `agent.event` 并追加到 `x.History`；摘要阶段严禁调用 `EmitDelta` / `FinishStepDelta`，`StepCount` 仅在真正进入普通推理时递增，摘要 `Usage` 经 `Usage.add` 累加；
  - **错误降级矩阵**：
    - 父级取消 / 服务停机 / `RUN_TIMEOUT` → 立即按原终态优先级终止；
    - `AUTH_FAILED` / `QUOTA_EXHAUSTED` / `RATE_LIMITED` / `INTERNAL_ERROR`（落库失败）→ 按主规格立即熔断；
    - L2 自身 `STEP_TIMEOUT` / `STREAM_IDLE_TIMEOUT` / `INVALID_STREAM` / `OUTPUT_TRUNCATED` / `CONTENT_FILTERED` / `CONTEXT_TOO_LONG` / 空白或超长不合格摘要 / 违规返回工具调用 / 压缩后无实质净收益 → 不落锚点、不执行工具、直接降级进入 L3 硬裁剪兜底。
- **L3 确定性硬裁剪与 L4 上游 `CONTEXT_TOO_LONG`**：
  - L3 按完整闭合旧轮次、再按当前 Run 最早完整闭合工具步（`assistant + 全部对应 tool_result` 整步）成对移除，最低保护 `messages[0]`、当前 Run `user_message` 与最新一步；耗尽候选后若必要内容仍超预算，直接以 `CONTEXT_TOO_LONG` 失败；
  - L4 在 `errors.go` 新增白名单 `CONTEXT_TOO_LONG`，`deepseek.go` 的 `statusError` 在既有 `streamCtx`/看门狗保护下对 HTTP 400 与 413 限量读取 ≤ 64 KiB，优先匹配结构化 `error.code/type`（如 `context_length_exceeded`）与明确上下文长度 `error.message` 特征映射为 `CONTEXT_TOO_LONG`（普通 400/413 维持 `UPSTREAM_ERROR`），并在非 2xx 解析结束时执行看门狗到期裁决。

### 4. 解耦的空闲手动压缩内核、HTTP 写期限与前端极薄接入
- **持久化 `max_steps = 0` 压缩 Run 契约（零表迁移）**：
  - 抽取 `storage` 共享启动校验事务，拆出 `StartAgentCompactionRun`：显式写 `max_steps = 0, step_count = 0`、不插 `user_message`，共享操作者/控制权/非 running/无预约锁/模型快照与 `revision` 复核及唯一索引，并返回 `session`、`run`；
  - `FinishAgentRun` 直接以持久化字段 `r.MaxSteps != 0` 决定是否调用 `insertAgentSummary` 写群聊状态卡——**正常结束、失败、取消、5 秒停机、崩溃重启 `RecoverInterruptedAgentRuns` 全路径零群聊卡**，同时完整保留 `scheduled_run_id` 预约移交兑现；
  - `FinishAgentRunInput` 增加可选 `CompactionEvent *AppendAgentEventInput`：手动压缩仅在终态裁决为 `completed` 时，在 `FinishAgentRun` 同一事务内原子插入 `compaction_summary` 事件并返回，提交后按序广播 `agent.event` 与 `agent.run.finished`，彻底消除“Run 取消/失败却残留锚点”窗口。
- **`Service.CompactSession` 并发与超时治理**：
  - 严格顺序：1) 校验未停机、`operator` 非空、`focus` 合法 UTF-8 且 `<= 500` Unicode 字符 → 2) 读取会话快照并校验成员、控制权、非 running、无预约移交锁 → 3) 加载历史提取最新锚点之后的可压缩闭合历史轮次（包含至少一个有效闭合步的已结束历史轮次），无则直接返 `Compacted: false`（不建 Run 不调模型）→ 4) 解析模型并在 `StartAgentCompactionRun` 复核同一快照（`ErrSnapshotChanged` 时重读并重算历史，最多重试 1 次）；
  - 生命周期锁：`starting[sessionID]` **仅覆盖启动占位到 `activeRuns` 登记完毕的瞬时窗口**，登记后立即关闭删除 `starting[sessionID]`，确保压缩期间并发 `StartRun`/重复 `/compact` 立即返 409、`CancelRun` 与 `Close` 立即生效；`wg` 保持至终态写库广播结束；
  - 启动压缩 Run 后立即广播 `agent.run.started`（含 `session` 与 `run`）；客户端取消 `ctx.Done()` 同步触发压缩取消；`POST /api/agent/sessions/{id}/compact` 在执行前通过 `http.NewResponseController(w).SetWriteDeadline(...)` 将单次响应写期限延长至覆盖 `StepTimeout + 15s`，规避生产 30 秒默认 `WriteTimeout` 截断；手动压缩失败映射到明确 HTTP 错误码与结构化错误响应。
- **前端极薄 `/compact` 转发与一致性加固**：
  - 前端在 `handleStartAgentRun` 前加极薄解析：仅精确识别 `/compact` 与 `/compact <focus>`（空白分隔，校验并交由后端执行 `<= 500` 字符限制），不误拦 `/compactx`、`/src/main.go` 等普通文本；
  - 提交禁用与成功清空绑定到具体 `sessionId`，压缩期间切换会话互不串扰；
  - `mergeAgentRuns` 保护已终态 Run 不被迟到 HTTP `running` 快照回退，活跃 Run `stepCount` 只增不减；清空流式缓冲核对 `runId`；
  - 同步 `/compact` 返回的 `event` 仅按 ID 合并去重，**绝不推进 `confirmedAgentEventIdRef`**；解除 `syncAgentSession` 20 页硬停限制（以 `hasMore && nextCursor > cursor` 加无进展保护持续补拉）；
  - `AgentWorkspace.tsx` 针对 `ev.kind === 'compaction_summary'` 在孤立 `tool_result` 兜底前渲染简洁折叠条（以 `ev.id` 为展开键、沿用暗色基线和安全 Markdown 渲染，不增按钮）；活跃态 `maxSteps === 0` 显示“正在整理上下文”，最近任务结果提示优先取 `maxSteps > 0` 的 Run；顺手将前端工具调用与结果配对键升级为 `(runId, step, toolCallId)` 消除跨 Run 编号冲突。

## Risks / Trade-offs

- **[Risk] 压缩 Run 落入 `agent_runs` 影响“最近 Run 状态”展示** → 保留统一存储与锁模型，前端通过 `maxSteps === 0` 精确区分压缩 Run 与普通任务 Run 的提示文案，不改变会话活跃锁语义。
- **[Risk] 极小配置窗口（如 4096）叠加静态提示词和工具 Schema 导致固定开销超出窗口** → 不伪造假正预算，L3 耗尽后明确以 `CONTEXT_TOO_LONG` 快速失败并提示用户调整模型窗口配置。
- **[Risk] L2 摘要内容过长反噬后续上下文窗口** → 摘要提示词约束精简长度且服务端校验上限 4000 字符，超限视为不合格摘要降级 L3。
