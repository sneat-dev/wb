package cmdgit

import (
	"fmt"
	"io"
	"strings"

	"github.com/sneat-dev/wb/internal/cli/cmdcatalog"
	cliprogress "github.com/sneat-dev/wb/internal/cli/progress"
	"github.com/sneat-dev/wb/internal/cli/shared"
	"github.com/sneat-dev/wb/internal/console"
	"github.com/sneat-dev/wb/internal/githubchecks"
	"github.com/sneat-dev/wb/internal/gitwrite"
	"github.com/spf13/cobra"
)

func newPushCmd(runtime shared.Runtime, deps Dependencies) *cobra.Command {
	var (
		wait           bool
		forceWithLease bool
		reason         string
		skipPreflight  bool
		remote         string
		jsonOut        bool
	)
	cmd := &cobra.Command{
		Use:   "push [path]",
		Short: "Push a worktree branch with safety guards, CI-parity preflight, receipt sync, and optional CI wait",
		Long: `Push the current worktree branch through WB's governed write boundary.

Safety defaults and governance:
  - Refuses pushing directly to protected/default branches (main, master, or the
    repository's default branch).
  - Never allows bare --force; use --force-with-lease (and supply --reason on
    shared or wb/integration/... branches).
  - Automatically sets upstream (-u) on the first push of a worktree branch.
  - Refuses pushing from a worktree carrying a live local link.
  - Checks landing-lane ownership and active merge-lane claims so concurrent
    agents cannot clobber the same remote branch.
  - Atomically updates the corresponding merge receipt's published_candidate_sha
    when pushing a WB-managed integration branch (wb/integration/...), or refuses
    cleanly if the remote head drifted out of sync.
  - Runs fast-fail CI-parity preflight checks (e.g., Go go.sum readonly check and
    disallowed local replace directives) unless --skip-preflight is recorded.
  - Runs pre-push hooks through WB's CPU admission queue.
  - With --wait, chains directly into exact-head CI waiting (wb ci wait) with PR
    corroboration so agents never drop down to gh run watch.`,
		Example: strings.Join([]string{
			`wb git push`,
			`wb git push --wait --format json`,
			`wb git push --force-with-lease --reason "rebased onto latest main" --quiet`,
		}, "\n"),
		Args: cobra.MaximumNArgs(1),
		RunE: func(command *cobra.Command, args []string) error {
			workDir := ""
			if len(args) == 1 {
				workDir = args[0]
			}
			flags := runtime.Flags()
			var progressFn func(githubchecks.PullRequestWaitProgress)
			if wait && !jsonOut && !flags.Quiet {
				interactive := console.Interactive(command.ErrOrStderr(), flags.NonInteractive)
				progress := cliprogress.NewChecks(cliprogress.Output(command.ErrOrStderr(), interactive), true)
				progressFn = progress.Report
			}
			res, err := deps.Push(command.Context(), gitwrite.PushRequest{
				WorkDir:        workDir,
				ProjectsRoot:   flags.ProjectsRoot,
				Remote:         remote,
				ForceWithLease: forceWithLease,
				Reason:         reason,
				SkipPreflight:  skipPreflight,
				Wait:           wait,
				Progress:       progressFn,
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
			return renderPushText(command.OutOrStdout(), res, flags.Quiet)
		},
	}
	cmd.Flags().BoolVar(&wait, "wait", false, "chain directly into exact-head CI wait (wb ci wait) after pushing")
	cmd.Flags().BoolVar(&forceWithLease, "force-with-lease", false, "safe compare-and-swap force push (requires --reason on shared/integration branches)")
	cmd.Flags().StringVar(&reason, "reason", "", "recorded audit reason (required for --force-with-lease on shared/integration branches)")
	cmd.Flags().BoolVar(&skipPreflight, "skip-preflight", false, "skip local CI-parity preflight checks (recorded in telemetry receipt)")
	cmd.Flags().StringVar(&remote, "remote", "origin", "Git remote name to push to")
	shared.AddJSONFormatFlags(cmd, &jsonOut)
	cmdcatalog.SetDiscoveryTerms(cmd, "git push wait ci preflight integration receipt force-with-lease upstream")
	return cmd
}

func renderPushText(out io.Writer, res gitwrite.PushResult, quiet bool) error {
	if quiet {
		if res.CIWait != nil {
			_, err := fmt.Fprintf(out, "pushed %s to %s/%s (ci: %s)\n", shortSHA(res.CommitSHA), res.Remote, res.Branch, res.CIWait.Status)
			return err
		}
		_, err := fmt.Fprintf(out, "pushed %s to %s/%s\n", shortSHA(res.CommitSHA), res.Remote, res.Branch)
		return err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "pushed %s to %s/%s", shortSHA(res.CommitSHA), res.Remote, res.Branch)
	if res.SetUpstream {
		b.WriteString(" (upstream set)")
	}
	b.WriteByte('\n')
	if res.PreflightSkipped {
		b.WriteString("  preflight: skipped (recorded)\n")
	} else if len(res.PreflightChecks) > 0 {
		fmt.Fprintf(&b, "  preflight: %d check(s) passed (%s)\n", len(res.PreflightChecks), formatDurationMS(res.PreflightDurationMS))
	}
	if res.HookRan {
		fmt.Fprintf(&b, "  pre-push hook: passed (%s)\n", formatDurationMS(res.HookDurationMS))
	}
	if res.MergeReceiptUpdated {
		fmt.Fprintf(&b, "  merge receipt synced: %s (%s)\n", res.MergeReceiptID, res.MergeReceiptPath)
	}
	if res.CIWait != nil {
		fmt.Fprintf(&b, "  ci wait: %s (%s)\n", res.CIWait.Status, formatDurationMS(res.CIWait.DurationMS))
	}
	_, err := io.WriteString(out, b.String())
	return err
}
