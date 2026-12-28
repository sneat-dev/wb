package cmdbranch

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/sneat-dev/wb/internal/cli/shared"
	"github.com/sneat-dev/wb/internal/savedrefs"
	"github.com/spf13/cobra"
)

func newSaved(runtime shared.Runtime, run func(context.Context, savedrefs.Options) (savedrefs.Result, error)) *cobra.Command {
	var o savedrefs.Options
	var format string
	c := &cobra.Command{Use: "saved", Short: "Review retained remote heads, archive exact saved tips or restore them", Long: `Review saved retirements against the live default branch or --target.
Dry run by default. Review the JSON manifest array before saving it separately
for --archive. Use --restore with the recovery digest, optionally --branch.
Every mutation requires the exact preview --plan and --apply. Restore never
overwrites an existing ref. Refresh WB machine snapshots before applying.`, Args: cobra.NoArgs, RunE: func(c *cobra.Command, _ []string) error {
		if err := shared.RequireOutputFormat(format, "text", "json"); err != nil {
			return err
		}
		o.Root = runtime.Flags().ProjectsRoot
		result, err := run(c.Context(), o)
		var writeErr error
		if format == "json" {
			writeErr = json.NewEncoder(c.OutOrStdout()).Encode(result)
		} else {
			_, writeErr = fmt.Fprintln(c.OutOrStdout(), result.String())
		}
		if writeErr != nil {
			return writeErr
		}
		if err != nil {
			return err
		}
		if result.Totals["blocked"] > 0 {
			return runtime.ExitError(shared.ExitFindings, "saved remote refs remain blocked")
		}
		return nil
	}}
	f := c.Flags()
	f.StringVar(&o.Repo, "repo", "", "exact source owner/repository")
	f.StringVar(&o.Archive, "archive", "", "reviewed JSON array of saved identities to preserve privately")
	f.StringVar(&o.Release, "release-handoff", "", "acknowledge an agreed receiver completion by exact handoff ID, no ref mutation")
	f.StringVar(&o.Restore, "restore", "", "verified archive recovery digest")
	f.StringVar(&o.Branch, "branch", "", "one branch to restore")
	f.StringVar(&o.Target, "target", "", "exact landing branch (default repository default branch)")
	f.StringVar(&o.Plan, "plan", "", "reviewed plan digest")
	f.BoolVar(&o.Apply, "apply", false, "apply the reviewed plan")
	f.StringVar(&format, "format", "text", "text or json")
	return c
}
