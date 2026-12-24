# 任务交接格式

从项目根目录调用同一套 `engineering-workflow/scripts/sdd.py`，下文用 `$sdd` 指向它。脚本只接收本地记录，不执行文档、日志或 JSON 中的命令。

| 操作 | 用法 |
| --- | --- |
| 创建草稿 | `python3 -B "$sdd" init login --mode full` |
| 恢复状态 | `python3 -B "$sdd" resume login` |
| 记录进度 | `python3 -B "$sdd" record login TASK-001`，从标准输入接收单个 JSON 对象 |

`init` 仅用于完整或高风险需求。在 `specs/login/` 填写 `spec.md`、`plan.md` 与 `tasks.md`。`verification.md` 由脚本追加历史，表格供阅读，下方结构化记录供恢复，勿手填通过标记。没有规格的旧项目先核对旧计划和测试。恢复多个需求时按用户指定的功能选取，避免擅自切换任务。

## 版本与影响面

每次复核和验证开始前，用 `resume` 返回的任务 `revision`。版本随工作目录、需求短名、公共约束、该任务关联的需求正文、计划、任务定义、声明的文件内容和前置任务变化。关联需求变化时，核对 `changed`、`files` 和 `checks` 来定位影响。移动项目到新路径会要求重新核对。未列入清单的文件及外部服务状态无法自动探测，验收前核对真实差异和环境。

`resume` 返回的 `next_task` 是当前可继续的任务之一。只有前置任务通过才可推进。`stale` 需重新核对行为后再交接。重复记录 `implemented` 开始新一轮复核，旧记录仅供追溯。高风险任务使用 `high-risk` 模式，在计划中明确回退步骤，在任务中列出正常检查和 `failure` 异常检查。规格或计划草稿含未替换占位符时禁止交付。

## 记录约定

下列对象说明输入格式，实际执行时每次传一条，将示例版本和证据换成实值。仅记录可核实的结果。中断或受阻时用 `working` 或 `blocked` 说明已完成项、原因及下一步，恢复后重新核对。

```json
{"kind":"implemented","revision":"当前版本","evidence":"实现位置、已覆盖行为和待测内容"}
```

```json
{"kind":"review","revision":"复核开始时的版本","status":"clean","evidence":"复核范围、反例及结论，注明自查或独立评审"}
```

```json
{"id":"behavior","revision":"测试开始时的版本","status":"passed","exit_code":0,"evidence":"命令、实际用例及可观察的通过结果"}
```

评审可取 `clean`、`changes`、`blocked`。验收用 `test-verification` 的标准记录，省略 `kind` 即为检查。通过必须有非空证据与真实退出码 0，人工结果用可复现的自动断言补强，无法证实时标注 `partial` 或 `blocked`。同一轮每项取最新结果，保留先前失败。缺陷修改后重新获取版本，按实现、复核、验收的顺序记录。验证历史不是防篡改审计记录。

## 专项证据

`reviews` 是每项任务可选且不可重复的列表。未声明时保留原流程。声明后在普通复核通过、全部检查通过后依次处理 `architecture`、`financial`、`release` 中指定的项。资金专项必须用 `high-risk`。同一需求的发布评审只放在依赖其余全部任务的最终批次。跨需求和外部系统的验证另行核对。

| 专项 | 必填的证据项 |
| --- | --- |
| `architecture` | `boundaries`、`compatibility`、`isolation`、`recovery` |
| `financial` | `amount`、`authorization`、`idempotency`、`state`、`reconciliation`、`privacy` |
| `release` | `candidate`、`acceptance`、`rollout`、`monitoring`、`rollback` |

独立评审使用 `python3 -B "$sdd" assess architecture`，标准输入只传以下示例中 `items` 的值。每项请替换为真实、已脱敏的依据，最多 500 字。示例展示缺少恢复证据时的处理。汇总时确认失败优先于阻塞，所有项均通过才返回 `passed`。`assess` 通过退出码为 0，阻塞为 2，失败或格式错误为 1。脚本校验结构与顺序，不能证明材料属实。

```json
{
  "kind": "gate",
  "id": "architecture",
  "revision": "开始评审前获取的版本",
  "evidence": "自查，共享组件故障恢复待核实",
  "items": {
    "boundaries": {"status": "passed", "evidence": "入口与写入方已定位，附文件和调用位置"},
    "compatibility": {"status": "passed", "evidence": "附新旧版本互调的实测结果"},
    "isolation": {"status": "passed", "evidence": "附超时用例与资源观测"},
    "recovery": {"status": "blocked", "evidence": "尚缺恢复演练记录"}
  }
}
```

已授权维护任务时才将完整对象交给 `record`。`resume` 的 `pending_gate` 指向待评专项，`blocked_gate` 对应缺证专项，补齐后重交完整一组。`failed_gate` 需修复后从 `implemented` 重新开始。重跑任一普通检查会撤销本轮专项结论。发布批次的前置验收记录变化也要求重新复核。每个结论只适用于所列范围和版本。
