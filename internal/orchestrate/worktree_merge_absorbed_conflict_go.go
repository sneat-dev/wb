package orchestrate

import (
	"context"
	"errors"
	"fmt"

	"github.com/sneat-dev/wb/internal/mergeack"
)

// proveGoDependencyUpgradePair observes both root files at both revisions before
// delegating the content proof. It accepts neither a lone module file nor a
// successful observation of only part of the pair.
func proveGoDependencyUpgradePair(ctx context.Context, gitRoot, sourceSHA, targetSHA string) (int, error) {
	var contents [4]string
	for i, read := range []struct{ revision, path string }{{sourceSHA, "go.mod"}, {targetSHA, "go.mod"}, {sourceSHA, "go.sum"}, {targetSHA, "go.sum"}} {
		object, present, err := gitBlobAtPath(ctx, defaultRunner, gitRoot, read.revision, read.path)
		if err == nil && !present {
			err = errors.New("absent")
		}
		if err == nil {
			contents[i], _, err = runCommand(ctx, defaultRunner, 0, 0, gitRoot, "git", "cat-file", "blob", object)
		}
		if err != nil {
			return 0, fmt.Errorf("go dependency upgrade proof requires go.mod and go.sum at both revisions: %s at %s: %w", read.path, read.revision, err)
		}
	}
	return mergeack.ProveGoDependencyUpgrade(contents[0], contents[1], contents[2], contents[3])
}
