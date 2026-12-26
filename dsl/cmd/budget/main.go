// Command budget simulates a host and three model callbacks. It moves no funds.
package main

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"os"

	"github.com/m-wzx-crypto/weiyang-dsl-runtime/dsl"
)

//go:embed credits.json
var workflow []byte

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	def, err := dsl.ParseDSL(workflow)
	if err != nil {
		return err
	}
	if v := dsl.Validate(def); !v.IsValid {
		return fmt.Errorf("invalid definition: %v", v.Errors)
	}
	j := dsl.NewMemoryJournal()
	limit := def.Nodes["agent"].Ai.EffectBudget.MaxAmount
	var requestID string
	var used int64
	calls := 0
	host := dsl.SideEffectFunc(func(_ *dsl.ExecutionContext, cmd dsl.SideEffectCommand) dsl.SideEffectResult {
		result := dsl.SideEffectResult{CommandID: cmd.ID, Status: "completed"}
		switch cmd.Type {
		case dsl.DefaultAICommandType:
			requestID = cmd.ID
		case dsl.ToolCommandType:
			var args struct {
				Units int64 `json:"units"`
			}
			if cmd.Target != "credit" || json.Unmarshal(cmd.Payload, &args) != nil {
				return dsl.SideEffectResult{Status: "failed", Error: fmt.Errorf("unexpected command %s", cmd.Target)}
			}
			calls++
			used += args.Units
			fmt.Printf("host     credit %d   used %d/%d\n", args.Units, used, limit)
			result.Outcome = map[string]interface{}{"credited": args.Units}
		default:
			return dsl.SideEffectResult{Status: "failed", Error: fmt.Errorf("unexpected command %s", cmd.Type)}
		}
		return result
	})
	r := dsl.NewRuntime(def, host, dsl.WithJournal(j))
	if res := r.Start("demo", "run", nil, dsl.Event{ID: "s", Name: "submit", Principal: &dsl.Principal{Kind: dsl.PrincipalHuman, ID: "alice"}}); res.HasErrors() {
		return fmt.Errorf("submit: %v", res.Errors)
	}
	for i := 1; i <= 3; i++ {
		if i == 3 {
			r, err = dsl.Resume(def, j.Occurrences(), host, dsl.WithJournal(j))
			if err != nil {
				return err
			}
			fmt.Printf("resume   %d reservations restored\n", len(r.Ctx.ToolCharges))
		}
		ev := dsl.Event{ID: fmt.Sprint(i), Name: dsl.DefaultAIEventType, Payload: map[string]interface{}{
			"request_id": requestID, "model": "mock", "model_version": "1", "prompt_version": "credits-v1",
			"tool": "credit", "arguments": map[string]interface{}{"units": 40, "account": "A"},
		}}
		if res := r.Feed(ev); res.HasErrors() {
			return fmt.Errorf("callback %d: %v", i, res.Errors)
		}
	}
	log := j.Occurrences()
	for _, o := range log {
		if o.Kind == dsl.OccToolBlocked {
			fmt.Printf("journal  %s   tool=%s reason=%s\n", o.Kind, o.ToolName, o.ErrText)
		}
	}
	replay, err := dsl.Fold(def, log)
	if err != nil {
		return err
	}
	fmt.Printf("replay   %s at %s   host calls=%d\n", replay.Status, replay.CurrentNode, calls)
	if replay.CurrentNode != "manual_review" || replay.CurrentNode != r.Ctx.CurrentNode || calls != 2 || used != 80 {
		return fmt.Errorf("unexpected budget result")
	}
	return nil
}
