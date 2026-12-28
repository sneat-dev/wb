//go:build e2e

package savedrefs

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/remotestate"
	"github.com/sneat-dev/wb/internal/testenv"
	"github.com/sneat-dev/wb/internal/worktrees"
)

// Give the default observer a private gh on PATH without changing the parent
// test process. No injected observer, no API access and no mutation.
func TestE2ELivePRRecheck(t *testing.T) {
	t.Parallel()
	dir := os.Getenv("WB_TEST_SAVED_OBSERVER_ROOT")
	if dir == "" {
		dir = t.TempDir()
		body := `#!/bin/sh
set -eu
case "$4" in
 repos/acme/app) echo '{"full_name":"acme/app","default_branch":"main","fork":false}' ;;
 */branches*) echo '[[{"name":"main","protected":true,"commit":{"sha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}}]]' ;;
 */pulls*) if test -f "$WB_TEST_SAVED_OBSERVER_ROOT/open"; then
 echo '[[{"head":{"ref":"topic"},"base":{"ref":"seed"}}]]'
 else echo '[[]]'; fi ;;
 *) exit 2 ;;
esac
`
		must(t, testenv.WriteExecutableFile(filepath.Join(dir, "gh"), []byte(body), 0700))
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestE2ELivePRRecheck$")
		cmd.Env = append(os.Environ(), "WB_TEST_SAVED_OBSERVER_ROOT="+dir, "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"))
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
		return
	}
	exe, err := exec.LookPath("gh")
	if err != nil || !strings.HasPrefix(exe, dir+string(os.PathSeparator)) {
		t.Fatal("missing fake gh")
	}
	read := func() evidence {
		g := func(_, _ string, args ...string) (string, error) {
			if args[0] == "remote" {
				return github(source), nil
			}
			return "", nil
		}
		e, err := readEvidence(t.Context(), dir, source, g, func(string) (remotestate.Config, remotestate.Provider, error) {
			return remotestate.Config{}, peerStore{enabled: true}, nil
		}, func(string, string) ([]worktrees.ActiveClaimSummary, error) { return nil, nil })
		must(t, err)
		return e
	}
	if read().holds["topic"] != "" {
		t.Fatal("unexpected initial PR")
	}
	write(t, filepath.Join(dir, "open"), true)
	if e := read(); e.holds["topic"] != "open PR head" || e.holds["seed"] != "open PR base" {
		t.Fatal(e)
	}
}
