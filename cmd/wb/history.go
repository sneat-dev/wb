package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/sneat-dev/wb/internal/cli/shared"
	"github.com/sneat-dev/wb/internal/orchestrate"
	"github.com/spf13/cobra"
)

func newHistoryCmd() *cobra.Command {
	command := &cobra.Command{Use: "history", Short: "Trace main's history back to lanes and reviews"}
	command.AddCommand(newHistoryLineCommand(orchestrate.HistoryLine))
	return command
}

const historyLineLong = `Name the lane, task and review that last changed one line.

WB blames <path>:<line> at origin/<ref> (default: origin's default branch, as
"git ls-remote --symref origin HEAD" names it), then finds the lane merge commit whose Wb-Lane trailer names the
blamed commit or a commit containing it, and prints the lane branch, its task,
the lane commit, the merge commit, the review URL and the reviewer. The path
is relative to the repository root; run it from any checkout of the
repository, or name one with --worktree.

Exit codes: 0 a lane was found, 1 a finding (history-line-no-lane: no recorded
lane merge brought the line in; history-line-invalid), 2 usage.`

func newHistoryLineCommand(trace func(context.Context, orchestrate.HistoryLineOptions) (orchestrate.HistoryLineResult, error)) *cobra.Command {
	var ref, worktree, format string
	var jsonOut bool
	command := &cobra.Command{
		Use: "line <path>:<line>", Short: "Name the lane, task and review that last changed a line on main", Long: historyLineLong,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if jsonOut {
				format = "json"
			}
			if err := shared.RequireOutputFormat(format, "text", "json"); err != nil {
				return err
			}
			if strings.TrimSpace(worktree) == "" {
				worktree, _ = os.Getwd()
			}
			result, err := trace(cmd.Context(), orchestrate.HistoryLineOptions{Location: args[0], Ref: ref, Worktree: worktree})
			if err != nil {
				return err
			}
			if format == "json" {
				raw, _ := orchestrate.MarshalHistoryLineResult(result) // a plain struct always marshals
				_, err = fmt.Fprintln(cmd.OutOrStdout(), string(raw))
			} else {
				_, err = fmt.Fprint(cmd.OutOrStdout(), orchestrate.HistoryLineText(result))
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
	command.Flags().StringVar(&ref, "ref", "", "target branch to blame on origin (default: origin's default branch)")
	command.Flags().StringVar(&worktree, "worktree", "", "checkout of the repository (default: the current directory)")
	command.Flags().StringVar(&format, "format", "text", "stdout format: text or json")
	command.Flags().BoolVar(&jsonOut, "json", false, "shortcut for --format=json")
	return command
}
