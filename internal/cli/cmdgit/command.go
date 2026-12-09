package cmdgit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/sneat-dev/wb/internal/cli/cmdcatalog"
	"github.com/sneat-dev/wb/internal/cli/shared"
	"github.com/sneat-dev/wb/internal/gitwrite"
	"github.com/spf13/cobra"
)

// Dependencies supplies the domain commit/push operations to the CLI layer.
type Dependencies struct {
	Commit func(context.Context, gitwrite.CommitRequest) (gitwrite.CommitResult, error)
	Push   func(context.Context, gitwrite.PushRequest) (gitwrite.PushResult, error)
}

// New builds the `wb git` command family exposing only narrow, governed
// write-boundary verbs (`commit` and `push`). Read-only Git inspection commands
// (`status`, `diff`, `log`, `show`) are intentionally not wrapped.
func New(runtime shared.Runtime, deps Dependencies) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "git",
		Short: "Governed write-boundary Git commands (commit and push)",
		Long: `Governed write-boundary Git commands for the iterative fix loop.

WB wraps only the write boundaries — ` + "`wb git commit`" + ` and ` + "`wb git push`" + ` — so
canonical clones stay protected, org/repo author identity and WB provenance
trailers are applied consistently, hooks run through WB's CPU admission queue,
CI-breaking drift is caught locally, merge receipts stay synchronized on
wb/integration/... branches, and privacy-safe telemetry feeds wb run --history
and Cockpit.

Read-only Git commands (git status, git diff, git log, git show) are
intentionally NOT wrapped: run raw git directly for inspection.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return cmd.Help()
		},
	}
	cmdcatalog.SetDiscoveryTerms(cmd, "git commit push write-boundary iterative fix-loop preflight")
	cmd.AddCommand(
		newCommitCmd(runtime, deps),
		newPushCmd(runtime, deps),
	)
	return cmd
}

func writeJSON(out io.Writer, v any) error {
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func mapWriteError(runtime shared.Runtime, err error) error {
	var refusal *gitwrite.RefusalError
	if errors.As(err, &refusal) {
		if refusal.Usage {
			return runtime.ExitError(shared.ExitUsage, refusal.Error())
		}
		return runtime.ExitError(shared.ExitFindings, refusal.Error())
	}
	return err
}

func shortSHA(sha string) string {
	sha = strings.TrimSpace(sha)
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

func formatDurationMS(ms int64) string {
	return fmt.Sprintf("%dms", ms)
}
