package depsrun

import (
	"errors"
	"testing"

	"github.com/sneat-dev/wb/internal/runner"
	"github.com/sneat-dev/wb/internal/runner/runnertest"
)

// The origin remote is read with git's standard error discarded and its
// output trimmed into a GitHub slug; a failed read falls back to the path.
func TestRepositoryIdentityReadsTheOriginThroughTheRunner(t *testing.T) {
	t.Parallel()
	argv := []string{"git", "-C", "/root/acme/app", "remote", "get-url", "origin"}
	found := runnertest.New(t).ExpectArgv(argv, runner.Result{Stdout: "https://github.com/acme/app.git\n"}, nil)
	if slug, remote, err := repositoryIdentityWith(found, "/root/acme/app", "/root"); err != nil || slug != "acme/app" || remote != "https://github.com/acme/app.git" {
		t.Fatalf("identity = %q %q %v", slug, remote, err)
	}
	if opts := found.Calls()[0].Opts; !opts.DiscardStderr || opts.Env != nil || len(opts.Stdin) != 0 {
		t.Fatalf("options = %+v", opts)
	}
	missing := runnertest.New(t).ExpectArgv(argv, runner.Result{ExitCode: 2}, errors.New("exit status 2"))
	if slug, remote, err := repositoryIdentityWith(missing, "/root/acme/app", "/root"); err != nil || slug != "acme/app" || remote != "" {
		t.Fatalf("identity without an origin = %q %q %v", slug, remote, err)
	}
}
