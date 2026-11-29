# 身份昵称（显示名）设计

日期：2026-11-28　状态：待确认　后续：[飞书企业账号登录](2026-11-28-lark-login-design.md)依赖本设计

## 意图

用户于 2026-11-28 提出：每个用户都应有 ID 和昵称，并作为基础功能提供。现在身份只有 ID（Subject），工作台、成员目录、指派、提问处都直接显示 ID。飞书登录开通的账号 ID 形如 `lark:<user_id>`，没有昵称就无法辨认。

## 目标 / 非目标 / 反目标

- 目标：
  - 人和 Agent 都有可修改的昵称；
  - 工作台凡显示成员处显示昵称，并能看到 ID 以区分重名；
  - 成员目录可按昵称或 ID 搜索；
  - 建号时可填写昵称；
  - 本人和管理员可修改。
- 非目标：
  - 头像、邮箱等其他资料；
  - 昵称唯一；
  - 用昵称做任何权限、指派或接口参数（一律仍用 ID）；
  - 修改已有 ID；
  - 外部来源（飞书）持续同步昵称。
- 反目标：
  - 昵称变化改写历史记录或审计；
  - 为昵称把姓名复制进任务视图、commit 等不可变记录（正文与历史只存 ID）；
  - 能改别人的昵称来冒充他人而无审计。

## 约束

- 主体当前字段 `Tenant/ID/Kind/OwnerID`（`cap/identity.Principal`），存于 `principal_rows`；建号入口有：
  - 初始化 `Bootstrap`；
  - 管理员建人 `CreateUser`；
  - 管理员建 Agent `Create`；
  - 签发 Agent 凭据时隐式建 Agent（`plugins/security/service.go`）。
- 成员目录 `GET /people`（`MemberOption{Subject, Kind, OwnerID}`，按 Subject 排序分页、按 Subject 片段搜索）；管理员目录 `GET /admin/members`（`DirectoryMember`）；`GET /me`；MCP `list_people`。
- 工作台每次登录读一次成员目录，收到 `access.changed` 时重读（[api.md 变化补拉](../../api.md#变化补拉)）。
- 公共契约变更须说明必要性、兼容性与受影响消费者（AGENTS.md）；只存能核实的事实，可推导的不落库。

## 方案

| 方案 | 做法 | 取舍 |
|---|---|---|
| **A 昵称作为主体字段，只在目录中返回**（推荐） | `principal_rows` 加 `name` 列；目录类接口返回 `Name`；工作台用已加载的目录把 ID 映射为昵称；任务视图、时间线等仍只给 ID | 改动集中在身份与目录；改名立即生效于所有历史显示，不复制姓名；代价是不在有效成员目录里的人（已停用）在任务页只显示 ID |
| B 任务视图等处同时内嵌昵称 | 每个出现 ID 的读模型都连表带出昵称 | 读模型改动面大（快照、时间线、MCP 每个输出）；收益只是少一次目录查找 |
| C 单独的资料表 | 新建 profile 表存昵称等资料 | 为暂不存在的其他资料预建结构，违背最小模型 |

选 A，B、C 不采用。因此修正此前口头提议中的一点：MCP `read_task` 不额外内嵌昵称，Agent 需要时用 `list_people` 查（`list_people` 会返回昵称）。

## 设计

### 数据

- 主体增加 `Name string`。空值表示“未设置”，显示时退回 ID。旧数据不回填、不迁移内容，只加列（新迁移 `identity/00x`，沿用 `principalRow` 冻结、新 record 模型的做法）。
- 校验（`domain` 一个函数）：
  - 去掉首尾空白后 0–64 个 Unicode 字符；
  - 不含控制字符；
  - 空串即清除昵称。
- 不唯一，不建索引以外的约束。

### 写入

| 入口 | 变化 |
|---|---|
| 初始化 `Bootstrap`（CLI） | 可选 `-name` |
| `POST /admin/identities` 建用户 / Agent | 请求增加可选 `Name` |
| 签发凭据时隐式建 Agent | 不填昵称（显示 ID），之后可改 |
| 新增 `POST /v1/account/profile` `{Name}` | 本人改自己的昵称（人；Agent 用自己的凭据也可调用） |
| 新增 `POST /v1/admin/identities/rename` `{Subject, Name}`（ID 可含 `/`，不放进路径） | 管理员改本租户任一身份（沿用 `/admin` 的管理员检查） |

- 授权：在 access 增加固定操作 `identity.rename`，资源为目标 Subject。满足下列任一即可：调用者本人；同租户有效人类管理员。Agent 的所属人不单独开放（作者决定）：非管理员所属人在工作台没有入口，需要时请管理员修改，避免为此新增“我的 Agent”页面和 `/admin` 路由例外。
- 均走 `command.Run`（幂等键；命令生命周期统一生成审计 `identity.rename`，资源为目标 Subject；审计不记新旧昵称——作者决定：当前昵称在主体上可读，旧昵称没有读取方，不为它扩展 `record.Audit` 或改变 Reason 含义），同事务写 `access.changed` 事件，使工作台重读成员目录。
- 飞书登录：首次开通时用飞书姓名作为初始昵称；之后登录**不再覆盖**，与密码账号同样由本人或管理员修改（用户 2026-11-28 决定）。开通入口如何携带昵称属于飞书登录设计的范围，本设计只保证 `CreatePrincipal` 能写入 `Name`。

### 读取

- `MemberOption`、`DirectoryMember`、`/me` 增加 `Name`。
- `/people?q=` 与 MCP `list_people` 的 `query` 同时匹配 ID 与昵称（不区分大小写），排序与分页仍按 Subject 不变。
- MCP `list_people` 输出增加 `name`；工具说明改为“按 ID 或昵称搜索”。

### 工作台

- 凡显示成员 ID 处显示“昵称”，悬停或次要文字显示 ID。
- 下拉/选择器显示“昵称（ID）”。
- 目录中找不到的 ID（已停用成员）原样显示 ID。
- 本人可在账号设置里改昵称。
- 管理员在“用户与 Agent”中新增和编辑昵称。

### 文档同步

更新 `docs/api.md`（会话与管理表、`/people`、权限表加 `identity.rename`）、`docs/architecture.md` 身份段、`docs/mcp-adapter.md`（如涉及 `list_people`）。

### 验证

- 单元/集成测试：
  - 校验边界；
  - 授权（本人、管理员）与拒绝（同租户他人、Agent 所属人、跨租户、Agent 改他人）；
  - 幂等重放；
  - 改名产生 `access.changed`；
  - 搜索按昵称命中；
  - 旧数据无昵称时显示 ID；
  - 迁移在已有库上可执行。
- `sh scripts/check.sh all`、`sh scripts/check.sh race`。

## 留给实现者

- 迁移编号与 record 模型命名；
- 工作台具体布局；
- CLI 参数名。
