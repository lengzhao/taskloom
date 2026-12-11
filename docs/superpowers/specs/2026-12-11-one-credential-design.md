# 每人、每个 Agent 只保留一张签发凭证

日期：2026-12-11　状态：已批准

## 为什么

现在签发凭证是追加：旧凭证继续有效，一个 Agent 可同时持有多张（每张代表一个运行实例），人只能由管理员签发。用户要求：**人和 Agent 都可以有凭证，但每个主体只保留一张**；普通成员能给自己签发个人凭证（供自己的脚本/MCP 客户端使用）。

## 规则

- 每个主体（人或 Agent）最多一张有效的**签发凭证**。登录会话（`session = true` 的凭证）不计入，也不受影响。
- 任何签发路径都在同一事务里先作废该主体已有的签发凭证，再保存新的：管理员 `/admin/credentials`、所属人 `/agents/{id}/credentials`、离线 `taskloom-admin -mode enroll-agent`、新增的个人自助签发。
- 有效期规则不变（`domain.MaxCredentialLifetime`）；明文只在首次响应返回；幂等重放只回 ID，不会再作废一次。
- 后果：重签后，用旧凭证的执行端在下一次请求即得 401（不再只是认领时被挡）；同一 Agent 不能再同时跑多个实例。

## 个人自助

- `POST /v1/account/credential` `{ExpiresAt}` → Issued：给自己签发，替换旧的。
- `POST /v1/account/credential/revoke` `{}` → `{ok:true}`：作废自己的签发凭证（不动登录会话）。
- 授权操作 `credential.self.issue` / `credential.self.revoke`，resource = 调用者本人；只允许有效人类成员（Agent 调用 403）。

## 工作台与文档

- 导航「管理 › Agent 接入」改名为「凭证与 Agent」（路由仍为 `#/agent-setup`）；页首新增「我的凭证」：签发（替换旧的）、作废。
- Agent 卡片按钮：「签发新凭证（替换旧的）」「作废凭证」；提示改为「签发新凭证会立即作废旧凭证，旧执行端下次请求即被拒绝」。
- 管理员「成员与 Agent」签发说明同步改为替换语义。
- `docs/architecture.md`（身份、凭据与审计）为该规则的唯一权威描述；`docs/api.md` 路由表与 `deploy/agent/issue-credential.sh` 注释链接或对齐。

## 取舍

| 方案 | 取舍 |
| --- | --- |
| **签发即替换（已选）** | 规则简单，模型「一主体一凭证」；代价是不能多实例并跑 |
| 保留多张、限制数量 | 仍需逐张管理与列表接口，与用户要求不符 |

## 不做

- 不迁移已存在的多张凭证：下次签发时一并作废。
- 不做凭证查看（是否存在、到期时间）接口。
- 撤销路由沿用：`/agents/{id}/credentials/revoke` 仍作废 Agent 的全部凭证（Agent 无会话），管理员按 ID 撤销保留。
