# Tasks

## 1. 上下文窗口解析、动态预算与超长错误识别

- [x] 1.1 在 `backend/internal/config` 与 `backend/internal/agent` 实现不改变公开目录 JSON 兼容性的三级静态窗口解析（`EffectiveContextWindow`）、输出安全垫与真实输入预算计算、纯 Go 保守字符估算与上步未校准原始估算/实测 `InputTokens` 比例校准，新增白名单 `CONTEXT_TOO_LONG` 及 HTTP 400/413 看门狗受控特征识别，并通过 `go test -race ./internal/config/... ./internal/agent/... ./internal/httpapi/...` 验证（含既有 `models_test.go` 兼容与 400/413 滞留错误体单测）。

## 2. 锚点回放、L1/L3 压缩与读写安全门控闭环

- [x] 2.1 在 `backend/internal/agent` 实现 `Step=0` 独立锚点提取、先算跨人 `prevActor` 再按 `cutoffEventId` 切分的轮内/连续压缩重建、严格角色交替锚点注入（含末步预算防连续 `user`）、`execution` 隔离的 L1 滞回微压缩（70% → 45% + 最近 2 个完整工具步保护 + 已成功旧 `write_file` 安全 JSON 折叠）与 L3 整步/整轮闭合硬裁剪，补齐旧写入正文折叠与 `edit_file` 整读继承来源依赖失效的 P0 门控闭环，迁移原 `historyBudget` 测试并通过 `go test -race ./internal/agent/...` 验证。

## 3. L2 运行中自动摘要与 Mock 确定性离线摘要

- [x] 3.1 扩展 `EventSink.RecordCompaction`（复用 `runAccess.operation` 撤销守卫、禁推流、单 Run 限尝试 2 次、不扣 `MaxSteps`、Token 累加与明确错误降级矩阵），在 `ChatRequest` 增加内部 `Purpose` 字段以在 `MockClient` 区分确定性离线摘要与末步无工具软收尾，补齐 `TestRunCapabilitiesRevoked`、L2 降级/熔断与连续压缩单测并通过 `go test -race ./internal/agent/...` 验证。

## 4. 解耦的空闲手动压缩内核与 HTTP 接口

- [x] 4.1 在 `backend/internal/storage`、`backend/internal/agent` 与 `backend/internal/httpapi` 实现零表迁移的 `max_steps=0` 独占压缩 Run（`StartAgentCompactionRun`、持久化 `MaxSteps!=0` 跳群聊卡、成功终态同事务原子插入手动锚点、预约移交兑现与崩溃恢复）、`Service.CompactSession`（严格前置权限互斥校验、瞬时 `starting` 登记窗口、无新历史跳过、客户端断连与 5 秒停机回收）及 `POST /api/agent/sessions/{id}/compact`（含 `ResponseController.SetWriteDeadline` 与结构化错误映射），并通过 `go test -race ./internal/storage/... ./internal/agent/... ./internal/httpapi/...` 验证。

## 5. 前端极薄 `/compact` 入口、摘要折叠条与状态一致性加固

- [x] 5.1 遵循 `frontend/AGENTS.md` 在 `frontend/src/api/client.ts`、`frontend/src/App.tsx` 与 `frontend/src/components/AgentWorkspace.tsx` 接入 `compactAgentSession`、输入框极薄 `/compact`（及可选 `focus`）分发（按 `sessionId` 隔离提交态防切会话串扰）、`compaction_summary` 可折叠展示条（不增按钮、不改整体布局与既有 `data-testid`），并修复 `mergeAgentRuns` 终态防回退、HTTP 确认游标独立与长历史持续分页、压缩 Run 状态区分及工具 `(runId, step, toolCallId)` 配对，通过 `pnpm --dir frontend build` 验证零报错。

## 6. 全量门禁与真实浏览器验收

- [x] 6.1 审阅全部后端与前端改动并精修核心中文注释，在 Windows 11 本机通过 `go test -race -count=2 ./internal/config/... ./internal/storage/... ./internal/agent/... ./internal/httpapi/...`、`go test -race -count=1 ./...`、`go vet ./...`、`pnpm --dir frontend build`、`openspec validate --all --strict` 及 `git diff --check`。
- [x] 6.2 启动本地前后端服务，经真实浏览器验证完成对话后输入 `/compact`（含附言）触发压缩、渲染可折叠摘要条、关联群聊无多余卡片、刷新页面锚点保留且续跑正常、压缩期间切换会话互不串扰以及双窗口围观同步无回退，确认控制台零报错。
