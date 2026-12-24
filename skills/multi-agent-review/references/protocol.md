# 协作交接格式

在目标项目根目录执行。下文的 `$sdd` 指同一套 `engineering-workflow/scripts/sdd.py` 的绝对路径。命令只检查记录与生成分工建议。所有例子中的编号、版本、身份和结论均需替换成真实返回，不把示例写入项目。

## 只读交叉评审

没有规格或只要求评审时无需新建规格。协调者为同一次评审选定目标、内容版本和轮次，核对版本涵盖未提交差异及新增文件。保持版本不变，可用 `python3 -B "$sdd" cross-check` 核对两份独立记录。从标准输入传入一个对象。

```json
{
  "task": "billing-account-selection",
  "revision": "sample-v1",
  "round": "sample-1",
  "authors": ["example-writer"],
  "reviews": [
    {"task":"billing-account-selection","revision":"sample-v1","round":"sample-1","role":"behavior","reviewer":"example-a","status":"clean","evidence":"样例，提交集合与复核集合一致"},
    {"task":"billing-account-selection","revision":"sample-v1","round":"sample-1","role":"risk","reviewer":"example-b","status":"blocked","evidence":"样例，缺少切换账户后的乱序返回用例"}
  ]
}
```

独立汇总退出码 0 表示两份通过，1 表示要求修改或数据不合法，2 表示缺评或缺证。无法确认作者范围时说明独立性未核实。工具只检查提供的身份、顺序和证据结构。实际身份、材料真实性和结论由协调者核对。

## 已授权的 SDD 实施

在任务 JSON 的具体任务中设置 `"cross_review": true`。未设置的任务沿用普通复核。涉及资金时同时按原规范设置 `high-risk`、`failure` 和 `reviews`。

1. 执行 `python3 -B "$sdd" dispatch <需求短名> --limit 2`。默认只列待评的只读任务。已授权实施时加 `--include-work` 可列尚未开始或需要返工的任务。`--limit` 是当前空闲名额。候选写入冲突时按任务清单顺序选择。`deferred` 给出因名额、文件交集或在途评审暂缓的项，等待依赖、工作中、过期、缺证和专项进度见 `resume`。
2. 由唯一协调者占用任务，部署分工前按原格式记录 `working`，在证据中保留本次分配和恢复条件。即使文件变化导致过期，也先核对在途工作。评审者不得写入。不要重复派发尚无回执的请求。并行只覆盖声明的文件和依赖，涉及同一外部状态时串行。
3. 核对每批实际差异，更新漏列文件，重新读取 `resume` 的版本。通过 `python3 -B "$sdd" record <需求短名> TASK-001` 传入一条记录。下例 `authors` 包括所有对该实现有贡献的参与者，协调者实际参与编码时也应列入。

```json
{"kind":"implemented","revision":"当前任务版本","authors":["example-writer"],"evidence":"实现范围、实际改动和未验项"}
```

4. 读取 `resume` 返回的 `round`，再次运行 `dispatch`。按 `pending_roles` 向两个不同且不在 `exclude` 中的评审者传递各自的只读任务。以实际的参与者标识或可核实的一一对应代号记录身份。每人一条 `peer` 记录，由协调者传给上述 `record` 命令。

```json
{"kind":"peer","task":"TASK-001","revision":"发起评审时的版本","round":"发起评审时的轮次","role":"behavior","reviewer":"example-a","status":"clean","evidence":"位置、触发条件、反例检查与结论"}
```

5. `awaiting-peer` 等待缺少的意见。`blocked` 可由原角色补证后重交，替换参与者时必须重新独立核查。`changes` 保留原记录，停止同轮通过。先结束或确认取消其他在途工作，再修复和记录新的 `implemented`。即使内容无变化，新轮次也不能沿用旧回复。`clean` 需两份通过。下游测试与专项继续遵循原交接规则。
6. 中断时按 `resume` 核对已返回角色、版本与轮次。主协调者从真实执行环境核实在途任务。若评审期间发生变化，重读当前内容并重启受影响任务。`skill-evaluation` 的 `peer_reviews` 统计当前状态，首次复核和返工按任务计数，单条通过不会算一整轮通过。

## 委派时的最小信息

给实施者提供目标、非目标、依赖、允许写入的文件、验收判据、已知并发任务和禁止操作。给评审者提供同版需求、差异、对应测试、任务标识、角色及回传格式。两位评审者先分开检查，汇总后再针对分歧追问。不要发送凭证、真实支付数据、完整对话或与任务无关的用户资料。
