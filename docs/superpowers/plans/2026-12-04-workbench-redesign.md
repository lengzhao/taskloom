# 工作台界面重设计 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal：** 把 `/v1/app` 工作台重做成多页面界面，以收件箱为首页：
- 收件箱：左边列表，右边预览，可以直接验收；
- 任务详情：独立页面，结构参照 GitHub Issue；
- 查找：⌘K 快速跳转，加一个「全部任务」页；
- 视觉：简洁中性风格。

现有能力一项不丢，后端接口和 CSP 都不改。

**Architecture：**
- 前端源码放在 `plugins/api/workspace/app/` 下，拆成骨架、多个 CSS 文件和多个 JS 文件。
- Go 在包初始化时，按显式列表把它们内联进同一个 HTML，结果缓存起来，每次请求直接返回。
- JS 是普通脚本，所有文件共享全局作用域。用 hash 路由：每个页面注册一个 `render(params)`，路由切换时清空主区再渲染。

**Tech Stack：**
- Go 1.27：`embed`、`io/fs`、`testing/fstest`；
- 原生 HTML/CSS/JS，没有构建链和外部资源；
- 用内置浏览器手工验证。

**Spec：** [docs/superpowers/specs/2026-12-04-workbench-redesign-design.md](../specs/2026-12-04-workbench-redesign-design.md)

## Global Constraints

- **CSP 不变**：`default-src 'self'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; frame-ancestors 'none'`。页面不得引用任何外部的 `src`、`href` 资源或字体。
- **不改后端业务接口、DTO、事件**。只能用现有接口；接口清单见设计文档附录和现 `app.html`。
- **请求层原样保留**：
  - 所有请求带 `X-Taskloom-Request: 1`；
  - 写请求带 `Idempotency-Key`，按 `method+path+JSON(body)` 指纹复用：最多 256 条；2xx/4xx 后删除，5xx 或网络错误时保留；
  - 上传按 name/size/lastModified 生成 key。
- **只按快照判断可用操作**：只看 `Can*`、`Blocked`、`NextActor`。状态名只用于显示。界面不出现依据版本、轮次、执行实例等内部机制名。
- **必须二次确认的操作**（文案保持不变）：取消任务、重开任务、移交负责人、调整必需子任务、移出参与者、归档/恢复项目、导入推荐标签、停用/启用成员。
- **路由表**：`#/inbox`（默认）、`#/owned`、`#/assigned`、`#/goals`、`#/projects`、`#/projects/{id}`、`#/tasks?q=&project=&status=&tag=&owner=&assignee=&level=&layout=`、`#/task/{id}`、`#/skills`、`#/settings`、`#/members`。
- **兼容旧链接**：启动时，`?task=<ID>` 改写为 `#/task/<ID>`（用 replaceState 删掉 query）；`?login=failed` 只提示一次，然后删掉。
- **收件箱分组**：
  - 待验收：`ForMe && NextActor==='reviewer'`；
  - 待我处理：其余 `ForMe`；
  - 等待子任务：自己负责或处理，且 `Position.WaitingOnSubtasks` 的行。
  
  空分组不显示。收件箱为空时仍停在收件箱，显示「暂无需要处理的事项」。
- **收件箱摘要**：格式为「等你做什么 · 处理人 · 相对时间」。按 `NextActor` 取文案：

  | NextActor | 文案 |
  |---|---|
  | reviewer | 等你验收 |
  | addressee | 等你回答问题 |
  | owner | 等你安排 |
  | assignee | 等你处理 |
  | （等待子任务） | 等待子任务 |

  时间取 `UpdatedAt`。不写「上一步是谁做的」。
- **视觉风格 A**：
  - 强调色 `#5b5bd6`；
  - 1px 细线分隔，圆角 6–8px，不加阴影（对话框和命令面板除外）；
  - 只用系统字体；
  - 颜色全部用 `:root` 变量定义，在 `prefers-color-scheme: dark` 下重新赋值；
  - 对比度不低于 WCAG AA。
- **状态颜色**：处理中蓝、验收中紫、已阻塞橙、已完成绿、已取消灰。
- **断点**：
  - 宽度低于 1100px：收件箱隐藏预览、点击直接进详情；详情页改为单列，属性栏移到主栏下方。
  - 宽度低于 760px：导航收进顶栏的菜单按钮；看板改为单列。
- **实时更新语义不变**：
  - 每 4 秒补拉一次；
  - 超过 100 个变化，或出现 `access.changed` 时整表重读，否则按 ID 重读；
  - 遇到 `resync_required` 重新同步；
  - 正在编辑或有对话框打开时不刷新，并提示「任务有新变化，已保留你的输入；完成编辑后刷新。」
- **验证**：每个任务结束时运行 `sh scripts/check.sh all`；最后一个任务再加跑 `sh scripts/check.sh race`。

## Review Focus

1. **无效深链接**：打开 `?task=` 或 `#/task/{id}` 时，ID 不存在或无权查看 → 提示「该任务不存在或你已无权查看」并回到收件箱，不能出现空白页。（Task 2）
2. **补拉时保留输入**：在详情页输入框、收件箱预览的验收意见、⌘K 输入框里打字时，恰好收到变化 → 输入保留并显示保留提示；输完后刷新。（Task 4、5、6）
3. **非管理员访问 `#/members`**：直接输入这个地址 → 回到收件箱，并且不发出任何 `/admin/*` 请求。（Task 7）
4. **预览中的任务变得不可见**：被取消、转交、移出项目，或者写入返回 204 → 预览清空并提示，列表移除这一行；用浏览器后退也不会显示旧内容。（Task 5）
5. **网络失败后重试**：在收件箱点「通过」时断网，恢复后再点 → 复用同一个幂等键，不会重复验收。（Task 5，沿用 `api()`）

---

## 文件结构

```
plugins/api/workspace/
  page.go            # 新：buildPage + 包级 page 变量
  page_test.go       # 新：拼接测试 + 拼好页面的自包含检查
  http.go            # 改：embed app/ 目录；/app 返回 page
  app_test.go        # 改：断言改读 page
  app.html           # 删除（Task 1 迁走）
  app/
    index.html       # 骨架，含 <!--STYLES--> <!--SCRIPTS-->
    css/tokens.css   # 颜色/圆角/间距变量与深色模式
    css/base.css     # 元素基础样式、按钮、输入、药丸、对话框
    css/shell.css    # 顶栏、侧栏、账号菜单、提示
    css/list.css     # 任务表格、看板、筛选条、收件箱列表
    css/detail.css   # 详情页主栏/属性栏/时间线/下一步条
    css/pages.css    # 目标/项目/Skill/设置/成员/命令面板
    js/core.js       # el/h/notice/handle/api/answer/retryKeys/time/ago/状态与缓存
    js/ui.js         # pill/按钮/对话框/confirmDialog/promptDialog/附件输入/选人
    js/router.js     # parseRoute/formatRoute/navigate/route 注册与分发
    js/changes.js    # 补拉轮询、refresh、arrivals、桌面通知
    js/tasklist.js   # 任务表格/看板组件 + 全部任务/我负责的/我处理的/项目任务页
    js/detail.js     # 任务详情各区块与 renderNextBar
    js/inbox.js      # 收件箱页、分组、摘要、预览、键盘
    js/palette.js    # ⌘K 命令面板
    js/pages.js      # 目标/项目列表/Skill/空间设置页
    js/members.js    # 成员与 Agent 页、密码对话框
    js/main.js       # 登录、start、外壳与账号菜单、路由表挂载
```

---

### Task 1：拼接器，以及迁移源码（界面不变）

**Files：**
- Create：`plugins/api/workspace/page.go`、`plugins/api/workspace/page_test.go`、`plugins/api/workspace/app/index.html`、`app/css/base.css`、`app/js/main.js`
- Modify：`plugins/api/workspace/http.go:21-22`（embed）和 `:78-82`（返回页面）、`plugins/api/workspace/app_test.go`
- Delete：`plugins/api/workspace/app.html`

**Interfaces：**
- Produces：
  - `func buildPage(fsys fs.FS, styles, scripts []string) ([]byte, error)`
  - 包级变量 `var page []byte`
  - 包级变量 `var styleFiles, scriptFiles []string`，路径相对于 `app/`。后续任务新增文件时，就往这两个列表里追加。
  - 骨架占位符固定为 `<!--STYLES-->` 和 `<!--SCRIPTS-->`。

- [ ] **Step 1：写失败测试** `page_test.go`

```go
func TestBuildPageInlinesInOrder(t *testing.T) {
	fsys := fstest.MapFS{
		"index.html": {Data: []byte("<head><!--STYLES--></head><body><!--SCRIPTS--></body>")},
		"a.css": {Data: []byte("a{}")}, "b.css": {Data: []byte("b{}")},
		"x.js": {Data: []byte("var x=1;")}, "y.js": {Data: []byte("var y=x;")},
	}
	b, err := buildPage(fsys, []string{"a.css", "b.css"}, []string{"x.js", "y.js"})
	// 断言 err==nil；页面里含 "<style>\na{}\nb{}\n</style>" 和 "<script>\nvar x=1;\nvar y=x;\n</script>"；
	// a{} 在 b{} 前；不再含 "<!--STYLES-->" / "<!--SCRIPTS-->"
}
func TestBuildPageRejectsMissingFile(t *testing.T)   // scripts 含不存在的 "z.js" → err != nil 且错误信息含 "z.js"
func TestBuildPageRejectsMissingMarker(t *testing.T) // index.html 缺少 <!--SCRIPTS--> → err != nil
func TestPageIsSelfContained(t *testing.T) {
	// 检查拼好的 page：不含 `src="http`、`href="http`、`<link`、`@import`、`url(http`、"<!--STYLES-->"、"<!--SCRIPTS-->"
}
```

- [ ] **Step 2：运行测试，确认失败**

Run：`go test ./plugins/api/workspace/ -run 'TestBuildPage|TestPageIsSelfContained' -v`
Expected：FAIL，报 `undefined: buildPage`

- [ ] **Step 3：在 `page.go` 实现 `buildPage`**
  - 用 `strings.Replace` 各替换一次占位符；缺文件或缺占位符时返回带文件名的 error。
  - 生成格式为 `<style>\n` + 每个文件内容各自加 `\n` + `</style>`，`<script>` 同理。
  - 在 `init()` 里执行：

    ```go
    sub, _ := fs.Sub(assets, "app")
    page, err = buildPage(sub, styleFiles, scriptFiles)
    ```

    出错就 `panic(err)`，这样进程启动阶段就会失败。

- [ ] **Step 4：迁移源码**
  - `app.html` 第 7–152 行 `<style>` 里的内容 → `app/css/base.css`。
  - 第 245–1544 行 `<script>` 里的内容 → `app/js/main.js`。
  - 其余部分 → `app/index.html`：原来 `<style>` 的位置写 `<!--STYLES-->`，原来 `<script>` 的位置写 `<!--SCRIPTS-->`。
  - `styleFiles = []string{"css/base.css"}`，`scriptFiles = []string{"js/main.js"}`。
  - `http.go` 改成 `//go:embed app`，`/app` 分支直接写 `page`。
  - `app_test.go` 改为对 `string(page)` 做原有断言。
  - 删除 `app.html`。

- [ ] **Step 5：运行测试，确认通过**

Run：`go test ./plugins/api/workspace/ -v && sh scripts/check.sh all`
Expected：PASS（包括 `TestAppMentionsExternalLogin` 和 http_test 中对 `/v1/app` 的断言）

- [ ] **Step 6：浏览器确认界面没变**
  - 按 [开发说明·初始化](../../development.md#初始化与-agent-登记) 起一个独立实例。
  - 用内置浏览器打开 `/v1/app`，登录后打开任意一个任务，留言一次。
  - Expected：外观和行为与迁移前一致；控制台没有报错。

- [ ] **Step 7：Commit**

```bash
git add plugins/api/workspace && git commit -m "refactor(workspace): assemble workbench page from app/ sources"
```

---

### Task 2：外壳、路由、样式变量和通用组件

**Files：**
- Create：
  - `app/css/tokens.css`、`app/css/shell.css`；
  - `app/js/core.js`、`app/js/ui.js`、`app/js/router.js`、`app/js/changes.js`：把 `main.js` 里对应的函数**原样搬过去**，不改逻辑。
- Modify：`app/index.html`、`app/css/base.css`、`app/js/main.js`、`page.go`（追加文件列表）

**Interfaces：**
- Produces（全局函数）：
  - `parseRoute(hash: string) → {name: string, id?: string, query: URLSearchParams}`
    - 空 hash 或无法识别的 hash 都返回 `{name:'inbox'}`。
  - `formatRoute(name, id?, query?) → string`，返回以 `#/` 开头的串。
  - `navigate(hash, {replace=false})`：设置 location.hash；`replace` 为真时用 `history.replaceState`，然后手动派发路由。
  - `route(name, render: (r) => void|Promise)`：注册页面。
  - `dispatch()`：在 `hashchange` 和启动时调用。它会：
    - 清空 `#content`；
    - 把侧栏中对应项设为 `.on`；
    - 调用 render。
  - `confirmDialog(message) → Promise<boolean>`。
  - `promptDialog({title, label, value, required, maxlength}) → Promise<string|null>`。
  - `openDialog(title, bodyNode) → {close()}`。
  - `isEditing() → boolean`：
    - 焦点在 input/textarea/select 上，或者有 `dialog[open]` 或命令面板打开时，返回 true；
    - 替代 `changes.js` 里原来的编辑判定。

- [ ] **Step 1：搬函数**
  - 按上面的分工，把函数从 `main.js` 搬到 core/ui/router/changes 四个文件。
  - `scriptFiles` 的顺序为：`js/core.js, js/ui.js, js/router.js, js/changes.js, js/main.js`。
  - 运行 `go test ./plugins/api/workspace/`，然后在浏览器回归 Task 1 Step 6。Expected：行为不变。

- [ ] **Step 2：外壳**
  - `index.html` 改成三块：
    - 顶栏：logo、`#search-trigger`（显示「搜索任务、目标、项目… ⌘K」）、通知图标、`#account` 头像菜单；
    - 左侧 `nav#sidebar`：分组和项目都按设计文档；
    - 主区 `#content`。
  - 账号菜单里有修改昵称、修改密码（`external(viewer.Subject)` 为真时隐藏）、开启桌面通知（仅在通知权限为 default 时显示）、退出。
  - 用 `tokens.css` 实现风格 A 的变量和深色模式。原来的 `--accent` 等变量名改为引用新变量，旧页面先在新外壳里照常显示。

- [ ] **Step 3：路由**
  - 现有各视图注册成路由：
    - `inbox`：暂时渲染旧的 mine 视图；
    - `tasks`、`goals`、`projects`、`project`、`skills`、`settings`；
    - `task`：暂时渲染旧的详情视图。
  - 启动时按 Global Constraints 处理 `?task=` 和 `?login=failed`，再调用 `dispatch()`。

- [ ] **Step 4：替换 prompt/confirm**
  - 所有 `confirm(` 改为 `await confirmDialog(`，文案不变。
  - 所有 `prompt(` 改为 `await promptDialog(`；拒绝审核时，`required` 设为 true。

- [ ] **Step 5：浏览器验证**（在 Task 1 起的实例上）
  - `parseRoute('#/task/TL-1')` 应等于 `{name:'task', id:'TL-1'}`。
  - `parseRoute('#/nope').name` 应为 `'inbox'`。
  - 访问 `/v1/app?task=<存在的ID>`：地址栏变成 `/v1/app#/task/<ID>`，并打开该任务。
  - 访问 `/v1/app?task=does-not-exist`：提示「该任务不存在或你已无权查看」，并停在 `#/inbox`。
  - 浏览器的前进、后退能在页面之间切换。
  - 取消任务时弹出自绘的确认框，点「取消」不会发请求。
  - 系统切换成深色后，所有区域都没有白底黑字的残留。
  - 用 `mcp__Claude_Browser__javascript_tool` 执行前两项断言，其余靠截图核对。

- [ ] **Step 6：** 运行 `sh scripts/check.sh all`，然后 Commit：`feat(workspace): new shell, hash routing and dialogs`

---

### Task 3：任务列表组件和各列表页

**Files：**
- Create：`app/js/tasklist.js`、`app/css/list.css`
- Modify：`app/js/main.js`（删除旧的列表、工具栏、新建表单）、`app/index.html`（删除旧的 `#task-area`）、`page.go`

**Interfaces：**
- Consumes：`route`、`navigate`、`formatRoute`、`openDialog`、`allTasks`、`list` 及其缓存（来自 core/main）。
- Produces：
  - `renderTaskList(container, {preset: {owner?, assignee?, project?}, hideProject?: boolean})`。
    - 筛选状态从 `parseRoute().query` 读，修改后用 `navigate(..., {replace:true})` 写回地址。
  - `openCreateTask({projectID?, parentID?}) → void`：新建任务对话框；后面的 ⌘K 和子任务都调用它。
  - `stateOf(row)`：沿用现有实现，返回 `'unassigned'|'handling'|'blocked'|'accepting'|'completed'|'cancelled'`。

- [ ] **Step 1：`renderTaskList`**
  - 工具栏第一行：搜索框（`aria-label="搜索任务"`，匹配标题、目标、编号）、项目下拉、「更多筛选」按钮、列表/看板切换、「+ 新建任务」。
  - 工具栏第二行：状态按钮，依次为全部/待分配/处理中/已阻塞/验收中/已完成/已取消，每个带当前计数。
  - 「更多筛选」弹出层里放标签、负责人、处理人、层级（`aria-label` 沿用原值）。已生效的筛选显示为带 ✕ 的药丸。
  - 表格列：任务（标题 + 编号 + 「新」/「属于「父」」/标签）、状态药丸、处理人（Agent 带 🤖）、负责人、更新时间（相对时间）。点击一行 → `navigate(formatRoute('task', id))`。
  - 看板：按状态分列，空列不显示。

- [ ] **Step 2：注册路由**
  - `tasks`：不带预设；
  - `owned`：preset `owner: viewer.Subject`；
  - `assigned`：preset `assignee: viewer.Subject`；
  - `project`：preset `project: id`，`hideProject: true`，并在页头放「← 所有项目」以及编辑、归档按钮（逻辑从旧 `openProject` 迁来）。

- [ ] **Step 3：`openCreateTask` 对话框**
  - 字段、校验和提交逻辑与旧表单一致：
    - 已选处理人但没填 Goal 时报错；
    - 项目下拉里不含已归档项目；
    - 成功后 `navigate` 到新任务；没有 Goal 时自动展开「修改要求」。

- [ ] **Step 4：浏览器验证**
  - 进入 `#/tasks`，选「项目：X」和「处理中」→ 地址变成 `#/tasks?project=X&status=handling`。刷新页面后，筛选和列表都保持不变。
  - 在搜索框输入标题里的词 → 只剩匹配的行。
  - 「更多筛选」选一个标签 → 出现药丸，点 ✕ 后恢复。
  - `#/owned` 只显示负责人是我的任务。
  - 在项目页新建任务 → 对话框里已预选该项目。
  - 已归档的项目不显示「+ 新建任务」。

- [ ] **Step 5：** 运行 `sh scripts/check.sh all`，然后 Commit：`feat(workspace): task list pages with URL filters`

---

### Task 4：任务详情页

**Files：**
- Create：`app/js/detail.js`、`app/css/detail.css`（把 render* 系列函数从 `main.js` 迁来后重排）
- Modify：`app/js/main.js`、`page.go`

**Interfaces：**
- Consumes：`route`、`navigate`、`confirmDialog`、`promptDialog`、`openCreateTask`、`isEditing`。
- Produces：
  - `renderNextBar(container, view, {compact: boolean, onDone?: (view) => void})`：下一步条，包含现有 renderNext 的全部判断和操作。
    - `compact` 为 true 时，提交结果和分配的表单收进 details 里。
    - 每次写入成功后，用新的视图调用 `onDone`。
  - `renderResultCard(container, view)`：当前结果。
  - `renderBasisView(container, view, {editable: boolean})`：任务要求。
  - `showTask(id) → Promise<view|null>`：沿用 `show()`。返回 null 表示不存在或不可见。

- [ ] **Step 1：页面结构**
  - 主栏依次为：
    1. 面包屑：父任务或目标 › 项目 › 编号，加「← 返回」（调用 `history.back()`；没有历史时回到 `#/inbox`）；
    2. 标题和状态；
    3. `renderNextBar`；
    4. 任务要求；
    5. 当前结果；
    6. 子任务；
    7. 提问；
    8. 时间线；
    9. 输入框：默认是留言，可切换为「提问」，选被问人，默认问负责人。
  - 属性栏依次为：负责人（移交）、处理人（分配或转交 + 执行状态与最近进展）、参与者、项目（移动）、标签（编辑）、验收方式，底部是任务控制（取消、重开）。
  - 各个操作的前置条件、请求和文案都原样迁移（对照设计文档附录「任务详情」逐条核对）。

- [ ] **Step 2：`task` 路由接 `showTask`**
  - 返回 null 时：提示「该任务不存在或你已无权查看」，并 `navigate('#/inbox', {replace:true})`。
  - 进入详情页时，把该任务从 freshIDs 里删掉。

- [ ] **Step 3：浏览器验证**（准备一个 Agent 已提交结果的任务：用 `taskloom-admin -mode enroll-agent` 登记 Agent，再用它的凭据通过 API 提交结果）
  - 下一步条显示「等你验收」并高亮。点「不通过，退回修改」时，不写意见会被拦下；写了意见后状态回到处理中。
  - 处理人就是负责人的任务，验收按钮显示为「确认完成 / 还要修改」。
  - 留言一次，再对它「追加更正」，时间线出现更正记录。
  - 「加载更早记录」能向前翻页，没有重复条目。
  - 在输入框里打字时，用另一个会话给这个任务留言；4 秒后提示「任务有新变化，已保留你的输入」，输入框内容不丢。
  - 宽度 1000px 时，属性栏在主栏下方。

- [ ] **Step 4：** 运行 `sh scripts/check.sh all`，然后 Commit：`feat(workspace): issue-style task detail page`

---

### Task 5：收件箱

**Files：**
- Create：`app/js/inbox.js`（list.css 里补收件箱样式）
- Modify：`app/js/main.js`（删除旧的 mine 视图）、`page.go`

**Interfaces：**
- Consumes：`renderNextBar`、`renderResultCard`、`renderBasisView`、`showTask`、`allTasks('&mine=true')` 的缓存、`stateOf`。
- Produces：
  - `inboxGroups(rows) → [{key:'review'|'todo'|'waiting', label, rows}]`：空组不返回。
  - `inboxSummary(row) → string`：文案见 Global Constraints，例如 `'等你验收 · 处理人 🤖 数据 Buddy · 5 分钟前'`。
  - 侧栏收件箱的计数 = 待验收 + 待我处理的行数，口径与原来的 `inboxMap.size` 相同。

- [ ] **Step 1：页面**
  - 左栏是分组列表：「待验收 · n」「待我处理 · n」「等待子任务 · n」。
  - 每一行显示：标题、`inboxSummary`、「新」标记、项目名。
  - 选中的任务 ID 存在内存变量 `inboxSelected` 里，不进 URL。
  - 右栏是预览，依次为：面包屑、标题和状态、`renderNextBar(..., {compact:true, onDone})`、`renderResultCard`、`renderBasisView(..., {editable:false})`、「打开详情 ↗」。
  - `onDone`：
    - 如果该任务已不在收件箱，选中原位置的下一行；没有下一行就选上一行；都没有就显示空状态。
    - 如果还在，就用新视图重新渲染预览。
  - 键盘：焦点在列表时，↑/↓ 切换选中，回车 `navigate` 到详情。`isEditing()` 为真时不响应。
  - 宽度低于 1100px 时不显示预览，点击一行直接进详情。
  - 列表为空时显示「暂无需要处理的事项」。

- [ ] **Step 2：处理变化**
  - `changes.js` 刷新后，如果在 inbox 路由上，重新分组。
  - 选中的任务不在新列表里时：清空预览，并提示「该任务已不在你的可见范围内」。
  - 写入返回 204 时同样处理。

- [ ] **Step 3：浏览器验证**
  - 在 javascript_tool 中执行以下三条断言：

    ```js
    inboxSummary({NextActor:'reviewer', Assignee:{Subject:'a'}, UpdatedAt: new Date().toISOString()}).startsWith('等你验收 · 处理人 ')
    inboxSummary({NextActor:'addressee', ...}).startsWith('等你回答问题')
    inboxGroups([{ForMe:true, NextActor:'reviewer'}, {ForMe:true, NextActor:'assignee'}]).map(g => g.key).join() === 'review,todo'
    ```

  - 准备两个待验收任务。在预览里点「通过」第一个 → 预览自动切到第二个，计数从 2 变成 1。
  - 预览中的任务被另一个会话取消 → 4 秒内预览清空并提示，列表少一行；按浏览器后退不会再出现旧内容。
  - 在预览里写验收意见时有变化到达 → 输入保留，显示保留提示。
  - 断网（在 DevTools 里设为 offline），点「通过」报错；恢复网络后再点一次 → 两次请求的 `Idempotency-Key` 相同，任务只验收一次。在 read_network_requests 里核对请求头。
  - 账号没有待办时，首页是收件箱并显示空状态。

- [ ] **Step 4：** 运行 `sh scripts/check.sh all`，然后 Commit：`feat(workspace): inbox home with preview`

---

### Task 6：⌘K 命令面板

**Files：**
- Create：`app/js/palette.js`（命令面板样式写在 pages.css 里）
- Modify：`app/js/main.js`（绑定快捷键和顶栏触发器）、`page.go`

**Interfaces：**
- Consumes：`api`、`navigate`、`formatRoute`、`openCreateTask`、项目缓存。
- Produces：
  - `openPalette()`、`closePalette()`；
  - `rememberOpened(id, title)`：由 `task` 路由调用；内存里最多保留 8 条，不写入 storage。

- [ ] **Step 1：实现**
  - 按 ⌘K 或 Ctrl+K、或点顶栏搜索框打开面板，Esc 关闭。打开期间 `isEditing()` 为真。
  - 输入停顿 200ms 后：
    - 调用 `GET /tasks?q=<输入>&limit=8`，词数超过 8 个时只取前 8 个；
    - 同时在项目缓存里按名称做子串匹配，最多 5 条。
  - 两组结果中命中的关键词高亮。
  - 输入为空时显示 `rememberOpened` 里记下的任务。
  - 底部固定两项：「在全部任务中查看全部结果」→ `#/tasks?q=…`；「新建任务」→ `openCreateTask()`。
  - 键盘：↑/↓ 选择，回车打开。
  - 用 seq 计数丢弃过期的响应，避免旧结果覆盖新结果。

- [ ] **Step 2：浏览器验证**
  - 在收件箱按 ⌘K，输入标题中的一个词 → 出现匹配的任务，关键词高亮；回车进入详情。
  - 快速连续输入「周」「周报」→ 最终只显示「周报」的结果。
  - 输入项目名 → 项目组里出现该项目，回车进入 `#/projects/{id}`。
  - 底部第一项把 `q` 带到全部任务页。

- [ ] **Step 3：** 运行 `sh scripts/check.sh all`，然后 Commit：`feat(workspace): command palette search`

---

### Task 7：目标、项目、Skill、设置、成员页

**Files：**
- Create：`app/js/pages.js`、`app/js/members.js`、`app/css/pages.css`
- Modify：`app/js/main.js`（迁出剩余的页面代码后，只保留登录、start 和外壳）、`app/index.html`（删掉 members 对话框，password 对话框保留）、`page.go`

**Interfaces：**
- Consumes：`route`、`navigate`、`confirmDialog`、`promptDialog`、`openDialog`、`renderTaskList`。
- Produces：路由 `goals`、`projects`、`skills`、`settings`、`members` 的渲染函数。

- [ ] **Step 1：迁移**
  - 以下页面把现有 render 函数迁过来，换上新样式，功能不变：
    - 目标页：进度卡片、「只看我负责的目标」；
    - 项目列表：卡片、「显示已归档项目」、新建项目对话框；
    - Skill 页：本地筛选、按审核状态筛选、下载 zip、管理员审核；
    - 空间设置：空间资料、标签管理、导入推荐标签。
  - `members` 页面由原来的成员对话框改成：
    - 添加成员、停用/启用、设置或重置密码、改昵称；
    - 签发凭据：复制、下载凭据文件、撤销本次凭据；同一对象同一天数重试时复用 `ExpiresAt`；
    - 审计记录。
  - 离开路由时清空凭据明文和签发表单，并设 `pendingRefresh = true`。
  - 非管理员访问 `members`：直接 `navigate('#/inbox', {replace:true})`，不发请求。
  - 侧栏的 Skill 项沿用原探测逻辑：`GET /skills/capabilities?size=1` 成功才显示。

- [ ] **Step 2：浏览器验证**
  - 管理员在 `#/members` 签发凭据 → 出现明文；切到 `#/inbox` 再回来 → 明文已清空。
  - 用普通成员登录，在地址栏输入 `#/members` → 回到收件箱；read_network_requests 里没有 `/admin/` 请求。
  - 归档项目会弹自绘确认框，确认后卡片上显示「已归档」。
  - 外部身份的成员行没有「设置密码」按钮。

- [ ] **Step 3：** 运行 `sh scripts/check.sh all`，然后 Commit：`feat(workspace): restyle remaining pages; members as a page`

---

### Task 8：响应式、文档与全量核对

**Files：**
- Modify：`app/css/*.css`（断点调整）、`docs/api.md` 的「工作台」一节、`docs/development.md` 的「验证范围与已知限制」中关于工作台的条目

- [ ] **Step 1：断点**
  - 宽度低于 760px：导航收进顶栏的 ☰ 按钮，点开是抽屉；看板改为单列；表格只留「任务」和「状态」两列。
  - 用 `mcp__Claude_Browser__resize_window` 分别在 mobile、tablet 和 1280 宽度下截图，确认没有横向滚动条。

- [ ] **Step 2：更新 docs/api.md「工作台」**
  - 把原来对页面结构的描述（「等我处理」页、筛选在列表上方等）改成：收件箱、详情页、⌘K、全部任务页，以及路由表。
  - 写明：`/v1/app?task=<ID>` 仍可用，会改写为 `#/task/<ID>`；全部任务页的筛选写在地址里。
  - 写明源码组织：`plugins/api/workspace/app/` 下的多个源文件在启动时拼成一个全内联页面，CSP 不变。
  - 其余事实（幂等、补拉、提醒、Skill、成员等）保持原文，只改与新结构不符的措辞。
  - 文档里每条事实只写在一处。

- [ ] **Step 3：全量核对**
  - 对照设计文档附录逐条在浏览器中走一遍；Review Focus 的 5 条要全部复测。
  - 在 `docs/development.md` 里更新工作台的验证范围：写明这次实际验证了哪些路径；没验证的（真实系统通知弹窗、resync 的真实触发）照实保留。

- [ ] **Step 4：** 运行 `sh scripts/check.sh all && sh scripts/check.sh race`。Expected：全部 PASS。Commit：`docs: describe redesigned workbench`
