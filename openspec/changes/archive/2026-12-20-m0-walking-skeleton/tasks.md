# Tasks

## 1. 仓库准备与环境变量模板

- [x] 1.1 更新 `.gitignore`（忽略 `data/`、`workspace_data/`、`*.db`、`*.db-wal`、`*.db-shm`）并新增 `.env.example`（包含 `CODO_PORT=8080`、路径配置说明与默认留空的 `DEEPSEEK_API_KEY=`），运行 `git check-ignore .env` 与 `git status` 验证 `.env` 已被忽略、`.env.example` 可正常跟踪且 `docs/index.html` 未被改动。

## 2. Go 后端核心骨架与单元测试（由 Codex MCP 主力编写，总控审阅与中文注释润色）

- [x] 2.1 初始化 `backend/go.mod` 与配置模块 `backend/internal/config`（向上定位唯一仓库根、按 `环境变量 > 根目录 .env > 默认值` 加载、强校验工作空间位于 `workspace_data/` 内、Key 去空白后判定布尔状态），编写从仓库根和 `backend/` 双目录启动及越界配置拒绝单元测试，验证 `cd backend; go test -v ./internal/config/...` 通过。
- [x] 2.2 实现策略 1 路径守卫 `backend/internal/safepath`（`NormalizeRelPath` 严格逐段校验，拦截空/空白、`.`、`..`、冒号/`C:foo`/备用流、前导斜杠、UNC、NUL、尾空格/尾点与 `filepath.IsLocal` 设备名 + 基于 Go 1.26 `os.Root` 的 `WorkspaceRoot` 受限读写封装），编写覆盖上述全负例及 Windows Junction 外链读写/新建拦截测试，验证 `cd backend; go test -v ./internal/safepath/...` 全绿。
- [x] 2.3 实现 SQLite 存储层 `backend/internal/storage`（纯 Go `modernc.org/sqlite`，DSN 附加 `_pragma=foreign_keys(1)&_pragma=busy_timeout(3000)`、开启并校验 WAL、`SetMaxOpenConns(1)`、单事务建表含 `NOT NULL` 与外键约束、`ON CONFLICT(id) DO NOTHING` 种子写入、`ORDER BY` 成员查询与空切片 `[]` 保障、经 `os.Root` 排他创建 `README.md`），编写冷启动、修改数据后重启不被覆盖、非法外键插入失败与连接重建后外键仍生效的单元测试，验证 `cd backend; go test -v ./internal/storage/...` 通过。
- [x] 2.4 实现标准库 `net/http` 接口层 `backend/internal/httpapi`（`GET /api/health` 含 `Cache-Control: no-store`、带超时 DB 查询、`os.Root` 随机排他写入删除探测、200/503 契约与脱敏不泄密；`GET /api/workspace` 含 200/404/500 稳定错误契约）与 `backend/cmd/server/main.go`（显式 Server 超时与 5 秒优雅停机），验证 `cd backend; go test -v ./...` 全绿，且实测启动与 `Ctrl+C` 退出后端口释放可立即重启。

## 3. React 前端工作台空壳与本机启动脚本（由总控编写）

- [x] 3.1 使用 `pnpm` 初始化 `frontend/`（React + TypeScript + Vite + Tailwind），`vite.config.ts` 读取与后端一致的 `CODO_PORT`（不暴露整份 `.env`）代理 `/api`，实现对齐契约的 `frontend/src/api/` 与深色三栏工作台空壳（清晰区分 200 在线绿灯、503 降级子项告警、后端离线提示与「重新检查」按钮），验证 `cd frontend; pnpm build` 零报错。
- [x] 3.2 新增本机极简启动脚本 `scripts/dev.ps1`（支持快速拉起或指引启动前后端并检查端口环境），验证脚本语法无误并能按说明顺利启动前后端。

## 4. 全链路联调与浏览器端到端验收

- [x] 4.1 同时启动 Go 后端与 Vite 前端，使用 Browser 子代理实测前端页面：确认控制台 0 报错、展示「软件工程课程设计」与 3 位有序成员及后端/SQLite/工作目录绿灯和 DeepSeek Key 状态；再分别验证后端停机后的「后端离线」提示与恢复重试，以及目录故障触发 HTTP 503 时的「服务降级子项」展示。
- [x] 4.2 审阅 Go 后端代码并润色关键简体中文注释，核对并勾选全部 `tasks.md` 条目，用大白话向发起人汇总目录结构与一键启动方式。
