# 移除 cap/workflow：拆分映射与受影响清单

状态：已确认（2026-12-02，D1–D4 按推荐），两步均已在 `refactor/remove-cap-workflow` 实施，基于 `feat/task-search`（c0e13ae）。

## 动机

"workflow" 不是 Taskloom 能核实的事实，也不是可推导的状态，只是"推进任务的命令 + 任务读视图"的总称。`cap/workflow` 因此同时装着四类互不相干的契约（命令输入与接口、读模型、动作/原因码、commit kind），违背"每个接口表达一种内聚能力"和"每个事实只在一处权威描述"。拆分后，命令回到它写入的事实旁，唯一独立留存的契约是任务读视图，按其本名命名。

不变：HTTP/MCP 线上格式（JSON 字段名不含 Go 类型名）、命令语义、错误码字符串、SQL 表与迁移 ID、`config.yaml`（不引用 workflow 节点）。

## 拆分映射

### 命令输入与接口 → 各自写入的事实

| 现符号 | 去向 | 说明 |
| --- | --- | --- |
| `Assignment`、`Open` | `cap/execution` | 分配与认领写的是执行事实 |
| `ExecutionCommands` | `cap/execution.Commands` | 只有 api/workflow 消费；mcp 用局部窄接口 |
| `Submit`、`KindResult` | `cap/delivery` | 新增对 `cap/commit`（`commit.Link`）的引用，无环 |
| `Review` | `cap/acceptance.Decision` | `acceptance.Review` 已是验收读模型，命令输入改名 Decision；已内嵌 `acceptance.Verdict` |
| `ResultCommands` | 拆为 `delivery.Commands{Submit}` 与 `acceptance.Commands{Review}` | 实现仍是同一模块（同 Deps、同事务）；api/workflow 用局部接口组合两者，Deps 字段不变 |
| `Ask`、`Answer`、`CloseQuestion`、`KindQuestionClosed`、`QuestionCommands` | `cap/question`：`Ask`、`Answer`、`Close`、`KindClosed`、`Commands` | 去掉包名重复 |
| `Cancel`、`Restart`、`ControlCommands` | `cap/flow`（接口名 `flow.Commands`） | flow 是阶段/轮次唯一写入者 |
| `Ref` | `cap/flow.Ref`（D1） | 字段 TaskID、RoundID 即 flow 身份；ExecutionID/ResultID 可选 |

依赖方向检查：`flow→task→fault`；execution、delivery、question 新增 `→flow`（为 `Ref`）；delivery 新增 `→commit`。flow 不引用它们，无环。

### 读模型 → 新 `cap/taskview`

`View`、`Snapshot`、`Summary`、`ListFilter`、`MaxListLimit`、`MaxQueryWords`、`TimelinePage`、`ResultPage`、`ResultPageCharacters`、`Queries`、`PlanTask`、`OpenQuestion`、`Reason`、`Actor` 及 `Actor*`、`Action*` 全部移入 `cap/taskview`。

- 不并入 `cap/task`：`Snapshot` 依赖 flow/execution/delivery/acceptance/question，而 `cap/flow` 已引用 `cap/task`，会成环。
- `Actor`/`NextActor` 只由查询推导、只在视图中出现，留在 taskview，不进 flow.Position（Position 落库部分只存阶段与轮次）。
- `Action*` 是 `Snapshot.Blocked` 的键，属于视图。

### 原因码 → `cap/fault`

`Reason*` 与 `cap/fault` 已有内容重复：`ReasonBasisChanged`/`ReasonRoundChanged`/`ReasonTaskNotActive` 与 `fault.CodeBasisChanged`/`CodeRoundChanged`/`CodeTaskNotActive` 同值；其余码的说明文字也已在 `fault/messages.go`（注释写着"cap/workflow reasons"）。码与文字合到 `cap/fault` 一处：

| 现符号 | 去向 |
| --- | --- |
| `ReasonBasisChanged`、`ReasonRoundChanged`、`ReasonTaskNotActive` | 删除，改用已有 `fault.Code*` |
| `ReasonCredential`（→ `CodeCredentialRequired`）、`ReasonNotAssigned`、`ReasonExecutionInProgress`、`ReasonStepNotOpen`、`ReasonNotYourExecution`、`ReasonExecutionFenced`、`ReasonNotReviewer`、`ReasonChildrenPending` | `fault.CodeCredential` 等同名常量，字符串不变 |

D2 已定为并入 `cap/fault`。备选曾是把执行类码放 `cap/execution`、验收类放 `cap/acceptance`。选 `cap/fault` 的理由：码与说明已在那里，HTTP、MCP、Blocked 三处共读，拆到领域包反而造成码与文字分处。

## 插件与配置（第二步，可单独 PR）

`plugins/workflow` 注册的 kind 已是领域名：`commands/execution`、`commands/result`、`commands/question`、`commands/flow`、`query/workflow`。

| 项 | 建议 |
| --- | --- |
| 包 `plugins/workflow` | 拆为 `plugins/execution`、`plugins/result`、`plugins/question`、`plugins/control`、`plugins/taskview`；共享的包级窄接口函数按调用方就近放置 （D3：拆，在第二步） |
| kind `query/workflow` | 改名 `query/task`（或 `query/taskview`） |
| 节点 `workflow-query` | 改名 `task-query`；`base.yaml` 中 4 处引用（节点本身、workflow-api、task-api 的 `views`、mcp-api 的 `workflow`） |
| 节点/kind `workflow-api`、`api/workflow` | 改名为 `work-api`/`api/work`（D4）：路由管的是执行、交付、验收、提问、取消重开 |
| 迁移 ID `workflow/001`、`workflow/002` | **不改**：已应用迁移冻结，改 ID 会使旧库拒绝打开 |

节点/kind 改名影响部署方：`config.yaml` 若覆盖了这些节点 ID 会失效。当前仓库 `config.yaml` 未引用；`examples/skills/skills.config.yaml`、`examples/login/oauth.config.yaml` 的 `modules` 列表含 `workflow-api`，需同步。

## 受影响清单

### Go 代码（第一步，仅换 import/限定名）

| 文件 | 使用的符号 |
| --- | --- |
| `plugins/workflow/execution.go` | Assignment、Open、Ref、Reason*（Credential、NotAssigned、ExecutionInProgress、ExecutionFenced、BasisChanged、TaskNotActive） |
| `plugins/workflow/results.go` | Submit、Review、Ref、KindResult、Reason*（StepNotOpen、NotYourExecution、ExecutionFenced、BasisChanged、NotReviewer、TaskNotActive） |
| `plugins/workflow/questions.go` | Ask、Answer、CloseQuestion、KindQuestionClosed、Ref、ReasonRoundChanged、ReasonTaskNotActive |
| `plugins/workflow/control.go` | Cancel、Restart、Ref、ReasonRoundChanged |
| `plugins/workflow/service.go` | Ref |
| `plugins/workflow/query.go` | 全部读模型、Actor*、Action*、全部 Reason*、KindResult |
| `plugins/workflow/search.go` | MaxQueryWords |
| `plugins/workflow/*_test.go`（19 个） | 命令输入、View/Summary/ListFilter |
| `plugins/api/workflow/http.go` | 四组命令接口与输入、Ref、Queries |
| `plugins/api/task/http.go` | Queries、ListFilter |
| `plugins/api/mcp/mcp.go` | Assignment、Open、Submit、Ask、Answer、CloseQuestion、Ref、Queries（局部窄接口签名） |
| `plugins/api/mcp/tools.go` | 同上 + KindResult、KindQuestionClosed、ListFilter、View |
| `runtime/httpx/httpx.go` | Queries |
| `plugins/workspace/service_test.go`、`plugins/api/workspace/catalog_test.go` | View、Summary、ListFilter |
| `cap/fault/fault.go`、`cap/fault/messages.go` | 注释引用 cap/workflow；新增 Code 常量 |

### 文档

| 文件 | 改动 |
| --- | --- |
| `docs/api.md:11`、`docs/api.md:106` | "完整列表见 `cap/workflow`" → `cap/fault` |
| `docs/architecture.md:31,34,37` | 模块表与 Deps 说明中的 workflow-query、workflow-api（第二步改名时） |
| `docs/mcp-adapter.md:3` 及工具表 | `api/workflow`、`workflow.List/Read/ReadResult` → 新名 |
| `docs/development.md:66` | `plugins/workflow` → 拆后的包 |
| `docs/superpowers/*/2026-12-01-task-search*` | 历史设计记录，不改 |

### 配置（第二步）

`base.yaml`（第 17、123–124、190–196、206、240 行），`examples/skills/skills.config.yaml:11`，`examples/login/oauth.config.yaml:13`。

## 第二步实施结果

| 原位置 | 新位置 |
| --- | --- |
| `plugins/workflow/execution.go`（commands/execution） | `plugins/execution` |
| `plugins/workflow/results.go`（commands/result） | `plugins/result` |
| `plugins/workflow/questions.go`（commands/question） | `plugins/question` |
| `plugins/workflow/control.go`（commands/flow） | `plugins/control` |
| `plugins/workflow/query.go`、`search.go`（query/workflow） | `plugins/taskview`，kind 改为 `query/task` |
| `plugins/workflow/service.go` 中的 id/run/load/finish/fence | `runtime/taskcmd`（ID、Run、Load、Finish、Fence） |
| query.go 中的 agentCredential/ownExecution/submitBlock | `domain/claim`（Credential、Owns、SubmitBlock），提交命令与任务视图共用 |
| `plugins/workflow/*_test.go`（跨模块真实配置图场景） | `plugins/scenario`（仅测试） |
| `plugins/api/workflow`（api/workflow） | `plugins/api/work`（api/work） |
| 节点 `workflow-query`、`workflow-api` | `task-query`、`work-api`；work-api 与 mcp-api 的 Deps 字段 `workflow` 改为 `views`（与 task-api 一致） |

迁移 ID `workflow/001`、`workflow/002` 及 `plugins/storage/sql/workflow.go` 保持不变。覆盖了旧节点 ID 或 Deps 字段 `workflow` 的部署 config 需按新名修改。

## 实施顺序

1. 先合并 `feat/task-search`（它刚改了 `workflow.ListFilter`）。
2. **PR 1（契约）**：建 `cap/taskview`，移命令契约到各 cap，原因码并入 `cap/fault`，删除 `cap/workflow`；`plugins/workflow` 只换引用；同步 api.md、mcp-adapter.md、fault 注释。线上格式不变。
3. **PR 2（插件/配置，可选）**：按 D3/D4 拆包与改名，同步 base.yaml、examples、architecture.md、development.md。
4. 每步运行 `sh scripts/check.sh all` 与 `sh scripts/check.sh race`。

## 决定（2026-12-02）

- **D1** `Ref` 放 `cap/flow`。
- **D2** 原因码并入 `cap/fault`。
- **D3** 第二步拆 `plugins/workflow` 包。
- **D4** `workflow-api`/`api/workflow` 改名为 `work-api`/`api/work`。
