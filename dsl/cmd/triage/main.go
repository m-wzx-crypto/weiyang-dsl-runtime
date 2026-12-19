// Command triage compares two simulated model replies to the same ticket.
package main

import (
	_ "embed"
	"fmt"
	"os"

	"github.com/m-wzx-crypto/weiyang-dsl-runtime/dsl"
)

//go:embed triage.json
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
		return fmt.Errorf("invalid workflow: %v", v.Errors)
	}
	for _, choice := range []string{"billing", "refund"} {
		if err := route(def, choice); err != nil {
			return err
		}
	}
	return nil
}

func route(def *dsl.ProcessDef, choice string) error {
	journal := dsl.NewMemoryJournal()
	r := dsl.NewRuntime(def, dsl.NewInMemorySideEffectExecutor(), dsl.WithJournal(journal))
	start := r.Start("ticket-"+choice, "exec-"+choice, map[string]interface{}{"ticket": "I was charged twice."},
		dsl.Event{ID: "submit", Name: "submit", Principal: &dsl.Principal{Kind: dsl.PrincipalHuman, ID: "alice"}})
	if start.HasErrors() {
		return fmt.Errorf("submit: %v", start.Errors)
	}
	// The host supplies a simulated response. No model credentials are needed.
	result := r.Feed(dsl.Event{ID: "reply", Name: dsl.DefaultAIEventType, Payload: map[string]interface{}{
		"choice": choice, "model": "mock", "model_version": "1", "prompt_version": "triage-v1",
	}})
	if result.HasErrors() {
		return fmt.Errorf("reply: %v", result.Errors)
	}
	if err := r.JournalError(); err != nil {
		return err
	}
	restored, err := dsl.Fold(def, journal.Occurrences())
	if err != nil {
		return err
	}
	if restored.CurrentNode != r.Ctx.CurrentNode || restored.Status != r.Status() {
		return fmt.Errorf("replay diverged for %q", choice)
	}
	fmt.Printf("Model reply: %-9s Route: %-15s Replay: %s\n", choice, r.Ctx.CurrentNode, restored.CurrentNode)
	return nil
}
