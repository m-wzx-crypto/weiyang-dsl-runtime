# Weiyang DSL Runtime

**A Trustworthy Execution Runtime for AI Agents**

[![CI](https://github.com/m-wzx-crypto/weiyang-dsl-runtime/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/m-wzx-crypto/weiyang-dsl-runtime/actions/workflows/ci.yml) · [Go 1.22+](dsl/go.mod) · [Apache 2.0](LICENSE) · [简体中文](README.zh-CN.md)

Weiyang is an embeddable Go workflow engine. Define the routes an AI agent can take in JSON, record who made each decision, and replay a run without calling the model again.

[Quick start](#quick-start) · [AI decisions](#ai-native-nodes-bounded-agency) · [Audit and replay](#audit-and-replay) · [Roadmap](ROADMAP.md)

## Try it in five minutes

**What happens when three valid tool calls add up to more than the budget?**
In [v2.3](docs/tool-budgets.md), the host accepts two requests for 40 credits,
the runtime reloads the journal, and a third request goes to manual review.
The budget is 100. Try both demos below.

![Two calls consume 80 out of 100 credits. After restoring the journal the runtime blocks the third call.](https://github.com/m-wzx-crypto/weiyang-dsl-runtime/releases/download/v2.3.0/weiyang-budget.gif)

[v2.3.0 release and demo](https://github.com/m-wzx-crypto/weiyang-dsl-runtime/releases/tag/v2.3.0)

A customer writes *“I was charged twice.”* Your model can classify the ticket as `billing`, `technical` or `other`. What happens if it answers `refund`?

```bash
git clone https://github.com/m-wzx-crypto/weiyang-dsl-runtime.git
cd weiyang-dsl-runtime
make demo-budget
make demo-ai
```

```text
Model reply: billing   Route: billing         Replay: billing
Model reply: refund    Route: manual_review   Replay: manual_review
```

The [workflow](dsl/cmd/triage/triage.json) sends undeclared choices to human review through `onError`. The [Go example](dsl/cmd/triage/main.go) reconstructs both routes from recorded events and checks them against the live runs. No refund tool is involved.

All demos use simulated inputs. You need Go 1.22+ and Make, with no model credentials or database. Without Make, run `cd dsl` and then `go run ./cmd/budget`, `go run ./cmd/triage` or `go run ./cmd/demo`.

| What to try from the repository root | Command | What to look for |
| --- | --- | --- |
| Test a cumulative budget | `make demo-budget` | Two host calls, then `tool_blocked` after recovery |
| Compare two model replies | `make demo-ai` | The recorded and replayed routes agree |
| Audit an approval | `make demo` | A JSON evidence file and the state before approval |

Your application calls the model and authenticates actors. Weiyang checks declared choices and structured output. [Tool policies](docs/tool-budgets.md) limit dispatches, amount, frequency and distinct targets per AI node in each workflow instance.

### Follow an approval request

Try the [approval demo](dsl/cmd/demo/approval.json) on either side of its threshold. The [quick start](#quick-start) shows how to inspect the recorded decisions.

| Amount | Matching condition | Next node |
| ---: | --- | --- |
| 10,000 | `amount <= 10000` | `manager_approve` |
| 10,001 | `amount > 10000` | `gm_approve` |

To inspect how the engine handles a definition and its history, start with the [validator tests](dsl/validator_test.go), [runtime tests](dsl/runtime_test.go) and [journal tests](dsl/journal_test.go). The Go tests below run separately from the Docker Compose stack.

## DSL Workflow Engine

A lightweight JSON-defined, event-driven workflow orchestration engine. The core components have zero external dependencies (only conditional expressions use [expr](https://github.com/expr-lang/expr)):

| Module | Responsibility |
| --- | --- |
| `parser.go` | Parses JSON DSL into `ProcessDef`, including version compatibility validation and fork/join config |
| `validator.go` | Structural validation: node types, transition integrity, condition default branches, `when` expression syntax, parallel/join semantics |
| `executor.go` | Single-step executor: from `ExecutionContext` to `ExecutionResult` (state transition + side-effect commands + next actions) |
| `runtime.go` | True Runtime: lifecycle state machine (pending→running→waiting→resume→completed/failed), event-driven resume, idempotency, parallel fork/join orchestration, savepoint/restore persistence |
| `context.go` | Unified `ExecutionContext` (Process/Instance/Execution IDs, variables, events, metadata, parallel scopes, engine binding) + execution state machine + JSON serialization |
| `sideeffect.go` | Side-effect decoupling: Executor emits `SideEffectCommand`, real work is done by a pluggable `SideEffectExecutor` with retry/idempotency; `critical` effects fail the node/branch, permanent failures skip retries |
| `parallel.go` | Parallel/Join semantics: fork mode (all/any), explicit or auto-detected join node, convergence (all/any/n_of_m counting successes only), branch failure policy (continue/fail), partial success, timeout, compensation routing via join conditions |
| `simulator.go` | BFS path enumeration + cycle detection (legacy reachability view; deprecated in favor of `analyzer.go`) |
| `analyzer.go` | Static analyzer: unreachable node / dead end / cycle / duplicate transition / invalid terminal / path complexity |
| `expression.go` | Shared Expression Engine (validate/evaluate/type-check) used by executor, validator and type checker; compiled programs are cached process-wide |
| `types.go` + `typechecker.go` | Type System: string/number/boolean/object/array/enum/date/money with static type checks before execution |

### Runtime execution model

The engine distinguishes *what should happen* (declared by the Executor) from *how it happens*
(executed by the Runtime/Workers):

```
DSL → Executor → State Transition + SideEffectCommands → Runtime/Worker → actual execution
```

`Runtime` maintains a per-instance state machine, deduplicates events by `EventID` for
idempotency, auto-advances linear flows and parallel branches, and lets a `SideEffectExecutor`
own retry/timeout/async semantics — so business side effects like notifications, inventory
deduction or AI calls never block or entangle the state transition.

### Quick Start

With Go 1.22+ installed, try both sides of the [demo workflow](dsl/cmd/demo/approval.json).
The first build may download Go dependencies. No database, Docker or model credentials are needed.

```bash
cd dsl
go run ./cmd/demo -amount 10000
go run ./cmd/demo -amount 10001
```

Each run simulates a submitter and an approver, writes a new JSON evidence file in
the system temporary directory, then reads it back and verifies the recorded hashes.
Look for these lines on the second run (sequence numbers may vary):

```text
Run      amount=10001 -> gm_approve -> completed
Audit    #3 submit by alice
Audit    #13 approve by general-manager
Replay   #12 waiting at gm_approve -> #18 completed at end
```

To replay in a fresh process, stay in `dsl/` and replace the path below with the
printed **Evidence file** path. Replay reconstructs both states from the log without
resubmitting the request or repeating the approval.

```bash
go run ./cmd/demo -replay "/path/to/weiyang-123.json"
```

Try changing `alice` in a copy of the file and replaying the copy. Verification
should fail before any audit records appear. This checks internal consistency.
The demo uses simulated identities and does not authenticate the file's origin.

To run the tests from `dsl/`:

```bash
go test ./... -v
```

### Development & CI Gates

The repository is two independent Go modules (`dsl/`, `store-postgres/`). CI and the
local workflow run the same gates — per [ROADMAP](ROADMAP.md) §6, `go test ./... -race`
must be green for **every** module, and fold exactness is enforced by property tests
(`dsl/fold_property_test.go`), not convention.

| Command | What it does |
| --- | --- |
| `make ci` | full gate: gofmt check + build + vet + `go test -race` for every module |
| `make test` | `go test ./... -race` for every module (integration test skips without a database) |
| `make test-pg` | boots the compose Postgres and runs the store-postgres integration test |
| `make fmt` | gofmt all modules |

CI (`.github/workflows/ci.yml`) runs one job per module on every push/PR; the
store-postgres job runs against a real Postgres 16 service container. The integration
test is driver-agnostic — the package binds no driver; CI and `make test-pg` register
pgx via a test-only blank import (`store-postgres/driver_test.go`).


### DSL Example

```json
{
  "id": "leave_approval",
  "name": "Leave Approval",
  "version": "1.0",
  "nodes": [
    {
      "id": "start",
      "type": "start",
      "label": "Submit Leave",
      "transitions": [{ "event": "submit", "next": "amount_check" }]
    },
    {
      "id": "amount_check",
      "type": "condition",
      "label": "Amount Check",
      "transitions": [
        { "when": "amount > 10000", "next": "gm_approve" },
        { "when": "amount <= 10000", "next": "manager_approve" },
        { "next": "manager_approve" }
      ]
    },
    { "id": "gm_approve", "type": "approval", "label": "GM Approval", "transitions": [{ "event": "approve", "next": "end" }, { "event": "reject", "next": "end" }] },
    { "id": "manager_approve", "type": "approval", "label": "Manager Approval", "transitions": [{ "event": "approve", "next": "end" }, { "event": "reject", "next": "end" }] },
    { "id": "end", "type": "end", "label": "End", "transitions": [] }
  ]
}
```

> Note: `condition` nodes evaluate `when` expressions first; if no expression matches, the first `when`-less transition acts as the default branch. (There is no `"*"` wildcard event — the README previously suggested otherwise; that transition above is a plain default.)

## DSL v2 — Contract-Based Process Runtime

DSL v2 evolves the engine from a *graph interpreter* into a *contract-based process runtime*. Set `"version": "2"` to unlock the three contracts; **v1 definitions keep running unchanged** (v2 fields are ignored in v1 documents).

### 1. Data contract — typed variables & node-level I/O mapping

Variables are declared with types at the top level; nodes map data in (`input`) and out (`output`) instead of sharing a global variable soup. `when` expressions are **statically type-checked against the schema at validation time**, so `amount > "hello"` fails at deploy time, not at runtime.

```json
{
  "id": "expense_approval",
  "version": "2.0",
  "variables": {
    "amount": { "type": "money", "init": 0 },
    "order":  { "type": "object", "fields": { "vip": "boolean", "level": { "type": "enum", "values": ["low", "high"] } } }
  },
  "nodes": [
    { "id": "check", "type": "condition",
      "input":  { "limit": "order.vip ? 10000 : 1000" },
      "output": { "channel": "amount > limit ? \"gm\" : \"manager\"" },
      "transitions": [
        { "when": "amount > limit", "next": "gm_approve" },
        { "next": "manager_approve" }
      ] }
  ]
}
```

Supported types: `string`, `number`/`money`, `boolean`, `date`, `enum`, `array`, `object` (arbitrarily nested). Output writes are type-checked at runtime; a mismatch fails the node instead of corrupting the variables.

### 2. Time contract — timers & deadlines

The engine is no longer passively waiting for the next event: it maintains *waiting slots* and exposes

- `Runtime.NextWakeup()` — the earliest moment the host scheduler must wake the instance;
- `Runtime.WakeDue(now)` — fires all due slots as idempotent, engine-generated transitions.

```json
{ "id": "remind", "type": "timer", "duration": "2h",
  "transitions": [{ "next": "notify" }] },
{ "id": "approve", "type": "approval",
  "deadline": { "after": "24h", "next": "escalate" },
  "transitions": [{ "event": "approve", "next": "end" }, { "event": "reject", "next": "end" }] }
```

`timer` auto-advances when it fires; an approval `deadline` escalates to the declared `next` node if no event arrives in time — whichever happens first wins.

### 3. Behavior contract — declarative compensation (Saga)

Side effects can declare their inverse operation. Every successfully executed effect enters the instance's undo stack; on failure (or on an explicit `Runtime.Compensate()`) compensations fire in reverse order, each with its own idempotency key:

```json
{ "id": "charge", "type": "action",
  "sideEffects": [{ "type": "charge_card", "target": "payment",
                    "compensation": { "type": "refund_card", "target": "payment" } }],
  "transitions": [{ "next": "approve" }] }
```

Enable automatic compensation on failure with `WithAutoCompensate()`.

### v2 runtime notes

- Side-effect idempotency keys now include the node's visit count, so loops that legitimately pass the same node twice execute their side effects twice (previously the second execution was silently deduplicated).
- Automatic nodes (`action` / `notification`) now auto-advance along a single unconditional `next` transition in linear flows, matching the semantics parallel branches always had.
- All waiting/timer/deadline/undo state survives `Savepoint()` / `RestoreExecutionContext()`.

### Event delivery semantics (all versions)

- An event no matching waiting node/branch accepts is **returned, not burned**: the instance stays `waiting`, the event is not recorded as consumed, and redelivery with the same event ID is processed normally.
- Instances in a terminal state (`completed` / `failed` / `canceled` / `timed_out`) reject new events instead of silently processing them.
- Parallel scope convergence timeouts fire through `WakeDue` on the active timeline instead of being re-checked only when the next event happens to arrive.
- The convergence config (`mode` / `required` / `timeout`) declared **on the `join` node itself** is now honored; it fills any fields not declared on the `parallel` node.

## Deterministic Kernel (Journal)

Phase 1 of the engine roadmap: execution is now **event-sourced**. Every state change the engine makes — events consumed, transitions taken, variables written, scopes forked/joined, wait slots registered, side-effect commands issued and their outcomes, compensations — is appended to a `Journal` as an immutable `Occurrence`. The instance state is the **fold of its log**:

```
state = fold(journal)        // fold is exact, verified by property tests
```

```go
j := dsl.NewMemoryJournal()
r := dsl.NewRuntime(def, exec, dsl.WithJournal(j))
r.Start(...) // every operation appends facts

// Time travel: rebuild the instance as of any point in its history.
past, _ := dsl.FoldTo(def, j.Occurrences(), 42)

// Recovery: rebuild a runnable runtime from the log on any process.
r2, _ := dsl.Resume(def, j.Occurrences(), exec, dsl.WithJournal(j2))
// idempotency table, undo stack, wait slots and side-effect results all survive

// Outbox view: commands issued but never resolved (e.g. process died mid-flight).
pending := dsl.PendingCommands(j.Occurrences()) // re-dispatch safely — command IDs are idempotency keys
```

Guarantees:

- **Fold exactness** — for every flow, folding the journal reproduces the live context field-for-field (enforced by `journal_test.go` property tests, not by convention).
- **Zero cost when off** — no `WithJournal` means no journaling and byte-identical behavior.
- **WAL semantics** — journal append failures are surfaced via `Runtime.JournalError()` instead of being swallowed.
- **Pluggable storage** — the core depends only on the one-method `Journal` interface; the in-memory implementation ships with the engine, a persistent (Postgres) journal is phase 2.

`Snapshot()`/`Savepoint()` remain available as compaction primitives on top of the log.

## Persistence SPI & Runtime Manager

Phase 2 turns the kernel into an embeddable process service. The core defines two storage interfaces (zero dependencies) and a facade that ties them together:

- `Journal` + `JournalReader` — the fact log (append + load per instance); implementations may also expose `JournalProgress.MaxSeq` to enable snapshotting;
- `InstanceStore` — a queryable **index** of instances: `PutInstance` / `CreateInstance` (atomic create — concurrent same-ID starts have exactly one winner) / `GetInstance` / `ListWakeable(now)` / `ListByStatus(status)`. The instance's true state is always `fold(journal)`; the store is a rebuildable summary;
- `SnapshotStore` *(optional)* — persistent context snapshots. `Manager` saves one every `SnapshotEveryN` occurrences (default 256) and restores from **snapshot + incremental journal replay**, so long-running instances no longer pay a full fold on every operation. The journal stays the source of truth: a missing or corrupt snapshot only costs speed.

`Manager` is the entry point hosts embed:

```go
m := dsl.NewManager([]*dsl.ProcessDef{def}, mySideEffects,
    dsl.WithManagerJournal(journal),   // e.g. Postgres
    dsl.WithManagerStore(store),
    dsl.WithManagerSnapshots(store),   // optional recovery accelerator
    dsl.WithManagerAutoCompensate())

m.Start("order_flow", "inst-1", "tenant-a", vars, dsl.Event{ID: "e1", Name: "submit"})
m.Feed("inst-1", dsl.Event{ID: "e2", Name: "approve"})
m.WakeDueSweep(time.Now(), 100) // scheduler entry: fire all due timers/deadlines
```

Every operation follows the same rhythm: **load (snapshot + incremental fold, or full fold) → execute → sync the summary record**. Idempotency tables, undo stacks and wait slots ride along in the log, so a "crashed" instance resumes on any process with byte-identical semantics. Commands issued but never resolved (crash between dispatch and result) are **re-dispatched automatically on load** — command idempotency keys make that safe: at-least-once delivery + idempotent effects. A per-instance striped lock inside `Manager` serializes operations on the same instance, so hosts don't have to shard deliveries themselves.

Failed commands that are not pending (e.g. non-critical effects whose execution failed) surface through the dead-letter view `FailedCommands` (also `Manager.FailedCommands(instanceID)`) instead of disappearing silently.

A Postgres reference implementation ships as a separate module (`store-postgres/`) — driver-agnostic (`*sql.DB` injection, schema in `schema.sql`), so the core keeps its zero-dependency guarantee.

## AI-Native Nodes (Bounded Agency)

Phase 4 adds a first-class `ai` node built on the v2 contracts. The design principle is **bounded agency**: the model may only choose among transitions the DSL *declares* — it can never invent nodes, routes or side effects. What the AI is allowed to produce is exactly what the schema says.

```json
{ "id": "triage", "type": "ai",
  "ai": {
    "prompt": "classify ticket {{ticket}} for customer {{customer.name}}",
    "output": { "confidence": { "type": "number" } },
    "choose": ["billing", "technical", "other"],
    "onError": "manual_review"
  },
  "transitions": [
    { "case": "billing",   "next": "billing" },
    { "case": "technical", "next": "technical" },
    { "case": "other",     "next": "other" }
  ] }
```

Execution model:

1. On arrival the node emits an **inference command** (`ai_infer`) — prompt (variable-interpolated), output schema and candidate list included — as a regular journaled side effect. The outbox supports retries. The host must deduplicate requests by command ID.
2. The instance parks until the host feeds the callback event (default `ai_result`) with `{choice, output, error, model, model_version, prompt_version}`. The last three keys are the **inference attribution** the host reports back as data (the kernel never calls any model — design principle 3): the engine freezes them into a model principal on the event, so the journal answers *"which model, which prompt version made this decision"* without inspecting payloads.
3. The engine validates `output` against the declared schema (violations escalate to `onError` — model misbehavior never corrupts variables), then routes by `case` under bounded agency: a choice outside the declared candidates **cannot** move the flow anywhere but the escalation path.
4. Without `choose`, the node degrades to a structured-enrichment node: outputs become variables and routing follows plain `when` conditions — the DSL stays in charge either way.

Parallel branches each get their own inference request; callback results are correlated per request via `request_id`, so two branches waiting on the same callback event never cross wires. An optional `deadline` escalates to human review when the model is silent.

## Principals & Decision Attribution (M1)

The engine's design assumption is that **the actor may be probabilistic**. Once a model can approve, route or enrich, *"who was allowed to do this"* and *"who is answerable for it"* become engine-level questions. A `Principal` is the stable identity of a decision maker:

```go
type Principal struct {
    Kind        PrincipalKind // human | agent | system | model
    ID          string        // stable identity anchor (user id, model id, ...)
    DisplayName string

    // Inference attribution — meaningful when Kind == PrincipalModel:
    Model         string // e.g. "gpt-4o"
    ModelVersion  string // e.g. "2024-08-06"
    PromptVersion string // e.g. "triage-v3"
}
```

- **Humans attribute their events** by setting `Event.Principal` on `Start`/`Feed`. The accepted event is journaled with `Occurrence.Actor`, and the attribution survives fold, time travel (`FoldTo`), savepoint/resume and JSON round-trips field-for-field (enforced by property tests).
- **Models attribute their decisions** through the ai callback payload (`model` / `model_version` / `prompt_version`, host-supplied data). The engine lifts the triple into a model principal before the event is journaled; a host-provided `Event.Principal` always takes precedence.

**The enforcement point** — decisions that must be attributable cannot be recorded without a principal. A decision node (approval / subprocess / ai) declares:

```json
{ "id": "approve", "type": "approval", "requirePrincipal": true,
  "transitions": [{ "event": "approve", "next": "end" }] }
```

An event that would drive such a node without a principal (or an ai callback without complete model attribution) is **structurally rejected**: it is not consumed, nothing is recorded, the instance stays `waiting`, and the error is visible and machine-checkable (`errors.Is(err, dsl.ErrPrincipalRequired)`). Re-feeding the same event *with* attribution is accepted — the rejection targets the missing attribution, not the event. Deploy-time validation rejects `requirePrincipal` on non-decision node types.

In `store-postgres`, attribution persists with the whole occurrence JSON; a partial expression index (`idx_dsl_journal_actor` on `payload->'actor'->>'kind' / ->>'id'`) backs `ListDecisionsByPrincipal`, so "which decisions did user X / model M make" is an indexed query over the fact log — human approvals and model inferences share one query surface.

W3 closes the remaining M1 attribution paths: parallel-branch decisions are checked before event consumption and retain their actor in `BranchState` snapshots; waiting slots, wakeups and deadline/timer escalations carry the stable system principal `weiyang-runtime`. These fields are additive, so legacy journals and principal-less events continue to fold unchanged.

## Versioned, Attributed Rules (M2a)

Rules change; the engine treats a changed definition as a new **registered version**, never an edit in place. `DefinitionRegistry` keeps an ordered, immutable version history per definition (keyed by `(id, version)`, ordered lexicographically), with each entry carrying proposer + accountable-owner attribution and a content-addressed hash:

```go
reg := dsl.NewVersionRegistry()
entry, _ := reg.RegisterVersion(def, &dsl.VersionInfo{Proposer: "u-1001", Owner: "u-2001"})
// entry.Hash = sha256(canonical-json(def))[:32] — same def, same hash, always
```

`Diff(a, b)` answers "what did this rule change actually alter" with a stable, deterministic change list (nodes added/removed, per-field deltas, edge retargets), locked by a golden-file test so the output format cannot drift:

```go
for _, line := range dsl.Diff(v1, v2).Changes { fmt.Println(line) }
// node "approve" field "requirePrincipal": "false" -> "true"
```

W5 turns activation into a fact. A registered version starts as `draft`; `Activator.Activate` moves it to `active` only when the version's registration carries **both** proposer and accountable owner (`ErrAttributionRequired` otherwise) and the acting principal is identified (`ErrPrincipalRequired` otherwise). Identity is not invented twice — hash and attribution come straight from the registry entry. The `draft → active` flip is appended to the journal as a **definition-level** fact (`OccDefActivated`, keyed by `defId`/`defVersion`, never by instance), so "which content went live, who proposed it, who owns it, who let it go live and when" is answerable from the definition ledger alone; if the fact cannot be journaled, the activation itself fails and the state stays `draft`.

## Audit and replay

The [demo](dsl/cmd/demo/main.go) shows how to answer three questions after a run.

| Question | How to answer it |
| --- | --- |
| Which rules were active? | Inspect the registered definition, its version and the activation record in the evidence bundle. |
| Who made the decision? | Read the actor recorded with each event. Set `requirePrincipal` on decision nodes that must reject unattributed input. |
| What was the state before approval? | Use `FoldTo` at the waiting event's sequence number, then `Fold` over the full log to see the final state. |

`ExportEvidence` packages the definition history, activation records and execution log. In a separate process, `DecodeEvidence` and `VerifyEvidence` check the bundle's internal consistency. Replay uses recorded facts without calling the model or repeating external actions. The host application remains responsible for authenticating actors and establishing the origin of the evidence file.

See the [quick start](#quick-start) to replay a saved file or try changing a recorded actor in a copy.

## SaaS infrastructure

- **API Gateway**: OpenResty + Lua based (JWT auth, tenant rate limits, IP blacklist, throttling, WebSocket, SSE)
- **Infrastructure Orchestration**: Docker Compose definitions for PostgreSQL / Redis / Qdrant / MinIO
- **Monitoring**: Prometheus + Grafana with assorted exporters
- **Log Collection**: Filebeat (Tencent Cloud CLS output, injected via environment variables)

## Architecture

```
Clients ──► OpenResty Gateway (gateway/)
             ├─ JWT auth / Tenant rate limit / IP blacklist / Throttling
             ├─ Reverse proxy to BFF / Biz / AI / MinIO
             └─ WebSocket / SSE / Large file download
                  │
        ┌─────────┼──────────┐
        ▼         ▼          ▼
       BFF      Biz       AI services (business layer, not included in this repo)
        │         │          │
        └─────────┼──────────┘
                  ▼
      PostgreSQL / Redis / Qdrant / MinIO
                  │
             Prometheus ──► Grafana
```

## Directory Layout

```
├── gateway/                       # OpenResty gateway
│   ├── nginx.conf                 # Gateway config (JWT / limits / throttling / routing)
│   ├── lua/                       # Lua modules (auth / tenant_limit / ip_blacklist, etc.)
│   ├── lua/resty/                 # Third-party OpenResty ecosystem libraries (see NOTICE)
│   ├── ssl/                       # Self-signed certificate generation
│   └── Dockerfile
├── dsl/                           # DSL workflow engine (standalone Go module)
│   ├── parser.go / validator.go / executor.go / simulator.go
│   └── *_test.go + testdata/
├── monitoring/                    # Prometheus + Grafana + exporters
├── filebeat/                      # Container log collection
├── scripts/                       # dev.sh (local bootstrap) / deploy.sh (deployment)
├── shared/proto/                  # DSL proto interface contract
├── docker-compose.base.yml        # Infrastructure orchestration
└── .github/workflows/ci.yml       # DSL engine CI
```

## Getting Started

```bash
# 1. Configure environment
cp .env.example .env

# 2. Bring up infrastructure (postgres/redis/qdrant/minio)
./scripts/dev.sh

# 3. (Optional) Monitoring stack
docker compose -f monitoring/docker-compose.monitoring.yml up -d
```

Build the gateway: `docker build -t gateway ./gateway`

## Design Highlights

- **Multi-tenant security**: JWT validation happens at the gateway, which injects tenant/user context; business layers are never directly exposed
- **Fail-closed startup**: the gateway refuses to start when critical secrets are missing, preventing degraded operation
- **Rate limiting & quotas**: four-layer throttling (global / tenant / user / endpoint) with Redis-atomic coordination
- **DSL backward compatibility**: `when` conditional branches coexist with event-driven semantics, so both new and legacy DSL definitions are executable
- **Minimal dependencies**: the DSL engine depends only on `expr` and can be compiled, tested, and embedded independently

## Support & Contact

[Open an issue](https://github.com/m-wzx-crypto/weiyang-dsl-runtime/issues/new) with a minimal workflow, the command you ran and the expected and observed routes. Use synthetic data and remove credentials and private records. For private deployment questions, contact **m15635229542@163.com**.

## License

[Apache License 2.0](LICENSE)

## NOTICE

Third-party components:

- `gateway/lua/resty/*`: from the OpenResty ecosystem (lua-resty-string, lua-resty-jwt, etc.), copyright belongs to their respective authors
- `expr-lang/expr`: MIT License, used for DSL condition expression evaluation
