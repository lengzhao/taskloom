# Taskloom 架构整改

以 `9776554` 为整改起点。按优先级列出实现、验证和剩余风险。压测环境、数字和复现命令见[性能基准](docs/performance.md)。

## P1

- [x] **恢复提醒**。Agent 暂时失去唤醒权限时保留原活动时间，最迟 15 分钟后再次检查资格。终态和业务等待仍由任务变化触发。回归覆盖停用跨档、恢复、去重和下一档，见 [TestReminderRestoredAfterReactivation](plugins/scenario/reminder_test.go)。
- [x] **全局锁评估**。保留写锁及事件序号机制。已测单写、并发写、跨租户和多个 Store 共享数据库。增加[独立 PostgreSQL 压测](scripts/bench-postgres.sh)，同时修复空库迁移时独占连接被重复申请造成的启动阻塞。该修复仅涉及迁移会话。
- [x] **批量释放等待**。新增 task/006 索引，按 200 个等待者分页，每页去重后批量查阶段、清除等待。保留终态、等待版本和逐任务事件同事务提交。覆盖[完成与取消](plugins/scenario/wait_test.go)、[跨页回滚](plugins/scenario/wait_load_test.go)和[升级重入](plugins/storage/sql/wait_migration_test.go)。

## P2

- [x] **等待环检测**。批量遍历显式依赖与子任务，保留直接依赖鉴权和隐藏路径统一冲突。覆盖宽图、深链及混合环，见[场景与基准](plugins/scenario/wait_load_test.go)。
- [x] **提醒策略归属**。由 [reminder-events](plugins/notify/reminder/events.go) 在写入事务内更新时钟，读取时判定过期。自定义装配需检查 [events 配置](docs/configuration.md)。覆盖回滚、重启和并发扫描。
- [x] **事件补拉**。按任务去重，每批读取最多 400 个时钟。1,000 条不同任务提醒最多执行 4 条 SQL，保留游标及逐条鉴权。覆盖[查询预算](plugins/storage/sql/view_reads_test.go)、[跨页、跨租户及过期](plugins/storage/sql/load_test.go)。
- [x] **飞书历史等待**。等待与 wait.set 动态在同一事务内通过 CommitID 关联。旧记录和不匹配的动态只附任务入口，跨项目依赖保持隐藏。覆盖[同作者、原因、时间的不同记录](plugins/notify/lark/topic_card_test.go)。

## 保留观察

- [ ] **极端扇入**。分页限制每批读取量，单个终态事务仍随解除数量增长。若实际热点导致写入延迟超出业务目标，先评估批量写入事件与时钟。拆分事务会改变原子可见性，需另行决策。
- [ ] **锁粒度**。如需扩大并行写能力，使用实际租户分布、热点和业务命令复测。调整前需验证提交顺序、断线补拉、并发环检测与权限即时撤销。
