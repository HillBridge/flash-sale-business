# 需求与技术方案评审

当用户明确要求“需求评审”“技术方案评审”或点名 `design-review` 时，读取并按项目根目录下的 [评审流程](skills/design-review/SKILL.md) 处理。仅引用这些词或询问用法时无需启动评审。其他任务沿用原有流程。

## 研发流程

多步骤开发或复杂修复按 [研发流程协调](skills/engineering-workflow/SKILL.md) 处理，保留上面的评审触发条件。按需读取 [功能开发](skills/feature-development/SKILL.md)、[代码评审](skills/code-review/SKILL.md) 和 [测试验证](skills/test-verification/SKILL.md)，同名流程只读一次。单独评审或验证不自动修改代码。简单的局部调整直接处理并检查。

完整 SDD 或高风险实施按 [规格与计划](skills/spec-writing/SKILL.md) 管理需求和任务。继续工作或查询进度时按 [项目恢复](skills/project-resume/SKILL.md) 读取已有记录并核对代码。只查进度时不写入。项目根目录下运行 `python3 -B skills/engineering-workflow/scripts/sdd.py resume` 可列出已有需求。保留上面的评审触发条件。

跨模块依赖和迁移使用 [架构评审](skills/architecture-review/SKILL.md)，资金链路使用 [金融专项检查](skills/financial-review/SKILL.md)，上线前判断使用 [发布评审](skills/release-review/SKILL.md)。按任务需要选择，单项评审只读，评审通过不代表授权上线。复盘时可读取 [项目经验](skills/knowledge-capture/SKILL.md) 或 [流程效果](skills/skill-evaluation/SKILL.md)。经验仅在明确要求保存时写入当前项目。

明确要求多 Agent 协作或独立交叉评审时按 [多 Agent 协作与交叉评审](skills/multi-agent-review/SKILL.md) 处理。只读评审保持只读，无法获得独立结论时说明缺口。
