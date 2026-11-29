# 通用 OAuth 2.0 登录 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 让浏览器用户通过按配置接入的 OAuth 2.0 登录来源（首个为飞书）登录 Taskloom：首次登录自动开通为普通成员，此后同一外部账号总是落到同一身份。

**Architecture:** 新插件 `identity/oauth` 实现 `httpapi.Module`，负责授权码 + PKCE 流程、换 token、读用户信息、字段映射和放行条件，全部在事务外完成。之后调用 `cap/security` 新增的窄能力 `ExternalLogin`，由 `commands/security` 在一个事务内解析或开通主体、检查成员、签发会话并写审计。外部身份的 Subject 为 `<来源 id>:<外部 ID>`；密码账号的 ID 不能含 `:`，由此区分来源。

**Tech Stack:** Go 1.27、PluginKit、GORM（SQLite/MySQL）、`net/http`、`httptest`；不引入 `x/oauth2`。

**Spec:** [docs/superpowers/specs/2026-11-29-oauth-login-design.md](../specs/2026-11-29-oauth-login-design.md)

## Global Constraints

- 外部登录的 Subject = `<provider id>:<subject 值>`。provider id 须匹配 `^[a-z][a-z0-9-]{0,31}$`，并在配置内唯一。
- 密码账号的 ID 不能含 `:`。
  - `CreateUser`、`Bootstrap` 拒绝含 `:` 的 ID；
  - `SetPassword`、`ChangePassword` 拒绝含 `:` 的主体；
  - 已有含 `:` 的密码账号仍可用原密码登录。
- `Recover` 遇到含 `:` 的主体：重新启用并设为 admin，撤销凭据，写审计 `identity.recover`，**不设密码**，忽略密码参数。
- 事务外调用外部服务。token、code、client secret、用户信息原文都不落库，也不进日志或审计。
- 授权请求始终带 PKCE S256；换 token 用表单提交（client_secret_post），从 JSON 顶层取 `access_token`；用户信息带 `Authorization: Bearer` 请求。
- 字段映射只支持点路径。`require` 的值一律是字符串：JSON 字符串原样比较，布尔值和数字转成文本后比较，缺失或 null 视为不满足。数字 subject 用 `json.Number`，只接受整数。
- 外部 `name` 只作为首次开通时的初始昵称：用 `domain/security.ValidName` 校验，不合法就置空；已有主体登录时不更新昵称。
- 首次开通：human、`member`、Active，审计 `identity.create` 加 `identity.login`，写 `access.changed` 事件。
- 已存在但不是 human、或成员已停用时拒绝，不自动重新启用。
- state Cookie 有效 10 分钟，HttpOnly、SameSite=Lax、一次性；回调成功后返回 HTML 中转页，不用 302。会话 Cookie 与密码登录完全一致。
- 失败一律跳回 `app?login=failed`。在 `ExternalLogin` 之前的失败只写 slog（来源 id 和原因类别），不写审计。
- 限流：发起和回调两个端点合计，按 IP 每分钟 200 次。
- URL 必须是 https，只有回环地址可用 http。
- base.yaml 不加入这个模块；配置只放在覆盖文件里。

## Review Focus

1. **代理或回环地址下的 Cookie**：本地 http 时 state Cookie 和会话 Cookie 都不带 Secure，部署在 https 时都带。回调能读到 state Cookie（路径匹配）。
2. **并发首次登录**：两个回调同时为同一个新外部账号开通，结果只有一个主体、一条成员记录，两边都拿到会话。SQLite 测试要真的并发。
3. **外部来源返回的异常数据**：超大响应体、非 JSON、`data` 是数组、subject 是浮点数或超长、subject 含 `*` 或换行，都应失败，并且不调用 `ExternalLogin`。
4. **重放回调**：同一个 `code` 和 `state` 再次回调时，state Cookie 已经清除，应当失败。
5. **外部账号在工作台里不出现改密码入口**：本人和管理员都看不到；即使绕过界面直接调用接口，也会被服务端拒绝。

---

### Task 1: 密码账号与外部账号的边界

**Files:**
- Create: `domain/security/subjects.go`, `domain/security/subjects_test.go`
- Modify: `plugins/security/passwords.go`（`CreateUser`、`SetPassword`、`ChangePassword`），`plugins/security/service.go`（`Bootstrap`、`Recover`），`cmd/taskloom-admin/main.go`
- Test: `plugins/workspace/external_login_test.go`（新建，复用 `fixtureWithStore`），`cmd/taskloom-admin/main_test.go`

**Interfaces:**
- Produces（在 `domain/security` 中）：
  - `func External(subject string) bool`：主体 ID 含 `:` 即为外部身份。
  - `func ValidSubject(subject string) bool`：规则与 `plugins/security` 的 `valid` 相同，即 1–128 字节、无首尾空白、不含 `\x00\n\r*`；`valid` 改为调用它。

- [ ] **Step 1: 写失败测试**
  - `TestExternal`：`External("lark:ou_1")==true`，`External("alice")==false`，`External(":")==true`。
  - `TestValidSubject`：
    - `"lark:u1"` 合法；
    - `""`、`" a"`、`"a*"`、`"a\nb"`、129 字节的字符串不合法。
  - `TestPasswordPathsRejectExternalSubjects`，分以下几种情况：
    - `CreateUser` 建 `"lark:x"` → `fault.Input` code `invalid`，field `Username`；
    - `Bootstrap` 建 `"lark:x"` → error；
    - 管理员 `SetPassword` 给 `"lark:x"`（先用 `Recover` 准备一个外部主体）→ field `Subject`；
    - 外部主体本人 `ChangePassword` → field `Subject`。
  - `TestRecoverExternalSubjectRestoresAdminWithoutPassword`：
    - 准备：通过 Task 2 之前就能用的 `Principals.CreatePrincipal` 写入 `lark:ou_1`；如果 fixture 拿不到 store，就在测试里用 `db.Do` 直接写；成员设为停用的 member。
    - 执行 `Recover(AdminInput{Subject:"lark:ou_1", Password:""…})`。
    - 期望：`GetMember` 为 admin 且 Active；`PasswordHash` 为空或 `ErrNotFound`；审计中有 `identity.recover`。
  - `TestRecoverExternalNeedsNoPassword`（在 CLI 测试里）：`recover -subject lark:ou_1`，不带 `-password-stdin`，退出码 0，输出包含 `sign in with the external provider`。
- [ ] **Step 2: 运行**
  - 命令：`go test ./domain/security/ ./plugins/workspace/ ./cmd/taskloom-admin/ -run 'External|Recover'`
  - Expected：FAIL（`External` 未定义）。
- [ ] **Step 3: 实现**
  - 加上 `External`。
  - 四个密码入口在算 KDF 之前先检查（`CreateUser` 用 `Username`，其余用 `Subject`），返回 `fault.Input(fault.CodeInvalid, <字段>)`。
  - `Bootstrap` 返回普通 error。
  - `Recover`：
    - 只有非外部主体才计算 `passwordHash(in.Password)`；
    - 外部主体跳过 `SetPasswordHash`，其余步骤不变。
  - CLI：mode 为 recover 且 `domain.External(*subject)` 时：
    - 不要求 `-password-stdin`、不读 stdin；
    - 成功时输出 `administrator restored; sign in with the external provider`。
- [ ] **Step 4: 运行同上命令**
  - Expected：PASS。
  - 再跑 `go test ./plugins/... ./cmd/...`，Expected：PASS。
- [ ] **Step 5: 提交** `feat(security): reserve ":" subjects for external identities`

### Task 2: `ExternalLogin` 能力

**Files:**
- Modify: `cap/security/security.go`, `plugins/security/service.go`（或新建 `plugins/security/external.go`）
- Test: `plugins/workspace/external_login_test.go`

**Interfaces:**
- Consumes: `domain/security.External`, `ValidName`
- Produces（在 `cap/security` 中）：
  ```go
  // ExternalLogin admits a person an external provider has just verified.
  type ExternalLogin interface {
      ExternalLogin(ctx context.Context, value ExternalLoginInput) (Issued, error)
  }
  type ExternalLoginInput struct{ Tenant, Subject, Name string }
  ```
  `*security.Service` 实现这个接口。

- [ ] **Step 1: 写失败测试**（都在 `external_login_test.go`）
  - `TestExternalLoginProvisionsMember`：
    - 输入 `{Tenant:"t", Subject:"lark:ou_1", Name:" 张三 "}`，返回 Secret；
    - 用这个 Secret 调 `Viewer` 得到 `Subject:"lark:ou_1"`、`Name:"张三"`、`CanAdmin:false`；
    - 变化流里有 `access.changed`；
    - 审计中先后有 `identity.create` 和 `identity.login`。
  - `TestExternalLoginKeepsEditedName`：首次开通后改名为 `"小张"`，再用 `Name:"张三"` 登录，名字仍是 `"小张"`。
  - `TestExternalLoginInvalidNameIsDropped`：`Name` 为 65 个字符，开通成功，昵称为 `""`。
  - `TestExternalLoginRejects`，分以下情况：
    - 主体不含 `:` → `identity.ErrUnauthenticated`，并且不产生任何主体；
    - 成员已停用 → `ErrUnauthenticated`，且成员仍为停用；
    - 同 ID 的 Agent（用 `Create` 建 `"lark:bot"`，kind agent）→ `ErrUnauthenticated`；
    - `Tenant:""` 且库中只有一个租户时成功（走 `SingleLoginTenant`）。
  - `TestExternalLoginConcurrentFirstLogin`：
    - 8 个 goroutine 同时以 `lark:ou_9` 登录，全部成功；
    - `ListActiveMembers` 中 `lark:ou_9` 只有 1 条；
    - 用 `-race` 运行。
- [ ] **Step 2: 运行**
  - 命令：`go test ./plugins/workspace/ -run ExternalLogin`
  - Expected：FAIL（方法不存在）。
- [ ] **Step 3: 实现 `func (s *Service) ExternalLogin(ctx, in capsecurity.ExternalLoginInput) (capsecurity.Issued, error)`**
  - `!domain.External(in.Subject) || !valid(in.Subject)` 时返回 `ErrUnauthenticated`。
  - `Tenant` 为空时用 `SingleLoginTenant`。
  - 事务体：
    - 用 `Resolve` 解析主体；遇到 `fault.ErrNotFound` 时执行 `CreatePrincipal`（human，Name 为 ValidName 的结果）、`SetMember` 设为 member 且 Active、写审计 `identity.create`（Subject=Resource=新 ID，`Reason: "external"`）、写 `AppendEvent` access.changed。
    - 然后执行与 `Login` 相同的 human、Active 和角色检查，签发 Session 凭据，写审计 `identity.login`。
  - 如果 `Transactions.Do` 返回 `fault.ErrConflict`，**重跑整个事务一次**（第二次会解析到已有主体）。
  - 签发和审计部分与 `Login` 共用一个私有 helper，避免复制代码。
- [ ] **Step 4: 运行**
  - 命令：`go test -race ./plugins/workspace/ -run ExternalLogin`
  - Expected：PASS。
- [ ] **Step 5: 提交** `feat(security): admit externally verified people`

### Task 3: 来源配置与字段映射（纯函数）

**Files:**
- Create: `plugins/identity/oauth/config.go`, `plugins/identity/oauth/mapping.go`, `plugins/identity/oauth/config_test.go`, `plugins/identity/oauth/mapping_test.go`

**Interfaces:**
- Produces:
  ```go
  type Provider struct {
      ID, Label, ClientID, ClientSecret            string
      AuthURL, TokenURL, UserinfoURL, RedirectURL  string
      Scopes                                       []string
      Subject, Name                                string            // dotted paths
      Require                                      map[string]string
  }
  type Config struct {
      Tenant    string     `json:"tenant"`
      Providers []Provider `json:"providers"`
  }
  func (c *Config) Validate() error
  // identify returns the external ID and display name, or a failure reason.
  func identify(p Provider, userinfo []byte) (subject, name, reason string)
  ```
  JSON tag 使用 camelCase：`id, label, clientID, clientSecret, authURL, tokenURL, userinfoURL, redirectURL, scopes, subject, name, require`。

- [ ] **Step 1: 写失败测试**
  - `TestConfigValidate`：
    - 一个合法的飞书配置通过；
    - 每个必填字段为空都报错；
    - `id` 为 `"Lark"`、`"1a"` 或重复时报错；
    - `authURL` 为 `http://example.com` 报错，为 `http://127.0.0.1:9/x` 通过；
    - `providers` 为空列表报错。
  - `TestIdentify`，用表驱动（userinfo JSON → 期望结果）：
    - `{"data":{"user_id":"u1","name":"张三","tenant_key":"T"}}`，require 为 `{data.tenant_key: T}` → `("u1","张三","")`；
    - tenant_key 是 `"X"` → reason `require`；
    - 缺少 tenant_key 或其值为 `null` → `require`；
    - `{"sub":"1","email_verified":true,"hd":"ex.com"}`，require 为 `{email_verified:"true", hd:"ex.com"}` → 通过；
    - `{"sub":123}` → `"123"`；
    - `{"sub":1.5}` 和 `{"sub":1e3}` → reason `subject`；
    - `{"sub":""}` 和 `{"sub":{}}` → `subject`；
    - `{"data":[1]}` 配 `subject: data.user_id` → `subject`；
    - 非 JSON 或 JSON 数组 → reason `userinfo`；
    - name 缺失 → name 为 `""`，不影响结果。
- [ ] **Step 2: 运行**
  - 命令：`go test ./plugins/identity/oauth/`
  - Expected：FAIL（包内类型未定义）。
- [ ] **Step 3: 实现**
  - `Validate` 按全局约束检查。
  - `identify` 用 `json.Decoder.UseNumber()` 解码成 `map[string]any`，按点路径逐级取值。
  - `require` 中的值转文本：字符串原样；`bool` 转 `true`/`false`；`json.Number` 取其 `String()`。
  - subject 只接受非空字符串，或不含 `.`、`e`、`E` 的 `json.Number`。
- [ ] **Step 4: 运行同上命令**
  - Expected：PASS。
- [ ] **Step 5: 提交** `feat(oauth): provider config and userinfo mapping`

### Task 4: OAuth 登录 HTTP 流程

**Files:**
- Create: `plugins/identity/oauth/oauth.go`（Module、路由、发起、回调、外部调用），`plugins/identity/oauth/oauth_test.go`
- Create: `runtime/httpx/session.go`（`SetSession`），`runtime/httpx/ratelimit.go`（`Windows`）
- Modify: `plugins/api/workspace/http.go`、`plugins/api/workspace/authentication.go`（改用上面两个共用实现，行为不变），`plugins/all.go`（空白导入新插件）

**Interfaces:**
- Consumes: `capsecurity.ExternalLogin`；Task 3 的 `Config`、`identify`
- Produces:
  ```go
  // runtime/httpx
  func SetSession(w http.ResponseWriter, r *http.Request, value string, maxAge int) // the same attributes as today's workspace setSession
  type Windows struct{ … }                    // one-minute counting windows; capacity 10000, the oldest gives way
  func NewWindows() *Windows
  func (w *Windows) Admit(key string, limit int) bool
  // plugins/identity/oauth
  type Deps struct{ Logins capsecurity.ExternalLogin `json:"logins"` }
  func New(c Config, d Deps) (*Module, error) // registered as "identity/oauth"
  ```
  路由（Operation 名）：
  - `GET /session/providers` → `session.providers`
  - `GET /session/oauth/{provider}` → `session.oauth.start`
  - `GET /session/oauth/{provider}/callback` → `session.oauth.callback`

- [ ] **Step 1: 写失败测试**（`oauth_test.go`）
  - 用 `httptest.NewServer` 假一个来源，提供 `/authorize`（不会被真正访问）、`/token`、`/userinfo`，记录收到的表单。
  - `ExternalLogin` 用 stub：记录调用并返回固定的 `Issued{Secret:"s"}`。
  - 被测 Module 直接用 `httptest.NewRecorder` 调用 handler；路径带 `/v1` 前缀，与生产挂载方式一致。可以参考 `plugins/transport/http` 的 mount，或者为测试构造一个 `ServeMux`，把每个 Route 注册为 `Method+" /v1"+Path`。
  - 各测试：
    - `TestProvidersListsConfigured`：返回 `[{"ID":"lark","Label":"飞书"}]`。
    - `TestStartRedirectsWithPKCE`：
      - 返回 302，Location 指向假来源的 `/authorize`；
      - 带 `response_type=code`、`client_id`、`redirect_uri`、`state`、`code_challenge_method=S256`，`scope` 以空格连接；
      - 设置 `Set-Cookie`，HttpOnly，SameSite=Lax，Path 为 `/v1/session/oauth/lark`，Max-Age 600。
      - 未知来源返回 404。
    - `TestCallbackSuccess`：
      - 先发起，再带同一个 state 和 Cookie 回调 `?code=c`。
      - token 端收到的表单包含 `grant_type=authorization_code`、`code=c`、`code_verifier`，且其 S256 结果等于发起时的 `code_challenge`，还有 client_id 和 client_secret。
      - userinfo 请求带 `Bearer <token>`。
      - stub 收到 `{Tenant:"", Subject:"lark:u1", Name:"张三"}`。
      - 响应为 200 `text/html`，正文包含 `location.replace("../../../app")`。
      - `taskloom_session=s`，属性与 `httpx.SetSession` 一致。
      - state Cookie 被清除（Max-Age<0）。
    - `TestCallbackFailures`：以下每种情况都返回 302 到 `../../../app?login=failed`，stub 不被调用，state Cookie 被清除：
      - 缺少 Cookie；
      - state 不匹配；
      - 回调带 `error=access_denied`；
      - token 端返回 500；
      - token 响应没有 access_token；
      - userinfo 返回非 JSON；
      - userinfo 超过上限（返回 2 MiB）；
      - require 不满足；
      - subject 超过 128 字节或含 `*`。
    - `TestCallbackReplayFails`：成功一次后，用同样的 URL 和旧 Cookie 再回调 → failed。
    - `TestCallbackLoginRejected`：stub 返回 `ErrUnauthenticated` → failed。
    - `TestOAuthRateLimit`：同一 RemoteAddr 第 201 次请求返回 429 并带 `Retry-After`。
    - `TestCookiesSecureOffLoopback`：Host 为 `taskloom.example.com` 时，两个 Cookie 都带 Secure。
  - workspace 现有的限流和会话测试必须继续通过（行为不变）。
- [ ] **Step 2: 运行**
  - 命令：`go test ./plugins/identity/oauth/ ./plugins/api/workspace/ ./runtime/httpx/`
  - Expected：oauth 包 FAIL（Module 未定义）。
- [ ] **Step 3: 实现**
  - 先抽出共用实现：
    - `SetSession`：移出 workspace 的 `setSession`，原调用改用它。
    - `Windows`：移出 `admitWindow` 和过期清理逻辑，workspace 的 `admitLogin` 改用它，两层计数保留。
  - 发起：
    - 32 字节随机 state 和 verifier（base64url）；
    - Cookie 名为 `taskloom_oauth`，值为 `state.verifier`，Path 为 `r.URL.Path`。
  - 回调：
    - 读出并立即清除 Cookie，用常数时间比较 state。
    - 外部调用用一个模块内的 `http.Client{Timeout: 10s}`，响应体用 `io.LimitReader` 限制在 1 MiB。
    - subject 拼成 `id+":"+value` 后，必须满足 `domain/security.ValidSubject`。
    - 调用 `ExternalLogin` 时，`Tenant` 取自配置项 `c.Tenant`。
    - 失败时 `slog.Warn("oauth login failed", "provider", id, "reason", reason)`。
  - 中转页：`<!doctype html><meta charset="utf-8"><title>Taskloom</title><script>location.replace("../../../app")</script>`。
  - 限流：每个 IP 用一个 key（`oauth\x00`+host），两个端点共用，上限 200。
  - 在 `plugins/all.go` 中注册。
- [ ] **Step 4: 运行同上命令，并加跑 `go test -race ./plugins/identity/oauth/`**
  - Expected：PASS。
- [ ] **Step 5: 提交** `feat(oauth): authorization code login with PKCE`

### Task 5: 装配示例与文档

**Files:**
- Create: `examples/login/oauth.config.yaml`
- Modify: `runtime/config/config_test.go`, `docs/api.md`, `docs/architecture.md`, `docs/configuration.md`, `docs/development.md`

- [ ] **Step 1: 写失败测试**
  - `TestOAuthExampleOverlayBuilds`：`cfg.BuildFiles(ctx, "../../base.yaml", "../../examples/login/oauth.config.yaml")` 成功。
  - 把示例中某个来源的 `authURL` 改成 `http://example.com` 后，构建失败，并且错误信息里包含节点 id `oauth-login`。
- [ ] **Step 2: 运行**
  - 命令：`go test ./runtime/config/ -run OAuth`
  - Expected：FAIL（文件不存在）。
- [ ] **Step 3: 编写示例**
  - 加入 `http.deps.modules`，内容为 base 列表加上 `oauth-login`，并注释说明列表会被整体替换。
  - 节点 `oauth-login`：`use: identity/oauth`，`deps: {logins: security}`，来源配置照搬设计稿中的飞书片段（使用占位密钥）。
  - 用注释给出 Google 片段：`subject: sub`、`name: name`、`require: {hd: example.com, email_verified: "true"}`、`userinfoURL: https://openidconnect.googleapis.com/v1/userinfo`、`scopes: [openid, email, profile]`、`authURL: https://accounts.google.com/o/oauth2/v2/auth`、`tokenURL: https://oauth2.googleapis.com/token`。
- [ ] **Step 4: 更新文档**（每条事实只写在一处）
  - `docs/api.md`：
    - 第 7 行的“认证”描述改为“用户名密码，或部署配置的外部登录来源”；
    - 会话表加三个路由；
    - 写明密码账号 ID 不能含 `:`，以及已有账号的兼容说明；
    - 写明 `Recover` 对外部主体只恢复权限、不设密码；
    - `/admin/identities` 一行中“人只能用密码登录”改为指向外部登录的说明。
  - `docs/architecture.md`：在“身份、凭据与审计”一节加一段，说明外部身份由派生 Subject 表示、没有绑定表、事务外核实。
  - `docs/configuration.md`：新增“外部登录”一节，说明字段、校验规则，并链接到示例。
  - `docs/development.md`：
    - 在“初始化与 Agent 登记”一节说明如何启用，以及外部账号的离线恢复；
    - 在“验证范围与已知限制”一节写明：本地只用假来源测试，真实飞书由 SIT 联调。
- [ ] **Step 5: 运行**
  - 命令：`go test ./runtime/config/ ./runtime/architecture/`
  - Expected：PASS（含文档链接检查）。
- [ ] **Step 6: 提交** `docs: configure and document OAuth login`

### Task 6: 工作台

**Files:**
- Modify: `plugins/api/workspace/app.html`
- Test: `plugins/api/workspace/http_test.go`（只检查静态内容）

- [ ] **Step 1: 写失败测试**
  - `TestAppMentionsExternalLogin`：GET `/v1/app` 的正文包含 `/session/providers` 和 `login=failed`。
- [ ] **Step 2: 运行**
  - 命令：`go test ./plugins/api/workspace/ -run ExternalLogin`
  - Expected：FAIL。
- [ ] **Step 3: 实现**
  - 显示登录页时读取 `/session/providers`：
    - 有来源时，在密码表单下方为每个来源显示一个按钮，点击后执行 `location.href='session/oauth/'+encodeURIComponent(id)`（相对于 `/v1/app`）；
    - 读取失败时不显示按钮。
  - 页面加载时如果 URL 带 `login=failed`：
    - 在登录页显示“外部登录失败或无权访问”；
    - 用 `history.replaceState` 去掉这个参数。
  - `viewer.Subject` 含 `:` 时隐藏“修改密码”按钮；管理页对含 `:` 的成员隐藏“设置密码”。
- [ ] **Step 4: 运行同上命令**
  - Expected：PASS。
- [ ] **Step 5: 手动走查**
  - 用 scratch 覆盖配置把来源指向本地假服务器：可以写一个 30 行的 `httptest` 程序，放在 scratchpad 中，不提交。
  - 在浏览器里走一遍：点击按钮 → 回调 → 进入工作台，显示的昵称是外部姓名；没有“修改密码”按钮；把 require 改成不满足的值后，登录页显示失败提示。
- [ ] **Step 6: 提交** `feat(app): sign in with configured providers`

### Task 7: 全量验证

- [ ] **Step 1** 运行 `sh scripts/check.sh all` 和 `sh scripts/check.sh race`，Expected：两者都退出码 0。
- [ ] **Step 2** 运行 `gofmt -l` 检查新文件，没有输出；`workflow.go` 的格式问题在 main 上就已存在，忽略。
