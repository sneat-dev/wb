package cmdlayout

import (
	"errors"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/cli/shared"
	"github.com/spf13/cobra"
)

// `wb layout clean --apply` removed clones before it rejected a wrong
// --format. The commands get no operations here, so any work before the check
// panics.
func TestAnUnknownFormatIsRejectedBeforeAnyWork(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		build func(shared.Runtime, Dependencies) *cobra.Command
		args  []string
	}{
		"audit": {newAuditCmd, []string{"--format", "toml"}},
		"clean": {newCleanCmd, []string{"--apply", "--format", "toml"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			command := test.build(testRuntime(func() string { return "fixture" }), Dependencies{})
			command.SilenceUsage, command.SilenceErrors = true, true
			command.SetArgs(test.args)
			err := command.Execute()
			var usage *shared.UsageError
			if !errors.As(err, &usage) || !strings.Contains(err.Error(), `unknown --format "toml"`) {
				t.Fatalf("err = %v, want a usage error", err)
			}
		})
	}
}
