# Tasks: M2 身份切换与实时群聊

- [x] 1. 在 `storage` 中增量建表 `channels`（幂等预设 3 频道 + `name_key` 统一规则）与 `messages`，实现单事务频道/消息/跨频道回复校验/事务内文件引用复核与最新页/`afterId` 增量查询及单测（验证：`go test -count=1 ./internal/storage` 通过，覆盖幂等建表、重名频道、跨频道回复拒绝、软删除文件引用拒绝与 105 条消息最新页+增量拉取）。
- [x] 2. 基于 `github.com/coder/websocket` 实现 `internal/realtime` 工作空间事件总线（前置严格环回 Origin 校验、多连接在线计数、热切换身份、永不 close send chan 防 panic、协议层 Ping 保活、慢消费者隔离与并行 `Close()` 停机）并补齐并发单测（验证：`go test -count=1 ./internal/realtime` 通过，含非法 Origin 拒绝、慢连接淘汰与停机关闭）。
- [x] 3. 扩展 `filesvc.SyncFile`（供事务外磁盘同步）并实现 `internal/chatsvc`、`httpapi` 聊天/在线/WS 路由及 M1 写操作非阻塞 `file.changed` 广播，更新 `cmd/server/main.go` 并行关闭 Hub 与 HTTP 服务并补齐集成单测（验证：`go vet ./...` 与 `go test -count=1 ./...` 全部通过）。
- [x] 4. 配置 Vite `ws: true` 代理，实现前端 `wsClient.ts` 自动重连补拉、`ChatWorkspace.tsx` 群聊与 `@` 文件引用卡片、左侧频道未读角标与成员实时在线绿点、`sessionStorage` 标签页身份隔离（验证：`pnpm --dir frontend build` 零报错通过）。
- [x] 5. 总控审阅代码与中文注释，并启动本地前后端交由 Browser 子代理执行双标签页端到端真机验收（验证：双标签页不同身份不串号、在线绿点实时亮灭、毫秒级实时发消息与未读角标、新建频道同步、`@` 文件引用卡片打开最新/历史快照、一窗口改文件另一窗口树实时刷新且保留草稿、控制台 0 报错）。
