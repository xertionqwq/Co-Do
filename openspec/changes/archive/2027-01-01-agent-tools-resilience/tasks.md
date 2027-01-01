# Tasks

## 1. 7 工具契约、`edit_file` 事务闭环与只读工具增强

- [x] 1.1 在 `backend/internal/storage/drafts.go` 与 `backend/internal/agent/{tools.go,overlay.go,changesets.go}` 实现 `edit_file` 三段式原子闭环（严格嵌套 JSON 校验、`Index`/`LastIndex` 严格唯一匹配、纯 CRLF 行尾一致化保护、编辑快照绑定 `PendingRevision`/目标 `DraftSHA256` 及 `SaveAgentDraft` 事务内对已有草稿复核主目录拒绝 `ErrDraftStale`、准确区分 `unchanged`/`updated`/`reduced` 与 Diff 降级回执）、新增 `list_drafts`（先同步主目录状态并限长截断）、增强 `read_file`（统一逻辑行、保留 `version: vN`、输出范围/总行数/字节/末尾换行与 16 KiB/`maxLines`/单行超限显式截断标记）及 `list_files(dir)`（合成后按目录边界过滤再截断 200 项，支持虚拟目录），并补充并发 TOCTOU、重叠匹配、CRLF、嵌套 JSON、分页边界与 Diff 降级单测，运行 `go -C backend test -race ./internal/storage/... ./internal/agent/...` 通过

## 2. Co-Do 轻量 `readFileState`（可见证据门控与四重守卫去重）

- [x] 2.1 新增 `backend/internal/agent/readstate.go` 并接入 `service.go`、`capabilities.go`、`context.go`、`changesets.go`：实现按会话隔离的有界轻量读指纹 LRU（无正文、含 `CurrentVersion` 且 `stale` 停去重、连续分页完整行区间累计、排除行内截断末行、文本标删保留原基线整读证据支持墓碑恢复），`buildContextWithMembers` 从最终保留消息输出冻结的 `visibleEventIDs` 并仅在 `RecordToolResult` 成功落库后回绑 `EventID`；在真实 Run `ToolGateway` 中强制分级先读后写硬门控（拦截同一步读+盲写、拦截局部读后 `write_file`、保留纯新建免读与底层无状态 `executeTool` 兼容）与四重守卫去重，并在合入/撤销/删除/抵消时失效缓存，补齐专项并发与边界单测，运行 `go -C backend test -race ./internal/agent/...` 通过

## 3. 工具三级熔断与最后一步无工具软收尾

- [x] 3.1 在 `backend/internal/agent/{types.go,tools.go,loop.go}` 与 `backend/internal/storage/agent.go` 实现带 `Unwrap` 的内部工具错误分类（L1 保持 `hardFailures` 不变且进入 L2；L2 仅对 L1 合法调用按语义规范化指纹拦截 2 次无进展重复盲撞，且去重/越界/无变化不视作有效进展；L3 硬失败连错 3 次 `TOOL_FAILURE_LIMIT` 且不参与 L2），并将默认 `MaxSteps` 统一至 `12`（不迁移表结构），实现最后一步已用工具时的无工具软收尾与完整末步异常裁决（`completed` / 空白仅思考或违规工具落 `STEP_LIMIT` 且不落库不执行 / `MaxSteps==1` / 超时取消与前序用量保留），补充 `loop_test.go`、`history_test.go`（三 reasoning 模式收尾与续轮）与 `storage/agent_test.go` 回归单测，运行 `go -C backend test -race ./internal/storage/... ./internal/agent/...` 通过

## 4. 静态系统提示词、Mock 适配与受影响测试契约同步

- [x] 4.1 更新 `backend/internal/agent/prompt.go`（静态无反引号，同步 7 工具、优先 `edit_file`、先读后写、显式截断续读、仅用户要求用 Emoji、无工具收尾规则）与 `backend/internal/agent/mock.go`（剥离新版 `read_file` 元数据/尾注、去重回执回溯可见正文、识别软收尾），同步核对并更新 `prompt_test.go`（支持嵌套数组 Schema 校验）、`agent_test.go`、`changesets_test.go`（断言 README 完整字节零污染）、`deepseek_test.go`、`handoff_test.go`、`runtime_test.go`、`timeout_test.go`，运行 `go -C backend test -race ./internal/agent/...` 通过

## 5. 全量回归与规格校验

- [x] 5.1 运行全量后端竞态测试 `go -C backend test -race -count=1 ./...`、静态检查 `go -C backend vet ./...`、前端构建 `pnpm --dir frontend build` 与 `openspec validate --all --strict`，确认零回归、零竞态且规格校验全绿

## Workflow follow-up

- 待审阅通过并确认后，按项目约定归档 `agent-tools-resilience` 变更并提交。
