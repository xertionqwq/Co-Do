# Proposal

## Why

当前 Co-Do 的 Agent 上下文拼装写死为 `48 KiB` 原始字节倒序硬截断，与模型真实上下文窗口（`ContextWindow`）和上游实测 `InputTokens` 脱节：旧轮次直接丢弃导致早期结论失忆，单次 12 步 Run 内部永不裁剪又容易在连续读改文件时撑爆窗口，且会话空闲时缺乏类似 Coding Agent `/compact` 的主动整理入口。

## What Changes

- **三级静态上下文窗口解析与动态输入预算**：保留 `AgentModelProfile.ContextWindow` 的显式配置语义，新增无副作用的窗口解析（显式配置 > 内置常见模型静态表 > 32K 保守默认值），结合输出安全垫、固定提示词/工具表开销、纯 Go 保守字符估算与上一步实测 `InputTokens` 比例校准动态计算输入预算，取代写死的 `48 KiB` 字节阈值。
- **运行中两级压缩、门控联动与确定性兜底**：
  - **L1 确定性微压缩**：纯内存、零模型调用，在单次运行状态内按高/低水位滞回（70% → 45%）单调折叠早于最近 2 个完整工具步的大体积只读工具输出及已成功旧 `write_file` 大正文；折叠旧 `write_file` 正文时同步撤销配对写入回执的证据资格，并对 `edit_file` 继承的整读证据绑定来源依赖，最终请求确定后再统一提取 `visibleEventIDs` 调用一次 `forStep`，彻底堵住折叠后盲写漏洞。
  - **L2 持久化摘要压缩**：经 L1 后仍达 85% 水位时发起带独立请求用途与独立预算的无工具摘要调用，输出含目标结论、`<identifiers>` 精确清单与压缩时刻历史草稿快照声明的摘要，经 `EventSink.RecordCompaction` 以 `Step = 0` 追加落库为只增不删的 `compaction_summary` 锚点事件；不改写静态 `messages[0]`、不扣减 `MaxSteps`、单 Run 限发起 2 次、Token 累加记账；明确错误降级矩阵与 Mock 确定性离线摘要。
  - **L3 确定性硬裁剪与 L4 超长错误识别**：L2 降级、耗尽次数或切小模型后仍超预算时，按完整闭合轮次/闭合工具步（`assistant + 全部对应 tool_result`）成对裁剪，最低保住 `messages[0]`、当前用户任务与最新一步；若必要内容仍无法容纳直接以 `CONTEXT_TOO_LONG` 终止；上游返上下文超长 HTTP 400/413 时限量解析特征并脱敏映射为 `CONTEXT_TOO_LONG`（零自动重试）。
- **解耦的空闲手动压缩内核与极薄 `/compact` 入口**：
  - 后端新增独立接口 `POST /api/agent/sessions/{id}/compact` 与 `Service.CompactSession`：先完成操作者/控制权/运行态/预约移交锁校验与可压缩历史判定，无新增可压缩历史时返 `compacted=false` 不建 Run 不调模型；有可压缩历史时以零表迁移的独占压缩 Run（`max_steps = 0`、不写 `user_message`）复用单 Run 互斥锁、模型快照锁、Token 账本、预约移交兑现与 5 秒优雅停机回收，将手动锚点原子写入成功终态事务，且任何终态（含崩溃恢复）均不发群聊任务状态卡；HTTP 路由通过 `ResponseController.SetWriteDeadline` 避免被 30 秒默认写超时截断。
  - 前端在提交入口做极薄 `/compact`（及可选 `focus`）分发转发，为 `compaction_summary` 事件提供轻量折叠条（不增按钮、不改整体布局与既有 `data-testid`），并补齐终态 Run 不回退、HTTP 确认游标独立与跨会话防串扰保护（完整斜杠命令系统已在 GitHub Issue #3 独立跟进）。
- **明确不做**：不做 SQLite 表结构迁移；不引入外部 Tokenizer 依赖或启动期在线 `/models` 窗口探测；不实现完整斜杠命令注册表/自动补全弹层；不改变静态 `messages[0]`、密钥三层隔离与零自动重试红线。

## Capabilities

### New Capabilities

### Modified Capabilities
- `agent-runtime`: 升级上下文窗口解析、动态预算与两级压缩（L1 微折叠与读写证据撤销、L2 持久化摘要锚点、L3 闭合硬裁剪、L4 `CONTEXT_TOO_LONG` 识别），明确压缩 Run（`max_steps = 0`）不写群聊状态卡、L2 错误降级矩阵、事件承接口压缩上报，以及解耦的空闲手动压缩接口与极薄 `/compact` 入口契约。
- `agent-handoff`: 将换人上下文结构化标注纳入动态输入预算（替代原 48 KiB 固定字节预算），并确保历史轮次经压缩锚点覆盖后仍保留正确的 `speaker_changed_from` 换人衔接。

## Impact

- 后端配置与存储：`backend/internal/config`、`backend/internal/storage`
- 后端 Agent 与接口：`backend/internal/agent`、`backend/internal/httpapi`
- 前端极薄接入（不改布局、不增按钮）：`frontend/src/api/client.ts`、`frontend/src/App.tsx`、`frontend/src/components/AgentWorkspace.tsx`
- 兼容性：零数据库表迁移，保持 `GET /api/agent/models` 既有字段数量与兼容性，兼容历史事件回放、模型切换、控制权移交（Handoff）与 Overlay 变更集审查。
