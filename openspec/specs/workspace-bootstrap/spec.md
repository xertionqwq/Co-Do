# workspace-bootstrap Specification

## Purpose

提供 Co-Do 本地启动自举、仓库根配置定位、系统健康体检、默认工作空间与成员元数据查询以及前端工作台联调状态展示能力，确保前后端与本地数据库、工作目录从第一天起贯通可运行。

## Requirements

### Requirement: 唯一仓库根定位与配置优先级
后端启动时 MUST 自动定位唯一项目根目录（向上查找 `AGENTS.md` 与 `backend/go.mod`，找不到则启动失败），并以 `进程环境变量 > 仓库根目录 .env > 默认值` 的顺序加载配置；无论从仓库根目录还是 `backend/` 目录启动，所有相对配置路径 MUST 统一相对于项目根目录解析，且工作空间根目录 MUST 强制约束在项目根的 `workspace_data/` 之下，不得与数据库目录混用。

#### Scenario: 从不同目录启动指向同一套数据
- **WHEN** 开发者分别在仓库根目录与 `backend/` 目录下启动后端服务
- **THEN** 两次启动解析得到相同的数据库路径（`<repoRoot>/data/codo.db`）、工作目录路径（`<repoRoot>/workspace_data/default`）与 `.env` 文件

#### Scenario: 拒绝突破 workspace_data 的非法工作目录配置
- **WHEN** 环境变量试图将工作空间目录配置为宿主机其他目录或 `workspace_data/` 之外的路径
- **THEN** 后端拒绝启动并返回明确的配置安全错误

### Requirement: 后端启动自举与幂等初始化
系统启动时 MUST 自动创建本地数据目录、SQLite 数据库文件与默认工作空间目录，并在同一事务中完成建表与默认数据初始化（默认工作空间 `default` 与张三、李四、王五 3 位成员），同时以排他创建方式初始化默认工作目录中的 `README.md`；重复启动时 MUST NOT 产生重复记录或覆盖已被修改的工作空间名称和 `README.md` 内容。

#### Scenario: 首次冷启动自动初始化
- **WHEN** 在全新环境首次启动后端服务且本地尚无数据库文件与工作目录
- **THEN** 系统自动创建启用外键与 WAL 模式的 SQLite 数据库、`workspace_data/default/README.md`，并在数据库中写入默认工作空间（`id="default"`，`name="软件工程课程设计"`）及 3 位有序预设成员

#### Scenario: 重复启动不覆盖已有修改
- **WHEN** 修改数据库中默认工作空间的名称以及 `workspace_data/default/README.md` 的内容后，停止并再次启动后端服务
- **THEN** 系统正常启动，已修改的工作空间名称与 `README.md` 内容均保持原样，成员记录数量不变且无重复插入

### Requirement: 优雅停机与服务超时边界
后端 HTTP 服务 MUST 显式配置读写与空闲超时；接收到中断信号（如 Windows `Ctrl+C` / `SIGINT` / `SIGTERM`）时 SHALL 在限定超时（5 秒）内停止接收新请求并等待在途请求完成，超时则强制关闭，随后关闭 SQLite 连接并由主协程等待清理彻底结束后退出。

#### Scenario: 触发 Ctrl+C 干净释放端口与资源
- **WHEN** 开发者在终端按下 `Ctrl+C` 终止后端进程，随后立即重新启动后端
- **THEN** 原进程在 5 秒内完成清理并正常退出，监听端口立即释放，再次启动不会报端口占用或数据库锁死错误

### Requirement: 系统健康体检接口
后端 SHALL 提供 `GET /api/health` 接口（响应头含 `Cache-Control: no-store`），实时执行带超时的 SQLite 查询以及基于受限目录根的读写探测（使用随机临时文件名并以排他创建写入、关闭后删除，禁止自动重建被删目录），并检查去空白后的 `DEEPSEEK_API_KEY` 是否已配置；响应与日志 MUST NOT 泄露任何密钥明文、宿主机绝对路径或原始数据库错误细节。

#### Scenario: 一切正常且未配置 DeepSeek Key
- **WHEN** 客户端请求 `GET /api/health` 且本地未配置或仅配置空白 `DEEPSEEK_API_KEY`
- **THEN** 服务端返回 HTTP 200 JSON，`status` 为 `"ok"`、`database` 为 `"ok"`、`workspaceDir.status` 为 `"ok"`、`workspaceDir.path` 为相对路径 `"workspace_data/default"`、`deepseekConfigured` 为 `false`，且工作目录中不残留临时探测文件

#### Scenario: 数据库或目录异常时如实返回 503 降级状态
- **WHEN** 客户端请求 `GET /api/health` 但数据库连接失效或默认工作目录被移除/不可写
- **THEN** 服务端返回 HTTP 503 JSON，`status` 为 `"degraded"`，并在对应子项（`database` 或 `workspaceDir.status`）标明 `"error"`，且不自动重建已删除目录

### Requirement: 默认工作空间元数据接口
后端 SHALL 提供 `GET /api/workspace` 接口，返回默认工作空间的基础信息与按固定顺序排列的成员列表（无成员时返回空数组 `[]` 而非 `null`）；当默认工作空间缺失或数据库查询失败时 SHALL 返回稳定的 JSON 错误对象与对应 HTTP 状态码（404 或 500）。

#### Scenario: 查询默认工作空间信息成功
- **WHEN** 客户端请求 `GET /api/workspace`
- **THEN** 服务端返回 HTTP 200 JSON，包含 `workspace`（`id="default"`、`name="软件工程课程设计"`）与顺序稳定的 `members` 数组（张三、李四、王五）

#### Scenario: 默认工作空间不存在或数据库故障
- **WHEN** 默认工作空间记录被删除或数据库不可用时请求 `GET /api/workspace`
- **THEN** 服务端返回 HTTP 404（记录缺失）或 HTTP 500（数据库故障）及统一的 `{ "error": { "code": "...", "message": "..." } }` JSON，不泄露敏感内部路径

### Requirement: 前端工作台空壳联调展示与状态区分
前端 SHALL 提供深色三栏工作台基础布局（左侧导航占位、中央主区、右侧 Agent 占位、底部状态栏），开发代理与后端共用 `CODO_PORT`（默认 `8080`）且 MUST NOT 向浏览器暴露整份 `.env`；页面加载后 MUST 真实请求 `/api/health` 与 `/api/workspace`，清晰区分「正常在线（200）」、「服务降级（503，展示具体故障子项）」与「后端离线（网络/代理不可达）」三种状态，并提供「重新检查」按钮。

#### Scenario: 前后端正常联调展示绿灯状态
- **WHEN** 后端与前端开发服务均已启动，用户在浏览器打开前端页面
- **THEN** 控制台 0 报错，页面展示工作空间「软件工程课程设计」、3 位成员以及后端、SQLite、工作目录绿灯和 DeepSeek Key 配置状态

#### Scenario: 后端返回 503 降级时明确指出故障子项
- **WHEN** 后端运行中但 `/api/health` 返回 HTTP 503 降级 JSON
- **THEN** 前端不误报为离线，而是展示「服务部分异常（降级）」告警并高亮具体的异常子项，同时提供重试按钮

#### Scenario: 后端离线时友好提示并支持重试恢复
- **WHEN** 后端服务未启动或已停止，用户在浏览器打开或刷新前端页面
- **THEN** 页面不白屏崩溃，明确显示「后端服务离线」提示与「重新检查」按钮；启动后端并点击重试后自动恢复绿灯展示
