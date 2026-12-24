# 实施任务

```json
{
  "mode": "full",
  "tasks": [
    {
      "id": "TASK-001",
      "title": "实现并验证三类专项评审和交接",
      "reqs": ["REQ-001"],
      "depends": [],
      "files": [
        "skills/architecture-review/SKILL.md", "skills/architecture-review/agents/openai.yaml",
        "skills/financial-review/SKILL.md", "skills/financial-review/agents/openai.yaml",
        "skills/release-review/SKILL.md", "skills/release-review/agents/openai.yaml",
        "skills/engineering-workflow/scripts/gates.py", "skills/engineering-workflow/scripts/sdd.py",
        "skills/engineering-workflow/scripts/next_step.py", "skills/engineering-workflow/references/records.md",
        "skills/spec-writing/SKILL.md", "skills/test_reviews.py", "skills/test_sdd.py"
      ],
      "checks": {
        "reviews": "验证只读分流、专项顺序、失败阻塞和证据过期",
        "compatibility": "旧版 SDD 回归全通过，原订单任务仍为 verified"
      }
    },
    {
      "id": "TASK-002",
      "title": "实现经验沉淀、效果评估与全套安装兼容验证",
      "reqs": ["REQ-002", "REQ-003"],
      "depends": ["TASK-001"],
      "files": [
        "AGENTS.md", "skills/engineering-workflow/SKILL.md", "skills/project-resume/SKILL.md",
        "skills/knowledge-capture/SKILL.md", "skills/knowledge-capture/agents/openai.yaml",
        "skills/knowledge-capture/scripts/knowledge.py", "skills/skill-evaluation/SKILL.md",
        "skills/skill-evaluation/agents/openai.yaml", "skills/skill-evaluation/scripts/evaluate.py",
        "skills/global-guidance.md", "skills/setup.py", "skills/test_workflow.py", "skills/test_learning.py"
      ],
      "checks": {
        "learning": "真实 SDD 数据验证经验保存、过期、替代、只读统计与比较",
        "upgrade": "七项升级到十二项，检查重复运行、跨项目发现与恢复原配置",
        "regression": "全套自动化用例和十二项格式校验通过"
      }
    }
  ]
}
```
