# 任务关键词搜索 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 让调用者（HTTP `GET /tasks?q=` 与 MCP `find_tasks`）按关键词在自己可读的任务中查找标题或目标。

**Architecture:** `cap/workflow.ListFilter` 加 `Query`。`workflow.Query.List` 逐条处理任务时，先对标题和目标做多词 AND 的子串匹配，先做权限检查，可读但不命中的在推导前跳过（终审修正）。HTTP 只透传参数；MCP 新工具复用 `List`。

**Tech Stack:** Go、PluginKit、GORM（不改存储）。

**Spec:** [docs/superpowers/specs/2026-12-01-task-search-design.md](../specs/2026-12-01-task-search-design.md)

## Global Constraints

- 只匹配 `Task.Title` 与 `Task.Goal`；不匹配 Criteria、时间线、结果或文件。
- 按 `strings.Fields` 拆词；拆完为空等于不过滤；超过 8 个词 → `fault.Input(fault.CodeInvalid, "q")`。
- 每个词 `strings.ToLower` 后须是 `ToLower(Title)` 或 `ToLower(Goal)` 的子串；所有词都须命中（AND）。
- 不按状态过滤：已完成、已取消的任务也会返回。
- 不改表结构、存储接口或 `inbox`。
- 匹配函数是 `plugins/workflow` 内部的未导出函数。
- 文档：`docs/api.md` 的 `GET /tasks` 一行，`docs/mcp-adapter.md` 工具表加 `find_tasks`。
- 验证：`sh scripts/check.sh all` 与 `sh scripts/check.sh race`。

## Review Focus

1. 中文与大小写混合（如 `Weekly 周报` 匹配 `weekly周报汇总`）：应命中，由 Task 1 测试覆盖。
2. 搜索串前后或中间有多个空白、或全是空白：应等同于单个空格分隔或不过滤，由 Task 1 测试覆盖。
3. 命中任务稀疏且带 `limit`：多页合起来恰好是全部命中，每条只出现一次，由 Task 1 测试覆盖。
4. 只有不可读任务命中：结果为空，不报错，不暴露其存在，由 Task 1 和 Task 3 测试覆盖。
5. `q` 与 `mine=true` 同时使用：只返回同时满足两者的任务，由 Task 1 测试覆盖。

---

### Task 1: List 支持 Query

**Files:**
- Modify: `cap/workflow/workflow.go:200-205`（`ListFilter`）
- Modify: `plugins/workflow/query.go:234-326`（`List` 与 `add`）
- Create: `plugins/workflow/search.go`
- Test: `plugins/workflow/search_test.go`

**Interfaces:**
- Produces:
  - `api.ListFilter` 新增字段 `Query string`（注释：空白分隔的词须全部出现在标题或目标中，不区分大小写）；
  - `const api.MaxQueryWords = 8`（放在 `MaxListLimit` 旁）；
  - 未导出的 `searchWords(q string) ([]string, error)` 与 `matches(t task.Task, words []string) bool`，位于 `plugins/workflow/search.go`。

- [ ] **Step 1: 写失败测试** `TestListFindsTasksByTitleAndGoal`，位于 `plugins/workflow/search_test.go`（package `workflow_test`，用 `setup(t, nil)` 与 `f.tasks.Create`）：
  - 建 4 个任务：
    - A：Title `Weekly 周报`，Goal `汇总进展`；
    - B：Title `修复登录`，Goal `排查 OAuth 回调`；
    - C：Title `周会`，Goal `准备 weekly 材料`；
    - D：`outsider` 不可读的 `周报 草稿`（由 `f.owner` 建，`outsider := f.human(t, "outsider")`）。
  - 断言（以 `outsider` 之外的 `f.owner` 读）：

```go
ids := func(rows []api.Summary) []string { /* 收集 Task.ID 并排序 */ }
// 多词 AND，可分别命中标题和目标；不区分大小写
rows, _, _ := f.query.List(f.ctx, f.owner, api.ListFilter{Query: "weekly 周"})   // → A、C
rows, _, _ = f.query.List(f.ctx, f.owner, api.ListFilter{Query: "  oauth   修复 "}) // → B
rows, _, _ = f.query.List(f.ctx, f.owner, api.ListFilter{Query: "不存在"})          // → 空，无错误
rows, _, _ = f.query.List(f.ctx, f.owner, api.ListFilter{Query: "   "})            // → 全部 4 个
// 不可读的任务不出现
rows, _, _ = f.query.List(f.ctx, outsider, api.ListFilter{Query: "周报"})           // → 空（outsider 读不到 A、D）
// 超过 8 个词
_, _, e := f.query.List(f.ctx, f.owner, api.ListFilter{Query: "a b c d e f g h i"})
// errors.Is(e, fault.ErrInput)
```

- [ ] **Step 2: 写失败测试** `TestListQueryPagesAndMine`，同一文件：
  - 建 7 个任务，其中下标为偶数的 Title 含 `报告`（共 4 个）。
  - 用 `ListFilter{Query: "报告", Limit: 2, Cursor: cursor}` 循环翻页：每条恰好出现一次，合计 4 条，最后一页 `next == ""`。
  - `ListFilter{Query: "报告", Mine: true}`：结果是不带 Query 的 `Mine: true` 结果中、标题含 `报告` 的子集（逐 ID 比较）。

- [ ] **Step 3: 运行，确认失败**

Run: `go test ./plugins/workflow/ -run 'TestListFindsTasksByTitleAndGoal|TestListQueryPagesAndMine' -v`
Expected: 编译失败（`Query` 未定义）

- [ ] **Step 4: 实现**
  - `cap/workflow/workflow.go`：加 `Query` 字段与 `MaxQueryWords`。
  - `plugins/workflow/search.go`：实现 `searchWords`（`strings.Fields` 后统一转小写；超过 `api.MaxQueryWords` 返回 `fault.Input(fault.CodeInvalid, "q")`）和 `matches`。
  - `query.go` 的 `List`：
    - 在已有的 limit 校验之后调用 `searchWords`，在打开事务之前；
    - `add` 在 `task.read` 检查之后加 `if len(words) > 0 && !matches(t, words) { return nil }`（终审修正：先匹配会让响应时间随不可读任务内容变化）。

- [ ] **Step 5: 运行，确认通过**

Run: `go test ./plugins/workflow/ -v -run 'TestList'`
Expected: PASS（含原有的 `TestListPagesCoverEveryTaskOnce`）

- [ ] **Step 6: 提交**

```bash
git add cap/workflow/workflow.go plugins/workflow/search.go plugins/workflow/search_test.go plugins/workflow/query.go
git commit -m "feat(workflow): filter task list by title and goal words"
```

### Task 2: HTTP `GET /tasks?q=`

**Files:**
- Modify: `plugins/api/task/http.go:59-89`（`list`）
- Modify: `docs/api.md:68`
- Test: `plugins/api/task/http_test.go`

**Interfaces:**
- Consumes: Task 1 的 `api.ListFilter.Query`。

- [ ] **Step 1: 写失败测试**：在 `http_test.go` 中，紧跟 `/tasks?mine=true` 那段断言之后：
  - `GET /tasks?q=` 加 URL 编码的已有任务标题片段 → 200，结果含该任务；
  - `GET /tasks?q=不存在的词` → 200，结果为 `[]`；
  - `GET /tasks?q=a+b+c+d+e+f+g+h+i` → 400，`p.Field == "q"`。
- [ ] **Step 2: 运行确认失败**：`go test ./plugins/api/task/ -v`，Expected: FAIL（`q` 被忽略）。
- [ ] **Step 3: 实现**：`f.Query = q.Get("q")`。
- [ ] **Step 4: 更新 `docs/api.md`**：`GET /tasks` 一行补一句：“`?q=` 按空白拆词（最多 8 个，超出 400），每个词都须出现在标题或目标中（不区分大小写的子串），可与 `mine`、`id`、`limit` 组合，不按状态过滤。”
- [ ] **Step 5: 运行确认通过**：`go test ./plugins/api/task/ ./docs/... -v`（文档链接检查若在其他包，以 `go test ./...` 为准）。Expected: PASS。
- [ ] **Step 6: 提交**

```bash
git add plugins/api/task/http.go plugins/api/task/http_test.go docs/api.md
git commit -m "feat(api): search tasks with GET /tasks?q="
```

### Task 3: MCP `find_tasks`

**Files:**
- Modify: `plugins/api/mcp/tools.go`（工具表紧跟 `inbox`；在 `case "inbox"` 之后加分支；`findPage` 常量放在 `inboxPage` 旁）
- Modify: `docs/mcp-adapter.md:20` 之后
- Test: `plugins/api/mcp/mcp_test.go`

**Interfaces:**
- Consumes: Task 1 的 `api.ListFilter.Query`；现有的 `required(args, names...)`、`pretty`、`schema`、`str`。

- [ ] **Step 1: 写失败测试** `TestAgentFindsTasksThroughMCP`：
  - Agent 用 `create_task` 建 `{"title": "整理周报", "goal": "汇总本周进展", "assignee": "agent"}`。
  - owner 用 `f.ownerCall("POST", "/tasks", map[string]any{"Title": "周报 私有", "Goal": "g"}, nil)` 建一个 Agent 不参与的任务。
  - 断言：

```go
text, isErr := f.tool("find_tasks", map[string]any{})          // isErr && strings.Contains(text, "query")
text, _ = f.tool("find_tasks", map[string]any{"query": "周报 本周"}) // 含 Agent 建的任务 ID 与 "\"step\""，不含 "私有"
text, _ = f.tool("find_tasks", map[string]any{"query": "不存在"})    // == "没有找到标题或目标包含这些词的任务。"
```

- [ ] **Step 2: 运行确认失败**：`go test ./plugins/api/mcp/ -run TestAgentFindsTasksThroughMCP -v`，Expected: FAIL（未知工具）。
- [ ] **Step 3: 实现**
  - 工具定义：名称 `find_tasks`，required `query`，说明文字逐字采用设计文档中的“说明（拟）”；
    - `query` 参数：`str("必填：空格分隔的关键词")`；
    - `cursor` 参数：`str("可选：上一页返回的 next_cursor")`。
  - 分支：
    - 先 `required(args, "query")`；
    - 调 `Workflow.List(ctx, c.token, work.ListFilter{Query: args.str("query"), Limit: findPage, Cursor: args.str("cursor")})`，`findPage = 50`；
    - 每行输出 `task_id`、`title`、`step`、`waiting`、`next_actor`、`updated_at`；
    - 有 `next` 时返回 `{tasks, next_cursor}`；
    - 无结果且无 `next` 时返回固定文案。
- [ ] **Step 4: 更新 `docs/mcp-adapter.md`**：在 `inbox` 行之后加一行：

```
| find_tasks | workflow.List（query，每页 50） | 按关键词在可读任务中查找：每个词都须出现在标题或目标中（不区分大小写），含已完成和已取消的任务；每行 task_id、title、step、waiting、next_actor、updated_at；分页同 inbox |
```

- [ ] **Step 5: 运行确认通过**：`go test ./plugins/api/mcp/ -v`，Expected: PASS。
- [ ] **Step 6: 全量验证**
  - Run: `sh scripts/check.sh all`，Expected: 测试、vet 通过，配置检查通过。
  - Run: `sh scripts/check.sh race`，Expected: PASS。
- [ ] **Step 7: 提交**

```bash
git add plugins/api/mcp/tools.go plugins/api/mcp/mcp_test.go docs/mcp-adapter.md
git commit -m "feat(mcp): find tasks by keywords"
```
