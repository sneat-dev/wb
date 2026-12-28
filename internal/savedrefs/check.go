package savedrefs

import (
	"context"
	"fmt"
	"github.com/sneat-dev/wb/internal/wbhome"
	"os"
	"strings"
)

// Check runs at close and after an integration push. Only that exact published
// integration head or the named closing task can authorize landed cleanup.
// Archive and restore are always separate operator-reviewed actions.
func Check(ctx context.Context, root, repo, task, target, head string, apply bool) (string, bool) {
	home, err := wbhome.Root(root)
	if err != nil {
		return err.Error(), true
	}
	rows, err := list(home, repo, task, os.ReadDir)
	if err != nil {
		return err.Error(), true
	}
	seen := map[string]bool{}
	var summary strings.Builder
	blocked := false
	for _, row := range rows {
		if seen[row.Repository] || target != "" && row.Base != target {
			continue
		}
		seen[row.Repository] = true
		result, err := Run(ctx, Options{Root: root, Repo: row.Repository, task: task, Target: target, expected: head, auto: apply && (task != "" || head != "")})
		fmt.Fprintf(&summary, "\nwb branch saved --repo %s\n%s", row.Repository, result.String())
		if err != nil {
			fmt.Fprintf(&summary, "\n%v", err)
		}
		blocked = blocked || err != nil || result.Totals["blocked"] > 0 || result.Totals["retire"] > 0
	}
	return summary.String(), blocked
}
