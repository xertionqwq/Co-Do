# Co-Do 库都 · 前端模块与 Oil UI 协作指南

本目录是 Co-Do（库都）的真实前端应用（React 19 + TypeScript + Vite 6 + Tailwind CSS v4）。

---

## 1. 目录速览与本地运行

```text
frontend/src/
├── App.tsx                       # 三栏主工作台骨架、WebSocket 实时同步与联调页
├── api/                          # HTTP 客户端（client.ts）与实时事件总线（wsClient.ts）
└── components/
    ├── FileTreeSidebar.tsx       # 左侧栏：频道 / Agent 会话 / 文件树 / 身份切换
    ├── ChatWorkspace.tsx         # 群聊工作区（含 @引用文件 与系统汇总卡）
    ├── AgentWorkspace.tsx        # Agent 执行轨迹、流式输出与会话接管（Handoff）
    ├── ChangesetReviewPanel.tsx  # 隔离工作副本 ChangeSet 红绿行级 Diff 审查
    ├── FileWorkspace.tsx         # 文件预览、在线编辑与历史快照只读横幅
    ├── VersionHistoryPanel.tsx   # 右侧版本历史时间线与无损恢复
    └── ConflictModal.tsx         # HTTP 409 版本冲突防覆盖弹窗
```

常用命令（在 `frontend/` 目录下运行）：

```bash
pnpm install     # 安装依赖
pnpm dev         # 启动 Vite 开发服务器（需配合后端或根目录 scripts/dev.ps1）
pnpm build       # 类型检查 + 生产构建（tsc -b && vite build）
```

---

## 2. Oil UI 套件三个 Skill 怎么分工？

日常改界面时，AI 助手已装配 `oil-oil/oil-ui` 套件中的 3 个开源 Skill，各管一摊：

| Skill | 负责什么 | 什么时候用 |
| :--- | :--- | :--- |
| **`oil-ui`** | 视觉方向、版式层级、配色字体、3 方向同屏对比页、浏览器截图盲审 | 新做页面、视觉精修、找风格、做只读 UI 评审 |
| **`oil-ux`** | 业务流程、减少操作步骤、防误操作与中断恢复走查（不写代码） | 新功能交互还没想清楚，或觉得某个流程绕弯、容易点错 |
| **`oil-motion-effect`** | 按下反馈、弹层/侧栏转场、手感调优、无障碍焦点归还与防拉伸检查 | 想让弹窗/切换更丝滑，或排查界面动效卡顿、穿帮 |

---

## 3. 日常怎么用？（两种常用方式）

### 方案一：最省事的「7 个目标词」快指令

不想写长篇需求时，直接按 **`用 oil-ui <目标词> <页面或模块>`** 发给 AI 即可：

| 目标词 | 它会做什么 | 不会动什么 | 可直接照抄的库都例句 |
| :--- | :--- | :--- | :--- |
| **`评审`**（`review`） | 截图诊断，按影响大小列出问题清单与改法 | **不动任何代码** | `用 oil-ui 评审 库都当前的 Agent 会话页，列出视觉和层级问题，先不改代码` |
| **`简化`**（`simplify`） | 去掉多余框线、杂乱角标和重复提示，用留白分组 | 保留全部业务功能与数据 | `用 oil-ui 简化 左侧导航栏和群聊消息卡片，保留所有功能` |
| **`优化`**（`improve`） | 挑最影响观感的 3～5 处细节修对齐、间距与状态 | 不改整体风格和布局骨架 | `用 oil-ui 优化 ChangeSet Diff 审查面板的头部信息和按钮对齐` |
| **`设计感`**（`craft`） | 去掉模板味，拉开标题层级、收拢配色并打磨质感 | 不改业务结构和品牌信息 | `用 oil-ui 设计感 润色库都的「联调状态页」，做成产品级项目概览页` |
| **`换风格`**（`explore`） | 生成 3 套不同构图/配色的离线同屏对比页等你选 | 选定前不动现有页面代码 | `用 oil-ui 换风格 给库都工作台生成 3 套不同方向的同屏对比页，我选定后再改代码` |
| **`统一`**（`unify`） | 排查各组件圆角、颜色、边框不一致，先交建议清单 | **第一轮不改代码**，等你定标准 | `用 oil-ui 统一 排查 frontend/src 下各组件的圆角、边框和按钮样式冲突` |
| **`手机端`**（`mobile`） | 针对 390px 窄屏重排阅读顺序，解决溢出与遮挡 | 不动电脑端布局 | `用 oil-ui 手机端 适配库都前端在 390px 下的侧栏与聊天布局，不动桌面端` |

> **小提示**：不确定选哪个词时，直接发 `oil-ui` 或 `oil-ui help`，AI 会把这份菜单列出来等你挑。

---

### 方案二：组合流水线（流程 → 视觉 → 手感）

做较完整的新功能或翻新核心交互模块时，可以把三个 Skill 串起来用，**先顺逻辑，再定画面，最后补手感**：

1. **先顺流程，再画界面（`oil-ux` + `oil-ui`）**：
   ```text
   先用 oil-ux 梳理一下「多人同时申请接管 Agent + 运行中软交接」的交互流程，看看有没有多余步骤或状态盲区；我确认方案后再用 oil-ui 落到 AgentWorkspace.tsx。
   ```
2. **先盲审挑刺，再按编号精修（`oil-ui 评审` → 定点改）**：
   ```text
   先用 oil-ui 评审 ChangesetReviewPanel.tsx，给我编号问题清单；我看完回复编号你再动手改。
   ```
3. **最后补齐克制的交互手感（`oil-motion-effect`）**：
   ```text
   用 oil-motion-effect 给 ConflictModal 弹窗、文件引用选择器浮层和侧栏切换加上克制的进出场动效，补齐 Esc 关闭、背景滚锁与焦点归还。
   ```

---

## 4. 什么情况不需要叫 Oil UI？

- **改法已经很明确的小改动**：例如“把这个按钮文案改成‘原子合入’”“把侧栏宽度改成 280px”“删掉这个副标题”，直接让 AI 改就行，不需要走 `oil-ui` 的方向确认和盲审流程。
- **纯接口联调 / 数据状态 Bug**：直接按正常前后端开发沟通即可，不触发设计 Skill。

---

## 5. 新电脑 / 新协作者一键配齐环境

如果你换了设备，或有新伙伴加入负责前端，只需确认本机已装 **Node.js 22+、Python 3.10+、Chrome/Edge**，然后运行一条命令全局安装这 3 个开源 Skill：

```bash
npx skills add oil-oil/oil-ui --full-depth --skill oil-ui --skill oil-motion-effect --skill oil-ux -g -a antigravity -y
```

- **中间过程文件**：多方案对比页与验收截图默认生成在仓库根目录 `.oil-ui/` 下（已加入 `.gitignore`，不会污染 Git 提交）。
- **关闭版本检查（可选）**：`oil-ui` 默认只读公开版本列表、不上传任何项目代码；如想彻底关闭，可在环境变量中设置 `OIL_NO_UPDATE_CHECK=1`。
- **AI 协作规则**：给 AI 阅读的前端开发红线与环境约束见 [frontend/AGENTS.md](./AGENTS.md)。
