package hooks

import (
	"io"

	"github.com/sneat-dev/wb/internal/gobuildtags"
)

// runGoVet vets one whole module and reports whether it blocks. Every
// non-zero exit blocks, except Go's own statement that the module holds no
// package to vet: all its Go files are behind build tags, or it has none.
// Such a module is vetted with the tags its golangci-lint configuration
// declares (golangci-lint applies them itself), and skipped with a note when
// there are none or they select nothing either. A module with an ordinary Go
// file never gives that answer, so it is only ever vetted without tags.
func (r lintRunner) runGoVet(module, dir string) bool {
	where := moduleLabel(module)
	return r.checkFailed("go vet", where, func() (int, error) {
		code, empty, err := r.vet(dir, gobuildtags.Tags{})
		if !empty {
			return code, err
		}
		tags, err := gobuildtags.Declared(r.options.RepoRoot, dir)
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

// vet runs go vet over the module in dir. empty reports that Go found no
// package to vet with those tags.
func (r lintRunner) vet(dir string, tags gobuildtags.Tags) (code int, empty bool, err error) {
	var output syncBuffer
	code, err = r.options.Tools.Governed(dir, nil, prePushCheckTimeout,
		io.MultiWriter(r.options.Stdout, &output), io.MultiWriter(r.options.Stderr, &output), tags.VetCommand()...)
	return code, err == nil && code == 1 && gobuildtags.NoPackages(output.String()), err
}
