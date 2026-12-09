package cmdgit

import (
	"fmt"
	"io"
	"strings"

	"github.com/sneat-dev/wb/internal/cli/cmdcatalog"
	"github.com/sneat-dev/wb/internal/cli/shared"
	"github.com/sneat-dev/wb/internal/gitwrite"
	"github.com/spf13/cobra"
)

func newCommitCmd(runtime shared.Runtime, deps Dependencies) *cobra.Command {
	var (
		message        string
		amend          bool
		all            bool
		noVerify       bool
		allowCanonical bool
		reason         string
		jsonOut        bool
	)
	cmd := &cobra.Command{
		Use:   "commit [path]",
		Short: "Commit changes with canonical guards, author identity, trailers, and CPU-admitted hooks",
		Long: `Create a Git commit through WB's governed write boundary.

Guards and governance:
  - Refuses committing inside a canonical clone or directly on the default branch
    unless --allow-canonical is passed together with a recorded --reason.
  - Applies configured org/repo commit author (user.name / user.email) from
    ~/.config/wb/wb.yaml without mutating .git/config.
  - Attaches WB effort, session, and umbrella provenance trailers when enabled.
  - Runs pre-commit hooks through WB's CPU admission queue and records
    privacy-safe timing and pass/fail receipts in runlog and Cockpit telemetry.
  - Refuses --no-verify unless repository/user policy explicitly allows it AND
    --reason is supplied for audit logging.`,
		Example: strings.Join([]string{
			`wb git commit -m "fix: handle nil response"`,
			`wb git commit --all -m "fix: update error mapping" --format json`,
			`wb git commit --amend --quiet`,
		}, "\n"),
		Args: cobra.MaximumNArgs(1),
		RunE: func(command *cobra.Command, args []string) error {
			workDir := ""
			if len(args) == 1 {
				workDir = args[0]
			}
			flags := runtime.Flags()
			res, err := deps.Commit(command.Context(), gitwrite.CommitRequest{
				WorkDir:        workDir,
				ProjectsRoot:   flags.ProjectsRoot,
				Message:        message,
				Amend:          amend,
				All:            all,
				NoVerify:       noVerify,
				AllowCanonical: allowCanonical,
				Reason:         reason,
			})
			if jsonOut {
				if encErr := writeJSON(command.OutOrStdout(), res); encErr != nil {
					return encErr
				}
				if err != nil {
					return mapWriteError(runtime, err)
				}
				return nil
			}
			if err != nil {
				return mapWriteError(runtime, err)
			}
			return renderCommitText(command.OutOrStdout(), res, flags.Quiet)
		},
	}
	cmd.Flags().StringVarP(&message, "message", "m", "", "commit message")
	cmd.Flags().BoolVar(&amend, "amend", false, "amend the tip commit on the current branch")
	cmd.Flags().BoolVarP(&all, "all", "a", false, "automatically stage modified and deleted tracked files")
	cmd.Flags().BoolVar(&noVerify, "no-verify", false, "bypass pre-commit hooks (refused unless policy allows and --reason is supplied)")
	cmd.Flags().BoolVar(&allowCanonical, "allow-canonical", false, "override canonical-clone and default-branch commit guard (requires --reason)")
	cmd.Flags().StringVar(&reason, "reason", "", "recorded audit reason for --allow-canonical or --no-verify")
	shared.AddJSONFormatFlags(cmd, &jsonOut)
	cmdcatalog.SetDiscoveryTerms(cmd, "git commit amend author identity trailers pre-commit hooks")
	return cmd
}

func renderCommitText(out io.Writer, res gitwrite.CommitResult, quiet bool) error {
	if quiet {
		_, err := fmt.Fprintf(out, "committed %s on %s\n", shortSHA(res.CommitSHA), res.Branch)
		return err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "committed %s on %s (%s)\n", shortSHA(res.CommitSHA), res.Branch, res.Worktree)
	if res.Author.Name != "" || res.Author.Email != "" {
		fmt.Fprintf(&b, "  author: %s <%s>\n", res.Author.Name, res.Author.Email)
	}
	if res.HookRan {
		fmt.Fprintf(&b, "  pre-commit hook: passed (%s)\n", formatDurationMS(res.HookDurationMS))
	} else if res.NoVerify {
		b.WriteString("  pre-commit hook: bypassed (audited)\n")
	}
	if len(res.Trailers) > 0 {
		fmt.Fprintf(&b, "  trailers: %s\n", strings.Join(res.Trailers, ", "))
	}
	_, err := io.WriteString(out, b.String())
	return err
}
