package cmdfleet

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/cli/shared"
	"github.com/sneat-dev/wb/internal/fleetinspect"
	"github.com/sneat-dev/wb/internal/prinventory"
)

// `wb fleet prs` rejected a wrong --format only after the whole GitHub
// inventory.
func TestAnUnknownFormatIsRejectedBeforeAnyWork(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{nil, {"overview"}, {"stats"}, {"prs"}} {
		t.Run("fleet "+strings.Join(args, " "), func(t *testing.T) {
			t.Parallel()
			deps := fakeDependencies()
			deps.Overview = func(context.Context, fleetinspect.Request) (fleetinspect.OverviewReport, error) {
				t.Error("the fleet was inspected")
				return fleetinspect.OverviewReport{}, nil
			}
			deps.Stats = func(context.Context, fleetinspect.Request) (fleetinspect.StatsReport, error) {
				t.Error("the fleet was counted")
				return fleetinspect.StatsReport{}, nil
			}
			deps.InventoryOwners = func([]string) ([]prinventory.Owner, []prinventory.Diagnostic) {
				t.Error("the owners were read")
				return nil, nil
			}
			out, _, err := execute(t, New(testRuntime(&shared.Flags{}), deps), append(args, "--format", "toml")...)
			var usage *shared.UsageError
			if out != "" || !errors.As(err, &usage) || !strings.Contains(err.Error(), `unknown --format "toml"`) {
				t.Fatalf("stdout %q, err %v; want a usage error", out, err)
			}
		})
	}
}
