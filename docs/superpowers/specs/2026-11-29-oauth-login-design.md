# 通用 OAuth 2.0 登录设计

日期：2026-11-29　状态：已确认　取代：[飞书企业账号登录设计](2026-11-28-lark-login-design.md)（方案 A，已弃用）　依赖：[身份昵称](2026-11-28-display-name-design.md)（已合并）

## 意图

最初的需求是让**指定的一个飞书企业**里的员工直接用飞书账号登录工作台，不用管理员逐个建号、发密码。用户于 2026-11-29 改为先支持标准认证协议，飞书只是其中一个按配置接入的登录来源；以后接 Google 或公司 SSO 时不用再写新模块。

核实结果（飞书开放平台文档，2026-11-29）：
- 飞书**不是**标准 OIDC 提供方：
  - `/.well-known/openid-configuration` 返回 404；
  - 文档中没有 `openid` scope，也没有 ID Token / JWKS。
- 飞书的授权码流程是标准 OAuth 2.0：
  - `POST https://accounts.feishu.cn/oauth/v3/token` 写明遵循 RFC 6749；
  - 支持表单参数和 PKCE。
- 用户信息接口 `GET https://open.feishu.cn/open-apis/authen/v1/user_info` 是飞书自己的格式：
  - 返回 `{code, msg, data:{…}}`；
  - `data` 中有 `open_id`、`union_id`、`user_id`、`tenant_key`、`name`；
  - `user_id` 需要权限 `contact:user.employee_id:readonly`；
  - 邮箱和手机号未经验证，文档明确不建议用作登录标识。

因此用户选择**通用 OAuth 2.0，并用配置描述用户信息的字段映射**，不做严格 OIDC。

## 目标 / 非目标 / 反目标

- 目标：
  - 一个通用登录模块，可同时配置多个登录来源；
  - 浏览器“用 X 登录”；
  - 只放行满足配置条件的外部账号（例如某一个飞书企业、某个 Google Workspace 域名）；
  - 首次登录自动开通为普通成员；
  - 之后同一外部账号总是登录到同一个 Taskloom 身份；
  - 外部姓名作为初始昵称。
- 非目标：
  - OIDC 的 ID Token 校验、自动发现；
  - 同步通讯录、部门、离职；
  - 把已有密码账号和外部账号合并；
  - Agent 用外部账号登录（Agent 仍用签发凭据）；
  - 一个登录来源对应多个 Taskloom 空间；
  - 外部昵称持续同步；
  - 刷新 token。
- 反目标（技术上能用，但算失败）：
  - 不满足条件的账号（其他企业、个人账号）能进入空间；
  - 外部登录自动获得管理员；
  - 改变会话模型、权限判断，或另建一套凭据；
  - 在 SQL 事务内调用外部服务；
  - 外部 token 或 client secret 落库、进日志或进审计；
  - 外部账号能用密码登录，或密码账号能冒用外部身份。

## 约束

- 会话沿用现状：
  - 登录成功签发 1 小时 `Session=true` 凭据，用 HttpOnly、SameSite=Strict 的 Cookie 持有，登出时吊销；
  - 参考 `plugins/security/passwords.go` 的 `Login` 和 `plugins/api/workspace/authentication.go`。
- 主体为 `Tenant/ID/Kind/OwnerID/Name`。
- 现在的密码账号 ID 没有任何字符限制。
- 未配置 `loginTenant` 时，登录空间按 `SingleLoginTenant` 规则确定（`cap/identity`）。
- 可信主体由认证产生；事务内不调用远端；不记录明文凭据；只存能核实的事实。
- 两层配置：base 不预置这个模块；密钥由 `config.yaml` 提供，不做隐式环境变量插值。
- HTTP 模块实现 `cap/httpapi.Module`（`Routes() []Route`）；插件间只经 Deps 注入接口。
- 密码登录保留：初始化、离线恢复和管理员仍可使用。

## 方案

| 方案 | 做法 | 取舍 |
|---|---|---|
| A 飞书专用模块 | 飞书授权、企业校验写在代码里 | 最直接，但每加一个来源要写一个模块；已弃用 |
| B 严格 OIDC | discovery 加 ID Token 校验 | 最标准，但接不了飞书 |
| **C 通用 OAuth 2.0 + 字段映射**（选定） | 授权码 + PKCE 换 token，再调用户信息接口；取哪个字段、放行条件都由配置给出 | 飞书、Google、多数企业 SSO 都能接；代价是映射不是标准的一部分，配错字段会导致放行错误，需要部署者负责 |

用户选 C。

## 设计

### 协议（代码写死，只按标准走）

1. 登录页通过 `GET /v1/session/providers`（无需登录）取得 `[{ID, Label}]`，为每个来源显示一个“用 Label 登录”按钮，指向 `GET /v1/session/oauth/{id}`。没有配置来源时返回空数组，不显示按钮。
2. 发起授权 `GET /v1/session/oauth/{id}`：
   - 只生成一个随机 PKCE `code_verifier`，`state` 取 `base64url(sha256(verifier))`，与 S256 的 `code_challenge` 是同一个值；
   - verifier 写入一个短期 Cookie：10 分钟，HttpOnly，SameSite=Lax，作用路径限于 `/v1/session/oauth/`。用 Lax 是因为回调是从外部站点跳回来的，Strict Cookie 不会被带上。
   - 302 到 `authURL`，参数为 `response_type=code`、`client_id`、`redirect_uri`、`scope`（空格分隔）、`state`、`code_challenge`（S256）、`code_challenge_method=S256`。
   - 未知的 `{id}` 返回 404。
3. 回调 `GET /v1/session/oauth/{id}/callback?code&state`：
   - 由 Cookie 中的 verifier 重新算出 state，与回调参数比较。Cookie 一次性使用，无论成败都清除。不匹配、缺失、带 `error` 参数时都视为失败。
   - state 本来就出现在地址栏里，verifier 不离开 Cookie 和 token 请求，因此只存一个值不降低安全性（设计者决定）。
4. **事务外**换取 token：
   - 向 `tokenURL` 发表单 POST：`grant_type=authorization_code`、`code`、`redirect_uri`、`client_id`、`client_secret`、`code_verifier`；
   - 从 JSON 响应顶层取 `access_token`，非 2xx 或没有 access_token 即失败；
   - 然后带 `Authorization: Bearer <access_token>` GET `userinfoURL`，响应须为 JSON 对象。
   - 外部调用设置超时，响应体限制大小。
   - token 只存在于这次请求的内存中，不落库、不记日志。
5. 按配置从用户信息中取值（见下文“字段映射”）：
   - `require` 中的每一项都必须相等；
   - `subject` 必须是非空字符串。
   - 任一项不满足即失败。
6. 调用 `ExternalLogin`（见下文），在一个事务内完成解析或开通、成员检查、签发会话和审计。
7. 回调成功后：
   - 设置会话 Cookie，属性与密码登录相同；
   - 返回一个极小的 HTML 页面，由页面再跳转到 `/v1/app`。不用 302，是因为在跨站发起的重定向链中，Strict Cookie 在第一次加载 `/v1/app` 时不会被发送。

失败时一律跳回 `/v1/app` 并显示统一提示“外部登录失败或无权访问”，不区分具体原因。

失败原因的记录（设计者决定）：
- 在 `ExternalLogin` 之前失败的（state、换 token、用户信息、`require`、subject），只写结构化日志（slog），内容包括来源 id 和原因类别，不写 SQL 审计。
  - 理由：此时还没有可信的 Tenant/Subject；回调端点无需登录，每次匿名失败都写一行审计，等于允许外部刷库；这类记录也没有读取方。
- `ExternalLogin` 内部因停用或非 human 被拒的，按密码登录现有做法处理。
- 日志中不记 token、code 或用户信息原文。

### 字段映射

- `subject`、`name` 和 `require` 的键都是用户信息 JSON 中的点路径，例如 `data.user_id`。只支持对象字段逐级访问，不支持数组下标、通配或表达式。
- `require` 的值一律是字符串。比较时，JSON 字符串原样比较，布尔值转成 `true`/`false` 后比较（Google 的 `email_verified` 是布尔值）；数字、对象、数组、缺失或 null 都视为不满足。
- `name` 可选：取不到值或校验不通过（`domain/security.ValidName`）时不设昵称，不影响登录。

### 身份映射与来源区分（不建绑定表、不存来源字段）

- subject 只接受字符串：飞书的 `user_id` 和 Google 的 `sub` 都是字符串，不为尚不存在的来源支持数字（设计者决定）。
- 派生出的完整 Subject 是否满足主体 ID 的长度和字符要求，只由 `ExternalLogin` 判断；OAuth 模块不重复检查，被拒即按登录失败处理。
- Subject 是确定性派生的：`<来源 id>:<subject 值>`，例如 `lark:ou_123`。同一外部账号每次都得到同一个 Subject，所以不需要“外部账号 → 主体”的绑定表。
- 来源 `id` 须匹配 `^[a-z][a-z0-9-]{0,31}$`，且在配置中唯一。改名等于换了一批身份，部署者需自行负责。
- **新规则：密码账号的 ID 不能含 `:`。**
  - 管理员 `CreateUser`、初始化 `Bootstrap` 拒绝含 `:` 的用户名；
  - 含 `:` 的主体不能设置或修改密码（`SetPassword`、`ChangePassword` 拒绝）。
  - 这条判断在 `domain/security` 中写成一个函数，供密码模块和 OAuth 模块共用。
- 离线恢复 `Recover` 遇到含 `:` 的主体（用户 2026-11-29 决定）：
  - 只把它重新启用并设为管理员，撤销它已有的凭据，写审计 `identity.recover`，**不设密码**；
  - 此时不要求、也忽略恢复密码参数；
  - 这个人之后仍用外部来源登录。
  - 这样全员都用外部登录的空间，在所有管理员失效时也能离线恢复，且外部账号依然不能用密码登录。
- 由此，外部身份只能经外部来源实时核实后登录，离开企业后无法再用密码进入；外部账号也不会落进密码账号。
- 兼容性：已有的、ID 含 `:` 的密码账号仍可以用原密码登录，但以后不能再设置或修改密码。实施时要在 `docs/api.md` 写明。
- Agent 的 ID 不受这条规则限制。外部登录遇到同 ID 的非 human 主体时一律拒绝，见下文。

### `ExternalLogin` 窄能力

- `cap/security` 增加 `ExternalLogin(ctx, ExternalLoginInput{Subject, Name}) (Issued, error)`。只有 OAuth 模块消费它，不直接暴露给 HTTP。
- 租户一律按 `SingleLoginTenant` 确定，不可配置（实施审阅后决定，2026-11-29）：开通会建主体，如果允许配置租户，配错的名字会凭空建出一个新租户，并让单租户部署的密码登录全部失效。多租户数据库因此拒绝外部登录，需要时再按真实需求加回。
- 在一个事务内依次：
  - 按 Subject 解析主体。不存在时创建 human 主体（`Name` 为初始昵称，校验不通过则为空），设为 `member`、`Active`，并写审计 `identity.create`。
  - 存在但不是 human、或成员已停用时拒绝，不会自动重新启用。
  - 签发 Session 凭据，写审计 `identity.login`。
- 已有主体登录时**不**更新昵称，昵称由本人或管理员修改。
- 不走 `command.Run`：登录不是客户端幂等命令，与密码 `Login` 一致。
- 并发首次登录不需要冲突重试：写事务开始时都要拿同一把协调锁，后到的一方读到先到者已开通的主体，只签发会话。
- 审计不另记来源：来源可从 Subject 前缀推导。
- 首次开通写一条 `access.changed` 事件，使已打开的工作台重读成员目录。

### 模块与配置

- 新插件 `identity/oauth`，放在 `plugins/` 下（kind 名由实现者定）。它直接实现 `httpapi.Module`，提供上述三个路由；Deps 只需 `ExternalLogin`。
- 会话 Cookie 必须和密码登录用同一个名字、同一组属性。
- 配置（只来自 `config.yaml` 覆盖，不进 base 默认图）：

```yaml
- id: oauth-login
  use: identity/oauth
  config:
    providers:                     # 列表整体替换，沿用两层合并规则
      - id: lark                   # Subject 前缀与路由段
        label: 飞书
        clientID: cli_xxx
        clientSecret: xxx
        authURL: https://accounts.feishu.cn/open-apis/authen/v1/authorize
        tokenURL: https://accounts.feishu.cn/oauth/v3/token
        userinfoURL: https://open.feishu.cn/open-apis/authen/v1/user_info
        scopes: [contact:user.employee_id:readonly]
        redirectURL: https://taskloom.example.com/v1/session/oauth/lark/callback
        subject: data.user_id
        name: data.name
        require:
          data.tenant_key: "<企业 tenant_key>"
```

- 构建时校验：
  - 必填 `id/label/clientID/clientSecret/authURL/tokenURL/userinfoURL/redirectURL/subject`；
  - URL 必须是 https，只有回环地址可用 http（供本地测试）；
  - `id` 合法且唯一。
- 不强制要求配置 `require`：一个提供方本来就只服务一家企业时（例如飞书企业自建应用），这层检查是第二道防线，不是唯一防线。但示例和文档要明确推荐配置。
- 新增 `examples/login/oauth.config.yaml`，作为能真实构建的覆盖示例（`examples/flows/` 只放流程示例，见 AGENTS.md），内容为上面的飞书配置。文档另给一个 Google 片段：`subject: sub`、`name: name`、`require: {hd: example.com, email_verified: "true"}`，`userinfoURL` 为 `https://openidconnect.googleapis.com/v1/userinfo`，scope 为 `openid email profile`。
- 不限流（用户 2026-11-29 决定）：
  - 密码登录限流是为了防止猜密码；外部登录没有可猜的东西，因为授权码由外部来源签发，state 绑定在发起者自己的 Cookie 上。
  - 伪造回调最多换来一次被外部来源拒绝的换 token 请求，外部来源自有限流。

### 前端

- 登录页加载时读取 `/v1/session/providers`，有来源时显示对应按钮。
- 失败跳回时（例如 `/v1/app?login=failed`）显示统一提示。
- 首次开通后的昵称就是外部姓名，本人可以在账号区修改。

### 文档同步

把权威描述“浏览器只能用密码登录”改掉，其他地方链接到新的描述：
- `docs/api.md`：认证段、会话表加三个路由，写明密码账号 ID 不能含 `:` 和已有账号的兼容说明；
- `docs/architecture.md`：身份段；
- `docs/configuration.md`：新节点；
- `docs/development.md`：启用步骤，以及“本地无法验证真实外部来源”的验证范围说明。

### 验证

- 单元或集成测试，用假的 OAuth/用户信息 HTTP 服务（`httptest`）覆盖：
  - state 缺失、不匹配，或回调带 `error`；
  - PKCE `code_verifier` 被正确发送；
  - `require` 不满足（不同的 tenant_key）、字段缺失或为 null；
  - 布尔值的比较，以及数字 subject 被拒；
  - subject 缺失；
  - 首次开通：human、member、Active、昵称来自 `name`、写 `access.changed`；
  - 再次登录得到同一 Subject，且不覆盖已修改的昵称；
  - 停用成员被拒；
  - 同 ID 的 Agent 或其他非 human 主体被拒；
  - token 或用户信息接口失败（非 2xx、非 JSON、超时）时不留下任何主体、成员或会话记录；
  - 并发首次登录只开通一次；
  - 密码建号拒绝含 `:` 的 ID，`lark:*` 不能设置或修改密码；
  - 离线恢复 `lark:*`：恢复为有效管理员，但没有密码（密码登录失败），之后外部登录得到管理员身份；
  - 未知来源 404，`providers` 只列出已配置的来源。
- `sh scripts/check.sh all`、`sh scripts/check.sh race`。
- 真实飞书应用的联调由用户在 SIT 环境完成；本地测试不代表联调通过。

## 留给实现者

- 插件 kind 名与包结构；会话 Cookie 写法是抽到 `runtime/httpx` 还是复制一份（属性必须一致）；
- 外部调用的超时与响应体上限的具体数值；
- 审计中失败原因类别的命名；
- 登录页按钮的样式。
