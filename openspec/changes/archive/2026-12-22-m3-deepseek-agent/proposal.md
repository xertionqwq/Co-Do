# Proposal: M3 DeepSeek Agent 与实时围观

## Why

完成 M0～M2 后，Co-Do 已具备受限共享文件版本库、标签页隔离身份与统一 WebSocket 实时群聊，但尚未落地最核心的「共享 Agent 工作过程」能力。本变更引入持久化 Agent 会话、Go 进程内 DeepSeek 流式工具调用循环（含安全文件工具与可控 Mock 引擎）以及基于既有 WebSocket 总线的多人实时围观，让团队把 AI 执行过程沉淀为可追溯、可延续的项目资产，并为 M4 会话接管与 M5 变更审查预留稳定地基。

## What Changes

- **后端配置、密钥隔离与健康接口扩展**：在 `internal/config` 读取 `DEEPSEEK_API_KEY`（与公开 `Config` 物理隔离，仅通过独立凭证结构注入模型客户端，严禁日志/JSON 泄露）、`DEEPSEEK_BASE_URL`（正式环境强制 HTTPS、禁止内网/重定向/userinfo 防 SSRF）、`DEEPSEEK_MODEL` 与 `CODO_AGENT_PROVIDER`（`auto`/`deepseek`/`mock`，未知值启动报错）；`/api/health` 升级版本至 `0.4.0-m3` 并回报 `agentProvider` 与 `agentModel`。
- **Agent 持久化模型（SQLite）**：增量建表 `agent_sessions`（拆分 `creator_id` 与 `controller_id` 为 M4 留位）、`agent_runs`（增加 `UNIQUE(session_id) WHERE status = 'running'` 部分唯一索引保证单会话硬互斥）与 `agent_events`；兼容旧库为 `messages` 增量增加 `meta_json` 与 `agent_run_id`（唯一防重发卡）；主进程抢占监听端口后再自动回收异常重启遗留的 `running` 任务。
- **Go 进程内 Agent 运行时（选型 1A + 2A）**：
  - 定义极简 `LLMClient` 适配器接口，实现纯标准库 `net/http` 的 DeepSeek OpenAI 兼容 SSE 流式客户端（支持 `content`、`reasoning_content` 完整回传与分片 `tool_calls` 校验聚合，拒绝残缺流执行工具）以及永不联网的确定性 `MockClient`。
  - 实现单协程 ReAct 循环与硬安全控制：按完整闭合轮次重建/裁剪上下文（防拆散 `tool_calls`/`tool` 导致上游 400）、`maxSteps` 步数上限、总/单步/工具超时、连续工具报错熔断、`context` 人工取消、单事务终态+摘要卡落盘，以及 5 秒优雅停机时按「先停新请求与取消回收 Run → 再关 WS 与 DB」顺序收尾。
  - 实现策略 1 白名单文件工具：`list_files`、`read_file`、`search_files` 与受控 `write_file`（经 Owner 拍板采用 2A 作为 M5 隔离工作副本前的过渡方案：复用 M1 `filesvc` 内部单锁写入、绑定 `expectedVersion` 防静默覆盖成员新版本、拒覆盖二进制文件、统一拦截工作空间内 `.env*`/私钥等敏感凭证文件外发，生成 `vN+1` 快照标注 `source="agent"` 并复用 `created`/`updated` 广播 `file.changed`；绝不开放宿主机 Shell）。
- **统一 WebSocket 实时围观与群聊摘要卡**：复用 M2 `/api/ws` 广播会话创建、Run 启停、经 50ms 时间窗合并防拥塞的流式 `agent.delta` 与持久化 `agent.event`；Run 终态在同一事务内向关联频道写入唯一 1 条带直达入口的 `agentCard` 状态卡，前端以已确认 HTTP 游标断线补拉去重。
- **前端 Agent 工作台**：左侧新增「Agent 会话」列表与新建入口，中央新增 `AgentWorkspace` 支持流式吐字、折叠思考/工具卡片与文件直达、操作者发送/停止与非操作者只读实时围观，群聊支持渲染 Agent 状态卡直达会话。
- **仓库卫生**：在 `.gitignore` 中补充忽略 `.archify/` 本地交互图临时目录。

## Capabilities

### New Capabilities
- `agent-runtime`: 提供工作空间级持久化 Agent 会话与 Run 管理、DeepSeek/Mock 流式推理与策略 1 安全文件工具循环、超时/步数/取消硬熔断、经统一 WebSocket 总线的多人实时围观以及群聊轻量状态通知。

### Modified Capabilities
<!-- 无既有主规格破坏性需求变更，M0/M1/M2 能力保持完全向后兼容 -->

## Impact

- **后端代码**：新增 `backend/internal/storage/agent.go`、`backend/internal/agent/`（循环、上下文构建、DeepSeek SSE 客户端、Mock 客户端、白名单文件工具）、`backend/internal/httpapi/agent.go`；微调 `config`、`filesvc`（新增单锁 `SaveTextAsAgent`）、`chatsvc` / `storage`（旧库兼容列迁移与事务内 `agentCard` 防重写入）、`httpapi` 与 `cmd/server/main.go`（先绑定端口再恢复、有序 5 秒优雅停机）。
- **外部依赖**：无新增第三方 Go 或 npm 依赖（零外部 LLM SDK，纯 Go 标准库实现）。
- **前端代码**：新增 `frontend/src/components/AgentWorkspace.tsx`；扩展 `client.ts`、`wsClient.ts`、`FileTreeSidebar.tsx`、`ChatWorkspace.tsx` 与 `App.tsx`。
- **安全与边界**：严守策略 1（所有文件工具经 `safepath` + `os.Root` 锁死在 `workspace_data/` 内，禁止宿主机 Shell 并屏蔽敏感凭证文件）；密钥物理隔离零泄露；M3 经 Owner 确认采用 2A 受控直写（强制 `expectedVersion` 防盲覆 + 不可变快照），M4 再上跨成员接管审批，M5 再切换为隔离工作副本 + ChangeSet 审查。
