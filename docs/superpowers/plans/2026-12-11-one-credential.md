# 一主体一凭证 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 每个人、每个 Agent 最多一张有效签发凭证，签发即替换旧的；普通成员可自助签发/作废个人凭证。

**Architecture:** 存储层新增「只作废签发凭证、不动会话」；`commands/security` 的所有签发路径在同事务内先作废再保存；新增个人自助命令与 `/account/credential` 路由；工作台「凭证与 Agent」页。

**Tech Stack:** Go（PluginKit、GORM/SQLite）、原生 JS 工作台。

**Spec:** `docs/superpowers/specs/2026-12-11-one-credential-design.md`

## Global Constraints

- 签发凭证 = `credentialRecord.Session == false`；登录会话（`Session == true`）永不被签发路径作废。
- 签发路径全部替换：`Service.Issue`、`Service.IssueOwnAgent`、`Service.EnrollAgent`、新 `Service.IssueOwnCredential`。作废与保存在同一事务。
- 幂等重放（同 Idempotency-Key）不得再次作废，也不得返回明文（`command.Run` 的回执路径不执行 apply，保持即可）。
- 新授权操作 `credential.self.issue` / `credential.self.revoke`：resource 必须等于调用者 ID，且调用者是有效人类成员；否则 `ErrForbidden`。
- 新路由：`POST /account/credential`（op `credential.self.issue`）、`POST /account/credential/revoke`（op `credential.self.revoke`）。
- 有效期规则不变（`credential()` 校验）。
- 提交信息结尾：`Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`。
- 验证：`sh scripts/check.sh all` 与 `sh scripts/check.sh race`。

## Review Focus

1. 人给自己重签个人凭证后，自己的浏览器登录会话仍然有效。
2. 管理员给某人签发后，该人旧的签发凭证 401，但登录会话不受影响。
3. 重签 Agent 凭证后，旧 Secret 立即 401；同 key 重放不作废刚签发的新凭证。
4. Agent 调用 `/account/credential` → 403。
5. `/account/credential` 不被 `/credentials` 后缀分支误吞（路由顺序）。

---

### Task 1: 签发即替换（存储 + 所有现有签发路径）

**Files:**
- Modify: `cap/identity/identity.go`（`Credentials` 加方法）
- Modify: `plugins/storage/sql/repositories.go`
- Modify: `plugins/security/service.go`（`Issue`、`EnrollAgent`）、`plugins/security/own_agents.go`（`IssueOwnAgent`）
- Test: `plugins/storage/sql/store_test.go`、`plugins/security/own_agents_test.go`、security 包内管理员签发测试

**Interfaces:**
- Produces: `identity.Credentials.RevokeSubjectIssued(ctx, tenant, subject string) error` —— 作废该主体 `session = false` 的凭证。

- [ ] **Step 1: 失败测试**
  - `TestRevokeSubjectIssuedKeepsSessions`（store）：同一主体一张签发、一张会话 → 调用后签发凭证 revoked、会话未 revoked；其他主体不受影响。
  - `TestIssueReplacesPrevious`（security）：管理员给 Agent 签发 A、再签发 B（不同 key）→ A 认证失败、B 成功；给人签发 A 后此人密码登录得会话 S，再签发 B → A 失败、S 与 B 成功。
  - `TestIssueOwnAgentReplacesPrevious`：所属人签发 A、B → A 失败；用 B 的 key 重放 → 返回同 ID 空 Secret，B 仍有效。
  - `TestEnrollAgentReplacesPrevious`：两次 `EnrollAgent` → 第一张失败。
- [ ] **Step 2: 运行**确认失败。
- [ ] **Step 3: 实现** store 方法（`credentialRecord`，`principal_key = ? AND session = ?`, false）；三个签发路径在 `SaveCredential` 前调用它；更新所有 `identity.Credentials` 的实现/fake。
- [ ] **Step 4: 运行** `go test ./plugins/storage/... ./plugins/security/...` 与 `sh scripts/check.sh all`，PASS。
- [ ] **Step 5: Commit** `feat(security): issuing a credential replaces the subject's previous one`

### Task 2: 个人自助凭证

**Files:**
- Modify: `plugins/access/default/access.go`（`credential.self.issue`/`.revoke`）、test
- Modify: `cap/security/security.go`（`Administration` 加 2 方法）
- Create: `plugins/security/own_credential.go`；Test: `plugins/security/own_credential_test.go`
- Modify: `plugins/api/workspace/http.go`（Routes + serve 分支，放在 `/credentials` 后缀分支之前）、`plugins/api/workspace/administration.go` 或新文件；Test: `plugins/api/workspace/http_test.go`

**Interfaces:**
- Consumes: Task 1 `RevokeSubjectIssued`。
- Produces（`security.Administration`）：
  - `IssueOwnCredential(ctx, credential, key string, expiresAt time.Time) (Issued, error)` —— Operation `credential.self.issue`（作废为 `.revoke`），Resource = 认证主体 ID（命令内取 actor；Request.Resource 由调用方传入本人 subject——与 `CreateOwnAgent` 同样做法：签名加 `subject string` 参数，事务内 `subject != actor.ID` → ErrForbidden）。最终签名：`IssueOwnCredential(ctx, credential, key, subject string, expiresAt time.Time)`。
  - `RevokeOwnCredential(ctx, credential, key, subject string) error` —— 只作废签发凭证（`RevokeSubjectIssued`），会话保留。

- [ ] **Step 1: 失败测试**
  - access：`credential.self.issue`/`.revoke` 人类本人允许；他人、Agent、非活跃成员拒绝。
  - security：`TestIssueOwnCredential`（签发得 Secret 可认证；再签发旧的失效；会话仍有效；重放空 Secret）；`TestRevokeOwnCredential`（签发凭证失效、会话有效）；`TestOwnCredentialRejects`（subject≠本人、Agent 调用 → ErrForbidden）。
  - HTTP：`TestAccountCredentialRoutes`：成员用会话签发 → 用 Secret 调 `/me` 200 → 再签发旧 Secret 401 → 会话仍可调 `/me` → revoke 后新 Secret 401、会话仍 200；Agent 凭证调用 → 403。
- [ ] **Step 2: 运行**确认失败。
- [ ] **Step 3: 实现**；HTTP 层用 `Queries.Viewer`/`Identity.Authenticate` 取本人 subject 传入。
- [ ] **Step 4: 运行** focused tests 与 `sh scripts/check.sh all`，PASS。
- [ ] **Step 5: Commit** `feat: people issue and revoke their own credential`

### Task 3: 工作台与文档

**Files:**
- Modify: `plugins/api/workspace/app/index.html`（导航文字「凭证与 Agent」）、`app/js/pages.js`（renderAgentSetup：页首「我的凭证」面板；Agent 卡片按钮文案）、`app/js/members.js`（管理员签发说明改为替换语义）、`app_test.go`
- Modify: `docs/architecture.md`（身份、凭据与审计：一主体一凭证为权威描述）、`docs/api.md`（新增 `/account/credential*` 行、`/admin/credentials` 与 `/agents/{id}/credentials` 说明改为替换、`#/agent-setup` 行）、`deploy/agent/issue-credential.sh` 注释

- [ ] **Step 1: 页面**：「我的凭证」面板：有效期选择（1/7/30/90/180/360 天，默认 30）、按钮「签发新凭证」（复用 `issuedCredentialView`，明文只在本次访问；同天数重试沿用同一 ExpiresAt）与「作废我的凭证」（`confirmDialog`：「作废后，使用它的脚本或客户端会在下次请求时被拒绝。登录不受影响。」）；面板说明：「每人只保留一张个人凭证，签发新凭证会立即作废旧的。登录不受影响。」Agent 卡片按钮改为「签发新凭证」「作废凭证」，提示改为「每个 Agent 只保留一张凭证：签发新凭证会立即作废旧的，旧执行端下次请求即被拒绝。」管理员页说明删去「新增凭据不会自动撤销旧凭据」，改为「签发会替换该成员原有的凭据」。
- [ ] **Step 2: 文档**按 Files 列表更新，规则只在 architecture.md 写一次，其余链接。
- [ ] **Step 3: 运行** `node --check`、`sh scripts/check.sh all`、`sh scripts/check.sh race`，PASS。
- [ ] **Step 4: Commit** `feat(workspace): 凭证与 Agent page with your own credential`
