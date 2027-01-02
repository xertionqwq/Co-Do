# Spec Delta

## ADDED Requirements

### Requirement: 会话重命名、只读归档恢复与墓碑软删除
系统 SHALL 支持对持久化 Agent 会话执行重命名、只读归档、从归档恢复及墓碑软删除，并保持运行态（`status`）与生命周期状态（`archivedAt` / 软删除墓碑）正交解耦；全部生命周期写操作 MUST 仅允许显式传入的当前控制者或工作空间管理员执行，MUST 校验必填乐观锁版本（`expectedRevision >= 1`），且每次实际变更（实际重命名、归档、恢复、软删除）MUST 唯一递增一次 `revision` 并更新 `updatedAt`。

#### Scenario: 控制者或管理员重命名活跃会话并拦截非法标题、归档态与旧版本
- **WHEN** 控制者或工作空间管理员对活跃会话（含运行中）提交不含控制字符、经去首尾空白后为 `1..64` 个合法 UTF-8 字符的新标题与匹配的 `expectedRevision`，或提交空白/超长/含控制字符/非法编码标题、相同标题、旧版本，或对已归档会话及越权成员尝试重命名
- **THEN** 合法改名更新标题、递增 `revision` 并广播 `agent.session.updated`；同名请求在权限、非归档与版本校验均通过后幂等返回且保持 `revision` 与 `updatedAt` 不变、不广播；非法标题返 HTTP 400，越权返 HTTP 403，旧版本或已归档态返 HTTP 409

#### Scenario: 归档与恢复受预约移交、运行态与未审草稿硬拦截保护且推进版本
- **WHEN** 控制者或管理员对空闲且无预约移交、无 `pending` ChangeSet 的活跃会话执行归档，随后查看历史/已合入 Diff 并执行恢复；或在归档恢复后提交旧版本删除确认；或在会话存在预约移交、运行中任务或 `pending` ChangeSet 时尝试归档/删除
- **THEN** 归档写入 `archivedAt`、失效挂起 `pending` Handoff 为 `superseded`、递增一次 `revision` 并广播 `agent.session.updated`，归档期内只读回放与已合入 Diff 仍可查阅；恢复清空 `archivedAt`、递增一次 `revision` 并广播 `agent.session.updated`，旧版本删除因版本不匹配被 HTTP 409 拒绝；存在预约移交、运行中任务或 `pending` ChangeSet 时均返 HTTP 409 硬拦截且不改变会话与草稿状态

#### Scenario: 墓碑软删除保留账本与对象存储并使会话对外不可见
- **WHEN** 控制者或管理员对空闲且无预约移交、无 `pending` ChangeSet 的活跃或已归档会话提交严格 Query 参数执行软删除
- **THEN** 服务端仅写入软删除墓碑、递增一次 `revision`、失效挂起 `pending` Handoff、在释放占位前清理该会话内存读指纹缓存并广播 `agent.session.deleted`，严禁物理删除 `agent_runs`、`agent_events`、`messages` 及 `data/objects/` 对象文件；此后列表查询与单会话读写均不再返回该会话（返 HTTP 404）

### Requirement: 会话列表筛选、全写入口生命周期守卫与内存串行边界
系统 SHALL 在会话列表接口支持 `scope=active|archived|all`（默认 `active`）筛选并排除已软删会话；除允许对已归档会话执行只读查阅、恢复与软删除外，所有业务写入口 MUST 统一拒绝已归档（HTTP 409）与已软删（HTTP 404）会话，且生命周期变更 MUST 与任务启动、手动压缩按会话串行化并在 SQLite 单事务内完成终局裁决。

#### Scenario: 已归档或已软删会话拦截全部业务写入口并按 scope 正确筛选
- **WHEN** 客户端分别按默认、`scope=active`、`scope=archived`、`scope=all` 或非法 `scope` 查询会话列表，并对已归档或已软删会话尝试发起 Run、取消历史 Run、手动压缩（含空历史）、切换模型（含缺密钥场景）、Handoff 操作、草稿审查或内部草稿写入
- **THEN** 列表按 `scope` 准确返回对应未软删会话（非法 `scope` 返 HTTP 400）；对外业务写入口在模型可用性解析前即拦截已删（HTTP 404 `AGENT_SESSION_NOT_FOUND`）与已归档（HTTP 409 `AGENT_SESSION_ARCHIVED`），内部草稿写入工具同样拒绝修改且不递增版本；已归档会话仍允许查阅详情、历史回放、已合入 Diff 以及执行恢复或软删除

#### Scenario: 启动窗口与归档删除并发触发时严格串行且安全释放资源
- **WHEN** 针对同一空闲会话并发触发 `StartRun` 或 `CompactSession` 与 `Archive` / `Delete`，或生命周期请求在获取会话占位后因权限/版本失败或服务停机退出
- **THEN** 内存层按会话占位串行化并在数据库单事务内复核运行态、预约态、未审草稿与生命周期态，绝不产生“运行中但已归档/已删除”的撕裂状态；所有成功与失败路径均唯一释放占位与停机计数，服务 `Close()` 不发生阻塞或计数异常

### Requirement: 前端生命周期交互、多窗口收敛同步与群聊历史卡片降级
前端工作台 SHALL 在侧栏提供活跃/已归档会话筛选、重命名、归档/恢复与锁定版本的删除二次确认交互，为已归档会话展示只读横幅并独立禁用全部业务写入口，在页面生命周期内维护内存删除墓碑、全量列表收敛与关联状态版本门控以防止旧快照回退，并在点击指向已软删会话的群聊历史卡片时先验详情再跳转以保留聊天输入草稿。

#### Scenario: 多窗口实时同步、断线重连收敛与群聊历史卡片安全降级
- **WHEN** 窗口 A 重命名、归档、恢复或删除某会话，窗口 B 正停留在同一会话、收到迟到的旧详情/旧列表/旧 Handoff/旧 ChangeSet 响应、经历断线重连，或在群聊中编辑未发送消息时点击指向已软删会话的历史卡片
- **THEN** 窗口 B 实时更新侧栏分组、标题、只读横幅并失效对应待确认弹窗；已删会话经内存墓碑拦截绝不因迟到快照回魂，重连后按 `scope=all` 完整列表收敛；若停留会话被删则安全切出并提示（不强制打断文件/群聊视图）；点击群聊已删会话卡片先拉首屏详情识别 HTTP 404，弹友好提示且保留聊天输入草稿与当前视图不变
