package layout

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/sneat-dev/wb/internal/console"
	"github.com/sneat-dev/wb/internal/runner"
	"github.com/sneat-dev/wb/internal/runner/runnertest"
)

// The origin remote is read with the console environment and git's standard
// error discarded, and its trimmed output parsed into an address.
func TestOriginAddressReadsTheOriginThroughTheRunner(t *testing.T) {
	t.Parallel()
	argv := []string{"git", "-C", "/repo", "remote", "get-url", "origin"}
	found := runnertest.New(t).ExpectArgv(argv, runner.Result{Stdout: "git@github.com:acme/app.git\n"}, nil)
	address, err := originAddressWith(context.Background(), found, "/repo")
	if err != nil || address.Host != "github.com" || address.Org != "acme" || address.Repo != "app" {
		t.Fatalf("address = %+v, err %v", address, err)
	}
	if opts := found.Calls()[0].Opts; !opts.DiscardStderr || !reflect.DeepEqual(opts.Env, console.Env()) || len(opts.Stdin) != 0 {
		t.Fatalf("options = %+v", opts)
	}
	failing := errors.New("exit status 2")
	missing := runnertest.New(t).ExpectArgv(argv, runner.Result{ExitCode: 2}, failing)
	if _, err := originAddressWith(context.Background(), missing, "/repo"); !errors.Is(err, failing) {
		t.Fatalf("err = %v", err)
	}
}
