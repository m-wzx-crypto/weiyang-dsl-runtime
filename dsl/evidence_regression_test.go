package dsl

import (
	"testing"
	"time"
)

func evidenceRegressionBundle(t *testing.T) *EvidenceBundle {
	t.Helper()
	registry, defs, definitionLog, executionLog := m3EvidenceFixture(t)
	bundle, err := ExportEvidence(defs, registry, definitionLog, executionLog)
	if err != nil {
		t.Fatalf("ExportEvidence: %v", err)
	}
	return bundle
}

// 重签被语义篡改的证据包，保证 VerifyEvidence 不能只靠哈希链错误通过测试。
func evidenceRegressionReseal(t *testing.T, bundle *EvidenceBundle) {
	t.Helper()
	occs := make([]Occurrence, len(bundle.DefinitionLog))
	for i := range bundle.DefinitionLog {
		occs[i] = bundle.DefinitionLog[i].Occurrence
	}
	chain, err := exportEvidenceChain(occs)
	if err != nil {
		t.Fatalf("re-seal definition log: %v", err)
	}
	bundle.DefinitionLog = chain
	root, err := evidenceRootHash(bundle)
	if err != nil {
		t.Fatalf("re-seal root: %v", err)
	}
	bundle.RootHash = root
}

func TestEvidenceRegression_ExportRejectsDefinitionDifferentFromRegistry(t *testing.T) {
	registry, defs, definitionLog, executionLog := m3EvidenceFixture(t)
	// 保持 ID/Version 不变，注册后修改内容，不得套用注册表中的原归属导出。
	defs[0].Name = "changed after registration"
	if _, err := ExportEvidence(defs, registry, definitionLog, executionLog); err == nil {
		t.Fatal("export must reject a definition whose hash differs from its registered version")
	}
}

func TestEvidenceRegression_VerifyRejectsInvalidActivationFacts(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*EvidenceBundle)
	}{
		{
			name: "draft status",
			mutate: func(b *EvidenceBundle) {
				b.DefinitionLog[0].Occurrence.Activation.Status = ActivationDraft
			},
		},
		{
			name: "zero activated at",
			mutate: func(b *EvidenceBundle) {
				b.DefinitionLog[0].Occurrence.Activation.ActivatedAt = time.Time{}
			},
		},
		{
			name: "nil activated by",
			mutate: func(b *EvidenceBundle) {
				b.DefinitionLog[0].Occurrence.Activation.ActivatedBy = nil
			},
		},
		{
			name: "activated by without kind",
			mutate: func(b *EvidenceBundle) {
				b.DefinitionLog[0].Occurrence.Activation.ActivatedBy.Kind = ""
			},
		},
		{
			name: "activated by without id",
			mutate: func(b *EvidenceBundle) {
				b.DefinitionLog[0].Occurrence.Activation.ActivatedBy.ID = ""
			},
		},
		{
			name: "nil actor",
			mutate: func(b *EvidenceBundle) {
				b.DefinitionLog[0].Occurrence.Actor = nil
			},
		},
		{
			name: "actor kind mismatch",
			mutate: func(b *EvidenceBundle) {
				b.DefinitionLog[0].Occurrence.Actor.Kind = PrincipalAgent
			},
		},
		{
			name: "actor id mismatch",
			mutate: func(b *EvidenceBundle) {
				b.DefinitionLog[0].Occurrence.Actor.ID = "another-user"
			},
		},
		{
			name: "actor display name mismatch",
			mutate: func(b *EvidenceBundle) {
				b.DefinitionLog[0].Occurrence.Actor.DisplayName = "Another User"
			},
		},
		{
			name: "actor model mismatch",
			mutate: func(b *EvidenceBundle) {
				b.DefinitionLog[0].Occurrence.Actor.Model = "another-model"
			},
		},
		{
			name: "actor model version mismatch",
			mutate: func(b *EvidenceBundle) {
				b.DefinitionLog[0].Occurrence.Actor.ModelVersion = "another-version"
			},
		},
		{
			name: "actor prompt version mismatch",
			mutate: func(b *EvidenceBundle) {
				b.DefinitionLog[0].Occurrence.Actor.PromptVersion = "another-prompt"
			},
		},
		{
			name: "missing proposer",
			mutate: func(b *EvidenceBundle) {
				occ := &b.DefinitionLog[0].Occurrence
				occ.Activation.Proposer = ""
				for i := range b.Definitions {
					if b.Definitions[i].Definition.ID == occ.DefID && b.Definitions[i].Definition.Version == occ.DefVersion {
						b.Definitions[i].Info.Proposer = ""
					}
				}
			},
		},
		{
			name: "missing owner",
			mutate: func(b *EvidenceBundle) {
				occ := &b.DefinitionLog[0].Occurrence
				occ.Activation.Owner = ""
				for i := range b.Definitions {
					if b.Definitions[i].Definition.ID == occ.DefID && b.Definitions[i].Definition.Version == occ.DefVersion {
						b.Definitions[i].Info.Owner = ""
					}
				}
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			bundle := evidenceRegressionBundle(t)
			tc.mutate(bundle)
			evidenceRegressionReseal(t, bundle)
			if err := VerifyEvidence(bundle); err == nil {
				t.Fatal("semantically invalid activation fact must fail verification")
			}
		})
	}
}
