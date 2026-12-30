package quality

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/sneat-dev/wb/internal/gobuildtags"
)

// moduleVet is the outcome of WB's default vet over one module.
type moduleVet struct {
	command  []string // the vet that decided
	output   string
	attempts int
	err      error
	skipped  string // why there was nothing to vet; err is then nil
}

// isDefaultVet reports whether command is the vet WB itself composes. Any
// other command, a repository's own go_lint argv included, keeps its verdict.
func isDefaultVet(language string, command []string) bool {
	return language == "go" && slices.Equal(command, gobuildtags.Tags{}.VetCommand())
}

// runModuleVet vets the module in dir. When Go finds no package there because
// the module's Go files are all behind build tags, it vets again with the
// tags the module's golangci-lint configuration declares, and skips the
// module when there are none or they select nothing either.
func runModuleVet(ctx context.Context, options RunOptions, dir string) moduleVet {
	vet, empty := vetWithTags(ctx, options, dir, gobuildtags.Tags{})
	if !empty {
		return vet
	}
	tags, err := gobuildtags.Declared(options.repositoryRoot, dir, func(source string) bool {
		once := options
		once.Retry = 0 // exit 1 is the usual answer: not ignored
		_, _, err := runWithOptions(ctx, once, options.repositoryRoot, "git", "check-ignore", "-q", "--", source)
		return err == nil
	})
	if err != nil {
		vet.err = fmt.Errorf("read the module's build tags: %w", err)
		return vet
	}
	if len(tags.Names) == 0 {
		vet.err, vet.skipped = nil, "no Go package without build tags; to have the module checked, list its tags under run.build-tags in its golangci-lint configuration"
		return vet
	}
	if vet, empty = vetWithTags(ctx, options, dir, tags); empty {
		vet.err, vet.skipped = nil, fmt.Sprintf("no Go package with %s either", tags)
	}
	return vet
}

// vetWithTags runs go vet once. empty reports that it exited 1, as it does
// when there is nothing to vet, and that Go selects no package with those tags.
func vetWithTags(ctx context.Context, options RunOptions, dir string, tags gobuildtags.Tags) (vet moduleVet, empty bool) {
	vet.command = tags.VetCommand()
	vet.output, vet.attempts, vet.err = runWithOptions(ctx, options, dir, vet.command[0], vet.command[1:]...)
	if vet.err == nil || vet.err.Error() != "exit status 1" {
		return vet, false
	}
	return vet, selectsNoPackage(ctx, options, dir, tags)
}

// selectsNoPackage reports whether Go lists the module in dir and names no
// package with those tags. A module it cannot list in time is not empty.
func selectsNoPackage(ctx context.Context, options RunOptions, dir string, tags gobuildtags.Tags) bool {
	packages, _, err := runCommandAttempts(ctx, options.Timeout, 0, func(attemptCtx context.Context) (string, error) {
		return runStdoutWithEnv(attemptCtx, options.Env, dir, "go", tags.ListArgs()...)
	})
	return err == nil && strings.TrimSpace(packages) == ""
}
