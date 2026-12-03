# 增量时间线与 MCP 双版本实现计划

目标：常驻 Agent 只读未读时间线，并允许新 MCP 客户端直接调用。

设计：扩展现有只读查询的 TimelineFilter（Before、可选 After、Limit），使用已有 SQL List 正序分页，不保存读取位置。默认最新页不变；after=0 从头读取，Before/After 互斥。HTTP 默认 100 条，MCP 20 条，增量页返回 More/next_after。每次重新鉴权，任务快照仍为当前事实。commit.Reader 增加已有 List 只读方法，不增加 Deps 或插件。

MCP 保留 2025 握手版本；2026-07-28 使用逐请求 _meta、header/body 一致校验、server/discover、resultType、私有缓存声明；拒绝未知版本并列出支持列表。新版幂等使用可选 Idempotency-Key（跨 RPC id 重试）；缺省每次独立，避免合法复用 RPC id 吞写。不新增运行时、扩展或会话存储。协议规则以官方 2026-07-28 basic/versioning、basic/index、basic/transports/streamable-http 和 server/discover 为据。

消费者：HTTP 工作台保持默认行为；MCP Agent 可使用 after。Go 查询消费者同步迁移到显式过滤参数，部署配置与数据库无需变化。

- [x] 写 HTTP/MCP 多页增量、不重复不遗漏、无新记录、非法参数及授权测试，观察失败。
- [x] 复用 SQL 正序读取，扩展只读查询并更新 HTTP/MCP 和现有调用方。
- [x] 写新旧协议、发现、元数据、头部不匹配、未知版本和真实工具调用测试，观察失败后实现。
- [x] 同步 API/MCP 文档；运行局部测试、all、race，检查 diff。

验证：最终代码的 `sh scripts/check.sh all` 与 `sh scripts/check.sh race` 均通过（GOCACHE 使用临时目录；HTTP 集成测试在获准的本地监听环境运行）。独立审查发现的新版 RPC id 复用问题已修复并复核。未进行外部 Agent 或生产验收。
