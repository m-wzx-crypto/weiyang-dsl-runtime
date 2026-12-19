package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestApprovalDemo(t *testing.T) {
	for _, tc := range []struct {
		amount      int
		node, actor string
	}{
		{10000, "manager_approve", "manager"},
		{10001, "gm_approve", "general-manager"},
	} {
		t.Run(tc.node, func(t *testing.T) {
			var out bytes.Buffer
			data, err := execute(&out, tc.amount)
			if err != nil {
				t.Fatal(err)
			}
			file := filepath.Join(t.TempDir(), "demo.json")
			if err := os.WriteFile(file, data, 0600); err != nil {
				t.Fatal(err)
			}
			out.Reset()
			if err := run(&out, 0, file); err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{"submit by alice", "approve by " + tc.actor, "waiting at " + tc.node, "completed at end"} {
				if !strings.Contains(out.String(), want) {
					t.Fatalf("missing %q in %s", want, out.String())
				}
			}
			changed := bytes.ReplaceAll(data, []byte(`"alice"`), []byte(`"eve"`))
			out.Reset()
			if err := replay(&out, changed); err == nil || out.Len() != 0 {
				t.Fatal("modified evidence must be rejected before audit or replay")
			}
		})
	}
}
