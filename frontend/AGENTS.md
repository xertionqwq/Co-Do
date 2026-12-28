# Co-Do 前端模块 · AI 协作与 Oil UI 开发约定（frontend/AGENTS.md）

> 本文档面向负责 `frontend/` 模块的 AI Agent（Antigravity、Codex、Cursor 等），作为根目录 [AGENTS.md](../AGENTS.md) 在前端领域的补充细则。

## 1. 前端技术基线与红线
- **技术栈**：React 19 + TypeScript 5.8 + Vite 6 + Tailwind CSS v4（使用 `pnpm` 管理依赖，源码位于 `frontend/src/`）。
- **视觉基线**：默认沿用当前暗色 Obsidian & Emerald 工作台体系（`#0d1117` / `#090d12` / `#11161d` / `#161c24` 与翡翠绿 / 紫罗兰 / 琥珀 / 天蓝 / 玫瑰红语义色）。**未经用户明确要求 `换风格` / `explore`，不得擅自切换整体主题或重写布局骨架**。
- **契约与测试保护**：
  - 严禁擅自改动 `frontend/src/api/client.ts` 与 `wsClient.ts` 中的后端 HTTP / WebSocket 协议字段（契约变更须先对齐后端与 OpenSpec）。
  - 严禁随意删除或重命名已有组件上的 `data-testid` 属性，避免破坏自动化验收用例。
- **原型边界**：根目录 `docs/index.html` 为独立静态概念原型，修改 `frontend/` 时**默认不要连带改动 `docs/index.html`**，除非用户明确点名同步。

## 2. Oil UI Skills 开发环境要求
本模块统一采用 `oil-oil/oil-ui` 开源 Skill 套件进行界面设计、流程走查与动效打磨。动手前请确认以下环境：

1. **必需的 3 个 Skill（全局安装）**：
   - `oil-ui`（视觉方向、版式层级、3 方向同屏对比、真实浏览器截图盲审、规范冲突排查）
   - `oil-ux`（业务流程梳理、精简步骤、防误操作与中断恢复走查）
   - `oil-motion-effect`（界面动效手感、弹层/侧栏转场、无障碍焦点归还与防拉伸检查）
   - 本机全局路径：`~/.gemini/config/skills/{oil-ui,oil-ux,oil-motion-effect}`
   - 若在新机器或新环境中缺失，先提示用户并运行以下命令安装：
     ```bash
     npx skills add oil-oil/oil-ui --full-depth --skill oil-ui --skill oil-motion-effect --skill oil-ux -g -a antigravity -y
     ```
2. **宿主机工具链依赖**：
   - **Node.js 22+**（本机已验 `v26.13.1`）+ **pnpm 12+**：用于前端构建以及 `oil-ui` / `oil-motion-effect` 的截图与动效体检脚本（`shoot.mjs`、`motion_check.mjs`）。
   - **Python 3.10+**（本机已验 `3.15.2`）：用于 `oil-ui` 的离线多方向对比页生成器（`build_explorer.py`）。
   - **本地 Chrome / Chromium / Edge**（本机已验就绪）：用于真实桌面/手机双端视口截图与盲审。
   - **降级守则**：若运行环境缺少浏览器、Python 或看图能力，按 `oil-ui` 约定诚实跳过对应检查并在交付说明中标注“未验证实际视觉/未生成对比页”，**严禁伪造验收结果**。
3. **中间产物与版本检查**：
   - 多方向候选稿、过程截图与对比页统一落在 `.oil-ui/`（已加入根目录 `.gitignore`），**严禁把中间过程文件写入 `frontend/src/` 或提交到 Git**；正式代码直接写回 `frontend/src/`。
   - 如需关闭 `oil-ui` 的公开版本列表检查，可设置环境变量 `OIL_NO_UPDATE_CHECK=1`。

## 3. 任务路由与三套 Skill 分工
按用户请求类型精确路由，避免过度流程或漏做设计把关：

| 任务类型 | 处理方式 |
| :--- | :--- |
| **明确点名的日常小改动**（改文案、调数量、微调某按钮颜色/间距、复用现有样式） | 直接最小化修改，**不触发** `oil-ui` 全套定方向与盲审流程；改动样式后在目标视口看一眼即可。 |
| **视觉设计、页面精修、多方案对比、规范冲突排查、只读 UI 评审** | 必须先读取并遵循 `oil-ui` 的 `SKILL.md` 与对应参考文档（优先走轻路径或目标式指令）。 |
| **操作流程未定、步骤繁琐、排查误操作或状态中断** | 必须先调用 `oil-ux` 定清起点、终点与恢复路径，再交回 `oil-ui` 做界面实现与视觉验收。 |
| **弹窗/抽屉/侧栏转场、微交互手感、卡顿或拉伸穿帮排查** | 调用 `oil-motion-effect`，遵守原生 CSS 优先与 6 条工程避坑配方（焦点归还、背景滚锁、`Esc`、`prefers-reduced-motion` 等）。 |
| **纯接口对接、状态同步 Bug、TS 类型修复（无视觉变化）** | 按普通前端工程任务处理，不调用设计类 Skill。 |

## 4. 验证与交付底线
- 每次修改 `frontend/src/` 后，必须执行 `pnpm build`（含 `tsc -b && vite build`），确认零 TypeScript 错误、零构建报错。
- 涉及页面布局、样式或交互流程的改动，必须在真实浏览器中验证桌面端（必要时含 390px 手机端）呈现与控制台零报错后，再向用户交付。
- 如同时涉及多个独立视图/动效改动，保持小步闭环，每次交付附简洁改动清单，方便用户按项确认或回滚。
