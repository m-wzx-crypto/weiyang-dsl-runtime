package dsl

import "testing"

func TestRegression_MemoryJournalDeepCopiesAtAppendAndRead(t *testing.T) {
	j := NewMemoryJournal()
	actor := &Principal{Kind: PrincipalHuman, ID: "u-original"}
	occ := &Occurrence{
		InstanceID: "inst-immutable", Kind: OccEventConsumed,
		Event: &Event{ID: "e1", Name: "submit", Principal: actor, Payload: map[string]interface{}{
			"nested":    map[string]interface{}{"value": "original"},
			"items":     []interface{}{map[string]interface{}{"value": "original"}},
			"typed":     []string{"original"},
			"typedMap":  map[string]string{"value": "original"},
			"typedDeep": map[string][]string{"values": {"original"}},
		}},
		Actor: actor,
		VarValue: map[string]interface{}{"nested": map[string]interface{}{"value": "original"},
			"typed": map[string]string{"value": "original"}},
		Outcome: map[string]interface{}{"nested": map[string]interface{}{"value": "original"}},
		Branch:  &BranchState{ID: "b", Actor: actor},
		Waiting: &WaitingState{Kind: "deadline", Actor: actor},
		Command: &SideEffectCommand{ID: "cmd", Payload: []byte("original"), Compensation: &SideEffect{
			Type: "undo", Payload: []byte("original"),
		}},
		Undo: &UndoEntry{Effect: SideEffect{Type: "undo", Payload: []byte("original")}},
	}
	if err := j.Append(occ); err != nil {
		t.Fatalf("append: %v", err)
	}

	occ.Event.Name = "forged"
	occ.Event.Payload["nested"].(map[string]interface{})["value"] = "forged"
	occ.Event.Payload["items"].([]interface{})[0].(map[string]interface{})["value"] = "forged"
	occ.Event.Payload["typed"].([]string)[0] = "forged"
	occ.Event.Payload["typedMap"].(map[string]string)["value"] = "forged"
	occ.Event.Payload["typedDeep"].(map[string][]string)["values"][0] = "forged"
	occ.VarValue.(map[string]interface{})["nested"].(map[string]interface{})["value"] = "forged"
	occ.VarValue.(map[string]interface{})["typed"].(map[string]string)["value"] = "forged"
	occ.Outcome["nested"].(map[string]interface{})["value"] = "forged"
	occ.Actor.ID = "forged"
	occ.Branch.Actor.ID = "forged"
	occ.Waiting.Actor.ID = "forged"
	occ.Command.Payload[0] = 'X'
	occ.Command.Compensation.Payload[0] = 'X'
	occ.Undo.Effect.Payload[0] = 'X'

	got := j.Occurrences()[0]
	if got.Event.Name != "submit" || got.Actor.ID != "u-original" ||
		got.Event.Payload["nested"].(map[string]interface{})["value"] != "original" ||
		got.Event.Payload["items"].([]interface{})[0].(map[string]interface{})["value"] != "original" ||
		got.Event.Payload["typed"].([]string)[0] != "original" ||
		got.Event.Payload["typedMap"].(map[string]string)["value"] != "original" ||
		got.Event.Payload["typedDeep"].(map[string][]string)["values"][0] != "original" ||
		got.VarValue.(map[string]interface{})["nested"].(map[string]interface{})["value"] != "original" ||
		got.VarValue.(map[string]interface{})["typed"].(map[string]string)["value"] != "original" ||
		got.Outcome["nested"].(map[string]interface{})["value"] != "original" ||
		got.Branch.Actor.ID != "u-original" || got.Waiting.Actor.ID != "u-original" ||
		string(got.Command.Payload) != "original" || string(got.Command.Compensation.Payload) != "original" ||
		string(got.Undo.Effect.Payload) != "original" {
		t.Fatalf("append retained caller aliases: %+v", got)
	}

	// 修改任一读出口返回的嵌套对象，也不能反向改写日志。
	got.Event.Name = "read-forged"
	got.Event.Payload["nested"].(map[string]interface{})["value"] = "read-forged"
	got.Outcome["nested"].(map[string]interface{})["value"] = "read-forged"
	got.Command.Payload[0] = 'Y'
	loaded, err := j.LoadOccurrences("inst-immutable")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	again := loaded[0]
	if again.Event.Name != "submit" ||
		again.Event.Payload["nested"].(map[string]interface{})["value"] != "original" ||
		again.Outcome["nested"].(map[string]interface{})["value"] != "original" ||
		string(again.Command.Payload) != "original" {
		t.Fatalf("read result retained aliases with journal: %+v", again)
	}
}

func TestRegression_RegistryReturnsIndependentEntries(t *testing.T) {
	registry := NewVersionRegistry()
	def := w4OrderV1()
	registered, err := registry.RegisterVersion(def, &VersionInfo{Proposer: "u-p", Owner: "u-o"})
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	wantHash := registered.Hash
	registered.Hash = "forged"
	registered.Info.Owner = "forged"

	got := registry.GetVersion(def.ID, def.Version)
	if got == nil || got.Hash != wantHash || got.Info.Owner != "u-o" {
		t.Fatalf("register return mutated registry: %+v", got)
	}
	got.Hash = "forged-again"
	got.Info.Proposer = "forged-again"
	versions := registry.Versions(def.ID)
	if len(versions) != 1 || versions[0].Hash != wantHash || versions[0].Info.Proposer != "u-p" {
		t.Fatalf("GetVersion return mutated registry: %+v", versions)
	}
	versions[0].Info.Owner = "forged-from-list"
	if final := registry.GetVersion(def.ID, def.Version); final.Info.Owner != "u-o" || final.Hash != wantHash {
		t.Fatalf("Versions return mutated registry: %+v", final)
	}
}

func TestRegression_SnapshotIsolatesMutableState(t *testing.T) {
	c := &ExecutionContext{
		Variables:         map[string]interface{}{"tags": []string{"original"}},
		CurrentEvent:      &Event{Principal: &Principal{ID: "alice"}, Payload: map[string]interface{}{"ids": []int{1}}},
		Waitings:          map[string]*WaitingState{"slot": {Actor: &Principal{ID: "bob"}}},
		SideEffectResults: []SideEffectResult{{Outcome: map[string]interface{}{"ok": true}}},
		UndoStack:         []UndoEntry{{Effect: SideEffect{Payload: []byte("a"), Compensation: &SideEffect{Payload: []byte("b")}}}},
	}
	s := c.Snapshot()
	s.Variables["tags"].([]string)[0] = "changed"
	s.CurrentEvent.Principal.ID = "changed"
	s.CurrentEvent.Payload["ids"].([]int)[0] = 2
	s.Waitings["slot"].Actor.ID = "changed"
	s.SideEffectResults[0].Outcome["ok"] = false
	s.UndoStack[0].Effect.Payload[0] = 'x'
	s.UndoStack[0].Effect.Compensation.Payload[0] = 'y'
	if c.Variables["tags"].([]string)[0] != "original" || c.CurrentEvent.Principal.ID != "alice" ||
		c.CurrentEvent.Payload["ids"].([]int)[0] != 1 || c.Waitings["slot"].Actor.ID != "bob" ||
		c.SideEffectResults[0].Outcome["ok"] != true || string(c.UndoStack[0].Effect.Payload) != "a" ||
		string(c.UndoStack[0].Effect.Compensation.Payload) != "b" {
		t.Fatal("snapshot mutation changed live execution state")
	}
}
