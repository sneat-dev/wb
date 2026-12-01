package cmdworktree

import (
	"context"
	"fmt"

	"github.com/sneat-dev/wb/internal/cli/shared"
	"github.com/sneat-dev/wb/internal/worktrees"
	"github.com/spf13/cobra"
)

// NewRestore constructs the command for restoring saved remote work.
func NewRestore(runtime shared.Runtime, restore func(context.Context, []string, worktrees.RestoreOptions) ([]worktrees.RestoreResult, error), create CreateDependencies) *cobra.Command {
	var base, model, prompt string
	command := &cobra.Command{
		Use:   "restore <task> <ref>...",
		Short: "Restore a task's worktrees from saved remote commits",
		Long: `Restore a local worktree per repository from owner/repo#PR,
owner/repo:branch, or owner/repo@tag. WB resolves every ref before creating
any checkout. Clean checkouts at the requested commit are reported as already
restored. If a repository is refused, correct the reason and rerun the command
to finish the remaining work.

New checkouts require a registered WB session, --model and
--original-prompt-file, and get a new Work Log. --base selects the recorded
lifecycle base. The restored checkout starts at the exact resolved commit.`,
		Example: `wb worktree restore fix-login acme/app:fix-login acme/lib@retired/2026-12-01-fix-login-0123456789ab \
  --model unknown --original-prompt-file /private/path/to/request`,
		Args: cobra.MinimumNArgs(2),
		RunE: func(command *cobra.Command, args []string) error {
			log, err := readCreatePrompt(command.InOrStdin(), worktrees.WorkLogOptions{
				Model: model, OriginalPrompt: prompt, RequireOriginalPrompt: true,
			})
			if err != nil {
				return err
			}
			results, err := restore(command.Context(), args[1:], worktrees.RestoreOptions{
				ProjectsRoot: runtime.Flags().ProjectsRoot, Task: args[0], Base: base,
				WorkLog: log, BeforeCreate: create.BeforeCreate,
			})
			if err != nil {
				return err
			}
			refused := false
			for _, result := range results {
				if result.Err != nil {
					refused = true
					_, _ = fmt.Fprintf(command.ErrOrStderr(), "%s: %v\n", result.Repository, result.Err)
				}
				if result.Action == "restored" {
					create.AfterCreate(command, result.Base, []worktrees.CreateResult{result.CreateResult})
				}
				if _, err := fmt.Fprintf(command.OutOrStdout(), "%s %s %.12s %s\n", result.Action, result.Repository, result.SHA, result.WorktreeDir); err != nil {
					return err
				}
			}
			if refused {
				return runtime.ExitError(shared.ExitFindings, "one or more repositories could not be restored")
			}
			return nil
		},
	}
	command.Flags().StringVar(&base, "base", "main", "Remote lifecycle base branch")
	command.Flags().StringVar(&model, "model", "", "Exact model for new Work Logs, or unknown")
	command.Flags().StringVar(&prompt, "original-prompt-file", "", "Original request file for new Work Logs, or - for stdin")
	return command
}
