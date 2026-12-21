# Design: M2 身份切换与实时群聊（m2-identity-realtime-chat）

## 1. 核心架构决策

1. **统一工作空间 WebSocket 事件总线（`backend/internal/realtime`）**：
   - 使用纯 Go 依赖 `github.com/coder/websocket` 暴露 `GET /api/ws?memberId=<id>`。
   - **严格环回 Origin 校验（升级前显式拦截）**：
     - 在调用 `websocket.Accept` 前解析 `r.Header.Get("Origin")`，拒绝空值、`"null"` 与非 `http/https` URL，仅允许主机名为 `127.0.0.1`、`localhost` 或 `::1` 且端口为前端开发端口（`5173`）或后端当前端口（或与请求 `Host` 同端口，便于单测 `httptest.NewServer` 随机环回端口）的来源；非法直接返回 HTTP 403 `ORIGIN_FORBIDDEN`。库侧 `AcceptOptions` 启用与前置校验协同配置；Vite 仅开启 `ws: true`，不启用 `rewriteWsOrigin`。
     - 升级前校验 `memberId` 属于默认工作空间有效成员（非法返 HTTP 400 `INVALID_OPERATOR`）。
     - Go 1.26 标准库 `Hijack` 会自动清除连接 deadline，升级后为每个连接创建基于 Hub 根上下文的独立 `connCtx`，不绑定到 `r.Context()`，由协议层 `conn.Ping`（每 25s 一次，10s 超时）保活。
   - **并发与慢消费者隔离（防 panic）**：
     - 每个客户端维护缓冲发送队列 `send chan []byte`（容量 64）与幂等退出信号 `done chan struct{}`（通过 `sync.Once` 关闭，**永不 `close(send)`** 防止并发广播触发 panic）。
     - 常驻单读协程（`SetReadLimit(16 << 10)`，处理 `identity.switch`）与单写协程（唯一写入 `conn`，每次 `Write` 带 5s 独立超时）。队列满或写/Ping 失败时在锁内摘除客户端、锁外取消 `connCtx` 并调用 `conn.CloseNow()`。
     - 成员在线状态按 `memberID -> connectionCount` 原子维护，身份切换先校验成员存在，再原子迁移计数（切换至同一身份幂等不重复广播）。
   - **5 秒严格停机**：`main.go` 收到停机信号立即启动统一 5 秒超时上下文，并行执行 `hub.Close()`（原子置 closed 拒绝新注册、锁内摘除全部客户端、锁外并行取消上下文与 `CloseNow()`）与 `srv.Shutdown(ctx)`，确保 5 秒内彻底释放端口。

2. **文件引用强校验与跨窗口文件变更联动（方案 2A，防单连接 SQLite 死锁）**：
   - 发消息附带 `fileRefs`（最多 5 条，每项 `{ path, version?: number }`；若显式传入 `version` 必须 `> 0`）时：
     - **事务外**：逐条调用 `safepath.ValidateUserPath` 与 `filesvc.SyncFile(ctx, path)` 同步真实磁盘状态，确认是常规文件（拒绝目录、软删除与不存在路径）。
     - **单 SQLite 写事务内**（严禁再调用 `filesvc` 或 `s.db.*`，全程仅使用当前 `tx`）：校验 `senderId` 为合法成员（禁止空值默认张三）、校验 `channelId` 存在、若提供 `replyToId` 校验其 `> 0` 且同属 `(workspace_id, channel_id)`（否则返 404 `REPLY_NOT_FOUND`）、复核每条 `fileRef` 处于活跃状态（`deleted_at IS NULL`）且锚定版本存在（未指定版本则取 `current_version`），固化服务端真实 `path` 与 `version` 后写入 `messages`。
   - M1 的 5 个写 HTTP Handler（建目录、保存文本、上传、恢复、删除）在 `filesvc` 成功返回后、写 HTTP 响应前非阻塞广播 `file.changed`（载荷 `{ action, path, version?, operator }`，绝不在锁或事务内执行网络 I/O）。

3. **最新页拉取与断线无损补拉**：
   - `GET /api/channels/messages`：未传 `afterId` 时按 `ORDER BY id DESC LIMIT N` 取最新 N 条并反转成正序返回；显式传入 `afterId`（含 `0`）时按 `WHERE channel_id = ? AND id > ? ORDER BY id ASC LIMIT N` 返回。
   - 前端每频道独立维护游标 `lastSyncedId`；WS 重连后先刷新频道列表（更新各频道 `lastMessageId` 与未读数）与文件树（保留正在编辑草稿及原始 `expectedVersion`），再对当前频道基于旧游标循环补拉直到返回条数 `< limit`，与实时到达事件按消息 `id` 去重排序。

## 2. 数据库增量 Schema（SQLite）

在 `storage.initialize` 现有事务中幂等追加：

```sql
CREATE TABLE IF NOT EXISTS channels (
    id TEXT PRIMARY KEY NOT NULL,
    workspace_id TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    name_key TEXT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    sort_order INTEGER NOT NULL DEFAULT 0,
    created_by TEXT NOT NULL DEFAULT 'zhangsan',
    created_at TEXT NOT NULL,
    UNIQUE(workspace_id, name_key)
);

CREATE TABLE IF NOT EXISTS messages (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    workspace_id TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    channel_id TEXT NOT NULL REFERENCES channels(id) ON DELETE CASCADE,
    sender_id TEXT NOT NULL,
    content TEXT NOT NULL,
    reply_to_id INTEGER REFERENCES messages(id) ON DELETE SET NULL,
    file_refs_json TEXT NOT NULL DEFAULT '[]',
    created_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_messages_channel_id ON messages(channel_id, id);

INSERT INTO channels (id, workspace_id, name, name_key, description, sort_order, created_by, created_at)
VALUES
    ('general',  'default', '小组讨论', '小组讨论', '团队日常沟通、协作分工与文件讨论', 1, 'zhangsan', CURRENT_TIMESTAMP),
    ('progress', 'default', '进度同步', '进度同步', '阶段成果汇报与版本变更同步',       2, 'zhangsan', CURRENT_TIMESTAMP),
    ('tech',     'default', '技术交流', '技术交流', '架构设计、实验数据与实现细节讨论', 3, 'zhangsan', CURRENT_TIMESTAMP)
ON CONFLICT(id) DO NOTHING;
```

- 频道唯一键统一规则：`name_key = strings.ToLower(strings.TrimSpace(name))`，按 Unicode 字符数（`utf8.RuneCountInString`）校验 1～32 字符；预设与自定义频道共用该规则，种子数据在默认工作空间插入之后执行。
- 预设频道 `ON CONFLICT(id) DO NOTHING` 保证重复启动幂等，不覆盖已有修改。
- 单连接 SQLite 纪律：所有事务内读写均通过同一 `tx`，及时 `rows.Close()`。

## 3. 前后端 HTTP 与 WebSocket 契约（Go / TS 严格对齐）

统一错误格式沿用 `{ "error": { "code": "...", "message": "..." } }`；`/api/health` 的 `version` 更新为 `"0.3.0-m2"`。

### HTTP 接口

| 接口 | 说明 | 请求 / 关键响应 |
| :--- | :--- | :--- |
| `GET /api/channels` | 获取频道列表（含最新消息 ID 与条数） | 200 `{ "channels": Channel[] }` |
| `POST /api/channels` | 新建频道（名 1~32 字符，去首尾空白） | Body `{ "name", "description"?, "operator"? }` → 201 `{ "channel": Channel }`；重名 409 `CHANNEL_ALREADY_EXISTS` |
| `GET /api/channels/messages?channelId=...&afterId=<可选>&limit=100` | 未传 `afterId` 返回最新一页（正序）；传 `afterId` 按 `id > afterId` 正序增量补拉 | 200 `{ "channelId": "...", "messages": Message[], "hasMore": boolean }`；频道不存在 404 `CHANNEL_NOT_FOUND` |
| `POST /api/channels/messages` | 发送消息（正文 ≤ 4000 字，或至少含 1 个文件引用） | Body `{ "channelId", "senderId", "content", "replyToId"?, "fileRefs"?: [{ "path", "version"? }] }` → 201 `{ "message": Message }` |
| `GET /api/presence` | 获取当前在线成员快照 | 200 `{ "onlineMembers": OnlineMember[] }` |
| `GET /api/ws?memberId=...` | 升级为工作空间实时事件 WebSocket | 环回 Origin 校验 + 合法成员校验；非法成员返 400 |

### 共享数据结构

```ts
interface Channel {
  id: string;
  name: string;
  description: string;
  sortOrder: number;
  createdBy: string;
  createdAt: string;
  messageCount: number;
  lastMessageId: number;
}

interface MessageFileRef {
  path: string;
  version: number; // 发送时由服务端校验并锚定的真实版本号
}

interface MessageReplyPreview {
  id: number;
  senderId: string;
  content: string;
}

interface Message {
  id: number;
  channelId: string;
  senderId: string;
  content: string;
  replyToId?: number | null;
  replyTo?: MessageReplyPreview | null;
  fileRefs: MessageFileRef[];
  createdAt: string;
}

interface OnlineMember {
  memberId: string;
  connections: number;
}

// WebSocket 下行统一事件信封（seq 仅用于连接内事件诊断与顺序参考，消息补齐以 SQLite message.id 为准）
type RealtimeEvent =
  | { type: 'connected'; seq: number; timestamp: string; payload: { clientId: string; memberId: string; onlineMembers: OnlineMember[] } }
  | { type: 'identity.switched'; seq: number; timestamp: string; payload: { memberId: string } }
  | { type: 'presence.updated'; seq: number; timestamp: string; payload: { onlineMembers: OnlineMember[] } }
  | { type: 'channel.created'; seq: number; timestamp: string; payload: { channel: Channel } }
  | { type: 'message.created'; seq: number; timestamp: string; payload: { message: Message } }
  | { type: 'file.changed'; seq: number; timestamp: string; payload: { action: 'created' | 'updated' | 'restored' | 'deleted' | 'folder_created'; path: string; version?: number; operator: string } }
  | { type: 'error'; seq: number; timestamp: string; payload: { code: string; message: string } };
```

### WebSocket 上行控制帧（客户端 → 服务端）
- 切换身份：`{ "type": "identity.switch", "payload": { "memberId": "lisi" } }`（非法成员回推 `type: "error"`，`code: "INVALID_OPERATOR"`，不断开连接）
- 保活由协议层 `Ping/Pong` 自动完成，无需额外 JSON 心跳帧。

## 4. 模块与并行拆分

- **后端包拆分（Codex 并行实现）**：
  1. `internal/storage/chat.go` + `chat_test.go`（及 `storage.go` 增量建表）：频道与消息存储、预设频道幂等初始化、`afterId` 增量查询、回复摘要拼装。
  2. `internal/realtime/hub.go` + `hub_test.go`：WebSocket 连接管理、环回 Origin 白名单、多连接在线计数、非阻塞广播、慢消费者隔离、身份热切换、`Close()` 优雅停机。
  3. `internal/chatsvc/` + `internal/httpapi/chat.go` + `cmd/server/main.go`：聊天业务编排（含 `filesvc` 文件引用校验与版本号锚定）、M1 写操作触发 `file.changed` 广播、全套 HTTP/WS 路由与端到端测试。
- **前端模块（总控并行实现）**：
  - `vite.config.ts` 开启 `ws: true`；
  - `src/api/client.ts`（频道、消息、在线快照接口）与 `src/api/wsClient.ts`（自动重连、身份热切换、事件分发）；
  - `src/components/ChatWorkspace.tsx`（多频道聊天流、消息回复、`@` 文件引用选择器、双入口文件引用卡片）；
  - 更新 `FileTreeSidebar.tsx`（频道列表 + 未读红点 + 成员实时在线绿点）与 `App.tsx`（`sessionStorage` 标签页身份隔离 + WS 状态徽章 + 文件变更实时静默刷新）。
