package main

import (
	"path/filepath"
	"testing"

	"github.com/spf13/cobra"
)

//nolint:paralleltest // Mutation admission temporarily updates invocation identity.
func TestWorktreeRepairMissingRegistrationUsesOrdinaryAdmissionBeforeNativeRefusal(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "absent-repository")
	path := filepath.Join(root, "absent-checkout")
	for _, args := range [][]string{{repo, path}, {repo, path, "--apply", "--mode", "manual", "--initiator", "fixture-operator"}} {
		//nolint:paralleltest // Both cases exercise process-wide mutation admission identity.
		t.Run(args[len(args)-1], func(t *testing.T) {
			stdout, _, err := cwCovExec(t, root, func() *cobra.Command { return newWorktreeRepairMissingRegistrationCmd(&invocation{projectsRoot: root}) }, args...)
			if err == nil || stdout != "" {
				t.Fatalf("missing repository must refuse without output: %q %v", stdout, err)
			}
		})
	}
}
