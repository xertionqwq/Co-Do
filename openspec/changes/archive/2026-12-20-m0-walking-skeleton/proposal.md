# Proposal

## Why

Co-Do 目前只有静态概念原型（`docs/index.html`），尚无真实运行的后端、数据库与前端工程。先在 Windows 11 零 Docker 环境下立住一条前后端贯通的最小活骨架（Walking Skeleton），一次性打通 Go 后端、纯 Go SQLite、基于 `os.Root` 的路径安全守卫与 React 工作台联调链路，后续 M1～M5 即可专注于核心协作功能，避免环境与联调反复踩坑。

## What Changes

- 建立独立的 `backend/`（Go 1.26 标准库 `net/http` + 纯 Go SQLite）与 `frontend/`（React + TypeScript + Vite + Tailwind）目录，以及最小本机启动脚本 `scripts/dev.ps1`，**保持 `docs/index.html` 在线概念原型不动**。
- 后端启动时自动定位唯一仓库根（消除从仓库根或 `backend/` 启动的路径漂移），初始化本地 SQLite（`data/codo.db`）与受限默认工作目录（`workspace_data/default/`），幂等写入默认项目空间与预设成员（张三、李四、王五），支持带超时边界的优雅停机。
- 提前落地策略 1 的路径安全守卫（`safepath`）：先规范化并拦截非法/穿越/Windows 保留名路径，再统一通过 Go 1.26 标准库 `os.Root` 执行真实文件操作，配齐 `go test` 边界测试（含 Windows Junction 测试）。
- 提供两个基础接口 `GET /api/health`（真实探测 SQLite 与 `os.Root` 随机排他写入，并检测 DeepSeek API Key 是否已配置，绝不泄露明文密钥或宿主机绝对路径）和 `GET /api/workspace`（返回默认工作空间与预设成员信息及明确错误契约）。
- 搭建与概念原型风格一致的深色三栏 React 工作台空壳，配置 Vite `/api` 代理（与后端共用 `CODO_PORT`），真实展示在线绿灯、503 降级子项异常与后端离线提示。
- 更新 `.gitignore`（排除 `data/`、`workspace_data/`、`*.db*`）并新增 `.env.example`。
- **明确不做（Out of Scope）**：用户注册/登录鉴权、文件上传/编辑/版本管理（M1）、WebSocket 群聊（M2）、真实调用 DeepSeek 模型（M3）、宿主机任意 Shell 命令执行。

## Capabilities

### New Capabilities
- `workspace-bootstrap`: 仓库根定位与配置加载、启动自举（SQLite 外键/WAL 建表与幂等种子数据、工作目录创建、优雅停机）、健康体检接口 `GET /api/health`、默认工作空间元数据接口 `GET /api/workspace`、本机启动脚本与前端工作台联调状态展示。
- `workspace-path-guard`: 策略 1 工作空间文件路径安全边界（相对路径规范化校验 + Go 1.26 `os.Root` 受限文件操作），阻止 `..` 上跳、绝对路径/盘符/冒号/UNC/设备名越界与符号链接/Junction 逃逸。

### Modified Capabilities

## Impact

- 新增目录与文件：`backend/`、`frontend/`、`scripts/dev.ps1`、`.env.example`；运行期自动生成并忽略 `data/`、`workspace_data/`。
- 修改文件：`.gitignore`（新增本地数据与 SQLite 文件忽略规则）。
- 依赖引入：Go 纯 Go SQLite 驱动（`modernc.org/sqlite`）；前端 React / Vite / TypeScript / Tailwind 依赖（使用 `pnpm` 管理）。
- 不影响已有文件：`docs/index.html`、`README.md`、`LICENSE` 保持不变。
