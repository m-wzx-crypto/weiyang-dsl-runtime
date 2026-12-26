package dsl

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

const toolDSL = `{
"id":"bounded","version":"2.0","nodes":[
{"id":"start","type":"start","transitions":[{"event":"submit","next":"agent"}]},
{"id":"agent","type":"ai","ai":{"prompt":"issue credits","onError":"review",
"tools":{"credit":{"parameters":{"cents":"number","account":"string"},"amountParam":"cents","targetParam":"account"}},
"max_iterations":4,"effectBudget":{"maxAmount":100,"maxPerMinute":3,"maxTargets":2}},
"transitions":[{"next":"end"}]},
{"id":"review","type":"approval","transitions":[{"event":"approve","next":"end"}]},
{"id":"end","type":"end"}]}`

func startTools(t *testing.T, raw string) (*Runtime, *captureExecutor, *MemoryJournal) {
	t.Helper()
	def, err := ParseDSL([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if v := Validate(def); !v.IsValid {
		t.Fatal(v.Errors)
	}
	host, j := &captureExecutor{}, NewMemoryJournal()
	r := NewRuntime(def, host, WithJournal(j))
	if res := r.Start("i", "e", nil, Event{ID: "s", Name: "submit"}); res.HasErrors() {
		t.Fatal(res.Errors)
	}
	return r, host, j
}

func callTool(id, request, name, account string, cents interface{}) Event {
	return Event{ID: id, Name: DefaultAIEventType, Payload: map[string]interface{}{
		"request_id": request, "tool": name, "arguments": map[string]interface{}{"account": account, "cents": cents},
		"model": "test", "model_version": "1", "prompt_version": "1"}}
}

func TestM4Gate_BlockedBeforeDispatch(t *testing.T) {
	for _, tc := range []struct {
		reason, tool string
		amount       interface{}
	}{
		{"undeclared_tool", "wire", 1}, {"schema", "credit", "5"}, {"schema", "credit", -1}, {"schema", "credit", 0.5}, {"amount", "credit", 101},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			r, h, j := startTools(t, toolDSL)
			r.Feed(callTool("1", h.last().ID, tc.tool, "a", tc.amount))
			if len(h.cmds) != 1 || r.Ctx.CurrentNode != "review" {
				t.Fatalf("unexpected dispatch or route: %d %s", len(h.cmds), r.Ctx.CurrentNode)
			}
			assertBlocked(t, j, tc.reason)
			requireFoldEq(t, r.Def, r)
		})
	}
}

func assertBlocked(t *testing.T, j *MemoryJournal, reason string) {
	t.Helper()
	n := 0
	for _, o := range j.Occurrences() {
		if o.Kind.String() == "tool_blocked" && o.ErrText == reason && o.Actor != nil {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("expected exactly one attributed %s interception, got %d", reason, n)
	}
}

func TestM4Gate_Trajectory(t *testing.T) {
	for _, tc := range []struct {
		reason, from, to string
		amount           int
	}{
		{"amount", "", "", 40},
		{"rate", "", "", 10},
		{"max_iterations", "iterations\":4", "iterations\":2", 10},
		{"targets", "maxTargets\":2", "maxTargets\":1", 10},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			r, h, j := startTools(t, strings.Replace(toolDSL, tc.from, tc.to, 1))
			accepted := 2
			if tc.reason == "rate" {
				accepted = 3
			}
			for i, id := range []string{"1", "2", "3", "4"} {
				target := "a"
				if i == accepted {
					target = "b"
				}
				if res := r.Feed(callTool(id, h.last().ID, "credit", target, tc.amount)); res.HasErrors() {
					t.Fatal(res.Errors)
				}
				if i == accepted {
					break
				}
				if h.last().Type != DefaultAICommandType || len(h.cmds) != 3+2*i {
					t.Fatalf("inference loop stopped at %d", i)
				}
				var req map[string]interface{}
				if err := json.Unmarshal(h.last().Payload, &req); err != nil || req["tools"] == nil || req["tool_result"] == nil {
					t.Fatalf("bad continuation %s", h.last().Payload)
				}
				requireFoldEq(t, r.Def, r)
			}
			if len(h.cmds) != 1+2*accepted || r.Ctx.CurrentNode != "review" {
				t.Fatalf("dispatches=%d route=%s", len(h.cmds), r.Ctx.CurrentNode)
			}
			assertBlocked(t, j, tc.reason)
			requireFoldEq(t, r.Def, r)
		})
	}
}

func TestM4_Deployment(t *testing.T) {
	for _, edit := range [][2]string{
		{`"amountParam":"cents"`, `"amountParam":"missing"`},
		{`"targetParam":"account"`, `"targetParam":"cents"`},
		{`"cents":"number"`, `"cents":"bogus"`},
		{`"max_iterations":4`, `"max_iterations":0`},
		{`"maxPerMinute":3`, `"maxPerMinute":0`},
		{`"effectBudget"`, `"typo"`},
		{`"prompt":`, `"type":"ai_tool","prompt":`},
		{`"type":"start"`, `"type":"start","sideEffects":[{"type":"ai_tool","target":"wire"}]`},
	} {
		raw := strings.Replace(toolDSL, edit[0], edit[1], 1)
		if def, err := ParseDSL([]byte(raw)); err == nil && Validate(def).IsValid {
			t.Errorf("accepted invalid definition: %s", edit[1])
		}
	}
}

func TestM4_RecoveryAndExactLimit(t *testing.T) {
	for _, mode := range []string{"journal", "snapshot"} {
		t.Run(mode, func(t *testing.T) {
			r, h, j := startTools(t, toolDSL)
			old := h.last().ID
			if res := r.Feed(callTool("first", old, "credit", "a", 60)); res.HasErrors() {
				t.Fatal(res.Errors)
			}
			snap := r.Snapshot()
			snap.ToolCharges[0].Amount = 0
			for _, o := range j.Occurrences() {
				if o.ToolCharge != nil {
					o.ToolCharge.Amount = 0
				}
			}
			if r.Ctx.ToolCharges[0].Amount != 60 {
				t.Fatal("aliased tool charge")
			}
			if mode == "journal" {
				var err error
				r, err = Resume(r.Def, j.Occurrences(), h, WithJournal(j))
				if err != nil {
					t.Fatal(err)
				}
			} else {
				data, err := r.Savepoint()
				if err != nil {
					t.Fatal(err)
				}
				ctx, err := RestoreExecutionContext(data)
				if err != nil {
					t.Fatal(err)
				}
				r = NewRuntime(r.Def, h, WithExecutionContext(ctx), WithJournal(j))
			}
			if res := r.Feed(callTool("stale", old, "credit", "a", 1)); !res.HasErrors() || len(h.cmds) != 3 {
				t.Fatal("reused request")
			}
			if res := r.Feed(callTool("second", h.last().ID, "credit", "a", 40)); res.HasErrors() || len(h.cmds) != 5 {
				t.Fatal("exact budget must pass", res.Errors)
			}
			if res := r.Feed(callTool("third", h.last().ID, "credit", "a", 1)); res.HasErrors() || len(h.cmds) != 5 {
				t.Fatal("overdraft reached host", res.Errors)
			}
			assertBlocked(t, j, "amount")
			assertBlocked(t, j, "request_id")
			requireFoldEq(t, r.Def, r)
			metrics, err := metricsForRun(r.Def, j.Occurrences())
			if err != nil || metrics.Tools["agent"].Amount != 100 || metrics.Tools["agent"].Calls != 2 {
				t.Fatalf("metrics %+v %v", metrics, err)
			}
		})
	}
}

func TestM4_NormalCompletion(t *testing.T) {
	r, h, j := startTools(t, toolDSL)
	first := callTool("one", h.last().ID, "credit", "a", 100)
	r.Feed(first)
	if len(h.cmds) != 3 || h.cmds[1].Type != ToolCommandType || h.cmds[1].Target != "credit" {
		t.Fatal("missing declared tool")
	}
	if res := r.Feed(Event{ID: "done", Name: DefaultAIEventType, Payload: map[string]interface{}{"request_id": h.last().ID}}); res.HasErrors() || r.Status() != StatusCompleted {
		t.Fatal(res.Errors, r.Status())
	}
	requireFoldEq(t, r.Def, r)
	assertIncrementalFoldEq(t, r.Def, j.Occurrences())
}

func TestM4_ParallelRequestIsolation(t *testing.T) {
	def, err := ParseDSL([]byte(toolDSL))
	if err != nil {
		t.Fatal(err)
	}
	def.Nodes["start"].Transitions[0].Next = "fork"
	def.Nodes["fork"] = &Node{ID: "fork", Type: "parallel", Transitions: []Transition{{Next: "agent"}, {Next: "other"}}}
	copyNode := *def.Nodes["agent"]
	copyNode.ID = "other"
	def.Nodes["other"] = &copyNode
	h, j := &captureExecutor{}, NewMemoryJournal()
	r := NewRuntime(def, h, WithJournal(j))
	r.Start("i", "e", nil, Event{ID: "s", Name: "submit"})
	if len(h.cmds) != 2 {
		t.Fatal("expected two branches")
	}
	first := h.cmds[0]
	r.Feed(callTool("a", first.ID, "credit", "a", 10))
	if len(h.cmds) != 4 || h.cmds[2].NodeID != first.NodeID || h.cmds[3].NodeID != first.NodeID || len(r.Ctx.ToolCharges) != 1 {
		t.Fatal("cross-branch dispatch")
	}
	requireFoldEq(t, def, r)
}

func TestM4_JournalFailurePreventsDelivery(t *testing.T) {
	r, h, _ := startTools(t, toolDSL)
	r.Ctx.Journal = &failingJournal{}
	res := r.Feed(callTool("a", h.last().ID, "credit", "a", 10))
	if !res.HasErrors() || len(h.cmds) != 1 || len(r.Ctx.ToolCharges) != 0 {
		t.Fatal("tool dispatched without a durable command")
	}
}

func TestM4_NestedParametersAndRateWindow(t *testing.T) {
	raw := strings.Replace(toolDSL, `"cents":"number"`, `"cents":"number","tags":{"type":"array","elem":{"type":"object","fields":{"tag":{"type":"enum","values":["ok"]}}}}`, 1)
	r, h, j := startTools(t, raw)
	ev := callTool("a", h.last().ID, "credit", "a", 10)
	args := ev.Payload["arguments"].(map[string]interface{})
	args["tags"] = []interface{}{map[string]interface{}{"tag": "ok"}}
	r.Feed(ev)
	if len(h.cmds) != 3 {
		t.Fatal("valid nested payload rejected")
	}
	ev = callTool("b", h.last().ID, "credit", "a", 10)
	ev.Payload["arguments"].(map[string]interface{})["tags"] = []interface{}{map[string]interface{}{"tag": "ok", "extra": "no"}}
	r.Feed(ev)
	assertBlocked(t, j, "schema")
	p := r.Def.Nodes["agent"].Ai.ToolPolicy
	p.EffectBudget.MaxPerMinute = 1
	c := r.Ctx.ToolCharges[0]
	c.RequestID = "next"
	c.At = c.At.Add(time.Minute)
	if p.exceeded(r.Ctx.ToolCharges, c) != "" {
		t.Fatal("expired call still counts against rate")
	}
}

func TestM4_InvalidFinalReplyDoesNotCommitOutput(t *testing.T) {
	def := aiDef(t)
	j := NewMemoryJournal()
	r := NewRuntime(def, &captureExecutor{}, WithJournal(j))
	r.Start("i", "e", nil, Event{ID: "s", Name: "submit"})
	r.Feed(aiResultEvent("a", "outside", 0.9))
	if _, ok := r.Ctx.Variables["confidence"]; ok {
		t.Fatal("invalid choice wrote output")
	}
	for _, o := range j.Occurrences() {
		if o.Kind == OccAIBlocked && o.Kind.String() == "ai_blocked" {
			return
		}
	}
	t.Fatal("missing AI rejection")
}

func TestM4_FailedToolStopsLoop(t *testing.T) {
	def, err := ParseDSL([]byte(toolDSL))
	if err != nil {
		t.Fatal(err)
	}
	host := NewInMemorySideEffectExecutor(DefaultAICommandType)
	r := NewRuntime(def, host)
	r.Start("i", "e", nil, Event{ID: "s", Name: "submit"})
	r.Feed(callTool("x", r.Ctx.Waitings[instanceSlot].RequestID, "credit", "a", 10))
	if r.Ctx.CurrentNode != "review" || len(r.Ctx.ToolCharges) != 1 || len(host.Outcomes()) != 2 {
		t.Fatalf("tool failure %s %+v", r.Ctx.CurrentNode, host.Outcomes())
	}
	assertBlocked(t, r.Journal.(*MemoryJournal), "execution_failed")
}

func TestM4_OutboxRestoresContinuationWithoutDoubleCharge(t *testing.T) {
	r, h, j := startTools(t, toolDSL)
	r.Feed(callTool("a", h.last().ID, "credit", "a", 60))
	truncated := NewMemoryJournal()
	for _, o := range j.Occurrences() {
		if err := truncated.Append(&o); err != nil {
			t.Fatal(err)
		}
		if o.ToolCharge != nil {
			break
		}
	}
	store := NewMemoryInstanceStore()
	if err := store.CreateInstance(InstanceRecord{InstanceID: "i", DefinitionID: r.Def.ID}); err != nil {
		t.Fatal(err)
	}
	host := &captureExecutor{}
	m := NewManager([]*ProcessDef{r.Def}, host, WithManagerStore(store), WithManagerJournal(truncated))
	_, restored, _, err := m.load("i")
	if err != nil {
		t.Fatal(err)
	}
	if len(host.cmds) != 2 || host.cmds[0].ID != h.cmds[1].ID || host.cmds[1].ID != h.cmds[2].ID || len(restored.Ctx.ToolCharges) != 1 {
		t.Fatal("outbox retry changed command identity or charge")
	}
	if res, err := m.Feed("i", callTool("b", host.last().ID, "credit", "a", 41)); err != nil || res.HasErrors() {
		t.Fatalf("%v %v", res, err)
	}
	assertBlocked(t, truncated, "amount")
}

func TestM4_PolicyAndChargesSurviveEvidence(t *testing.T) {
	r, h, j := startTools(t, toolDSL)
	reg := NewVersionRegistry()
	if _, err := reg.RegisterVersion(r.Def, &VersionInfo{Proposer: "one", Owner: "two"}); err != nil {
		t.Fatal(err)
	}
	r.Feed(callTool("1", h.last().ID, "credit", "a", 50))
	r.Feed(callTool("2", h.last().ID, "credit", "a", 51))
	b, err := ExportEvidence([]*ProcessDef{r.Def}, reg, nil, j.Occurrences())
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	b, err = DecodeEvidence(raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyEvidence(b); err != nil {
		t.Fatal(err)
	}
	node := b.Definitions[0].Definition.Nodes["agent"]
	node.Ai.EffectBudget.MaxAmount++
	if err := VerifyEvidence(b); err == nil {
		t.Fatal("changed budget not detected")
	}
	if len(Diff(r.Def, b.Definitions[0].Definition).Changes) == 0 {
		t.Fatal("missing tool policy diff")
	}
	node.Ai.EffectBudget.MaxAmount--
	for _, e := range b.ExecutionLog {
		if e.Occurrence.ToolCharge != nil {
			e.Occurrence.ToolCharge.Amount++
			if err := VerifyEvidence(b); err == nil {
				t.Fatal("changed tool charge not detected")
			}
			return
		}
	}
	t.Fatal("missing charge")
}
