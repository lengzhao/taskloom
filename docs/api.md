# API 与权限

前端与 Agent 共用同一套业务 HTTP API（前缀 `/v1`），Agent 也可经 [MCP](mcp-adapter.md) 调用同一批命令。API 模块只做协议适配；授权、校验和事务都在命令模块里。不设专用 Agent API、回调或派发接口。行为约束见[核心契约](core-contracts.md)。

## 通用约定

- **认证**：浏览器用用户名和密码登录，或用部署配置的外部登录来源登录（见[外部登录](architecture.md#外部登录)）；两种登录都签发会话凭证，时长由 `security.config.sessionLifetime` 决定（默认 `720h` 即 30 天，范围 1m–8640h，信任用户设备、避免频繁登录），直接放在 HttpOnly、SameSite=Strict Cookie 中，Cookie 有效期与凭证过期时间一致；有效与否只由凭证存储判断，登出、改密或管理员撤销立即失效，进程重启或多实例不影响会话；非浏览器用 `Authorization: Bearer <凭证>`，这类凭证不能换成浏览器会话。
- **浏览器写入**：HTTP 传输层对所有路由统一要求：带 Origin 时必须等于 `http.config.origin`；无 Authorization 的非 GET 请求必须带 `X-Taskloom-Request: 1`。origin 只有回环主机（localhost、127.0.0.1、::1）可用 http，其余须 https；会话 Cookie 除回环主机外都是 Secure。多租户库须设置 `workspace-api.config.loginTenant`。
- **写入**：都需 `Idempotency-Key`（缺少时 400 `idempotency_key_required`）；同键同载荷返回原结果，不同载荷 409 `idempotency_key_reused`。回执只存命令固定的引用与一次性返回值（如新建 ID、凭证编号），不存可推导的事实，见[命令生命周期](architecture.md#命令生命周期)。租户和作者来自认证主体，请求体不能指定。
- **载荷**：JSON 使用导出字段名，路径绑定 ID，未知字段拒绝。正文上限 64KiB，业务文本上限 20000 字节。文件上传例外，见[文件](#文件)。响应不含租户（由认证决定）与任务创建序号。
- **错误**：响应体一律为 `{Code, Message, Field?}`：`Code` 是稳定的 snake_case 原因，程序据此分支；`Message` 是给人看的中文说明（每个 code 的文字只在 `cap/fault` 维护一份，HTTP 错误、MCP 错误和快照 `Blocked` 共用）；`Field` 指出出错的请求字段（如 `Title`、`ExecutionID`、`Idempotency-Key`）。状态码：400 输入无效，401 认证，403 授权（不可读的任务与不存在的任务同样返回 403，不泄露是否存在），404 不存在（不按任务鉴权的资源，如 skill 与文件），409 当前事实不允许（如 `basis_changed`、`round_changed`、`execution_fenced`、`result_changed`、`required_children_pending`），413 超过上限，429 登录过多，500 技术失败。冲突码与快照 `Blocked` 原因码同一套，码与说明文字都只在 `cap/fault` 维护。

## 权限

权限只表达实际业务关系，不建设通用 Scope/Grant 或逐动作授权配置；未知操作默认拒绝。

| 身份/关系 | 能力 |
| --- | --- |
| 有效人类成员 | 创建任务（默认自己为负责人，也可指定其他有效成员）；读空间与项目目录，创建项目；列出可读任务 |
| 有效人类管理员 | 管理本租户成员、身份、凭证、空间资料与标签表；读取和管理本租户任务；查询审计 |
| 任务负责人（人或 Agent） | 读取约定、追加 commit、管理参与者、分配、取消、验收（本次转交后由受托 Agent 验收）、创建子任务、增删标签、更换负责人 |
| 当前处理人（人或 Agent，仍参与） | 提交结果（Agent 须先认领）并改派给他人；不取得负责人或验收资格 |
| 当前分配的派送人（仍参与） | 改派：做出当前这次分配的人或 Agent 可以再改给别人 |
| 任务参与者 | 读取、评论（只能更正自己的评论）、提问（可问任一有效成员，被问者随之成为参与者） |
| 项目负责人与项目成员（人或 Agent） | 对项目内每个任务等同参与者；项目负责人还可改派处理人；不能管理、更换负责人或验收 |
| 项目中仍参与活跃任务的当前处理人 | 可读该项目内任务、讨论、历史、附件与交付；改派、移除参与或终态后重新判断。该规则不授予写权限 |
| Agent 的所属人（有效人类） | 对其有效 Agent 能读的任务（Agent 是参与者，或是任务所属项目的成员）等同参与者：读取、留言、提问、上传，用于跟进和指导 Agent；该 Agent 是当前处理人且仍参与时还可改派，包括交给自己接手；不取得负责人、管理或验收资格，不能以 Agent 身份认领或提交；Agent 停用即失效。把任务交给某个 Agent，也就让它的所属人能跟进和接手。另可管理自己名下的 Agent，见[我的 Agent](#我的-agent) |
| Agent | 可创建项目（仅名称和可选描述，所属人须为有效用户并自动成为项目负责人，创建者自动加入，不能编辑项目）；可跨项目读取有效所属人的任务业务内容（包括同属有效 Agent 负责或参与的任务），不继承管理员、写入或凭证权限；可直接担任任务负责人，也可通过被分配或被提问参与任务；只能认领分配给自己的任务；可新建顶层任务（负责人默认为所属人），持有当前执行时可在该任务下新建子任务；新建时按部署配置同时分配处理人（默认任一有效成员）、选择标签；可读成员目录与标签表 |
| Skill（启用时） | 有效成员读取可见目录并新建 skill；拥有者与协作者发布新版本；拥有者管理可见性、协作者与归档；人类管理员管理本租户全部 skill、审核（含自己发布的版本）与重建索引，见 [Skill](skills.md#权限) |
| 本人（人或 Agent） | 修改自己的昵称（`identity.rename`；管理员可改本租户任一身份的昵称，含已停用成员） |
| 停用或不存在的成员 | 无任何访问，即使保留负责人/参与历史 |

资源始终按认证租户查询；每次读写和幂等重放都检查当前关系。任务写权限一律包含该任务的读权限，命令不再单独检查读取（由 access 测试固定）。成员或参与关系变更与业务写共用全局写锁，先提交者生效。停用不删除历史，重新启用恢复仍保留的任务关系。

## 会话、身份与管理

管理接口统一在 `/admin` 下；`/people` 是任何有效成员可读的成员目录，`participants` 是单个任务的参与者，三者不混用。

身份由 Subject（ID）唯一标识；昵称（Name）可选、可修改，只用于显示：去首尾空白后最多 64 个字符，不含控制字符，空串表示未设置（显示 ID）。权限、指派、提问、审计与历史只用 Subject；改名同事务写 `access.changed`，客户端据此重读成员目录。

同一空间内，名称去首尾空白后按 Unicode 忽略大小写比较。用户首次创建（含第三方首次登录）遇到同名依次加 (2)、(3)，必要时截短原名以保留后缀，后续登录不覆盖。Agent 名在同一所属人下唯一，工作台和飞书显示为「名称（所属人昵称或 ID）」，接口保留原名。停用成员保留非空名称。手动改名冲突或同一所属人重复创建 Agent 返回 409（user_name_taken / agent_name_taken）。项目名在空间内唯一，含归档项目，创建或编辑遇到重名返回 409（project_name_taken）。

升级时停止旧版本写入。服务启动检查存量重名，在服务日志中按空间列出冲突 ID，管理员通过改名处理，已有记录不会自动改名。名称检查与写入依赖 SQL 写事务协调锁，直接写库会绕过检查。

| 路径 | 说明 |
| --- | --- |
| POST /session、DELETE /session | Username/Password 登录（带 Bearer 返回 400）；登出吊销本会话的凭证，不影响其他会话 |
| GET /connect.sh | 无需登录：本机一键接入脚本，默认地址为下载它时的 API 根地址，见[本机一键接入](mcp-adapter.md#本机一键接入) |
| GET /session/providers | 无需登录：已配置的外部登录来源 `[{ID, Label}]`；未启用外部登录时该路由不存在（404） |
| GET /session/oauth/{id} | 浏览器跳转到该来源授权（未知来源 404） |
| GET /session/oauth/{id}/callback | 来源回跳：成功时设置会话 Cookie 并返回跳转到 `app` 的页面；任何失败都 302 到 `app?login=failed`，不区分原因 |
| POST /account/password | 本人修改密码（CurrentPassword、Password；首次设置不需要旧密码） |
| GET /account/prompt?subject=… | 个人 Agent 由所属人、公共 Agent 由管理员读取角色 Prompt 和 PromptVersion（初始 0）。成员目录不返回这两个字段。 |
| POST /account/prompt | 个人 Agent 由所属人、公共 Agent 由管理员写入，传 Subject、Prompt（去首尾空白后最多 8000 字，空串清除）、PromptVersion 和幂等键。过期返回 409，成功后版本加一。内容会进入模型及会话记录，请勿写入凭据。 |
| POST /account/description | 人可编辑本人或自己名下有效 Agent 的能力描述，管理员还可编辑公共 Agent 的描述。传 Subject、Description（去首尾空白后最多 500 字，空串清除）、DescriptionVersion（初始 0，取自 /people），带幂等键。版本过期返回 409，成功后版本加一。 |
| POST /account/profile | 本人改名（Name；留空清除） |
| GET /me | Tenant、Subject、Name、Kind、CanAdmin。Agent 本人另返回 Prompt 和 PromptVersion |
| GET /admin/members | 管理员：本租户用户与 Agent（含停用），无凭证信息 |
| POST /admin/members | 管理员：设置成员角色与启停（Subject、Role admin/member、Active）；租户取自认证；Agent 不能成为管理员，管理员不能撤销自己 |
| POST /admin/identities | 管理员：创建用户（需 Password；ID 不能含 `:`，该前缀留给[外部登录](architecture.md#外部登录)）或 Agent（个人 Agent 的 OwnerID 为同租户有效用户，公共 Agent 须显式传 OwnerID 为空字符串，省略拒绝）；可选 Name 为昵称 |
| POST /admin/identities/rename | 管理员修改同租户身份的昵称（Subject、Name；Name 留空清除） |
| POST /admin/users/password | 管理员重置同租户用户密码（Subject、Password；外部登录的身份没有密码，400）；两类改密都撤销目标的全部登录会话，已签发凭证保持有效（见[身份、凭证与审计](architecture.md#身份凭证与审计)） |
| POST /admin/credentials | 管理员：为有效成员（人或 Agent）签发凭证（Subject、ExpiresAt，最长 365 天），替换该成员原有的签发凭证（规则见[身份、凭证与审计](architecture.md#身份凭证与审计)）；明文只在首次响应中返回，重放只返回编号 |
| POST /admin/credentials/revoke | 管理员：按 CredentialID 撤销 |
| POST /account/credential | 人类本人签发自己的个人凭证（ExpiresAt，规则同 `POST /admin/credentials`），替换原有的，登录会话不受影响；返回 `{ID, Secret, ExpiresAt}`，重放 `Secret` 为空。只对人类开放，主体固定为调用者，Agent 调用 403 |
| POST /account/credential/revoke | 人类本人作废自己的个人凭证（请求体为 `{}`，空体按格式错误拒绝）；返回 `{ok:true}`，登录会话不受影响 |
| GET /admin/audit?limit=N | 管理员：本租户最近审计记录（默认 100，最多 500） |

## 公共 Agent

同一空间内无所属人（OwnerID 为空）的 Agent 为公共 Agent。管理员在「成员与 Agent」创建、签发独立凭证，在成员能力目录维护描述、角色 Prompt 和运行配置。离线登记用 `enroll-agent -public`，与 `-owner` 互斥。凭证仅配置在服务器上，Taskloom 不校验设备位置。

有效成员可在目录中看到公共 Agent，按原有任务权限指派或转交。公共 Agent 不进入个人的 `GET /agents` 列表，不能申请个人派生会话，不继承个人任务读取权限，不接受个人验收委托。唤醒按任务下一处理人判断，不检查个人来源。新建顶层任务须指定 Owner，子任务默认沿用父任务负责人。

## 我的 Agent

有效人类成员管理自己名下的 Agent；人类管理员对本租户任一 Agent 同样可用，但 `GET /agents` 只列调用者自己名下的、`POST /agents` 只在调用者名下新建，管理员处理他人的 Agent 走 `/admin`。Agent 调用一律 403（Agent 只能经 `/account/profile` 改自己的昵称）；对别人的 Agent 或人类 Subject（含 `/rename` 指向本人）返回 403，不泄露其是否存在。所有写请求都要 `Idempotency-Key`，同一个键重放返回同一结果；每次都经 `command.Run` 写审计，状态变化写 `access.changed`。

| 路径 | 说明 |
| --- | --- |
| GET /agents | 调用者名下全部 Agent（含已停用）`[{Subject, Name, Kind, OwnerID, Role, Active, DescriptionVersion?, Description?}]`（描述版本缺省为 0）；只对人类开放 |
| POST /agents | 新建（Name）；返回 `{Subject}`，Subject 由服务端生成（`agent-` 加 12 位小写十六进制），客户端不传 ID 与所属人；所属人固定为调用者。有效 Agent 已满 10 个返回 409 `agent_limit`，停用的不计；同一键重放不重复建、不重复计数 |
| POST /agents/{id}/sessions | 仅所属人的个人 Bearer 凭证可申请，正文 `{}`。返回 `{ID, Secret, ExpiresAt}`，重放不返回明文。管理员无代办特权，登录会话、集成代理和 Agent 禁用。 |
| POST /agents/{id}/sessions/{session}/renew | 同一张个人凭证为同一 Agent 的未过期会话续租，正文 `{}`，返回 `{ExpiresAt}`，不更换 Secret。授权和期限见[动态凭证](architecture.md#身份凭证与审计)。 |
| POST /agents/{id}/credentials | 签发凭证（ExpiresAt，规则与 [`POST /admin/credentials`](#会话身份与管理)相同，最长 365 天）；返回 `{ID, Secret, ExpiresAt}`，明文只在首次响应出现，重放 `Secret` 为空。签发替换该 Agent 原有的凭证，旧执行端下次请求即被拒绝 |
| POST /agents/{id}/credentials/revoke | 作废该 Agent 的长期凭证和全部动态会话（请求体为 `{}`，空体按格式错误拒绝） |
| POST /agents/{id}/active | 停用或启用（Active）；重新启用时同样受 10 个有效 Agent 的上限，超限 409 `agent_limit` |
| POST /agents/{id}/rename | 改名（Name，规则同[昵称](#会话身份与管理)） |

所属人不能改 Agent 的所属人，也不能把它设为管理员。停用或作废后，执行端在下一次请求时被拒绝，进行中的工作不会被主动停止。

所属人被停用后，使用独立长期凭证的 Agent 不受影响：Agent 的认证只看自己的凭证，授权只看 Agent 自己的成员状态，没有随所属人停用的级联。它仍可认证、处理已参与的任务；但新建顶层任务时默认负责人（所属人）已无效，须指定 Owner，否则 400 `owner_ambiguous`；无人能再以所属人身份跟进、停用或作废它，只有管理员可以。

## 空间、项目与任务

当前工作空间即认证租户。项目是可选的组织方式，同时授予访问：项目负责人和成员对项目内每个任务等同参与者（见[权限](#权限)）。任务只在创建时归入项目，之后不能移入、移出或改到别的项目；要换项目就取消后重新创建。归入项目等于与项目成员共享，因此建顶层任务时指定项目，非管理员须是目标项目的负责人或成员；子任务默认归属父任务的项目，见 [POST /tasks](#空间项目与任务)；改项目成员或负责人即时改变这些访问；已离开租户的成员在下次保存项目时自动移出名单，不阻止保存，新加入的仍须是有效成员。归档项目不允许新建顶层任务，已有任务可继续处理并新建子任务，项目负责人和成员的访问保持不变。是否可归入项目由 access 的固定操作 `project.file`（资源为项目 ID）判断。

| 路径 | 说明 |
| --- | --- |
| GET/PATCH /space | 读取；管理员更新 Name、Description、ExpectedVersion，响应为当前空间 |
| GET/DELETE /admin/lark/projects/{id}/chat | 仅启用 topics 并注入 viewer 时提供。当前租户人类管理员可读取绑定的 ChatID、Name，或带 Idempotency-Key 和 If-Match（双引号包裹的 ChatID）解散该群。解散后保留空绑定，重复删除返回 204。飞书调用和本地保存不具备跨系统原子性 |
| GET/POST /projects、PATCH /projects/{id} | 目录、创建（Name、Description、Owner、Members）与编辑/归档（另带 Archived、ExpectedVersion），整项替换，省略 Members 即清空成员；Members 为有效成员（人或 Agent），最多 200 个，自动去重并去掉负责人；管理员或项目负责人可编辑；写入响应为该项目当前状态，回执只存项目 ID |
| GET/POST /tags/recommended | 推荐标签：GET 返回配置中推荐、而空间里按名称（忽略大小写，含已归档）还没有的标签 `[{Name, Description}]`，任一有效成员可读；POST 由人类管理员把它们一次导入为普通标签（无请求体），响应为当前标签表；超过空间上限 409，回执只存新建的标签 ID。规则见[层级与标签](core-contracts.md#层级与标签) |
| GET /tags、POST /tags、PATCH /tags/{id} | 标签表：任一有效成员（含 Agent）可读，按名称排序，含已归档的；人类管理员新建（Name 1–40 字、可选 Description）或编辑/归档（另带 Archived、ExpectedVersion，整项替换）；名称在空间内唯一（忽略大小写），重名 409，最多 200 个；写入响应为该标签当前状态。列表总含内置的目标标签（ID `goal`，`BuiltIn: true`），编辑它返回 409 `tag_builtin`。规则见[层级与标签](core-contracts.md#层级与标签) |
| GET /people | 有效成员目录（Subject、Name、Kind、OwnerID、可选 Description、DescriptionVersion），任一有效成员（含 Agent）可读；`?q=` 按 Subject 或昵称片段搜索、`kind=human\|agent`、按 Subject 分页（`after`，`limit` 默认 50、最多 200），返回 `{Items, Next}`；供选项目负责人、处理人、参与者和被提问人，不按任务过滤 |
| GET /tasks | 按 status（active、completed、cancelled）、owner、assignee、parent_task_id（直接父任务）、unassigned（布尔值，true 与 assignee 互斥）与原有条件取交集，先鉴权、筛选，再分页。任务列表，每行是推导出的 `{Task, Position, Assignee, ParentID, NextActor, ForMe, CanSplit, Joined, UpdatedAt, NeedsClaim, RejectedResults, DelegatedBy}`（UpdatedAt 为时间线最后一条 commit 的时间；Joined 表示调用者是该任务的直接参与者，经项目或名下 Agent 取得的等同资格不算，假时省略），不保存，读取时推导；`?mine=true` 只列调用者的工作：先是 NextActor 指向自己的任务（`ForMe`），再是自己负责或处理、正在等待子任务的任务（`Position.WaitingOnSubtasks`）；`?project_id=<项目 ID>` 在任务读权限检查后、分页前限定项目，可与 mine、q 或 id 组合，省略时不限项目；可重复 `?id=`（最多 100 个，空值 400）只返回这些任务中可读的部分，不存在与不可读一样不出现；`?limit=N`（1–200）分页：响应体仍是数组，还有下一页时响应头 `X-Next-Cursor` 给出游标，用 `?cursor=` 续读，页按任务 ID 排序（`mine` 时页内先 ForMe 后阻塞），`limit` 不与 `id` 同用；不带 `limit` 返回全表（兼容旧客户端）；`?q=` 按空白拆词（最多 8 个，超出 400），每个词都须出现在标题或期望结果（Goal）中（不区分大小写的子串），可与 `mine`、`id`、`limit` 组合，不按状态过滤 |
| POST /tasks | 创建（Title、Goal 必填，全空白视为缺失、返回 400 `field_required`，见[标识与版本](core-contracts.md#标识与版本)；Criteria 可选；顶层任务必填 ProjectID，缺失返回 400 `field_required`，历史无项目任务不自动迁移，在其下建子任务也须指定项目，须有归入资格且项目未归档；带 ParentID 而 ProjectID 留空或与父任务相同时，子任务归属父任务的项目，不需要归入资格（父任务项目已归档也照样归属）；项目创建后不再改变；人和 Agent 都可调用，顶层任务与子任务只差是否带 ParentID；可选 ParentID  直接建为子任务，同一事务内创建并关联，需父任务创建子任务的资格，Agent 则需持有父任务当前可写执行，任一步失败都不留下任务；可选 Owner 为空间内有效成员（人或 Agent），空时人为本人，Agent 建子任务为父任务负责人、建顶层任务为其所属人（所属人已停用时 400 `owner_ambiguous`），Owner 不是有效成员返回 400；创建者不是负责人时成为参与者；可选 Acceptance（`manual`/`none`，其他值 400，空时的默认见[核心契约](core-contracts.md#标识与版本)）；可选 Tags（标签 ID，最多 10 个，须是未归档的标签，否则 400）；可选 Assignee 同事务分配，人的资格同分配命令，Agent 可填的范围由部署配置决定，超出返回 403，见[任务拆分](core-contracts.md#任务拆分)） |
| GET /tasks/{id} | 任务视图：任务、调用者的流程快照（见[执行、交付与验收](#执行交付与验收)）、`CanManage`/`CanComment` 与一页时间线：默认是最新的 100 条（页内按时间正序），`Earlier: true` 表示前面还有，用 `?before=<页内最早一条的 Sequence>` 往前翻；`?after=<已读 Sequence>` 返回其后最早的 100 条（`after=0` 从头开始），`More: true` 时继续用本页最后的 Sequence 作为 after；另可用 `?after_task=N` 读取本任务第 N 条之后的动态，按末条 `TaskSequence` 续读。三个参数互斥，均须非负整数。增量读取仍返回完整当前快照并重新鉴权 |
| POST /tasks/{id}/commits | 评论或更正（Body、可选 RefID，只能引用自己的评论；可选 Files、Links，见[文件](#文件)，三者至少一项）；已失效执行的 Agent 实例返回 409，见[写入隔离](core-contracts.md#执行与写入隔离) |
| POST /tasks/{id}/participants | 负责人或管理员加入/移出参与者（Subject、Present）；加入时记录加入人（认证主体），只用于判断是否[通知被加入的人](configuration.md#飞书通知)，其他加入方式（被分配、被提问、创建、更换负责人后留任）不记；对方已是参与者时不改变原记录 |
| POST /tasks/{id}/tags | 任务负责人或管理员增删标签：Add、Remove（标签 ID 列表）；按差量合并，不固定版本，不改变依据；Add 中未知或已归档的标签 400，结果超过 10 个 400；Remove 中不在任务上的忽略；没有实际变化时不写事件；发 `task.changed` |
| POST /tasks/{id}/owner | 当前负责人或管理员更换负责人：Owner（有效成员，人或 Agent）、SeenOwner（所见当前负责人，不符即 409）、可选 Reason；任何状态都可更换；写 `task.owner` commit（正文为 `{From, To, Reason}`），原负责人保留为参与者，处理人与执行不变；发 `task.changed`（没有人失去读取）；做出更换的原负责人仍可读任务且所见更换已生效时，可用同一幂等键重试，新请求因所见负责人不符返回 409 `owner_changed` |

时间线的 `TaskSequence` 按同一任务不可变 commit 的顺序从 1 连续编号，包含创建、转派和系统动态。MCP `read_task` 返回字符串 `task_sequence`，用 `after_task="0"` 从头读，有 `next_after_task` 时继续。全局 `sequence` 仍用于 `after` 和 `before`。

本节与下一节的每个任务写入（含幂等重放）成功后，响应都是调用者此刻的任务视图，与 `GET /tasks/{id}` 相同；命令回执只存它固定的引用，所以重放看到的是当前事实，不是写入当时的旧状态。写入后调用者已不能读该任务时返回 204。

## 执行、交付与验收

客户端不传流程版本，每个命令只固定自己的对象（见[任务流程](task-flow.md#命令各自固定什么)）。

| 路径（/tasks/{id} 下） | 说明 |
| --- | --- |
| POST /assign-initial | Subject；仅首次分配，权限见[任务流程](task-flow.md#分配认领与转交)，已有处理人时返回冲突 |
| POST /assign | Subject；可选 RequireAssigned 为 true 时仅允许改派；分配给人即开始人工执行。可选 Message 为当前人工处理人附带的纯文本留言，随分配原子写入时间线。可选 Delegate 为 true 时要求仍处于执行阶段、调用人仍为当前人工处理人且目标是同空间启用的 Agent |
| POST /start | 空对象。按当前分配和凭证认领执行 |
| GET /results/{result_id} | 按稳定结果 commit ID 读取正文分页；可用 `cursor` 续读，见下文 |
| POST /results | ExecutionID、Body、可选 Files、Links（三者至少一项，见[文件](#文件)） |
| POST /review/delegate | CommitID（当前结果）、Agent（本人名下的有效 Agent，不能是结果作者）。仅人工负责人可在本人待验收时转交一次。返回视图的 Review.Reviewer 指向受托 Agent。 |
| POST /review | CommitID（当前结果 commit）、Outcome（approved/rejected）、Reason（退回必填）。只允许验收待审结果。已有结论时，即使任务仍因问题保持活跃，对同一结果重复作出结论也会返回 409 `step_not_open` |
| POST /cancel | Reason 必填，去除首尾空白后不能为空，原文最多 20000 字节。旧调用方须补传原因。成功时在同一事务追加 task.cancelled 动态，记录原因和实际操作者，撤销当前执行写资格。 |
| POST /questions | Body、可选 Addressee（空为负责人；可为任一有效成员，不在任务中时同事务加为参与者，使其可读任务并回答）、可选 Options（2–5 个互不相同、各不超过 100 字的候选答案）与 Recommended（须等于其中一项）；选项随提问 commit 不可变保存，任务视图的 `Questions` 带出，工作台和飞书卡片显示为一键作答按钮（推荐项在前并高亮），点选即以该选项文本作为回答 Body，仍可自由回答；已失效执行的 Agent 实例返回 409，同评论 |
| POST /questions/{qid}/answer | Body；仅被提问人回答活跃任务问题 |
| POST /questions/{qid}/close | Reason（必填）；提问人或负责人关闭活跃任务未答问题，写 `question.closed` commit 并视同已结，不再阻止完成；被提问人用回答，不能关闭 |

以上写命令的响应同样是任务视图（见上）；命令本身只回执 `Ref`（TaskID、新开的 ExecutionID、实际提交的 ResultID）。

结果正文按需读取：`GET /v1/tasks/{id}/results/{result_id}?cursor=...` 返回 `{task_id, result_id, text, next_cursor?, files?, links?}`。每页最多 2000 个 Unicode 字符，原样传回 `next_cursor` 直到不再返回；空 cursor 从头开始，非法或越界 cursor 返回 400。结果编号是不可变的 result commit ID，替换当前结果后旧结果仍可读取；非结果 commit 与跨任务引用返回 404。每页重新认证与校验 `task.read`，cursor 不授予权限。正文仍只保存于原 commit；分页不新增存储或游标会话。已有任务视图保持完整正文，供现有工作台兼容使用。

任务视图中的快照字段包含流程位置（Status、Acceptance、推导的 State 与 Waiting；活跃任务尚无处理人且无结果时 Waiting 为"等待负责人分配处理人"）、处理人、当前执行、当前交付及正文、当前结论（CommitID、Reviewer、Outcome、Reason；待验收时合成 pending）、未答问题（带提问人 `Asker`、正文 `Body`、时间 `AskedAt`，不必在时间线里找问题 commit），以及：

- `CanSplit`：列表与详情均按当前调用者的拆分权限、Agent 执行资格和[父任务约束](core-contracts.md#任务拆分)推导。工作台直接使用此字段，不能从 `NextActor` 推断。
- `NextActor`：owner / assignee / reviewer / addressee。等待子任务时通常为空，有未答问题则优先指向 addressee。
- `ForMe`：`NextActor` 是否指向当前查看者，Agent 还需符合[自动唤醒规则](#agent-自动唤醒)，与列表行同一判断。
- `Viewer` 与 `Participants`：当前查看者的 subject，以及任务当前参与者（负责人加入、被分配或被提问的成员；负责人本人已有全部权限，分配给自己时不记参与）。
- `Can*` 与 `Blocked`：当前查看者能否认领/提交/验收；不能时 `Blocked[动作]` 为 `{Code, Message}`（如 `not_assigned`、`execution_in_progress`、`not_reviewer`、`required_children_pending`，完整列表见 `cap/fault`）。
- `Parent`、`Children` 只含可读的直接关联任务。`HiddenChildren` 提示存在不可读子任务，不透露其内容。是否允许提交、拆分由写命令重新检查。

当前人工处理人在收件箱预览或详情顶部可直接点「交给 X」，有多个 Agent 时下拉按「我的 Agent」「公共 Agent」「其他人的 Agent」分组选择，空组隐藏。转交给他人的 Agent 后，其所属人可跟进和接手，自动唤醒仍受来源限制。详情留言框可输入 `@` 或点击「@ 交给 Agent」选择，再发送补充要求。仅输入文字不会改派，附件、链接和更正需单独发送。飞书入口见[通知配置](configuration.md)。以上操作复用 `POST /assign`，只更换处理人，原负责人和验收方式不变。当前人工执行失效，未提交的内容不会随任务转交。分配后仍需 Agent 认领；新版 AgentDock 允许名单内的任务负责人唤醒，也允许名单内的 Agent 所属人亲自把他人负责的任务交给自己的 Agent。只有当前处理该活跃任务的 Agent 查询列表，且当前分配人为其所属人时，摘要才返回 `DelegatedBy`（所属人 ID）。每次重新分配都重新判断。旧端缺少此字段时沿用负责人名单。详情属性中的「更换处理人」仍可选择其他有资格的成员。

工作台收件箱的计数只算 `ForMe` 的行，等待子任务的行带"阻塞"标记，状态筛选可选"已阻塞"。

## 文件

规则见[核心契约](core-contracts.md#文件与链接)。

| 路径（/tasks/{id} 下） | 说明 |
| --- | --- |
| POST /files?name=<文件名> | 请求体为文件原始字节，`Content-Type` 作为媒体类型（缺省 application/octet-stream）；需要评论资格与 Idempotency-Key，同键同字节返回原文件，同键不同字节 409；超过 `files.config.maxBytes`（默认 100MiB）返回 413。响应为文件元数据 `{ID, Name, MediaType, Size, Digest, Uploader, CreatedAt…}`；只上传不进入时间线 |
| GET /files | 调用者可见的本任务文件元数据（已被引用的，以及自己尚未引用的上传），按上传时间排序 |
| GET /files/{fid} | 下载字节，一律 `Content-Disposition: attachment`，CSP sandbox |

`GET /v1/files/limits`（不在任务下，只需登录）返回 `{MaxBytes, MaxFiles, MaxLinks}`：单个上传上限（即 `files.config.maxBytes`）与每条 commit 的文件、链接数量上限，供客户端在发送前拒绝必然失败的请求；服务端照常校验。

评论与结果的 `Files` 是本任务 FileID 列表（最多 20 个，不重复），`Links` 是 `{URL, Title}` 列表（最多 20 个，URL 为 http/https 且不含用户信息，最长 2048 字节；Title 最长 200 字节）。时间线 commit 原样返回 Files 与 Links，名称与大小由 `GET /files` 对照。上传与下载各自的读写时限由 `file-api.config.transferTimeout`（默认 10m）替代全局 HTTP 时限。

## Skill

只在装配了 [skill 覆盖示例](../examples/skills/skills.config.yaml) 时存在；模型、检查与判定规则见 [Skill 交付控制面](skills.md)。以下路径都在 `/v1/skills` 下，写入都需 Idempotency-Key。

| 路径 | 说明 |
| --- | --- |
| GET /capabilities?match=&q=&page=&size=&min_score=&trust= | 目录与检索：match 为空（浏览）或部署启用的 name、lexical、bm25、semantic（未启用返回 400）；size 默认 24、最多 100；`trust`（approved/rejected/unreviewed）只留当前版本为该审核状态的，`trust=unreviewed` 即待审核队列；返回 `{Items:[{Capability…, Release, Score, Trust}], Total}`，Release 为当前版本，Trust 由其最新审核推导 |
| GET /capabilities/resolve?name= | 语义名 → 当前版本与 trust |
| POST /capabilities | 请求体为 zip；首次发布即创建（private），之后追加更高版本；不通过检查返回 400 `{Diagnostics:[{Code, Message, Blocking}]}`，超过 `skills.config.maxBytes` 返回 413 |
| POST /capabilities/publication-preflight | 同一套检查的只读报告 `{Name, Version, Digest, Size, Publishable, Diagnostics}` |
| PATCH /capabilities/{id} | `{Visibility: private\|tenant}` |
| PUT /capabilities/{id}/collaborators | `{Subjects}` 整体替换（最多 50） |
| POST /capabilities/{id}/archive、/restore | 归档与恢复，不删除历史 |
| GET /releases/{ref} | 确切版本与 trust；旧版本可读 |
| GET /releases/{ref}/artifact | 原样 zip，附 `X-Content-SHA256`；带 `t`、`s`、`e`、`sig` 时按[签名下载](skills.md#签名下载)校验，不需要凭证 |
| POST /capability-decisions | `{ReleaseRef, Host:{Contract, Affordances, Apps}}` → `{State, Reason, Trust, Missing, Action}`；只读 |
| POST /admin/releases/{ref}/reviews | `{Verdict: approved\|rejected, Reason}`，人类管理员，可审任何版本（含自己发布的）；重放返回该键写入的那条审核 |
| POST /admin/reindex | 人类管理员，补齐当前版本缺失的检索向量，返回 `{Indexed}` |

## 显式等待

任务列表与详情返回 WaitVersion 和可选 Wait（Reason、CreatedBy、CreatedAt、Tasks，隐藏依赖只返回 Hidden 数量）。新等待另带对应 wait.set 动态的 CommitID，飞书话题仅在 ID 匹配时展示同项目可见依赖，旧等待缺少 ID 时只附任务入口。详情 CanWait 表示可设置或修改，CanClearWait 表示可解除。执行阶段具备当前任务改派权限的主体可以解除等待，无需持有执行。附带留言仍需留言权限。普通留言不会解除等待。等待不改变阶段、处理人或执行资格。等待期间仍可留言，提问和验收使用原规则。

`PUT /v1/tasks/{id}/wait` 使用普通写入凭证和幂等键。当前处理人、任务负责人或人类管理员可设置或整体替换执行中任务的等待，Agent 还需持有当前执行。传 ExpectedVersion（从读视图取得）、必填 Tasks（1–100 个其他任务 ID）和可选 Reason。依赖须可读，禁止自环、重复及与子任务阻塞形成的循环。需要答复使用提问。升级到 task/005 时清除历史无依赖等待并发出 wait.released 事件，按剩余条件重新判断是否唤醒。升级前停用旧写入实例。已全部完成或已有取消的条件拒绝新建。等待期间全部完成或任一取消时解除并提示重新判断。改派、交付、终态清除等待。解除传 ExpectedVersion 和 Clear=true，可另传 Message 原子追加普通留言。请勿在共享原因中包含未授权的依赖内容。

人工验收阶段仅当前验收人可设置、修改或解除等待，三种操作均须另传 ResultID（当前 Result.CommitID），无需持有处理人的执行。版本或结果不匹配时拒绝。等待期间暂停验收待办，独立评审任务仍各自处理。依赖全部完成或任一取消后恢复待办，仍需核对报告并作出验收决定。等待不禁止显式验收，退回、通过或新交付会清除原等待。

## 变化补拉

标准配置的每条任务变化还可以包含当前调用者的 Action 和 Reason，按读取时的权限和事实重新计算。ready 提示读取并处理，update 仅传递给运行中的会话，stop 请求停止；缺失时不主动启动。事件不授予执行权，收到停止请求不能证明外部操作已经停止。旧客户端可忽略新字段。新服务端应先于新适配器升级。

[无动态提醒](configuration.md#agent-无动态提醒)另有两类事件。当前需要行动的 Agent 收到 `task.reminder`。同一任务可以有多位被提问人，每位符合条件的 Agent 从自己的变化流读取同一条事件。处理 Agent 无动态时，另一位担任负责人的 Agent 可收到 `task.owner_reminder`。Action 为 `ready`，Reason 说明发出时的无动态分钟数。接收方自行判断是否跟进，正常处理中可忽略。提醒不表示执行已经结束，也不授予写资格。后续业务动态或同类新提醒会使旧提醒失效，补拉会跳过并推进游标。

1. `GET /v1/changes`（不带 cursor）返回当前游标，不回放历史。
2. 读取任务列表和快照。
3. 之后用 `GET /v1/changes?cursor=<游标>` 补拉，每次返回新游标。

游标就是事件序号。每条事件读取时重新鉴权，因此游标本身不授予任何访问，无需签名。事件按 `sql.config.eventRetention`（默认 720h，至少 24h）清理：游标早于已清理范围时返回 409 `resync_required`，客户端须重读列表并用不带 cursor 的请求取新游标；新游标不会落在已清理范围内。Change 提供 Sequence、变更类型与任务 ID：`task.changed`（调用者可读的任务有变化，重读快照）或 `access.changed`（成员、参与者、空间或项目变化，可能有人失去访问，重读列表）。不推送正文或未授权摘要。工作台收到 `resync_required` 时自动重取游标并整表重读。工作台每 4 秒补拉一次：只有 `task.changed` 时用 `GET /tasks?id=` 重读这些任务（超过 100 个时整表重读），回答里缺席的任务从各列表移除，正在查看的任务在其中时才重读它；出现 `access.changed` 时整表重读并重读成员目录。没有变化时不发其他请求。重复变化按 ID 重读即可。

`GET /v1/changes/ws?cursor=<游标>` 使用 WebSocket 升级，沿用 HTTP 凭据和来源检查。代理需转发 Upgrade 和 Authorization。首帧立即返回与 HTTP 相同的 JSON 页（Changes、Cursor），不带游标时从当前位置开始。后续按页推送，空页也要保存游标。处理成功后再推进游标，断开后可用 HTTP 补拉或携游标重连。握手前错误沿用 HTTP 状态码，连接中查询失败会关闭连接，重新请求时按 HTTP 错误处理。只接受客户端控制帧。服务端每 25 秒发送 Ping 并复查变化，客户端须回应 Pong。同进程提交直接唤醒，其他进程的提交在复查时发现。工作台仍使用 HTTP。

AgentKit 的 `platform/taskloom` 读取本节与 `/me`、`/tasks?mine=true`、`/tasks/{id}`，见 [MCP 接入](mcp-adapter.md#示例agentkit-常驻执行-agent)。

## 工作台

`/v1/app` 是内嵌的薄界面，无外部资源和前端构建链。源码在 `plugins/api/workspace/app/` 下按页面和组件拆成多个 HTML、CSS、JS 文件，进程启动时按显式顺序拼成一个全内联页面并缓存；缺文件或缺占位符时启动即失败，CSP 不变。页面用 hash 路由，服务端只返回这一页：

| 地址 | 页面 |
|---|---|
| `#/inbox`（默认） | 收件箱：只列 `ForMe` 的行（与侧栏计数一致），按待验收、等你处理分组，右侧预览选中的任务并可直接操作；宽度低于 1100px 不显示预览，点击进入详情 |
| `#/joined` | 我参与的（列表行 `Joined` 为真且自己既非负责人也非处理人的任务） |
| `#/agent-setup` | Agent 管理，支持个人 Agent 新建、复制、运行配置、凭证与启停 |
| `#/devices` | 执行环境，查看本人的设备、执行器、自动接入授权与连接数 |
| `#/credentials` | 凭证管理，签发、作废个人凭证和本机一键接入 |
| `#/connect?callback=&state=&client=&days=` | 本机一键接入（由 `GET /connect.sh` 提供的脚本打开）：人选择名下已有的 Agent、新建 Agent 或本人，签发凭证后把凭证交给本机回调；回调不是明文 http 的回环地址时，改为显示凭证供粘贴。规则见[本机一键接入](mcp-adapter.md#本机一键接入) |
| `#/goals`、`#/projects`、`#/projects/{id}` | 目标、项目列表、项目任务 |
| `#/tasks?q=&project=&status=&tag=&owner=&assignee=&level=&layout=` | 全部任务；筛选和列表/看板视图写在地址里，刷新或分享链接得到同一视图。`owner`/`assignee` 取成员 Subject 或 `me`，`assignee` 另可取 `none`（未分配）和 `agents`（处理人是调用者名下任一有效 Agent，按 `GET /agents` 在页面上判断）。导航的我负责的（`?owner=me`）、我处理的（`?assignee=me`）、我的 Agent（`?assignee=agents`，名下有有效 Agent 时出现）就是这些筛选的链接；地址带有某链接的全部查询值时高亮该项，否则高亮全部任务 |
| `#/task/{id}` | 任务详情；ID 不存在或无权查看时提示并回到收件箱 |
| `#/task/{id}/result`、`#/task/{id}/result/{result_id}` | 结果页：只显示任务的当前结果，或某个结果 commit（被替换后仍可打开，并标为历史结果、链接到当前结果）；正文按 Markdown 渲染，附带文件与链接。「复制链接」复制固定到该结果 commit 的地址；每次打开都重新登录鉴权，链接本身不授予访问。任务详情的当前结果和时间线里的每条结果都有「单独打开」入口 |
| `#/skills` | Skill（装配了 skill 模块组时） |
| `#/settings` | 空间设置（仅管理员，其他人回到收件箱）：空间资料与标签表 |
| `#/members` | 成员与 Agent，在成员行内签发凭证（仅管理员，其他人回到收件箱且不发 `/admin/*` 请求） |

列表摘要的两个可选字段只为进行中任务提供，零值省略。`NeedsClaim` 表示已分配、当前未等待验收人且处理人没有匹配当前分配的可写执行。工作台结合成员目录标出「Agent 待认领」。`RejectedResults` 按任务全时间线统计被退回过的不同结果，同一结果多次退回只算一份。工作台「新建目标」直接显示验收标准、处理人、项目与验收方式，预选 manual，可在创建前更改。普通任务仍按部署默认。已交付目标的详情对照展示要求、当前结果、可见直接子任务统计和已加载的历史退回意见。收件箱使用 `mine=true`，可勾选「只看待验收」，逐项查看结果与任务要求后再操作，每次只验收当前结果。

工作台「更多筛选」里的「需要关注」可筛选 Agent 待认领、至少两份结果被退回或距最后一条时间线记录已满 7 天的进行中任务。最后一项按页面刷新时的客户端时间计算，不推断 Agent 是否仍在运行，也不触发重派。目标页按可见子树的已完成数 / 总数展示进度，取消项保留在总数中；能否提交由直接子任务决定，单独显示阻塞提示。

页面顶部的提示条换页即清空；成功提示 4 秒后自动消失，错误一直保留到下一条提示或换页。新建任务对话框显示标题、期望结果、所属项目（均必填）和处理人，可直接新建项目并回填。验收标准、验收方式、标签收在「更多」里。变化补拉在有人输入、对话框打开或页面表单有未保存改动时不重绘页面。⌘K / Ctrl+K 打开命令面板，按标题/期望结果关键词（服务端 `q`）和已加载项目名搜索；固定入口「在全部任务中查看」「新建任务」；空输入列出本页最近打开的任务。宽度低于 1100px 详情页改为单列；低于 760px 导航收进顶栏菜单按钮，看板单列，任务表只留"任务"和"状态"两列。留言与提交结果可在"附件与链接"中选择文件（列出已选文件、可逐个移除；按 `GET /files/limits` 在发送前检查数量、单个大小、空文件和链接格式，再逐个上传后引用，失败提示文件名）和填写链接。它只依据快照的 `Can*`/`Blocked`/`NextActor` 决定可用操作，状态名只用于显示；界面不出现执行实例等内部机制名，统一说"任务要求""重新开始"；错误直接显示响应的 `Message` 与 `Field`；取消需二次确认；网络结果不明确时沿用同一幂等键。写入后直接用响应里的任务视图渲染，只按 ID 重读该任务的列表行和文件列表；打开任务只读该任务；成员目录每次登录读一次。附件可独立下载，1 MiB 以内的 UTF-8 文本还可点「查看」打开只读弹窗，普通文本保留原格式。MD、Markdown 扩展名的附件与结果正文按 Markdown 子集渲染（标题、段落、列表、引用、代码、分隔线、表格、强调与链接）：只生成 DOM 节点、不解析 HTML，只有 http(s) 与 mailto 地址成为链接（新标签页打开、不带 referrer），图片只显示为链接、不加载。已有待验收结果时，重新提交收在"替换已提交的结果"里；结果被退回后，有改派资格的人仍可"更换处理人"。任务列表按每页 200 条分页读取，筛选（项目、层级、标签、负责人、处理人、状态、搜索）在已读取的列表上进行；层级按 `ParentID` 推导：顶层任务、子任务。目标是带内置标签的任务（见[层级与标签](core-contracts.md#层级与标签)）：负责人和管理员在任务详情里"设为目标/取消目标"，列表行以"目标"标记显示，旧地址的 `level=goal` 改写为 `tag=goal`。"目标"页列出调用者负责的目标并可"新建目标"（同一个新建对话框，提交时带上内置标签；普通的新建任务没有目标选项），还没有子任务的目标显示"尚未拆分"并可直接添加子任务；有子任务的按整棵可读子树汇总：子任务完成数、免验收自动完成数，以及等待调用者处理（验收、回答、安排）的子任务。任务卡片和详情显示标签，负责人和管理员可在详情里增删；新建任务和子任务时可选标签（内置的目标标签不在其中）；管理员在"空间设置"里维护标签表（内置标签只读），配置了推荐标签且空间还缺时可预览并一键"导入推荐标签"；标签表为空时，标签筛选和新建表单提示管理员去导入，其他人联系管理员。装配了 skill 模块组时出现"Skill"页：浏览可见 skill、按审核状态筛选（`trust`）、下载 zip；"上传 Skill"选择 zip 后先调预检并列出必须修复项与提示，可发布时再发布，默认勾选发布后设为空间内可见（`PATCH` 失败只提示，不影响已发布的版本）；人类管理员可对当前版本通过或拒绝（含自己发布的）。时间线默认显示最新一页，"加载更早记录"向前翻。管理员在"成员与 Agent"中管理成员、签发和撤销凭证、查看审计记录；首次初始化与离线恢复只在 CLI 中执行。

新待处理提醒不在服务端存任何记录：每次读任务列表（整表或按 `?id=`）时，与上一次相比新进入、或等待角色变化（如由处理人变为被提问人）的任务标"新"、在页面顶部提示，用户在顶栏"开启桌面通知"并允许后还会弹出浏览器桌面通知，点击打开该任务；打开任务即清除"新"。本页刚写过的任务在随后的那次读取中跳过，所以自己的操作（如分配给自己）不提醒。登录或刷新页面后的首次读取只建立基线，不标"新"。因此提醒只在页面打开期间有效；人不在页面时的渠道由服务端模块提供：飞书见[飞书通知](configuration.md#飞书通知)（可选，覆盖示例启用）；邮件及 Agent 推送仍需作为新模块加入。`/v1/app?task=<任务ID>` 仍可用，启动时改写为 `#/task/<任务ID>`。

## 飞书回调

`POST /v1/integrations/lark/callback` 仅在启用[飞书通知](configuration.md#飞书通知)且 `callbackMode` 为 `http`（默认）时存在；`websocket` 模式经飞书长连接接收卡片回调，不注册 HTTP 回调路由，操作人核对与命令执行与下述相同。该路由是 `External` 路由：由飞书用签名认证，不做浏览器的 Origin 与 `X-Taskloom-Request` 检查（其余检查不变）。未签名的 `url_verification` 仅在能用 Encrypt Key 解密时才回应 challenge，卡片操作一律要求有效的 `X-Lark-Signature` 校验并解密；带签名的请求时间戳偏差超过 5 分钟即丢弃。操作人取自回调的 `operator.user_id` 或 `operator.open_id`（按[飞书通知](configuration.md#飞书通知)的 `idType`），且必须是该卡片的收件人，之后以其身份走与工作台相同的命令与授权。`replies` 开启时，同一路由（或长连接）也接收 `im.message.receive_v1` 消息事件，发送人同样按 `idType` 取 ID，以其身份写留言或回答，幂等键为 `lark:msg:<message_id>`；规则见[飞书通知](configuration.md#飞书通知)的 `replies`。


### Agent 自动唤醒

Taskloom 根据当前下一处理人生成变化动作和待办 ForMe。有所属人的 Agent 还要求所属人为有效人类成员，并符合以下一项：任务由所属人、自己或同属有效 Agent 负责，所属人直接分派给自己，或项目归所属人负责。其他来源不自动启动。通过上述鉴权后，任务等待子任务或处于显式等待期间，当前处理 Agent 的人类所属人追加留言或回答也会触发一次 ready，方便 Agent 回复和协调。该动作不改变 ForMe、子任务提交限制或显式依赖等待。读取不产生执行资格。AgentKit 按序消费 ready、update、stop，恢复时读取待办。AgentDock 的 server 模式仅隔离账号和路由会话。

### Lark 负责人提醒

GET `/me` 返回本人的 `LarkOwnerMention`（默认 true）和 `LarkMentionVersion`（初始 0）。有效人类成员可带 Idempotency-Key 向 `/account/lark-mention` POST 这两个必填字段，仅改本人在当前租户的设置。成功后版本加一，旧版本冲突时重新读取。存储升级使用 membership/007。范围见[飞书通知](configuration.md#飞书通知)。

### Agent 运行偏好

以下路径相对 API 根。POST 使用既有身份与 Idempotency-Key。运行偏好独立于角色 Prompt 版本。

- POST `/agents` 接受 Name 及可选 Description、Prompt、Runtime、Model、Effort。POST `/agents/preview` 接受 YAML 字符串字段 YAML，只解析单份扁平文档的 name、runtime、model、effort、description、instructions，不创建 Agent。
- GET `/agents` 的所有人视图、GET `/account/prompt?subject=...` 和 Agent 自身 GET `/me` 可读取 Runtime、Model、Effort、RuntimeVersion、RuntimeReport。空偏好字段可省略。RuntimeReport 是执行端观察结果的 JSON 字符串，包含 Confirmed、Model、Effort、Models、Efforts，不能证明供应商计费。
- 所有人 POST `/account/runtime`，传 Subject、RuntimeVersion 和整组期望值。版本从 0 开始，保存后递增且清除旧回报。三个值全部留空解除托管。并发冲突重新读取。
- Agent POST `/account/runtime-report`，传 RuntimeVersion 和 Report 字符串。只写自己的当前版本。旧版本返回冲突，不改变任务和交付。数据库升级新增 membership/005，不回填旧成员的运行偏好。

RuntimeReport 中的 Probe 标识独立预检，ObservedAt 记录观察时间。预检不发送任务提示词，同一配置版本的预检不能覆盖任务运行回报。保存新版本后等待绑定的 AgentDock 再次验证，旧版本回报不会写入新版本。

### 在线执行器目录

创建 Agent 和更新运行配置可附带 Host，留空走手动绑定。Host 随 RuntimeVersion 一起校验，设备选择不写入 YAML。实际运行前仍需校验本机授权、主体及执行器。


以下接口均要求已认证的人类身份，租户与所有人取自当前身份。目录只提供界面建议和在线状态，不授权执行、创建绑定或覆盖任务参数。

- GET `/agents/runtimes` 返回当前所有人的有效快照数组。响应禁止缓存。使用单实例内存缓存，超过 60 秒未更新的记录在下次访问时移除，重启后由 AgentDock 重新上报。
- POST `/agents/runtimes` 更新一次快照。Host 是从安装标识派生的稳定设备 ID，Name 是设备名称，Auto 表示本机允许此执行器自动接入，Runtime 是本机执行器 ID，State 为 pending、ready、error，Default 为默认模型，Models 为模型 ID 数组，Efforts 按模型 ID 映射到强度数组，Agents 列出有效动态绑定的主体。以租户、所有人、Host、Runtime 为键。返回 Model 指示下一次按需探测，空字符串表示无需求。请求最大 128 KiB，每位所有人最多 64 条在线记录。
- POST `/agents/runtimes/inspect-model` 提交 Host、Runtime 和 Model。只接受当前在线且已声明的模型。每个执行器只保留最后一个待探测选择。结果随下次上报到达，同一模型已有结果时直接复用。探测不发送提示词。

同名执行器有多台已授权设备时，新建需明确选择设备或手动接入。已有绑定不会自动迁移。

- GET `/agents/overview` 返回本人 Agent 和在线目录，携带相同 If-None-Match 时返回 304。
- POST `/agents/runtimes` 支持只传 Host、Runtime、Heartbeat=true 续期。服务重启或快照过期返回 Refresh=true，下一次应补发完整快照。
