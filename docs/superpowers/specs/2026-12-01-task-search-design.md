# 任务关键词搜索设计

日期：2026-12-01　状态：待确认

## 意图

用户于 2026-12-01 提出：Agent 要能快速查找任务。现在经 MCP 只有两种找法：`inbox` 只列等自己处理的任务；`read_task` 要先知道任务 ID。HTTP `GET /tasks` 也没有关键词参数（[API](../../api.md)）。本设计让调用者用几个词，在自己可读的任务里按标题和目标查找。

参考 NEX V2 的卡片搜索（`newnexv2/nex/internal/workitem/read.go` 的 `cardSearch`，`docs/adr/0146-buddy-cards-mine.md`）：

- 按空格拆词，词之间 AND，每个词做不区分大小写的子串匹配；
- 不排序，不做语义检索；
- 不按状态过滤；
- 结果只返回摘要，内容要另行读取；
- 搜索只是在可见性过滤上多加的一个条件。

其中搜索评论这一点本设计不采用。

## 目标 / 非目标 / 反目标

- 目标：
  - 一次调用按关键词找到可读任务，返回任务 ID 等摘要，之后用 `read_task` 读取；
  - Agent（MCP）和 HTTP 客户端用同一条业务路径。
- 非目标（用户于 2026-12-01 确定只搜标题和目标）：
  - 搜索验收标准、时间线留言、结果正文和文件；
  - 模糊/拼写容错、语义检索、相关度排序；
  - 工作台搜索框（HTTP 参数已可用，界面另议）；
  - 按状态、标签或项目筛选。
- 反目标：
  - 搜索结果包含调用者不可读的任务，或因命中与否暴露不可读任务的标题或目标；
  - 为搜索复制任务字段或新增存储结构（索引列、搜索表）。

## 约束

- 任务在 SQL 里整块存为 JSON（`plugins/storage/sql/tasks.go` 的 `taskRow.Data`），标题、目标没有单独的列。
- `workflow.Query.List`（`plugins/workflow/query.go`）逐条读出租户下的任务，再做 `task.read` 检查和推导；分页时游标是最后检查过的任务 ID，与它是否显示无关。
- 新增公共参数须说明必要性、兼容性和受影响的消费者（AGENTS.md）。

## 方案

| 方案 | 做法 | 取舍 |
|---|---|---|
| **A 在 List 的逐条循环中匹配**（用户已选） | `ListFilter` 加 `Query`；对已解码任务的标题、目标做匹配，不命中的在权限检查和推导前跳过 | 不改表结构和存储接口，权限与分页沿用现有逻辑；每次搜索扫描并解码全租户任务，但最坏情况与现在不带搜索的列表相同 |
| B 在 SQL 里匹配 | tasks 表加标题、目标冗余列，迁移并回填，`LIKE` 下推到 SQL | 数据量大时更快，但同一事实存两份，每个写路径都要同步；中文短词用不上 trigram 索引，收益打折扣。出现实际性能问题时再评估 |
| C 匹配放进存储层 | `ListTasksAfter` 接收匹配条件 | 性能与 A 相同，但把业务规则放进存储层，还要改 `cap/task` 接口 |

## 设计

### 匹配规则

- 对搜索串按空白拆词（`strings.Fields`）。
  - 拆完为空：视为不过滤。
  - 超过 8 个词：返回 `400 invalid q`（作者决定：明确拒绝而不是静默截断，与 NEX 不同）。
- 每个词转小写后，必须是任务标题或目标（同样转小写）的子串；所有词都要命中，词与词之间是 AND，每个词可以命中不同字段。
- 在 Go 内存中比较，不涉及 `LIKE` 转义，`%`、`_` 按普通字符匹配。
- 匹配函数放在 `plugins/workflow` 内部，不导出（作者决定：只有 List 使用，不进 `cap`/`domain`）。

### 列表（`workflow.List`）

- `cap/workflow.ListFilter` 增加 `Query string`。
- 在 `List` 的 `add` 中，先做匹配，不命中直接返回，然后才做 `task.read` 检查和 `ReadFacts`。
  - 跳过不可读任务的结果与现在相同；
  - 先匹配只是省掉不命中任务的检查和推导，不改变哪些任务可见。
- `Query` 可与 `Mine`、`IDs`、`Limit/Cursor` 任意组合，各条件同时生效；顺序和分页规则不变（按任务 ID）。
- 带 `limit` 时，若命中很少，一次请求可能扫完全租户，与 `mine=true` 现状相同，不另设上限。

### HTTP

- `GET /tasks` 增加 `?q=`，原样放进 `ListFilter.Query`。
- 响应格式不变。不带 `q` 时行为不变，旧客户端不受影响。

### MCP `find_tasks`

- 新工具 `find_tasks`，走 `workflow.List`（`Query`，`Limit` 每页 50，`Cursor`）。
  - 参数：`query`（必填，非空）、`cursor`（可选）。
  - 说明（拟）：“按关键词在你可读的任务中查找：空格分隔的每个词都要出现在标题或目标中（不区分大小写）；包括已完成和已取消的任务。只返回摘要，用 read_task 读详情。返回 next_cursor 时，把它作为 cursor 取下一页。”
- 每条结果：`task_id`、`title`、`step`（`Position.State`）、`waiting`、`next_actor`、`updated_at`。
  - 不返回目标全文，避免长文本占满上下文；需要时用 `read_task`（作者决定）。
- 分页输出沿用 `inbox` 的格式：有下一页时返回 `{tasks, next_cursor}`；无结果时返回“没有找到标题或目标包含这些词的任务。”
  - 注意：一页可能少于 50 条但仍有 `next_cursor`，因为游标是最后检查过的任务。
- 不修改 `inbox`。

### 文档

- `docs/api.md` 的 `GET /tasks` 一行：补 `?q=` 的规则。
- `docs/mcp-adapter.md` 的工具表：加 `find_tasks` 一行。

## 兼容性与影响

- 只增加可选参数和一个 MCP 工具，没有删除或改变已有字段的含义。
- 受影响的消费者：
  - MCP 接入的 Agent：多一个工具；
  - AgentKit `platform/taskloom`：只读 `/tasks?mine=true` 等现有接口，不受影响；
  - 工作台：不变。
- 不涉及存储迁移。

## 验证

- workflow 测试：
  - 多词 AND，词可分别命中标题和目标；
  - 不区分大小写，含中文；
  - 不命中的任务、不可读的任务都不出现；
  - 与 `mine`、`limit/cursor` 组合时，分页能完整取回全部命中；
  - 超过 8 个词返回输入错误。
- HTTP 测试：`?q=` 透传；不带 `q` 时行为不变。
- MCP 测试：
  - `find_tasks` 缺 `query` 报错；
  - 能找到可读任务，找不到不可读任务；
  - 分页返回 `next_cursor`。
- 运行 `sh scripts/check.sh all` 和 `sh scripts/check.sh race`。

## 留给实现者

- 匹配函数的命名和测试组织。
- `find_tasks` 在工具表中的位置。
