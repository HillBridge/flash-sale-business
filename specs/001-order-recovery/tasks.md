# 订单恢复任务

```json
{
  "mode": "high-risk",
  "tasks": [
    {
      "id": "TASK-001",
      "title": "核对购买标识复用和空用户拦截",
      "reqs": ["REQ-001"],
      "depends": [],
      "files": ["frontend/app.js", "frontend/tests/app.test.cjs"],
      "checks": {
        "retry": "^lost response — 同一用户重试复用原标识，订单可恢复并模拟支付",
        "failure": "^empty local user — 空白用户的购买请求数为零"
      }
    },
    {
      "id": "TASK-002",
      "title": "核对超时恢复和缺失回执展示",
      "reqs": ["REQ-002"],
      "depends": ["TASK-001"],
      "files": ["frontend/app.js", "frontend/tests/app.test.cjs"],
      "checks": {
        "timeout": "^timeout unlocks — 按钮恢复，查单请求与首次购买使用同一标识",
        "failure": "^paid orders — 无模拟回执时不得补造记录"
      }
    }
  ]
}
```
