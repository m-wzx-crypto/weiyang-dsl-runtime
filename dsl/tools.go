package dsl

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// ToolCommandType is reserved for validated calls. Target is the declared
// tool name, Payload is exactly the validated JSON argument object.
const ToolCommandType = "ai_tool"

// ToolSpec binds the accounting fields to the same arguments the host receives.
// Omit AmountParam only for a non-monetary tool. Each call affects one target.
type ToolSpec struct {
	Parameters  map[string]json.RawMessage `json:"parameters"`
	AmountParam string                     `json:"amountParam,omitempty"`
	TargetParam string                     `json:"targetParam"`
}

type EffectBudget struct {
	MaxAmount    int64 `json:"maxAmount"`
	MaxPerMinute int   `json:"maxPerMinute"`
	MaxTargets   int   `json:"maxTargets"`
}

// ToolPolicy is shared by the DSL decoder and the runtime definition.
type ToolPolicy struct {
	Tools         map[string]ToolSpec `json:"tools,omitempty"`
	MaxIterations int                 `json:"max_iterations,omitempty"`
	EffectBudget  *EffectBudget       `json:"effectBudget,omitempty"`
}

// ToolCharge is stored on the issued command itself. A retry of that outbox
// entry never reserves a second time. Failed attempts retain their reservation.
type ToolCharge struct {
	NodeID    string    `json:"nodeId"`
	RequestID string    `json:"requestId"`
	Amount    int64     `json:"amount"`
	Target    string    `json:"target"`
	At        time.Time `json:"at"`
}

func (p ToolPolicy) validate() error {
	if len(p.Tools) == 0 {
		if p.MaxIterations != 0 || p.EffectBudget != nil {
			return fmt.Errorf("limits require declared tools")
		}
		return nil
	}
	b := p.EffectBudget
	if p.MaxIterations <= 0 || b == nil || b.MaxAmount < 0 || b.MaxPerMinute <= 0 || b.MaxTargets <= 0 {
		return fmt.Errorf("tools require positive max_iterations, maxPerMinute, maxTargets and nonnegative maxAmount")
	}
	for name, s := range p.Tools {
		if name == "" || strings.TrimSpace(name) != name || s.Parameters == nil || s.TargetParam == "" {
			return fmt.Errorf("invalid tool %q: declare parameters and targetParam", name)
		}
		for key, raw := range s.Parameters {
			if strings.TrimSpace(key) == "" {
				return fmt.Errorf("tool %q has empty parameter name", name)
			}
			t, err := DecodeTypeSpec(raw)
			if err != nil {
				return fmt.Errorf("tool %s.%s: %w", name, key, err)
			}
			if key == s.TargetParam && t.Kind != TypeString && t.Kind != TypeEnum {
				return fmt.Errorf("tool %q target must be a string", name)
			}
			if key == s.AmountParam && t.Kind != TypeNumber && t.Kind != TypeMoney {
				return fmt.Errorf("tool %q amount must be numeric", name)
			}
		}
		if s.Parameters[s.TargetParam] == nil || (s.AmountParam != "" && s.Parameters[s.AmountParam] == nil) {
			return fmt.Errorf("tool %q references undeclared accounting parameter", name)
		}
	}
	return nil
}

func validToolValue(t *Type, v interface{}) bool {
	if v == nil {
		return false
	}
	if n, ok := v.(json.Number); ok && (t.Kind == TypeNumber || t.Kind == TypeMoney) {
		_, err := n.Float64()
		return err == nil
	}
	if checkAssignable("argument", t, v) != nil {
		return false
	}
	switch t.Kind {
	case TypeObject:
		m := v.(map[string]interface{})
		if m == nil || len(m) != len(t.Fields) {
			return false
		}
		for _, f := range t.Fields {
			if !validToolValue(f.Type, m[f.Name]) {
				return false
			}
		}
	case TypeArray:
		a := v.([]interface{})
		if a == nil {
			return false
		}
		for _, item := range a {
			if !validToolValue(t.Elem, item) {
				return false
			}
		}
	}
	return true
}

func (s ToolSpec) arguments(args map[string]interface{}, c *ToolCharge) ([]byte, error) {
	if len(args) != len(s.Parameters) {
		return nil, fmt.Errorf("wrong parameter count")
	}
	for name, raw := range s.Parameters {
		t, err := DecodeTypeSpec(raw)
		if err != nil || !validToolValue(t, args[name]) {
			return nil, fmt.Errorf("invalid parameter %q", name)
		}
	}
	c.Target, _ = args[s.TargetParam].(string)
	if strings.TrimSpace(c.Target) == "" {
		return nil, fmt.Errorf("empty target")
	}
	if s.AmountParam != "" {
		// Use the encoded value so accounting agrees with the serialized command.
		raw, err := json.Marshal(args[s.AmountParam])
		if err != nil {
			return nil, err
		}
		n, err := strconv.ParseInt(string(raw), 10, 64)
		if err != nil || n < 0 {
			return nil, fmt.Errorf("amount must be nonnegative integer minor units")
		}
		c.Amount = n
	}
	return json.Marshal(args)
}

// Limits are per (instance, node), shared across visits and parallel slots.
// Rate uses the runtime clock, never a model-supplied timestamp.
func (p ToolPolicy) exceeded(history []ToolCharge, c ToolCharge) string {
	b := p.EffectBudget
	remaining := b.MaxAmount
	calls, recent := 0, 0
	targets := map[string]bool{c.Target: true}
	for _, h := range history {
		if h.NodeID != c.NodeID {
			continue
		}
		if h.RequestID == c.RequestID {
			return "duplicate_request"
		}
		calls++
		if h.At.After(c.At.Add(-time.Minute)) {
			recent++
		}
		targets[h.Target] = true
		if h.Amount < 0 || h.Amount > remaining {
			return "amount"
		}
		remaining -= h.Amount
	}
	switch {
	case calls >= p.MaxIterations:
		return "max_iterations"
	case c.Amount > remaining:
		return "amount"
	case recent >= b.MaxPerMinute:
		return "rate"
	case len(targets) > b.MaxTargets:
		return "targets"
	}
	return ""
}

// matchToolRequest rejects stale or ambiguous callbacks before consuming them.
// Legacy AI nodes retain their broadcast semantics for ordinary final replies.
func (r *Runtime) matchToolRequest(ev Event) error {
	_, tool := ev.Payload["tool"]
	request, _ := ev.Payload["request_id"].(string)
	protected := false
	for _, w := range r.Ctx.Waitings {
		if w.Kind != waitKindAI {
			continue
		}
		node := r.Def.Nodes[w.NodeID]
		if node == nil || aiEventName(node) != ev.Name {
			continue
		}
		if tool || (node.Ai != nil && len(node.Ai.Tools) > 0) {
			protected = true
		}
		if request != "" && request == w.RequestID {
			return nil
		}
	}
	if protected {
		if tool {
			r.Ctx.record(OccToolBlocked, func(o *Occurrence) {
				o.Actor = ev.Principal.clone()
				o.ToolName, _ = ev.Payload["tool"].(string)
				o.CommandID = request
				o.ErrText = "request_id"
			})
		}
		return fmt.Errorf("AI callback requires a current request_id")
	}
	return nil
}

// handleTool returns true when the tool round replaces the normal transition.
// Denied calls fall through to the AI node's onError path.
func (r *Runtime) handleTool(node *Node, slot string, res *ExecutionResult) bool {
	ev := r.Ctx.CurrentEvent
	raw, ok := ev.Payload["tool"]
	if !ok {
		return false
	}
	name, _ := raw.(string)
	w := r.Ctx.Waitings[slot]
	if node.Ai == nil || w == nil || w.NodeID != node.ID || w.RequestID == "" || ev.Payload["request_id"] != w.RequestID {
		res.Errors = append(res.Errors, fmt.Errorf("no matching AI tool request"))
		return true
	}
	p := node.Ai.ToolPolicy
	block := func(reason string) bool {
		r.Ctx.record(OccToolBlocked, func(o *Occurrence) {
			o.Actor = ev.Principal.clone()
			o.NodeID = node.ID
			o.Slot = slot
			o.ToolName = name
			o.ErrText = reason
			o.CommandID = w.RequestID
		})
		return false
	}
	spec, ok := p.Tools[name]
	if !ok {
		return block("undeclared_tool")
	}
	if p.validate() != nil {
		return block("policy")
	}
	for _, key := range []string{"choice", "output", "error"} {
		if _, mix := ev.Payload[key]; mix {
			return block("schema")
		}
	}
	args, _ := ev.Payload["arguments"].(map[string]interface{})
	charge := ToolCharge{NodeID: node.ID, RequestID: w.RequestID, At: time.Now()}
	payload, err := spec.arguments(args, &charge)
	if err != nil {
		return block("schema")
	}
	if reason := p.exceeded(r.Ctx.ToolCharges, charge); reason != "" {
		return block(reason)
	}
	cmd := SideEffectCommand{ID: w.RequestID + ":tool", NodeID: node.ID, Type: ToolCommandType, Target: name, Payload: payload}
	result := r.deliverCharged(cmd, &charge)
	if r.Ctx.JournalErr != nil {
		res.Errors = append(res.Errors, r.Ctx.JournalErr)
		return true
	}
	if result.Error != nil || result.Status != "completed" {
		return block("execution_failed")
	}
	r.continueTool(node, slot, res, cmd, result)
	return true
}

func (r *Runtime) continueTool(node *Node, slot string, res *ExecutionResult, cmd SideEffectCommand, result SideEffectResult) {
	r.Ctx.IncrVisit(node.ID)
	r.emitAIRequest(node, slot, res, map[string]interface{}{"tool": cmd.Target, "command_id": cmd.ID, "outcome": result.Outcome})
}

// redeliverTool handles a crash after issuance but before a result was recorded.
// Only a matching, already reserved command may be retried. The host must
// deduplicate by command ID and return the recorded outcome on redelivery.
func (r *Runtime) redeliverTool(cmd SideEffectCommand) error {
	node := r.Def.Nodes[cmd.NodeID]
	if node == nil || node.Ai == nil {
		return fmt.Errorf("missing tool node %q", cmd.NodeID)
	}
	spec, ok := node.Ai.Tools[cmd.Target]
	if !ok || node.Ai.ToolPolicy.validate() != nil {
		return fmt.Errorf("undeclared pending tool %q", cmd.Target)
	}
	var args map[string]interface{}
	dec := json.NewDecoder(bytes.NewReader(cmd.Payload))
	dec.UseNumber()
	if err := dec.Decode(&args); err != nil {
		return err
	}
	var check ToolCharge
	if _, err := spec.arguments(args, &check); err != nil {
		return err
	}
	for _, c := range r.Ctx.ToolCharges {
		if c.NodeID != cmd.NodeID || cmd.ID != c.RequestID+":tool" || c.Amount != check.Amount || c.Target != check.Target {
			continue
		}
		for slot, w := range r.Ctx.Waitings {
			if w.Kind != waitKindAI || w.RequestID != c.RequestID || w.NodeID != c.NodeID {
				continue
			}
			result := r.executeIssued(cmd)
			if r.Ctx.JournalErr != nil {
				return r.Ctx.JournalErr
			}
			if result.Error != nil || result.Status != "completed" {
				return fmt.Errorf("pending tool %s failed: %v", cmd.ID, result.Error)
			}
			res := &ExecutionResult{}
			r.continueTool(node, slot, res, cmd, result)
			if res.HasErrors() {
				return res.Errors[0]
			}
			return r.Ctx.JournalErr
		}
	}
	return fmt.Errorf("missing active reservation for %s", cmd.ID)
}
