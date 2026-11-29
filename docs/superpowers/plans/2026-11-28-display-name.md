# 身份昵称（显示名）实现计划

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal：** 让每个人和 Agent 都有一个可修改的昵称。工作台和成员目录显示昵称，ID 仍是唯一的业务标识。

**Architecture：** 昵称作为主体字段，存在 `principal_rows.name`（新迁移只加列）。只有目录类读取返回昵称（`/people`、`/admin/members`、`/me`、MCP `list_people`），任务视图和历史仍只存、只返回 ID。改名走 `command.Run`：幂等、统一审计，同事务写 `access.changed`。工作台据此重读成员目录，再把 ID 映射成昵称。

**Tech Stack：** Go、GORM（SQLite/Postgres/MySQL）、PluginKit、内嵌 `app.html`（无构建链）。

**Spec：** [docs/superpowers/specs/2026-11-28-display-name-design.md](../specs/2026-11-28-display-name-design.md)

## Global Constraints

- 昵称：去首尾空白后 0–64 个 Unicode 字符（按 rune 计），不含控制字符；空串表示未设置，显示时退回 ID；不唯一。
- 修改权限只有两种：本人，或同租户有效人类管理员。Agent 所属人不单独授权。
- 审计只由命令生命周期生成，操作为 `identity.rename`、资源为目标 Subject，不记录新旧昵称，不扩展 `record.Audit`。
- 改名事件只写一条 `record.EventAccessChanged`，与改名同事务。
- 任务视图、commit、时间线、MCP `read_task` 不加昵称。
- 已应用的迁移不改；`principalRow`、`credentialRow` 保持冻结，新增 record 模型。
- 新增公共字段名统一为 `Name`（JSON 导出名 `Name`；MCP 输出键 `name`）。
- 验证入口：`sh scripts/check.sh all` 与 `sh scripts/check.sh race`。

## Review Focus

1. 已有库升级：旧主体 `name` 为空，`/people` 等返回 `Name: ""`，工作台显示 ID → Task 1 的迁移测试。
2. 昵称含中文或 emoji 时，64 的上限按字符算，不能按字节截断或拒绝 → Task 1 的校验测试。
3. 搜索词含 `%`、`_` 时，按昵称搜索也必须按字面匹配（沿用 `likeEscape`）→ Task 1 的存储测试。
4. 幂等重放：同键同昵称返回成功且只有一条事件；同键不同昵称返回 409 → Task 3。
5. 已停用成员：管理员仍可改其昵称，`/people` 不返回此人，工作台显示 ID → Task 3 测试管理员改停用成员；Task 6 手工检查。

---

### Task 1：昵称校验、存储与目录读取

**Files：**
- Create：`domain/security/names.go`、`domain/security/names_test.go`
- Modify：
  - `cap/identity/identity.go`：`Principal` 加 `Name string`；`Principals` 加 `RenamePrincipal`；
  - `cap/authorization/authorization.go`：`MemberOption`、`DirectoryMember` 加 `Name`；`MemberQuery.Search` 注释改为“匹配 Subject 或 Name 的片段”；
  - `plugins/storage/sql/models.go`、`plugins/storage/sql/migrations.go`、`plugins/storage/sql/repositories.go`、`plugins/storage/sql/members.go`。
- Test：`plugins/storage/sql/store_test.go`

**Interfaces：**
- Produces：
  - `func ValidName(name string) (string, bool)`（`domain/security`）：返回去首尾空白后的值，以及是否合法；
  - `identity.Principal.Name`；
  - `identity.Principals` 新增 `RenamePrincipal(ctx context.Context, tenant, subject, name string) error`：主体不存在时返回 `fault.ErrNotFound`；
  - `az.MemberOption{Subject, Name, Kind, OwnerID}`；
  - `az.DirectoryMember{Subject, Name, Kind, OwnerID, Role string; Active bool}`。

- [ ] **Step 1：写失败测试 `TestValidName`**（`domain/security/names_test.go`）。表驱动：
  - `" 张三 "` → `("张三", true)`；
  - `""` → `("", true)`；
  - 64 个 `"字"` → true；65 个 → false；64 个 `"😀"` → true；
  - `"a\nb"` → false；`"a\x00"` → false。
- [ ] **Step 2：写失败测试 `TestPrincipalNameMigrationSearchAndRename`**（`store_test.go`）：
  - 建 `Name:"张三"` 的 human `zs`、无昵称的 agent `bot`，两者都设为有效 member；
  - `Resolve` 得到 `Name == "张三"`；
  - `ListActiveMembers(Search:"张")` 只返回 `zs` 且 `Name=="张三"`；
  - `Search:"%"` 返回空；
  - `ListMembers` 中 `bot.Name == ""`；
  - `RenamePrincipal(tenant,"bot","机器人")` 后 `Resolve` 读到新值；
  - `RenamePrincipal(tenant,"nobody","x")` 返回 `errors.Is(err, fault.ErrNotFound)`。
- [ ] **Step 3：运行**
  - 命令：`go test ./domain/security/ ./plugins/storage/sql/ -run 'TestValidName|TestPrincipalName' -v`
  - 预期：编译失败（`ValidName`、`Name` 未定义）。
- [ ] **Step 4：实现**
  - `ValidName`：用 `strings.TrimSpace`、`utf8.RuneCountInString` 判断长度，用 `unicode.IsControl` 排除控制字符。
  - `models.go`：新增 `principalRecord`，字段为 `principalRow` 全部字段加 `Name string \`gorm:"size:256;not null;default:''"\``，`TableName()` 返回 `"principal_rows"`。
  - `migrations.go`：末尾追加 `{"identity/003", "principal-display-name-v1", []any{&principalRecord{}}, nil}`。
  - `CreatePrincipal`、`Resolve` 改用 `principalRecord`；`toPrincipal` 带上 `Name`；`FindCredential` 不变（认证路径不需要昵称）。
  - `RenamePrincipal`：按 `row_key` 更新 `name`，`RowsAffected != 1` 时返回 `fault.ErrNotFound`。
  - `ListActiveMembers`、`ListMembers`：Select 加 `p.name`。Search 改为 `(LOWER(m.subject) LIKE ? ESCAPE '\\' OR LOWER(p.name) LIKE ? ESCAPE '\\')`，两处使用同一个转义后的模式。
- [ ] **Step 5：运行 Step 3 的命令**，预期 PASS；再运行 `go test ./plugins/storage/sql/`，预期全部 PASS（旧迁移测试不受影响）。
- [ ] **Step 6：提交**：`git commit -m "feat(identity): store display names on principals"`

### Task 2：access 增加 `identity.rename`

**Files：**
- Modify：`plugins/access/default/access.go`
- Test：`plugins/access/default/access_test.go`

**Interfaces：**
- Produces：固定操作 `identity.rename`，resource 为目标 Subject。满足以下任一条件即允许：`resource == p.ID`（本人，人或 Agent 均可）；或 `m.Role == "admin" && p.Kind == "human"`（目标同租户由命令里按调用者租户 `Resolve` 保证）。

- [ ] **Step 1：写失败测试 `TestIdentityRename`**，用现有的 `fixedRelations` 风格：
  - 本人 member 改自己 → nil；
  - agent 改自己 → nil；
  - member 改别人 → `az.ErrForbidden`；
  - human admin 改别人 → nil；
  - 停用的本人 → `az.ErrForbidden`（由已有的成员检查保证）。
- [ ] **Step 2：运行**
  - 命令：`go test ./plugins/access/default/ -run TestIdentityRename -v`
  - 预期：FAIL。
- [ ] **Step 3：在 `Check` 的 switch 中加 `case "identity.rename"`。**
- [ ] **Step 4：运行 Step 2 的命令**，预期 PASS。
- [ ] **Step 5：提交**：`git commit -m "feat(access): allow self and admins to rename identities"`

### Task 3：security 改名命令与建号时设置昵称

**Files：**
- Modify：
  - `cap/security/security.go`（`Administration` 所在文件）；
  - `plugins/security/service.go`、`plugins/security/passwords.go`；
  - `cmd/taskloom-admin/main.go`。
- Test：`plugins/workspace/service_test.go`（已有的 `fixture` 会构造 `security.Service`）

**Interfaces：**
- Consumes：Task 1 的 `ValidName`、`RenamePrincipal`、`Principal.Name`；Task 2 的 `identity.rename`。
- Produces：
  - `security.Administration` 新增 `Rename(ctx context.Context, credential, key string, value RenameInput) error`；
  - `type RenameInput struct{ Tenant, Subject, Name string }`；
  - `UserInput` 加 `Name`；
  - `security.AdminInput`（`plugins/security`）加 `Name`；
  - Agent 的 `Create` 使用传入的 `Principal.Name`。

- [ ] **Step 1：写失败测试**
  - `TestRenameSelfAdminAndReplay`：
    - 管理员把 member `alice` 改为 `"爱丽丝"` → nil，`/people` 等价查询 `People` 中 `alice.Name == "爱丽丝"`；
    - `alice` 改 `bob` → `az.ErrForbidden`；
    - 同键同值重放 → nil，事件游标只前进一条 `access.changed`；
    - 同键不同值 → `fault` 码 `idempotency_key_reused`；
    - 65 字符 → 400，`Field == "Name"`；
    - 目标不存在 → `fault.ErrNotFound`；
    - 跨租户主体 → 解析不到，结果为 `fault.ErrNotFound`。
  - `TestAdminRenamesInactiveMember`：管理员停用 `bob` 后改其昵称成功；`People` 不包含 `bob`；`Members` 中 `bob.Name` 为新值。
  - `TestCreateWithName`：`CreateUser` 带 `Name:"李雷"`，Agent 的 `Create` 带 `Name:"助手"`，`Members` 中可见；`Name` 非法时返回 400。
- [ ] **Step 2：运行**
  - 命令：`go test ./plugins/workspace/ -run 'TestRename|TestAdminRenames|TestCreateWithName' -v`
  - 预期：编译失败。
- [ ] **Step 3：实现 `Rename`**
  - 先调 `ValidName`，不合法时返回 `fault.Input(fault.CodeInvalid, "Name")`。
  - 再调 `command.Run(ctx, s.d.Commands, capcommand.Request{Token, Key, Operation: "identity.rename", Resource: in.Subject}, struct{Subject, Name string}{...}, fn)`。
  - `fn` 内依次：
    - `in.Tenant != actor.Tenant` 时返回 `az.ErrForbidden`；
    - 调 `RenamePrincipal(tx, actor.Tenant, in.Subject, name)`；
    - 调 `Events.AppendEvent(tx, record.Event{Tenant, Resource: in.Subject, Kind: record.EventAccessChanged})`。
- [ ] **Step 4：建号入口接入 `Name`**
  - `CreateUser`、`Create`、`Bootstrap` 都先过 `ValidName`，再写入 `Principal.Name`。
  - 签发凭据时隐式建的 Agent 不填昵称。
  - CLI 新增 `-name` 参数（说明 `"bootstrap: display name"`），传入 `AdminInput.Name`；`recover` 模式忽略它。
- [ ] **Step 5：运行 Step 2 的命令**，预期 PASS；再运行 `go test ./plugins/... ./cmd/...`，预期 PASS。
- [ ] **Step 6：提交**：`git commit -m "feat(security): rename identities and name them at creation"`

### Task 4：HTTP 接口

**Files：**
- Modify：
  - `plugins/api/workspace/http.go`：路由；
  - `plugins/api/workspace/administration.go`；
  - `cap/workspace/workspace.go`：`Viewer` 加 `Name`；
  - `plugins/workspace/service.go`：`Viewer`。
- Test：`plugins/api/workspace/http_test.go`

**Interfaces：**
- Consumes：Task 3 的 `Rename`、`UserInput.Name`。
- Produces：
  - `PATCH /v1/account/profile`，请求 `{Name}`，op `identity.rename.self`（路由名），响应 `{ok}`；
  - `PATCH /v1/admin/identities/{id}`，请求 `{Name}`，op `identity.rename`；
  - `POST /v1/admin/identities` 的请求加 `Name`；
  - `GET /v1/me` 返回 `Name`。

- [ ] **Step 1：写失败测试 `TestProfileAndAdminRenameRoutes`**：
  - member `PATCH /account/profile {"Name":"小明"}` → 200，随后 `GET /me` 的 `Name == "小明"`；
  - member `PATCH /admin/identities/other` → 403；
  - admin `PATCH /admin/identities/other {"Name":"x"}` → 200；
  - 缺 `Idempotency-Key` → 400；
  - 未知字段 → 400；
  - `POST /admin/identities {"Subject":"n1","Kind":"human","Password":"...","Name":"新人"}` 后，`GET /admin/members` 中可见 `Name`。
- [ ] **Step 2：运行**
  - 命令：`go test ./plugins/api/workspace/ -run TestProfileAndAdminRenameRoutes -v`
  - 预期：FAIL。
- [ ] **Step 3：实现**
  - `/account/profile`：与 `/account/password` 同样在 `CanAdmin` 检查之前处理，Subject 取认证主体。
  - `/admin/identities/{id}` 的 PATCH：先过 `CanAdmin`。按 `r.Method` 与 POST `/identities` 区分，用 `r.PathValue("id")`。
  - `Viewer`：用 `s.d.Members.ListActiveMembers(tx, p.Tenant, az.MemberQuery{Subject: p.ID})` 取 `Name`，不新增 Deps。
- [ ] **Step 4：运行 Step 2 的命令**，预期 PASS。
- [ ] **Step 5：提交**：`git commit -m "feat(api): profile and admin rename endpoints"`

### Task 5：MCP `list_people` 返回昵称

**Files：**
- Modify：`plugins/api/mcp/tools.go`
- Test：`plugins/api/mcp/mcp_test.go`

- [ ] **Step 1：写失败测试 `TestListPeopleIncludesName`**：
  - 给成员设置昵称后调用 `list_people`，结果项含 `"name":"张三"`；
  - `query:"张"` 能命中该成员；
  - 未设昵称的成员 `name` 为 `""`。
- [ ] **Step 2：运行**
  - 命令：`go test ./plugins/api/mcp/ -run TestListPeopleIncludesName -v`
  - 预期：FAIL。
- [ ] **Step 3：实现**
  - 输出 map 加 `"name": x.Name`。
  - 工具说明改为“按 ID 或昵称搜索”，`query` 参数说明改为“可选：ID 或昵称中包含的文字”。
  - `ask.to`、`reassign.to` 的说明保持“list_people 返回的 subject”。
- [ ] **Step 4：运行 Step 2 的命令**，预期 PASS。
- [ ] **Step 5：提交**：`git commit -m "feat(mcp): list_people returns display names"`

### Task 6：工作台显示与编辑

**Files：**
- Modify：`plugins/api/workspace/app.html`

**Interfaces：**
- Consumes：
  - `/people` 的 `Name`；
  - `/admin/members` 的 `Name`；
  - `/me` 的 `Name`；
  - Task 4 的两个 PATCH 接口和 `POST /admin/identities` 的 `Name` 字段。

- [ ] **Step 1：加显示函数 `displayName(subject)`**
  - 从已加载的成员目录查找昵称，有昵称返回昵称，否则返回 subject。
  - 在 app.html 里查找所有直接渲染 Subject 的位置（`grep -n "Subject\|subject" app.html`），统一改用该函数。
  - 元素的 `title` 设为 subject。
- [ ] **Step 2：选择器（负责人、处理人、参与者、被提问人、项目成员）的选项文字改为 `昵称（ID）`**；无昵称时只显示 ID。
- [ ] **Step 3：顶栏账号菜单加“修改昵称”**，调用 `PATCH /account/profile`，带幂等键，网络结果不明确时沿用同一个键。成功后重读 `/me` 和成员目录。
- [ ] **Step 4：“用户与 Agent”页面**
  - 列表增加昵称列；每行加“改昵称”，调用 `PATCH /admin/identities/{id}`。
  - 新建表单增加可选的“昵称”输入框。
- [ ] **Step 5：手工验证**
  - 运行 `go run ./cmd/taskloom -base base.yaml -config config.yaml`，在浏览器打开 `http://127.0.0.1:8080/v1/app`，按 `docs/development.md` 初始化并登录。
  - 依次确认：改自己昵称后顶栏和任务卡片立即更新；管理员给另一个人设昵称后，第二个浏览器会话在 4 秒补拉内更新目录；停用成员在任务页显示 ID。
- [ ] **Step 6：提交**：`git commit -m "feat(app): show and edit display names"`

### Task 7：文档同步与全量验证

**Files：**
- Modify：`docs/api.md`、`docs/architecture.md`、`docs/mcp-adapter.md`（仅当其中描述了 `list_people` 输出时修改）

- [ ] **Step 1：`docs/api.md`**
  - 会话与管理表：`GET /me` 加 `Name`；新增 `PATCH /account/profile`、`PATCH /admin/identities/{id}`；`POST /admin/identities` 增加可选 `Name`。
  - `/people` 一行：增加 `Name`，`?q=` 改为“按 Subject 或昵称片段搜索”。
  - 权限一节：加入 `identity.rename`，规则为本人或管理员。
- [ ] **Step 2：`docs/architecture.md` 身份段**：加一句“主体有可选昵称，仅用于显示；业务、审计与历史只用 ID”，并链接到 api.md。
- [ ] **Step 3：运行 `sh scripts/check.sh all`**，预期全部 PASS（含文档链接检查和配置 `-check`）。
- [ ] **Step 4：运行 `sh scripts/check.sh race`**，预期 PASS。
- [ ] **Step 5：提交**：`git commit -m "docs: document display names"`
