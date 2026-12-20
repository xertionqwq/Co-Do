# Proposal

## Why

M0 已打通前后端与本地数据库、受限目录的基础骨架，但工作台尚未展示或管理真实项目文件。为了让团队成员（以及后续 M3 的 Agent）能够围绕同一份共享项目资产协作并追溯修改历史，需要立即实现基于真实目录的共享文件管理、内容寻址版本快照与并发写冲突拦截。

## What Changes

- **后端受限文件操作扩展**：在既有 `safepath.WorkspaceRoot` 上补充目录遍历、Lstat 符号链接过滤、原子写入（同目录临时文件 + `os.Root.Rename`）与安全删除能力，确保全部文件操作继续严格受限于 `workspace_data/` 内。
- **本地对象快照与版本表（方案 1A）**：新增 `data/objects/` 内容寻址快照目录（按 `SHA-256` 存储不可变版本正文）与 SQLite `files`、`file_versions` 表，记录每个文件的版本号（`v1 → v2`）、哈希、大小、变更摘要、来源与操作者。
- **真实目录懒同步纳管（方案 2A）**：以 `workspace_data/default/` 真实磁盘文件为准，扫描或写入前自动发现新文件并纳管为 `v1`，发现磁盘被外部修改时自动归档外部版本，避免静默覆盖本地改动。
- **共享文件与版本 HTTP API**：新增目录树查询、建目录、文件详情与文本预览、原始文件流（含安全响应头与附件下载）、文本新建/在线编辑保存（上限 2 MB）、文件上传/覆盖新版本（上限 20 MB）、版本历史查询、无损恢复历史版本及文件/空目录删除接口，写入统一基于 `expectedVersion` 乐观锁拦截并发冲突（HTTP 409）。
- **前端真实文件工作台**：升级左侧栏为真实共享文件树（含新建、建目录、上传与成员模拟身份切换），中央主区支持文本/代码在线预览编辑、图片预览、二进制文件下载与 409 冲突处理弹窗（一键存为冲突副本或重载新版），右侧栏展示当前文件版本历史时间线与无损恢复入口，同时保留 M0 系统联调面板切换。
- **本阶段明确不做**：实时多人协同编辑（OT/CRDT）、Office 文档内容级差异对比、回收站还原、独立登录鉴权（留待 M2）、Agent 自动改写与 ChangeSet 审查（留待 M3/M5）。

## Capabilities

### New Capabilities
- `shared-files`: 提供基于受限工作目录的共享文件树管理、文本/图片预览与在线编辑、文件上传下载、SHA-256 本地对象快照版本控制、无损历史恢复、真实目录外部变更纳管以及基于版本号乐观锁的并发冲突防护能力。

### Modified Capabilities
（无。既有 `workspace-bootstrap` 与 `workspace-path-guard` 行为契约保持完全兼容。）

## Impact

- **后端代码**：`backend/internal/config`（增加对象目录解析与校验）、`backend/internal/safepath`（扩展受限目录原子写/列目录/删除）、`backend/internal/storage`（增量建表 `files` / `file_versions` 与版本元数据访问）、新增 `backend/internal/objects`（内容寻址对象快照）与 `backend/internal/filesvc`（同步纳管、并发写锁与版本业务）、`backend/internal/httpapi` 与 `backend/cmd/server/main.go`（注册文件路由并适配 20 MB 读写超时）。
- **前端代码**：`frontend/src/api/client.ts`（扩展文件与版本接口类型及调用）、`frontend/src/App.tsx` 与拆分组件（共享文件树、预览/编辑器、历史版本栏、冲突弹窗）。
- **本地运行数据**：在 `data/objects/` 写入历史版本快照（已在 `.gitignore` 中被 `data/` 忽略）。
