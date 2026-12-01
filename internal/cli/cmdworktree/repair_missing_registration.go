package cmdworktree

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/sneat-dev/wb/internal/cli/shared"
	"github.com/sneat-dev/wb/internal/worktrees"
	"github.com/spf13/cobra"
)

// NewRepairMissingRegistration constructs a single-registration recovery verb.
func NewRepairMissingRegistration(runtime shared.Runtime, operation func(context.Context, worktrees.RepairMissingRegistrationOptions) (worktrees.MissingRegistrationRepair, error), admit func(*cobra.Command, bool) (func(), error)) *cobra.Command {
	var apply bool
	var format string
	command := &cobra.Command{
		Use:   "repair-missing-registration <repository-path> <registered-path>",
		Short: "Quarantine one absent, contained detached Git worktree registration",
		Long: `Repair exactly one missing Git worktree registration. Both arguments must
be exact absolute paths without aliases. Dry run is the default; --apply privately
preserves the complete admin metadata before moving only that registration out
of Git's worktrees namespace. No physical checkout, branch, ref or Work Log is
removed. Historical working and untracked bytes remain unknown.

Fresh origin/main must raw-contain the detached HEAD and every retained
ORIG_HEAD/reflog commit, ignoring replacements and grafts. The cached index must
equal the raw HEAD tree, and identity, lock, active-claim and known-metadata checks
must pass. Malformed exact-path active claims refuse before task filtering.
Any unavailable, changed, dirty, in-use, unmerged or unfamiliar evidence refuses
repair. This never prunes other missing registrations or bypasses source inventory.
Applying uses ordinary mutation admission (--mode agent or --mode manual).`,
		Args: cobra.ExactArgs(2),
		RunE: func(command *cobra.Command, args []string) error {
			if err := shared.RequireOutputFormat(format, "text", "json"); err != nil {
				return err
			}
			release, err := admit(command, apply)
			if err != nil {
				return err
			}
			defer release()
			result, err := operation(command.Context(), worktrees.RepairMissingRegistrationOptions{ProjectsRoot: runtime.Flags().ProjectsRoot, Repository: args[0], Worktree: args[1], Apply: apply})
			if err != nil {
				return err
			}
			if format == "json" {
				return json.NewEncoder(command.OutOrStdout()).Encode(result)
			}
			_, err = fmt.Fprintf(command.OutOrStdout(), "%s: contained detached HEAD %s; applied=%t\n", result.Worktree, result.Head, result.Applied)
			if err == nil && result.Archive != "" {
				_, err = fmt.Fprintf(command.OutOrStdout(), "Recovery metadata: %s\n", result.Archive)
			}
			return err
		},
	}
	command.Flags().BoolVar(&apply, "apply", false, "quarantine only the selected absent registration after immediate proof revalidation")
	command.Flags().StringVar(&format, "format", "text", "output format: text, json")
	return command
}
