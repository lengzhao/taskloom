# 飞书待办通知 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 一件事开始等某个用飞书登录的人时，Taskloom 用公司飞书应用给他推一张卡片；他在卡片里就能回答、验收、接手或交给自己的 Agent。

**Architecture:**
- 新插件 `identity/vouched` 包装现有认证，给可信集成一个「已核实主体」的内存临时令牌。这样飞书回调和后台读取都以本人身份走现有的命令和查询。
- 新插件 `notify/lark` 是一个节点，有两部分：
  - 后台组件：按序号跟随变化事件，按人重算 `ForMe`，推送或更新卡片；
  - HTTP 回调：校验签名、核对收件人，把按钮和输入映射到现有命令。
- 去重状态和事件游标存在 SQL。

**Tech Stack:** Go 标准库（`net/http`、`crypto/aes`、`crypto/sha256`）、GORM、PluginKit；不引入飞书 SDK。

**Spec:** `docs/superpowers/specs/2026-12-05-human-notify-design.md`

## Global Constraints

- 项目规则以 `AGENTS.md` 为准：不在 SQL 事务里调用飞书；后台工作有明确 owner（`lifecycle.Component`，`Stop` 幂等）；Deps 超过 5 个须在 `docs/architecture.md` 写明理由；只存能核实的事实。
- 不新增授权规则：所有写入走现有命令（`command.Run` 的认证、授权、幂等、审计）。
- 临时令牌只在进程内存，TTL 60 秒，前缀 `vch_`，不入库、不写会话。
- 审计：`Principal.Via` 非空时，审计记录的 `Reason` 为 `via:<Via>`（如 `via:lark`）。
- 收件人只限：有效人类成员，且 Subject 以 `<provider>:` 开头（`provider` 为配置项，如 `lark`）；飞书 user_id = Subject 去掉该前缀。
- 卡片 JSON 用 schema `2.0`，必须带 `"config":{"update_multi":true}`；按钮回传值放在 `behaviors:[{"type":"callback","value":{...}}]`。
- 飞书接口：
  - 取令牌 `POST /open-apis/auth/v3/tenant_access_token/internal`；
  - 发送 `POST /open-apis/im/v1/messages?receive_id_type=user_id`（`msg_type:"interactive"`，`content` 为卡片 JSON 字符串）；
  - 更新 `PATCH /open-apis/im/v1/messages/{message_id}`。
- 回调校验：
  - `X-Lark-Signature == sha256_hex(timestamp + nonce + encryptKey + rawBody)`；
  - 时间戳与当前时间相差不超过 5 分钟；
  - 请求体 `{"encrypt":"..."}`，按 key = SHA256(encryptKey)、前 16 字节为 IV 做 AES-256-CBC 解密并去 PKCS7 填充。
- 回调须 3 秒内回 HTTP 200；响应体为 `{}` 或 `{"toast":{"type":"success|info|warning|error","content":"..."}}`。
- 送达不确定或失败都不重试：记为「已知但没推」（MessageID 为空）。
- 第一次启动或游标低于 `EventFloor`：只建基线，不推积压。
- 不推送本人自己操作导致的进入（时间线最后一条 commit 的作者是本人）。

## Review Focus

1. **改派竞争**：点按钮时任务已被别人处理，或已改派、已取消。命令应返回冲突，提示「任务已变化，请打开查看」，不写入任何东西（Task 6 有测试）。
2. **非收件人点击**：卡片被转发后由别人点击，或者点击的是已被新卡片取代的旧卡片。应拒绝，提示「这张卡片已失效」（Task 6）。
3. **成员被停用**：成员被停用后，后台不再给他推送；他已有的卡片上，按钮点击也会被拒绝（Task 1、Task 5）。
4. **飞书不可达**：发送失败不阻塞事件游标前进，业务写入不受影响，同一事件不重复推送（Task 5）。
5. **空的退回原因或回答**：返回提示，不调用命令（Task 6）。

---

### Task 1: 已核实主体（`identity/vouched`）与审计来源

**Files:**
- Modify: `cap/identity/identity.go`（`Principal.Via`、`Voucher` 接口）
- Create: `plugins/identity/vouched/vouched.go`
- Create: `plugins/identity/vouched/vouched_test.go`
- Modify: `runtime/command/command.go:131`（`actorAudit` 写 `Reason`）
- Modify: `runtime/command/command_test.go`
- Modify: `plugins/all.go`（注册导入）

**Interfaces:**
- Produces（`cap/identity`）：
  - `Principal.Via string`：认证时由可信集成设置，凭据认证时为空。
  - `type Voucher interface { Vouch(ctx context.Context, tenant, subject, via string) (token string, release func(), err error) }`：
    - 主体不存在时返回 `fault.ErrNotFound`；
    - 不是 human 时返回 `authorization.ErrForbidden`。
- Produces（插件 kind `identity/vouched`）：
  - Deps：`Inner identity.Authenticator json:"inner"`、`Principals identity.PrincipalReader json:"principals"`。
  - 同时实现 `identity.Authenticator` 与 `identity.Voucher`。

- [ ] **Step 1: 写失败测试** `vouched_test.go`：
  - `TestVouchedTokenAuthenticatesAsThePersonWithVia`：Vouch 后 `Authenticate(token)` 返回 `{Tenant:"t", ID:"lark:u1", Kind:"human", Via:"lark"}`，`CredentialID == ""`。
  - `TestReleasedOrExpiredTokenIsRejected`：调用 `release()` 后，或把时钟推进 61 秒后，返回 `identity.ErrUnauthenticated`。插件内用可替换的 `now func() time.Time`。
  - `TestUnknownTokensFallThroughToInner`：非 `vch_` 令牌原样交给 Inner；未知的 `vch_` 令牌返回 `ErrUnauthenticated`，不调用 Inner。
  - `TestOnlyPeopleAreVouched`：Agent 主体返回 `ErrForbidden`；不存在的主体返回 `fault.ErrNotFound`。
- [ ] **Step 2:** `go test ./plugins/identity/vouched/` → FAIL（包不存在）
- [ ] **Step 3: 实现**
  - 令牌为 `vch_` + 32 字节随机数的 hex；`map[string]entry` 用互斥锁保护。
  - 每次 Vouch 时顺手清掉过期项，不起任何 goroutine。
  - `release` 幂等。
- [ ] **Step 4:** 在 `command_test.go` 加 `TestAuditRecordsVia`：Via=`lark` 的主体执行命令后，审计记录 `Reason == "via:lark"`，失败路径的 `rejected` 审计也一样。然后修改 `actorAudit`。
- [ ] **Step 5:** `go test ./plugins/identity/... ./runtime/command/` → PASS
- [ ] **Step 6: Commit** `feat(identity): vouched principals for trusted integrations`

### Task 2: 去重存储与事件游标

**Files:**
- Create: `cap/notify/notify.go`
- Create: `plugins/storage/sql/notify.go`
- Modify: `plugins/storage/sql/migrations.go`（追加 `{"notify/001", "notify-deliveries-and-cursors-v1", ...}`）
- Modify: `plugins/storage/sql/store_test.go`

**Interfaces:**
- Produces（`cap/notify`）：

```go
// Delivery is what was pushed to one person about one task: the role they
// were waited on as, and the chat message carrying it ("" when known but not
// pushed: a baseline, their own action, or a failed send).
type Delivery struct{ Tenant, Subject, TaskID, Role, MessageID string }

type Store interface {
	Delivery(ctx context.Context, tenant, subject, taskID string) (Delivery, error) // fault.ErrNotFound
	TaskDeliveries(ctx context.Context, tenant, taskID string) ([]Delivery, error)
	DeliveryTasks(ctx context.Context, tenant string) ([]string, error)          // distinct task IDs
	SaveDelivery(ctx context.Context, d Delivery) error                         // upsert by (tenant, subject, task)
	DeleteDelivery(ctx context.Context, tenant, subject, taskID string) error
	// NotifyCursor is the last event sequence handled for a tenant; ok is
	// false before the first run.
	NotifyCursor(ctx context.Context, tenant string) (seq int64, ok bool, err error)
	SetNotifyCursor(ctx context.Context, tenant string, seq int64) error
}
```

- 表：
  - `notify_delivery_rows`：主键 `row_key = key(tenant, subject, task)`；列 tenant、subject、task_id（加索引）、role、message_id。
  - `notify_cursor_rows`：主键 tenant，列 sequence。

- [ ] **Step 1: 写失败测试** `TestNotifyDeliveriesAndCursor`：
  - 保存两人两任务后，`TaskDeliveries` 按 subject 排序返回；
  - 同主键再保存是覆盖（Role、MessageID 被更新）；
  - `DeliveryTasks` 去重；
  - 删除后 `Delivery` 返回 `fault.ErrNotFound`；
  - 新租户的 `NotifyCursor` 返回 `ok=false`，设置后返回 `(42, true)`；
  - 跨租户互不可见。
- [ ] **Step 2:** `go test ./plugins/storage/sql/ -run Notify` → FAIL
- [ ] **Step 3:** 实现模型、迁移和 `Store` 方法（沿用 `members.go` 的 `s.use` 写法）
- [ ] **Step 4:** 同一命令 → PASS
- [ ] **Step 5: Commit** `feat(storage): notification deliveries and event cursor`

### Task 3: 外部回调路由豁免浏览器检查

**Files:**
- Modify: `cap/httpapi/httpapi.go`（`Route.External bool`）
- Modify: `plugins/transport/http/http.go`（`mount` / `guard`）
- Modify: `plugins/transport/http/http_test.go`

**Interfaces:**
- Produces：`httpapi.Route.External bool`。注释说明：路由自行认证调用方（例如签名），不做 Origin 与 `X-Taskloom-Request` 检查；安全响应头、日志和路由冲突检查照旧。

- [ ] **Step 1: 写失败测试** `TestExternalRoutesSkipBrowserChecks`：
  - 对 `External` 路由发一个跨源、不带 `X-Taskloom-Request` 的 POST，返回 200；
  - 同样的请求发给普通路由，仍返回 403 `request_header_required` 和 `origin_rejected`；
  - 两种路由都带 `Cache-Control: no-store`。
- [ ] **Step 2:** `go test ./plugins/transport/http/` → FAIL
- [ ] **Step 3:** 在 `guard` 中给 External 路由跳过这两项检查（可传一个参数，也可拆成两个包装函数）
- [ ] **Step 4:** PASS
- [ ] **Step 5: Commit** `feat(http): routes authenticated by the caller's own signature`

### Task 4: 飞书客户端、回调编解码与卡片

**Files:**
- Create: `plugins/notify/lark/config.go`（Config、SetDefaults、Validate）
- Create: `plugins/notify/lark/client.go`（取令牌、发送、更新）
- Create: `plugins/notify/lark/crypto.go`（验签、解密）
- Create: `plugins/notify/lark/card.go`（按角色渲染卡片）
- Create: `plugins/notify/lark/client_test.go`
- Create: `plugins/notify/lark/crypto_test.go`
- Create: `plugins/notify/lark/card_test.go`

**Interfaces:**
- Produces：

```go
type Config struct {
	Tenant      string `json:"tenant"`
	Provider    string `json:"provider"`    // external login provider id, e.g. "lark"
	AppID       string `json:"appID"`
	AppSecret   string `json:"appSecret"`
	EncryptKey  string `json:"encryptKey"`
	APIBase     string `json:"apiBase"`     // default https://open.feishu.cn
	AppURL      string `json:"appURL"`      // workbench, e.g. https://x/v1/app; task link = AppURL + "#/task/<id>"
	PollSeconds int    `json:"pollSeconds"` // default 3
}
```

- Validate 要求：
  - Tenant、Provider、AppID、AppSecret、EncryptKey 都非空；
  - Provider 满足 `^[a-z][a-z0-9-]{0,31}$`；
  - APIBase 和 AppURL 是 https（回环主机可用 http）；
  - PollSeconds 在 1–60 之间。
- 客户端：
  - `type client struct`；`newClient(base, appID, secret string, hc *http.Client) *client`。
  - `(c *client) send(ctx, userID string, card []byte) (messageID string, err error)`
  - `(c *client) update(ctx, messageID string, card []byte) error`
  - 令牌缓存到过期前 5 分钟；收到飞书的 `code != 0` 时返回带 code 的错误。
- 回调编解码：
  - `verify(timestamp, nonce, encryptKey string, body []byte, signature string, now time.Time) error`
  - `decrypt(encryptKey, encrypted string) ([]byte, error)`
- 卡片：

```go
// cardInput is everything one card shows; built by the worker from the
// person's own view of the task.
type cardInput struct {
	TaskID, Title, Role, Link string
	Summary    string          // goal / question body / result excerpt, at most 300 runes
	QuestionID string          // addressee
	ResultID   string          // reviewer: the result commit ID
	Agents     []agentOption   // the person's own active Agents, at most 3
	Self       string          // owner role: "我来处理" assigns to this subject
}
type agentOption struct{ Subject, Name string }
func renderCard(in cardInput) []byte
func renderDone(title, link, note string) []byte // static: no buttons, note e.g. "已处理"
```

- 按钮回传值：`{"a": "answer|approve|reject|assign", "t": taskID, "q": questionID, "c": resultID, "s": subject}`
  - 「交给 Agent」和「我来处理」都用 `a=assign`，`s` 为对应的 Agent 或本人。
  - 表单字段名固定为 `answer`、`reason`。

- [ ] **Step 1: 写失败测试**
  - `TestVerifyAndDecrypt`：用测试内用同一公式生成的签名能通过；改动一个字节、或时间戳相差 6 分钟会失败；用测试内 AES 加密的样例能解密回原文。
  - `TestClientSendsAndUpdatesWithCachedToken`：用 `httptest.Server` 模拟三个端点。连续 send 两次只取一次令牌；send 的请求带 `receive_id_type=user_id`，并且 `msg_type == "interactive"`；返回体里的 `data.message_id` 被正确读出；飞书返回 `code:230013` 时 send 返回错误。
  - `TestCardsPerRole`：分别解析四种角色的卡片 JSON：
    - 都有 `schema:"2.0"` 和 `update_multi:true`；
    - addressee 有 `answer` 输入框和 `a=answer`、`q` 按钮；
    - reviewer 有 `a=approve` 按钮，以及 `reason` 输入框和 `a=reject` 按钮，`c` 等于 ResultID；
    - assignee 没有 `s==Self` 的按钮，每个 Agent 一个 `a=assign` 按钮；
    - owner 有 `s==Self` 的按钮；
    - 每张卡都有指向 `Link` 的「打开任务」；
    - `renderDone` 没有任何带 `behaviors` 的元素。
- [ ] **Step 2:** `go test ./plugins/notify/lark/` → FAIL
- [ ] **Step 3:** 实现上述函数；卡片文案按设计文档第 4 节
- [ ] **Step 4:** PASS
- [ ] **Step 5: Commit** `feat(notify): Lark client, callback codec and cards`

### Task 5: 后台组件：跟随事件并推送

**Files:**
- Create: `plugins/notify/lark/notifier.go`（注册、Deps、Run / Stop）
- Create: `plugins/notify/lark/sync.go`（`Sync`、`baseline`、`reconcile`）
- Create: `examples/notify/lark.config.yaml`
- Modify: `plugins/all.go`
- Create: `plugins/scenario/notify_test.go`（含一个假的飞书服务）

**Interfaces:**
- Consumes：Task 1 的 `identity.Voucher`，Task 2 的 `notify.Store`，Task 4 的 `client` / `renderCard` / `renderDone`。
- Produces（插件 kind `notify/lark`，节点 id 示例 `notify-lark`）：

```go
type Deps struct {
	Events     record.EventLog          `json:"events"`
	Vouch      identity.Voucher         `json:"vouch"`
	Members    az.MemberDirectory       `json:"members"`
	Queries    taskview.Queries         `json:"queries"`
	Store      notify.Store             `json:"store"`
	Executions execution.Commands       `json:"executions"`
	Reviews    acceptance.Commands      `json:"reviews"`
	Questions  question.Commands        `json:"questions"`
}
func (n *Notifier) Run(ctx context.Context) error
func (n *Notifier) Stop(ctx context.Context) error
// Sync handles one batch of events (or builds the baseline); Run calls it
// every PollSeconds. Exported for tests.
func (n *Notifier) Sync(ctx context.Context) error
```

- **Sync 算法**（顺序重要，测试未必能完全固定）：
  1. 读 `NotifyCursor`。若 `!ok` 或 `seq < EventFloor`，执行 `baseline`：
     - 先把游标设到当前最新序号：逐批 `ReadEvents` 读到底；
     - 再对每个飞书成员用 `List(Mine)` 取出 `ForMe` 的行，保存 `Delivery{Role: NextActor, MessageID: ""}`；
     - 然后返回。
  2. `ReadEvents(tenant, seq, 100)`。`task.changed` 收集任务 ID；有 `access.changed` 时，任务集合取「`DeliveryTasks` ∪ 每个飞书成员 `List(Mine)` 的 ForMe 行」。
  3. 对每个任务执行 `reconcile`，然后 `SetNotifyCursor(最后一条事件的序号)`。`reconcile` 返回的错误只有存储错误：此时不推进游标，返回错误。飞书错误不算。
- **reconcile(task)**：
  1. 候选人 =「负责人 ∪ 参与者」∪ 该任务已有的 Delivery。负责人和参与者通过以负责人身份 `Read` 得到（`View.Task.Owner`、`View.Participants`）。只保留飞书 Subject。
  2. 对每个候选人：以他本人的身份执行 `List(IDs:[task])`。读不到，或 `!ForMe`，视为不在等。
  3. 按「在不在等」和已有记录处理：

| 现状 | 处理 |
|---|---|
| 在等，且没有记录或记录的 Role 不同 | 以本人身份 `Read` 得到卡片内容。如果最后一条 commit 的作者是他，或发送失败，保存 MessageID 为空的记录。否则先把旧卡片（有 MessageID 时）更新为 `renderDone(…, "已变化")`，再发新卡片，并保存记录 |
| 在等，记录的 Role 相同 | 不动 |
| 不在等，且有记录 | 旧卡片有 MessageID 时更新为 `renderDone(…, "已处理")`，然后删除记录 |

  4. 每次以本人身份读取都先 `Vouch(tenant, subject, "lark")`，`defer release()`。
- **Run**：
  - `Run` 立即执行一次 `Sync`，之后按 `PollSeconds` 循环，`ctx` 取消即返回 `nil`；
  - `Sync` 出错时记 Warn 日志，并把间隔退避到最多 60 秒；
  - `Stop` 幂等，取消 `Run` 并等待它退出。
- **overlay 示例** `examples/notify/lark.config.yaml`：
  - `identity` 节点改为 `use: identity/vouched`，deps 为 `inner: identity-local`、`principals: sql`；
  - 新增 `identity-local`（`use: identity/local`，deps 为 `store: sql`）；
  - `notify-lark` 的 deps：`events: sql`、`vouch: identity`、`members: sql`、`queries: task-query`、`store: sql`、`executions: execution-commands`、`reviews: result-commands`、`questions: question-commands`；
  - `server.deps.components: [http, notify-lark]`，`http.deps.modules` 为 base 的全部模块再加上 `notify-lark`；
  - 密钥等用占位值，注释写清飞书应用的权限与回调地址。

- [ ] **Step 1: 写失败测试**（scenario，用 `setup(t, override)`。override 合并示例 overlay 的节点，并把 `apiBase` 指向假飞书服务）：
  - `TestNotifyFirstRunOnlyBaselines`：先建一个分给飞书成员 `lark:u1` 的任务，第一次 `Sync` 不发送任何消息，游标被设置。
  - `TestNotifyPushesOncePerRoleAndExpires`：
    - 基线之后，负责人 `lark:u1` 把任务分给 `lark:u2`，`Sync` 给 `u2` 发一张 assignee 卡片；
    - 再 `Sync` 一次，不重复发送；
    - Agent 提问 `u2` 后，`Sync` 把旧卡片更新为静态，并发一张 addressee 卡片；
    - 任务取消后，`Sync` 把卡片更新为静态，记录被删除。
  - `TestNotifySkipsOwnActionsAndNonLarkPeople`：`lark:u1` 分配给自己，不发送；密码账号成员被分配，不发送。
  - `TestNotifyLarkFailureDoesNotRetry`：假服务返回 `code:230013`，`Sync` 返回 nil，游标前进，记录的 MessageID 为空；下一次 `Sync` 不再发送。
  - `TestNotifyStopsForDeactivatedMembers`：`lark:u2` 被停用后再给他分配任务（若分配本身被拒绝，则改为在停用前分配，再验证停用后的变化），`Sync` 不发送。
  - `TestNotifierRunStops`：`Run` 在 goroutine 中运行，`Stop` 后 1 秒内返回，`Stop` 再调一次也不出错。
- [ ] **Step 2:** `go test ./plugins/scenario/ -run Notif` → FAIL
- [ ] **Step 3:** 实现 `notifier.go` 和 `sync.go`，写示例 overlay，在 `plugins/all.go` 注册
- [ ] **Step 4:** PASS；`go run ./cmd/taskloom -check -config examples/notify/lark.config.yaml` 构建通过
- [ ] **Step 5: Commit** `feat(notify): follow events and push Lark cards`

### Task 6: 回调：按钮与输入执行现有命令

**Files:**
- Create: `plugins/notify/lark/callback.go`（`Routes`、`serveCallback`）
- Modify: `plugins/scenario/notify_test.go`

**Interfaces:**
- Consumes：Task 3 的 `httpapi.Route.External`、Task 4 的 `verify` / `decrypt`、Task 5 的 Deps。
- Produces：`func (n *Notifier) Routes() []httpapi.Route`，返回 `{Method:"POST", Path:"/integrations/lark/callback", Operation:"notify.lark.callback", External:true}`。
- 处理顺序：
  1. 读原始请求体（上限 64 KiB），做 `verify`、`decrypt`。失败返回 401，不带正文。
  2. `type == "url_verification"` 时回 `{"challenge": ...}`。
  3. 只处理 `header.event_type == "card.action.trigger"`，其他类型回 `{}`。
  4. 操作人 Subject = `Provider + ":" + event.operator.user_id`；`Delivery(tenant, subject, value.t)` 的 MessageID 必须等于 `event.context.open_message_id`，否则提示「这张卡片已失效，请打开任务查看」。
  5. `Vouch(tenant, subject, "lark")`；幂等键 = `"lark:" + header.event_id`。
  6. 按 `value.a` 执行：

| `value.a` | 执行 |
|---|---|
| `answer` | `Questions.Answer{TaskID: t, QuestionID: q, Body: form_value.answer}` |
| `approve` | `Reviews.Review{TaskID: t, Verdict{CommitID: c, Outcome: "approved"}}` |
| `reject` | 同上，`Outcome: "rejected"`，`Reason: form_value.reason` |
| `assign` | `Executions.Assign{TaskID: t, Subject: s}` |

  7. 回应提示：

| 结果 | 提示 |
|---|---|
| 成功 | `success`「已完成」 |
| `fault.ErrConflict` | `warning`「任务已变化，请打开查看」 |
| `ErrForbidden` | `error`「你不能做这个操作」 |
| `fault.ErrInput` | `error` 加该字段的提示 |
| answer 或 reject 的文本为空 | `error`「请先填写内容」，不调用命令 |

- [ ] **Step 1: 写失败测试**（scenario，测试内构造加密并签名的回调）：
  - `TestCallbackAnswersApprovesRejectsAndAssigns`：四种动作执行后，任务时间线上对应的 commit 作者是本人，审计记录带 `via:lark`；同一 `event_id` 重放不会重复写入。
  - `TestCallbackRejectsWrongRecipientOrStaleCard`：别人的 user_id，或旧的 `open_message_id`，都得到 error 提示，不产生写入。
  - `TestCallbackConflictAfterTaskChanged`：先在工作台把任务改派，再点卡片上的「交给 Agent」或「通过」，得到 warning 提示。
  - `TestCallbackRequiresTextForAnswerAndReject`：空文本得到 error 提示，不产生写入。
  - `TestCallbackSignatureAndChallenge`：签名错误返回 401；`url_verification` 返回 challenge；跨源且不带 `X-Taskloom-Request` 的回调能到达处理函数。
- [ ] **Step 2:** `go test ./plugins/scenario/ -run Callback` → FAIL
- [ ] **Step 3:** 实现 `callback.go`
- [ ] **Step 4:** PASS
- [ ] **Step 5: Commit** `feat(notify): act on Lark card callbacks as the person`

### Task 7: 文档与全量验证

**Files:**
- Modify: `docs/api.md`（新路由；工作台一节中「人不在页面时的渠道」改为指向本模块）
- Modify: `docs/architecture.md`：
  - 模块表加入 `identity/vouched` 和 `notify/lark`；
  - 说明 notify-lark 8 个 Deps 的理由：同一个集成的推送和回调共用飞书配置和收件人核对，拆开会把同一事实分到两处；
  - 在「身份、凭据与审计」中说明已核实主体与 `via`。
- Modify: `docs/configuration.md`（新增「飞书通知」一节：配置项、飞书应用权限、回调地址、示例 overlay）
- Modify: `docs/core-contracts.md`（审计 `via` 一句）
- Modify: `docs/development.md`（验证范围：真实飞书未验收）
- Modify: `docs/superpowers/specs/2026-12-05-human-notify-design.md`（状态改为「已实现第一阶段」）
- Modify: `runtime/config/config_test.go`（`examples/notify/lark.config.yaml` 能构建）

- [ ] **Step 1:** 加配置构建测试 `TestNotifyExampleBuilds`，运行后 FAIL 或 PASS 都要能解释原因；同步改完上述文档
- [ ] **Step 2:** `sh scripts/check.sh all` → 退出码 0
- [ ] **Step 3:** `sh scripts/check.sh race` → 退出码 0
- [ ] **Step 4: Commit** `docs: Lark notifications`
