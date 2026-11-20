package dsl

import (
	"testing"
	"time"
)

func compareDef() *ProcessDef {
	return &ProcessDef{ID: "compare_regression", Version: "1", StartNode: "ai", Nodes: map[string]*Node{
		"ai":    {ID: "ai", Type: "ai", Ai: &AIConfig{OnError: "human"}},
		"human": {ID: "human", Type: "approval"},
		"end":   {ID: "end", Type: "end"},
	}}
}

func TestRegression_AIEscalationRecordsExplicitReason(t *testing.T) {
	def := &ProcessDef{ID: "ai_reason", Version: "1", StartNode: "start", Nodes: map[string]*Node{
		"start": {ID: "start", Type: "start", Transitions: []Transition{{Event: "submit", Next: "ai"}}},
		"ai":    {ID: "ai", Type: "ai", Ai: &AIConfig{OnError: "human"}},
		"human": {ID: "human", Type: "approval"},
		"end":   {ID: "end", Type: "end"},
	}}
	j := NewMemoryJournal()
	r := NewRuntime(def, NewInMemorySideEffectExecutor("ai_infer"), WithJournal(j))
	r.Start("inst-ai", "exec-ai", nil, Event{ID: "s", Name: "submit"})
	model := &Principal{Kind: PrincipalModel, ID: "m", Model: "gpt", ModelVersion: "1", PromptVersion: "p"}
	if res := r.Feed(Event{ID: "ai-1", Name: "ai_result", Principal: model,
		Payload: map[string]interface{}{"error": "provider timeout"}}); res.HasErrors() {
		t.Fatalf("feed ai failure: %v", res.Errors)
	}
	found := false
	for _, occ := range j.Occurrences() {
		if occ.Kind == OccTransition && occ.TransitionReason == TransitionReasonAIOnError {
			found = true
		}
	}
	if !found {
		t.Fatal("ai onError transition must record TransitionReason=ai_on_error")
	}
	m, err := metricsForRun(def, j.Occurrences())
	if err != nil {
		t.Fatalf("metrics: %v", err)
	}
	if m.Escalations != 1 || m.ModelCalls != 1 {
		t.Fatalf("ai escalation metrics = %+v, want escalation=1 modelCalls=1", m)
	}
}

func TestRegression_CompareDoesNotGuessAIEscalationFromTarget(t *testing.T) {
	def := compareDef()
	// 正常推理结果恰好路由到 onError 声明的目标节点:不是升级。
	occs := []Occurrence{
		{Seq: 1, Time: time.Unix(1, 0), InstanceID: "normal", ExecutionID: "exec", Kind: OccStarted},
		{Seq: 2, Time: time.Unix(2, 0), InstanceID: "normal", ExecutionID: "exec", Kind: OccEventConsumed,
			Event: &Event{ID: "ai", Name: "ai_result"}},
		{Seq: 3, InstanceID: "normal", ExecutionID: "exec", Kind: OccTransition,
			FromNode: "ai", ToNode: "human", TransitionEvent: "ai_result"},
	}
	m, err := metricsForRun(def, occs)
	if err != nil {
		t.Fatalf("metrics: %v", err)
	}
	if m.Escalations != 0 || m.EscalationRate != 0 {
		t.Fatalf("normal route to onError target must not be an escalation, got %+v", m)
	}
}

func TestRegression_CompareCountsBranchEscalations(t *testing.T) {
	def := compareDef()
	for _, reason := range []string{TransitionReasonDeadline, TransitionReasonAIOnError} {
		occs := []Occurrence{
			{Seq: 1, Time: time.Unix(1, 0), InstanceID: "branch", ExecutionID: "exec", Kind: OccStarted},
			{Seq: 2, Time: time.Unix(2, 0), InstanceID: "branch", ExecutionID: "exec", Kind: OccEventConsumed,
				Event: &Event{ID: "e", Name: "event"}},
			{Seq: 3, InstanceID: "branch", ExecutionID: "exec", Kind: OccScopePushed, NodeID: "fork",
				Scope: &ParallelScope{ID: "fork", ForkNode: "fork", Branches: map[string]*BranchState{
					"b": {ID: "b", StartNode: "ai"},
				}}},
			{Seq: 4, InstanceID: "branch", ExecutionID: "exec", Kind: OccBranchUpdated, NodeID: "fork",
				Branch: &BranchState{ID: "b", StartNode: "ai", CurrentNode: "human", TransitionReason: reason}},
		}
		m, err := metricsForRun(def, occs)
		if err != nil {
			t.Fatalf("metrics(%s): %v", reason, err)
		}
		if m.Escalations != 1 || m.EscalationRate != 1 {
			t.Fatalf("branch escalation %q must be counted, got %+v", reason, m)
		}
	}
}

func TestRegression_CompareResetsBranchTrackingOnScopeReentry(t *testing.T) {
	def := compareDef()
	branch := func(current, reason string) Occurrence {
		return Occurrence{InstanceID: "loop", ExecutionID: "exec", Kind: OccBranchUpdated, NodeID: "fork",
			Branch: &BranchState{ID: "b", StartNode: "s", CurrentNode: current, TransitionReason: reason}}
	}
	scopePush := Occurrence{InstanceID: "loop", ExecutionID: "exec", Kind: OccScopePushed, NodeID: "fork",
		Scope: &ParallelScope{ID: "fork", ForkNode: "fork", Branches: map[string]*BranchState{
			"b": {ID: "b", StartNode: "s"},
		}}}
	occs := []Occurrence{
		{Seq: 1, InstanceID: "loop", ExecutionID: "exec", Kind: OccStarted},
		scopePush,
		branch("x", ""),
		scopePush, // 环路第二轮进入同一 fork:分支跟踪必须重置。
		branch("y", ""),
	}
	m, err := metricsForRun(def, occs)
	if err != nil {
		t.Fatalf("metrics: %v", err)
	}
	if len(m.Routes) != 4 {
		t.Fatalf("re-entered fork must restart branch routes, got %d: %v", len(m.Routes), m.Routes)
	}
	secondRound := m.Routes[2]
	want := routeSegment{From: "fork", To: "s", Branch: "b"}.encode()
	if secondRound != want {
		t.Fatalf("second round route = %s, want %s", secondRound, want)
	}
}

func TestRegression_CompareRoutesAreAmbiguousDelimiterSafe(t *testing.T) {
	def := compareDef()
	a := []Occurrence{{Seq: 1, InstanceID: "a", ExecutionID: "exec", Kind: OccTransition,
		FromNode: "a->b", ToNode: "c"}}
	b := []Occurrence{{Seq: 1, InstanceID: "b", ExecutionID: "exec", Kind: OccTransition,
		FromNode: "a", ToNode: "b->c"}}
	cmp, err := CompareRuns(def, a, b)
	if err != nil {
		t.Fatalf("compare: %v", err)
	}
	if cmp.SameRoutes || cmp.RoutingAgreement != 0 {
		t.Fatalf("delimiter-colliding node ids must not compare equal: %+v", cmp)
	}
}
