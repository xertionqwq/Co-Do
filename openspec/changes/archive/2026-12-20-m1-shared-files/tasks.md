# Tasks: M1 共享文件与版本

- [x] 1. 扩展 `config` 对象目录配置、`safepath`（含 `ValidateUserPath` 拒绝 `.codo-` 保留前缀、受限目录原子写/遍历/Lstat/删除）及 `objects` 本地内容寻址快照存储并补齐单测（验证：`go test -count=1 ./internal/config ./internal/safepath ./internal/objects` 通过，含符号链接/Junction 与原子写测试）。
- [x] 2. 扩展 `storage` 增量建表（`files` 含 `path_key` 唯一键、`file_versions`）并实现 `filesvc` 真实目录懒同步、写锁、乐观锁冲突检测、软删除同名递增重建、无损恢复与安全删除及单测（验证：`go test -count=1 ./internal/storage ./internal/filesvc` 通过，覆盖大小写碰撞、外部改盘纳管、409 冲突与恢复生成新版本）。
- [x] 3. 实现 `httpapi` 共享文件与版本全套接口（含流式 `MultipartReader` 20MB+1 限流、`/api/files/raw` `CSP: sandbox` 安全响应头）并更新 `cmd/server/main.go` 装配与 30s 读写超时，补齐 HTTP 单测（验证：`go vet ./...` 与 `go test -count=1 ./...` 全部通过，覆盖 400 越界、409 冲突、413 超限与恶意 HTML/SVG 强制附件下载）。
- [x] 4. 扩展前端 API 客户端并拆分实现真实共享文件树、多类型预览/文本编辑、成员身份切换、历史版本时间线无损恢复与 409 冲突副本弹窗（验证：`pnpm --dir frontend build` 零报错通过）。
- [x] 5. 联调审阅后端代码与中文注释，补齐缺失边界测试，并跑通前后端真机浏览器端到端验收（验证：Browser 子代理验证新建/编辑递增版本/历史预览与恢复/外部放入文件纳管/上传下载/双窗口并发 409 存冲突副本/删除/切回 M0 体检面板，控制台 0 报错）。
