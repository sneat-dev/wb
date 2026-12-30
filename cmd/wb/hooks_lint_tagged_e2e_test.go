//go:build e2e

package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/testenv"
)

// TestE2EPrePushChecksAModuleWhoseGoFilesAreAllBehindABuildTag is the
// 2026-12-30 qnastage incident end to end, with the real go command: a
// dependency bump changed only emulatortest/go.mod, a module whose every Go
// file starts with //go:build emulator, and the push was refused with "go vet
// failed in module emulatortest (exit 1)" although there was nothing to vet.
//
//nolint:paralleltest // builds and runs the real wb binary against real Git hooks.
func TestE2EPrePushChecksAModuleWhoseGoFilesAreAllBehindABuildTag(t *testing.T) {
	binary := buildWB(t)
	root := t.TempDir()
	home := filepath.Join(root, "home")
	projects := filepath.Join(root, "projects")
	remote := filepath.Join(root, "remote.git")
	canonical := filepath.Join(projects, "acme", "app")
	// No linter is planted and GOPROXY=off keeps the hook from building one:
	// golangci-lint skips with its own note, and go vet alone decides.
	env := append(wbUpgradeEnv(home), "XDG_CACHE_HOME="+filepath.Join(root, "cache"), "GOPROXY=off", "GOFLAGS=")
	hookEnv := append(append([]string(nil), env...), "WB_EXECUTABLE="+binary)
	mustUpgradeMkdir(t, home)
	testenv.InitBareRemoteForTest(t, remote)
	mustUpgradeMkdir(t, filepath.Dir(canonical))
	upgradeGit(t, root, nil, "clone", remote, canonical)
	configureUpgradeGitUser(t, canonical)
	write := func(name, content string) {
		t.Helper()
		mustUpgradeWrite(t, filepath.Join(canonical, filepath.FromSlash(name)), content)
	}
	// The commits below touch no Go file once the hooks are installed: this
	// journey is about the push.
	const tagged = "//go:build emulator\n\npackage emulatortest\n\nimport \"fmt\"\n\n"
	write(".wb/hooks.yaml", "version: 1\nprofiles:\n  include: [go]\n  exclude: [worktree]\nmetrics:\n  enabled: false\n")
	write("backend/go.mod", "module example.invalid/backend\n\ngo 1.21\n")
	write("backend/store/store.go", "package store\n\nfunc Clean() int { return 1 }\n")
	write("backend/store/emulator.go", "//go:build emulator\n\npackage store\n\nfunc Emulated() int { return 1 }\n")
	// A finding in the module with ordinary Go files, in a file that adding
	// the emulator tag would leave out.
	write("backend/store/real.go", "//go:build !emulator\n\npackage store\n\nimport \"fmt\"\n\nfunc Real() { fmt.Printf(\"%d\\n\", \"ordinary finding\") }\n")
	write("emulatortest/go.mod", "module example.invalid/emulatortest\n\ngo 1.21\n")
	write("emulatortest/emulator_test.go", tagged+"func say() { fmt.Printf(\"%d\\n\", \"not a number\") }\n")
	upgradeGit(t, canonical, nil, "add", "-A")
	upgradeGit(t, canonical, nil, "commit", "-m", "initial")
	upgradeGit(t, canonical, nil, "push", "-u", "origin", "main")
	if installed := runWBUpgrade(t, binary, env, "--projects-root", projects, "hooks", "install", canonical); installed.exitCode != exitOK {
		t.Fatalf("hooks install: exit=%d stdout=%s stderr=%s", installed.exitCode, installed.stdout, installed.stderr)
	}
	upgradeGit(t, canonical, hookEnv, "checkout", "-b", "feature")

	// Nothing in the repository says which tags the module needs.
	write("emulatortest/go.mod", "module example.invalid/emulatortest\n\ngo 1.22\n")
	upgradeGit(t, canonical, hookEnv, "commit", "-am", "bump emulatortest")
	output, err := runUpgradeGit(canonical, hookEnv, "push", "origin", "feature")
	if err != nil {
		t.Fatalf("a push touching a tagged-only module was refused: %v\n%s", err, output)
	}
	if want := "go vet found no Go package in module emulatortest without build tags; skipped."; !strings.Contains(output, want) {
		t.Fatalf("push output lacks %q:\n%s", want, output)
	}

	// The golangci-lint configuration states them: the tagged files are
	// really vetted, and their error blocks the push.
	write(".golangci.yml", "version: \"2\"\nrun:\n  build-tags: [emulator]\n")
	upgradeGit(t, canonical, hookEnv, "add", "-A")
	upgradeGit(t, canonical, hookEnv, "commit", "-m", "declare the emulator tag")
	output, err = runUpgradeGit(canonical, hookEnv, "push", "origin", "feature")
	if err == nil {
		t.Fatalf("a vet error behind the declared tag was accepted:\n%s", output)
	}
	// The configuration change makes the hook vet both modules: backend as
	// always, without the tag, and emulatortest with it.
	for _, want := range []string{
		"has arg \"ordinary finding\" of wrong type string", "go vet failed in module backend (exit 1)",
		"vetting it with -tags=emulator (.golangci.yml)", "has arg \"not a number\" of wrong type string", "go vet failed in module emulatortest (exit 1)",
	} {
		if !strings.Contains(output, want) {
			t.Fatalf("push refusal lacks %q:\n%s", want, output)
		}
	}
}
