# Proposal

## Why

M0 与 M1 已完成工作空间骨架及真实共享文件版本管理，但团队成员仍缺少在工作空间内围绕文件实时沟通、感知谁在线以及跨窗口实时同步变更的能力。在接入 M3 DeepSeek Agent 实时围观前，需要先立稳工作空间级 WebSocket 事件总线、标签页隔离的成员身份切换与多频道群聊。

## What Changes

- **统一工作空间 WebSocket 事件总线（方案 1A）**：引入纯 Go 免 CGO 依赖 `github.com/coder/websocket`，新增 `GET /api/ws` 实时通道与进程内 Hub，统一推送在线状态（Presence）、频道创建、群聊新消息及 M1 共享文件变更事件，并在优雅停机时主动关闭全部长连接。
- **极简标签页级身份切换与在线感知**：成员身份（张三 / 李四 / 王五）按浏览器标签页隔离持久化（`sessionStorage`），支持通过 WebSocket 热切换连接身份并实时维护多连接引用计数的成员在线绿点。
- **持久化多频道群聊与文件引用联动（方案 2A）**：SQLite 增量新增 `channels`（幂等预设 `#小组讨论`、`#进度同步`、`#技术交流`）与 `messages` 表，支持新建频道、收发消息、轻量回复、断线重连按消息 ID 增量补拉，以及引用 M1 共享文件生成「动态打开最新版 + 查看发送时版本快照」双入口卡片。
- **M1 共享文件实时变更同步**：M1 写接口成功落盘后经统一 Hub 广播 `file.changed`，其他在线窗口自动刷新文件树与版本号（不打断正在编辑的未保存草稿，继续保留 409 防覆盖）。
- **本阶段明确不做**：独立账号密码注册登录、私聊/好友/朋友圈、富文本/语音视频通话、Agent 自动发言（留待 M3/M4）。

## Capabilities

### New Capabilities
- `realtime-chat`: 提供标签页隔离的成员身份切换、实时在线状态广播、持久化多频道群聊、带版本锚点的共享文件引用卡片、以及工作空间级 WebSocket 双向事件总线与文件变更实时同步能力。

### Modified Capabilities
（无。既有 `workspace-bootstrap`、`workspace-path-guard` 与 `shared-files` 契约完全保持兼容。）

## Impact

- **后端依赖与代码**：`backend/go.mod`（新增 `github.com/coder/websocket`）、`backend/internal/storage`（增量建表 `channels`/`messages` 与聊天数据访问）、新增 `backend/internal/realtime`（WebSocket Hub、在线状态计数与事件广播）、新增 `backend/internal/chatsvc`（频道、消息、文件引用校验与广播编排）、`backend/internal/httpapi` 与 `backend/cmd/server/main.go`（注册聊天/在线/WS 路由、M1 写操作触发广播、WebSocket 长连接超时解绑与优雅停机关闭 Hub）。
- **前端代码**：`frontend/vite.config.ts`（开启 `/api` 代理 `ws: true`）、`frontend/src/api/client.ts`、新增 `frontend/src/api/wsClient.ts`（断线自动重连与事件订阅）、新增 `frontend/src/components/ChatWorkspace.tsx`、更新 `FileTreeSidebar.tsx` 与 `App.tsx`。
