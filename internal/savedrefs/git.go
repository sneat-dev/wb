package savedrefs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/sneat-dev/wb/internal/runner"
	"github.com/sneat-dev/wb/internal/worktreeproof"
	"os"
	"path/filepath"
	"strings"
)

type gitRun func(dir, input string, args ...string) (string, error)

func isolatedGit(ctx context.Context) gitRun {
	return func(dir, input string, args ...string) (string, error) {
		// No ambient Git database, replacement refs, hooks, remote helpers, URL
		// rewrites or source repository config in a network or history operation.
		argv := append([]string{"-c", "credential.helper=!gh auth git-credential", "-c", "http.followRedirects=false"}, args...)
		var env []string
		for _, v := range os.Environ() {
			if !strings.HasPrefix(v, "GIT_") {
				env = append(env, v)
			}
		}
		env = append(env, "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0", "GIT_NO_REPLACE_OBJECTS=1", "GIT_AUTHOR_NAME=WB", "GIT_COMMITTER_NAME=WB", "GIT_AUTHOR_EMAIL=wb@localhost", "GIT_COMMITTER_EMAIL=wb@localhost", "GIT_AUTHOR_DATE=2000-01-01T00:00:00Z", "GIT_COMMITTER_DATE=2000-01-01T00:00:00Z")
		out, err := runner.New().RunOpts(ctx, dir, runner.RunOptions{Env: env, Stdin: []byte(input), StdoutLimit: 8 << 20}, "git", argv...)
		if err != nil {
			return "", fmt.Errorf("saved ref git %s failed (%s): %w", args[0], gitFailure(out.Stderr), err)
		}
		return strings.TrimSuffix(out.Stdout, "\n"), nil
	}
}

func github(repo string) string   { return "https://github.com/" + repo + ".git" }
func archiveRef(a receipt) string { return "refs/heads/retired/saved/" + digest(a.Tips) }
func mapping(tips []Tip) string   { b, _ := json.Marshal(tips); return string(b) }

func initBare(g gitRun, root, name string) (string, error) {
	dir := filepath.Join(root, name)
	_, err := g(root, "", "init", "--bare", "--template=", dir)
	return dir, err
}

// One deterministic commit has every distinct tip as a parent, so Git packs
// shared objects once. Only the exact source mapping enters its tree.
func upload(g gitRun, root string, a *receipt) error {
	dir, err := initBare(g, root, "stage")
	if err != nil {
		return err
	}
	fetch := []string{"fetch", "--no-tags", github(a.Source)}
	parents := []string{}
	seen := map[string]bool{}
	for _, tip := range a.Tips {
		if !seen[tip.SHA] {
			seen[tip.SHA] = true
			fetch = append(fetch, tip.SHA)
			parents = append(parents, "-p", tip.SHA)
		}
	}
	if _, err = g(dir, "", fetch...); err != nil {
		return err
	}
	blob, err := g(dir, mapping(a.Tips), "hash-object", "-w", "--stdin")
	if err != nil {
		return err
	}
	tree, err := g(dir, "100644 blob "+blob+"\tmanifest.json\n", "mktree")
	if err != nil {
		return err
	}
	a.Commit, err = g(dir, "WB saved remote recovery\n", append([]string{"commit-tree", tree}, parents...)...)
	if err != nil {
		return err
	}
	ref := archiveRef(*a)
	_, err = g(dir, "", "push", "--force-with-lease="+ref+":", github(a.Archive), a.Commit+":"+ref)
	return err
}

// Verify in an independent empty database, even after an interrupted push.
// Reject archive replacement, incomplete histories and unbound mappings.
func verify(g gitRun, root string, a receipt) (string, error) {
	dir, err := initBare(g, root, "verify")
	if err != nil {
		return "", err
	}
	if _, err = g(dir, "", "fetch", "--no-tags", github(a.Archive), archiveRef(a)+":refs/heads/recovery"); err != nil {
		return "", err
	}
	head, err := g(dir, "", "rev-parse", "refs/heads/recovery")
	if err != nil || !worktreeproof.IsGitObjectID(head) || head != a.Commit {
		return "", errors.New("archive recovery head changed")
	}
	data, err := g(dir, "", "show", head+":manifest.json")
	if err != nil || data != mapping(a.Tips) {
		return "", errors.New("archive source mapping changed")
	}
	parents, err := g(dir, "", "show", "-s", "--format=%P", head)
	if err != nil {
		return "", err
	}
	for _, t := range a.Tips {
		if !strings.Contains(" "+parents+" ", " "+t.SHA+" ") {
			return "", fmt.Errorf("archive missing %s", t.Ref)
		}
	}
	_, err = g(dir, "", "fsck", "--full", "--no-dangling", head)
	return dir, err
}

// A lease on every full ref, including the absent destination on restore.
// Atomic rejection leaves the whole set intact if one ref races the check.
func push(g gitRun, dir, repo string, tips []Tip, restore bool) error {
	args := []string{"push", "--atomic"}
	refs := []string{github(repo)}
	for _, t := range tips {
		expected, replacement := t.SHA, ""
		if restore {
			expected, replacement = "", t.SHA
		}
		args = append(args, "--force-with-lease="+t.Ref+":"+expected)
		refs = append(refs, replacement+":"+t.Ref)
	}
	_, err := g(dir, "", append(args, refs...)...)
	return err
}

// Do not copy arbitrary server output, credential URLs or hook text to a report.
func gitFailure(stderr string) string {
	for _, hint := range []string{"stale info", "rejected", "authentication failed", "permission denied", "could not resolve host", "unable to access", "missing blob", "not our ref"} {
		if strings.Contains(strings.ToLower(stderr), hint) {
			return hint
		}
	}
	return "check transport, permissions and object availability"
}
