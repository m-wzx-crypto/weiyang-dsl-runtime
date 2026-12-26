# Tool budgets in Weiyang v2.3

Run `make demo-budget` from the repository root with Go 1.22+ and Make, or run
`go run ./cmd/budget` from `dsl/`. The [host](../dsl/cmd/budget/main.go) simulates
three AI replies. It never contacts a model or a payment provider.

```text
host     credit 40   used 40/100
host     credit 40   used 80/100
resume   2 reservations restored
journal  tool_blocked   tool=credit reason=amount
replay   waiting at manual_review   host calls=2
```

The third request would bring the total to 120. The host receives two tool
commands. The last line comes from folding the journal after the rejection.

## Define the allowed operation

The [complete v2 workflow](../dsl/cmd/budget/credits.json) declares this policy
inside the node's `ai` object. Call `dsl.Validate` before deploying a definition.

```json
{
  "prompt": "Allocate test credits to the requested accounts.",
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

Tools share limits within **one instance and one AI node**, including revisits.
Separate nodes and instances have independent budgets. This policy does not
implement a tenant-wide quota. Serialize updates to each instance. A single
Manager provides local locking. Multiple workers need host-side coordination.

| Field | Enforcement |
| --- | --- |
| `parameters` | All keys are required. Extra keys are rejected, including inside typed objects. Arrays validate their elements against the declared type. |
| `amountParam` | The named argument is a nonnegative integer in one common unit, such as cents. Omit the mapping only for non-monetary tools. |
| `targetParam` | Required string or string enum identifying one affected resource. Use canonical IDs in the same namespace across tools. |
| `max_iterations` | Maximum tool dispatches. A final answer may still complete the node after the last allowed call. |
| `maxAmount` | Cumulative reserved amount. Equality is allowed. A missing amount limit defaults to zero. |
| `maxPerMinute` | Maximum reservations within a rolling 60 seconds using runtime timestamps. |
| `maxTargets` | Maximum distinct target IDs over the node's lifetime in this instance. |

The host owns authentication, authorization and the mapping from arguments to real
effects. Bind tools to reviewed implementations that enforce the declared amount
and single target. Keep model output away from direct host dispatch. External
actions, bulk tools and model token costs are outside these counters.

## Handle a callback

1. The host receives an inference command containing a request ID, tool specs
   and limits. Return one event through `Runtime.Feed` or `Manager.Feed` per reply.
   Use the current `request_id` on both tool requests and final replies.
2. A tool request carries the payload below. Replace the example ID. Supply the
   model identity from trusted host metadata. The example sets `requirePrincipal`.
3. The runtime issues an `ai_tool` command with the declared tool name in `Target`
   and the validated arguments as the JSON payload. Return a completed
   `SideEffectResult`. Its outcome is included in the next inference as
   `tool_result`. A final reply omits `tool` and uses the ordinary AI contract.

```json
{
  "request_id": "run:agent:1:0",
  "model": "mock",
  "model_version": "1",
  "prompt_version": "credits-v1",
  "tool": "credit",
  "arguments": {"account": "A", "units": 40}
}
```

An undeclared tool, schema violation or exceeded limit produces `tool_blocked`
with the reason in `ErrText` and follows `onError` or fails the node. An unmatched
request ID leaves the current request open. A failed tool stops the loop and
retains its reservation. A rejection of the final choice or output schema
produces `ai_blocked`. Inspect `CompareRuns` metrics by node for issued calls,
reserved amounts and blocks.

## Recovery boundaries

The issued command and its reservation share a single journal entry. Use a
persistent journal for restart recovery. The default memory journal is volatile.
Check journal errors, stop on write failure and restore from durable facts.
A Manager can redeliver an outstanding command. The host must deduplicate by
command ID and return the original completed outcome on retry. Host effects and
journal writes are separate operations. Reconcile an interrupted handoff if the
result was recorded but the next inference was never issued.

See the [gate tests](../dsl/m4_gate_test.go) and [PostgreSQL integration test](../store-postgres/postgres_test.go).
