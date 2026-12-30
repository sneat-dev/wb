package quality

import (
	"context"
	"fmt"
	"slices"

	"github.com/sneat-dev/wb/internal/gobuildtags"
)

// runGoCheck runs one Go check command over a module of the repository at
// root. When the default vet finds no package because the module's Go files
// are all behind build tags, it is run again with the tags the module's
// golangci-lint configuration declares, and is reported skipped when there
// are none or they select nothing either. Any other command, a repository's
// own lint argv included, keeps its verdict.
func runGoCheck(ctx context.Context, options RunOptions, root, module string, check Check, command []string) VerificationEntry {
	name := relativePath(root, module)
	options.emptyVetIsSkipped = slices.Equal(command, gobuildtags.Tags{}.VetCommand())
	entry := runVerification(ctx, options, "go", name, check, module, command...)
	if !options.emptyVetIsSkipped || entry.Status != StatusSkipped {
		return entry
	}
	tags, err := gobuildtags.Declared(root, module)
	if err != nil {
		entry.Status, entry.Detail = StatusFailed, fmt.Sprintf("read the module's build tags: %v", err)
		return entry
	}
	if len(tags.Names) == 0 {
		entry.Detail = "no Go package without build tags; to have the module checked, list its tags under run.build-tags in its golangci-lint configuration"
		return entry
	}
	entry = runVerification(ctx, options, "go", name, check, module, tags.VetCommand()...)
	if entry.Status == StatusSkipped {
		entry.Detail = fmt.Sprintf("no Go package with %s either", tags)
	}
	return entry
}
