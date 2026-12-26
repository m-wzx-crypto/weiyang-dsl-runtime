# 未央 · Weiyang DSL Runtime

**面向 AI 时代的可信业务执行内核**

[English](README.md) · [运行示例](dsl/cmd/triage) · [设计路线](ROADMAP.md) · [Apache 2.0](LICENSE)

未央是可嵌入 Go 应用的工作流引擎。你用 JSON 定义模型能选的分支，宿主应用负责调用模型和核实身份。引擎校验回调、记录决策，并能从日志还原当时的流程状态。

## 每次申请 40，为什么第三次要转人工？

![两次各 40，恢复后累计 80，第三次转人工。](https://github.com/m-wzx-crypto/weiyang-dsl-runtime/releases/download/v2.3.0/weiyang-budget.gif)

[阅读实测文章，比较 100 和 120 两种预算](docs/credits-replay.zh-CN.md)

在仓库根目录执行 `make demo-budget`。示例给 AI 节点设置了 100 个测试积分的累计上限。前两次操作合计 80，程序从日志恢复后收到第三次申请，预计合计 120，于是转人工复核。宿主只收到两条工具命令。

```text
host     credit 40   used 40/100
host     credit 40   used 80/100
resume   2 reservations restored
journal  tool_blocked   tool=credit reason=amount
replay   waiting at manual_review   host calls=2
```

[流程定义](dsl/cmd/budget/credits.json)声明可用工具及参数。金额、滚动 60 秒频次、不同目标数量和调用次数在同一实例、同一 AI 节点内累计。跨节点或租户的总额度由宿主管理。详见[接入契约与恢复边界](docs/tool-budgets.md)。示例使用模拟回调，不发生真实交易。

## 同一张工单，两种模型回答

用户说“我被扣了两次钱”。模型的任务是给工单分类。它可以选择账单、技术或其他问题。如果它直接回答“退款”，流程会走到哪里？

准备 Go 1.22+ 和 Make。在本地执行以下命令，首次构建可能需要下载 Go 依赖。所有示例都使用模拟输入，无需数据库或模型密钥。

```bash
git clone https://github.com/m-wzx-crypto/weiyang-dsl-runtime.git
cd weiyang-dsl-runtime
make demo-ai
```

```text
Model reply: billing   Route: billing         Replay: billing
Model reply: refund    Route: manual_review   Replay: manual_review
```

[流程定义](dsl/cmd/triage/triage.json)用 `choose` 声明候选项，用 `onError` 指定人工复核。两次独立运行各自记录模型回答。[示例程序](dsl/cmd/triage/main.go)随后用 `Fold` 从日志重建当前节点和状态，与实际运行结果逐一核对。重放不会再次请求模型。

这里演示的是路由约束。示例没有接入退款工具，工具调用的独立示例见 [budget](dsl/cmd/budget)。

## 审批结束后，还能看到之前的状态吗？

在仓库根目录运行 `make demo`。模拟申请人 Alice 提交金额为 10,001 的申请，总经理审批通过。终端会打印证据文件的路径。你可以在新进程中重放，观察审批前的等待状态和审批后的完成状态。

```bash
cd dsl
go run ./cmd/demo -replay "/替换为终端输出的证据文件路径"
```

再试一次 `go run ./cmd/demo -amount 10000`，看看少一个单位会由谁审批。没有 Make 时，可在同一目录直接运行 `go run ./cmd/budget`、`go run ./cmd/triage` 和 `go run ./cmd/demo`。

| 想确认的问题 | 从哪里看 |
| --- | --- |
| 当时生效的是哪版规则？ | [注册和激活](dsl/activation.go)记录规则版本、内容摘要和激活人 |
| 谁提交了决策？ | [主体归属](dsl/principal.go)记录人或模型，节点可要求必须提供身份 |
| 审批前停在哪一步？ | [FoldTo](dsl/journal.go) 按日志序号还原指定时刻的状态 |
| 导出后记录有没有变化？ | [VerifyEvidence](dsl/evidence.go) 校验定义、日志哈希链和包内根摘要的一致性 |

可以复制一份证据文件，把副本里的 `alice` 改成别的名字，再重放副本。校验应在展示审计记录前失败。包内自校验无法单独证明文件来源，生产环境仍需独立信任依据。

## 参与项目

完整的 [DSL 语法示例](README.md#dsl-example)、[AI 节点契约](README.md#ai-native-nodes-bounded-agency)和[持久化接口](README.md#persistence-spi--runtime-manager)见英文文档。开发两个 Go 模块需 Go 1.24+，在仓库根目录运行 `make ci`。

如果某一步的结果和预期不同，欢迎[提交 Issue](https://github.com/m-wzx-crypto/weiyang-dsl-runtime/issues/new)，附上最小流程、运行命令、预期和实际分支。请使用模拟数据，避免公开真实业务日志或密钥。
