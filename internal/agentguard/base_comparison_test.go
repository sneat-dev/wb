package agentguard

import (
	_ "embed"
	"path/filepath"
	"strings"
	"testing"
)

// baseDecisions holds one command per line behind the two answers the guard gave
// before sneat-dev/wb#1186: in a canonical clone, and in a managed worktree of
// it. @C is the clone, @W the worktree, @F a repository WB does not manage and
// <NL> a line break. The answers are recorded from a build of 60ef4253. Do not
// edit them to make this test pass.
//
//go:embed testdata/base_decisions.tsv
var baseDecisions string

// liftedRefusals are the only commands that the base held back and that pass
// now. Each is a false refusal named in sneat-dev/wb#1186.
var liftedRefusals = map[string]string{
	`git -C @W commit -m"one line"`:         "attached commit value",
	`git -C @W commit -Fnotes.txt`:          "attached commit value",
	`git -C @W commit -uno -m x`:            "attached commit value",
	`perl -MList::Util=sum -ne x README.md`: "a flag that was never typed",
	`ruby -rminitest -e x README.md`:        "a flag that was never typed",
	`git add -n .`:                          "read-only Git",
	`git add -An`:                           "read-only Git",
	`git add --dry-run .`:                   "read-only Git",
	`git commit --help`:                     "read-only Git",
	`git sparse-checkout list`:              "read-only Git",
	`git tag`:                               "listing tags",
	`git tag -n`:                            "listing tags",
	`git tag -v v1.2.3`:                     "listing tags",
	`git tag --sort=-creatordate`:           "listing tags",
	`go doc build`:                          "a command that only prints",
	`go list test`:                          "a command that only prints",
	`golangci-lint --version`:               "a command that only prints",
	`golangci-lint --help`:                  "a command that only prints",
	`pytest --version`:                      "a command that only prints",
	`npx vitest --version`:                  "a command that only prints",
	`(cd @C && git log -1); touch notes`:    "a cd that ends with its parentheses",
	`(cd @C && git log -1) > notes`:         "a cd that ends with its parentheses",
	`x=$(cd @C && pwd); touch notes`:        "a cd that ends with its parentheses",
	`(cd @W; (cd @C; ls); touch notes)`:     "a cd that ends with its parentheses",
}

// addedRefusals are the commands that the base let through and that are refused
// now. Everything else has to get the answer it always got.
var addedRefusals = setOf(
	// The clone is named by an option or a variable, or left by one.
	`git --git-dir=@F/.git reset --hard`, `git --git-dir=@F/.git add -A`, `git --git-dir=@F/.git commit -am x`,
	`git --git-dir=@F/.git --work-tree=@F reset --hard`, `git --work-tree=/tmp/x reset --hard`,
	`git --work-tree=/tmp/x checkout HEAD -- .`, `git --work-tree=/tmp/x checkout HEAD .`, `git --work-tree=/tmp/x checkout main -- .`,
	`git --git-dir @C/.git reset --hard`, `git --work-tree @C reset --hard`, `GIT_WORK_TREE=@C git reset --hard`,
	`GIT_DIR=@C/.git git reset`, `env -C @C touch x`, `env -C @C FOO=1 git reset --hard`, `env --chdir=@C git reset --hard`,
	`sudo -D @C touch x`, `go -C @C generate`, `go generate -C @C ./...`, `npm --prefix @C install`, `npm --prefix=@C install`,
	`pnpm -C @C install`, `yarn --cwd @C install`,
	// A cd in parentheses hides no later write.
	`(cd /tmp && ls); touch notes`,
	// Commands inside a quoted substitution.
	`x="$(cd @C && touch y)"`, `echo "$(gh pr merge 7)"`, `echo "$(echo "$(gh pr merge 7)")"`,
	// Relatives of listed commands.
	`git checkout README.md`, `git checkout -q README.md`, `git checkout HEAD README.md`,
	`npm ci`, `go mod vendor`, `golangci-lint run --fix`, `sed --in-place=.bak s/a/b/ @C/README.md`,
	`npx prettier --write x`, `npx -y prettier --write .`, `npx prettier --write @C/README.md`, `bunx prettier --write .`,
	`pnpm exec prettier --write x`, `npm exec -- prettier --write x`,
	// Newer spellings of a hook bypass.
	`git config set core.hooksPath x`, `git config set --global core.hooksPath x`, `git config unset core.hooksPath`,
	`git config --file .git/config core.hooksPath x`, `git -C @W commit --no-verif -m x`,
	// The tag rule in a linked worktree.
	`git tag v1.0.0`, `git -C @W tag v1.2.3`, `git -C @W push origin v1.2.3`,
	`git -C @W push --tags`, `git -C @W push origin --tags`, `git -C @W push origin refs/tags/v1.2.3`,
	`git -C @W push origin HEAD:refs/tags/v1.2.3`,
)

// TestGuardKeepsTheAnswersOfTheBase compares the guard with its recorded earlier
// answers. New knowledge may add a refusal. It may lift one only for a command
// on the short list above.
func TestGuardKeepsTheAnswersOfTheBase(t *testing.T) {
	t.Parallel()
	repositories := newManagedFixture(t)
	for _, checkout := range []string{repositories.Canonical, repositories.Worktree} {
		writeFile(t, filepath.Join(checkout, ".wb", "hooks.yaml"), "version: 1\nagent:\n  autoTags: true\n")
	}
	writeFile(t, filepath.Join(repositories.Canonical, "docs", "index.md"), "docs\n")
	places := strings.NewReplacer("@C", repositories.Canonical, "@W", repositories.Worktree, "@F", repositories.Foreign, "<NL>", "\n")
	unseen := make(map[string]bool)
	for command := range liftedRefusals {
		unseen[command] = true
	}
	for command := range addedRefusals {
		unseen[command] = true
	}
	for line := range strings.Lines(baseDecisions) {
		fields := strings.SplitN(strings.TrimSuffix(line, "\n"), "\t", 3)
		command := fields[2]
		for index, cwd := range []string{repositories.Canonical, repositories.Worktree} {
			before, now := fields[index], "allow"
			decision := Inspect(bashCall(places.Replace(command), cwd), Options{ProjectsRoot: repositories.ProjectsRoot})
			switch {
			case decision.Deny:
				now = "deny"
			case decision.RewriteCommand != "":
				now = "rewrite"
			}
			if now == before {
				continue
			}
			delete(unseen, command)
			if now == "allow" && liftedRefusals[command] == "" || now == "deny" && !addedRefusals[command] || now == "rewrite" {
				t.Errorf("%q in %s: the base answered %s, now it is %s\n%s", command, []string{"the clone", "a worktree"}[index], before, now, decision.Reason)
			}
		}
	}
	for command := range unseen {
		t.Errorf("%q is listed as a changed answer, but the answer is the one of the base", command)
	}
}
