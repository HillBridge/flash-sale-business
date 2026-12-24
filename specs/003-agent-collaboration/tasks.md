# 任务与验收入口

```json
{
  "mode": "full",
  "tasks": [
    {
      "id": "TASK-001", "title": "分工、交叉评审及原验收流程衔接",
      "reqs": ["REQ-001"], "depends": [],
      "files": [
        "skills/multi-agent-review/SKILL.md", "skills/multi-agent-review/agents/openai.yaml",
        "skills/multi-agent-review/references/protocol.md",
        "skills/engineering-workflow/scripts/collaboration.py",
        "skills/engineering-workflow/scripts/sdd.py",
        "skills/engineering-workflow/scripts/next_step.py",
        "skills/engineering-workflow/SKILL.md", "skills/skill-evaluation/scripts/evaluate.py",
        "skills/test_collaboration.py"
      ],
      "checks": {
        "collaboration": "临时项目中执行分工与评审用例，限制自审、重复、过期和越序交接",
        "compatibility": "未启用协作的 SDD 与专项回归检查通过"
      }
    },
    {
      "id": "TASK-002", "title": "安装升级、全套回归及场景指南",
      "reqs": ["REQ-002"], "depends": ["TASK-001"],
      "files": ["AGENTS.md", "skills/global-guidance.md", "skills/setup.py", "skills/test_workflow.py"],
      "checks": {
        "packages": "验证各入口格式、从 12 项升级、跨目录发现、幂等和卸载恢复",
        "regression": "运行全部自动化用例",
        "guide": "核对指南覆盖七阶段、全部入口和可复制场景"
      }
    }
  ]
}
```
