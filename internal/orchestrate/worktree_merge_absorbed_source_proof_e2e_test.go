//go:build e2e

package orchestrate

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/runner"
)

// absorbedSourceProofRunner delegates all successes to native Git; only exact
// negative query argv are controlled. Resolver and line-evidence reads
// bypass it; the blob comparison's tree lookups go through it.
type absorbedSourceProofRunner struct {
	runner.Runner
	t     *testing.T
	repo  string
	fail  []string
	cause error
	calls [][]string
	// interrupt names a path whose tree lookups exit 0 with their stdout
	// cut, as when a descendant holds git's stdout past the wait delay.
	interrupt string
}

func (r *absorbedSourceProofRunner) RunOpts(ctx context.Context, dir string, opts runner.RunOptions, name string, args ...string) (runner.Result, error) {
	argv := append([]string{name}, args...)
	r.calls = append(r.calls, argv)
	if dir != r.repo || name != "git" {
		r.t.Fatalf("query cwd=%q argv=%q", dir, argv)
	}
	if _, ok := ctx.Deadline(); ok {
		r.t.Fatal("query acquired owner deadline")
	}
	if opts.CaptureCombined {
		r.t.Fatal("query lost separate stdout capture")
	}
	if reflect.DeepEqual(argv, r.fail) {
		return runner.Result{ExitCode: 1}, r.cause
	}
	if r.interrupt != "" && slices.Contains(args, "ls-tree") && args[len(args)-1] == r.interrupt {
		return runner.Result{}, runner.ErrOutputIncomplete
	}
	return r.Runner.RunOpts(ctx, dir, opts, name, args...)
}

func TestE2EAbsorbedConflictSourceProofUsesOneNativeMergeBase(t *testing.T) {
	t.Parallel()
	f := newExplicitRootEngineFixture(t)
	repo := f.canonical
	commit := func(base string, files map[string]string, message string) string {
		t.Helper()
		if base != "" {
			runEngineGit(t, repo, "checkout", "--detach", base)
		}
		for path, body := range files {
			full := filepath.Join(repo, path)
			if err := os.MkdirAll(filepath.Dir(full), 0750); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(full, []byte(body), 0600); err != nil {
				t.Fatal(err)
			}
		}
		runEngineGit(t, repo, "add", "-A")
		runEngineGit(t, repo, "commit", "--allow-empty", "-m", message)
		return strings.TrimSpace(runEngineGit(t, repo, "rev-parse", "HEAD"))
	}
	base := commit("", map[string]string{"plain.txt": "base\n", "events.jsonl": "old\n", "spec/plans/README.md": "old index\n"}, "source proof base")
	source := commit(base, map[string]string{"plain.txt": "absorbed\n", "events.jsonl": "old\nnew\n", "spec/plans/README.md": "source index\n"}, "source proof source")
	target := commit(base, map[string]string{"plain.txt": "absorbed\n", "events.jsonl": "new\nold\n", "spec/plans/README.md": "regenerated index\n"}, "source proof target")
	diverged := commit(target, map[string]string{"plain.txt": "different\n"}, "diverged blob")
	missingLine := commit(target, map[string]string{"events.jsonl": "old\n"}, "missing source line")
	emptySource := commit(base, nil, "empty source")
	emptyTarget := commit(base, nil, "empty target")
	const mod = "module example.test/app\n\ngo 1.22\n\nrequire example.test/a v1.0.0\n"
	const sum = "example.test/a v1.0.0 h1:old\n"
	goSource := commit(base, map[string]string{"go.mod": mod, "go.sum": sum}, "Go source")
	goIdentical := commit(base, map[string]string{"go.mod": mod, "go.sum": sum}, "Go independently identical target")
	goUpgrade := commit(base, map[string]string{"go.mod": strings.Replace(mod, "v1.0.0", "v1.1.0", 1), "go.sum": "example.test/a v1.1.0 h1:new\n"}, "Go upgraded target")
	goDowngrade := commit(base, map[string]string{"go.mod": strings.Replace(mod, "v1.0.0", "v0.9.0", 1), "go.sum": "example.test/a v0.9.0 h1:older\n"}, "Go downgraded target")
	frozen := strings.TrimSpace(runEngineGit(t, repo, "rev-parse", "HEAD"))
	t.Cleanup(func() {
		if got := strings.TrimSpace(runEngineGit(t, repo, "rev-parse", "HEAD")); got != frozen {
			t.Errorf("HEAD=%s want=%s", got, frozen)
		}
		if got := runEngineGit(t, repo, "status", "--porcelain"); got != "" {
			t.Errorf("corpus mutated: %s", got)
		}
	})
	derived := map[string]bool{"spec/plans/README.md": true}
	mixed := absorbedConflictProof{method: "content_absorbed", mergeBaseSHA: base, pathCount: 3, pathProofs: []WorktreeMergeAbsorbedConflictPathProof{{Path: "events.jsonl", Method: "lines_absorbed", AddedLines: 1, MatchedLines: 1}, {Path: "plain.txt", Method: "blob_absorbed"}, {Path: "spec/plans/README.md", Method: "derived_excused"}}}
	goProof := func(method string) absorbedConflictProof {
		return absorbedConflictProof{method: "content_absorbed", mergeBaseSHA: base, pathCount: 2, pathProofs: []WorktreeMergeAbsorbedConflictPathProof{{Path: "go.mod", Method: method}, {Path: "go.sum", Method: method}}}
	}
	cases := []struct {
		name, source, target string
		derived              map[string]bool
		want                 absorbedConflictProof
		diagnostic           string
	}{
		{name: "ancestor", source: base, target: source, want: absorbedConflictProof{method: "ancestor"}},
		{name: "ordered mixed content", source: source, target: target, derived: derived, want: mixed},
		{name: "ordinary blob divergence", source: source, target: diverged, derived: derived, diagnostic: "path \"plain.txt\" is not content-absorbed"},
		{name: "JSONL missing line", source: source, target: missingLine, derived: derived, diagnostic: "not lines-absorbed"},
		{name: "empty independent source", source: emptySource, target: emptyTarget, diagnostic: "source changed no path relative to its merge base " + base},
		{name: "Go equal blobs", source: goSource, target: goIdentical, want: goProof("blob_absorbed")},
		{name: "Go strict upgrade", source: goSource, target: goUpgrade, want: goProof("go_dependency_upgrade")},
		{name: "Go downgrade refused", source: goSource, target: goDowngrade, diagnostic: "root Go dependency files are not safely absorbed:"},
		{name: "native invalid target", source: source, target: "missing-target-object", diagnostic: "verify source ancestry:"},
		{name: "native missing source", source: strings.Repeat("f", 40), target: target, diagnostic: "fetch origin missing-source-branch to resolve receipted source"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := proveAbsorbedConflictSource(context.Background(), repo, tc.target, WorktreeMergeSource{SHA: tc.source, Branch: "missing-source-branch"}, tc.derived)
			if tc.diagnostic != "" {
				if err == nil || !strings.Contains(err.Error(), tc.diagnostic) {
					t.Fatalf("error=%v want %q", err, tc.diagnostic)
				}
				if !reflect.DeepEqual(got, absorbedConflictProof{}) {
					t.Fatalf("refusal leaked proof %+v", got)
				}
				return
			}
			if err != nil || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("proof=%+v want=%+v error=%v", got, tc.want, err)
			}
		})
	}
	for _, stage := range []string{"success content", "success ancestor", "merge-base refusal", "diff refusal"} {
		t.Run(stage, func(t *testing.T) {
			t.Parallel()
			sourceSHA, targetSHA := source, target
			want := mixed
			if stage == "success ancestor" {
				sourceSHA, targetSHA = base, source
				want = absorbedConflictProof{method: "ancestor"}
			}
			cause := errors.New("owned query refusal")
			r := &absorbedSourceProofRunner{Runner: defaultRunner, t: t, repo: repo, cause: cause}
			mergeArgv := []string{"git", "merge-base", sourceSHA, targetSHA}
			diffArgv := []string{"git", "diff", "--name-only", "-z", "--no-renames", "--no-relative", base, sourceSHA}
			prefix := ""
			if stage == "merge-base refusal" {
				r.fail = mergeArgv
				prefix = "verify source ancestry:"
			}
			if stage == "diff refusal" {
				r.fail = diffArgv
				prefix = "diff source from its merge base with current target:"
			}
			got, err := proveAbsorbedConflictSourceWithRunner(context.Background(), r, repo, targetSHA, WorktreeMergeSource{SHA: sourceSHA}, derived)
			expected := [][]string{mergeArgv}
			if stage != "success ancestor" && stage != "merge-base refusal" {
				expected = append(expected, diffArgv)
			}
			if stage == "success content" {
				// The blob comparison reads both tree entries through the same
				// injected runner.
				for _, revision := range []string{sourceSHA, targetSHA} {
					expected = append(expected, []string{"git", "--literal-pathspecs", "ls-tree", "--full-tree", "-z", revision, "--", "plain.txt"})
				}
			}
			if !reflect.DeepEqual(r.calls, expected) {
				t.Fatalf("queries=%q want exactly %q", r.calls, expected)
			}
			if prefix != "" {
				if !errors.Is(err, cause) || !strings.HasPrefix(err.Error(), prefix) || !reflect.DeepEqual(got, absorbedConflictProof{}) {
					t.Fatalf("proof=%+v err=%v want wrapped %s", got, err, prefix)
				}
				return
			}
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("native proof=%+v want=%+v error=%v", got, want, err)
			}
		})
	}
	// Two different blobs whose lookups were both interrupted: the old shape
	// read each as "absent", so the two compared equal and the path was
	// recorded as absorbed. An interrupted lookup is an error, never absence.
	t.Run("interrupted lookups of different blobs refuse", func(t *testing.T) {
		t.Parallel()
		r := &absorbedSourceProofRunner{Runner: defaultRunner, t: t, repo: repo, interrupt: "plain.txt"}
		got, err := proveAbsorbedConflictSourceWithRunner(context.Background(), r, repo, diverged, WorktreeMergeSource{SHA: source}, derived)
		if !errors.Is(err, runner.ErrOutputIncomplete) || !reflect.DeepEqual(got, absorbedConflictProof{}) {
			t.Fatalf("proof=%+v err=%v, want no proof and the interrupted lookup's error", got, err)
		}
	})
	// The root Go dependency pair is compared the same way: an interrupted
	// lookup of either file refuses rather than reading as absent.
	for _, path := range []string{"go.mod", "go.sum"} {
		t.Run("interrupted "+path+" lookup refuses", func(t *testing.T) {
			t.Parallel()
			r := &absorbedSourceProofRunner{Runner: defaultRunner, t: t, repo: repo, interrupt: path}
			got, err := proveAbsorbedConflictSourceWithRunner(context.Background(), r, repo, goUpgrade, WorktreeMergeSource{SHA: goSource}, nil)
			if !errors.Is(err, runner.ErrOutputIncomplete) || !reflect.DeepEqual(got, absorbedConflictProof{}) {
				t.Fatalf("proof=%+v err=%v, want no proof and the interrupted lookup's error", got, err)
			}
		})
	}
	// Abbreviated source input must retain exact source-string equality semantics:
	// native merge-base emits the full ID, so this remains a content proof.
	t.Run("abbreviated source preserves exact comparison", func(t *testing.T) {
		t.Parallel()
		got, err := proveAbsorbedConflictSource(context.Background(), repo, source, WorktreeMergeSource{SHA: base[:12]}, nil)
		if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("source changed no path relative to its merge base %s", base)) || !reflect.DeepEqual(got, absorbedConflictProof{}) {
			t.Fatalf("proof=%+v error=%v", got, err)
		}
	})
}

// A source that changed a quoted non-ASCII name, or a name with its own
// leading and trailing spaces, against a target that carries a different
// blob there: the path list is byte-exact, so both tree lookups ask for the
// real path and the different blobs refuse. A quoted or trimmed name would
// be absent from both trees and compare equal.
func TestE2EAbsorbedConflictSourceProofComparesByteExactNames(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"café.go", " spaced.go "} {
		t.Run(strings.TrimSpace(name), func(t *testing.T) {
			t.Parallel()
			repo := t.TempDir()
			runEngineGit(t, repo, "init", "-q", "-b", "main")
			runEngineGit(t, repo, "config", "user.name", "WB Test")
			runEngineGit(t, repo, "config", "user.email", "wb@example.test")
			commit := func(base, body, message string) string {
				t.Helper()
				if base != "" {
					runEngineGit(t, repo, "checkout", "-q", "--detach", base)
				}
				writeEngineFile(t, filepath.Join(repo, name), body)
				runEngineGit(t, repo, "add", "-A")
				runEngineGit(t, repo, "commit", "-q", "-m", message)
				return strings.TrimSpace(runEngineGit(t, repo, "rev-parse", "HEAD"))
			}
			base := commit("", "base\n", "base")
			source := commit(base, "source\n", "source")
			target := commit(base, "target\n", "target")
			got, err := proveAbsorbedConflictSource(context.Background(), repo, target, WorktreeMergeSource{SHA: source}, nil)
			if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("path %q is not content-absorbed", name)) || !reflect.DeepEqual(got, absorbedConflictProof{}) {
				t.Fatalf("proof=%+v err=%v, want the different blobs at %q refused", got, err, name)
			}
			same := commit(base, "source\n", "independently identical target")
			got, err = proveAbsorbedConflictSource(context.Background(), repo, same, WorktreeMergeSource{SHA: source}, nil)
			want := absorbedConflictProof{method: "content_absorbed", mergeBaseSHA: base, pathCount: 1, pathProofs: []WorktreeMergeAbsorbedConflictPathProof{{Path: name, Method: "blob_absorbed"}}}
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("proof=%+v err=%v, want %+v", got, err, want)
			}
		})
	}
}
