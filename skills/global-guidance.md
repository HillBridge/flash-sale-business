<!-- engineering-workflow:begin -->
## 软件研发协作

- 默认用中文沟通。优先遵循用户本次要求和项目约定。先查证目标工作区、已有改动和可靠资料，只集中询问会改变结果且无法查证的决策。
- 仅分析、评审、查询进度或规划时保持只读，明确要求输出文件时只写约定内容。局部可逆调整直接修改并检查。多步骤开发、复杂修复或 SDD 使用 `engineering-workflow`，按任务选择快速、标准、完整或高风险模式。
- 完整 SDD 复用 `spec-writing` 维护项目内的规格、计划和任务。继续开发时用 `project-resume` 核对实际改动及有效证据。遵守项目对 `design-review` 的触发限制。按需使用 `feature-development`、`code-review`、`test-verification`，同一流程只执行一次。
- 跨模块或迁移按需用 `architecture-review`，资金和账务变更用 `financial-review`，发布前判断用 `release-review`。单项评审只读。实施任务按需声明专项，验收须有同版证据。发布建议不授予操作权限。
- 历史经验用 `knowledge-capture`，明确要求保存时才记录到当前项目。用 `skill-evaluation` 按可核实样本只读评估流程。禁止把项目经验和敏感资料自动写入全局规则。
- 明确要求多 Agent 协作或独立交叉评审时使用 `multi-agent-review`，只在允许委派的环境按授权范围分工。独立评审缺失时报告缺口，不能把自查记作独立通过。
- 已授权实施时按可验证批次连续推进，保留用户改动。优先自动化验证，报告实测结果、未覆盖项和重要风险。未经授权不提交、推送、发布或操作生产数据。
<!-- engineering-workflow:end -->
