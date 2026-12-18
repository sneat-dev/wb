package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/sneat-dev/wb/internal/cli/shared"
	"github.com/sneat-dev/wb/internal/landingcontext"
	"github.com/sneat-dev/wb/internal/landinglane"
	"github.com/sneat-dev/wb/internal/orchestrate"
	"github.com/sneat-dev/wb/internal/wbhome"
	"github.com/spf13/cobra"
)

func newLaneCmd(inv *invocation) *cobra.Command {
	command := newLaneCommand(inv, landingcontext.ResolveOwner, wbhome.Root, landinglane.ReleaseIdle)
	command.AddCommand(newLaneCutCommand(inv, orchestrate.CutLane))
	return command
}

const laneCutLong = `Cut lane/<task>/<n> from this worktree's work branch.

The work branch is pushed as often as you like and is never reviewed, merged
or rewritten. A cut makes one commit whose parent is origin/<integration> and
whose tree is "git merge-tree --write-tree origin/<integration> <work-head>":
the work branch merged onto the integration branch. The work head of the
newest earlier cut merged into origin/<integration> or origin's default
branch is the merge base, so a review fix or a revert cuts cleanly, unless
the work branch has since merged integration history that cut does not hold;
unmerged cuts are skipped.
The subject is the work branch's first commit subject and the body names the
work head. WB pushes the lane without force under the task's lock, then
records {lane, lane_sha, work_head} in the task's Work Log. A cut never
deletes a lane: n is one more than the highest lane on origin or in the Work
Log. Review the lane SHA, then merge it with "wb integration merge".

It refuses a dirty tree, a head not pushed to origin, a conflict with the
integration branch (the files are listed), an empty delta and a task another
WB operation holds, creating no ref.

Exit codes: 0 cut, 1 a finding (nothing cut), 2 usage.`

func newLaneCutCommand(inv *invocation, cut func(context.Context, orchestrate.LaneCutOptions) (orchestrate.LaneCutResult, error)) *cobra.Command {
	var integration, worktree, format string
	var jsonOut bool
	command := &cobra.Command{
		Use: "cut --integration <branch>", Short: "Cut a one-commit lane branch from this worktree's work branch", Long: laneCutLong,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if jsonOut {
				format = "json"
			}
			if err := shared.RequireOutputFormat(format, "text", "json"); err != nil {
				return err
			}
			if strings.TrimSpace(integration) == "" {
				return usageError("lane cut requires --integration <branch>")
			}
			if strings.TrimSpace(worktree) == "" {
				worktree, _ = os.Getwd()
			}
			result, err := cut(cmd.Context(), orchestrate.LaneCutOptions{ProjectsRoot: inv.projectsRoot, Worktree: worktree, Integration: integration})
			if err != nil {
				return err
			}
			if format == "json" {
				raw, _ := orchestrate.MarshalLaneCutResult(result) // a plain struct always marshals
				_, err = fmt.Fprintln(cmd.OutOrStdout(), string(raw))
			} else {
				_, err = fmt.Fprint(cmd.OutOrStdout(), orchestrate.LaneCutText(result))
			}
			if err != nil {
				return err
			}
			if code := result.ExitCode(); code != 0 {
				return &exitError{code: code, message: result.Finding + ": " + result.Reason}
			}
			return nil
		},
	}
	command.Flags().StringVar(&integration, "integration", "", "integration branch the lane is cut against (required)")
	command.Flags().StringVar(&worktree, "worktree", "", "WB worktree to cut from (default: the current directory)")
	command.Flags().StringVar(&format, "format", "text", "stdout format: text or json")
	command.Flags().BoolVar(&jsonOut, "json", false, "shortcut for --format=json")
	return command
}

func newLaneCommand(inv *invocation, resolve func(string, string, int) landinglane.Owner, root func(string) (string, error), releaseIdle func(string, string, string, string) (bool, error)) *cobra.Command {
	command := &cobra.Command{Use: "lane", Short: "Cut lane branches and manage landing lane ownership"}
	var target string
	release := &cobra.Command{
		Use: "release <owner/repository>", Short: "Release your idle landing lane claim",
		Long: "Release your registered session's idle landing lane claim after its WB command exits. Refuses another owner's claim or a running operation; an absent lane succeeds. Does not alter branches, worktrees or pull requests.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			repository := strings.TrimSpace(args[0])
			if len(strings.Split(repository, "/")) != 2 || strings.HasPrefix(repository, "/") || strings.HasSuffix(repository, "/") || strings.TrimSpace(target) == "" {
				return usageError("lane release requires owner/repository and a nonempty --target")
			}
			owner := resolve(inv.projectsRoot, "wb lane release", os.Getpid())
			home, err := root(inv.projectsRoot)
			if err != nil {
				return err
			}
			released, err := releaseIdle(home, repository, target, owner.WBSessionID)
			if err != nil {
				return err
			}
			status := "already absent"
			if released {
				status = "released"
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "landing lane %s %s: %s\n", repository, target, status)
			return err
		},
	}
	release.Flags().StringVar(&target, "target", "main", "Target branch whose landing claim to release")
	command.AddCommand(release)
	return command
}
