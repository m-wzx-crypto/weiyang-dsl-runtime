package dsl

// occurrence_clone.go 保护 append-only 日志的对象边界。
//
// Occurrence 的浅拷贝仍会共享 Event/Payload、Outcome、Command 等引用。MemoryJournal
// 在入站与出站都调用 cloneOccurrence,保证调用方持有的对象、日志内部事实和读取结果
// 三者互不别名;否则"不可变事实"会被任意一次事后赋值绕过。

func cloneOccurrence(occ Occurrence) Occurrence {
	cp := occ
	if occ.ToolCharge != nil {
		c := *occ.ToolCharge
		cp.ToolCharge = &c
	}
	cp.Actor = occ.Actor.clone()
	cp.Event = cloneEvent(occ.Event)
	cp.VarValue = deepCopyValue(occ.VarValue)
	if occ.Branch != nil {
		branch := *occ.Branch
		branch.Actor = occ.Branch.Actor.clone()
		cp.Branch = &branch
	}
	if occ.Waiting != nil {
		waiting := *occ.Waiting
		waiting.Actor = occ.Waiting.Actor.clone()
		cp.Waiting = &waiting
	}
	cp.Scope = cloneScope(occ.Scope)
	if occ.Command != nil {
		command := *occ.Command
		command.Payload = cloneBytes(occ.Command.Payload)
		command.Compensation = cloneSideEffect(occ.Command.Compensation)
		cp.Command = &command
	}
	cp.Outcome = deepCopyPayload(occ.Outcome)
	if occ.Undo != nil {
		undo := *occ.Undo
		undo.Effect = cloneSideEffectValue(occ.Undo.Effect)
		cp.Undo = &undo
	}
	cp.Activation = occ.Activation.clone()
	return cp
}

func cloneBytes(in []byte) []byte {
	if in == nil {
		return nil
	}
	out := make([]byte, len(in))
	copy(out, in)
	return out
}

func cloneSideEffect(effect *SideEffect) *SideEffect {
	if effect == nil {
		return nil
	}
	cp := cloneSideEffectValue(*effect)
	return &cp
}

func cloneSideEffectValue(effect SideEffect) SideEffect {
	cp := effect
	cp.Payload = cloneBytes(effect.Payload)
	cp.Compensation = cloneSideEffect(effect.Compensation)
	return cp
}

func cloneOccurrences(occs []Occurrence) []Occurrence {
	if occs == nil {
		return nil
	}
	out := make([]Occurrence, len(occs))
	for i := range occs {
		out[i] = cloneOccurrence(occs[i])
	}
	return out
}

func cloneEvent(event *Event) *Event {
	if event == nil {
		return nil
	}
	cp := *event
	cp.Principal = event.Principal.clone()
	cp.Payload = deepCopyPayload(event.Payload)
	return &cp
}
