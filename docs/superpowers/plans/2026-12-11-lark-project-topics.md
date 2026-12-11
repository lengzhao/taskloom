# 飞书项目话题群 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 让 `notify/lark` 为每个项目建一个飞书话题群、每个任务开一个话题，把时间线逐条回复进话题，首卡片随任务状态刷新，处理卡片发到话题里，并支持长连接接收卡片回调。

**Architecture:** 全部在现有插件 `plugins/notify/lark` 内扩展，沿用它的事件游标、去重记录和回调处理。`cap/notify.Store` 新增项目群和任务话题两类记录，由 `plugins/storage/sql` 实现。话题功能由配置 `topics` 打开，关闭时行为与第一阶段完全一致。

**Tech Stack:** Go（go.mod 版本）、gorm（SQLite/现有存储）、飞书开放平台 HTTP API（沿用手写 `client`）、飞书官方 Go SDK `github.com/larksuite/oapi-sdk-go/v3 v3.12.0`（仅用于长连接 `ws` 与 `event/dispatcher`）。

**Spec:** `docs/superpowers/specs/2026-12-11-lark-project-topics-design.md`（以及它的基础 `docs/superpowers/specs/2026-12-05-human-notify-design.md`）

## Global Constraints

- `topics` 默认 `false`；为 `false` 时所有现有测试必须原样通过，行为不变。
- `callbackMode` 取值 `http | websocket`，默认 `http`；`websocket` 时不要求 `encryptKey`。
- 话题群成员 = 项目负责人与成员中 Subject 带 `<provider>:` 前缀的人；Agent 与非飞书身份不进群；不拉项目以外的人。
- 首卡片标题格式：`[状态] 任务标题`；状态文字：`等 <人> 回答`、`等 <人> 验收`、`<处理人> 执行中`、`等待子任务`、`等 <人> 安排`、`已完成`、`已取消`。
- 同一任务首卡片两次刷新间隔至少 10 秒。
- 回复正文超过 1500 字截断并附「查看全文」链接；正文一律按纯文本渲染，不产生链接。
- 回复失败重试 3 次，退避 1s/4s/16s；超时不重试；放弃后推进已镜像序号，下一条成功回复前加「有 N 条动态未能同步，请打开任务查看」。
- 只有存储错误会让 `Sync` 返回错误并保留游标；飞书错误只记日志。
- 只支持单个 Taskloom 进程运行通知组件；不加锁。
- 公共契约 `cap/notify.Store` 的新增已随设计确认；不改其他 `cap/*`。
- 验证入口：`sh scripts/check.sh all` 与 `sh scripts/check.sh race`。
- 提交信息末尾加：`Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`。

## Review Focus

- 飞书拒绝更新首卡片（超过 14 天，或频率限制）：标记为不可更新、不再尝试，时间线回复照常 —— Task 5 `TestTopicRootFrozenAfterUpdateRefused`。
- 建群失败（权限不足、应用不可用）：不推进该任务的话题，也不阻塞游标，下次同步再试 —— Task 5 `TestTopicGroupCreateFailureRetriesNextSync`。
- 镜像回复到一半进程重启：已镜像序号逐条保存，重启后不重发 —— Task 5 `TestTopicMirrorResumesAfterRestart`。
- 群里别人点了不是给他的处理卡片：拒绝并提示「这张卡片是给 <某人> 的」—— Task 6 `TestTopicCardClickedByOtherMember`。
- Agent 的进度正文里带 Markdown 链接或 `<at>` 标签：按纯文本渲染，不产生链接或 @ —— Task 4 `TestReplyBodyIsPlainText`。

---

## File Structure

| 文件 | 职责 |
|---|---|
| `cap/notify/notify.go`（改） | 新增 `ProjectChat`、`TaskTopic` 类型与 Store 方法 |
| `plugins/storage/sql/notify.go`（改） | 两张新表与方法实现 |
| `plugins/notify/lark/client.go`（改） | 新增群、成员、发到群、话题内回复的 HTTP 调用 |
| `plugins/notify/lark/config.go`（改） | `Topics`、`CallbackMode` |
| `plugins/notify/lark/notifier.go`（改） | Deps 新增 `Projects`、`Commits`；Run 中启动/停止长连接 |
| `plugins/notify/lark/topic_card.go`（新） | 首卡片与回复文本的纯渲染函数 |
| `plugins/notify/lark/topics.go`（新） | 建群、成员同步、开话题、时间线镜像、首卡片刷新 |
| `plugins/notify/lark/sync.go`（改） | Sync 调用话题逻辑；`push` 选择发到话题还是单聊 |
| `plugins/notify/lark/callback.go`（改） | 抽出与传输无关的 `action` 输入 |
| `plugins/notify/lark/ws.go`（新） | 长连接回调接入 |
| `plugins/scenario/notify_topics_test.go`（新） | 端到端场景测试（假飞书服务器） |
| `docs/configuration.md`、`docs/api.md`、`examples/notify/lark.config.yaml`（改） | 配置、回调说明、迁移手册 |

---

### Task 1: 存储契约与 SQL 实现

**Files:**
- Modify: `cap/notify/notify.go`
- Modify: `plugins/storage/sql/notify.go`（并在同包迁移注册处加入新表，照 `notifyDeliveryRow` 的注册方式）
- Test: `plugins/storage/sql/store_test.go`

**Interfaces:**
- Produces:
```go
type ProjectChat struct{ Tenant, ProjectID, ChatID, Name string; Members []string } // Members: 已同步进群的 Subject，排序
type TaskTopic struct {
    Tenant, TaskID, ProjectID, ChatID, RootMessageID string
    Mirrored    int64     // 已回复进话题的最大 commit 序号
    Skipped     int       // 放弃后尚未提示的条数
    RefreshedAt time.Time // 首卡片最后一次成功刷新
    Dirty       bool      // 有未刷新的变化（被 10 秒间隔挡住）
    Frozen      bool      // 飞书拒绝更新，不再刷新首卡片
}
// Store 新增：
ProjectChat(ctx, tenant, projectID string) (ProjectChat, error)   // fault.ErrNotFound
SaveProjectChat(ctx context.Context, c ProjectChat) error          // upsert by (tenant, project)
TaskTopic(ctx, tenant, taskID string) (TaskTopic, error)           // fault.ErrNotFound
SaveTaskTopic(ctx context.Context, t TaskTopic) error              // upsert by (tenant, task)
DirtyTopics(ctx context.Context, tenant string) ([]TaskTopic, error) // Dirty && !Frozen，按 TaskID 排序
```

- [ ] **Step 1: 写失败测试** `TestNotifyProjectChatAndTaskTopic`：保存后读回字段一致（含 `Members` 顺序、`RefreshedAt` 精确到秒）；未保存时返回 `fault.ErrNotFound`；同键再次保存覆盖；`DirtyTopics` 只返回 `Dirty && !Frozen` 的记录且按 TaskID 排序。
- [ ] **Step 2: 运行确认失败** `go test ./plugins/storage/sql -run TestNotifyProjectChatAndTaskTopic` → 编译失败（方法未定义）。
- [ ] **Step 3: 实现**。表 `notify_chat_rows`（主键 `key(tenant, projectID)`，Members 以 JSON 文本存）、`notify_topic_rows`（主键 `key(tenant, taskID)`）；写入沿用 `s.Do` + `clause.OnConflict{UpdateAll: true}`，读取沿用 `s.use(ctx, false, …)`。
- [ ] **Step 4: 运行通过** `go test ./plugins/storage/sql/...` → PASS。
- [ ] **Step 5: 提交** `feat(notify): store project chats and task topics`

---

### Task 2: 飞书客户端：群与话题

**Files:**
- Modify: `plugins/notify/lark/client.go`
- Test: `plugins/notify/lark/client_test.go`

**Interfaces:**
- Produces（全部用 `receive_id_type`/`member_id_type=user_id`）：
```go
func (c *client) createChat(ctx context.Context, name, description string, userIDs []string) (chatID string, err error)
    // POST /open-apis/im/v1/chats?user_id_type=user_id  body: name, description, user_id_list, chat_mode:"group", group_message_type:"thread"
func (c *client) addMembers(ctx context.Context, chatID string, userIDs []string) error
    // POST /open-apis/im/v1/chats/:chat_id/members?member_id_type=user_id  body: id_list
func (c *client) removeMembers(ctx context.Context, chatID string, userIDs []string) error
    // DELETE /open-apis/im/v1/chats/:chat_id/members?member_id_type=user_id  body: id_list
func (c *client) renameChat(ctx context.Context, chatID, name string) error
    // PUT /open-apis/im/v1/chats/:chat_id  body: name
func (c *client) sendToChat(ctx context.Context, chatID, msgType string, content []byte) (messageID string, err error)
    // POST /open-apis/im/v1/messages?receive_id_type=chat_id
func (c *client) replyInThread(ctx context.Context, rootID, msgType string, content []byte) (messageID string, err error)
    // POST /open-apis/im/v1/messages/:message_id/reply  body: msg_type, content, reply_in_thread:true
```
- [ ] **Step 1: 写失败测试** `TestClientChatAndThreadCalls`：用 `httptest` 记录请求，断言每个方法的 method、path（含查询参数）、JSON body 关键字段（`group_message_type == "thread"`、`reply_in_thread == true`、`id_list`），以及返回的 `chat_id`/`message_id`；飞书返回非 0 code 时返回错误。
- [ ] **Step 2: 运行确认失败** `go test ./plugins/notify/lark -run TestClientChatAndThreadCalls` → 编译失败。
- [ ] **Step 3: 实现**，全部经现有 `c.do` 与 `tenantToken`。实现前按设计「未核实」一节查官方文档，参数名与上面不同时以文档为准，并同步改测试和设计稿「未核实」一节（删去已核实项）。
- [ ] **Step 4: 运行通过** `go test ./plugins/notify/lark/...` → PASS。
- [ ] **Step 5: 提交** `feat(notify/lark): client calls for topic groups`

---

### Task 3: 配置与依赖

**Files:**
- Modify: `plugins/notify/lark/config.go`、`plugins/notify/lark/notifier.go`
- Modify: `examples/notify/lark.config.yaml`（`deps` 加 `projects: sql`、`commits: sql`，与 base 中 `access.deps.projects`、`task-query.deps.commits` 相同）
- Test: `plugins/notify/lark/client_test.go` 中的 `TestConfigValidate`

**Interfaces:**
- Produces:
```go
// Config 新增
Topics       bool   `json:"topics"`
CallbackMode string `json:"callbackMode"` // "http"（默认）| "websocket"
// Deps 新增（共 11 个字段；注释写明理由：两项都是只读事实，群/话题/处理卡片共用游标、客户端与回调，见设计第 9 节）
Projects catalog.ProjectReader `json:"projects"`
Commits  commit.Reader         `json:"commits"`
```
- [ ] **Step 1: 扩展失败测试** `TestConfigValidate` 增加用例：`callbackMode` 为空时默认 `http`；`websocket` 且 `encryptKey` 为空 → 合法；`http` 且 `encryptKey` 为空 → 报错；其他取值 → 报错 `notify/lark: callbackMode must be http or websocket`。`New` 在 `Topics=true` 而 `Projects` 或 `Commits` 为 nil 时返回错误。
- [ ] **Step 2: 运行确认失败**。
- [ ] **Step 3: 实现**：`encryptKey` 只在 `http` 模式必填；`Projects`、`Commits` 只在 `Topics` 为 true 时必填。
- [ ] **Step 4: 运行通过** `go test ./plugins/notify/lark/... && go run ./cmd/taskloom -base base.yaml -config config.yaml -check` → PASS。
- [ ] **Step 5: 提交** `feat(notify/lark): topics and callbackMode config`

---

### Task 4: 首卡片与回复渲染（纯函数）

**Files:**
- Create: `plugins/notify/lark/topic_card.go`
- Test: `plugins/notify/lark/topic_card_test.go`

**Interfaces:**
- Consumes: `card`、`markdown`、`text`、`truncate`、`linkButton`（card.go）。
- Produces:
```go
type topicInput struct {
    TaskID, Title, Link string
    Status      string // 由 topicStatus 给出
    Owner, Assignee, Parent string // 显示名；Parent 为空表示无父任务
    ParentLink  string
    Goal        string    // 截前 200 字
    Latest      string    // 最新一条动态摘要（回复文本的首行，截 100 字）
    LatestAt    time.Time
    Mention     string    // 首卡片 @ 的飞书 user_id（负责人），空则不 @
}
func topicStatus(v taskview.View, name func(subject string) string) string
func renderTopicRoot(in topicInput) []byte                 // 标题 "[Status] Title"；模板色：等人=orange，执行中=blue，完成=green，取消=grey
func replyText(c commit.Commit, author string, link string) (msgType string, content []byte)
const maxReplyRunes = 1500
```
`replyText` 的类型映射：`comment`→进度，`question`→提问，`answer`→回答，`result`→提交结果，`review.approved`→验收通过，`review.rejected`→验收退回，`question.closed`→撤回问题；`task.owner`、`plan.changed`、`task.created`、`task.project`、`task.basis` 及其他未知 kind → 一行简述 `<作者>：<kind 中文名或原 kind>`。

- [ ] **Step 1: 写失败测试**
  - `TestTopicStatusPerPosition`：表驱动，覆盖设计列出的 7 种状态文字。
  - `TestTopicRootTitleAndMention`：标题等于 `"[bot 执行中] [GCK-3] 性能基线"`；`Mention` 非空时 body 含该 user_id 的 @ 元素，空时不含。
  - `TestReplyTextKinds`：每种 kind 的前缀（如 `bot（进度）：`）。
  - `TestReplyTruncatedWithLink`：1501 字正文被截到 1500 字，并含「查看全文」链接。
  - `TestReplyBodyIsPlainText`：正文 `"[x](http://evil) <at id=all></at>"` 原样作为纯文本出现，不生成链接或 @。
- [ ] **Step 2: 运行确认失败** `go test ./plugins/notify/lark -run 'TestTopic|TestReply'`。
- [ ] **Step 3: 实现**。回复用 `msg_type: post`，正文放 `text` 节点（纯文本）；「查看全文」放独立的 `a` 节点。首卡片 @ 的写法按官方卡片 JSON 2.0 文档核实。
- [ ] **Step 4: 运行通过**。
- [ ] **Step 5: 提交** `feat(notify/lark): render topic root cards and replies`

---

### Task 5: 群、话题与时间线镜像

**Files:**
- Create: `plugins/notify/lark/topics.go`
- Modify: `plugins/notify/lark/sync.go`（`Sync` 中：`n.c.Topics` 为 true 时，对本批每个任务调 `n.topic(ctx, id)`；对资源为项目的 `access.changed` 调 `n.syncGroup(ctx, projectID)`；每次 `Sync` 末尾调 `n.flushDirty(ctx)`）
- Test: `plugins/notify/lark/topics_test.go`（沿用 sync_test.go 的 stub 风格，加一个假的 `Projects`、`Commits` 与记录飞书调用的 httptest 服务）

**Interfaces:**
- Consumes: Task 1 的 Store 方法，Task 2 的客户端方法，Task 4 的渲染函数。
- Produces:
```go
func (n *Notifier) syncGroup(ctx context.Context, projectID string) (notify.ProjectChat, bool, error)
    // 无记录则建群；有则同步群名与成员（差集 add/remove），保存 Members。bool=群可用。飞书失败 → (_, false, nil)
func (n *Notifier) topic(ctx context.Context, taskID string) error
    // 非项目任务直接返回。无话题记录：已完成/已取消的不开；否则确保群 → 发首卡片 → 保存 Mirrored=当前最新序号（基线，不回放）。
    // 有记录：镜像新 commit，再标记或执行首卡片刷新；子任务进入完成/取消时，在父任务话题回复一行。
func (n *Notifier) mirror(ctx context.Context, tp notify.TaskTopic) (notify.TaskTopic, error) // 逐条回复，每条成功后立刻 SaveTaskTopic
func (n *Notifier) refreshRoot(ctx context.Context, tp notify.TaskTopic, force bool) (notify.TaskTopic, error)
func (n *Notifier) flushDirty(ctx context.Context) error // 对 DirtyTopics 中距上次刷新 ≥10s 的执行刷新
// 可注入的等待与时钟，测试用：
n.sleep func(context.Context, time.Duration) error; n.now func() time.Time
```
`mirror` 的重试：调用 `replyInThread` 失败且 `ctx` 未取消、错误不是超时（`errors.Is(err, context.DeadlineExceeded)` 或 `net.Error.Timeout()`）时，按 1s/4s/16s 重试；放弃则 `Skipped++` 并推进 `Mirrored`；下一条成功前先发「有 N 条动态未能同步，请打开任务查看」并清零 `Skipped`。首卡片更新返回飞书错误时设 `Frozen=true`。

- [ ] **Step 1: 写失败测试**
  - `TestTopicCreatesGroupOncePerProject`：同一项目两个任务 → `createChat` 只调用 1 次，群成员只含 `lark:` 前缀的负责人与成员（排除 Agent 与 `admin`）。
  - `TestTopicBaselineNoReplay`：已有 5 条 commit 的进行中任务第一次处理 → 只发首卡片，`Mirrored` 为最新序号，无回复；已完成任务不开话题。
  - `TestTopicMirrorsEachCommitInOrder`：之后新增 3 条 commit → 按序号回复 3 次到首卡片 ID。
  - `TestTopicMirrorResumesAfterRestart`：第 2 条回复后让 `SaveTaskTopic` 之后的流程中断（取消 ctx），新建 Notifier 再同步 → 只回复第 3 条。
  - `TestTopicReplyRetryThenSkipNotice`：第 1 条一直失败 → 共 4 次调用，然后第 2 条成功前多一条「有 1 条动态未能同步」；`n.sleep` 记录退避为 1s、4s、16s。
  - `TestTopicGroupCreateFailureRetriesNextSync`：`createChat` 返回飞书错误 → `Sync` 返回 nil、游标推进、无话题记录；下次 `topic` 调用再次尝试建群。
  - `TestTopicRootRefreshThrottled`：同一任务 10 秒内两次变化 → 首卡片只更新 1 次且 `Dirty=true`；时钟前进 10 秒后 `flushDirty` 再更新 1 次。
  - `TestTopicRootFrozenAfterUpdateRefused`：更新首卡片返回飞书错误 → `Frozen=true`，之后不再更新，回复照常。
  - `TestTopicGroupMembersFollowProject`：项目加一人、减一人 → 分别调用 `addMembers`、`removeMembers`；改名 → `renameChat`。
  - `TestTopicParentLineOnChildDone`：子任务完成 → 父任务话题收到「子任务 [标题] 已完成」。
  - `TestTopicsOffKeepsPhaseOne`：`Topics=false` → 不调用任何群/话题接口。
- [ ] **Step 2: 运行确认失败** `go test ./plugins/notify/lark -run TestTopic`。
- [ ] **Step 3: 实现** `topics.go`；作者显示名用 `Members.ListActiveMembers` 的 `Name`（空则用 Subject），每次 `Sync` 内缓存一次。任务视图以负责人身份经 `n.read` 读取（`TimelineFilter{Limit:1}`）；commit 经 `Commits.List(ctx, tenant, taskID, tp.Mirrored, 100)` 读取。
- [ ] **Step 4: 运行通过** `go test ./plugins/notify/lark/... && go test -race ./plugins/notify/lark/...`。
- [ ] **Step 5: 提交** `feat(notify/lark): project topic groups mirror task timelines`

---

### Task 6: 处理卡片发到话题

**Files:**
- Modify: `plugins/notify/lark/sync.go`（`push`、`reconcile`）、`plugins/notify/lark/topics.go`、`plugins/notify/lark/callback.go`（拒绝提示）、`plugins/notify/lark/card.go`（卡片开头 @ 收件人）
- Test: `plugins/notify/lark/topics_test.go`

**Interfaces:**
- Consumes: Task 5 的 `topic`、`syncGroup`。
- Produces:
```go
func (n *Notifier) deliver(ctx context.Context, subject, taskID string, card []byte) (messageID string, err error)
    // Topics 开启、任务属于项目、话题存在且 subject 在群成员中 → replyInThread(话题首卡片)；
    // 否则单聊 send；若是项目任务但 subject 不在群里，另在话题回复一行「已通知 <名字> 处理」。
const noteMovedToGroup = "已移到项目群"
const toastNotYours    = "这张卡片是给 %s 的"
```
话题开设时（Task 5 的基线分支）对该任务已有的去重记录：`MessageID` 非空且是单聊卡片 → `expire(..., noteMovedToGroup)` 后在话题重发并更新记录；`MessageID` 为空（已知未推）→ 直接在话题发。去重键与回调核实逻辑不变。

- [ ] **Step 1: 写失败测试**
  - `TestTopicActionCardRepliedInThread`：项目任务的提问 → 处理卡片作为话题回复发出、含对被提问人的 @，单聊无发送。
  - `TestTopicActionCardOutsiderGetsDirect`：被提问人不是项目成员 → 单聊发送，话题回复「已通知 X 处理」。
  - `TestTopicMovesExistingDirectCard`：先在 `Topics=false` 下推过单聊卡片，再打开 `Topics` 同步 → 单聊卡片被更新为「已移到项目群」，话题里出现新卡片，去重记录的 `MessageID` 换成新 ID；之后不再重复推。
  - `TestTopicCardClickedByOtherMember`：群里另一成员点击 → toast 为「这张卡片是给 <名字> 的」，命令未执行。
- [ ] **Step 2: 运行确认失败**。
- [ ] **Step 3: 实现**。`act` 中找不到「点击人 + 任务」的记录时，再按 `OpenMessageID` 查同任务其他人的记录（`TaskDeliveries`），命中则返回 `toastNotYours`，否则维持 `toastStale`。
- [ ] **Step 4: 运行通过**，并确认第一阶段测试全部通过：`go test ./plugins/notify/... ./plugins/scenario/...`。
- [ ] **Step 5: 提交** `feat(notify/lark): action cards in task topics`

---

### Task 7: 长连接接收卡片回调

**Files:**
- Modify: `go.mod`/`go.sum`（`github.com/larksuite/oapi-sdk-go/v3 v3.12.0`）
- Modify: `plugins/notify/lark/callback.go`、`plugins/notify/lark/notifier.go`
- Create: `plugins/notify/lark/ws.go`
- Test: `plugins/notify/lark/ws_test.go`

**Interfaces:**
- Produces:
```go
// 与传输无关的回调输入，HTTP 与长连接都转换成它再交给 act
type action struct {
    EventID, OperatorUserID, OpenMessageID string
    Value     cbValue
    FormValue map[string]any
}
func (n *Notifier) act(ctx context.Context, a action) (toastType, toastText string) // 原 act(callback) 改签名
func actionFromSDK(ev *larkcallback.CardActionTriggerEvent) (action, error)        // 从 SDK 事件取 header.event_id、operator.user_id、context.open_message_id、action.value、action.form_value
func (n *Notifier) runWS(ctx context.Context) error // larkws.NewClient(appID, appSecret, larkws.WithEventHandler(dispatcher.NewEventDispatcher("", "").OnP2CardActionTrigger(...))).Start(ctx)
```
`Routes()` 在 `websocket` 模式返回空切片。`Run` 在 `websocket` 模式下另起由 `Run` 持有的 goroutine 执行 `runWS(ctx)`，`Run` 返回前等待它退出；`Stop` 语义不变。

- [ ] **Step 1: 写失败测试**
  - `TestActionFromSDK`：用 SDK 的结构体构造一个事件 → 转换后的 `action` 字段正确；缺 `user_id` 时返回错误。
  - `TestWSModeHasNoHTTPRoute`：`websocket` 模式 `Routes()` 为空。
  - `TestRunStopsWSClient`：注入一个假的 `runWS`（字段 `n.startWS func(context.Context) error`），`Stop` 后它收到取消且 `Run` 返回。
  - 现有 `TestCallback*` 场景测试改用新签名后全部通过。
- [ ] **Step 2: 运行确认失败**。
- [ ] **Step 3: 实现**。超时预算沿用 `callbackBudget`；响应转为 `CardActionTriggerResponse{Toast: &Toast{Type, Content}}`。
- [ ] **Step 4: 运行通过** `sh scripts/check.sh all && sh scripts/check.sh race`。
- [ ] **Step 5: 提交** `feat(notify/lark): receive card callbacks over long connection`

---

### Task 8: 端到端场景、文档与迁移手册

**Files:**
- Create: `plugins/scenario/notify_topics_test.go`（复用 `notify_test.go` 的 `fakeLark` 与 `setupNotify`，扩展假服务器以记录建群、成员、回复）
- Modify: `docs/configuration.md`（飞书通知一节：`topics`、`callbackMode`、新增飞书权限、长连接设置；新增「迁移到飞书身份」手册，内容取自设计「迁移」一节第 1–9 步）、`docs/api.md`（飞书回调一节：长连接模式无 HTTP 路由）、`examples/notify/lark.config.yaml`（注释示例 `topics: true`、`callbackMode: websocket`）、设计稿状态改为「已实现」并删去已核实的「未核实」条目

- [ ] **Step 1: 写失败场景测试** `TestTopicsEndToEnd`：真实装配（`setupNotify` + `topics: true`）；一个项目（负责人 `lark:owner`，成员 Agent `bot`），父任务 + 两个必需子任务；bot 认领子任务 A、留言两条、向负责人提问；负责人经回调回答；bot 提交 A；断言：只建 1 个群、3 个话题、A 的话题依次收到「进度×2、提问、处理卡片、回答、提交结果」，父任务话题收到「子任务 A 已完成」，A 的首卡片最后标题以 `[已完成]` 开头。
- [ ] **Step 2: 运行确认失败** `go test ./plugins/scenario -run TestTopicsEndToEnd`。
- [ ] **Step 3: 修正前面任务遗漏的问题直到通过**；同时写文档与示例。
- [ ] **Step 4: 全量验证** `sh scripts/check.sh all && sh scripts/check.sh race` → 全部通过（文档链接检查也在其中）。
- [ ] **Step 5: 提交** `docs(notify/lark): topic groups configuration and migration runbook`

---

## 不在本计划内（实施后由用户操作）

- 按迁移手册在本地 docker 上配置飞书登录、移交项目与任务、开启话题推送，并用 GoChainKit 做真实环境验证（设计「验收」第 3 条）。这一步需要飞书应用凭据和你的飞书登录，由你执行或在你在场时执行。
