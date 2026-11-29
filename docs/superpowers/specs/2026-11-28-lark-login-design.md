# 飞书企业账号登录设计

日期：2026-11-28　状态：**已弃用**，由[通用 OAuth 2.0 登录设计](2026-11-29-oauth-login-design.md)取代（用户 2026-11-29 决定先支持标准协议，飞书改为按配置接入）

## 意图

让**指定的一个飞书企业**里的员工用飞书账号直接登录 Taskloom 工作台，不需要管理员逐个建号、发密码。

## 目标 / 非目标 / 反目标

- 目标：浏览器“用飞书登录”；只接受配置的飞书企业；首次登录自动开通为普通成员；之后同一飞书用户总是落到同一 Taskloom 身份。
- 非目标：Google/Gmail 等其他提供方（有需要时再加独立模块）；同步飞书通讯录、部门、离职事件；把已有密码账号与飞书账号合并；Agent 用飞书登录（Agent 仍用签发凭据）；多个飞书企业。
- 反目标（技术上可用但算失败）：
  - 其他企业或个人飞书账号能进入空间。
  - 飞书登录自动获得管理员。
  - 为此改变会话模型、权限判断或另建一套凭据。
  - 在 SQL 事务内调用飞书。
  - 把飞书 token 落库。

## 约束（来自现有实现与项目规则）

- 会话沿用现状：登录成功签发 1 小时 `Session=true` 凭据，HttpOnly Cookie 持有，登出吊销（`plugins/security/passwords.go` `Login`）。
- 主体只有 `Tenant/ID/Kind/OwnerID`，**没有显示名**；成员目录、搜索、界面都直接显示 Subject（`cap/authorization.MemberOption`）。
- 可信主体由认证产生；事务内不调用远端身份；不记录明文凭据；只存能核实的事实。
- 两层配置：base 不预置未启用的能力；以覆盖示例装配，密钥由 config 提供，不做隐式环境插值。
- 密码登录保留：初始化、离线恢复与管理员仍可用。

## 方案（已选 A）

| 方案 | 做法 | 取舍 |
|---|---|---|
| **A 飞书专用登录模块**（选定） | 新模块走飞书网页授权码流程，校验企业后找到或开通成员并签发会话 | 最直接；企业校验是飞书特有逻辑，就近放置。将来加 Google 再写一个模块，共用“找到或开通 → 签发会话” |
| B 通用 OIDC | 通用 OIDC 模块，飞书按 OIDC 配置 | 飞书 OIDC 非标准，无 discovery，企业校验仍要特例；为暂不需要的 Google 预建通用层 |
| C 前置认证网关 | oauth2-proxy 等在前，Taskloom 信任请求头 | 违反“可信主体由认证产生”，企业限制难做，排除 |

用户选 A。

## 设计

### 流程

1. 登录页增加“用飞书登录”，跳转 `GET /v1/session/lark`。
2. 该端点生成随机 `state`，写短期 Cookie（10 分钟，HttpOnly，**SameSite=Lax**，因为回调是从飞书跨站跳回，Strict Cookie 不会被带上），302 到飞书授权页（`redirect_uri` 为配置的回调地址）。
3. 飞书回跳 `GET /v1/session/lark/callback?code&state`：比对 state Cookie（一次性，用后清除）。
4. **事务外**用 code 向飞书换用户 token、读用户信息，取得 `tenant_key`、`user_id`（企业内稳定员工 ID）、姓名。`tenant_key` 不等于配置值时拒绝。
5. **一个事务内**：按派生 Subject 解析主体；不存在则创建 human 主体，并设为 `member`、`Active`；存在但成员已停用、或主体不是 human 时拒绝；签发 Session 凭据；写审计 `identity.login`（首次另记 `identity.create`，标明来源飞书）。
6. 回调响应设置会话 Cookie（沿用 Strict），返回一个极小的 HTML 页面，由页面再跳 `/v1/app`。不用 302：跨站发起的重定向链中，Strict Cookie 在第一次加载 `/v1/app` 时不会被发送。

失败一律回到登录页并显示统一提示，不区分“非本企业”和“授权失败”的细节；服务端审计记录原因。

### 身份映射（不建绑定表）

Subject 由飞书事实**确定性派生**，例如 `lark:<user_id>`。因此不需要“外部账号 → 主体”绑定表：同一员工每次派生出同一 Subject。user_id 由企业分配，换应用也不变；open_id 是按应用分配的，换应用会变，所以不用。

> 可读名称由显示名基础功能提供，见文末“已定：显示名”。

### 来源区分（不存来源字段）

`lark:` 前缀是保留前缀，由此可推导主体来源，不另存“来源”事实：
- 密码建号（管理员 `CreateUser`、初始化）拒绝以 `lark:` 开头的用户名，因此 `lark:*` 主体只能由飞书登录开通，飞书登录不会落进密码账号，也不会自动合并账号。
- `lark:*` 主体不能设置或修改密码（管理员 `SetPassword`、本人 `ChangePassword` 都拒绝），保证这类主体只能经飞书实时核实后登录，离职后无法再用密码进入。
- 前缀检查放在 `domain` 层的一个函数里，密码模块与飞书模块共用。

### 离职与停用

- 每次登录都向飞书实时核实身份：离职员工无法再登录，已有会话最多 1 小时后失效。
- 不同步通讯录，Taskloom 不知道谁已离职。成员资格与任务关系保留，需管理员手动停用（与现有停用语义一致）。停用的成员再用飞书登录会被拒绝，不会被自动重新启用。

### 模块与配置

- 飞书应用类型为**企业自建应用**（实现者决定）：只有本企业可安装，`tenant_key` 校验作为第二道防线保留。获取 `user_id` 需要在开放平台开通对应权限，由部署者完成。
- 接口域名可配置（`endpoint`，默认 `https://open.feishu.cn`，国际版填 `https://open.larksuite.com`），代码不区分飞书与 Lark。
- 开通不走 `command.Run`（实现者决定）：登录不是客户端幂等命令，与密码 `Login` 一致；身份写入、成员写入、审计、会话签发同处一个事务。并发首次登录依靠主体唯一约束：冲突后重读主体再签发。

- 新插件 `identity/lark`（kind 名待定），放在 `plugins/`。HTTP 端点由它直接提供（实现 `httpapi.Module`），或挂到 `api/workspace`。前者不给 workspace-api 增加依赖，建议前者。
- 开通与签发需要在 `cap/security` 增加一个窄能力，如 `ExternalLogin(ctx, ExternalLoginInput{Tenant, Subject}) (Issued, error)`：复用 `Login` 后半段（解析/开通、成员检查、签发、审计）。只有飞书模块消费它，不暴露给 HTTP 原样调用。
- 配置（全部来自 `config.yaml` 覆盖，不进 base 默认图）：
  `appID`、`appSecret`、`tenantKey`（允许的飞书企业）、`tenant`（落入的 Taskloom 空间，单租户可省略，沿用 `SingleLoginTenant` 规则）、`redirectURL`。
- 新增 `examples/flows/lark-login.config.yaml` 作为可真实构建的覆盖示例。
- 前端 `/v1/app`：只有当服务端报告已启用飞书登录时（例如 `GET /v1/session/providers`，或在登录页静态判断，由实现者选）才显示按钮。
- 限流：回调沿用登录的按 IP 每分钟 20 次。

### 文档同步

更新以下位置里“浏览器只能密码登录”的权威描述，其他地方链接过去：
- `docs/api.md` 认证段与会话表；
- `docs/architecture.md` 身份段；
- `docs/configuration.md` 新节点；
- `docs/development.md` 启用步骤与验证范围（本地无法跑真实飞书）。

### 验证

- 单元测试用假飞书 HTTP 服务覆盖以下情形：
  - state 不匹配或缺失；
  - 外企业 `tenant_key`；
  - 首次开通；
  - 再次登录得到同一 Subject；
  - 停用成员被拒；
  - 同名 Agent 或非 human 主体被拒；
  - 飞书接口失败时不留任何记录；
  - 并发首次登录只开通一次。
- `sh scripts/check.sh all`、`sh scripts/check.sh race`。
- 真实飞书应用联调由用户在 SIT 环境完成，本地测试不代表其通过。

## 留给实现者

- 飞书具体接口版本（`authen/v1` 或 `v2` 的 access_token / user_info）与所需权限（获取 user_id），以飞书开放平台当前文档为准。
- 插件 kind 名、路由前缀、前端判断是否启用的方式、审计字段格式。

## 已定：显示名

用户于 2026-11-28 决定：每个身份都应有 ID 和昵称，并作为基础功能单独建设（独立设计，先于本设计实施）。飞书登录只在开通时提供昵称来源（飞书姓名）；Subject 固定为 `lark:<user_id>`。昵称在飞书登录后如何更新，以显示名设计为准。
