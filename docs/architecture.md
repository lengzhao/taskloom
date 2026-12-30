# Taskloom 架构

Taskloom 是人与 Agent 协作的任务系统，采用模块化单体：公共能力接口放 `cap/*`，实现放 `plugins/*`，经 typed Deps 与两层配置组合，由 PluginKit 注册和构建；所有写入共享一个 SQL 事务边界。本文描述当前实现；业务不变量见[核心契约](core-contracts.md)，流转见[任务流程](task-flow.md)，接口见 [API 与权限](api.md)。实际装配以 [base.yaml](../base.yaml)、接口以 `cap/*` 代码为准。

## 只存能核实的事实

| 事实 | 保存什么 | 不保存什么 |
| --- | --- | --- |
| Task | 标题、期望结果（Goal）、标准、负责人、项目归属及固定父任务 ID | 聊天上下文、模型运行 |
| Commit | 不可变正文、作者及代理归属、类型、引用、文件 ID 与外部链接、提交序号 | 可变状态、通用动作、文件字节、链接页面快照 |
| File | 任务上的不可变文件版本：名称、媒体类型、大小、SHA-256、上传者；字节在 blob 存储 | 上传状态（登记即已保存）、孤立字节清理记录、文件夹或可变版本链 |
| 领域记录 | 分配、执行（写资格、凭证、进展时间）、交付登记、问题、成员、参与关系、固定父子关系 | 正文副本、由自然语言猜测的决定 |
| 流程位置 | 阶段、创建时固定的验收方式 | 当前步骤与等待原因（每次推导） |

正文只存于 commit，结构化记录只引用 CommitID；验收结论本身就是一条 commit。没有 Conversation/Message 层，也不从日志重放构建数据库。Taskloom 观察不到外部进程，因此不记录"在线""已停止"等无法核实的状态。

## 模块装配

| 节点（use） | 职责 | Deps |
| --- | --- | --- |
| server、http（transport/http） | 资源/组件生命周期；路由挂载与 API 模块启停 | 2、1 |
| sql（storage/sql） | GORM 连接、迁移与全部仓储，不含业务判断 | 0 |
| blobs（storage/fs 或 storage/s3） | 文件字节存储（cap/blob）：默认本地目录；S3 兼容存储以[覆盖示例](../examples/storage/s3.config.yaml)整节点替换 | 0 |
| identity（identity/local）、access（access/default） | 凭证认证；按成员角色/负责人/参与/项目成员关系授权，另以 `tenant.member`、`tenant.admin` 两个租户角色供任务领域外的模块使用，不含 skill 规则 | 1、3 |
| command-runtime（commands/runtime） | 命令事务、幂等回执、审计 | 5 |
| flow（task/flow） | 阶段唯一写入者，步骤由事实推导（含直接子任务） | 8 |
| task-commands（commands/task） | 任务命令：创建（含原子建为子任务、执行中的 Agent 拆分本任务）/评论/参与者/标签 | 13 |
| directory（query/directory） | 只读：当前会话主体（`/me`）、有效成员目录、管理员成员列表 | 4 |
| reminder-events（notify/reminder-events） | 在命令事务内按事件维护提醒时钟，读取时批量标记过期提醒 | 2 |
| reminder（notify/reminder） | 扫描到期时钟并按任务当前资格写入提醒事件 | 4 |
| changes（query/changes） | 只读：变化补拉，按游标读事件并逐条重新鉴权 | 5 |
| execution-commands、result-commands、question-commands、flow-commands | 分配与认领；提交与验收；提问与回答；取消 | 9、9、9、5 |
| ownership-commands（commands/ownership） | 更换负责人：同事务改负责人、原负责人留为参与者、写 `task.owner` commit、按新验收人重推导完成并发事件 | 8 |
| task-query（query/task） | 只读任务视图（任务、快照、可读父/子任务、可用操作原因、时间线分页）与任务列表（含"我的工作"过滤），均读取时推导 | 10 |
| security（commands/security）、catalog（catalog/projects） | 身份/成员/凭证/密码管理；空间与项目 | 9、6 |
| files（commands/file） | 文件上传、列出与读取，规则见[文件与链接](core-contracts.md#文件与链接) | 6 |
| workspace-api、task-api、work-api、file-api、mcp-api、audit-api、health | HTTP 与 MCP 协议适配：workspace-api 管会话、空间、项目与标签表、成员目录、变化流和 `/admin`；task-api 管任务本身（列表、视图、创建、时间线、参与者、项目、标签、负责人）；work-api 管执行、交付、验收、提问与取消；任务写入一律回答任务视图；错误统一为 `{Code, Message, Field}`；Origin/CSRF 由 http 对所有路由统一检查 | 5、3、5、1、8、4、0 |
| identity（identity/vouched，仅[覆盖示例](../examples/notify/lark.config.yaml)） | 包装 identity/local，并提供 `Voucher`：为可信集成已核实的成员签发仅在进程内存、60 秒有效的临时令牌；见[身份、凭证与审计](#身份凭证与审计) | 2 |
| notify-lark（notify/lark，仅同一覆盖示例） | 飞书通知：后台组件跟随变化事件推送卡片、卡片失效后改为静态，可选按项目建话题群、按任务开话题并镜像时间线，可选把话题回复写成留言或回答；卡片回调与收到的消息由 HTTP 模块（`POST /v1/integrations/lark/callback`）或组件自己持有的飞书长连接接收，点击与回复的渠道无关规则在 `runtime/chat` 包（不是插件）；规则见[飞书通知](configuration.md#飞书通知) | 19 |
| skills、skill-review、skill-query、skills-api、embedder（可选；均仅[覆盖示例](../examples/skills/skills.config.yaml)） | skill 发布与管理、独立审核、检索与交付判定、HTTP 适配、OpenAI 兼容 embedding；规则见 [Skill 交付控制面](skills.md) | 7（embedder 可选）、4、6（embedder 可选）、3、0 |

notify-lark 的 19 项依赖中，TaskCreator、ProjectList、AgentProfiles、AgentDirectory 服务于私聊入口，Waits 和 Viewer 用于解除等待及校验群操作资格。其余 13 项包括events（读变化事件）、vouch（Voucher）、members（飞书成员，以及经 `AgentLister` 取其名下 Agent，与权限判断同一定义）、tasks（task.Reader 加 AssignedBy：事件只带任务 ID，须先知道负责人才能以其身份读取；分配不写 commit，判断是否本人分给自己要看分配人；再加 `Inviter`：参与者是谁显式加入的，只有这种加入才通知）、queries（后台通知在同一只读事务中解析当前任务负责人（人或 Agent）并校验 task.read，不签发代理凭证；个人操作仍以该成员身份读任务视图，按其 `ForMe` 判断是否在等，每人每任务一次；首次基线读其整个任务列表，把在等的和已参与的都记为已知；非任务的 access.changed 读其工作列表）、store（cap/notify 去重与游标）、executions、reviews、questions（分配、验收、回答三个命令）、projects、commits 与 files（仅 `topics` 用：读项目名称与成员以同步话题群，读时间线以回复进话题，读 commit 所附文件的名称列在回复里；都是读取已有事实，没有新增写入）、comments（仅 `replies` 用：把话题回复写成留言，与三个按钮命令同性质）。同一集成的推送和卡片回调共用飞书配置与收件人核对，拆开会把同一事实分到两处；话题群、话题与处理卡片共用同一游标、飞书客户端和回调，拆成两个插件会让两个游标跟随同一变化流、回调也要分流（见[话题群设计](superpowers/specs/2026-12-11-lark-project-topics-design.md#9-插件依赖)）；收到的消息与卡片回调来自同一飞书应用的同一条长连接，飞书把一个应用的事件分摊到它的多条连接，拆成两个插件各自只能收到一部分，镜像与回复还共用防回环锁（见[回复设计](superpowers/specs/2026-12-13-chat-replies-design.md#9-插件依赖)）；每项仍是独立窄接口，保留。

超过 5 个 Deps 的模块按命令事务、只读聚合或集成生命周期分别审查。task-query 保留 10 项只读依赖，其中 initial 只暴露创建者首次分配范围，保证视图与命令共用同一策略且不取得写能力。task-commands 的 13 项依赖用于身份、授权、成员、项目、执行资格验证，以及同事务内的任务、分配、参与关系、动态、流程、事件和命令回执。执行模块负责认领和分配，flow 检查拆分与提交资格，任务存储一次写入固定父任务 ID，无独立关系写命令。显式等待沿用上述事务边界。任务命令校验等待关系和版本，执行改派、结果提交仅取得清除能力，flow 在终态事务内分页查询等待方，批量判定依赖、解除等待并逐任务写事件。flow 保留八项依赖，等待存储和事件写入分别注入，确保自动解除与普通命令共用提醒计时规则，阶段与解除事件原子提交。Lark 可选注入 waits，只通过同一命令校验操作者和卡片版本。

命令模块不依赖查询模块：各模块持有自己声明的 Deps，共享步骤是只接收窄接口的包级函数，不存在跨模块共用的依赖并集。执行、交付与验收、提问、取消四个命令模块共用的命令生命周期、读取任务与位置、推导完成并发事件在 `runtime/taskcmd`；谁持有执行、能否经它提交的规则在 `domain/claim`，提交命令与任务视图的 `Blocked` 共用，避免标志与冲突不一致。执行记录只由 execution-commands 写入，与 flow 是阶段唯一写入者同理：其他命令在自己的事务内经窄接口改动执行，取消经 `Fencer` 失效写资格，提交结果经 `Pinner` 固定所指的执行并记录进展，留言与提问经 `Progress`，创建时经 `Assigner` 分配，拆分时经 `Executor` 校验当前实例并记录进展。问题记录同理只由提问模块写入：验收通过或负责人本人提交结果经 `question.Closer` 在同一事务关闭问负责人本人的问题，因此 result-commands 有 8 项依赖：多出的 question.Closer 只为让完成与关闭负责人本人的问题同在一个事务，问题记录仍只由提问模块写入。

流程插件仍由一个实例提供。命令按需组合 `cap/flow` 接口，只有取消命令依赖 `Lifecycle`。自定义流程实现用于 `query/task` 与结果命令时须实现 `ReadFacts`（返回 `cap/flowfacts.Snapshot`），旧配置应移除 `task-query.deps` 中的 `results`、`reviews`、`questions`。查询与命令复用 `domain/claim` 和 `domain/acceptance` 的资格判断，命令在事务内重新校验。

插件之间只经 Deps 注入接口，不 import 其他插件实现；只读消费者不获得写接口；无消费者不预建能力。

## 命令生命周期

每个写命令由 `runtime/command` 包装，在一个 SQL 事务内依次：

1. 更新协调行取得全局写锁（全库写入串行化，吞吐上限待有容量目标时评估）。
2. 认证凭证，检查当前成员/任务关系授权。
3. 查幂等回执：命名空间为租户 + 实际主体 + 操作 + 键，载荷为强类型输入的摘要；同键同载荷返回原结果，不同载荷冲突；重放前仍重新鉴权。回执只存命令固定的引用（任务与流程命令为各自的 `Ref`，项目为 ID，空间无需引用），不存快照、任务详情这类可推导事实；API 在命令后按调用者重读当前事实。
4. 执行领域回调：检查客户端固定的对象/版本，写领域事实与 commit，写一条事件（`task.changed` 或 `access.changed`）。
5. 写成功审计与回执，提交。

任一步失败整体回滚，嵌套失败标记 rollback-only；认证成功后的拒绝在回滚后另开短事务写审计。在全局写锁之下，仓储写入是普通更新，不做仓储级比较交换；若将来改为按任务加锁，再按需引入条件更新。事务内不调用 Agent、S3 或远端身份。

事件序号在持锁事务内分配，因此即为提交顺序；变化补拉按序号读取并逐条重新鉴权，详见 [API](api.md#变化补拉)。

只读用例（任务视图与列表、文件列表与下载前检查、空间/项目/成员目录、变化补拉、审计、skill 检索）经 `unitofwork.Viewer` 在只读快照事务中执行，不取全局写锁：命令按序号串行提交，快照总是看到事件序列的一个前缀。视图内任何写入或嵌套命令都被拒绝；在命令事务内调用时加入该事务。读写都可能发生的模块仍用 `unitofwork.Manager`。

## 存储与迁移

GORM v1.31.1，SQLite/MySQL/PostgreSQL 驱动 v1.6.0（SQLite 驱动需 CGO）。默认 `driver: sqlite`、`dsn: taskloom.db`，生产在 config.yaml 覆盖 driver 与原生 DSN；SQLite 使用 immediate 事务、外键检查和 5 秒 busy timeout，默认 WAL 日志模式（DSN 可自选 `_journal_mode`）。写入用单连接；只读快照用独立连接池（8 个连接，SQLite 为 deferred 事务，MySQL/PostgreSQL 为只读可重复读事务；内存 SQLite 与写入共用连接）。MySQL/PostgreSQL 已编入但未连接真实服务验证。

过期的变化事件与幂等回执由 sql 资源自有的清理循环删除（Open 启动、Close 先停止并等待），保留期见[两层配置](configuration.md)；已清理的最高事件序号记为下限，补拉游标低于它时要求重同步。

迁移按模块 ID 顺序登记校验和；已应用的未知迁移或校验和不一致时拒绝打开数据库，不做自动破坏性升级。已应用迁移的模型保持冻结；表结构变化以新迁移 ID 追加：新模型用同表名的新类型（如 `receiptRecord`、`assignmentRecord`），只加列或索引，必要的数据回填写在该迁移里并由其定义名覆盖校验和（如 `command/002` 为旧回执补 created_at，`workflow/002` 为分配加派送人）。

`task/002` 建立收件箱索引，候选任务逐条鉴权。`task/003` 将 ParentID 固定在任务行并建立租户内索引。原有迁移模型保持冻结。含旧任务的库无法安全合并历史轮次和交付，启动时拒绝自动转换，请保留旧库并使用独立新库验证。

## 日志

使用标准库 `log/slog` 默认 logger：`cmd/taskloom` 在启动时设定唯一的输出（stderr 文本，`-log-level` 默认 info）。这是“不用全局状态”的唯一例外，理由是日志只是诊断出口：不参与业务判断、没有读取方，也不改变模块行为；为它给每个插件增加 Deps 字段只会扩大依赖面。业务能力仍一律经 Deps 注入。HTTP 每个请求一行（操作、方法、路径、状态、耗时，不记凭证、正文或查询串；成功的 GET 为 debug，写入与 4xx 为 info，5xx 为 error）；存储把未知数据库错误的原因写入日志，对外仍只返回 `unavailable`；补偿删除失败与清理失败记 warn。

## 身份、凭证与审计

- 人和 Agent 是稳定主体；个人 Agent 可读取有效所属人的任务业务内容，所属人可代其跟进和接手；[公共 Agent](api.md#公共-agent) 无所属人，见[权限](api.md#权限)。主体可有昵称，仅用于显示，规则见[会话、身份与管理](api.md#会话身份与管理)。
- 人和 Agent 都可持有签发凭证（`Authorization: Bearer`，工作台和本机一键接入默认 365 天，最长 365 天），调用同一套 API 与 MCP；人另外可以用密码登录。凭证是 256 位随机秘密，库中只存 SHA-256 摘要、有效期与撤销状态，每次请求查询当前状态。认证结果带上所用凭证 ID：一张 Agent 凭证即一个运行实例，执行绑定认领时的凭证；人不是实例，人的凭证只用于认证与审计，人工执行不绑定凭证。
- **一主体一张签发凭证**：每个主体（人或 Agent）同一时刻最多一张有效的签发凭证；任何签发路径（管理员、Agent 所属人、本人为自己、离线 `enroll-agent`）都在保存新凭证的同一事务里作废该主体原有的签发凭证，登录会话不受影响（会话与签发凭证分别由改密码、登出管理）。同 `Idempotency-Key` 的重放不再作废、也不返回明文。这里的签发凭证指独立长期 Key。重新签发后持有旧长期 Key 的执行端下一次请求即被拒绝（401），而不只是在下次认领时被隔离（执行隔离见[核心契约](core-contracts.md)）；人在用自己的签发凭证调用时重签个人凭证，这次调用所用的凭证随即被作废，需用登录会话重试。本规则上线前已存在的凭证不做迁移，仍然有效，直到该主体下一次签发才被替换。人本人签发或作废个人凭证见 [`/account/credential`](api.md#会话身份与管理)。
- 动态 Agent 会话与长期 Key 并存，单次最长一小时，不超过来源个人凭证的有效期。只保存摘要及来源凭证 ID，认证时检查来源仍有效、所属关系和双方成员状态。更换个人 Key 会立即使旧会话失效。续租沿用同一凭证 ID，不授予个人权限。重新申请产生新的执行实例，不能用来接管旧实例的写资格，也不能据此认定旧工具已停止。申请与续租均复用命令事务、鉴权、审计与幂等回执，不在回执中存明文。
- 人用用户名和密码登录（PBKDF2-SHA256，600000 次，随机盐），登录得到会话凭证（时长见 [API](api.md#通用约定)），HttpOnly、SameSite Cookie 直接持有它，登出即吊销；浏览器不能用签发凭证换会话（外部登录见下文），管理员初始密码由 `taskloom-admin` 设置；按来源 IP 每分钟限 20 次尝试。修改或重置密码撤销该人全部登录会话，已签发凭证保持有效（凭证记录是否为登录会话；升级前的旧会话按签发凭证对待，一小时内自然过期）；怀疑泄露时撤销具体凭证，或用离线恢复一次撤销该人全部凭证与会话。
- 首个管理员初始化、离线恢复和 Agent 登记只能用本地 `taskloom-admin` CLI，记录操作者与原因；没有匿名初始化 API。人有密码、Agent 没有，由命令层保证；初始化与恢复只设置密码，不签发凭证。
- 已核实主体：`identity/vouched` 让可信集成（飞书通知）为已核实的人类成员换取只存在于进程内存的 60 秒令牌，用完即释放；令牌不入库、不是凭证、重启失效。认证出的主体带 `via`（来源名），命令审计把它写进原因字段（`via:lark`）；成员资格、权限、依据与幂等仍照常由 access 与命令判断，通知模块没有授权旁路。
- 每个命令（成功与被拒绝）写审计；只有有效人类管理员可查询（`GET /v1/admin/audit`）。

### 外部登录

- 部署可配置 OAuth 2.0 登录来源（`identity/oauth`，配置见[外部登录配置](configuration.md#外部登录)）。浏览器经授权码 + PKCE 到来源授权，回调后**事务外**换 token、读用户信息，按配置的字段映射取外部 ID 和姓名，并要求 `require` 中的事实全部相等（如飞书企业 `tenant_key`、Google 域名）。外部 token 只在这次请求的内存里，不落库。
- 外部身份的 Subject 是确定性派生的 `<来源 id>:<外部 ID>`（如 `lark:6f1a2b3c`），因此没有“外部账号 → 主体”绑定表，也不存来源字段。密码账号的 ID 不能含 `:`：建号、初始化和管理员设置密码都拒绝含 `:` 的主体，外部身份因此从不持有密码，只能经来源实时核实后登录。
- 首次登录在一个事务内开通为有效普通成员（外部姓名作为初始昵称，之后不覆盖）、签发会话并写审计和 `access.changed`；已停用的成员或同 ID 的 Agent 被拒，不会自动重新启用。不同步通讯录：离职者无法再通过来源核实，已签发的会话最多一小时后失效，成员资格需管理员手动停用。
- 离线恢复外部身份时只恢复为有效管理员并撤销其凭证，不设密码，此人仍用来源登录。
- 登录失败一律回到登录页统一提示；在开通之前的失败只写日志（来源和原因类别），不写审计，因为那时还没有可信的租户与主体。

## 生命周期 owner

构造函数只做轻量初始化。server 先按顺序打开 resources（sql、blobs），再运行 components（http）；http 挂载各 API 模块的路由，模块本身无启停。退出时先停组件再逆序关闭资源。没有后台扫描器或无 owner 的 goroutine。
