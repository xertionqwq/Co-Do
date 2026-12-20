# workspace-path-guard Specification

## Purpose

为 Co-Do 共享工作空间提供策略 1 文件路径安全边界（相对路径规范化校验 + 受限目录根句柄访问），确保所有由用户或 Agent 触发的路径校验与文件操作都被内核级限制在指定工作空间根目录内，杜绝路径穿越与符号链接逃逸。

## Requirements

### Requirement: 规范化并校验合法工作空间相对路径
路径安全守卫 MUST 接收用户或 Agent 传入的相对路径，先统一分隔符并逐段审查，仅返回严格位于工作空间根目录内的规范化相对路径（正斜杠分隔），MUST NOT 向业务层暴露或依赖拼接后的宿主机绝对路径进行打开操作。

#### Scenario: 解析合法相对路径与子目录路径
- **WHEN** 传入 `"README.md"`、`"docs/实验报告.docx"`、`"docs\\report.md"` 或 `"./docs/./a.txt"`
- **THEN** 守卫返回规范化后的相对路径（如 `"README.md"`、`"docs/实验报告.docx"`、`"docs/report.md"`、`"docs/a.txt"`）

#### Scenario: 拒绝空路径、空白路径或解析为根目录自身
- **WHEN** 传入 `""`、`"   "`、`"."` 或 `"./."`
- **THEN** 守卫返回明确的路径非法错误

### Requirement: 全面拦截路径穿越、绝对路径与 Windows 危险命名
路径安全守卫 MUST 在路径折叠（Clean）之前逐段检查，拒绝任何包含 `..` 段（含 `"a/../b"`）、冒号 `:`（含盘符相对路径 `"C:foo"`、盘符绝对路径 `"C:\\a"` 与 NTFS 备用数据流 `"a.txt:stream"`）、前导 `/` 或 `\`、UNC 路径（`"\\\\server\\share"`）、NUL 空字节（`"\x00"`）、路径段末尾空格或末尾点，以及 Windows 保留设备名（如 `"CON"`、`"NUL"`、`"nul.txt"`、`"COM1"`）的输入。

#### Scenario: 拦截各种形式的路径穿越与上跳
- **WHEN** 传入 `"../secret.txt"`、`"docs/../../etc/passwd"`、`"a/../b"` 或 `"..\\outside.txt"`
- **THEN** 守卫返回越界拦截错误，拒绝解析

#### Scenario: 拦截 Windows 盘符、UNC、备用流与保留设备名
- **WHEN** 传入 `"/etc/passwd"`、`"\\foo"`、`"C:foo"`、`"C:\\Windows\\win.ini"`、`"\\\\localhost\\c$"`、`"a.txt:hidden"`、`"CON"`、`"docs/nul.txt"` 或 `"docs/a. "`
- **THEN** 守卫返回安全拦截错误，拒绝解析

### Requirement: 基于受限目录根句柄拦截符号链接与 Junction 逃逸
所有真实的文件读写与目录操作 MUST 通过绑定到工作空间根目录的受限句柄（Go 标准库 `os.Root`）执行；当路径经过指向工作空间根目录外部的符号链接（Symlink）或 Windows 目录联接（Junction），包括在越界外链父目录下尝试新建文件时，系统 MUST 拒绝访问。

#### Scenario: 拒绝通过外链符号链接或 Windows Junction 读写文件
- **WHEN** 工作空间内存在指向根目录外部的目录联接（Junction）或符号链接，并尝试经由该路径读取已有文件或新建文件
- **THEN** 受限目录根操作直接拦截并返回安全错误，宿主机外部目录不受任何读取或写入影响
