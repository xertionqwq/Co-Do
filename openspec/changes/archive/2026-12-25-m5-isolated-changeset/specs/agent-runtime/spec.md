# Spec Delta

## MODIFIED Requirements

### Requirement: 策略 1 安全文件工具白名单、乐观锁保护与敏感文件拦截
Agent 执行循环 MUST 仅开放受控的 5 个安全文件工具（`list_files`、`read_file`、`search_files`、`write_file`、`delete_file`），严禁宿主机 Shell 或未注册工具；所有工具 MUST 经工作空间路径守卫与统一 `.git`/`.env*`/密钥敏感文件屏蔽，并对参数做严格 JSON 对象校验；读/列/搜工具 MUST 走当前会话的统一虚拟叠加草稿视图；`write_file` 与 `delete_file` MUST 由服务端绑定可信会话与活跃运行 ID，仅修改当前会话隔离草稿（校验 `expectedVersion`、禁止二进制覆写与目录文件互换），合入前绝不改写主工作空间真实目录或广播 `file.changed`，仅待人工审查合入后才进入主版本库并同步全员。

#### Scenario: Agent 读取资料并按期望版本写出新文件同步全员
- **WHEN** 操作者要求 Agent 读取 `README.md` 并在 `docs/agent-note.md` 写入内容，随后在同一会话继续读取该文件或基于过期版本再次写入，最终由操作者审查并合入该变更集
- **THEN** 执行阶段写入仅落入当前会话隔离草稿集（主目录不产生新文件）并实时向全员广播变更集更新，同会话后续 `read_file`/`list_files`/`search_files` 立即可见草稿内容；若传入的 `expectedVersion` 与当前基线不匹配，写入被拒绝并向模型返回冲突提示；经人工审查合入后才正式创建或递增主目录版本号与不可变快照（标记 `source="agent"`）并刷新所有在线窗口文件树

#### Scenario: 拦截未注册工具、路径穿越、敏感文件与畸形参数且不崩溃
- **WHEN** 模型输出 `run_shell`、访问 `../secret.txt` 或工作空间内 `.env`/`.envrc`/`.key` 文件、向二进制文件写入或在二进制删除墓碑上重写、尝试 `delete_file` 删除目录或提交缺失 `content` 字段的畸形参数
- **THEN** 安全门卫确定性拒绝该次调用并将受控失败原因作为工具观测结果回喂循环，不访问或修改任何受限文件与主目录文件，也不导致服务异常
