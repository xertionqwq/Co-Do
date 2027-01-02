# Design: Agent 工具升级、可见指纹门控与执行容错

## Context

详见 [proposal.md](./proposal.md)。本次涉及 `backend/internal/agent/` 与 `backend/internal/storage/{drafts.go,agent.go}`（零表结构变更）：
- 现有 5 工具仅支持整篇 `write_file`，`read_file` 16 KiB 无截断标记，无草稿清单工具；`overlay.go` 的 `editDraft` 在落库前重新查 `Changesets`，`storage/drafts.go` 对已有草稿未复核主目录 `stale`。
- 现有 `loop.go` 默认 `MaxSteps = 8`，`toolErr != nil` 一律 `failures++` 到 3 熔断，撞步数硬失败 `STEP_LIMIT`。
- 现有 `mock.go` 的 `noteStep`/`changesetStep` 解析 `read_file` 返回正文并回写 README 草稿，`mockTurn` 从最后一条 `user` 向前收集工具观测。
- 现有 `prompt.go` 与 `prompt_test.go` 要求 `messages[0]` 静态且不含反引号。

## Goals / Non-Goals

**Goals:**
- 升级为 7 个精简静态工具（增 `edit_file`、`list_drafts`，增强 `read_file` 与 `list_files(dir)`），`edit_file` 实现原始快照绑定事务与严格唯一锚点替换。
- 实现 Co-Do 轻量 `readFileState`（无正文、内容指纹、分页完整行区间累计、绑定冻结的 `visibleEventIDs`），同时支撑分级先读后写硬门控与四重守卫去重，并保留文本墓碑恢复能力。
- 实现 L1/L2/L3 三级熔断与 `DefaultMaxSteps=12` 下的最后一步无工具软收尾，完整同步 `prompt.go`、`mock.go` 及全部受影响单测。

**Non-Goals:**
- 不改 SQLite 表结构（不做 `DEFAULT 8` 迁移）、HTTP/WS 响应结构或前端组件；不引入全局工作空间大锁、正则/模糊编辑或持久化读缓存。
- 不实现两级上下文压缩（但 `visibleEventIDs` 与读证据机制天然兼容下一刀微压缩）。
- 不对 `read_file` 做读前 >256KB 直接报错；不在后端硬拦截 Emoji（进 `prompt.go` 软规范）。

## Decisions

### 1. `edit_file` 三段式原子闭环与 TOCTOU / CRLF / 嵌套 JSON 守卫

- **工具清单（7 个静态工具）**：`list_files`、`read_file`、`search_files`、`list_drafts`、`edit_file`、`write_file`、`delete_file`（`normalizedArgs` 同时兼容 `list_files` 与 `list_drafts` 空参 `{}`）。
- **嵌套 JSON 严格校验（`tools.go`）**：
  - `edit_file` 顶层参数 `{ path, expectedVersion, edits, summary? }` 中 `edits` 先解码为 `[]json.RawMessage`（长度 `1..20`），对每个元素独立执行严格对象校验：拒绝 `null` 元素、拒绝字段值为 `null`、拒绝重复键、未知字段与非契约大小写变体；用指针或显式字段标记区分缺失 `newText`（L3 拒）与合法空串 `newText: ""`（局部删除）；`oldText == ""` 归 L3 畸形参数；`oldText == newText` 归 L1 业务观测失败；拒绝非法 Unicode 代理项被静默替换为 `U+FFFD`。保留历史回放校验（`validObject`）与工具执行校验的区别。
- **严格唯一锚点与纯 CRLF 行尾保护**：
  - 在 `cur` 上依次应用 `edits[i]`，**使用 `first := strings.Index(cur, target)` 与 `last := strings.LastIndex(cur, target)` 判定唯一性**（彻底消除 `strings.Count("aaa", "aa") == 1` 的重叠匹配漏洞）：`first != last` 整批拒绝（L1，并使该路径读去重失效）。
  - 行尾策略：预检原文件为 `pureCRLF`（含 `\r\n` 且无孤立 `\n`）、`pureLF` 或 `mixed`：
    - `pureCRLF`：精确命中时禁止匹配区间从 `\r` 与 `\n` 之间切开（防止留孤立 `\r`）；精确未命中（`first < 0`）且 `oldText` 不含 `\r\n` 时转成 CRLF 兜底再做 `Index`/`LastIndex` 唯一检查；**无论精确命中还是兜底命中**，`newText` 均先 `\r\n→\n` 再 `\n→\r\n` 保持整文件纯 CRLF 风格。
    - `pureLF` / `mixed`：仅执行严格字面精确匹配，不自动推断行尾。
    - 全程逐字节保留未命中正文、空行与末行有无换行。校验最终正文 ≤ `256 KiB`、合法 UTF-8、无 NUL。
- **编辑快照与保存事务原子绑定（消除 TOCTOU，同步保护 `write_file`/`edit_file`/`delete_file`）**：
  - `edit_file` 从读取编辑原文的**同一份快照**提取预期锚定信息：`PendingID`、`PendingRevision`、目标条目既有 `DraftSHA256`（若已有草稿）、`BaseVersion`、`BaseSHA256`、`BaseSizeBytes`，显式传入内部草稿保存函数，禁止保存前重查 `Changesets` 覆盖原 `PendingRevision`。
  - 在 `backend/internal/storage/drafts.go` 的 `SaveAgentDraft` 事务内：
    1. 校验预期 `PendingRevision` 与目标草稿预期 `DraftSHA256`（若传入），防止并发写入覆盖；
    2. 对**已有草稿条目同样查询主目录当前 `files` 记录**并复核 `(CurrentVersion, SHA256, SizeBytes)` 与草稿 `Base` 一致，若主目录已变化（即 `stale`）则直接返回 `ErrDraftStale`（新增哨兵错误，映射为 L1 业务观测提示控制者或管理员先撤销过期草稿）。
- **结构化草稿结果与准确回执**：
  - 区分 `unchanged`（`after == before`，如 `A→B→A` 未改任何字节）、`reduced`（改回与主目录一致抵消并移除草稿）、`updated`（草稿新建或更新）。
  - 复用 `ChangesetDiff.compare(before, after, false)` 统计本次变更行数；若 `d.Truncated` 或 `d.IsBinary`，回执明确写“行数统计超限”，绝不伪造 `+0/-0`。

### 2. `read_file`、`list_files(dir)` 与 `list_drafts` 增强

- **`read_file`（`tools.go`）**：
  - 统一按逻辑行拆分（与 `strings.Lines` 一致，正确处理空文件、仅含 `\n`、无末尾换行、连续空行、CRLF），所有头尾文本（版本头、`stale` 提示行、`range` 元数据行、截断尾注）全部计入 16 KiB 总上限，防范极大 `startLine`/`maxLines` 加法溢出。
  - 首行保持 `version: vN`（或 `version: vN (draft)` / 既有 `stale` 提示行）；次行输出 `range: lines A-B / total T (X bytes, trailing_newline=true|false)`（空文件 `range: empty file (0 bytes)`；`startLine > T` 返回越界提示且不建立有效读取证据）。
  - 显式截断提示：触达 `maxLines` 提示剩余行数与 `startLine=B+1`；触达 16 KiB 行内截断（且该末行不计入完整覆盖）若首行即超限提示单行超过 16 KiB 无法按行完整读取，否则提示第 `B` 行未完整返回、可用 `startLine=B` 续读；行间满 16 KiB 提示 `startLine=B+1`。
- **`list_files(dir)` 与 `list_drafts`（`overlay.go`、`tools.go`）**：
  - `list_files` 可选 `dir` 经安全路径与敏感路径校验；先完成全量 Overlay 合成（含仅存于草稿的虚拟目录），再按精确目录边界 `dirKey + "/"` 过滤，最后截断前 200 项；目标目录不存在或为文件返回 L1 业务观测失败。
  - `list_drafts` 先经 `buildOverlaySnapshot`（触发主目录元数据同步）再输出待审草稿清单，过滤敏感路径、对每条 `summary` 和总输出施加合理长度上限并标明截断；Diff 降级时如实标注而非输出 `+0/-0`。

### 3. Co-Do 轻量 `readFileState`（可见读取证据门控 + 四重守卫去重）

- **轻量数据结构（`readstate.go`，绝不缓存正文）**：
  - `Service` 持有互斥锁保护的有界两级 LRU（全局最多 256 会话、单会话最多 64 路径，键统一用 `safepath.PathKey`，锁内绝不做 I/O 或 DB 调用）。
  - 文件指纹：`fileFingerprint{ BaseVersion, CurrentVersion int, ContentSHA256 string, IsDraft, Stale bool }`（主文件直接来自同一次 `GetContent` 返回的 `Version`/`SHA256`/正文；草稿来自 Overlay 项的 `BaseVersion`/`CurrentVersion`/`DraftSHA256`/`Stale`）。
  - 单路径状态记录：
    - `reads`：同一指纹下按行号维护的**已完整返回行区间列表**（每条 `{StartLine, EndLine, EventID}`；行内截断末行不计入；支持连续分页 `[1,100]+[101,200]` 合并覆盖 `[1,totalLines]` 达成 `FullRead`，且同指纹后续局部读绝不降级已有完整覆盖）；
    - `writeProof`：由成功 `write_file`/`edit_file` 落盘产生的等价证据（`{Fingerprint, FullRead, EventID}`——`write_file` 为 `FullRead=true`，`edit_file` 仅当写入前已有可见完整读证据时才保持 `FullRead=true`，否则为 `false`）；
    - `tombstoneProof`：`delete_file` 标删已有文本时保留原基线的完整读取证据（`{BaseVersion, BaseSHA256, EventIDs}`），支持原基线与可见整读均匹配时通过 `write_file` 恢复为修改草稿（删除 v0 新增草稿清空全部状态）；
    - `dedupInvalidated bool`：`edit_file` 匹配失败时置 `true`，强制下一次有效 `read_file` 返回真实正文。
- **冻结 `visibleEventIDs` 与精确回绑时序（杜绝同一步盲写与裁剪死循环）**：
  - `buildMessagesWithMembers`（保持旧签名兼容或内部新增 `buildContextWithMembers` 返回 `(messages, visibleEventIDs)` 避免破坏 `handoff_test.go` 直接调用）仅从**最终保留进入模型请求的闭合步骤与轮次**提取不可变 `visibleEventIDs`。
  - 每步模型调用前，Runner 通过私有可选接口将本步冻结的 `visibleEventIDs` 注入 `runTools`；工具执行返回私有结构（含待提交的读/写/删证据与 L1/L3 分类），**仅当 `RecordToolResult` 成功落库拿到真实 `event.ID` 后**才回绑 `EventID` 并写入 LRU——本步刚产生的 `event.ID` **不在本步冻结的 `visibleEventIDs` 中**！
  - 结果保证：
    1. 同一步生成 `read_file + write_file/edit_file` → 首次读事件不在当前冻结 `visibleEventIDs` 中，直接拦截盲写；
    2. 同一步首次连读同一文件两次 → 第一次结果尚不可见，两次均返回真实正文；
    3. 下一轮或跨轮原事件被 48 KiB 裁剪出 `visibleEventIDs` → 去重与写门控同步失效，强制重读；
    4. 去重提示成功落库时，**绝不覆盖**原始正文的 `EventID`；
    5. `CommitChangeset`、`DiscardChangeset`、`delete_file` 与净变更抵消成功后按 `PathKey` 失效受影响路径缓存（文本标删仅保留 `tombstoneProof`）；
    6. 真实 Run 网关缺少 tracker 时保守拒绝依赖读取证据的写入；底层 `s.executeTool`（无 tracker）保持向后兼容。
- **重复读去重 4 重守卫**：仅当 ① 当前指纹 == 缓存指纹、② `!Stale`、③ 请求的有效行区间被**当前仍位于 `visibleEventIDs` 中的已完整读取区间**完全覆盖、④ `!dedupInvalidated` 全部满足时，才返回精简去重提示。

### 4. 工具三级熔断与语义规范化 L2 指纹

- 工具层引入带 `Unwrap() error` 的内部错误类型 `toolFailure{kind, err}`（`toolFailureExpected` 为 L1、`toolFailureHard` 为 L3，未包装错误默认 L3，零破坏 `ToolGateway.Invoke` 签名与 `errors.Is` 测试）：
  - **工具成功**：`hardFailures = 0`；仅当产生**真实有效进展**（取得新正文读取证据而非去重提示/越界读，或写改删实际改变文件/草稿状态而非 `unchanged`）时，清理对应目标路径键关联的 L2 重复失败计数。
  - **L1 可预期失败**（不存在、非文本不可读、已标删/重复标删、目录不存在、版本冲突、`ErrDraftStale`、未读门控、`edit_file` 未匹配/多匹配/新旧相同）：`hardFailures` **保持不变（绝不增也不清零）**；生成 L2 语义指纹（`toolName` + 规范化 `PathKey` + 补齐默认参数如 `startLine=1`/`maxResults=30` + 保留 `edits[]` 顺序与原始文本 + 排除 `summary`），当前 Run 内同指纹失败累计达 **2 次**立即触发 `TOOL_FAILURE_LIMIT`。
  - **L3 硬失败**（未授权工具、路径穿越、敏感文件、畸形 JSON/嵌套 `null`/重复键、路径冲突、草稿数超上限、底层 IO/DB 故障）：`hardFailures++`，达到 `MaxConsecutiveToolErrs (默认 3)` 触发 `TOOL_FAILURE_LIMIT`；**不参与 L2 计数**（保住 `TestHardLimits` 3 次 `run_shell` 与安全演示 3 条越权契约）。

### 5. `DefaultMaxSteps = 12`、最后一步无工具软收尾与 `MockClient`/`prompt.go` 同步

- `DefaultMaxSteps`（`agent/types.go`）与存储层回退默认值（`storage/agent.go`）统一调整为 `12`（不改数据库 `DEFAULT 8` 建表定义，不做迁移）。
- `NativeRunner` 维护 `usedTools bool`；当 `step == spec.MaxSteps && x.usedTools` 时进入软收尾模式：
  - `ChatRequest.Tools = nil`；
  - 在 `req.Messages` 末尾临时追加一条系统预算收尾引导（仅驻留请求内存切片，不写 SQLite、不改 `messages[0]`，明确声明仅用于步数预算收尾、不代表新任务或新增授权）；
  - 严格执行末步裁决表：
    - 已用工具 + 合法返回非空纯文本 → 正常落库 `assistant_message` 并 `completed`；
    - 已用工具 + 返回空白/仅思考或违规返回 `ToolCalls` → 拒执行、不落库该步、`FinishStepDelta(step, false)`、`failed / STEP_LIMIT`；
    - `MaxSteps == 1` + 直接回答 → `completed`；`MaxSteps == 1` + 返回 `ToolCalls` → 拒执行、不落库、`failed / STEP_LIMIT`；
    - SSE 断流/截断/超时/取消/停机 → 严格维持既有错误码与优先级，且保留前序已确认步骤的 Usage、事件与草稿。
- **`prompt.go` 静态契约更新**（无反引号、字节静态）：同步 7 工具职责、优先 `edit_file` 局部修改、先读后写与显式截断续读、仅用户明确要求时使用 Emoji、无工具时仅汇总收尾规则，保留全部既有安全与恢复约束。
- **`mock.go` 适配**：
  - 正确解析新版 `read_file` 输出（跳过 `version:`/`range:` 元数据行与尾注，仅提取真实正文行）；
  - 遇到去重回执时从 `req.Messages` 可见历史中回溯该路径最近一次真实 `read_file` 正文，保证 `TestMockNotesAndDenials` 与 `TestChangesetMock` 草稿完整字节零污染；
  - `len(req.Tools) == 0` 软收尾请求时，跳过末尾临时收尾提示，基于原始用户任务和本轮已有观测直接返回汇总。

## Risks / Trade-offs

- **[Risk] DeepSeek 新版思考模式在“无工具收尾步之后的新一轮带工具请求”中可能要求携带上一轮思考内容** → 保持现有 `none / turn_tools / history_all` 编码模式并补齐三模式软收尾及续轮回放单测；保持零自动重试，不擅自改变现有模型档案默认策略。
- **[Risk] 内存读状态重启清空** → 刻意采取保守安全策略，重启后要求重读 1 步，绝不盲改。
- **[Risk] 同会话已有草稿在 `SaveAgentDraft` 复核 `stale` 后，需确保底层 `prompt_test.go` / `changesets_test.go` 有关 `stale` 行为的测试保持一致** → 主规格本就要求遇 `stale` 停止写改删并由控制者或管理员先撤销，使底层事务与上层规则彻底统一。
