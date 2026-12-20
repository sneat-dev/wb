package worktrees

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/githubobserver"
)

const discardTestHead = "1111111111111111111111111111111111111111"

// fakeDiscardPorts answers every boundary of one eligible repository whose
// branch exists on origin, so a test replaces only the boundary it breaks.
func fakeDiscardPorts(t *testing.T) (discardPorts, *[]AbortOptions) {
	t.Helper()
	home := t.TempDir()
	var calls []AbortOptions
	plan := []AbortResult{{ListResult: ListResult{
		Task: "lane", Repository: "acme/app", CanonicalDir: "/canonical", WorktreeDir: "/worktree",
		Branch: "lane", Base: "main", HeadSHA: discardTestHead,
	}, Eligible: true}}
	return discardPorts{
		home: func(string) (string, error) { return home, nil },
		abort: func(_ context.Context, options AbortOptions) ([]AbortResult, error) {
			calls = append(calls, options)
			if options.Apply {
				applied := plan[0]
				applied.Applied, applied.WorktreeGone, applied.BranchDeleted, applied.RemoteDeleted = true, true, true, true
				return []AbortResult{applied}, nil
			}
			return plan, nil
		},
		remoteHead: func(context.Context, string, string) (string, error) { return discardTestHead, nil },
		openPRs:    func(context.Context, string, string, string) ([]int, error) { return nil, nil },
		fetchBase:  func(context.Context, string, string) (string, error) { return "base", nil },
		git: func(_ context.Context, _ string, args ...string) (string, error) {
			switch args[0] {
			case "rev-list":
				return "3", nil
			case "ls-remote":
				return "", nil
			}
			return "tree", nil
		},
		gitRaw:        func(context.Context, string, ...string) (string, error) { return "", nil },
		pushTag:       func(context.Context, string, string, string) error { return nil },
		writeFile:     discardWriteFile,
		readDir:       os.ReadDir,
		missingTarget: func(err error) bool { return err.Error() == "missing" },
	}, &calls
}

func TestDiscardAppliesThroughTheFounderDiscardedTransaction(t *testing.T) {
	t.Parallel()
	ports, calls := fakeDiscardPorts(t)
	outcome, err := discardWithPorts(context.Background(), DiscardOptions{Task: "lane", Apply: true, KeepTag: true}, ports)
	if err != nil || !outcome.Applied || !outcome.Repositories[0].TagPushed || outcome.Repositories[0].Containment != "contained" || outcome.Repositories[0].UnmergedCommits != 3 {
		t.Fatalf("apply = %+v, %v", outcome, err)
	}
	if len(*calls) != 2 || (*calls)[0].Apply || !(*calls)[1].Apply {
		t.Fatalf("abort calls = %+v", *calls)
	}
	for _, call := range *calls {
		if call.Disposition != AbortDiscarded || !call.All || !call.DeleteRemote || call.founder == nil || call.founder.remoteHeads["acme/app"] != discardTestHead && call.Apply {
			t.Fatalf("abort options = %+v", call)
		}
	}
}

func TestDiscardRefusesAnInvalidTaskBeforeReadingAnything(t *testing.T) {
	t.Parallel()
	ports, calls := fakeDiscardPorts(t)
	if _, err := discardWithPorts(context.Background(), DiscardOptions{Task: "../lane"}, ports); err == nil || !strings.Contains(err.Error(), "invalid task") || len(*calls) != 0 {
		t.Fatalf("invalid task = %v, calls %d", err, len(*calls))
	}
}

func TestDiscardReportsAnIneligibleCheckoutAsItsRefusal(t *testing.T) {
	t.Parallel()
	ports, _ := fakeDiscardPorts(t)
	ports.abort = func(context.Context, AbortOptions) ([]AbortResult, error) {
		return []AbortResult{{ListResult: ListResult{Repository: "acme/app", Branch: "lane", HeadSHA: discardTestHead}, Reason: "locked by PID 7"}}, nil
	}
	outcome, err := discardWithPorts(context.Background(), DiscardOptions{Task: "lane", Apply: true}, ports)
	var refused *DiscardRefusedError
	if !errors.As(err, &refused) || refused.Refusals[0] != "acme/app: locked by PID 7" || outcome.Repositories[0].Containment != "" {
		t.Fatalf("ineligible = %+v, %v", outcome, err)
	}
}

func TestDiscardReportsAMissingBaseAsUnknownContainment(t *testing.T) {
	t.Parallel()
	ports, _ := fakeDiscardPorts(t)
	ports.fetchBase = func(context.Context, string, string) (string, error) { return "", errors.New("missing") }
	ports.gitRaw = func(context.Context, string, ...string) (string, error) {
		return " M README.md\x00R  new.txt\x00old.txt\x00?? .worktree.md\x00x\x00", nil
	}
	outcome, err := discardWithPorts(context.Background(), DiscardOptions{Task: "lane"}, ports)
	evidence := outcome.Repositories[0]
	if err != nil || evidence.Containment != "unknown: origin/main does not exist" || evidence.BaseSHA != "" ||
		strings.Join(evidence.DirtyFiles, ",") != "README.md,new.txt" || evidence.DirtyCount != 2 {
		t.Fatalf("missing base = %+v, %v", evidence, err)
	}
}

func TestDiscardCapsTheDirtyFileNames(t *testing.T) {
	t.Parallel()
	ports, _ := fakeDiscardPorts(t)
	ports.gitRaw = func(context.Context, string, ...string) (string, error) {
		return strings.Repeat("?? f\x00", discardDirtyNameCap+5), nil
	}
	outcome, err := discardWithPorts(context.Background(), DiscardOptions{Task: "lane"}, ports)
	if err != nil || outcome.Repositories[0].DirtyCount != discardDirtyNameCap+5 || len(outcome.Repositories[0].DirtyFiles) != discardDirtyNameCap {
		t.Fatalf("dirty cap = %+v, %v", outcome.Repositories[0], err)
	}
}

func TestDiscardStopsAtTheFirstFailedBoundary(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	failGit := func(command string) func(context.Context, string, ...string) (string, error) {
		return func(_ context.Context, _ string, args ...string) (string, error) {
			if args[0] == command {
				return "", boom
			}
			return "tree", nil
		}
	}
	cases := map[string]struct {
		breakPort func(*discardPorts)
		options   DiscardOptions
		want      string
	}{
		"home": {func(p *discardPorts) { p.home = func(string) (string, error) { return "", boom } }, DiscardOptions{}, "boom"},
		"plan": {func(p *discardPorts) {
			p.abort = func(context.Context, AbortOptions) ([]AbortResult, error) { return nil, boom }
		}, DiscardOptions{}, "boom"},
		"remote head": {func(p *discardPorts) {
			p.remoteHead = func(context.Context, string, string) (string, error) { return "", boom }
		}, DiscardOptions{}, "inspect origin/lane"},
		"open prs": {func(p *discardPorts) {
			p.openPRs = func(context.Context, string, string, string) ([]int, error) { return nil, boom }
		}, DiscardOptions{}, "inspect open pull requests"},
		"fetch base": {func(p *discardPorts) {
			p.fetchBase = func(context.Context, string, string) (string, error) { return "", boom }
		}, DiscardOptions{}, "fetch origin/main"},
		"rev-list": {func(p *discardPorts) { p.git = failGit("rev-list") }, DiscardOptions{}, "count commits not in origin/main"},
		"status": {func(p *discardPorts) {
			p.gitRaw = func(context.Context, string, ...string) (string, error) { return "", boom }
		}, DiscardOptions{}, "list dirty files"},
		"tags":     {func(p *discardPorts) { p.git = failGit("ls-remote") }, DiscardOptions{KeepTag: true}, "list retired tags on origin"},
		"audit":    {func(p *discardPorts) { p.writeFile = func(string, string, []byte) error { return boom } }, DiscardOptions{Apply: true}, "record founder discard for acme/app"},
		"push tag": {func(p *discardPorts) { p.pushTag = func(context.Context, string, string, string) error { return boom } }, DiscardOptions{Apply: true, KeepTag: true}, "push refs/tags/retired/"},
		"report": {func(p *discardPorts) {
			p.writeFile = func(directory, name string, content []byte) error {
				if strings.Contains(directory, "worktree-discard") {
					return boom
				}
				return discardWriteFile(directory, name, content)
			}
		}, DiscardOptions{Apply: true}, "write discard report"},
	}
	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ports, _ := fakeDiscardPorts(t)
			test.breakPort(&ports)
			options := test.options
			options.Task = "lane"
			options.Now = func() time.Time { return time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC) }
			if _, err := discardWithPorts(context.Background(), options, ports); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestDiscardWriteFileReportsADirectoryItCannotUse(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	blocker := filepath.Join(root, "file")
	writeDiscardFile(t, blocker, "not a directory")
	if err := discardWriteFile(filepath.Join(blocker, "audit"), "a.json", []byte("{}")); err == nil {
		t.Fatal("a directory below a file was accepted")
	}
	if err := os.MkdirAll(filepath.Join(root, "taken", "a.json", "child"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := discardWriteFile(filepath.Join(root, "taken"), "a.json", []byte("{}")); err == nil {
		t.Fatal("a name held by a non-empty directory was overwritten")
	}
}

func TestDiscardPushTagRefusesAMissingCanonicalClone(t *testing.T) {
	t.Parallel()
	if err := discardPushTag(context.Background(), filepath.Join(t.TempDir(), "missing"), "refs/tags/retired/x", discardTestHead); err == nil {
		t.Fatal("a missing canonical clone was accepted")
	}
}

func TestDiscardOpenPullRequestsReadsHeadAndBasePullRequests(t *testing.T) {
	t.Parallel()
	answer := func(head, base githubobserver.CommandResponse) context.Context {
		return githubobserver.WithReader(context.Background(), githubobserver.Reader{
			Execute: func(_ context.Context, _ string, args ...string) githubobserver.CommandResponse {
				if strings.Contains(strings.Join(args, " "), "head=") {
					return head
				}
				return base
			},
		})
	}
	ok := func(body string) githubobserver.CommandResponse {
		return githubobserver.CommandResponse{Stdout: []byte(body)}
	}
	failed := githubobserver.CommandResponse{Err: errors.New("offline")}

	numbers, err := discardOpenPullRequests(answer(ok(`[{"number":3,"state":"open"},{"number":4,"state":"closed"}]`), ok(`[]`)), "/w", "acme/app", "lane")
	if err != nil || len(numbers) != 1 || numbers[0] != 3 {
		t.Fatalf("head pull requests = %v, %v", numbers, err)
	}
	for name, ctx := range map[string]context.Context{
		"head query": answer(failed, ok(`[]`)),
		"head json":  answer(ok(`{`), ok(`[]`)),
		"base query": answer(ok(`[]`), failed),
	} {
		if _, err := discardOpenPullRequests(ctx, "/w", "acme/app", "lane"); err == nil {
			t.Fatalf("%s failure was accepted", name)
		}
	}
}

func writeDiscardFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}
