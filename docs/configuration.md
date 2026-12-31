# 两层配置与实际可运行图

根 base/config 只描述已实现能力，当前为 SQLite 工作台、任务流程与本地目录文件存储图（见 [base.yaml](../base.yaml)）。未来架构只在[设计](architecture.md)描述，不提供未实现的完整业务图。

## 规则

运行时仅 base.yaml + config.yaml：base 由项目维护，config 为部署覆盖。同 ID 且 use 不变递归合并，标量覆盖、列表整体替换；use 改变整节点替换。继续使用 AgentKit MergeYAML 与 PluginKit build，不新增 resolver、容器或第三层。顶层 null 删除节点但不修复消费者引用。

当前加载器拒绝重复键、多文档、未知节点字段；字段类型由真实构造检查。只构造根可达图，未被引用的节点不构造也不报错。不进行隐式环境插值。凭证能力随身份/存储实现时引入，日志不打印敏感值。

## 业务配置边界

未来配置表达连接、凭证引用、限额、保留和服务启用；模块以接口和 Deps 配置组合，涵盖命令、事实能力及路由；内部辅助函数不变成无意义节点。不强制顶层实例，按实际复用选择具名或内联。`flow.config.acceptance`（manual/none，默认 manual）只决定人新建任务且未指定验收方式时的默认值，创建时写入任务位置（Agent 建任务的默认见[交付与验收](core-contracts.md#交付与验收)）；修改部署配置不能暗改旧任务的验收方式或任务要求。`task-commands.config.agentAssign` 限定 Agent 为自己创建的任务首次指定的处理人（创建时或之后）：`any`（默认，空间内任一有效成员，人或 Agent）、`self`（只能是自己）、`none`（不能分配）；它是部署级的单项策略，不是逐动作授权配置，变更不影响已记录的分配。`catalog.config.recommendedTags` 是推荐标签列表（每项 `name`，可选 `description`；名称 1–40 字、不区分大小写不重复、不能是保留名「目标」，最多 200 个）：`base.yaml` 给出一套通用推荐，`config.yaml` 可整体替换，写成空列表即不推荐。它只是管理员"导入推荐标签"的来源，不会自动写入空间；导入后的标签是普通标签，修改配置不会改动已导入的标签或任务上的标签，见[层级与标签](core-contracts.md#层级与标签)。

[examples/flows/automatic.config.yaml](../examples/flows/automatic.config.yaml) 把新任务的验收方式改为 none，可真实构建。

## 生命周期与验证

server 以 resources 管 SQL、以 components 管 http 和 reminder，http 管各 API 模块。无后台领域模块不登记为组件，HTTP 连接不重复登记。业务能力实现并通过验证后才加入默认图；不创建占位插件。

`sh scripts/check.sh all` 验证当前工程及两层真实构建，`race` 检查竞态；文档链接与代码块由 Go 测试检查。不把构建或文档检查当作 SQL、授权、流程或 Agent 联调通过。

## Agent 无动态提醒

默认图的 `reminder`（`notify/reminder`）启动时及每分钟扫描一次。覆盖 `server.deps.components` 的部署升级时请保留 `reminder`，例如 `[http, reminder, notify-lark]`。单独关闭扫描可设置 `reminder.config.enabled: false`。

```yaml
reminder:
  config:
    enabled: true
    agentAfterMinutes: [60, 360, 1440, 4320]
    ownerAfterMinutes: [1440]
    repeatMinutes: 1440
```

默认图由 `reminder-events` 在写事件的事务内维护计时，关闭扫描仍保留计时和过期判定。自定义任务命令、flow、变化流和飞书的 `deps.events` 请指向 `reminder-events`，旧覆盖中的 `events: sql` 会绕过提醒逻辑。原始事件和时钟必须使用同一 SQL 实例。

**行动提醒**按收件箱的“下一步等谁”选择有唤醒权限的 Agent。默认在无业务动态满 1、6、24、72 小时时各提醒一次，最后一档后停止，直到出现新动态。`agentAfterMinutes` 为严格递增的正整数分钟列表，部署覆盖会替换整组档位。

- 有未答问题时提醒被提问人。同一 Agent 有多个待答问题，每档只收到一条。多人被问时分别按读取时的权限判断。
- 待验收时提醒验收人，待分配时提醒负责人，等待执行或重新提交时提醒处理人。
- 没有待答问题且处于显式等待、等待子任务或终态时不提醒。若所有待行动 Agent 都暂无唤醒权限，保留原计时，在 15 分钟后或下一档到期时复查，取较早者。

**负责人提醒**仅在轮到有唤醒资格的处理 Agent，且负责人与处理人不同时发出。`ownerAfterMinutes` 为严格递增的正整数分钟列表，最后一档后每隔 `repeatMinutes` 分钟重复。默认满 24 小时提醒，以后每天一次。Agent 通过[变化流](api.md#变化补拉)接收。启用飞书后，具备阅读权限的飞书负责人收到单聊卡片，其他人类身份没有外部推送。发送前先登记尝试，失败或登记后宕机不重发该档。

**计时与升级**从最近一次 `task.changed` 开始计时，包括进度、改派、回答、解除等待和子任务引发的父任务变化。提醒不写时间线，不重置计时。发出事件和记录档位共享事务，重启和变化日志清理不重置档位。停机跨过多个档位时，每类只补最近一档。首次引入提醒时缺少历史的任务从首次迁移时起算。升级到 `notify/007` 时重新检查旧规则暂停扫描的活跃任务，保留原计时和已发档位。原有 `repeatMinutes` 现在仅控制负责人提醒。其他配置变更在已安排的检查到期或发生新动态后生效。

## SQL 连接配置

`storage/sql` 内部使用 GORM；连接字段为 `driver` 和 `dsn`。本地默认 `driver: sqlite`、`dsn: taskloom.db`（相对工作目录），生产通过同一 config.yaml 覆盖。切换到 MySQL/PostgreSQL 时同时选择对应 driver 和原生 DSN；同类型数据库只需改 DSN。业务 Deps、接口及状态配置不变，不新增配置层或通用 DSN 猜测规则。携带凭证的 DSN 不进入日志，当前通过受限部署 config 文件提供，不隐式插值环境变量。`eventRetention`（变化事件保留期）与 `receiptRetention`（幂等回执保留期，即同键重放仍返回原结果的窗口）默认都是 `720h`，最少 `24h`；由 sql 资源在 Open 后启动、Close 时停止的清理循环每小时执行一次。

SQL resource 由 server 打开和关闭。支持范围以实际编入并验证的驱动为准；数据库切换与已有数据搬迁是两件事。存储一致性与迁移见[架构](architecture.md#存储与迁移)。

## 文件存储配置

`blobs`（storage/fs）的 `dir` 是文件字节目录，默认 `taskloom-files`（相对工作目录），由 server 作为 resource 打开（创建目录）；Docker 镜像放在 `/data/files`。`files.config.maxBytes` 是单个文件上限（默认 104857600，即 100MiB），`file-api.config.transferTimeout` 是一次上传或下载的读写时限（默认 10m）。一个目录只由一个进程打开，打开时清理上次中断留下的临时文件。与数据库的一致性及备份要求见[文件与链接](core-contracts.md#文件与链接)。改用 S3 兼容存储时以同一 `cap/blob` 接口整节点替换 `blobs`，见[开发说明](development.md#文件存储)。

`http.config.origin`、loginTenant、会话时长 `security.config.sessionLifetime`、Cookie 与生产 HTTPS 配置见 [API](api.md#通用约定)。

用户登录默认从主体目录确定唯一的人类成员租户，因此单租户部署无需填写租户。多租户数据库须在 `workspace-api.config.loginTenant` 指定本页面的登录租户；不提供匿名租户目录或跨租户用户名搜索。Agent 凭证仍携带可信租户。

## 外部登录

`identity/oauth` 不在 base 中，按 [examples/login/oauth.config.yaml](../examples/login/oauth.config.yaml) 合并进 config.yaml 启用，并把 `oauth-login` 加进 `http.deps.modules`（列表整体替换）。行为见[外部登录](architecture.md#外部登录)。

- 外部登录只加入库中唯一的租户，不能配置租户：多租户数据库拒绝外部登录，配错的租户名也不会凭空开通出一个新租户。
- `providers`：列表，每项为一个来源：
  - `id`：Subject 前缀和路由段，须匹配 `^[a-z][a-z0-9-]{0,31}$` 且不重复。改 id 等于换一批身份。
  - `label`：登录按钮文字。
  - `clientID`、`clientSecret`：来源应用凭证，只写在 config 文件里，不做环境插值，不进日志。
  - `authURL`、`tokenURL`、`userinfoURL`、`redirectURL`：须为 https，只有回环主机可用 http。`redirectURL` 是 `<origin>/v1/session/oauth/<id>/callback`，须在来源应用里登记。
  - `scopes`：授权范围列表。
  - `subject`、`name`：用户信息 JSON 中的点路径（只逐级访问对象），`subject` 须取到非空字符串。与飞书通知配合时，飞书来源取 `data.user_id` 还是 `data.open_id` 由通知的 [`idType`](#飞书通知) 决定。
  - `require`：点路径 → 期望值；值一律写字符串，布尔值写 `"true"`/`"false"`。不强制，但强烈建议用它把来源限定到自己的企业或域名。

构建时校验上述规则，失败即拒绝启动。

## 飞书通知

`notify/lark` 与 `identity/vouched` 不在 base 中，按 [examples/notify/lark.config.yaml](../examples/notify/lark.config.yaml) 与[外部登录](#外部登录)示例一起合并进 config.yaml（`identity` 节点整体换为 `identity/vouched`，并把 `notify-lark` 加进 `server.deps.components` 与 `http.deps.modules`，列表整体替换）。启用后，任务开始等某个飞书成员（处理人、负责人、验收人、被提问人）时给他推一张处理卡片，等待结束后把卡片改为静态；卡片按钮以点击人的身份执行现有命令。卡片措辞见下方「卡片与话题措辞」一条。另外，负责人或管理员把某个飞书成员显式加入参与者时，给他推一张只带任务链接的说明卡片（谁加入的、期望结果），每次加入只推一次：自己加入自己、其他加入方式、启用前已有的参与者和任务后续进展都不推，任务正在等他时只推等待卡片，移出后再次加入算新的一次；该卡片没有按钮，之后不更新。开启 `topics` 后，每个项目一个飞书话题群、每个任务一个话题，任务时间线回复进话题，项目任务的处理卡片也发在话题里。行为见[设计](superpowers/specs/2026-12-05-human-notify-design.md)与[话题群设计](superpowers/specs/2026-12-11-lark-project-topics-design.md)，回调见 [API](api.md#飞书回调)，模块与 Deps 见[架构](architecture.md#模块装配)。

- `tenant`：被通知的租户（单个）：一个节点只服务一个租户。回调路径固定，一个进程只能装配一个 notify 节点占用它。`provider`：外部登录来源 id，Subject `<provider>:<飞书 ID>` 的前缀；须匹配 `^[a-z][a-z0-9-]{0,31}$`。
- `appID`、`appSecret`、`encryptKey`：飞书企业自建应用凭证与 Encrypt Key，只写在 config 文件里，不进日志。`encryptKey` 只在 `callbackMode: http` 时必填。
- `callbackMode`：卡片回调怎样到达 Taskloom，默认 `http`。`http`：飞书调用[回调地址](api.md#飞书回调)，须能从公网访问 Taskloom，并设置 Encrypt Key。`websocket`：Taskloom 主动连上飞书长连接接收回调（连到 `apiBase` 所在的域），飞书访问不到 Taskloom（如本机 docker）时也能用，不需要 Encrypt Key，也不注册 HTTP 回调路由；长连接随通知组件启停，断线由 SDK 重连，期间的点击由飞书向点击人报错，不补偿。同一飞书应用只能选一种：用 `websocket` 时，开发者后台的回调订阅方式要改为「使用长连接接收回调」。
- 项目群名统一为 `[TL] 项目名`，已有群在下次同步群信息时更新。按示例在 `notify-lark.deps` 配置 `viewer: directory`，为应用开通解散群权限（`im:chat:delete`），空间管理员即可在工作台「编辑项目」解散已绑定的群。解散后不再自动建群，项目和任务保留。
- 飞书验收、提问和退回卡片默认展示正文全文。若序列化后的卡片超过 24 KiB，长正文改为前 300 个字符，并提示打开任务查看全文。
- `topics`：默认 `false`，只发单聊处理卡片。`true` 时，属于项目的任务改推到项目的飞书话题群：每个项目一个群（以应用身份创建，成员跟随项目负责人和成员里的飞书身份，Agent 和已停用的成员不进群），每个进行中的任务一个话题，时间线回复进话题（哪些不回复见下一条），处理卡片也发在话题里；不属于项目的任务、以及等待的人不在项目群里时仍发单聊。项目群建不起来（如应用缺权限）时，该项目的处理卡片照 `topics: false` 发单聊，组件自行定期重试建群（间隔逐步拉长，最长 30 分钟），建成后把单聊卡片挪进话题，细节见[话题群设计](superpowers/specs/2026-12-11-lark-project-topics-design.md#2-项目--话题群)。开启前已有任务的历史不回放，开启后新建的任务从第一条动态起回复；任务在通知组件第一次处理到它时（通常是它有新变化时）才开话题。例外：已在发单聊卡片的部署开启 `topics` 并重启后，第一次同步就会为已发出单聊卡片、项目还没有群的任务建群，并把卡片挪进话题。话题开好后再更换负责人，首卡片会改显新负责人，但不会重新 @ 他（更新消息不发提醒）；等他处理的事仍由处理卡片 @ 他。完整规则见[话题群设计](superpowers/specs/2026-12-11-lark-project-topics-design.md#设计)。
- 话题回复和任务卡片正文支持部分 Markdown。章节标题以粗体显示，支持粗体、无序列表和 HTTP(S) 行内链接。代码中的链接保持文本，正文中的 @ 标签不会触发提醒。话题正文超过 1500 字时附「查看全文」，拆分超过 128 个片段时回退为纯文本。
- 设置等待的话题回复显示原因，当前等待最多列出前 10 项中的同项目可见任务及链接，其他依赖仅显示数量。等待已解除或被替换时，历史回复只附原任务入口。全部依赖完成或任一被取消时自动解除等待，手动解除显示「已解除等待」。
- `replies`：人在飞书里发回的消息是否写进任务，默认 `off`（不写），可选 `mention`、`all`，其他值拒绝启动；不为 `off` 时须装配 `comments`（留言命令）与 `commits`（重投时核对记录）。`mention` 只写 @机器人 的话题回复；`all` 写话题里的所有回复；两种模式下，单聊里引用某张处理卡片的回复都会写入，未引用且不带 @ 的普通单聊文字会收到快捷菜单，其他无法关联的消息提示引用任务卡片。一条回复以发送人本人身份写成**留言**；仅明确引用本人在该任务的提问卡片时写成**回答**。写入成功后给原消息加一个表情回应，记成回答时再回一句说明；写不进时在原处回一句原因（不是成员、无权限、任务已变化等）。只写文字，图片和文件会收到「请在任务页面上传」；编辑和撤回不同步；机器人自己的消息、不在任务话题里的群消息直接忽略。写入的留言和回答不会再被回复进话题。开启后，话题首卡片底部有一行回复方式的说明（刷新首卡片时出现）。规则与取舍见[在 IM 里直接回复任务](superpowers/specs/2026-12-13-chat-replies-design.md)。
- **私聊快捷菜单**。开启 `replies: mention` 或 `all` 后无需开启 `topics`。用关联的飞书账号直接发 `/`、`/menu`、`/help` 或普通文字即可打开，不引用、不带 @。已有 Agent 管理指令优先处理。私聊操作卡仅供原请求人使用，引用通知卡片仍沿用留言和回答规则。
  - `/tasks` 查看我的待办，`/tasks 关键词` 在可读任务的标题、目标中搜索。`/task` 浏览可读任务，`/task 任务ID` 直达详情。列表每页 5 条，可点下一页。
  - `/ask` 或 `/提问` 从活跃任务中选择，也可用 `/ask 任务ID` 直接打开提问表单。向人或 Agent 提问会授予对方任务访问权。待办和详情中的回答按钮打开对应问题。
  - `/review`、`/审批`、`/验收`、`/approve` 查看当前本人可验收的任务，也可在命令后加任务 ID。这里的审批是 Taskloom 交付验收。指令只打开卡片，点「通过」或填写原因并提交「退回」才执行。审批绑定当前交付，旧卡片不能审批新结果。
- **飞书原生菜单（可选）**。在飞书应用后台的机器人自定义菜单里设置「推送事件」，订阅 `application.bot.menu_v6`。建议三个一级入口为「我的任务」(`dm_tasks`)、「提问」(`dm_ask`)、「待审批」(`dm_review`)。也可用 `dm_menu` 打开完整菜单、`dm_browse` 浏览任务。HTTP 和长连接共用事件处理逻辑。Taskloom 启动不会覆盖飞书应用已有菜单，未配置原生菜单仍可使用文字快捷入口。
- 私聊建任务：在飞书通知插件的 `deps` 同时配置 `taskCreator: task-commands`、`projectList: catalog` 和 `viewer: directory`。通过菜单或 `/create` 选项目、填标题和目标，验收标准和处理人可选。本人负责，沿用默认验收方式。项目和处理人各最多列出 50 项，提交按表单消息 ID 幂等，成功后原卡显示任务链接。未配置时隐藏创建入口。
- 私聊管理 Agent：在飞书通知插件的 `deps` 下配置 `agentProfiles: security` 和 `agentDirectory: directory`，开启 `replies: mention` 或 `all`。有效成员用已关联的飞书账号向机器人单独发送文字，不引用消息、不带 @。通过菜单或 `/agent` 打开创建表单和管理入口，也可用以下文字指令。未配置这两个依赖时隐藏 Agent 入口。
  - `create 名称 描述` 的第一行必须包含名称（不带空格，最多 64 字）和成员可见的描述（最多 500 字，可含空格）。同一条消息从第二行起为可选的私有角色 Prompt（最多 8000 字）。三者在同一事务中创建，归属发送人，按消息 ID 幂等。返回 Agent ID，不签发凭证、不启动执行端。
  - `description 名称 新描述` 或 `prompt 名称 新内容` 分别替换一个字段，内容可换行，不能为空。仅限本人已启用的 Agent，可用 ID 代替名称。按当前字段版本写入，版本冲突后需核对再发送。Prompt 不在回复中回显。
- 话题指令：开启 `topics` 后，`replies: mention` 要求在同一条消息中 @机器人 并输入一条指令，`all` 也允许直接发送。仅识别完整指令，指令不写入任务，也不替换原通知卡。
  - `/menu` 只显示简短状态、任务标题和可用按钮。点击回答、退回、提问、分配或转交后，在原话题显示对应表单。通过和解除等待直接执行。群内可见，操作限请求人使用，点击和提交时重新校验。
  - `/ask` 直接打开提问表单，选择人或 Agent，提交后沿用[提问规则](api.md#权限)，不改变处理人。最多列出 50 个候选，优先任务相关成员和自己的 Agent，更多成员从任务页面选择。
  - `/assign` 打开分配或转交卡。任务尚未分配时可以自己处理或交给自己的 Agent，当前由自己处理时可附加要求转交给自己的 Agent。发送指令不会改派。
  - `/help` 显示当前回复模式下的指令和留言说明。
- 卡片与话题措辞（本条是唯一权威说明，来由见 [UX 设计](superpowers/specs/2026-12-11-ux-pass-design.md#飞书通知)）：
  - 新增子任务时，父任务话题显示 `创建人：新增了子任务「标题」 → 处理人`。处理人按通知生成时的分配显示，尚无处理人时显示「未分配」。仅对父任务负责人可读、与话题同项目的直接子任务显示详情；无法核实时只显示「新增了子任务」。
  - 同项目子任务完成时，父任务话题显示 `子任务「标题」已完成，由 处理人 处理`。优先显示最终结果的提交人，缺失时使用任务处理人，两者都缺失则省略署名。跨项目只显示「有子任务已完成」。
  - 结果被退回时，处理人卡片显示「被退回」和退回理由，按结果 ID 区分。
  - 卡片改为静态时保留原来的内容，只去掉按钮：提问卡片保留「X 的提问」、问题正文和选项，已回答时加上「Y 的回答：…」；验收卡片保留提交的结果，已验收时加上「验收通过」或「已退回：原因」；其他卡片保留期望结果。结束语：任务已完成 / 任务已取消 / 已转交他人（处理人或负责人换了人）/ 已回答（这张卡片的问题已答）/ 已验收（这张卡片的结果已验收）/ 已处理（其余情况）；仍在等此人但对象变了（如换了问题或新的退回结果）时为「已变化」。读不到原内容时只显示结束语。
  - 普通回复和 @ 提及不会转交任务。处理通知卡和等待飞书处理人执行的话题首卡提供转交表单。本人没有已启用的 Agent 时隐藏入口；只有一个时直接点「交给 X」，多个时先选择再点「交给 Agent」。可选填任意语言的补充要求，与转交一起提交。群成员都能看到按钮，仅当前处理人能操作。点击时重新核对首卡、当前任务状态、处理资格和 Agent 归属。已有首卡在下次刷新时更新。
  - 话题回复：Agent 和人在 Taskloom 中的留言都会逐条回复进原话题，并更新首卡片的「最新：」一行。Agent 提交的结果始终作为独立回复发到原话题，需验收时另发验收卡。提问和人工提交的结果若已有一张发在本话题、@ 被提问人或验收人的处理卡片，就不再另回复一条；发给群外的人（单聊）或没有处理卡片的（如免验收的结果）照旧回复。回复标签为留言、提问、回答、提交结果、验收通过、验收退回、关闭问题；首卡片状态为「等 X 回答/验收/安排」「等待子任务」「X 处理中」「已完成」「已取消」。
- `apiBase`：默认 `https://open.feishu.cn`，Lark 国际版改为 `https://open.larksuite.com`。`appURL`：工作台页面地址，即 `<origin>/v1/app`（不是站点根路径，根路径没有页面），卡片链接为 `<appURL>#/task/<id>`。二者须为 https（回环主机可用 http）。
- `pollSeconds`：事件轮询间隔，默认 3，范围 1 到 60；任务不再等某人后，其卡片通常在下一次同步时改为静态；更新失败时旧卡片留着，但它的按钮会被拒绝。
- `idType`：Subject 去掉 `<provider>:` 前缀后是哪种飞书 ID，默认 `user_id`，可选 `open_id`，其他值拒绝启动。没有绑定表：凡是指名某个人的飞书调用（单聊发卡片的 `receive_id_type`、建群与增删群成员的 ID 类型、卡片里的 @、回调操作人 `operator.user_id` 或 `operator.open_id`）都直接用这个 ID。两种取值的取舍（本条是唯一权威说明）：
  - `user_id`：企业内唯一，换应用不变，所以登录与通知可以用不同的飞书应用；外部登录来源须为 `subject: data.user_id`。代价是通知应用的**应用身份**必须开通 `contact:user.employee_id:readonly`，否则以 user_id 发消息、建群、拿回调操作人都会被拒（错误码 99991672）；这项权限可能要企业管理员审批。
  - `open_id`：每个应用各不相同，不需要上面的权限。因此登录来源与 `notify-lark` 必须是**同一个飞书应用**（`clientID` 等于 `appID`），且登录来源为 `subject: data.open_id`；不同应用得到的 open_id 对不上，卡片会发给不存在的人。
  - `open_id` 下 ID 不以 `ou_` 开头的 Subject（如切换前留下的 `lark:<user_id>`）无法指名给飞书：不推卡片、不进群；已建群里记着的这类成员直接从记录中去掉，不调用飞书（同一个人多半已以新身份在群里），日志记一条。
  - 已有部署从 `user_id` 改为 `open_id` 会换一批身份，按[改用 open_id](#改用-open_id) 操作。密码账号和其他来源的账号不推送，仍可在工作台看到。
- 飞书应用：开启机器人能力；权限 `im:message:send_as_bot`（以应用身份发卡片，也足以更新自己发的卡片），`idType: user_id` 时另需 `contact:user.employee_id:readonly`（见上条）；可用范围覆盖要通知的人。
  - `callbackMode: http`：「消息卡片请求网址」填 `<origin>/v1/integrations/lark/callback`，并设置 Encrypt Key。该地址须能被飞书访问，内网部署收不到回调。
  - `callbackMode: websocket`：在「事件与回调 → 回调配置」把订阅方式设为「使用长连接接收回调」，并添加卡片回传交互回调（`card.action.trigger`）。若后台保存时提示需要在线的长连接客户端，先用该配置启动 Taskloom 再保存。
  - `replies` 不为 `off` 另需：订阅事件「接收消息」（`im.message.receive_v1`；`callbackMode: websocket` 时走同一条长连接，`http` 时把事件请求地址也填为回调地址）；接收单聊消息、接收群聊中 @机器人 的消息（`mention`）或获取群组中所有消息（`all`，敏感权限，可能要管理员审批）、添加表情回应的权限；读取机器人信息（用来区分 @ 的是不是本应用，读不到时任一机器人的 @ 都算）。权限名同样以后台搜索结果为准，尚未在真实应用上核对。
  - `topics: true` 另需：以应用身份创建群、管理群成员（拉人、移人）、更新群信息（改群名）、在群里发消息和回复消息的权限。权限名以开发者后台「权限管理」里的搜索结果为准，本仓库尚未在真实飞书应用上核对（见[开发说明](development.md#验证范围与已知限制)）。
- 点击时命令只有 2.5 秒预算，以便在飞书的 3 秒内应答；按钮何时被拒见[设计](superpowers/specs/2026-12-05-human-notify-design.md#4-卡片与处理)。
- 去重表与事件游标由 SQL 迁移 `notify/001` 创建，项目群与任务话题记录由 `notify/002`、话题起点由 `notify/003` 创建，回复的来源记录及按卡片、按话题根消息查找的索引由 `notify/004` 创建，`notify/005` 增加按任务查询已处理消息的索引；首次启动只建基线，不推积压。处理卡片发送失败不重试，宁可漏推；话题回复失败有限重试后跳过并在下一条回复前提示；工作台收件箱仍是权威来源。
- 只支持一个 Taskloom 进程运行通知组件：建群、开话题、推进已同步序号都没有锁，多副本会重复建群、重复回复。

## 迁移到飞书身份

把原来用密码账号（如 `admin`）负责的项目和任务交给飞书身份，并开启话题推送。这是运维步骤，按顺序执行；以本机 docker（`http://localhost:8899`）为例。顺序要紧：话题推送必须在移交之前启用。通知组件第一次启动只建基线（游标跳到最新、不推积压），之后的移交变化才会开话题并把等待发进话题；先移交再首次启用，这些任务要等下一次变化才出现在群里。

1. **先处理挂着的问题**：问题的被提问人不能转移，问给 `admin` 的问题永远不会出现飞书处理卡片（`admin` 不是飞书身份），话题首卡片只显示「等 admin 回答」。切换前用 `admin` 在工作台回答（或之后仍用 `admin` 回答）。
2. **配置飞书登录**：按[外部登录](#外部登录)和 [examples/login/oauth.config.yaml](../examples/login/oauth.config.yaml) 配置 `lark` 来源，`subject` 按 [`idType`](#飞书通知) 取 `data.user_id` 或 `data.open_id`。本机 docker 的 `redirectURL` 用 `http://localhost:8899/v1/session/oauth/lark/callback`，并加进飞书应用的重定向 URL 白名单。
3. **用飞书登录一次**：生成成员 `lark:<飞书 ID>`。
4. **授予管理员角色**：用 `admin` 调 `POST /admin/members`，把 `lark:<飞书 ID>` 设为 `Role=admin`（见 [API](api.md#会话身份与管理)）。
5. **启用话题推送**：按[飞书通知](#飞书通知)合并 `notify-lark`，设 `topics: true`、`callbackMode: websocket`，在飞书后台完成长连接与权限设置，重启 Taskloom。通知组件第一次启用时，启动后第一次同步只建基线：此时还不会建群，群里看不到任何东西（此前已在发单聊卡片的部署见[飞书通知](#飞书通知) `topics` 一条的例外）。
6. **移交项目**：用 `admin` 对每个项目（如 `test01`、`gochainkit`）调 `PATCH /projects/{id}`（见 [API](api.md#空间项目与任务)），把 Owner 改为 `lark:<飞书 ID>`。这是整项替换：原样带上 Name、Description、Members 和当前 ExpectedVersion，省略 Members 会清空成员。此时还没有群，也不会建群。
7. **移交任务**：用 `admin` 读 `GET /tasks`，挑出负责人为 `admin` 且 `Position.Status` 为 `active` 的任务，逐个调 `POST /tasks/{id}/owner`（Owner 为 `lark:<飞书 ID>`，SeenOwner 为 `admin`）。每个任务多一条「更换负责人」时间线记录；已完成和已取消的任务不移交，它们不会再产生待办。几秒内（一个 `pollSeconds`）你会看到：第一个移交的项目任务触发以项目名建话题群，你是群成员；每个移交的任务一个话题，首卡片 @ 你；等你验收或安排的任务，话题里另有一张 @ 你的处理卡片，可以直接验收、退回或转交；Agent 正在执行的任务只有首卡片，之后 Agent 的留言会作为独立回复出现在话题里，首卡片也会更新。
8. **Agent 的所属人**：暂不处理，Agent 仍归 `admin`。影响见[话题群设计](superpowers/specs/2026-12-11-lark-project-topics-design.md#已决定)。
9. **保留 `admin`**：作为本地应急账号，不停用。

### 改用 open_id

已按 `user_id` 运行的部署改为 `idType: open_id`（取舍见[飞书通知](#飞书通知)）。成员 Subject 由 ID 派生，换 ID 类型等于换一批身份：旧成员 `lark:<user_id>` 不会自动变成新成员，任务与项目要重新移交。

1. **统一应用**：登录来源改用通知所用的飞书应用（`clientID`/`clientSecret` 与 `appID`/`appSecret` 相同），`subject: data.open_id`；`notify-lark` 设 `idType: open_id`，重启 Taskloom。
2. **重新登录**：每个人用飞书再登录一次，生成新成员 `lark:<open_id>`（昵称取飞书姓名）；管理员角色按[迁移到飞书身份](#迁移到飞书身份)第 4 步重新授予。
3. **移交项目和任务**：按上文第 6、7 步，把 Owner（及项目 Members）从旧的 `lark:<user_id>` 换成新的 `lark:<open_id>`。已建的项目群随成员变化同步：新身份拉进群，旧身份只从记录中去掉、不调用飞书。旧身份和新身份是飞书里的同一个人，只要新身份还在项目里就无需任何操作；只有确实该离开群的人，才由群主在飞书里手动移出。
4. **停用旧成员**：用管理员调 `POST /admin/members` 把每个旧的 `lark:<user_id>` 设为 `Active=false`。停用不删历史，旧卡片的按钮从此被拒。
5. **注意**：问给旧身份的问题不能转移（同上文第 1 步），切换前先回答。

## Agent 能力说明

在 config.yaml 中按租户 ID 和 Agent 的 subject 配置能力及适用场景，每条最多 500 个字符。仅对从未保存过描述的有效 Agent 使用此默认值。首次保存后以成员目录为准，清空也不再回退。说明供选人参考，不授予权限，也不代表在线状态。

```yaml
directory:
  config:
    agentDescriptions:
      example-tenant:
        test-agent: "负责接口回归与测试报告，适合独立验收前的质量检查。"
```


### 等待与 Lark

在 notify/lark 的 deps 中配置 `waits: task-commands` 后，话题首卡片可解除等待。未配置时只显示等待原因和网页链接。旧部署需要同步升级 base.yaml 和数据库，建议升级前备份。等待写入与依赖解除见[显式等待](api.md#显式等待)。
