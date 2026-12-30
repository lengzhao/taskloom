# Taskloom

面向人与 Agent 协作的任务系统：人负责，人或 Agent 处理，以可追溯的任务、commit 时间线和结果证据组织工作。名称暂定，未核验商标或域名。

## 范围

建设任务系统，以及作为独立模块组的 skill 交付控制面（见 [Skill 交付控制面](docs/skills.md)）；复用已有管理平台及 Agent 运行能力，不建设模型推理、工具执行、上下文组装或远端派发。采用模块化单体：接口清晰的模块通过 Deps 与两层配置组合，共享一个 SQL 事务边界；只存能核实的事实，流程步骤由事实推导。

## 当前状态

**升级提示**　任务定义和父任务仅在创建时指定。取消与完成均不可逆，所有活跃直接子任务都会阻止父任务提交。旧的任务修改、改名、重挂与重开接口已移除。已有旧任务的数据库不能直接升级，请保留旧库，使用独立新库验证。详见[存储说明](docs/architecture.md)和[任务流程](docs/task-flow.md)。

- 已实现（本地 SQLite）：存储、事务、幂等与审计；人与 Agent 身份、密码登录与凭证；任务与 commit 时间线；分配、认领、提交、验收（通过/退回）、取消；提问与回答；空间与项目（项目成员可见项目内任务）；更换负责人；变化补拉与工作台新待处理提醒；MCP 接入；内嵌工作台；AgentKit 适配插件（按任务唤醒/steer，已真实联调）；skill 发布、审核、检索与交付判定（[覆盖示例](examples/skills/skills.config.yaml)装配；embedding 可选，语义检索未接真实 embedding 服务验证）。
- 新建顶层任务须提供 `ProjectID`，子任务默认继承父项目。历史无项目任务继续保留。Agent 先用 `list_projects` 查找合适项目，必要时用 `create_project` 新建，见 [MCP 工具](docs/mcp-adapter.md)。
- 已实现单父任务树与子任务提交限制；Agent 可新建顶层任务（负责人默认为所属人，见 [C25](docs/core-contracts.md#契约验收案例)），执行中的 Agent 可拆分本任务；创建时可指定验收方式（Agent 建的任务默认 none）并同事务分配处理人（Agent 可分配范围由部署配置限定），见 [C23](docs/core-contracts.md#契约验收案例)。任务可按层级（由父子关系推导）和空间级受管标签筛选；负责人用内置标签把任务标为目标，工作台的"目标"页汇总其子树进度，见[层级与标签](docs/core-contracts.md#层级与标签)。尚未正式使用，不考虑兼容与迁移。现有功能已覆盖主要需求，暂无排期；新能力须先有真实读取方（不变量或消费者）再立项。本地测试不代表生产可用，详见[开发说明](docs/development.md#验证范围与已知限制)。

## 运行

- 本地：先用 `taskloom-admin` 初始化管理员并设置密码，再 `go run ./cmd/taskloom`，打开 `http://127.0.0.1:8080/v1/app`，步骤见[开发说明](docs/development.md#初始化与-agent-登记)。healthz 只表示进程存活。
- Docker：`docker build -t taskloom:local .`，再 `docker run -d --name taskloom -p 8899:8899 -v taskloom-data:/data taskloom:local`，访问 `http://localhost:8899/v1/app`。端口由 `TASKLOOM_PORT`（默认 8899）决定，Origin 默认 `http://localhost:端口`，可用 `TASKLOOM_ORIGIN` 覆盖；非 localhost 访问须走 HTTPS。首次启动前用同一数据卷执行 `docker run --rm -i -v taskloom-data:/data taskloom:local taskloom-admin -base /app/base.yaml -config /app/config.yaml -mode bootstrap -password-stdin ...`，从 stdin 输入管理员密码；不会生成管理员凭证文件。需要内部 Go 模块代理时传 `--build-arg GOPROXY="$(go env GOPROXY)" --build-arg GOSUMDB="$(go env GOSUMDB)"`（也支持 `GOPRIVATE`）；离线构建可先 `go mod vendor`。
- Agent：服务内置 MCP 端点 `POST /v1/mcp`，Agent 只需配置 URL 和凭证；在要接入的电脑上运行工作台「凭证管理」给出的一行命令（`curl -fsSL <服务>/v1/connect.sh | sh`），浏览器确认后凭证直接写入 Claude Code、Codex 或 AgentDock，见 [MCP 接入](docs/mcp-adapter.md#本机一键接入)；常驻执行 Agent 由 AgentKit 的 `platform/taskloom` 与 `presets/taskloom.yaml` 提供，凭证签发见 [MCP 接入](docs/mcp-adapter.md#示例agentkit-常驻执行-agent)。
- 检查：`sh scripts/check.sh all`、`sh scripts/check.sh race`。

## 文档

| 主题 | 文档 |
| --- | --- |
| 设计 | [架构](docs/architecture.md)、[核心契约](docs/core-contracts.md)、[任务流程](docs/task-flow.md) |
| 接口 | [API 与权限](docs/api.md)、[MCP 接入](docs/mcp-adapter.md) |
| 工程 | [两层配置](docs/configuration.md)、[开发说明](docs/development.md) |
| 方向 | [路线图：方向与立项门槛](docs/roadmap.md) |
| 协作方法 | [通用协作 Skill](skills/taskloom-collaborate/SKILL.md)：负责目标拆分、验证与交付，[项目巡查 Skill](skills/taskloom-patrol/SKILL.md) 跟进项目例外。由 Agent 宿主装载和调度 |

分期：第一阶段真实 Agent 文本闭环，第二阶段文件与任务树协作（均已完成）；原第三阶段的历史恢复、治理与迁移经重审不做。

## Agent 运行配置

「Agent 管理 → 我的 Agent」支持创建时填写运行时、模型和推理强度，也可粘贴 YAML 预览后新建。运行时是 AgentDock 已配置的本地执行器 ID。模型和强度使用该执行器支持的选项 ID。强度需要先选模型。运行时留空时沿用旧版绑定。

```yaml
name: Forge
runtime: codex
```

在「运行配置」编辑或导出已保存的配置。导出包括角色指令，分享前请检查。接入个人账号的 AgentDock 会主动提供在线执行器和模型。首次选择模型时，工作台会按需获取推理强度，无需保存或创建任务。没有在线目录时，可沿用本机配置、使用已有回报或自定义。待验证表示尚无当前版本的回报，不能据此认定配置已经生效。新版本需要配套 AgentDock 和 AgentKit，旧执行端可能忽略偏好。先升级执行端再启用。提交、分配、重试和验收接口均不接受模型选择。

AgentDock v0.2.0 接入后会对待验证的运行配置发起独立 ACP 预检。预检通过表示执行器接受了配置。执行任务时还会重新确认，页面会区分预检和执行回报。

在「执行环境」查看设备及授权。设备首次授权需要在本机运行 `agentdock setup --taskloom-account --taskloom-device MyMac --taskloom-auto codex` 并重启 AgentDock。之后在「Agent 管理」选择运行时，只有一台已授权设备时自动选中，多台时明确选择，也可手动接入。复制与 YAML 导入沿用新建规则，不携带设备身份或凭证。

点击运行配置摘要即可编辑。待接入表示尚无绑定或未授权，离线表示指定设备未上报该执行器，异常时检查绑定和执行器。自动接入仅适用于本人的个人 Agent，设备离线时不会自动转移。手动绑定请保留「手动接入」。预检和任务执行的确认分别展示。
