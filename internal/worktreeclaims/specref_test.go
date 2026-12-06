package worktreeclaims

import (
	"testing"
	"time"
)

func TestValidateSpecRefAndManifestIntegration(t *testing.T) {
	t.Parallel()

	valid := &SpecRef{
		Provider:    "specscore",
		Scope:       "github.com/sneat-co/sneat-specs",
		Kind:        "effort",
		ID:          "effort-003b",
		ExternalURL: "https://specscore.studio/app/github.com/sneat-co/sneat-specs/spec/efforts/effort-003b",
	}

	m := Manifest{
		Version:    1,
		EffortID:   "effort-003b-specref",
		EffortKind: EffortKindFeature,
		Repository: "sneat-dev/wb",
		Worktree:   "/tmp/wt",
		Branch:     "effort-003b-specref",
		Base:       "main",
		BaseSHA:    "abc123",
		CreatedAt:  time.Now().UTC(),
		Provenance: ProvenanceCreated,
		SpecRef:    valid,
	}
	if err := ValidateManifest(m); err != nil {
		t.Fatalf("ValidateManifest with valid SpecRef failed: %v", err)
	}
	// EffortID remains path-safe and decoupled from SpecRef (ARG-05).
	if !ValidEffortPath(m.EffortID) {
		t.Fatalf("expected path-safe EffortID, got %q", m.EffortID)
	}

	cases := []struct {
		name string
		ref  SpecRef
	}{
		{name: "bad provider", ref: SpecRef{Provider: "jira", Scope: "s", Kind: "effort", ID: "1"}},
		{name: "empty scope", ref: SpecRef{Provider: "specscore", Scope: " ", Kind: "effort", ID: "1"}},
		{name: "bad kind", ref: SpecRef{Provider: "specscore", Scope: "s", Kind: "bogus", ID: "1"}},
		{name: "empty id", ref: SpecRef{Provider: "specscore", Scope: "s", Kind: "effort", ID: ""}},
		{name: "javascript url", ref: SpecRef{Provider: "specscore", Scope: "s", Kind: "effort", ID: "1", ExternalURL: "javascript:alert(1)"}},
		{name: "missing host", ref: SpecRef{Provider: "specscore", Scope: "s", Kind: "effort", ID: "1", ExternalURL: "https://"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			bad := m
			ref := tc.ref
			bad.SpecRef = &ref
			if err := ValidateManifest(bad); err == nil {
				t.Fatalf("expected ValidateManifest to reject %s", tc.name)
			}
		})
	}
}
