# Agent 所属人自助管理 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 有效人类成员能在自己名下新建 Agent，并为自己的 Agent 签发凭据、作废全部凭据、停用/启用、改名；管理员能力不变。

**Architecture:** 复用 `commands/security` 现有命令逻辑，新增所属人入口走新的 `agent.*` 授权操作；`access/default` 解析目标 Agent 的所属人判定资格；`api/workspace` 新增非 admin 的 `/agents` 路由；工作台扩展现有 `#/agents` 页。

**Tech Stack:** Go（PluginKit、GORM/SQLite）、原生 JS 工作台。

**Spec:** `docs/superpowers/specs/2026-12-11-agent-self-service-design.md`

## Global Constraints

- 只能在自己名下建 Agent；客户端不传 Agent ID，服务端生成 `agent-` + 12 位小写十六进制（`[0-9a-f]{12}`）。
- 每个所属人有效 Agent 上限 10（按 Active 计，停用的不计）；超限返回 `fault.Conflict("agent_limit")`（HTTP 409）。
- 凭据有效期规则与现有 `credential()` 相同（`domain.MaxCredentialLifetime`）；明文只在首次响应返回，幂等重放只回 ID。
- 所属人只能作废某 Agent 的**全部**凭据（`Credentials.RevokeSubjectCredentials`），不提供逐张撤销。
- 授权操作名：`agent.create`（resource = 所属人 subject，必须等于调用者）、`agent.issue`、`agent.revoke`、`agent.activate`（resource = Agent subject）；`identity.rename` 增加「目标是调用者自己的 Agent」。只有有效**人类**成员可通过；管理员（人类）对本租户任一 Agent 通过；Agent 调用一律拒绝。
- 现有 `identity.create/issue/revoke`、`member.set` 及 `/admin/*` 行为不变。
- 不加配置开关，不做所属人转移。
- 每个写命令都走 `command.Run`（幂等 + 审计）；状态变化追加 `record.EventAccessChanged`，与 `SetMember`/`Rename` 一致。
- 提交信息结尾：`Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`。
- 验证：`sh scripts/check.sh all` 与 `sh scripts/check.sh race`。

## Review Focus

1. 普通成员对**别人**的 Agent（或对一个人类 subject）调用 issue/revoke/activate/rename → 403，且不产生凭据。
2. Agent 用自己的凭据调用 `/agents` 任一写接口（包括管理自己）→ 403。
3. 同一 Idempotency-Key 重放 `POST /agents` → 返回同一个 Subject，不建第二个 Agent、不重复计入上限。
4. 第 11 个有效 Agent 被拒；停用一个后可再建。
5. `/agents/{id}/credentials` 与 `/agents/{id}/credentials/revoke` 不能被 `/admin` 的 `/credentials` 后缀路由误吞（路由顺序）。

---

### Task 1: access — 所属人授权规则

**Files:**
- Modify: `plugins/access/default/access.go`（Deps、New、Check）
- Modify: `base.yaml`（`access.deps` 加 `principals: sql`）
- Test: `plugins/access/default/access_test.go`

**Interfaces:**
- Produces: `access.Deps.Principals identity.PrincipalReader` (`json:"principals"`)，New 时必填；操作 `agent.create`、`agent.issue`、`agent.revoke`、`agent.activate`，及扩展后的 `identity.rename`。
- 现有测试里所有 `access.New(access.Deps{...})` 需补一个 principals fake。

- [ ] **Step 1: 写失败测试 `TestAgentOwnerSelfService`**：表驱动，principals fake 含 `agent-own`(agent, OwnerID "zs")、`agent-other`(agent, OwnerID "ls")、`ls`(human)。断言：
  - member `zs`(human)：`agent.create` on "zs" 允许，on "ls" 拒绝；`agent.issue/revoke/activate`、`identity.rename` on "agent-own" 允许，on "agent-other" 拒绝，on "ls"（人类）拒绝，on 不存在的 subject 拒绝（ErrForbidden，不是 NotFound 泄露）。
  - admin `boss`(human)：四个 `agent.*` on "agent-other" 允许；`agent.create` on "boss" 允许。
  - Agent 调用者 `agent-own`(agent)：`agent.issue` on "agent-own" 拒绝；`agent.create` on "agent-own" 拒绝；`identity.rename` on 自己仍允许（现有规则）。
  - 非活跃成员（fixedRelations 非 active）全部拒绝。
- [ ] **Step 2: 运行** `go test ./plugins/access/...`，预期编译失败或用例失败。
- [ ] **Step 3: 实现**：Check 中新增 case；`agent.create`：`p.Kind=="human" && (resource==p.ID || admin)`；其余三个：`p.Kind=="human"` 且 `Principals.Resolve(ctx, p.Tenant, resource)` 得到 Kind=="agent" 且 (OwnerID==p.ID 或 admin)；Resolve 返回 NotFound 时一律 ErrForbidden。`identity.rename` 在原条件不满足时追加同样的所属人判断（仅 human 调用者）。
- [ ] **Step 4: 加** `base.yaml` 依赖，运行 `go test ./plugins/access/... && sh scripts/check.sh all`，预期 PASS。
- [ ] **Step 5: Commit** `feat(access): let owners manage their own Agents`

### Task 2: 所属人自己的 Agent 列表（含已停用）

**Files:**
- Modify: `cap/authorization/*.go`（`MemberDirectory` 加方法）
- Modify: `plugins/storage/sql/members.go`
- Modify: `cap/directory/*.go`（`Queries` 加方法）、`plugins/directory/directory.go`
- Test: `plugins/storage/sql/store_test.go`、`plugins/directory/directory_test.go`

**Interfaces:**
- Produces: `MemberDirectory.ListOwnedAgents(ctx, tenant, owner string) ([]DirectoryMember, error)` —— 该所属人名下全部 Agent（含停用），按 subject 排序。
- Produces: `directory.Queries.OwnAgents(ctx, credential string) ([]authorization.DirectoryMember, error)` —— 调用者须为有效人类成员，否则 ErrForbidden；返回 `ListOwnedAgents(p.Tenant, p.ID)`。

- [ ] **Step 1: 失败测试** `TestListOwnedAgentsIncludesInactive`：zs 名下 b1(active)、b2(inactive)，ls 名下 b3 → 返回 [b1(Active true), b2(Active false)]，不含 b3、不含人类。`TestOwnAgentsRequiresHuman`：Agent 凭据调用 → ErrForbidden；人类调用 → 只见自己的。
- [ ] **Step 2: 运行**确认失败。
- [ ] **Step 3: 实现**：SQL 与 `ownedAgents` 同 join，但去掉 `m.active` 过滤，选出 Subject、Name、Kind、OwnerID、Role、Active。其他实现了 `MemberDirectory` 的 fake 同步补方法。
- [ ] **Step 4: 运行** `go test ./plugins/storage/... ./plugins/directory/...`，PASS。
- [ ] **Step 5: Commit** `feat(directory): list a person's own Agents, inactive included`

### Task 3: security — 所属人命令

**Files:**
- Modify: `cap/security/*.go`（`Administration` 加 4 个方法与输入类型）
- Modify: `plugins/security/service.go`（Deps 加 `Agents authorization.AgentLister` `json:"agents"`；4 个方法）
- Modify: `base.yaml`（`security.deps` 加 `agents: sql`）
- Test: 新建 `plugins/security/own_agents_test.go`（复用 `fixture_test.go` 的装配）

**Interfaces:**
- Consumes: Task 1 的操作名。
- Produces（加入 `security.Administration`）：
  - `CreateOwnAgent(ctx, credential, key, name string) (string, error)` → 新 Agent subject
  - `IssueOwnAgent(ctx, credential, key, subject string, expiresAt time.Time) (Issued, error)`
  - `RevokeOwnAgent(ctx, credential, key, subject string) error`
  - `SetOwnAgentActive(ctx, credential, key, subject string, active bool) error`
- Deps 已超 5 个（现 9 → 10）：理由写进 Deps 注释——上限计数必须与创建在同一事务里，`AgentLister` 是只读、已存在的能力，不另起插件。

- [ ] **Step 1: 失败测试**（每条一个 Test 函数）：
  - `TestCreateOwnAgent`：member zs 创建 → subject 匹配 `^agent-[0-9a-f]{12}$`，principal Kind agent、OwnerID zs、成员 Active；同 key 重放返回同 subject，AgentsOf(zs) 长度仍为 1。
  - `TestCreateOwnAgentLimit`：建满 10 个后第 11 个 `errors.Is(e, fault.ErrConflict)`；停用其中一个后可再建。
  - `TestIssueOwnAgent`：zs 为自己的 Agent 签发 → Secret 非空，用该 Secret 认证得到 Agent 主体；对 ls 的 Agent → ErrForbidden；同 key 重放 Secret 为空、ID 相同。
  - `TestRevokeOwnAgent`：签发两张后作废 → 两张都无法认证。
  - `TestSetOwnAgentActive`：停用后 Agent 凭据认证/授权失败；重新启用恢复；Role 保持 member；对人类 subject → ErrForbidden。
  - `TestAgentCannotSelfManage`：Agent 凭据调用 IssueOwnAgent(自己) → ErrForbidden。
- [ ] **Step 2: 运行**确认失败。
- [ ] **Step 3: 实现**：每个方法都用 `command.Run`，Request 的 Operation/Resource 按 Global Constraints；`CreateOwnAgent` 在 tx 内：`AgentsOf(tx, tenant, actor.ID)` 计数 ≥10 → Conflict；生成 ID（`crypto/rand` 6 字节 hex）；`CreatePrincipal` + `SetMember(Role member, Active true)` + `EventAccessChanged`；结果 bytes 为 subject 的 JSON，重放时解出返回。`IssueOwnAgent` 复用 `credential()` 与 `SaveCredential`，重放语义同 `Issue`；目标须解析为 Agent。`RevokeOwnAgent` 调 `RevokeSubjectCredentials` 并追加事件。`SetOwnAgentActive` 写 `Member{Role:"member", Active}`（目标须为 Agent）+ 事件。Name 校验用 `domain.ValidName`，空名拒绝。
- [ ] **Step 4: 运行** `go test ./plugins/security/... && sh scripts/check.sh all`，PASS。
- [ ] **Step 5: Commit** `feat(security): owner self-service commands for Agents`

### Task 4: api/workspace — `/agents` 路由

**Files:**
- Modify: `plugins/api/workspace/http.go`（Routes、serve）；新建 `plugins/api/workspace/agents.go` 放处理函数
- Test: `plugins/api/workspace/http_test.go`（新 `TestOwnAgentRoutes`）

**Interfaces:**
- Consumes: Task 2 `Queries.OwnAgents`，Task 3 四个方法，现有 `Security.Rename`。
- Routes（op 名）：`GET /agents` agents.list；`POST /agents` agent.create；`POST /agents/{id}/credentials` agent.issue；`POST /agents/{id}/credentials/revoke` agent.revoke；`POST /agents/{id}/active` agent.activate；`POST /agents/{id}/rename` agent.rename。
- 请求体：create `{Name}` → 响应 `{Subject}`；credentials `{ExpiresAt}` → Issued；revoke 无字段 → `{ok:true}`；active `{Active}` → `{ok:true}`；rename `{Name}` → `{ok:true}`。

- [ ] **Step 1: 失败测试** `TestOwnAgentRoutes`：普通成员登录后 create → list 含该 Agent → issue 得 Secret 并能用它调 `/me` → rename → active false 后 list 显示 Active false → revoke 后旧 Secret 调 `/me` 401；对别人的 Agent issue → 403；`/admin/credentials` 以普通成员调用仍 403（证明路由未被串）。
- [ ] **Step 2: 运行**确认失败。
- [ ] **Step 3: 实现**：在 serve 的 switch 中，把 `strings.Contains(path, "/agents/") || strings.HasSuffix(path, "/agents")` 分支放在 administration 分支**之前**，交给 `m.agents(w, r, token)`；`{id}` 取 `r.PathValue("id")`。
- [ ] **Step 4: 运行** `go test ./plugins/api/workspace/...`，PASS。
- [ ] **Step 5: Commit** `feat(api): /agents routes for owner self-service`

### Task 5: 工作台「我的 Agent」与文档

**Files:**
- Modify: `plugins/api/workspace/app/js/pages.js`（renderAgents、syncAgentNav）、`plugins/api/workspace/app/js/members.js`（抽出签发结果展示函数供两处复用）
- Modify: `docs/api.md`（权限表、新增 `/agents` 路由表、`#/agents` 说明）
- Test: 现有前端/嵌入检查随 `check.sh all` 运行

**Interfaces:**
- Produces: `function issuedCredentialView(issued, input, onRevoke)`（members.js）——返回展示明文、复制、下载 `taskloom-credential.json` 的节点；管理员页与「我的 Agent」页共用。

- [ ] **Step 1: 改页面**：
  - `syncAgentNav`：`viewer && viewer.Kind === 'human'` 即显示导航。
  - renderAgents：页首「新建 Agent」表单（只填名称，`POST /agents`，固定一次提交的 Idempotency-Key 直到成功）；数据来自 `GET /agents`；每个 Agent 一行显示名称、`有效/已停用`，按钮「签发凭据」（有效期选择 1/7/30/90/180/360 天，默认 30）、「作废全部凭据」、「停用/启用」、「改名」；作废和停用用 `confirm()`，文案：「执行端会在下次请求时被拒绝。」签发提示：「重新签发不会使旧凭据失效；要让旧执行端下线，请先作废全部凭据。」现有「参与的任务」列表保留在各有效 Agent 下。
  - 无 Agent 时显示「你名下还没有 Agent，可以新建一个，签发凭据后粘贴到执行端（AgentDock/AgentKit）。」
- [ ] **Step 2: 更新 `docs/api.md`**：权限表「Agent 的所属人」行补自助能力（链接到新路由表）；新增「我的 Agent」小节列 6 个路由；工作台路由表 `#/agents` 描述更新。核实并写明：所属人被停用后其 Agent 是否仍可运行（以 `plugins/access/default` 当前行为为准，不改代码）。
- [ ] **Step 3: 运行** `sh scripts/check.sh all && sh scripts/check.sh race`，PASS；本地起服务用普通账号走一遍新建 → 签发 → 作废。
- [ ] **Step 4: Commit** `feat(workspace): manage your own Agents from 我的 Agent`
