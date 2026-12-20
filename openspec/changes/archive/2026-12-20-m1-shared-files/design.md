# Design: M1 共享文件与版本（m1-shared-files）

## 1. 核心架构决策

1. **内容寻址对象快照 + SQLite 元数据（方案 1A）**：
   - 最新工作文件原样存放在 `workspace_data/default/<relPath>`（便于宿主机直读与 M3 Agent 访问）。
   - 历史版本正文按 `SHA-256` 存入 `<ObjectsDir>/<workspaceId>/<sha256[0:2]>/<sha256>`（两级前缀避免单目录文件过多；相同内容天然去重；写入采用排他临时文件 + 重命名，不可变覆盖）。
   - `ObjectsDir` 默认解析为 `<filepath.Dir(DBPath)>/objects`（即默认 `<repoRoot>/data/objects`），支持可选环境变量 `CODO_OBJECTS_DIR` 覆盖，强制校验不与 `workspace_data/` 重叠且 `LinkFree`。
2. **真实目录为准 + 按需懒同步（方案 2A）**：
   - **Windows 大小写一致键**：数据库同时存展示路径 `path`（保留原始大小写）与规范化小写键 `path_key`（`strings.ToLower(path)`），对 `(workspace_id, path_key)` 建唯一约束，避免 Windows NTFS 大小写不敏感导致 `README.md` 与 `readme.md` 分裂成两条历史。
   - **保留前缀与链接防护**：`safepath.ValidateUserPath` 在 `NormalizeRelPath` 基础上，逐段忽略大小写拒绝 `.codo-` 保留前缀（内部健康探测 `.codo-health-*.tmp` 与原子写临时文件 `.codo-write-*.tmp` 仅由 `safepath` 内部方法使用）。目录遍历与同步用 `os.Root.Lstat` 逐段检查，过滤 `.codo-` 前缀并跳过/拒绝任何符号链接、Junction 或其他重解析点。
   - 列目录或对某路径读写前，扫描真实目录并与 SQLite 比对：
     - 磁盘存在但库中无记录（或已软删除）：写快照并登记为 `v1`（或延续软删除后的 `current_version + 1`），`source="sync"`。
     - 磁盘存在且 `sha256` 与库中记录不同：写快照并追加 `current_version + 1`，`source="external"`，摘要 `"同步本地外部修改"`（基于实际内容哈希比对，不仅依赖大小/mtime）。
     - 仅当磁盘明确返回 `os.ErrNotExist` 时才将库中记录标为 `deleted_at`；权限错误或文件占用等 I/O 报错直接返回失败，不误标删除。
3. **单机写锁 + 落盘顺序与资源上限**：
   - `filesvc.Service` 持有一把工作空间写互斥锁（`sync.Mutex`），确保所有同步写库、创建、编辑、上传、恢复、删除严格串行；**HTTP 网络读取（尤其是 20 MB 上传）与 SHA-256 对象落盘在写锁与 SQLite 事务之外完成**，避免慢网络阻塞其他请求。
   - 每次操作按需 `safepath.OpenWorkspaceRoot(workspaceDir)` 并立即 `defer root.Close()`，不在进程生命周期长持句柄（避免 Windows 锁目录破坏 M0 503 健康探测）。
   - 写入顺序：① 校验用户路径与操作者，并在锁外完成请求体流式限流读取（`MaxBytesReader` + `LimitReader(limit+1)`，超限返 413）与对象快照写入（幂等） → ② 进入写锁并先同步目标路径磁盘现状 → ③ 校验路径类型（文件与目录同名冲突返 409 `PATH_CONFLICT`）与 `expectedVersion`（不符返 409 `VERSION_CONFLICT`） → ④ 落盘工作区文件（新建采用排他创建 `CreateExclusive`；更新采用同父目录排他临时文件 `.codo-write-<hex>.tmp` + `Sync` + `Close` + `os.Root.Rename`，失败立即清理自建临时文件并保留旧文件，绝不先删旧文件） → ⑤ SQLite 单事务更新 `files`、`file_versions` 并递增 `workspaces.revision`；若 ⑤ 失败尽力用旧快照回滚工作区文件（新建则删除）。（注：单机本地允许外部进程直写磁盘，写锁仅保证服务端并发安全，无法在内核层阻止外部程序在系统调用间隙改盘。）
   - **路径安全边界**：相对路径一律经 `?path=` Query 参数或 JSON/Form 字段传入，不拼进 URL Path 通配符，防止 `net/http` `ServeMux` 自动 `path.Clean` 折掉 `..` 绕过 `safepath.NormalizeRelPath`。

## 2. 数据库增量 Schema（SQLite）

在 `storage.initialize` 的现有事务中幂等追加：

```sql
CREATE TABLE IF NOT EXISTS files (
    id TEXT PRIMARY KEY NOT NULL,
    workspace_id TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    path TEXT NOT NULL,
    path_key TEXT NOT NULL,
    current_version INTEGER NOT NULL DEFAULT 1,
    size_bytes INTEGER NOT NULL DEFAULT 0,
    sha256 TEXT NOT NULL,
    mime_type TEXT NOT NULL DEFAULT 'application/octet-stream',
    updated_by TEXT NOT NULL DEFAULT 'zhangsan',
    updated_at TEXT NOT NULL,
    deleted_at TEXT,
    UNIQUE(workspace_id, path_key)
);

CREATE TABLE IF NOT EXISTS file_versions (
    id TEXT PRIMARY KEY NOT NULL,
    file_id TEXT NOT NULL REFERENCES files(id) ON DELETE CASCADE,
    version INTEGER NOT NULL,
    sha256 TEXT NOT NULL,
    size_bytes INTEGER NOT NULL,
    mime_type TEXT NOT NULL,
    summary TEXT NOT NULL DEFAULT '',
    source TEXT NOT NULL DEFAULT 'manual',
    created_by TEXT NOT NULL DEFAULT 'zhangsan',
    created_at TEXT NOT NULL,
    UNIQUE(file_id, version)
);
```

- 默认工作空间固定 `workspace_id = "default"`；时间统一存 UTC RFC3339（如 `2026-12-20T03:45:00Z`）。
- 文件操作者 `operator` 为空时默认 `"zhangsan"`；非空时校验为当前工作空间内有效成员 ID，否则返回 HTTP 400 `INVALID_OPERATOR`。
- SQLite 单连接模式下，所有事务内查询与写入严格共用同一 `tx`，结果集 `rows` 及时 `Close()`。

## 3. 前后端 HTTP API 契约（Go / TS 严格对齐）

统一错误格式：`{ "error": { "code": "...", "message": "..." } }`；版本号冲突额外带 `conflict` 字段。大小上限：文本保存 `2 * 1024 * 1024`（2 MB），文件上传 `20 * 1024 * 1024`（20 MB）；`http.Server` 读写超时调整为 `30s`。

| 接口 | 说明 | 请求 / 关键响应 |
| :--- | :--- | :--- |
| `GET /api/files` | 同步并返回默认工作空间文件树 | 200 `{ "workspaceId": "default", "items": TreeNode[], "totalFiles": number }` |
| `POST /api/folders` | 创建子目录（支持多级） | Body `{ "path": "docs/reports" }` → 201 `{ "path": "docs/reports" }`；已存在返 409 `ALREADY_EXISTS` |
| `GET /api/files/content?path=...&version=...` | 获取文件详情（文本类 <=2MB 附正文） | 200 `{ "file": FileDetail }`；不存在返 404 `FILE_NOT_FOUND` |
| `GET /api/files/raw?path=...&version=...&download=0\|1` | 读取原始字节流（图片预览 / 文件下载） | 永远含 `X-Content-Type-Options: nosniff`、`Content-Security-Policy: sandbox`、`Cache-Control: no-store`；仅安全光栅图片白名单且 `download!=1` 允许 `inline`，其余强制 `Content-Disposition: attachment`（`mime.FormatMediaType` 编码文件名） |
| `PUT /api/files/text` | 新建（`expectedVersion=0`）或编辑保存文本 | Body `{ "path", "content", "expectedVersion", "summary"?, "operator"? }` → 201/200 `{ "file": FileDetail }`；冲突 409；超 2MB 413 |
| `POST /api/files/upload` | 上传新文件或新版本（multipart，<=20MB） | Form `file` + (`path` 或 `dir`) + `expectedVersion`(默认0) + `summary`? + `operator`? → 201/200 `{ "file": FileDetail }` |
| `GET /api/files/versions?path=...` | 查询文件历史版本（`version DESC`） | 200 `{ "path": "...", "currentVersion": 2, "versions": FileVersion[] }` |
| `POST /api/files/restore` | 无损恢复至目标历史版本 | Body `{ "path", "targetVersion", "expectedVersion", "operator"? }` → 200 `{ "file": FileDetail }` |
| `DELETE /api/files?path=...&expectedVersion=...` | 删除文件（软删记录+删磁盘）或删除空目录 | 200 `{ "deleted": true, "path": "..." }`；目录非空返 409 `DIR_NOT_EMPTY`；版本冲突返 409 `VERSION_CONFLICT` |

### 共享数据结构定义

```ts
interface TreeNode {
  name: string;
  path: string;          // 规范化相对路径，如 "docs/report.md"
  type: 'dir' | 'file';
  version?: number;      // 仅 file
  sizeBytes?: number;    // 仅 file
  mimeType?: string;     // 仅 file
  kind?: 'text' | 'image' | 'binary';
  updatedBy?: string;
  updatedAt?: string;
  children?: TreeNode[]; // 仅 dir，空目录为 []
}

interface FileDetail {
  path: string;
  name: string;
  version: number;       // 当前查看的版本号
  latestVersion: number; // 文件最新版本号
  sizeBytes: number;
  sha256: string;
  mimeType: string;
  kind: 'text' | 'image' | 'binary';
  editable: boolean;     // kind === 'text' && sizeBytes <= 2MB
  updatedBy: string;
  updatedAt: string;
  content?: string;      // 仅 editable 为 true 时填充
}

interface FileVersion {
  version: number;
  sha256: string;
  sizeBytes: number;
  mimeType: string;
  summary: string;
  source: 'sync' | 'create' | 'edit' | 'upload' | 'restore' | 'external';
  createdBy: string;
  createdAt: string;
}

interface VersionConflictBody {
  error: { code: 'VERSION_CONFLICT'; message: string };
  conflict: {
    path: string;
    expectedVersion: number;
    currentVersion: number;
    currentUpdatedBy: string;
    currentUpdatedAt: string;
  };
}
```

### 文件类型判定规则（`kind`）
- **image（安全内联预览）**：扩展名为 `.png/.jpg/.jpeg/.gif/.webp/.bmp/.ico` 且嗅探非脚本类型。
- **text（可文本预览/编辑）**：常见文本/代码扩展名（`.md/.txt/.json/.yaml/.yml/.toml/.xml/.csv/.go/.ts/.tsx/.js/.jsx/.css/.html/.svg/.py/.c/.cpp/.h/.hpp/.java/.rs/.sh/.ps1/.sql/.env/.gitignore` 等）或内容 <= 2 MB 且不含 NUL 字节、为合法 UTF-8。注意 `.svg/.html` 在 `/api/files/content` 中可作为纯文本代码查看/编辑，但在 `/api/files/raw` 中强制作为附件下载防止 XSS。
- **binary**：其余二进制文件（`.pdf/.docx/.xlsx/.pptx/.zip` 等），仅展示元信息、下载与上传新版本。

## 4. 模块与并行拆分

- **后端包拆分（Codex 并行实现）**：
  1. `internal/config` + `internal/safepath` + `internal/objects`：配置 `ObjectsDir`、受限目录扩展（`OpenDir`/`Lstat`/`WriteFileAtomic`/`Remove`）与内容寻址快照存储 + 单测。
  2. `internal/storage` + `internal/filesvc`：SQLite 增量表与版本 CRUD + 真实目录同步纳管、写锁、乐观锁冲突检测、恢复与删除 + 单测。
  3. `internal/httpapi` + `cmd/server/main.go`：全部 M1 HTTP 路由、大小限制、安全下载头、版本 `0.2.0-m1` 与超时配置 + 接口测试。
- **前端模块（总控并行实现）**：
  - `src/api/client.ts`：新增文件树、目录、文本读写、上传、版本历史、恢复、删除 API 客户端。
  - `src/components/`：拆分 `FileTreeSidebar.tsx`、`FileWorkspace.tsx`、`VersionHistoryPanel.tsx`、`ConflictModal.tsx`，在 `App.tsx` 中集成并保留 M0 系统体检视图切换。
