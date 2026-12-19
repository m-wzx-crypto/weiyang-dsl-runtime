package dsl

import (
	"fmt"
	"testing"
	"time"
)

type regressionExpressionEngine struct{ result bool }

func (e *regressionExpressionEngine) Validate(string) error { return nil }
func (e *regressionExpressionEngine) TypeCheck(string, *TypeSchema) []TypeError {
	return nil
}
func (e *regressionExpressionEngine) Evaluate(string, map[string]interface{}) (bool, error) {
	return e.result, nil
}

func regressionEngineDef() *ProcessDef {
	return &ProcessDef{ID: "engine_regression", Version: "1", StartNode: "route", Nodes: map[string]*Node{
		"route": {ID: "route", Type: "condition", Transitions: []Transition{
			{When: "true", Next: "default-path"}, {Next: "custom-path"},
		}},
		"default-path": {ID: "default-path", Type: "end"},
		"custom-path":  {ID: "custom-path", Type: "end"},
	}}
}

func TestRegression_ExplicitExpressionEngineReachesContext(t *testing.T) {
	def := regressionEngineDef()
	custom := &regressionExpressionEngine{result: false}
	r := NewRuntime(def, NewInMemorySideEffectExecutor(), WithExpressionEngine(custom))
	r.Start("inst-engine", "exec-engine", nil, Event{ID: "start", Name: "submit"})
	if r.Ctx.CurrentNode != "custom-path" {
		t.Fatalf("NewRuntime used default engine, landed at %q", r.Ctx.CurrentNode)
	}

	log := []Occurrence{
		{Seq: 1, Time: time.Now(), InstanceID: "inst-resume", ExecutionID: "exec-resume", Kind: OccStarted},
		{Seq: 2, Time: time.Now(), InstanceID: "inst-resume", ExecutionID: "exec-resume", Kind: OccEventConsumed,
			Event: &Event{ID: "e", Name: "submit"}},
		{Seq: 3, Time: time.Now(), InstanceID: "inst-resume", ExecutionID: "exec-resume", Kind: OccNodeSet, NodeID: "route"},
		{Seq: 4, Time: time.Now(), InstanceID: "inst-resume", ExecutionID: "exec-resume", Kind: OccStatus, Status: StatusRunning.String()},
	}
	resumed, err := Resume(def, log, NewInMemorySideEffectExecutor(), WithExpressionEngine(custom))
	if err != nil {
		t.Fatalf("resume: %v", err)
	}
	if res := resumed.Run(); res.HasErrors() {
		t.Fatalf("run resumed: %v", res.Errors)
	}
	if resumed.Ctx.CurrentNode != "custom-path" {
		t.Fatalf("Resume used default engine, landed at %q", resumed.Ctx.CurrentNode)
	}
}

func TestRegression_FoldAndResumeRestoreStartedAtExactly(t *testing.T) {
	def := m3ReplayDef()
	journal := NewMemoryJournal()
	r := NewRuntime(def, NewInMemorySideEffectExecutor(), WithJournal(journal))
	r.Start("inst-time", "exec-time", nil, Event{ID: "start", Name: "submit"})
	folded, err := Fold(def, journal.Occurrences())
	if err != nil {
		t.Fatalf("fold: %v", err)
	}
	if !folded.StartedAt.Equal(r.Ctx.StartedAt) {
		t.Fatalf("fold StartedAt = %s, live = %s", folded.StartedAt, r.Ctx.StartedAt)
	}
	resumed, err := Resume(def, journal.Occurrences(), nil)
	if err != nil {
		t.Fatalf("resume: %v", err)
	}
	if !resumed.Ctx.StartedAt.Equal(r.Ctx.StartedAt) {
		t.Fatalf("resume StartedAt = %s, live = %s", resumed.Ctx.StartedAt, r.Ctx.StartedAt)
	}
}

func TestRegression_ManagerHonorsAutoCompensateOption(t *testing.T) {
	for _, tc := range []struct {
		name         string
		enabled      bool
		wantUndoRuns int
	}{{"default off", false, 0}, {"explicit on", true, 2}} {
		t.Run(tc.name, func(t *testing.T) {
			exec := NewInMemorySideEffectExecutor("book_hotel", "charge_card", "cancel_hotel", "refund_card", "broken")
			opts := []ManagerOption{}
			if tc.enabled {
				opts = append(opts, WithManagerAutoCompensate())
			}
			m := NewManager([]*ProcessDef{sagaDef()}, exec, opts...)
			inst := fmt.Sprintf("manager-comp-%s", tc.name)
			if _, err := m.Start("saga", inst, "tenant", nil, Event{ID: inst + "-start", Name: "submit"}); err != nil {
				t.Fatalf("start: %v", err)
			}
			if _, err := m.Feed(inst, Event{ID: inst + "-reject", Name: "reject"}); err != nil {
				t.Fatalf("feed: %v", err)
			}
			undoRuns := 0
			for _, outcome := range exec.Outcomes() {
				if len(outcome.CommandID) >= 5 && outcome.CommandID[:5] == "undo:" {
					undoRuns++
				}
			}
			if undoRuns != tc.wantUndoRuns {
				t.Fatalf("compensation executions = %d, want %d; outcomes=%+v", undoRuns, tc.wantUndoRuns, exec.Outcomes())
			}
		})
	}
}

func TestRegression_MemoryWakeableSortsBeforeLimit(t *testing.T) {
	store := NewMemoryInstanceStore()
	now := time.Now()
	wakes := map[string]time.Time{
		"due-soon":  now.Add(1 * time.Minute),
		"due-later": now.Add(2 * time.Minute),
		"due-now":   now,
	}
	for id, wake := range wakes {
		w := wake
		if err := store.PutInstance(InstanceRecord{InstanceID: id, Status: StatusWaiting.String(), WakeUpAt: &w}); err != nil {
			t.Fatalf("put %s: %v", id, err)
		}
	}
	got, err := store.ListWakeable(now.Add(3*time.Minute), 2)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(got) != 2 || got[0].InstanceID != "due-now" || got[1].InstanceID != "due-soon" {
		t.Fatalf("wakeable order/limit = %+v, want due-now,due-soon", got)
	}
}

func TestRegression_ResumeAtRejectsNilDefinition(t *testing.T) {
	if _, err := ResumeAt(nil, nil, 0, nil); err == nil {
		t.Fatal("ResumeAt(nil) must return an error instead of panicking")
	}
}

func TestRegression_ParallelJoinWaitsForSeparateDecision(t *testing.T) {
	def := parallelDef()
	for _, id := range []string{"b1", "b2"} {
		def.Nodes[id].Transitions[0].Next = "confirm"
	}
	def.Nodes["confirm"] = &Node{ID: "confirm", Type: "approval", RequirePrincipal: true,
		Transitions: []Transition{{Event: "b2ok", Next: "end"}}}
	r := NewRuntime(def, nil, WithJournal(NewMemoryJournal()))
	r.Start("i", "e", nil, Event{ID: "s", Name: "submit"})
	r.Feed(Event{ID: "1", Name: "b1ok"})
	res := r.Feed(Event{ID: "2", Name: "b2ok"})
	if res.HasErrors() || r.Status() != StatusWaiting || r.Ctx.CurrentNode != "confirm" {
		t.Fatalf("expected separate confirmation, got %s at %s: %v", r.Status(), r.Ctx.CurrentNode, res.Errors)
	}
	requireFoldEq(t, def, r)
	ev := Event{ID: "3", Name: "b2ok"}
	if !principalRejected(r.Feed(ev)) {
		t.Fatal("confirmation requires a principal")
	}
	ev.Principal = &Principal{Kind: PrincipalHuman, ID: "reviewer"}
	if res := r.Feed(ev); res.HasErrors() || r.Status() != StatusCompleted {
		t.Fatalf("confirmation failed: %v", res.Errors)
	}
	requireFoldEq(t, def, r)
}
