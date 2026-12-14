package cmdworktree

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/cli/shared"
	"github.com/sneat-dev/wb/internal/orchestrate"
	"github.com/sneat-dev/wb/internal/worktrees"
	"github.com/spf13/cobra"
)

func attestedLandingCommand(acknowledge func(context.Context, orchestrate.WorktreeMergeAttestedLandingOptions) (orchestrate.WorktreeMergeAttestedLandingAcknowledgement, error), admission error) func() *cobra.Command {
	return func() *cobra.Command {
		inv := mergeTestInvocation(shared.Flags{ProjectsRoot: "/projects"})
		inv.operations.AcknowledgeAttestedLanding = acknowledge
		inv.bindings.Admission = func(*cobra.Command, bool) (worktrees.AgentIdentity, func(), error) {
			return worktrees.AgentIdentity{}, func() {}, admission
		}
		return newWorktreeMergeAcknowledgeAttestedLandingCmd(inv)
	}
}

func TestAcknowledgeAttestedLandingCommandPassesTheSignOffAndPrintsTheRecord(t *testing.T) {
	t.Parallel()
	var got orchestrate.WorktreeMergeAttestedLandingOptions
	ack := orchestrate.WorktreeMergeAttestedLandingAcknowledgement{
		Status: "attested_landing_acknowledged", Attestation: orchestrate.WorktreeMergeAttestedLandingAttestation, PullRequestNumber: 1070,
		Paths: []orchestrate.WorktreeMergeAttestedLandingPath{{Path: "specscore.yaml", State: orchestrate.AttestedLandingPathDiffers}},
	}
	build := attestedLandingCommand(func(_ context.Context, options orchestrate.WorktreeMergeAttestedLandingOptions) (orchestrate.WorktreeMergeAttestedLandingAcknowledgement, error) {
		got = options
		return ack, nil
	}, nil)
	out, _, err := mergeExecuteOriginal(t, "", build, "/receipt.json", "--actor", "alex", "--reason", "dry run")
	if err != nil {
		t.Fatal(err)
	}
	if got != (orchestrate.WorktreeMergeAttestedLandingOptions{ProjectsRoot: "/projects", Receipt: "/receipt.json", Actor: "alex", Reason: "dry run"}) {
		t.Fatalf("options = %+v", got)
	}
	for _, want := range []string{"human attestation, not a proof", "  differs specscore.yaml", "dry-run only"} {
		if !strings.Contains(out, want) {
			t.Errorf("text output lacks %q:\n%s", want, out)
		}
	}
	out, _, err = mergeExecuteOriginal(t, "", build, "/receipt.json", "--actor", "alex", "--reason", "signed", "--apply", "--format", "json")
	var decoded orchestrate.WorktreeMergeAttestedLandingAcknowledgement
	if err != nil || json.Unmarshal([]byte(out), &decoded) != nil || decoded.PullRequestNumber != 1070 || !got.Apply {
		t.Fatalf("json output = %q err=%v apply=%v", out, err, got.Apply)
	}
}

func TestAcknowledgeAttestedLandingCommandRefusesBeforeOrOnFailedAttestation(t *testing.T) {
	t.Parallel()
	refused := errors.New("pull request is CLOSED, not MERGED")
	never := func(context.Context, orchestrate.WorktreeMergeAttestedLandingOptions) (orchestrate.WorktreeMergeAttestedLandingAcknowledgement, error) {
		t.Error("attestation ran despite an earlier refusal")
		return orchestrate.WorktreeMergeAttestedLandingAcknowledgement{}, nil
	}
	tests := []struct {
		name      string
		build     func() *cobra.Command
		args      []string
		wantError string
	}{
		{name: "unknown format", build: attestedLandingCommand(never, nil), args: []string{"/r.json", "--format", "yaml"}, wantError: "yaml"},
		{name: "admission refused", build: attestedLandingCommand(never, errors.New("no live session")), args: []string{"/r.json"}, wantError: "no live session"},
		{name: "attestation refused", build: attestedLandingCommand(func(context.Context, orchestrate.WorktreeMergeAttestedLandingOptions) (orchestrate.WorktreeMergeAttestedLandingAcknowledgement, error) {
			return orchestrate.WorktreeMergeAttestedLandingAcknowledgement{}, refused
		}, nil), args: []string{"/r.json"}, wantError: refused.Error()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if _, _, err := mergeExecuteOriginal(t, "", tt.build, tt.args...); err == nil || !strings.Contains(err.Error(), tt.wantError) {
				t.Fatalf("error = %v, want %q", err, tt.wantError)
			}
		})
	}
}
