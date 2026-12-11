# Agent 所属人自助管理设计

日期：2026-12-11　状态：待审阅

## 为什么

现在建 Agent、签发/撤销凭据、启停、改名全部只有租户管理员能做（`plugins/access/default/access.go` 的 `identity.create/issue/revoke`、`member.set` 均要求 admin）。用飞书登录的普通用户想接入自己的执行端（AgentDock/AgentKit），只能找管理员。目标：**每个普通用户能自己申请并绑定属于自己的 Agent**，管理员保留全局管理与审计。

## 目标

- 有效人类成员可以在自己名下新建 Agent（所属人固定为自己）。
- 所属人可为自己的 Agent 签发凭据（明文只返回一次，用户粘贴到执行端）、作废其全部凭据、停用/重新启用、改名。
- 工作台「我的 Agent」页承载这些操作。
- 管理员现有 `/admin/*` 能力不变，仍可管理任何 Agent；所有自助操作走现有命令生命周期，进入审计。

## 非目标

- 不做所属人转移（用户已明确）。
- 不做执行端申请 + 用户批准的设备授权流程（已选「工作台发 token，用户粘贴」）。
- 不做部署开关：所属人自助是固定权限规则。
- 不新增凭据列表/逐张撤销给所属人（见下文取舍）。

## 反目标（即使能跑也算失败）

- 普通用户能为别人的 Agent 签发凭据，或能把 Agent 建到别人名下。
- 普通用户借此成为管理员、改人类成员的角色或启停人类成员。
- Agent 用自己的凭据管理自己或其他 Agent（Agent 不继承所属人权限）。
- 凭据明文落库或出现在日志、审计、事件中。

## 方案取舍

| 方案 | 做法 | 取舍 |
| --- | --- | --- |
| **A（已选）** | 复用现有 `security` 命令，把授权放宽为「管理员，或该 Agent 的所属人」；新增非 admin 的 `/v1/agents` 路由；扩展现有「我的 Agent」页 | 逻辑不重复，幂等/审计沿用；代价是改权限契约 |
| B | 用户提交申请，管理员审批后生效 | 管理员保有控制，但要新建申请记录与审批流程，用户仍需等待，与「方便自助」相反 |
| C | 单独写一套「我的 Agent」命令模块 | 与现有命令重复同一套逻辑，违反组合优先 |

用户选择 A。

## 设计

### 权限（`docs/api.md#权限` 新增一行）

| 身份/关系 | 能力 |
| --- | --- |
| Agent 的所属人（有效人类） | 另可：在自己名下新建 Agent（每人最多 10 个有效 Agent）；为自己的 Agent 签发凭据、作废其全部凭据、停用/重新启用、改名。不能改其所属人、不能把它设为管理员 |

落点：`access/default` 新增按目标 Agent 判断的操作，resource 为 Agent subject（新建时为所属人 subject）：

| 操作 | 放行条件 |
| --- | --- |
| `agent.create` | 调用者是有效人类成员，且 resource == 调用者自己（只能建在自己名下）；或管理员 |
| `agent.issue`、`agent.revoke`、`agent.activate` | 目标是 Agent，且其 OwnerID == 调用者（有效人类）；或管理员 |
| `identity.rename`（已有） | 现有「本人或管理员」之外，加「目标是 Agent 且所属人是调用者」 |

为解析目标的所属人，`access/default` 的 Deps 增加 `Principals identity.PrincipalReader`（Deps 由 3 个增至 4 个）。权限判断集中在 access，命令里只保留租户与对象形态校验，和现有 `identity.rename` 的做法一致。

现有 `identity.create/issue/revoke`、`member.set` 的 admin 规则不动；所属人走新的 `agent.*` 操作名，审计里能区分是管理员操作还是所属人自助。

### 命令（`plugins/security/service.go`）

新增四个所属人入口，内部复用现有逻辑，不复制业务：

- `CreateOwnAgent(ctx, token, key, Name)`：所属人取自认证主体；Agent ID 由服务端生成（`agent-` + 12 位小写十六进制），客户端不传 ID；在事务内统计该所属人名下有效 Agent 数，≥10 返回 409（`fault` 冲突）；其余与现有 `Create` 相同（建 principal + 设 member/Active）。返回新 Subject。
- `IssueOwnAgent(ctx, token, key, Subject, ExpiresAt)`：校验目标是 Agent 后复用 `Issue` 的签发逻辑；有效期上限与管理员相同（360 天）。
- `RevokeOwnAgent(ctx, token, key, Subject)`：调用现有 `Credentials.RevokeSubjectCredentials`，作废该 Agent 全部凭据。
- `SetOwnAgentActive(ctx, token, key, Subject, Active)`：只改 Active，Role 固定 `member`；写 `access.changed` 事件，与 `SetMember` 一致。

**取舍：所属人只能「作废全部凭据」，不能逐张撤销。** 现在没有凭据列表接口，管理员页也只能撤销刚签发的那张。逐张撤销需要新增列表读模型和 ID 归属校验，而所属人的典型场景（换 token、执行端泄露）用「作废全部 + 重新签发」即可覆盖。代价：一个 Agent 有多个运行实例时，作废会让它们全部掉线。

### HTTP（`plugins/api/workspace`，新路由组，非 admin）

| 路径 | 说明 |
| --- | --- |
| GET /agents | 调用者名下的 Agent（含已停用）：Subject、Name、Active |
| POST /agents | Name → `{Subject}`；超上限 409 |
| POST /agents/{id}/credentials | ExpiresAt → 与 `/admin/credentials` 相同的 Issued（明文只在首次响应；幂等重放只回 ID） |
| POST /agents/{id}/credentials/revoke | 无字段；作废全部凭据 |
| POST /agents/{id}/active | Active |
| POST /agents/{id}/rename | Name（走现有 Rename） |

均需 `X-Taskloom-Request` 与 `Idempotency-Key`，与其他写接口相同。Agent 调用这些接口一律 403（access 要求人类）。

### 工作台（`#/agents`「我的 Agent」）

现有页面只在用户名下已有 Agent 时才显示导航，内容是这些 Agent 参与的任务。改为：

- 有效人类成员总能看到「我的 Agent」导航。
- 页首「新建 Agent」：只填名称。
- 每个 Agent 一行：名称、状态，按钮「签发凭据」「作废全部凭据」「停用 / 启用」「改名」；下面保留现有的参与任务列表。
- 签发凭据：选有效期（默认 30 天），结果区沿用管理员页的展示与下载（`taskloom-credential.json`），明文只在本页面内存中，离开即消失；提示「重新签发不会使旧凭据失效；要让旧执行端下线请先作废全部凭据」。
- 作废与停用需二次确认，文案说明执行端会在下次请求时被拒。

```
我的 Agent                                  [+ 新建 Agent]
┌──────────────────────────────────────────────────────┐
│ GoChainKit 执行器   有效                              │
│ [签发凭据] [作废全部凭据] [停用] [改名]               │
│ 参与的任务：GCK-3 …                                   │
└──────────────────────────────────────────────────────┘
```

### 文档与配置

- `docs/api.md`：权限表加所属人能力；新增 `/agents` 路由表；`#/agents` 描述更新。
- `docs/core-contracts.md`：如有 Agent 归属相关契约条目，补一句所属人自助边界。
- `deploy/agent/issue-credential.sh` 与离线 `enroll-agent` 保留不变（运维通道）。
- 无新配置项；`base.yaml` 只需给 `access` 节点补 `principals` 依赖。

## 已确认的约束

- 不做所属人转移；不做设备授权流程；不加开关。
- 每人有效 Agent 上限 10；凭据最长 360 天；明文只返回一次。
- 管理员能力不变。

## 我做的判断（审阅时请核对）

1. Agent ID 服务端生成，格式 `agent-<12 hex>`，用户只起名。
2. 所属人只能作废全部凭据，不提供逐张撤销。
3. 停用的 Agent 也计入列表，但不计入 10 个上限（上限按有效 Agent 计）。
4. 权限判断放在 access（新增 `agent.*` 操作），而不是写在命令里。
5. 所属人本人被停用后，其 Agent 不能被他管理，Agent 本身是否继续可用沿用现有规则（现状：Agent 成员资格独立，不随所属人停用）——实现时以代码现状为准并在文档写明。

## 留给实现者

- 有效 Agent 计数的存储查询放在哪个现有接口（优先扩展已有 `AgentLister`）。
- 幂等重放与审计字段沿用 `command.Run`，按现有测试模式补 access 表驱动测试、命令测试与 HTTP 测试。
- 前端组件复用管理员页签发结果的展示/下载代码。
