// Command demo runs an approval and reconstructs it from an evidence file.
package main

import (
	_ "embed"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/m-wzx-crypto/weiyang-dsl-runtime/dsl"
)

//go:embed approval.json
var workflow []byte

func main() {
	amount := flag.Int("amount", 10001, "whole units to submit")
	path := flag.String("replay", "", "verify and replay a previous demo file without starting a new run")
	flag.Parse()
	if err := run(os.Stdout, *amount, *path); err != nil {
		fmt.Fprintln(os.Stderr, "demo:", err)
		os.Exit(1)
	}
}

func run(out io.Writer, amount int, path string) error {
	if path == "" {
		data, err := execute(out, amount)
		if err != nil {
			return err
		}
		f, err := os.CreateTemp("", "weiyang-*.json")
		if err != nil {
			return err
		}
		path = f.Name()
		_, err = f.Write(data)
		closeErr := f.Close()
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
		fmt.Fprintln(out, "Evidence file:", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return replay(out, data)
}

func human(id string) *dsl.Principal { return &dsl.Principal{Kind: dsl.PrincipalHuman, ID: id} }

func execute(out io.Writer, amount int) ([]byte, error) {
	if amount < 0 {
		return nil, fmt.Errorf("amount must be non-negative")
	}
	def, err := dsl.ParseDSL(workflow)
	if err != nil {
		return nil, err
	}
	if v := dsl.Validate(def); !v.IsValid {
		return nil, fmt.Errorf("invalid workflow: %v", v.Errors)
	}
	reg := dsl.NewVersionRegistry()
	if _, err := reg.RegisterVersion(def, &dsl.VersionInfo{Proposer: "author", Owner: "operations"}); err != nil {
		return nil, err
	}
	rules, events := dsl.NewMemoryJournal(), dsl.NewMemoryJournal()
	if _, err := dsl.NewActivator(reg, rules).Activate(def.ID, def.Version, human("reviewer")); err != nil {
		return nil, err
	}
	r := dsl.NewRuntime(def, nil, dsl.WithJournal(events))
	res := r.Start("demo", "run-1", map[string]interface{}{"amount": amount}, dsl.Event{ID: "1", Name: "submit", Principal: human("alice")})
	if res.HasErrors() || r.Status() != dsl.StatusWaiting {
		return nil, fmt.Errorf("submit: %s %v", r.Status(), res.Errors)
	}
	node := r.Ctx.CurrentNode
	who := map[string]string{"manager_approve": "manager", "gm_approve": "general-manager"}[node]
	if who == "" {
		return nil, fmt.Errorf("unexpected approval node %q", node)
	}
	res = r.Feed(dsl.Event{ID: "2", Name: "approve", Principal: human(who)})
	if res.HasErrors() || r.Status() != dsl.StatusCompleted {
		return nil, fmt.Errorf("approve: %s %v", r.Status(), res.Errors)
	}
	fmt.Fprintf(out, "Run      amount=%d -> %s -> %s\n", amount, node, r.Status())
	bundle, err := dsl.ExportEvidence([]*dsl.ProcessDef{def}, reg, rules.Occurrences(), events.Occurrences())
	if err != nil {
		return nil, err
	}
	return json.MarshalIndent(bundle, "", "  ")
}

func replay(out io.Writer, data []byte) error {
	b, err := dsl.DecodeEvidence(data)
	if err != nil {
		return err
	}
	if err := dsl.VerifyEvidence(b); err != nil {
		return err
	}
	if len(b.Definitions) != 1 || b.Definitions[0].Definition.ID != "amount_approval" {
		return fmt.Errorf("expected a demo approval bundle")
	}
	def := b.Definitions[0].Definition
	fmt.Fprintf(out, "Verify   %s v%s | root %s\n", def.ID, def.Version, b.RootHash)
	var log []dsl.Occurrence
	var checkpoint int64
	for _, entry := range b.ExecutionLog {
		o := entry.Occurrence
		log = append(log, o)
		if o.Kind == dsl.OccEventConsumed && o.Event != nil && o.Actor != nil {
			fmt.Fprintf(out, "Audit    #%d %s by %s\n", o.Seq, o.Event.Name, o.Actor.ID)
		}
		if o.Kind == dsl.OccStatus && o.Status == dsl.StatusWaiting.String() {
			checkpoint = o.Seq
		}
	}
	if checkpoint == 0 {
		return fmt.Errorf("no waiting checkpoint")
	}
	before, err := dsl.FoldTo(def, log, checkpoint)
	if err != nil {
		return err
	}
	after, err := dsl.Fold(def, log)
	if err != nil {
		return err
	}
	if before.Status != dsl.StatusWaiting || after.Status != dsl.StatusCompleted {
		return fmt.Errorf("unexpected replay states: %s -> %s", before.Status, after.Status)
	}
	fmt.Fprintf(out, "Replay   #%d %s at %s -> #%d %s at %s\n", checkpoint, before.Status, before.CurrentNode, log[len(log)-1].Seq, after.Status, after.CurrentNode)
	return nil
}
