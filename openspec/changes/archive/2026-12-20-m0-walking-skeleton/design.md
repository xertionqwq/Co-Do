# Design

## Context

详见 `proposal.md`。本变更在 Windows 11 原生环境（Go 1.26.8、Node v26.13.1、pnpm 12.10，零 Docker 依赖）下建立 Co-Do 真实项目的第一个可运行骨架，同时一步落地 `os.Root` 路径安全边界、SQLite 每连接外键与 WAL、仓库根定位与本机一键启动脚本。

## Goals / Non-Goals

**Goals:**
- 确立清晰、易读的 `backend/`（Go）、`frontend/`（React/TS）与 `scripts/dev.ps1` 仓库结构，不影响 `docs/index.html`。
- 跑通「浏览器 → Vite 代理 → Go `net/http` → SQLite & `os.Root` 受限工作目录」全链路。
- 落地一步到位、带完整负例单元测试的 `safepath`（规范化相对路径 + `os.Root` 读写封装），作为 M1/M3/M5 公共底座。
- 跑通一次「OpenSpec → Codex 写后端与单测 → Antigravity 审阅补注释 + 写前端联调 → Browser 实测」的标准协作闭环。

**Non-Goals:**
- 不引入 Docker、Redis、PostgreSQL、ORM 或健康检查 singleflight 缓存。
- 不实现登录认证、文件业务 CRUD API、WebSocket 广播或 DeepSeek 实时调用。

## Decisions

### 1. 仓库目录布局与唯一项目根定位
```text
Co-Do/
├── backend/                     # Go 1.26 后端服务
│   ├── go.mod
│   ├── cmd/server/main.go       # 启动入口 + 5s 超时优雅停机
│   └── internal/
│       ├── config/              # 向上查找仓库根 + 环境变量/.env 加载 + 路径范围校验
│       ├── safepath/            # 策略 1 路径校验 + Go 1.26 os.Root 受限文件边界
│       ├── storage/             # 纯 Go SQLite（外键/WAL/单连接）与幂等初始化
│       └── httpapi/             # net/http 路由、稳定 JSON 契约、超时与健康探测
├── frontend/                    # React + TypeScript + Vite + Tailwind
│   ├── package.json
│   ├── vite.config.ts           # 读取 CODO_PORT（默认 8080）做 /api 代理
│   └── src/
│       ├── api/                 # 与后端契约严格对齐的 TS 类型与请求封装
│       └── App.tsx              # 深色三栏工作台空壳 + 在线/降级/离线状态面板
├── scripts/
│   └── dev.ps1                  # Windows PowerShell 极简开发启动脚本
├── .env.example                 # 环境变量模板（DEEPSEEK_API_KEY 默认留空，可安全提交）
├── data/                        # 运行期生成 SQLite（.gitignore 忽略）
└── workspace_data/              # 运行期生成共享工作目录（.gitignore 忽略）
```
- **项目根定位**：`config` 启动时从当前目录向上查找同时包含 `AGENTS.md` 与 `backend/go.mod` 的目录作为唯一 `RepoRoot`（支持 `CODO_REPO_ROOT` 在测试中显式覆盖）；配置优先级固定为 `进程环境变量 > <RepoRoot>/.env > 默认值`。
- **路径强约束**：工作目录配置必须严格位于 `<RepoRoot>/workspace_data/` 之内，且与 `<RepoRoot>/data/` 物理分离；无论在根目录还是 `backend/` 目录运行，始终指向同一套数据。

### 2. 路径安全边界：相对路径校验 + Go 1.26 原生 `os.Root`
- **决策**：`safepath` 拆成两层协同：
  1. `NormalizeRelPath(input string) (string, error)`：在 `Clean` 前先统一 `/` 与 `\` 并逐段校验，拦截空/空白、`.`、`..`（含 `a/../b`）、冒号 `:`（挡住 `C:foo` 与 NTFS 备用流）、前导斜杠、UNC、NUL 字节、段尾空格/点，以及结合 `filepath.IsLocal` 拦截 Windows 保留设备名（`CON`/`NUL`/`nul.txt`/`COM1` 等），输出干净的相对路径。
  2. `WorkspaceRoot`（封装 Go 1.26 标准库 `*os.Root`）：所有真实目录读写（包括 M0 排他初始化 `README.md` 与 `/api/health` 随机临时文件可写探测）统一走 `WorkspaceRoot` 调用 `os.Root` 的 `Open` / `OpenFile` / `Remove` / `Stat`，由内核句柄级边界彻底封堵符号链接与 Windows Junction 逃逸。
- **备选方案**：`EvalSymlinks` + 字符串前缀比对返回绝对路径（存在 TOCTOU 竞态、未创建路径报错与 Windows 大小写/同名前缀坑，已淘汰）。

### 3. Go HTTP 服务与超时/优雅停机
- **决策**：使用 Go 1.26 标准库 `http.NewServeMux()` 与显式超时的 `http.Server`（`ReadHeaderTimeout: 3s`、`ReadTimeout: 5s`、`WriteTimeout: 10s`、`IdleTimeout: 60s`）。
- **优雅停机**：主协程在独立 goroutine 启动 `ListenAndServe`（正确忽略 `http.ErrServerClosed`），主协程监听 `os.Interrupt` / `SIGTERM`，收到信号后创建独立 5 秒超时的 `context.WithTimeout` 调用 `srv.Shutdown(ctx)`（超时则 `srv.Close()` 强关），等待 HTTP 完全退出后再关闭 `sql.DB` 与 `os.Root`，保证端口与文件锁干净释放。

### 4. 纯 Go SQLite（`modernc.org/sqlite`）连接与幂等表结构
- **决策**：
  - DSN 固定附加 `?_pragma=foreign_keys(1)&_pragma=busy_timeout(3000)`，保证连接池中每条连接都自动启用外键与 3 秒锁等待；
  - 启动时执行 `PRAGMA journal_mode = WAL;` 并校验返回值为 `"wal"`；
  - M0 设置 `db.SetMaxOpenConns(1)`、`db.SetMaxIdleConns(1)`（且事务内一律使用 `tx` 而非 `db`，避免死锁）；
  - 建表与种子数据置于**同一事务**，主键均显式 `NOT NULL`，`members.workspace_id` 声明真实外键 `REFERENCES workspaces(id)`，种子写入采用 `ON CONFLICT(id) DO NOTHING`（不吞掉其他约束错误）。
- **表结构**：
  - `workspaces`：`id TEXT PRIMARY KEY NOT NULL`, `name TEXT NOT NULL`, `description TEXT NOT NULL`, `revision INTEGER NOT NULL DEFAULT 1`, `created_at TEXT NOT NULL`
  - `members`：`id TEXT PRIMARY KEY NOT NULL`, `workspace_id TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE`, `name TEXT NOT NULL`, `role TEXT NOT NULL`, `avatar_color TEXT NOT NULL`, `sort_order INTEGER NOT NULL DEFAULT 0`
- **默认种子数据**：`workspaces` 插入 `id="default"`、`name="软件工程课程设计"`、`description="Co-Do 第三小组共享协作空间"`；`members` 按 `sort_order` 1/2/3 插入张三、李四、王五，查询时显式 `ORDER BY sort_order ASC, id ASC`。

### 5. 跨语言接口契约（Go ↔ TypeScript 唯一真相源）

#### `GET /api/health`（响应头 `Cache-Control: no-store`）
- 正常返回 HTTP `200`；数据库或工作目录任意异常返回 HTTP `503` 且 `status` 为 `"degraded"`。
- 探测方式：SQLite 执行带 2 秒超时的 `SELECT 1`；工作目录经 `os.Root` 读取目录并采用随机文件名（`.codo-health-<rand>.tmp`）以 `O_CREATE|O_EXCL|O_WRONLY` 写入少量字节、关闭、删除（禁止自动重建被删目录）。
```json
{
  "status": "ok",
  "version": "0.1.0-m0",
  "database": "ok",
  "workspaceDir": {
    "status": "ok",
    "path": "workspace_data/default"
  },
  "deepseekConfigured": false,
  "timestamp": "2026-12-17T21:45:00Z"
}
```
> 字段枚举：`status` 为 `"ok" | "degraded"`；`database` 为 `"ok" | "error"`；`workspaceDir.status` 为 `"ok" | "error"`；`workspaceDir.path` 固定为脱敏后的相对路径；`deepseekConfigured` 对 Key 去首尾空白后判空，仅输出布尔值。

#### `GET /api/workspace`
- 正常返回 HTTP `200`（`members` 空时必须序列化为 `[]`，禁止 `null`）：
```json
{
  "workspace": {
    "id": "default",
    "name": "软件工程课程设计",
    "description": "Co-Do 第三小组共享协作空间",
    "revision": 1
  },
  "members": [
    { "id": "zhangsan", "name": "张三", "role": "owner", "avatarColor": "#60a5fa" },
    { "id": "lisi", "name": "李四", "role": "member", "avatarColor": "#34d399" },
    { "id": "wangwu", "name": "王五", "role": "member", "avatarColor": "#a78bfa" }
  ]
}
```
- 异常响应（默认空间缺失返回 HTTP `404`，数据库错误返回 HTTP `500`，统一稳定错误体，不泄露敏感内部错误）：
```json
{
  "error": {
    "code": "WORKSPACE_NOT_FOUND",
    "message": "默认工作空间不存在"
  }
}
```

### 6. 开发期前端代理与本机启动
- `frontend/vite.config.ts` 仅读取同一进程环境变量或仓库根目录 `.env` 中的 `CODO_PORT`（默认 `8080`）配置 `/api` 代理目标 `http://127.0.0.1:${port}`，严禁将整份 `.env` 暴露给前端客户端打包。
- 前端清晰区分三态：HTTP 200（全部绿灯）、HTTP 503 且含合法降级 JSON（展示「服务部分异常」与具体故障子项）、网络异常/502 代理失败（展示「后端服务离线」）。

## Risks / Trade-offs

- **[Risk] Windows 创建符号链接可能需管理员权限** → Mitigation：单元测试优先用 Windows 无管理员权限即可创建的目录 Junction（`cmd /c mklink /J`）做真实外链逃逸实测；仅对需要提权的符号链接测试在权限不足时明确 `t.Skip` 并记录，避免整组安全测试被静默跳过。
- **[Risk] 首次拉取 `modernc.org/sqlite` 或 `pnpm install` 受网络代理影响** → Mitigation：遇到拉包超时及时上报并按需调整镜像，不擅自更换驱动。
- **[Risk] `SetMaxOpenConns(1)` 在事务内误用 `db` 会自锁** → Mitigation：代码规范与单测强制事务内一律使用 `tx`，且仅在 M0 骨架采用单连接，后续并发压力增大时再评估读写分离连接。
