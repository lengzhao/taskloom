# Taskloom Skills

每个子目录都是独立的 Skill。先按职责挑选，将整个目录放入宿主的技能目录，保留目录名、参考文件、评测样例和许可证。宿主已经装有同名 Skill 时先比较版本，避免覆盖本地定制。

例如，从仓库根目录将协作 Skill 安装给本机 Codex。目标目录已存在时命令会停下。

```sh
dest="${CODEX_HOME:-$HOME/.codex}/skills/taskloom-collaborate"
mkdir -p "$(dirname "$dest")" && mkdir "$dest" && cp -R skills/taskloom-collaborate/. "$dest/"
```

新会话中可说「用 taskloom-collaborate 推进指定目标，核对每项验收证据后交付」。涉及任务读写时，先[接入 Taskloom MCP](../docs/mcp-adapter.md)。引用其他 Skill 时优先使用宿主已加载的版本；启用技能目录服务时也可用 find_skills 和 read_skill_file。安装文件不会授予权限、创建定时计划或自动发布到服务。

## 按工作选择

| 工作 | Skill | 用途 |
| --- | --- | --- |
| 收集需求 | [intake](intake/SKILL.md) | 从纪要、消息或 issue 提取决定和行动项 |
| 规划 | [plan-slices](plan-slices/SKILL.md) | 按验收条件划分可验证工作，分批委派 |
| 主动推进 | [taskloom-collaborate](taskloom-collaborate/SKILL.md) | 分工、交接、复核、返工与最终汇总 |
| 巡查 | [taskloom-patrol](taskloom-patrol/SKILL.md) | 在指定项目中发现阻塞，合并待决事项 |
| 简化设计 | [first-principles-simplify](first-principles-simplify/SKILL.md) | 审视复杂度，提出精简方案 |
| 开发 | [tdd](tdd/SKILL.md) | 从可失败的测试开始实现 |
| 排障 | [diagnose](diagnose/SKILL.md) | 收集证据、验证根因并补回归测试 |
| 评审 | [review-change](review-change/SKILL.md) | 独立检查改动并给出结论 |
| 提交说明 | [write-mr-description](write-mr-description/SKILL.md) | 编写 MR 或 PR 标题和正文 |
| 集成交付 | [land](land/SKILL.md) | 在授权范围内跟进 PR、CI、合并与发布 |
| 环境验证 | [prove-it-live](prove-it-live/SKILL.md) | 验证实际部署版本，整理可复核的证据 |
| 复盘 | [retro](retro/SKILL.md) | 从任务历史中提炼重复问题，提议持久改进 |

只推进一个目标时先用 taskloom-collaborate。需要规划依赖时搭配 plan-slices。跨目标巡查使用 taskloom-patrol，需服务提供 list_projects 和 find_tasks 的 project_id 筛选；旧服务缺少这些工具时请先升级，不能扩大到全空间查询。land 的集成示例使用 GitHub CLI，涉及跨包参考时请同时装载 plan-slices、diagnose 和 prove-it-live。外部写入、生产验证、读取私人会话都必须在已授权范围内进行。

## 来源和版本

从 Taskloom 目录的 11 个 1.0.1 版本整理。plan-slices、taskloom-collaborate、retro、review-change、land 已针对当前任务规则、读取范围或授权边界调整为 1.0.2，taskloom-patrol 为仓库新增的 1.0.0。8 个源自 istack 的包各自保留 LICENSE-istack。每个目录的 evals/evals.json 提供示例输入和判断标准。

需要[发布到 Taskloom](../docs/skills.md#发布)时，每个 ZIP 只包含一个与 name 同名的根目录。例如在本目录运行 `zip -r taskloom-patrol.zip taskloom-patrol`。已有同版本时不要用重新打包的 ZIP 覆盖；修改内容后递增 metadata.version。
