# MCP 接入

`api/mcp` 是随主服务启动的协议适配插件，在 `POST /v1/mcp` 提供 MCP（Streamable HTTP，只返回 JSON，不开 SSE 流），让 Claude Code、Codex、Cursor 等 Agent 只配 URL 和业务凭证即可接入。它与 `api/work` 一样只做协议转换：授权、版本、执行写资格和幂等全部由同一套命令按该 Agent 的业务凭证校验，不是 Agent 专用业务接口。插件无会话状态、不启动后台工作，由 HTTP owner 挂载。

## 接入

默认图已接入项目目录和结果命令。自定义 `mcp-api.deps.results` 需同时实现提交与验收。自行替换 MCP 节点的部署需将 `mcp-api.deps.projects` 连接至 `catalog` 的项目查询与保存能力（Projects、SaveProject）。宿主可装载[目标协作](../skills/taskloom-collaborate/SKILL.md)和[项目巡查](../skills/taskloom-patrol/SKILL.md)，定时执行由宿主安排。

Agent 的业务凭证由所属人在工作台「凭证与 Agent」自助签发，或由管理员签发（含 `taskloom-admin -mode enroll-agent`）；人也可以签发自己的个人凭证接入，以本人身份工作（人工执行不绑定凭证）。

### 本机一键接入

Taskloom 自带接入脚本，路径是 `GET /v1/connect.sh`，无需登录。服务端在返回脚本时，会把脚本里的默认地址设成下载它时用的 API 根地址：取请求的 Host，scheme 按 TLS 或 `X-Forwarded-Proto` 判断，与 `find_skills` 的 base_url 规则相同；部署在反向代理后时，代理须保留原始 Host 并设置 `X-Forwarded-Proto`。这样脚本和 `#/connect` 页面始终来自同一个服务、同一个版本。为了防止 Host 被用来注入 shell 代码，不是 URL 字符的 Host 会被拒绝，返回 400。

工作台「凭证与 Agent」页面的「本机一键接入」会按客户端给出一行命令，可以复制，也可以发给同事。在要接入的电脑上运行：

```sh
curl -fsSL 'https://taskloom.example.com/v1/connect.sh' | sh -s -- --target claude   # 或 codex、agentdock、env
```

整个流程分两步：

1. 脚本在 `127.0.0.1` 起一个一次性回调端口，然后打开工作台 `#/connect`。你登录后选择以谁的身份接入：名下已有的 Agent、新建 Agent，或本人（个人凭证）。页面用「凭证与 Agent」同一套接口签发凭证，规则也相同：签发会替换该身份原有的凭证，页面会提示旧实例将失效。签发后，页面以表单 POST 把 `state` 和凭证交给回调。
2. 脚本拿到凭证后先读 `GET /v1/me` 确认身份，再按 `--target` 写入对应位置：

| target | 写入位置 |
| --- | --- |
| `claude` | 经 stdin 执行 `claude mcp add-json --scope user` |
| `codex` | `$CODEX_HOME/config.toml` 的 `[mcp_servers.<name>]`，凭证放在 `http_headers` |
| `agentdock` | 经 stdin 执行 `agentdock setup --platform taskloom --app-secret-stdin`。只接受 Agent 凭证。新版支持在终端输入旧 Agent ID 确认切换，默认 Home 中已运行的服务会重启并核对新身份。浏览器回调只表示已收到凭证，请以终端结果为准。`--taskloom-owners` 默认是该 Agent 的所属人；`--` 之后的参数原样传给 `agentdock setup` |
| `env` | `~/.taskloom/<subject>.env`，格式与 `deploy/agent/issue-credential.sh` 相同 |

其他选项见 `sh -s -- --help`；用 `--api-url` 可以改用别的地址。

这项功能没有新增业务接口，安全上有以下约束：

- 页面只把凭证交给明文 http 回环地址（`127.0.0.1`、`localhost`、`[::1]`）上的 `/callback` 路径，并且必须带上脚本生成的随机 `state`。
- 链接不符合条件时，页面改为显示凭证。没有 python3、使用了 `--paste`，或在 SSH 远程环境下，也是这种方式：从页面复制凭证，粘贴到等待中的脚本里。脚本从 `/dev/tty` 读取粘贴内容，所以在 `curl | sh` 下也能用。
- 凭证不会出现在命令行参数、浏览器地址或脚本输出中。
- 用外部登录时，页面会记住登录前的地址，登录后回到 `#/connect`。

手动接入以 Claude Code 为例：

```sh
claude mcp add --transport http taskloom http://localhost:8899/v1/mcp \
  --header "Authorization: Bearer <Agent 业务凭证的 Secret>"
```

请求先经 HTTP 传输层对所有路由统一的检查：带 Origin 时必须等于 `http.config.origin`（防止网页跨站调用），无 Authorization 的写入须带 `X-Taskloom-Request`；Agent 用 Bearer 凭证调用。旧版（2025-11-25、2025-06-18、2025-03-26）的 `initialize` 返回 `Mcp-Session-Id`，只用于派生幂等键；缺失时按凭证派生。批量 JSON-RPC 不支持。

同时支持 [MCP 2026-07-28](https://modelcontextprotocol.io/specification/2026-07-28/basic/versioning)：无需 initialize，每个请求的 `params._meta` 必须包含 `io.modelcontextprotocol/protocolVersion: "2026-07-28"` 和 `io.modelcontextprotocol/clientCapabilities: {}`，可带 `io.modelcontextprotocol/clientInfo`（name/version）。HTTP 必带匹配的 `MCP-Protocol-Version`、`Mcp-Method`；tools/call 另带 `Mcp-Name`（工具名，支持规范的 Base64 sentinel 编码）。缺少元数据返回 HTTP 400/-32602，头部缺失或不匹配返回 400/-32020，未知版本返回 400/-32022（data.supported/requested）。

新版通过 `server/discover` 发现支持版本、tools 能力与使用说明，`tools/list`、`tools/call` 共用原有命令和鉴权。结果带 `resultType: "complete"` 与 `_meta` 的 serverInfo；discover/list 声明 60 秒私有缓存。未知方法（包括新版的 initialize/ping）返回 404/-32601。新版不签发或使用协议会话 ID。新版写操作可用 `Idempotency-Key` HTTP 请求头提供独立的业务幂等键：重试沿用同一键（RPC id 可改变），不同输入复用同一键返回冲突。未提供时，每次调用是独立写入，不按可复用的 RPC id 去重；客户端需要重试保证时须显式带键。只声明 tools，无 Tasks/Apps 等扩展。

## 工具

| 工具 | 对应命令 | 说明 |
| --- | --- | --- |
| inbox | taskview.List（mine，每页 50） | 等你处理的任务，每行带 step 与 waiting（如“验收未通过，等待重新提交”）；还有下一页时返回 `{tasks, next_cursor}`，用 cursor 续读；不含阻塞任务（Agent 只看到现在能做的事，阻塞任务用 read_task 查看，其中 `waiting_on_subtasks` 为 true） |
| list_projects | catalog.Projects | 当前空间的项目目录，返回 projects，含 project_id、name、description、owner、members 和 archived。目录可见不代表可读取所有任务 |
| cancel_task | flow.Commands.Cancel | 先核对 can.cancel_task。传 task_id、basis 和必填 reason，返回 status 和 commit_id。取消不可逆，原因写入时间线，见 [API](api.md)。 |
| wait | taskcommand.Wait | 先 read_task 读取 wait_version。传 task_id、wait_version、非空 tasks 和可选 reason 设置或替换条件。需要答复用 ask，直接子任务无需重复设置等待。依赖全部完成或任一取消后重新判断，成功后结束本轮。can_wait 表示可设置或修改，can_clear_wait 表示可解除。解除传 task_id、wait_version、clear=true。验收阶段的设置、修改和解除都须额外传当前 result_id。见[显式等待](api.md#显式等待) |
| create_project | catalog.SaveProject | 先匹配可归入的未归档项目，无合适项目时传 name 和可选 description 新建，返回 project_id。归属与权限见 [API](api.md#权限) |
| find_tasks | taskview.List（每页 50） | query、project_id、status、owner、assignee、parent_task_id、unassigned 至少传一项，组合时取交集，见 [GET /tasks](api.md)。翻页保留条件。摘要另含 project_id、owner、parent_task_id、assignee、status、needs_claim、waiting_on_subtasks。按关键词在可读任务中查找：每个词都须出现在标题或期望结果中（不区分大小写），含已完成和已取消的任务；每行 task_id、title、step、waiting、next_actor、updated_at；分页同 inbox |
| read_result | taskview.ReadResult | 传 task_id、result_id，按需完整读取正文；每页最多 2000 个 Unicode 字符（单页输出低于 8KB，宿主不必截断），返回 next_cursor 时原样作为 cursor 续读。旧结果同样可读，每页重新校验任务读权限；文件与 read_task 一样带文件名，另含链接 |
| read_task | taskview.Read（默认最新页，可按游标翻页）+ file.Queries.List | 你是谁（you）、期望结果（goal）、标准、验收方式（acceptance）、所属项目（project_id）、能否拆分（can.split）、标签名称（tags）、状态、等谁、can/blocked 原因、待答问题（for_you 标出问你的）、已在任务中的其他参与者（participants）、当前结果的稳定 `result_id`、最多 512 字符正文预览（`truncated` 标示未读完）、最近进展时间、可读的父任务与子任务、最近 20 条时间线（每条带 id、文件名与链接；result 只列 result_id，不重复正文）及 basis；每条带字符串 `sequence`。更早的记录存在时返回 `earlier_before`，作为 `before` 传入向前翻页；用 `after=<已读 sequence>` 读取其后最早的 20 条，`after="0"` 从头开始。返回 `next_after` 时继续作为 after 读取，直到不再返回；无新记录时 timeline 为空，当前快照及 basis 仍返回。before/after 互斥且游标必须是整数形式的字符串 |
| start_work | execution.Commands.Open | 认领执行 |
| post_message | taskcommand.Comment | 留言：进度、回复人的引导，可带 files（file_id 字符串数组）与 links（`{url, title}` 对象数组）；记录最近进展，不算交付 |
| list_people | directory.People | 空间内有效成员（subject、name、kind、能力说明 description），Agent 另含 owner_id，可按 ID 或昵称片段与 kind 过滤，按 subject 分页（next/after，每页 50）；供 ask 的 `to` 与 create_task 的 owner/assignee 选人 |
| ask | question.Commands.Ask | 提问或请求协助：默认问负责人，`to` 可填任一有效成员（不在任务中时自动加为参与者）；需要对方选择时建议带 `options` 与 `recommended`（规则见 [API](api.md)），对方可一键作答；未答前任务不能完成 |
| answer_question | question.Commands.Answer | 回答别人向自己提的问题（open_questions 中 for_you 为 true） |
| close_question | question.Commands.Close | 关闭自己提的、已不需要回答的问题（须写理由），关闭后不再阻止完成 |
| submit_result | delivery.Commands.Submit | 明确提交结果；result、files、links 至少一项。返回本次实际提交的 `result_id`（幂等重放固定；本功能上线前写入的回执重放时不含此字段）、当前 `status`、`step`、`waiting`、`waiting_on_subtasks`、`next_actor` 与 basis；免验收完成、待验收和仍有待处理事项分别说明 |
| review_result | acceptance.Commands.Review | 仅当前验收人（默认负责人，或本次受托的 Agent）可验收。核对交付后传 task_id、current_result.result_id 对应的 result_id 和 outcome（approved 通过，rejected 退回，退回必填 reason）。交付已更新时重新核对。返回本次决定及当前任务状态，验收通过后仍可能有待答问题。 |
| create_task | taskcommand.Create | 新建任务：title、goal 必填；顶层任务必须传 project_id，省略时子任务沿用父任务项目，归入项目会向项目成员共享任务；不带 parent_task_id 为顶层任务（负责人默认为你的所属人），带上则把你正在执行的该任务拆出子任务（须已 start_work，负责人默认为该任务负责人）；可带 criteria、owner（有效成员，人或 Agent）、acceptance（manual/none，默认 none）、assignee（同事务分配的处理人，可分配范围由部署配置决定；分配给 Agent 后仍须认领）、tags（标签名称数组，不区分大小写解析为标签 ID；未知名称提示用 list_tags，已归档或超过上限由创建命令拒绝）；自己不是负责人时成为参与者，子任务不使自己的执行失效，见[任务拆分](core-contracts.md#任务拆分) |
| list_tags | catalog.Tags | 空间中未归档的标签（name、description），总含内置的「目标」（带上它表示该任务是目标）；没有其他标签时提示可用 ask 请管理员导入推荐标签；供 create_task 的 tags 选择；标签只能在创建时选，创建后由负责人或管理员修改，规则见[层级与标签](core-contracts.md#层级与标签) |
| assign_task | taskcommand.AssignInitial | task_id 和 to 必填，仅首次分配，遵循[分配规则](task-flow.md#分配认领与转交) |
| reassign | execution.Commands.Assign | 改派给他人（to）：调用者须是当前处理人或当前这次分配的派送人，规则见[分配、认领与转交](task-flow.md#分配认领与转交)；原执行立即失效 |
| upload_file | file.Commands.Upload | 上传 text 或 content_base64（MCP 请求上限 1MiB，约 700KB 内容），返回 file_id；只上传不进入时间线，更大的文件用 HTTP `POST /v1/tasks/{id}/files` |
| read_file | file.Queries.Open | 读取文件：UTF-8 文本直接返回，其他 base64；超过 512KB 只返回元数据与下载路径 |

### Skill 工具

只在装配了 skill 模块组、且覆盖示例把 `mcp-api.deps.skills` 接到 `skill-query` 时出现在 tools/list，instructions 同时追加使用说明；未装配时调用返回未知工具。

| 工具 | 对应能力 | 说明 |
| --- | --- | --- |
| find_skills | skills.Queries.Search（只取 approved，关闭审核时未审核即视为 approved，每页 50）+ skills.Links.Grant | 返回 `base_url`（按本次请求到达的地址推导：scheme 取 TLS 或 `X-Forwarded-Proto`，加 Host 与 API 前缀）、`expires_at` 与 `skills`：每项 name、version、description、sha256、size、url（签名路径，拼在 base_url 之后），规则见[签名下载](skills.md#签名下载)。query 为空按名字浏览，一个字用 name，否则用 bm25（部署未启用时用 lexical）；next_cursor/cursor 翻页。可见性照常：私有 skill 只列给拥有者与协作者 |
| read_skill_file | skills.Queries.Resolve + Open | 按名字读当前版本（须为 approved）包内的一个文本文件，path 默认 `SKILL.md` 并列出包内文件（最多 200 个）；path 只接受包内相对路径；超过 512KB 或非 UTF-8 只返回元数据，提示改用下载地址。供没有 shell 或网络的 Agent 使用 |

read_task 的 can 按当前身份、执行和任务事实给出 split、cancel_task、start_work、submit_result、review_result、assign_task、reassign、post_message、upload_file、ask、answer_question、close_question。回答和关闭表示至少有一个适用问题。assignment_scope 为 any（任一有效成员）、self（仅自己）或空（不可首次分配）。命令写入时重新校验。

## 约束

- **参数类型**：工具参数按 JSON Schema 声明的类型传：文本为字符串，`files`、`links` 为数组；类型不符直接报错，不做字符串解析。
- **错误**：工具错误以 `[code]` 开头（与 HTTP 错误的 `Code` 同一套），随后是说明、出错字段和下一步建议，模型可按 code 决定是否 read_task 后重试。

- **basis**：需要 basis 的写操作须原样带回 read_task 返回的不透明 basis（任务、执行 ID）。review_result 用 result_id 锁定交付版本；不会替模型取最新版本写入，过期视图得到冲突和“先 read_task”的提示。
- **幂等**：旧版幂等键由会话、JSON-RPC 请求 id、工具与参数派生：客户端原样重发同一请求不会重复写入；新的调用即使正文相同（如重复的进度汇报）也是新写入。缺少会话时按凭证派生，客户端重启后请求 id 从头计数，正文也相同的调用会被当作重发。
- **进展而非保活**：执行没有租约或超时。认领、本人留言、提问、提交结果都会更新执行的最近进展时间，负责人据此判断是否介入；instructions 提示模型长时间工作时每 10～15 分钟汇报一次。Agent 重启后用同一业务凭证（同实例）read_task 即可继续原执行，不新建执行。沉默或断线不改变执行。
- **推送**：不订阅变化流；模型通过 inbox/read_task 按需读取，人的留言与回答在下次读取时可见。实时 steer 仍归 Agent 层。

验证见 `plugins/api/mcp/mcp_test.go` 和 `plugins/api/mcp/review_test.go`：以真实默认配置图和 HTTP 路由运行，覆盖初始化与会话、成员目录、认领、损坏/过期 basis、留言幂等与进展记录、提问与回答、Agent 回答被问的问题、提交、文件上传/交付/读取，以及通知、未知方法、批量、坏凭证和外部 Origin。

## 示例：AgentKit 常驻执行 Agent

常驻执行 Agent 由 AgentKit 提供（v0.4.49 起，含截断输出续读工具 `read_tool_output`）：平台插件 `platform/taskloom`（AgentKit 仓库 `runtime/platform/taskloom`）与 preset `presets/taskloom.yaml`，用 AgentKit 自带的 `cmd/agent` 运行，本仓库不再包含 Agent 代码。Agent 所属人还可以在「我的 Agent」中编辑[角色 Prompt](api.md)，支持此功能的 Taskloom 平台会将它放在每个任务的首条派发消息中，ACP 无需额外配置。该 preset 只开放 Taskloom MCP 工具与 todo/finish，没有 shell、文件或网络工具，所有写入仍由 Taskloom 鉴权；提示词与模型在 preset 中，可用自己的 overlay 覆盖。

`platform/taskloom` 是 Agent 层的适配，不是 Taskloom 服务端插件，也不新增 Taskloom 接口：它用该 Agent 自己的业务凭证只读 `GET /v1/me`、`/v1/changes`、`/v1/tasks?mine=true` 与 `/v1/tasks/{id}`，决定何时唤醒或 steer 会话；唤醒、退避与重启行为以 AgentKit 文档为准。这几个接口的字段与语义、以及 MCP 工具名（preset 提示词引用 `read_task`、`finish` 等）是跨仓库契约，变更时须同步 AgentKit。取消后的 stop 动作要求运行时停止本轮，原执行写入被拒，外部工具仍可能运行。

```sh
# 1. 为 Agent 签发业务凭证（一张凭证即一个运行实例，30 天；重跑会作废旧凭证），不打印；
#    写入 git 忽略的 deploy/agent/taskloom.env 与 deploy/agent/mcp.json
#    Taskloom 不在本机 8899 端口时先设 TASKLOOM_API_URL=http://<host>:<port>/v1
sh deploy/agent/issue-credential.sh
# 2. 把 mcp.json 中的 taskloom 条目放进 ~/.agentkit/mcp.json（已有该文件时合并 mcpServers，不要覆盖）
# 3. 在 AgentKit 仓库（v0.4.49 起）运行；模型 Key 按 preset 说明设置（默认 DEEPSEEK_API_KEY）
set -a; . /path/to/taskloom/deploy/agent/taskloom.env; set +a
go run ./cmd/agent -config presets/taskloom.yaml
```

适配插件只从 `TASKLOOM_AUTHORIZATION`（可由 `authorizationEnv` 改名）读取凭证，不进配置；API 根取 `TASKLOOM_API_URL`，默认 `http://127.0.0.1:8899/v1`。
