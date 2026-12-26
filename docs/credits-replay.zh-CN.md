# 三次各 40，预算 100。Go 工作流重启后还能拦住第三次吗？

给 AI 一个发放测试积分的工具，只允许它调用 `credit`，每次都必须提交账户和整数积分。模型连续申请三次，每次 40。三次工具名都正确，参数也符合要求，但全部执行就会发出 120 个积分。

问题出在第三次调用前。如果这时进程刚刚重启，新进程从哪里知道前面已经用了 80？

## 先跑一个可以核对的实验

[未央 v2.3.0 的演示代码](https://github.com/m-wzx-crypto/weiyang-dsl-runtime/tree/v2.3.0/dsl/cmd/budget)里有两个独立的计数。宿主统计实际收到的工具命令，引擎根据日志恢复已占用的额度。两者应该能对上。

准备 Go 1.22+ 和 Make，执行下面三行。示例使用模拟的模型回调和积分工具，不连接支付服务，也不需要模型密钥。

```bash
git clone --branch v2.3.0 --depth 1 https://github.com/m-wzx-crypto/weiyang-dsl-runtime.git
cd weiyang-dsl-runtime
make demo-budget
```

实际输出如下。

```text
host     credit 40   used 40/100
host     credit 40   used 80/100
resume   2 reservations restored
journal  tool_blocked   tool=credit reason=amount
replay   waiting at manual_review   host calls=2
```

最后一行最值得看。引擎在等待人工复核，宿主只收到了两次工具调用。第三次没有先发积分再补偿。

## 第三次是在哪一步被拦住的？

[流程定义](https://github.com/m-wzx-crypto/weiyang-dsl-runtime/blob/v2.3.0/dsl/cmd/budget/credits.json)在 AI 节点里声明了工具名、参数和预算。

```json
{
  "tools": {
    "credit": {
      "parameters": {"account": "string", "units": "number"},
      "amountParam": "units",
      "targetParam": "account"
    }
  },
  "max_iterations": 5,
  "effectBudget": {"maxAmount": 100, "maxPerMinute": 4, "maxTargets": 2},
  "onError": "manual_review"
}
```

三次请求都指向同一个账户。第三次时，调用次数、滚动 60 秒内的频次和不同账户数都在限额内。只有累计金额超了。引擎根据即将交给宿主的参数读取 `units`，用剩余额度 20 和本次请求 40 比较，写下 `tool_blocked` 并转人工。

你可以在本地把 `maxAmount` 改成 120，重新运行命令。第三次会到达宿主，原来的演示断言也会失败，因为示例明确要求只派发两次。这个反向实验可以验证，拦截来自额度配置。

## 恢复时为什么不会从零开始？

示例在第三轮之前执行下面这行 Go 代码，用内存日志重建 Runtime。

```go
r, err = dsl.Resume(def, j.Occurrences(), host, dsl.WithJournal(j))
```

派发工具时，我们把命令和本次预算占用写在同一条 `OccCommandIssued` 事实里。恢复时，折叠日志就能得到两笔各 40 的占用。这个过程不需要再次执行前两次操作。

单个演示进程用的是内存日志。另一个 [PostgreSQL 集成测试](https://github.com/m-wzx-crypto/weiyang-dsl-runtime/blob/v2.3.0/store-postgres/postgres_test.go)会在每轮回调时创建新的 Manager，从数据库加载同一个实例，再检查调用次数和最终节点。

## 真正接入业务时，还要处理两个边界

第一，预算按实例、按 AI 节点累计。多个实例共享同一个部门账户时，还需要宿主提供跨实例的统一额度控制。一个工具如果能一次修改多个账户，也不能直接套用这个单目标模型。

第二，命令发出后可能遇到超时。外部系统可能已经执行成功，结果却没能写回日志。因此失败的尝试仍然保留额度，宿主需要按命令 ID 去重，重试时返回原先的执行结果。这个取舍有时会暂时少发积分，但可以避免把尚未确认的额度再次花掉。

[接入说明和恢复边界](https://github.com/m-wzx-crypto/weiyang-dsl-runtime/blob/v2.3.0/docs/tool-budgets.md) · [中文首页](https://github.com/m-wzx-crypto/weiyang-dsl-runtime/blob/v2.3.0/README.zh-CN.md)

你的系统遇到“外部请求超时，实际执行结果未知”时，会保留额度多久？你会以哪条记录为准来决定是否释放？
