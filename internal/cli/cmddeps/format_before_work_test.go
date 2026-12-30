package cmddeps

import (
	"errors"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/cli/shared"
	"github.com/spf13/cobra"
)

// A wrong --format was found only when the report was written: after the push
// of `wb deps set --push` and the merges of `wb deps bump --merge`. The
// commands get no operations here, so any work before the check panics.
func TestAnUnknownFormatIsRejectedBeforeAnyWork(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		build func(shared.Runtime, Dependencies) *cobra.Command
		args  []string
	}{
		"set":   {newSet, []string{"go", "example.com/lib@v1.0.0", "--push"}},
		"bump":  {newBump, []string{"go", "--fleet", "--merge"}},
		"drift": {newDrift, nil},
		"graph": {newGraph, nil},
		"peers": {newPeers, []string{"@acme/lib"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			command := test.build(testRuntime(), Dependencies{})
			command.SilenceUsage, command.SilenceErrors = true, true
			command.SetArgs(append(test.args, "--format", "toml"))
			err := command.Execute()
			var usage *shared.UsageError
			if !errors.As(err, &usage) || !strings.Contains(err.Error(), `unknown --format "toml"`) {
				t.Fatalf("err = %v, want a usage error", err)
			}
		})
	}
}
