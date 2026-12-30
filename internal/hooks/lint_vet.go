package hooks

import (
	"strings"

	"github.com/sneat-dev/wb/internal/gobuildtags"
)

// runGoVet vets one whole module and reports whether it blocks. Every
// non-zero exit blocks, except in a module Go finds no package in: all its Go
// files are behind build tags, or it has none. Such a module is vetted with
// the tags its golangci-lint configuration declares (golangci-lint applies
// them itself), and skipped with a note when there are none or they select
// nothing either. A module with an ordinary Go file always has a package, so
// it is only ever vetted without tags.
func (r lintRunner) runGoVet(module, dir string) bool {
	where := moduleLabel(module)
	return r.checkFailed("go vet", where, func() (int, error) {
		code, empty, err := r.vet(dir, gobuildtags.Tags{})
		if !empty {
			return code, err
		}
		tags, err := gobuildtags.Declared(r.options.RepoRoot, dir, func(source string) bool {
			return r.options.Tools.Status(r.options.RepoRoot, "git", "check-ignore", "-q", "--", source) == nil
		})
		if err != nil {
			r.say("WB hook: could not read the build tags of %s: %v", where, err)
			return code, nil
		}
		if len(tags.Names) == 0 {
			r.say("WB hook: go vet found no Go package in %s without build tags; skipped. To have it checked, list its tags under run.build-tags in its golangci-lint configuration.", where)
			return 0, nil
		}
		r.say("WB hook: go vet found no Go package in %s without build tags; vetting it with %s.", where, tags)
		code, empty, err = r.vet(dir, tags)
		if empty {
			r.say("WB hook: go vet found no Go package in %s with %s either; skipped.", where, tags)
			return 0, nil
		}
		return code, err
	})
}

// vet runs go vet over the module in dir. empty reports that it exited 1, as
// it does when there is nothing to vet, and that Go lists no package there
// with those tags; a module Go cannot list is not empty.
func (r lintRunner) vet(dir string, tags gobuildtags.Tags) (code int, empty bool, err error) {
	code, err = r.governed(dir, nil, prePushCheckTimeout, tags.VetCommand()...)
	if err != nil || code != 1 {
		return code, false, err
	}
	packages, listErr := r.options.Tools.Capture(dir, nil, "go", tags.ListArgs()...)
	return code, listErr == nil && strings.TrimSpace(packages) == "", nil
}
