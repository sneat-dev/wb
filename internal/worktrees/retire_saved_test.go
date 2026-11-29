package worktrees

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/session"
	"github.com/sneat-dev/wb/internal/wbhome"
	"github.com/sneat-dev/wb/internal/worktreecollab"
	"github.com/sneat-dev/wb/internal/worktreeretire"
)

var errSavedBoom = errors.New("injected saved failure")

// savedFake is a scripted Git: hook sees every call first and may answer it.
type savedFake struct {
	hook    func(args []string) (string, bool, error)
	calls   [][]string
	fetched string
	// flags answers `ls-files -v`, which no hook sees.
	flags string
}

func (f *savedFake) git(_ context.Context, _ string, args ...string) (string, error) {
	f.calls = append(f.calls, args)
	if args[0] == "ls-files" && args[1] == "-v" {
		return f.flags, nil
	}
	if f.hook != nil {
		if out, handled, err := f.hook(args); handled {
			return out, err
		}
	}
	switch args[0] {
	case "branch":
		return "topic", nil
	case "rev-parse":
		if args[len(args)-1] == "FETCH_HEAD^{commit}" {
			if f.fetched != "" {
				return f.fetched, nil
			}
			return strings.Repeat("b", 40), nil
		}
		return strings.Repeat("a", 40), nil
	}
	return "", nil
}

type savedRecorder struct {
	logProof    string
	quarantined bool
	restored    bool
	phases      []string
	caches      []string
	pinned      bool
	sealed      bool
	checkpt     bool
	removed     bool
	terminal    *workLogTerminalRecord
}

func retireSavedFixture(t *testing.T) (RetireOptions, retireEntryPorts, *savedFake, *savedRecorder) {
	t.Helper()
	options, ports := retireEntryFixture(t)
	options.Saved = true
	options.Now = func() time.Time { return time.Date(2026, 11, 29, 8, 0, 0, 0, time.UTC) }
	head := strings.Repeat("a", 40)
	ports.remoteSHA = func(context.Context, string, string, string) (string, error) { return strings.Repeat("b", 40), nil }
	fake := &savedFake{}
	ports.git = fake.git
	recorder := &savedRecorder{}
	ports.saved = retireSavedPorts{
		checkCustody: func(context.Context, string, string, ListResult) (retireCustodyFence, error) {
			return retireCustodyFence{mode: "legacy"}, nil
		},
		cacheDirs: func() ([]string, error) { return []string{"node_modules"}, nil },
		verifyCaches: func(_ string, rel []string) error {
			recorder.caches = append([]string(nil), rel...)
			return nil
		},
		listFiles:    fake.git,
		readTerminal: func(string, string) (*workLogTerminalRecord, error) { return recorder.terminal, nil },
		// Like the real immutable terminal, sealing refuses once a terminal
		// exists at another commit.
		sealWorkLog: func(_, _, head string) error {
			if recorder.terminal != nil && recorder.terminal.FinalCommit != head {
				return errors.New("work log already sealed at another commit")
			}
			recorder.sealed = true
			return nil
		},
		checkpoint: func(context.Context, string, string, string) error { recorder.checkpt = true; return nil },
		publishPin: func(context.Context, *RetireResult) error { recorder.pinned = true; return nil },
		writeReport: func(r RetireResult) error {
			recorder.phases = append(recorder.phases, r.Phase)
			recorder.logProof = r.SavedLogProof
			return nil
		},
		quarantine: func(*cleanupWorktreeHandle) (string, error) {
			recorder.quarantined = true
			return ".wb-retiring-app", nil
		},
		restore:      func(*cleanupWorktreeHandle, string) error { recorder.restored = true; return nil },
		captureLocal: func(string, string) (string, error) { return "digest", nil },
		discard: func(context.Context, *cleanupWorktreeHandle, string, string) error {
			recorder.removed = true
			return nil
		},
		finish: func(_ context.Context, _ *cleanupWorktreeHandle, r *RetireResult, _ func(string) error) error {
			r.Phase = "complete"
			return nil
		},
	}
	_ = head
	return options, ports, fake, recorder
}

func TestSavedRetirementPlanReportsTheProofAndChangesNothing(t *testing.T) {
	t.Parallel()
	options, ports, _, recorder := retireSavedFixture(t)
	options.Apply = false
	result, err := retireWithEntryPorts(context.Background(), options, ports)
	if err != nil {
		t.Fatal(err)
	}
	if result.Phase != "planned" || result.Preserve != "saved" || result.SavedProofRef != "refs/heads/topic" || result.SavedProofSHA != strings.Repeat("b", 40) ||
		result.RetiredRef != "retired/20261129-task-aaaaaaaaaaaa" || result.PinTagRef != "" || result.SourceSHA != strings.Repeat("a", 40) {
		t.Fatalf("plan = %+v", result)
	}
	if recorder.removed || recorder.sealed || recorder.pinned || len(recorder.phases) != 0 {
		t.Fatalf("plan mutated: %+v", recorder)
	}
}

func TestSavedRetirementOnOwnUpstreamRemovesLocallyWithoutAPin(t *testing.T) {
	t.Parallel()
	options, ports, fake, recorder := retireSavedFixture(t)
	options.Apply = true
	// An open pull request must not matter: the check is never consulted.
	options.OpenPullRequests = func(context.Context, string, string, string) (bool, error) {
		return true, errors.New("open pull request consulted")
	}
	ports.checkPR = func(context.Context, ListResult, RetireOptions) error {
		return errors.New("pull request check consulted")
	}
	result, err := retireWithEntryPorts(context.Background(), options, ports)
	if err != nil {
		t.Fatal(err)
	}
	if result.Phase != "complete" || !recorder.removed || !recorder.sealed || recorder.pinned || recorder.checkpt {
		t.Fatalf("result=%+v recorder=%+v", result, recorder)
	}
	if strings.Join(recorder.phases, ",") != "proof_verified,worklog_sealed,worklog_sealed,complete" {
		t.Fatalf("phases = %v", recorder.phases)
	}
	for _, call := range fake.calls {
		if call[0] == "push" || call[0] == "stash" && call[1] != "list" {
			t.Fatalf("saved retirement ran %v", call)
		}
	}
}

func TestSavedRetirementContainedInPinsTheExactHeadAndRecordsTheProofRef(t *testing.T) {
	t.Parallel()
	options, ports, fake, recorder := retireSavedFixture(t)
	options.Apply = true
	options.ContainedIn = "stack-top"
	fake.hook = nil
	fake.fetched = strings.Repeat("c", 40)
	var observed string
	ports.remoteSHA = func(_ context.Context, _, _, ref string) (string, error) {
		observed = ref
		return strings.Repeat("c", 40), nil
	}
	result, err := retireWithEntryPorts(context.Background(), options, ports)
	if err != nil {
		t.Fatal(err)
	}
	if observed != "refs/heads/stack-top" || result.SavedProofRef != "refs/heads/stack-top" || result.SavedProofSHA != strings.Repeat("c", 40) ||
		result.PinTagRef != "refs/tags/retired/20261129-task-aaaaaaaaaaaa" || !recorder.pinned {
		t.Fatalf("result=%+v observed=%q pinned=%v", result, observed, recorder.pinned)
	}
	if strings.Join(recorder.phases, ",") != "proof_verified,pinned,worklog_sealed,worklog_sealed,complete" {
		t.Fatalf("phases = %v", recorder.phases)
	}
}

func TestSavedRetirementVerifiesCacheRootsAfterEveryProofAndNeverDeletesThem(t *testing.T) {
	t.Parallel()
	options, ports, fake, recorder := retireSavedFixture(t)
	options.Apply = true
	fake.hook = func(args []string) (string, bool, error) {
		if args[0] == "ls-files" && slices.Contains(args, "--directory") {
			return "node_modules/a.js\x00pkg/node_modules/\x00.worktree.md", true, nil
		}
		return "", false, nil
	}
	sealOrder := []string{}
	ports.saved.sealWorkLog = func(string, string, string) error { sealOrder = append(sealOrder, "seal"); return nil }
	verified := 0
	ports.saved.verifyCaches = func(_ string, rel []string) error {
		verified++
		sealOrder = append(sealOrder, "verify")
		recorder.caches = rel
		return nil
	}
	if _, err := retireWithEntryPorts(context.Background(), options, ports); err != nil {
		t.Fatal(err)
	}
	if strings.Join(recorder.caches, ",") != "node_modules,pkg/node_modules" || strings.Join(sealOrder, ",") != "verify,verify,seal,verify,verify" {
		t.Fatalf("caches=%v order=%v", recorder.caches, sealOrder)
	}
	for _, call := range fake.calls {
		if call[0] == "clean" || call[0] == "rm" {
			t.Fatalf("saved retirement ran %v", call)
		}
	}
}

func TestSavedRetirementRefusesEachUnmetCondition(t *testing.T) {
	t.Parallel()
	notAncestor := func(args []string) (string, bool, error) {
		if args[0] == "merge-base" {
			return "", true, errSavedBoom
		}
		return "", false, nil
	}
	cases := []struct {
		name   string
		change func(*RetireOptions, *retireEntryPorts, *savedFake, *savedRecorder)
		want   string
	}{
		{"owner", func(_ *RetireOptions, p *retireEntryPorts, _ *savedFake, _ *savedRecorder) {
			p.saved.checkCustody = func(context.Context, string, string, ListResult) (retireCustodyFence, error) {
				return retireCustodyFence{}, errSavedBoom
			}
		}, "saved retirement refused: the owner condition is not met"},
		{"remote owner check missing", func(o *RetireOptions, _ *retireEntryPorts, _ *savedFake, _ *savedRecorder) { o.RemoteOwnership = nil }, "authoritative remote owner check"},
		{"remote owner preflight", func(o *RetireOptions, _ *retireEntryPorts, _ *savedFake, _ *savedRecorder) {
			o.RemoteOwnership = func(context.Context, string) error { return errSavedBoom }
		}, "remote owner preflight"},
		{"head not on origin", func(_ *RetireOptions, p *retireEntryPorts, _ *savedFake, _ *savedRecorder) {
			p.remoteSHA = func(context.Context, string, string, string) (string, error) { return "", nil }
		}, "saved retirement refused: head aaaaaaaaaaaa is not saved remotely: origin has no branch topic; name a remote branch that contains it with --contained-in"},
		{"contained-in missing", func(o *RetireOptions, p *retireEntryPorts, _ *savedFake, _ *savedRecorder) {
			o.ContainedIn = "top"
			p.remoteSHA = func(context.Context, string, string, string) (string, error) { return "", nil }
		}, "origin has no branch top"},
		{"contained-in invalid", func(o *RetireOptions, _ *retireEntryPorts, _ *savedFake, _ *savedRecorder) {
			o.ContainedIn = "bad..name"
		}, "--contained-in \"bad..name\" is not a valid branch name"},
		{"remote unreadable", func(_ *RetireOptions, p *retireEntryPorts, _ *savedFake, _ *savedRecorder) {
			p.remoteSHA = func(context.Context, string, string, string) (string, error) { return "", errSavedBoom }
		}, "is not proven saved"},
		{"fetch fails", func(_ *RetireOptions, _ *retireEntryPorts, f *savedFake, _ *savedRecorder) {
			f.hook = func(args []string) (string, bool, error) {
				if args[0] == "fetch" {
					return "", true, errSavedBoom
				}
				return "", false, nil
			}
		}, "cannot fetch origin/topic"},
		{"head not contained", func(_ *RetireOptions, _ *retireEntryPorts, f *savedFake, _ *savedRecorder) { f.hook = notAncestor },
			"head aaaaaaaaaaaa is not contained in the freshly fetched origin/topic at bbbbbbbbbbbb; name a remote branch"},
		{"head not contained in named branch", func(o *RetireOptions, _ *retireEntryPorts, f *savedFake, _ *savedRecorder) {
			o.ContainedIn = "top"
			f.hook = notAncestor
		}, "is not contained in the freshly fetched origin/top at bbbbbbbbbbbb"},
		{"own stash", func(_ *RetireOptions, _ *retireEntryPorts, f *savedFake, _ *savedRecorder) {
			f.hook = func(args []string) (string, bool, error) {
				if args[0] == "stash" {
					return "WIP on other: x\nOn topic: parked", true, nil
				}
				return "", false, nil
			}
		}, "stash entry created from this worktree would be lost"},
		{"stash unreadable", func(_ *RetireOptions, _ *retireEntryPorts, f *savedFake, _ *savedRecorder) {
			f.hook = func(args []string) (string, bool, error) {
				if args[0] == "stash" {
					return "", true, errSavedBoom
				}
				return "", false, nil
			}
		}, "cannot list stash entries"},
		{"work log unreadable", func(_ *RetireOptions, p *retireEntryPorts, _ *savedFake, _ *savedRecorder) {
			p.readClaim = func(string, string) (workLogClaim, workLogProjection, error) {
				return workLogClaim{}, workLogProjection{}, errSavedBoom
			}
		}, "saved retirement refused: the work log is not readable"},
		{"claim mismatch", func(_ *RetireOptions, p *retireEntryPorts, _ *savedFake, _ *savedRecorder) {
			p.readClaim = func(string, string) (workLogClaim, workLogProjection, error) {
				return workLogClaim{Task: "other"}, workLogProjection{}, nil
			}
		}, "does not bind"},
		{"cache dirs unreadable", func(_ *RetireOptions, p *retireEntryPorts, _ *savedFake, _ *savedRecorder) {
			p.saved.cacheDirs = func() ([]string, error) { return nil, errSavedBoom }
		}, "injected saved failure"},
		{"tracked change", func(_ *RetireOptions, _ *retireEntryPorts, f *savedFake, _ *savedRecorder) {
			f.hook = func(args []string) (string, bool, error) {
				if args[0] == "diff" {
					return "a.go\x00b.go", true, nil
				}
				return "", false, nil
			}
		}, "the checkout has tracked changes: a.go, b.go"},
		{"untracked non-cache file", func(_ *RetireOptions, _ *retireEntryPorts, f *savedFake, _ *savedRecorder) {
			f.hook = func(args []string) (string, bool, error) {
				if args[0] == "ls-files" && args[2] != "--ignored" {
					return "z.txt\x00node_modules/x\x00a.txt", true, nil
				}
				return "", false, nil
			}
		}, "untracked or ignored files outside the cache directories: a.txt, node_modules/x, z.txt"},
		{"preserve combined", func(o *RetireOptions, _ *retireEntryPorts, _ *savedFake, _ *savedRecorder) { o.Preserve = "tag" }, "cannot be combined with --preserve"},
		{"inventory empty plan", func(o *RetireOptions, p *retireEntryPorts, _ *savedFake, _ *savedRecorder) {
			o.Apply = false
			p.inventory = func(context.Context, ListOptions) (ListOutcome, error) { return ListOutcome{}, nil }
		}, "exactly one managed repository"},
		{"projects root", func(_ *RetireOptions, p *retireEntryPorts, _ *savedFake, _ *savedRecorder) {
			p.absoluteRoot = func(string) (string, error) { return "", errSavedBoom }
		}, "injected saved failure"},
		{"no checkout and no receipt", func(_ *RetireOptions, p *retireEntryPorts, _ *savedFake, _ *savedRecorder) {
			p.inventory = func(context.Context, ListOptions) (ListOutcome, error) { return ListOutcome{}, nil }
		}, "no managed checkout or retirement receipt"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			options, ports, fake, recorder := retireSavedFixture(t)
			options.Apply = true
			tc.change(&options, &ports, fake, recorder)
			_, err := retireWithEntryPorts(context.Background(), options, ports)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
			if recorder.removed || recorder.sealed || recorder.pinned || len(recorder.caches) != 0 {
				t.Fatalf("a refused retirement mutated: %+v", recorder)
			}
		})
	}
}

func nth(n int, fail error) func() error {
	calls := 0
	return func() error {
		calls++
		if calls == n {
			return fail
		}
		return nil
	}
}

func TestSavedRetirementHonoursEveryBoundaryUnderTheLock(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		change func(*RetireOptions, *retireEntryPorts, *savedFake, *savedRecorder)
		want   string
	}{
		{"resolve", func(_ *RetireOptions, p *retireEntryPorts, _ *savedFake, _ *savedRecorder) {
			p.resolve = func(string) (wbhome.Resolution, error) { return wbhome.Resolution{}, errSavedBoom }
		}, "injected saved failure"},
		{"inventory", func(_ *RetireOptions, p *retireEntryPorts, _ *savedFake, _ *savedRecorder) {
			p.inventory = func(context.Context, ListOptions) (ListOutcome, error) { return ListOutcome{}, errSavedBoom }
		}, "injected saved failure"},
		{"prior receipt malformed", func(_ *RetireOptions, p *retireEntryPorts, _ *savedFake, _ *savedRecorder) {
			p.readReport = func(string) (RetireResult, error) { return RetireResult{}, errSavedBoom }
		}, "injected saved failure"},
		{"prior receipt conflicts", func(_ *RetireOptions, p *retireEntryPorts, _ *savedFake, _ *savedRecorder) {
			p.readReport = func(string) (RetireResult, error) { return RetireResult{Preserve: "branch"}, nil }
		}, "receipt conflicts with current checkout"},
		{"task lock", func(_ *RetireOptions, p *retireEntryPorts, _ *savedFake, _ *savedRecorder) {
			p.acquireTask = func(string, string) (*cleanupTaskHandle, error) { return nil, errSavedBoom }
		}, "acquire retirement task lock"},
		{"held task", func(_ *RetireOptions, p *retireEntryPorts, _ *savedFake, _ *savedRecorder) {
			p.validateTask = func(*cleanupTaskHandle) error { return errSavedBoom }
		}, "injected saved failure"},
		{"remote owner recheck", func(o *RetireOptions, _ *retireEntryPorts, _ *savedFake, _ *savedRecorder) {
			fail := nth(2, errSavedBoom)
			o.RemoteOwnership = func(context.Context, string) error { return fail() }
		}, "remote owner recheck"},
		{"open held checkout", func(_ *RetireOptions, p *retireEntryPorts, _ *savedFake, _ *savedRecorder) {
			p.openWorktree = func(*cleanupTaskHandle, CleanupResult) (*cleanupWorktreeHandle, error) { return nil, errSavedBoom }
		}, "injected saved failure"},
		{"validate held checkout", func(_ *RetireOptions, p *retireEntryPorts, _ *savedFake, _ *savedRecorder) {
			p.validateHeld = func(*cleanupWorktreeHandle) error { return errSavedBoom }
		}, "injected saved failure"},
		{"owner views", func(_ *RetireOptions, p *retireEntryPorts, _ *savedFake, _ *savedRecorder) {
			p.ownerViews = func(string) ([]OwnerView, error) { return nil, errSavedBoom }
		}, "injected saved failure"},
		{"custody under lock", func(_ *RetireOptions, p *retireEntryPorts, _ *savedFake, _ *savedRecorder) {
			fail := nth(2, errSavedBoom)
			p.saved.checkCustody = func(context.Context, string, string, ListResult) (retireCustodyFence, error) {
				return retireCustodyFence{mode: "legacy"}, fail()
			}
		}, "the owner condition is not met"},
		{"custody changed under lock", func(_ *RetireOptions, p *retireEntryPorts, _ *savedFake, _ *savedRecorder) {
			calls := 0
			p.saved.checkCustody = func(context.Context, string, string, ListResult) (retireCustodyFence, error) {
				calls++
				return retireCustodyFence{mode: "legacy", epoch: uint64(calls)}, nil
			}
		}, "custody changed while acquiring the checkout lock"},
		{"head moved", func(_ *RetireOptions, _ *retireEntryPorts, f *savedFake, _ *savedRecorder) {
			f.hook = func(args []string) (string, bool, error) {
				if args[0] == "rev-parse" && args[len(args)-1] != "FETCH_HEAD^{commit}" {
					return "moved", true, nil
				}
				return "", false, nil
			}
		}, "checkout HEAD changed"},
		{"branch moved", func(_ *RetireOptions, _ *retireEntryPorts, f *savedFake, _ *savedRecorder) {
			f.hook = func(args []string) (string, bool, error) {
				if args[0] == "branch" {
					return "other", true, nil
				}
				return "", false, nil
			}
		}, "checkout branch changed"},
		{"proof lost under lock", func(_ *RetireOptions, p *retireEntryPorts, _ *savedFake, _ *savedRecorder) {
			calls := 0
			p.remoteSHA = func(context.Context, string, string, string) (string, error) {
				calls++
				if calls == 2 {
					return "", nil
				}
				return strings.Repeat("b", 40), nil
			}
		}, "is not saved remotely"},
		{"stash appears under lock", func(_ *RetireOptions, _ *retireEntryPorts, f *savedFake, _ *savedRecorder) {
			calls := 0
			f.hook = func(args []string) (string, bool, error) {
				if args[0] == "stash" {
					calls++
					if calls == 2 {
						return "On topic: late", true, nil
					}
				}
				return "", false, nil
			}
		}, "stash entry created from this worktree"},
		{"checkout dirtied under lock", func(_ *RetireOptions, _ *retireEntryPorts, f *savedFake, _ *savedRecorder) {
			calls := 0
			f.hook = func(args []string) (string, bool, error) {
				if args[0] == "diff" {
					calls++
					if calls == 2 {
						return "late.go", true, nil
					}
				}
				return "", false, nil
			}
		}, "the checkout has tracked changes: late.go"},
		{"first receipt write", func(_ *RetireOptions, p *retireEntryPorts, _ *savedFake, _ *savedRecorder) {
			p.saved.writeReport = func(RetireResult) error { return errSavedBoom }
		}, "injected saved failure"},
		{"pin publish", func(o *RetireOptions, p *retireEntryPorts, _ *savedFake, _ *savedRecorder) {
			o.ContainedIn = "top"
			p.saved.publishPin = func(context.Context, *RetireResult) error { return errSavedBoom }
		}, "injected saved failure"},
		{"pinned receipt write", func(o *RetireOptions, p *retireEntryPorts, _ *savedFake, _ *savedRecorder) {
			o.ContainedIn = "top"
			fail := nth(2, errSavedBoom)
			p.saved.writeReport = func(RetireResult) error { return fail() }
		}, "injected saved failure"},
		{"sealed receipt write", func(_ *RetireOptions, p *retireEntryPorts, _ *savedFake, _ *savedRecorder) {
			fail := nth(2, errSavedBoom)
			p.saved.writeReport = func(RetireResult) error { return fail() }
		}, "injected saved failure"},
		{"interrupted after seal", func(o *RetireOptions, _ *retireEntryPorts, _ *savedFake, _ *savedRecorder) {
			o.afterPhase = func(phase string) error {
				if phase == "worklog_sealed" {
					return errSavedBoom
				}
				return nil
			}
		}, "injected saved failure"},
		{"remote owner final recheck", func(o *RetireOptions, _ *retireEntryPorts, _ *savedFake, _ *savedRecorder) {
			fail := nth(3, errSavedBoom)
			o.RemoteOwnership = func(context.Context, string) error { return fail() }
		}, "final recheck"},
		{"custody final", func(_ *RetireOptions, p *retireEntryPorts, _ *savedFake, _ *savedRecorder) {
			fail := nth(3, errSavedBoom)
			p.saved.checkCustody = func(context.Context, string, string, ListResult) (retireCustodyFence, error) {
				return retireCustodyFence{mode: "legacy"}, fail()
			}
		}, "the owner condition is not met"},
		{"custody changed before deletion", func(_ *RetireOptions, p *retireEntryPorts, _ *savedFake, _ *savedRecorder) {
			calls := 0
			p.saved.checkCustody = func(context.Context, string, string, ListResult) (retireCustodyFence, error) {
				calls++
				if calls == 3 {
					return retireCustodyFence{mode: "other"}, nil
				}
				return retireCustodyFence{mode: "legacy"}, nil
			}
		}, "custody changed before deletion"},
		{"cache verification", func(_ *RetireOptions, p *retireEntryPorts, _ *savedFake, _ *savedRecorder) {
			p.saved.verifyCaches = func(string, []string) error { return errSavedBoom }
		}, "injected saved failure"},
		{"cache verification under lock", func(_ *RetireOptions, p *retireEntryPorts, _ *savedFake, _ *savedRecorder) {
			fail := nth(2, errSavedBoom)
			p.saved.verifyCaches = func(string, []string) error { return fail() }
		}, "injected saved failure"},
		{"ignored file created after sealing", func(_ *RetireOptions, p *retireEntryPorts, f *savedFake, r *savedRecorder) {
			f.hook = func(args []string) (string, bool, error) {
				if args[0] == "ls-files" && r.sealed && args[2] != "--ignored" {
					return ".env", true, nil
				}
				return "", false, nil
			}
		}, "outside the cache directories: .env"},
		{"cache root holds a tracked file", func(_ *RetireOptions, _ *retireEntryPorts, f *savedFake, r *savedRecorder) {
			f.hook = func(args []string) (string, bool, error) {
				switch {
				case args[0] == "ls-files" && slices.Contains(args, "--directory"):
					return "node_modules/generated.js\x00", true, nil
				case args[0] == "ls-files" && args[len(args)-1] == "node_modules":
					return "node_modules/manifest.json\x00", true, nil
				}
				return "", false, nil
			}
		}, "cache directory node_modules holds tracked files, which would be lost: node_modules/manifest.json"},
		{"ignored listing fails", func(_ *RetireOptions, _ *retireEntryPorts, f *savedFake, _ *savedRecorder) {
			f.hook = func(args []string) (string, bool, error) {
				if args[0] == "ls-files" && slices.Contains(args, "--directory") {
					return "", true, errSavedBoom
				}
				return "", false, nil
			}
		}, "cannot inspect ignored files"},
		{"tracked listing fails", func(_ *RetireOptions, _ *retireEntryPorts, f *savedFake, _ *savedRecorder) {
			f.hook = func(args []string) (string, bool, error) {
				switch {
				case args[0] == "ls-files" && slices.Contains(args, "--directory"):
					return "node_modules/generated.js\x00", true, nil
				case args[0] == "ls-files" && args[len(args)-1] == "node_modules":
					return "", true, errSavedBoom
				}
				return "", false, nil
			}
		}, "cannot inspect tracked files in node_modules"},
		{"leading whitespace is kept", func(_ *RetireOptions, _ *retireEntryPorts, f *savedFake, _ *savedRecorder) {
			f.hook = func(args []string) (string, bool, error) {
				if args[0] == "ls-files" && slices.Contains(args, "--directory") {
					return " local/\x00", true, nil
				}
				if args[0] == "ls-files" && args[len(args)-1] == " local/" {
					return " local/notes.txt\x00", true, nil
				}
				return "", false, nil
			}
		}, "outside the cache directories:  local/notes.txt"},
		{"collapsed directory cannot be listed", func(_ *RetireOptions, _ *retireEntryPorts, f *savedFake, _ *savedRecorder) {
			f.hook = func(args []string) (string, bool, error) {
				if args[0] == "ls-files" && slices.Contains(args, "--directory") {
					return "local/\x00", true, nil
				}
				if args[0] == "ls-files" && args[len(args)-1] == "local/" {
					return "", true, errSavedBoom
				}
				return "", false, nil
			}
		}, "cannot inspect ignored files"},
		{"owner appended before deletion", func(_ *RetireOptions, p *retireEntryPorts, _ *savedFake, r *savedRecorder) {
			p.ownerViews = func(string) ([]OwnerView, error) {
				if r.sealed {
					return nil, errSavedBoom
				}
				return nil, nil
			}
		}, "injected saved failure"},
		{"proof lost at the destructive boundary", func(_ *RetireOptions, p *retireEntryPorts, _ *savedFake, r *savedRecorder) {
			p.remoteSHA = func(context.Context, string, string, string) (string, error) {
				if r.sealed {
					return "", nil
				}
				return strings.Repeat("b", 40), nil
			}
		}, "is not saved remotely"},
		{"stash at the destructive boundary", func(_ *RetireOptions, _ *retireEntryPorts, f *savedFake, r *savedRecorder) {
			f.hook = func(args []string) (string, bool, error) {
				if args[0] == "stash" && r.sealed {
					return "On topic: late", true, nil
				}
				return "", false, nil
			}
		}, "stash entry created from this worktree"},
		{"tracked change at the destructive boundary", func(_ *RetireOptions, _ *retireEntryPorts, f *savedFake, r *savedRecorder) {
			f.hook = func(args []string) (string, bool, error) {
				if args[0] == "diff" && r.sealed {
					return "late.go", true, nil
				}
				return "", false, nil
			}
		}, "the checkout has tracked changes: late.go"},
		{"force-push between observation and fetch", func(_ *RetireOptions, _ *retireEntryPorts, f *savedFake, _ *savedRecorder) {
			f.fetched = strings.Repeat("d", 40)
		}, "origin/topic moved while it was fetched: observed bbbbbbbbbbbb, fetched dddddddddddd"},
		{"fetched ref unresolvable", func(_ *RetireOptions, _ *retireEntryPorts, f *savedFake, _ *savedRecorder) {
			f.hook = func(args []string) (string, bool, error) {
				if args[0] == "rev-parse" && args[len(args)-1] == "FETCH_HEAD^{commit}" {
					return "", true, errSavedBoom
				}
				return "", false, nil
			}
		}, "cannot resolve the fetched origin/topic"},
		{"local removal", func(_ *RetireOptions, p *retireEntryPorts, _ *savedFake, _ *savedRecorder) {
			p.saved.finish = func(context.Context, *cleanupWorktreeHandle, *RetireResult, func(string) error) error {
				return errSavedBoom
			}
		}, "injected saved failure"},
		{"final receipt write", func(_ *RetireOptions, p *retireEntryPorts, _ *savedFake, _ *savedRecorder) {
			fail := nth(4, errSavedBoom)
			p.saved.writeReport = func(RetireResult) error { return fail() }
		}, "injected saved failure"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			options, ports, fake, recorder := retireSavedFixture(t)
			options.Apply = true
			tc.change(&options, &ports, fake, recorder)
			_, err := retireWithEntryPorts(context.Background(), options, ports)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestSavedRetirementResumesAPriorReceiptKeepingItsPinName(t *testing.T) {
	t.Parallel()
	options, ports, _, recorder := retireSavedFixture(t)
	options.Apply = true
	options.ContainedIn = "top"
	var first RetireResult
	ports.saved.finish = func(context.Context, *cleanupWorktreeHandle, *RetireResult, func(string) error) error {
		return errSavedBoom
	}
	first, _ = retireWithEntryPorts(context.Background(), options, ports)
	if first.Phase != "worklog_sealed" {
		t.Fatalf("interrupted receipt = %+v", first)
	}
	ports.readReport = func(string) (RetireResult, error) { return first, nil }
	later := options
	later.Now = func() time.Time { return time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC) }
	ports.saved.finish = func(_ context.Context, _ *cleanupWorktreeHandle, r *RetireResult, _ func(string) error) error {
		recorder.removed = true
		r.Phase = "complete"
		return nil
	}
	result, err := retireWithEntryPorts(context.Background(), later, ports)
	if err != nil || result.RetiredRef != first.RetiredRef || result.Phase != "complete" || !recorder.removed {
		t.Fatalf("result=%+v err=%v", result, err)
	}
}

func TestSavedRetirementWorkLogConditionAcceptsSealedOrCheckpointOnly(t *testing.T) {
	t.Parallel()
	head := strings.Repeat("a", 40)
	t.Run("already sealed at the head is left alone", func(t *testing.T) {
		t.Parallel()
		options, ports, _, recorder := retireSavedFixture(t)
		options.Apply = true
		recorder.terminal = &workLogTerminalRecord{FinalCommit: head}
		if _, err := retireWithEntryPorts(context.Background(), options, ports); err != nil || recorder.sealed || recorder.checkpt {
			t.Fatalf("err=%v recorder=%+v", err, recorder)
		}
	})
	t.Run("an immutable terminal at another commit falls back to the checkpoint and the receipt says so", func(t *testing.T) {
		t.Parallel()
		options, ports, _, recorder := retireSavedFixture(t)
		options.Apply = true
		recorder.terminal = &workLogTerminalRecord{FinalCommit: "older"}
		if _, err := retireWithEntryPorts(context.Background(), options, ports); err != nil || recorder.sealed || !recorder.checkpt || recorder.logProof != "checkpoint" {
			t.Fatalf("err=%v recorder=%+v", err, recorder)
		}
	})
	t.Run("unsealable log falls back to the pushed checkpoint", func(t *testing.T) {
		t.Parallel()
		options, ports, _, recorder := retireSavedFixture(t)
		options.Apply = true
		ports.saved.sealWorkLog = func(string, string, string) error { return errSavedBoom }
		if _, err := retireWithEntryPorts(context.Background(), options, ports); err != nil || !recorder.checkpt {
			t.Fatalf("err=%v recorder=%+v", err, recorder)
		}
	})
	t.Run("neither sealed nor checkpointed refuses naming both", func(t *testing.T) {
		t.Parallel()
		options, ports, _, recorder := retireSavedFixture(t)
		options.Apply = true
		ports.saved.readTerminal = func(string, string) (*workLogTerminalRecord, error) { return nil, errSavedBoom }
		ports.saved.sealWorkLog = func(string, string, string) error { return errors.New("seal refused") }
		ports.saved.checkpoint = func(context.Context, string, string, string) error { return errors.New("push refused") }
		_, err := retireWithEntryPorts(context.Background(), options, ports)
		if err == nil || !strings.Contains(err.Error(), "the work log is not sealed (seal refused) and was not pushed as the checkpoint ref (push refused)") || recorder.removed {
			t.Fatalf("err=%v recorder=%+v", err, recorder)
		}
	})
}

func TestSavedCleanProofSeparatesCacheDirectoriesFromRealWork(t *testing.T) {
	t.Parallel()
	run := func(untracked, ignored string) func(context.Context, string, ...string) (string, error) {
		return func(_ context.Context, _ string, args ...string) (string, error) {
			switch {
			case args[0] == "diff" || args[len(args)-2] == "--" || args[0] == "ls-files" && args[1] == "-v":
				return "", nil
			case strings.Contains(strings.Join(args, " "), "--ignored"):
				return ignored, nil
			}
			return untracked, nil
		}
	}
	roots, err := retireSavedCleanProof(context.Background(), run("", "a/node_modules/x.js\x00node_modules/y.js\x00dist/\x00.wb-worklog/e.json\x00.wb/local/z\x00.wb-worklog.json"), "/w", []string{"node_modules", "dist"})
	if err != nil || strings.Join(roots, ",") != "a/node_modules,dist,node_modules" {
		t.Fatalf("roots=%v err=%v", roots, err)
	}
	// A collapsed ignored directory is expanded: WB's own metadata passes and
	// anything else is named file by file.
	expanding := func(_ context.Context, _ string, args ...string) (string, error) {
		switch {
		case args[0] == "diff" || args[0] == "ls-files" && args[1] == "-v":
			return "", nil
		case args[len(args)-2] == "--" && args[len(args)-1] == ".wb/":
			return ".wb/local/state\x00", nil
		case args[len(args)-2] == "--" && args[len(args)-1] == "build/":
			return "build/out.js\x00build/map.js", nil
		case strings.Contains(strings.Join(args, " "), "--directory"):
			return ".wb/\x00dist/\x00build/", nil
		}
		return "", nil
	}
	if _, err := retireSavedCleanProof(context.Background(), expanding, "/w", []string{"dist"}); err == nil || !strings.Contains(err.Error(), "build/map.js, build/out.js") || strings.Contains(err.Error(), ".wb") {
		t.Fatalf("ignored non-cache directory = %v", err)
	}
	// A nested repository is an untracked directory entry: it blocks, never expands.
	if _, err := retireSavedCleanProof(context.Background(), run("nested/", ""), "/w", nil); err == nil || !strings.Contains(err.Error(), "nested/") {
		t.Fatalf("nested repository = %v", err)
	}
	// An expansion that is itself collapsed (a nested repository inside an ignored directory) blocks.
	nestedInside := func(_ context.Context, _ string, args ...string) (string, error) {
		switch {
		case args[0] == "diff" || args[0] == "ls-files" && args[1] == "-v":
			return "", nil
		case args[len(args)-2] == "--":
			return "vendor/repo/", nil
		case strings.Contains(strings.Join(args, " "), "--directory"):
			return "vendor/", nil
		}
		return "", nil
	}
	if _, err := retireSavedCleanProof(context.Background(), nestedInside, "/w", nil); err == nil || !strings.Contains(err.Error(), "vendor/repo/") {
		t.Fatalf("collapsed expansion = %v", err)
	}
	brokenExpansion := func(_ context.Context, _ string, args ...string) (string, error) {
		if args[len(args)-2] == "--" {
			return "", errSavedBoom
		}
		return expanding(context.Background(), "", args...)
	}
	if _, err := retireSavedCleanProof(context.Background(), brokenExpansion, "/w", []string{"dist"}); err == nil || !strings.Contains(err.Error(), "cannot inspect ignored files") {
		t.Fatalf("expansion failure = %v", err)
	}
	failing := func(_ context.Context, _ string, args ...string) (string, error) {
		if args[0] == "diff" {
			return "", errSavedBoom
		}
		return "", nil
	}
	if _, err := retireSavedCleanProof(context.Background(), failing, "/w", nil); err == nil || !strings.Contains(err.Error(), "cannot inspect tracked changes") {
		t.Fatalf("diff failure = %v", err)
	}
	listing := func(_ context.Context, _ string, args ...string) (string, error) {
		if args[0] == "ls-files" && args[1] != "-v" {
			return "", errSavedBoom
		}
		return "", nil
	}
	if _, err := retireSavedCleanProof(context.Background(), listing, "/w", nil); err == nil || !strings.Contains(err.Error(), "cannot inspect untracked files") {
		t.Fatalf("ls-files failure = %v", err)
	}
}

func TestRetireCacheRootFindsTheFirstCacheComponent(t *testing.T) {
	t.Parallel()
	caches := retireSavedCacheSet([]string{"node_modules", ".nx"})
	for path, want := range map[string]string{
		"node_modules/a":         "node_modules",
		"pkg/.nx/cache/":         "pkg/.nx",
		"a/node_modules/b/.nx/c": "a/node_modules",
		"src/main.go":            "",
		"node_modules_extra/x":   "",
	} {
		root, ok := retireCacheRoot(path, caches)
		if root != want || ok != (want != "") {
			t.Fatalf("retireCacheRoot(%q) = %q, %v; want %q", path, root, ok, want)
		}
	}
}

func writeSavedFile(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestRetireCacheDirsAcceptsRealDirectoriesAndDeletesNothing(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	for _, file := range []string{"node_modules/p/f", "pkg/dist/f", "a/b/c/dist/f"} {
		writeSavedFile(t, filepath.Join(root, file))
	}
	if err := retireCacheDirs(root, []string{"node_modules", "pkg/dist", "a/b/c/dist"}); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"node_modules/p/f", "pkg/dist/f", "a/b/c/dist/f"} {
		if _, err := os.Stat(filepath.Join(root, file)); err != nil {
			t.Fatalf("verification deleted %s: %v", file, err)
		}
	}
}

func TestRetireCacheDirsRefusesFilesAndLinksNamedLikeCaches(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	outside := t.TempDir()
	writeSavedFile(t, filepath.Join(root, "coverage"))
	writeSavedFile(t, filepath.Join(root, "pkg", "dist"))
	if err := os.Symlink(outside, filepath.Join(root, "node_modules")); err != nil {
		t.Fatal(err)
	}
	for _, relative := range []string{"coverage", "pkg/dist", "node_modules"} {
		err := retireCacheDirs(root, []string{relative})
		if err == nil || !strings.Contains(err.Error(), "untracked work and is not discarded") {
			t.Fatalf("%s = %v", relative, err)
		}
	}
}

func TestRetireCacheDirsRefusesASymlinkedAncestor(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	outside := t.TempDir()
	writeSavedFile(t, filepath.Join(outside, "node_modules", "precious"))
	if err := os.Symlink(outside, filepath.Join(root, "pkg")); err != nil {
		t.Fatal(err)
	}
	err := retireCacheDirs(root, []string{"pkg/node_modules"})
	if err == nil || !strings.Contains(err.Error(), "symlinked or non-directory ancestor") {
		t.Fatalf("swapped ancestor = %v", err)
	}
}

func TestRetireCacheDirsRefusesEscapesAndMissingEntries(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	for _, bad := range []string{"..", "../escape", "/abs", "."} {
		if err := retireCacheDirs(root, []string{bad}); err == nil || !strings.Contains(err.Error(), "outside the checkout") {
			t.Fatalf("%q = %v", bad, err)
		}
	}
	if err := retireCacheDirs(filepath.Join(root, "absent"), nil); err == nil {
		t.Fatal("a missing checkout was accepted")
	}
	writeSavedFile(t, filepath.Join(root, "blocked"))
	if err := retireCacheDirs(root, []string{"blocked/child"}); err == nil || !strings.Contains(err.Error(), "symlinked or non-directory ancestor") {
		t.Fatalf("file ancestor = %v", err)
	}
	if err := retireCacheDirs(root, []string{"missing"}); err == nil {
		t.Fatal("a vanished cache directory was accepted")
	}
}

func TestRetireGitRawKeepsLeadingWhitespaceAndLiteralPathspecs(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if out, err := exec.Command("git", "-C", root, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	writeSavedFile(t, filepath.Join(root, " lead", "f"))
	writeSavedFile(t, filepath.Join(root, "star1"))
	out, err := retireGitRaw(context.Background(), root, "ls-files", "--others", "-z")
	if err != nil || out != " lead/f\x00star1\x00" {
		t.Fatalf("raw listing = %q, %v", out, err)
	}
	if out, err := retireGitRaw(context.Background(), root, "ls-files", "--others", "-z", "--", "star*"); err != nil || out != "" {
		t.Fatalf("a glob matched with literal pathspecs: %q, %v", out, err)
	}
	if _, err := retireGitRaw(context.Background(), filepath.Join(root, "absent"), "status"); err == nil {
		t.Fatal("a git failure was ignored")
	}
}

func TestRetireSavedCheckStashMatchesOnlyThisBranch(t *testing.T) {
	t.Parallel()
	entry := ListResult{Branch: "topic", WorktreeDir: "/w"}
	for subject, refused := range map[string]bool{
		"WIP on topic: abc msg":      true,
		"On topic: named":            true,
		"WIP on topic-two: abc msg":  false,
		"On other: topic":            false,
		"":                           false,
		"WIP on other: x\nOn topic:": true,
	} {
		err := retireSavedCheckStash(context.Background(), func(context.Context, string, ...string) (string, error) { return subject, nil }, entry)
		if (err != nil) != refused {
			t.Fatalf("subject %q: err=%v refused=%v", subject, err, refused)
		}
	}
}

func TestRetirePushVerifiedCheckpointReadsTheRemoteRefBack(t *testing.T) {
	t.Parallel()
	ok := func(context.Context, PushRemoteCheckpointOptions) (RemoteCheckpointResult, error) {
		return RemoteCheckpointResult{Ref: "refs/wb/checkpoints/task"}, nil
	}
	seen := func(sha string, err error) func(context.Context, string, string, string) (string, error) {
		return func(context.Context, string, string, string) (string, error) { return sha, err }
	}
	if err := retirePushVerifiedCheckpointWith(context.Background(), "/w", "task", "h", ok, seen("h", nil)); err != nil {
		t.Fatal(err)
	}
	if err := retirePushVerifiedCheckpointWith(context.Background(), "/w", "task", "h", ok, seen("other", nil)); err == nil || !strings.Contains(err.Error(), "holds \"other\"") {
		t.Fatalf("mismatch = %v", err)
	}
	if err := retirePushVerifiedCheckpointWith(context.Background(), "/w", "task", "h", ok, seen("", errSavedBoom)); !errors.Is(err, errSavedBoom) {
		t.Fatalf("observe = %v", err)
	}
	bad := func(context.Context, PushRemoteCheckpointOptions) (RemoteCheckpointResult, error) {
		return RemoteCheckpointResult{}, errSavedBoom
	}
	if err := retirePushVerifiedCheckpointWith(context.Background(), "/w", "task", "h", bad, seen("h", nil)); !errors.Is(err, errSavedBoom) {
		t.Fatalf("push = %v", err)
	}
	if err := retirePushVerifiedCheckpoint(context.Background(), filepath.Join(t.TempDir(), "absent"), "task", strings.Repeat("a", 40)); err == nil {
		t.Fatal("a checkpoint push from a missing checkout succeeded")
	}
}

func TestProductionRetireSavedPortsAreWiredToTheRealBoundaries(t *testing.T) {
	t.Parallel()
	ports := productionRetireSavedPorts()
	result := RetireResult{Canonical: filepath.Join(t.TempDir(), "absent"), Preserve: worktreeretire.PreserveSaved, RetiredRef: "retired/20261129-t-aaaaaaaaaaaa", SourceSHA: strings.Repeat("a", 40)}
	if err := ports.publishPin(context.Background(), &result); err == nil {
		t.Fatal("pin publish against a missing repository succeeded")
	}
	for name, fn := range map[string]bool{"custody": ports.checkCustody != nil, "cache": ports.cacheDirs != nil, "verify": ports.verifyCaches != nil, "list": ports.listFiles != nil,
		"terminal": ports.readTerminal != nil, "seal": ports.sealWorkLog != nil, "checkpoint": ports.checkpoint != nil,
		"report": ports.writeReport != nil, "quarantine": ports.quarantine != nil, "restore": ports.restore != nil, "capture": ports.captureLocal != nil, "discard": ports.discard != nil, "finish": ports.finish != nil} {
		if !fn {
			t.Fatalf("%s port is unset", name)
		}
	}
}

//nolint:paralleltest // replaces the process-wide user config location
func TestConfiguredRetireCacheDirsReadsUserPolicyAndFallsBackToDefaults(t *testing.T) {
	configHome := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", configHome)
	got, err := configuredRetireCacheDirs()
	if err != nil || strings.Join(got, ",") != "node_modules,.nx,dist,coverage,.astro,.codegraph" {
		t.Fatalf("defaults = %v, %v", got, err)
	}
	mustWriteBranchConfig(t, filepath.Join(configHome, "wb", "worktrees.yaml"), "version: 1\nworktrees:\n  cache_dirs: [build, .cache]\n")
	got, err = configuredRetireCacheDirs()
	if err != nil || strings.Join(got, ",") != "build,.cache" {
		t.Fatalf("configured = %v, %v", got, err)
	}
	mustWriteBranchConfig(t, filepath.Join(configHome, "wb", "worktrees.yaml"), "version: 1\nworktrees:\n  branch_prefix: team/\n")
	if got, err = configuredRetireCacheDirs(); err != nil || len(got) != 6 {
		t.Fatalf("config without cache_dirs = %v, %v", got, err)
	}
	mustWriteBranchConfig(t, filepath.Join(configHome, "wb", "worktrees.yaml"), "version: 1\nworktrees:\n  cache_dirs: [a/b]\n")
	if _, err = configuredRetireCacheDirs(); err == nil {
		t.Fatal("an invalid cache_dirs entry was accepted")
	}
}

func TestSavedCustodyAcceptsAnExitedOwnerOnlyWhenAskedAndProven(t *testing.T) {
	t.Parallel()
	checkout := custodyTestCheckout()
	state := worktreecollab.State{Owner: "wbs-owner", OwnerEpoch: 3, Revision: 4}
	base := func(allow bool, exited func(string, string) (bool, error)) retireCustodyPorts {
		return retireCustodyPorts{
			resolve:  func(context.Context, string, string) (worktreecollab.Checkout, error) { return checkout, nil },
			load:     func(string, worktreecollab.Checkout) (worktreecollab.State, bool, error) { return state, true, nil },
			identity: func() AgentIdentity { return AgentIdentity{Registered: true, WBSessionID: "wbs-invoker"} },
			liveSession: func(string, string) error {
				return errors.New("owner is live")
			},
			allowExitedOwner: allow, ownerExited: exited,
		}
	}
	yes := func(string, string) (bool, error) { return true, nil }
	no := func(string, string) (bool, error) { return false, nil }
	fence, err := retireCheckCustodyWith(context.Background(), "/p", "/h", ListResult{}, base(true, yes))
	if err != nil || fence.mode != "collaboration" || fence.sessionID != "wbs-owner" || fence.epoch != 3 || fence.revision != 4 {
		t.Fatalf("exited owner = %+v, %v", fence, err)
	}
	if _, err := retireCheckCustodyWith(context.Background(), "/p", "/h", ListResult{}, base(false, yes)); err == nil || !strings.Contains(err.Error(), "requires the corroborated current owner wbs-owner; invoking session is wbs-invoker") {
		t.Fatalf("ordinary retirement accepted another owner: %v", err)
	}
	if _, err := retireCheckCustodyWith(context.Background(), "/p", "/h", ListResult{}, base(true, no)); err == nil || !strings.Contains(err.Error(), "requires the corroborated current owner") {
		t.Fatalf("a live owner was displaced: %v", err)
	}
	if _, err := retireCheckCustodyWith(context.Background(), "/p", "/h", ListResult{}, base(true, func(string, string) (bool, error) { return false, errSavedBoom })); err == nil || !strings.Contains(err.Error(), "retirement current owner session") {
		t.Fatalf("liveness failure = %v", err)
	}
	state.OwnerEpoch = 0
	if _, err := retireCheckCustodyWith(context.Background(), "/p", "/h", ListResult{}, base(true, yes)); err == nil || !strings.Contains(err.Error(), "no audited owner epoch") {
		t.Fatalf("unaudited owner = %v", err)
	}
}

func TestRetireSessionProvablyExitedNeedsExactlyOneGoneSession(t *testing.T) {
	t.Parallel()
	view := func(id, state string) session.View {
		return session.View{Record: session.Record{WBSessionID: id}, State: state}
	}
	list := func(views ...session.View) func(string) ([]session.View, error) {
		return func(string) ([]session.View, error) { return views, nil }
	}
	for name, tc := range map[string]struct {
		views []session.View
		want  bool
	}{
		"gone":      {[]session.View{view("a", session.StateGone), view("b", session.StateLive)}, true},
		"live":      {[]session.View{view("a", session.StateLive)}, false},
		"unknown":   {[]session.View{view("a", session.StateUnknown)}, false},
		"unlisted":  {[]session.View{view("b", session.StateGone)}, false},
		"ambiguous": {[]session.View{view("a", session.StateGone), view("a", session.StateGone)}, false},
	} {
		got, err := retireSessionProvablyExitedWith("/h", "a", list(tc.views...))
		if err != nil || got != tc.want {
			t.Fatalf("%s = %v, %v", name, got, err)
		}
	}
	if _, err := retireSessionProvablyExitedWith("/h", "a", func(string) ([]session.View, error) { return nil, errSavedBoom }); !errors.Is(err, errSavedBoom) {
		t.Fatalf("list failure = %v", err)
	}
	if got, err := retireSessionProvablyExited(t.TempDir(), "a"); err != nil || got {
		t.Fatalf("empty registry = %v, %v", got, err)
	}
}

func TestCorroborateSavedReceiptBindsEveryIdentityField(t *testing.T) {
	t.Parallel()
	planned := RetireResult{Preserve: "saved", Task: "t", Repository: "a/b", Worktree: "/w", Canonical: "/c", WorktreesRoot: "/r", Branch: "x",
		SourceSHA: "s", SavedProofRef: "refs/heads/x", ClaimID: "c", EffortID: "e", RunID: "r", PinTagRef: "refs/tags/retired/p", Phase: "planned"}
	if err := corroborateSavedReceipt(planned, planned); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*RetireResult){
		"preserve": func(r *RetireResult) { r.Preserve = "tag" }, "complete": func(r *RetireResult) { r.Phase = "complete" },
		"task": func(r *RetireResult) { r.Task = "o" }, "repository": func(r *RetireResult) { r.Repository = "o" },
		"worktree": func(r *RetireResult) { r.Worktree = "o" }, "canonical": func(r *RetireResult) { r.Canonical = "o" },
		"root": func(r *RetireResult) { r.WorktreesRoot = "o" }, "branch": func(r *RetireResult) { r.Branch = "o" },
		"source": func(r *RetireResult) { r.SourceSHA = "o" }, "proof": func(r *RetireResult) { r.SavedProofRef = "o" },
		"claim": func(r *RetireResult) { r.ClaimID = "o" }, "effort": func(r *RetireResult) { r.EffortID = "o" },
		"run": func(r *RetireResult) { r.RunID = "o" }, "pin": func(r *RetireResult) { r.PinTagRef = "" },
	} {
		prior := planned
		mutate(&prior)
		if err := corroborateSavedReceipt(prior, planned); err == nil {
			t.Fatalf("%s mismatch accepted", name)
		}
	}
}

func TestSavedOptionsNormalizeContainedInAndRefusePreserve(t *testing.T) {
	t.Parallel()
	got, err := normalizeRetireOptions(RetireOptions{Task: "t", ContainedIn: " origin/stack-top "})
	if err != nil || !got.Saved || got.ContainedIn != "stack-top" || got.Preserve != "saved" {
		t.Fatalf("normalized = %+v, %v", got, err)
	}
	if _, err := normalizeRetireOptions(RetireOptions{Task: "t", Saved: true, Preserve: "branch"}); err == nil || !strings.Contains(err.Error(), "cannot be combined with --preserve") {
		t.Fatalf("saved+preserve = %v", err)
	}
}

func TestSavedRemovedResumeFinishesOnlyTheLocalBranch(t *testing.T) {
	t.Parallel()
	build := func(t *testing.T) (string, RetireOptions, retireRemovedPorts, RetireResult) {
		home, options, ports, result := retireRemovedFixture(t)
		sha := strings.Repeat("a", 40)
		result = RetireResult{Version: 1, Task: "task", Repository: "acme/app", Branch: "topic", Preserve: "saved", SourceSHA: sha,
			Canonical: result.Canonical, Worktree: result.Worktree, WorktreesRoot: result.WorktreesRoot,
			RetiredRef: "retired/20261129-task-aaaaaaaaaaaa", ClaimID: "claim", EffortID: "effort", RunID: "run",
			Phase: "worklog_sealed", SavedProofRef: "refs/heads/topic", SavedProofSHA: strings.Repeat("b", 40)}
		result.ReportPath = retireReportPath(home, result)
		if err := os.MkdirAll(filepath.Dir(result.ReportPath), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(result.ReportPath, []byte("held"), 0o600); err != nil {
			t.Fatal(err)
		}
		ports.readReport = func(string) (RetireResult, error) { return result, nil }
		ports.validateSavedClaim = func(string, RetireResult) error { return nil }
		ports.remote.RemoteSHA = func(context.Context, string, string, string) (string, error) { return sha, nil }
		ports.archivePlan = func(context.Context, string, RetiredArchiveInspector) (RetiredArchivePlan, error) {
			return RetiredArchivePlan{}, errors.New("a saved resume must not consult the archive")
		}
		return home, options, ports, result
	}
	home, options, ports, _ := build(t)
	var written []string
	ports.writeReport = func(r RetireResult) error { written = append(written, r.Phase); return nil }
	deleted := false
	ports.deleteBranch = func(context.Context, *canonicalRepository, RetireResult) error { deleted = true; return nil }
	result, err := retireResumeRemovedWithPorts(context.Background(), home, options, ports)
	if err != nil || result.Phase != "complete" || !deleted || strings.Join(written, ",") != "complete" {
		t.Fatalf("result=%+v err=%v deleted=%v written=%v", result, err, deleted, written)
	}
	boom := errSavedBoom
	for name, change := range map[string]func(*retireRemovedPorts){
		"claim": func(p *retireRemovedPorts) { p.validateSavedClaim = func(string, RetireResult) error { return boom } },
		"task lock": func(p *retireRemovedPorts) {
			p.acquireTask = func(string, string) (*cleanupTaskHandle, error) { return nil, boom }
		},
		"held task":    func(p *retireRemovedPorts) { p.validateTask = func(*cleanupTaskHandle) error { return boom } },
		"still exists": func(p *retireRemovedPorts) { p.lstat = func(string) (os.FileInfo, error) { return nil, nil } },
		"registry": func(p *retireRemovedPorts) {
			p.git = func(context.Context, string, ...string) (string, error) { return "", boom }
		},
		"registered": func(*retireRemovedPorts) {},
		"canonical": func(p *retireRemovedPorts) {
			p.openCanonical = func(string) (*canonicalRepository, error) { return nil, boom }
		},
		"branch probe": func(p *retireRemovedPorts) {
			p.branchExists = func(context.Context, string, string) (bool, error) { return false, boom }
		},
		"branch moved": func(p *retireRemovedPorts) {
			p.git = func(_ context.Context, _ string, args ...string) (string, error) {
				if args[0] == "rev-parse" {
					return "moved", nil
				}
				return "", nil
			}
		},
		"branch delete": func(p *retireRemovedPorts) {
			p.deleteBranch = func(context.Context, *canonicalRepository, RetireResult) error { return boom }
		},
		"receipt write": func(p *retireRemovedPorts) { p.writeReport = func(RetireResult) error { return boom } },
	} {
		loopHome, options, ports, result := build(t)
		if name == "registered" {
			ports.git = func(_ context.Context, _ string, args ...string) (string, error) {
				return "worktree " + result.Worktree + "\n", nil
			}
		} else {
			change(&ports)
		}
		if _, err := retireResumeRemovedWithPorts(context.Background(), loopHome, options, ports); err == nil {
			t.Fatalf("%s: resume succeeded", name)
		}
	}
	// A branch already gone needs no deletion.
	home, options, ports, _ = build(t)
	ports.branchExists = func(context.Context, string, string) (bool, error) { return false, nil }
	ports.writeReport = func(RetireResult) error { return nil }
	ports.deleteBranch = func(context.Context, *canonicalRepository, RetireResult) error {
		return errors.New("deleted a missing branch")
	}
	if result, err := retireResumeRemovedWithPorts(context.Background(), home, options, ports); err != nil || result.Phase != "complete" {
		t.Fatalf("missing branch = %+v, %v", result, err)
	}
}

func TestSavedRetirementCustodyWiringRefusesAMissingCheckout(t *testing.T) {
	t.Parallel()
	_, err := retireCheckSavedCustody(context.Background(), t.TempDir(), t.TempDir(), ListResult{WorktreeDir: filepath.Join(t.TempDir(), "absent")})
	if err == nil || !strings.Contains(err.Error(), "retirement custody checkout") {
		t.Fatalf("custody on a missing checkout = %v", err)
	}
}

func TestCleanNamesTheSavedRetirementCommandWhenTheHeadIsOnOrigin(t *testing.T) {
	t.Parallel()
	sha := strings.Repeat("a", 40)
	base := ListResult{Task: "stack", Repository: "acme/app", Branch: "lane", HeadSHA: sha, RemoteHeadSHA: sha, Clean: true,
		OpenPullRequest: &PullRequest{URL: "https://example.test/pr/1"}}
	want := "wb worktree retire stack --filter acme/app --saved --apply"
	open := classifyForGC(base, GCOptions{SessionFreshness: DisableSessionFreshness}, time.Now())
	if open.Class != GCClassOpenPR || open.Eligible || open.SanctionedCommand != want || !strings.Contains(open.Reason, "its head is saved on origin/lane") {
		t.Fatalf("open pull request row = %+v", open)
	}
	unmerged := base
	unmerged.OpenPullRequest = nil
	row := classifyForGC(unmerged, GCOptions{SessionFreshness: DisableSessionFreshness}, time.Now())
	if row.Class != GCClassUnmerged || row.Eligible || row.SanctionedCommand != want {
		t.Fatalf("unmerged row = %+v", row)
	}
	for name, mutate := range map[string]func(*ListResult){
		"head ahead of origin": func(r *ListResult) { r.RemoteHeadSHA = strings.Repeat("b", 40) },
		"no remote branch":     func(r *ListResult) { r.RemoteHeadSHA = "" },
	} {
		other := unmerged
		mutate(&other)
		if got := classifyForGC(other, GCOptions{SessionFreshness: DisableSessionFreshness}, time.Now()); strings.Contains(got.SanctionedCommand, "--saved") {
			t.Fatalf("%s: offered %q", name, got.SanctionedCommand)
		}
	}
}

func TestSavedRemovedClaimBindsTheReceiptToItsImmutableClaim(t *testing.T) {
	t.Parallel()
	result := RetireResult{Task: "t", Repository: "a/b", Branch: "x", ClaimID: "c", EffortID: "e", RunID: "r", Worktree: "/w", SourceSHA: "s", SavedLogProof: "terminal"}
	claim := workLogClaim{Task: "t", Repository: "a/b", Branch: "x", ClaimID: "c", EffortID: "e", RunID: "r", Worktree: "/w/"}
	ports := func(c workLogClaim, terminal workLogTerminalRecord, terminalErr error) retireSavedClaimPorts {
		return retireSavedClaimPorts{
			openRun: func(string, string, string, bool) (*os.File, string, error) {
				file, err := os.Open(os.DevNull)
				return file, "", err
			},
			readClaim:    func(*os.File, string) (workLogClaim, error) { return c, nil },
			readTerminal: func(*os.File, string) (workLogTerminalRecord, error) { return terminal, terminalErr },
		}
	}
	if err := retireValidateSavedRemovedClaimWith("/h", result, ports(claim, workLogTerminalRecord{FinalCommit: "s"}, nil)); err != nil {
		t.Fatalf("sealed at the saved head = %v", err)
	}
	if err := retireValidateSavedRemovedClaimWith("/h", result, ports(claim, workLogTerminalRecord{}, os.ErrNotExist)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a terminal-authorized receipt needs its terminal: %v", err)
	}
	checkpointed := result
	checkpointed.SavedLogProof = "checkpoint"
	for name, terminal := range map[string]struct {
		record workLogTerminalRecord
		err    error
	}{"no terminal": {workLogTerminalRecord{}, os.ErrNotExist}, "older immutable terminal": {workLogTerminalRecord{FinalCommit: "older"}, nil}} {
		if err := retireValidateSavedRemovedClaimWith("/h", checkpointed, ports(claim, terminal.record, terminal.err)); err != nil {
			t.Fatalf("checkpoint alternative with %s: %v", name, err)
		}
	}
	if err := retireValidateSavedRemovedClaimWith("/h", result, ports(claim, workLogTerminalRecord{FinalCommit: "other"}, nil)); err == nil || !strings.Contains(err.Error(), "immutable Work Log terminal") {
		t.Fatalf("terminal at another commit = %v", err)
	}
	if err := retireValidateSavedRemovedClaimWith("/h", result, ports(claim, workLogTerminalRecord{}, errSavedBoom)); !errors.Is(err, errSavedBoom) {
		t.Fatalf("terminal unreadable = %v", err)
	}
	other := claim
	other.Branch = "y"
	if err := retireValidateSavedRemovedClaimWith("/h", result, ports(other, workLogTerminalRecord{}, nil)); err == nil || !strings.Contains(err.Error(), "immutable Work Log claim") {
		t.Fatalf("claim mismatch = %v", err)
	}
	failing := ports(claim, workLogTerminalRecord{}, nil)
	failing.openRun = func(string, string, string, bool) (*os.File, string, error) { return nil, "", errSavedBoom }
	if err := retireValidateSavedRemovedClaimWith("/h", result, failing); !errors.Is(err, errSavedBoom) {
		t.Fatalf("run unreadable = %v", err)
	}
	unreadable := ports(claim, workLogTerminalRecord{}, nil)
	unreadable.readClaim = func(*os.File, string) (workLogClaim, error) { return workLogClaim{}, errSavedBoom }
	if err := retireValidateSavedRemovedClaimWith("/h", result, unreadable); !errors.Is(err, errSavedBoom) {
		t.Fatalf("claim unreadable = %v", err)
	}
	if err := retireValidateSavedRemovedClaim(t.TempDir(), result); err == nil {
		t.Fatal("a home with no Work Log validated a receipt")
	}
}

func TestSavedRemovedResumeRenewsTheSaveBeforeDeletingTheLocalBranch(t *testing.T) {
	t.Parallel()
	sha := strings.Repeat("a", 40)
	setup := func(t *testing.T) (string, RetireOptions, retireRemovedPorts, *bool) {
		home, options, ports, result := retireRemovedFixture(t)
		result = RetireResult{Version: 1, Task: "task", Repository: "acme/app", Branch: "topic", Preserve: "saved", SourceSHA: sha,
			Canonical: result.Canonical, Worktree: result.Worktree, WorktreesRoot: result.WorktreesRoot,
			RetiredRef: "retired/20261129-task-aaaaaaaaaaaa", ClaimID: "claim", EffortID: "effort", RunID: "run",
			Phase: "worklog_sealed", SavedProofRef: "refs/heads/topic", SavedProofSHA: strings.Repeat("b", 40),
			PinTagRef: "refs/tags/retired/20261129-task-aaaaaaaaaaaa", SavedLogProof: "terminal"}
		result.ReportPath = retireReportPath(home, result)
		if err := os.MkdirAll(filepath.Dir(result.ReportPath), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(result.ReportPath, []byte("held"), 0o600); err != nil {
			t.Fatal(err)
		}
		deleted := false
		ports.readReport = func(string) (RetireResult, error) { return result, nil }
		ports.validateSavedClaim = func(string, RetireResult) error { return nil }
		ports.writeReport = func(RetireResult) error { return nil }
		ports.deleteBranch = func(context.Context, *canonicalRepository, RetireResult) error { deleted = true; return nil }
		return home, options, ports, &deleted
	}
	remoteAt := func(refs map[string]string) func(context.Context, string, string, string) (string, error) {
		return func(_ context.Context, _, _, ref string) (string, error) { return refs[ref], nil }
	}
	pin, checkpoint, branch := "refs/tags/retired/20261129-task-aaaaaaaaaaaa", "refs/wb/checkpoints/task", "refs/heads/topic"
	for name, tc := range map[string]struct {
		refs    map[string]string
		fetched string
		want    string
	}{
		"pin intact":                    {map[string]string{pin: sha}, "", ""},
		"checkpoint intact":             {map[string]string{checkpoint: sha}, "", ""},
		"saving branch still contains":  {map[string]string{branch: sha}, "", ""},
		"nothing left on origin":        {map[string]string{}, "", "is not saved remotely"},
		"pin moved and branch deleted":  {map[string]string{pin: strings.Repeat("c", 40)}, "", "is not saved remotely"},
		"saving branch force-pushed":    {map[string]string{branch: strings.Repeat("c", 40)}, strings.Repeat("c", 40), "is not contained in the freshly fetched origin/topic"},
		"force-push between the probes": {map[string]string{branch: sha}, strings.Repeat("c", 40), "moved while it was fetched"},
	} {
		home, options, ports, deleted := setup(t)
		ports.remote.RemoteSHA = remoteAt(tc.refs)
		ports.git = func(_ context.Context, _ string, args ...string) (string, error) {
			switch {
			case args[0] == "merge-base" && tc.want != "":
				return "", errSavedBoom
			case args[0] == "rev-parse" && args[len(args)-1] == "FETCH_HEAD^{commit}" && tc.fetched != "":
				return tc.fetched, nil
			case args[0] == "rev-parse":
				return sha, nil
			}
			return "", nil
		}
		_, err := retireResumeRemovedWithPorts(context.Background(), home, options, ports)
		if tc.want == "" && (err != nil || !*deleted) || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want) || *deleted) {
			t.Fatalf("%s: err=%v deleted=%v", name, err, *deleted)
		}
	}
	home, options, ports, deleted := setup(t)
	options.RemoteOwnership = nil
	if _, err := retireResumeRemovedWithPorts(context.Background(), home, options, ports); err == nil || !strings.Contains(err.Error(), "authoritative remote owner check") || *deleted {
		t.Fatalf("missing ownership check = %v", err)
	}
	options.RemoteOwnership = func(context.Context, string) error { return errSavedBoom }
	if _, err := retireResumeRemovedWithPorts(context.Background(), home, options, ports); err == nil || !strings.Contains(err.Error(), "remote owner recheck") || *deleted {
		t.Fatalf("failing ownership check = %v", err)
	}
}

func TestSavedLegacyCustodyFailsClosedWithoutPositiveOwnerEvidence(t *testing.T) {
	t.Parallel()
	mine := AgentIdentity{PID: 4242}
	owner := func(pid int, status string) OwnerView {
		return OwnerView{OwnerRegistration: OwnerRegistration{PID: pid}, PIDStatus: status}
	}
	for name, tc := range map[string]struct {
		owners   []OwnerView
		identity AgentIdentity
		want     string
	}{
		"invoking process":        {[]OwnerView{owner(4242, "active")}, mine, ""},
		"orphaned owner":          {[]OwnerView{owner(7, "orphaned")}, mine, ""},
		"invoking and orphaned":   {[]OwnerView{owner(4242, "active"), owner(7, "orphaned")}, mine, ""},
		"no owner on record":      {nil, mine, "no owner is on record"},
		"unknown liveness":        {[]OwnerView{owner(7, "unknown")}, mine, `owner PID 7 is "unknown"`},
		"another active owner":    {[]OwnerView{owner(7, "active")}, mine, `owner PID 7 is "active"`},
		"orphan beside an active": {[]OwnerView{owner(7, "orphaned"), owner(8, "active")}, mine, `owner PID 8 is "active"`},
		"unidentified invoker":    {[]OwnerView{owner(0, "active")}, AgentIdentity{}, `owner PID 0 is "active"`},
	} {
		fence, err := retireSavedLegacyCustody(ListResult{Owners: tc.owners}, tc.identity)
		if tc.want == "" && (err != nil || fence.mode != "legacy") || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Fatalf("%s: fence=%+v err=%v", name, fence, err)
		}
	}
	// Saved mode routes absent collaboration state to the fail-closed rule;
	// the ordinary mode keeps the historical fallback.
	ports := retireCustodyPorts{
		resolve: func(context.Context, string, string) (worktreecollab.Checkout, error) {
			return custodyTestCheckout(), nil
		},
		load: func(string, worktreecollab.Checkout) (worktreecollab.State, bool, error) {
			return worktreecollab.State{}, false, nil
		},
		identity: func() AgentIdentity { return mine },
	}
	if _, err := retireCheckCustodyWith(context.Background(), "/p", "/h", ListResult{}, ports); err != nil {
		t.Fatalf("ordinary legacy retirement changed: %v", err)
	}
	ports.allowExitedOwner = true
	if _, err := retireCheckCustodyWith(context.Background(), "/p", "/h", ListResult{}, ports); err == nil || !strings.Contains(err.Error(), "no owner is on record") {
		t.Fatalf("saved legacy retirement = %v", err)
	}
}

func TestNormalizeRetireOptionsRejectsAnExternalPreserveSaved(t *testing.T) {
	t.Parallel()
	if _, err := normalizeRetireOptions(RetireOptions{Task: "t", Preserve: "saved"}); err == nil || err.Error() != "--preserve saved is not an option: use --saved to retire a checkout whose work is saved remotely" {
		t.Fatalf("external preserve saved = %v", err)
	}
	if _, err := normalizeRetireOptions(RetireOptions{Task: "t", Preserve: "saved", Saved: true}); err == nil || !strings.Contains(err.Error(), "cannot be combined with --preserve") {
		t.Fatalf("combined = %v", err)
	}
	got, err := normalizeRetireOptions(RetireOptions{Task: "t", Saved: true})
	if err != nil || got.Preserve != "saved" {
		t.Fatalf("internal mode = %+v, %v", got, err)
	}
}

func TestRetireBranchNotCheckedOutRefusesAnyRegisteredCheckout(t *testing.T) {
	t.Parallel()
	listing := "worktree /canon\nHEAD aaa\nbranch refs/heads/main\n\nworktree /elsewhere\nHEAD bbb\nbranch refs/heads/topic\n"
	run := func(out string, err error) func(context.Context, string, ...string) (string, error) {
		return func(_ context.Context, _ string, args ...string) (string, error) {
			if strings.Join(args, " ") != "worktree list --porcelain" {
				t.Fatalf("unexpected git %v", args)
			}
			return out, err
		}
	}
	if err := retireBranchNotCheckedOut(context.Background(), run(listing, nil), "/canon", "topic"); err == nil || !strings.Contains(err.Error(), "branch topic is checked out at /elsewhere") {
		t.Fatalf("held elsewhere = %v", err)
	}
	if err := retireBranchNotCheckedOut(context.Background(), run(listing, nil), "/canon", "main"); err == nil || !strings.Contains(err.Error(), "checked out at /canon") {
		t.Fatalf("held by the canonical clone = %v", err)
	}
	if err := retireBranchNotCheckedOut(context.Background(), run(listing, nil), "/canon", "other"); err != nil {
		t.Fatalf("unused branch = %v", err)
	}
	if err := retireBranchNotCheckedOut(context.Background(), run("", errSavedBoom), "/canon", "topic"); !errors.Is(err, errSavedBoom) {
		t.Fatalf("listing failure = %v", err)
	}
}

func TestSavedFinishLocalDeletesTheBranchOnlyWhenNoCheckoutHoldsIt(t *testing.T) {
	t.Parallel()
	if err := retireSavedFinishLocal(context.Background(), nil, &RetireResult{Canonical: filepath.Join(t.TempDir(), "absent")}, nil); err == nil {
		t.Fatal("an unopenable repository was accepted")
	}
	listing := func(branch string) func(context.Context, string, ...string) (string, error) {
		return func(context.Context, string, ...string) (string, error) {
			return "worktree /w\nbranch refs/heads/" + branch + "\n", nil
		}
	}
	build := func(deleted *bool, fail string) retireLocalRemovalPorts {
		failing := func(stage string) error {
			if fail == stage {
				return errSavedBoom
			}
			return nil
		}
		return retireLocalRemovalPorts{
			openCanonical: func(string) (*canonicalRepository, error) { return &canonicalRepository{}, failing("canonical") },
			deleteBranch: func(context.Context, *canonicalRepository, RetireResult) error {
				*deleted = true
				return failing("delete")
			},
			removeParent: func(*cleanupWorktreeHandle) error { return failing("parent") },
		}
	}
	for name, tc := range map[string]struct {
		fail, branch string
		after        func(string) error
		want         string
		deleted      bool
	}{
		"success":              {"", "other", nil, "", true},
		"phase hook":           {"", "other", func(phase string) error { return errors.New("hook " + phase) }, "hook worktree_removed", false},
		"held elsewhere":       {"", "topic", func(string) error { return nil }, "branch topic is checked out at /w", false},
		"canonical unopenable": {"canonical", "other", nil, "injected saved failure", false},
		"delete fails":         {"delete", "other", nil, "injected saved failure", true},
		"parent fails":         {"parent", "other", nil, "injected saved failure", true},
	} {
		deleted := false
		result := RetireResult{Branch: "topic", Canonical: "/c"}
		err := retireSavedFinishLocalWith(context.Background(), nil, &result, tc.after, build(&deleted, tc.fail), listing(tc.branch))
		if tc.want == "" && (err != nil || result.Phase != "complete") || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) || deleted != tc.deleted {
			t.Fatalf("%s: err=%v phase=%q deleted=%v", name, err, result.Phase, deleted)
		}
	}
}

func TestSavedResumeValidatesTheWorkLogAlternativeAndRefusesABranchHeldElsewhere(t *testing.T) {
	t.Parallel()
	sha := strings.Repeat("a", 40)
	pin, checkpoint := "refs/tags/retired/20261129-task-aaaaaaaaaaaa", "refs/wb/checkpoints/task"
	run := func(t *testing.T, logProof string, refs map[string]string, listing string) (error, bool) {
		home, options, ports, result := retireRemovedFixture(t)
		result = RetireResult{Version: 1, Task: "task", Repository: "acme/app", Branch: "topic", Preserve: "saved", SourceSHA: sha,
			Canonical: result.Canonical, Worktree: result.Worktree, WorktreesRoot: result.WorktreesRoot,
			RetiredRef: "retired/20261129-task-aaaaaaaaaaaa", ClaimID: "claim", EffortID: "effort", RunID: "run",
			Phase: "worklog_sealed", SavedProofRef: "refs/heads/topic", SavedProofSHA: strings.Repeat("b", 40),
			PinTagRef: pin, SavedLogProof: logProof}
		result.ReportPath = retireReportPath(home, result)
		if err := os.MkdirAll(filepath.Dir(result.ReportPath), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(result.ReportPath, []byte("held"), 0o600); err != nil {
			t.Fatal(err)
		}
		deleted := false
		ports.readReport = func(string) (RetireResult, error) { return result, nil }
		ports.validateSavedClaim = func(string, RetireResult) error { return nil }
		ports.writeReport = func(RetireResult) error { return nil }
		ports.deleteBranch = func(context.Context, *canonicalRepository, RetireResult) error { deleted = true; return nil }
		ports.remote.RemoteSHA = func(_ context.Context, _, _, ref string) (string, error) { return refs[ref], nil }
		ports.git = func(_ context.Context, _ string, args ...string) (string, error) {
			if args[0] == "worktree" {
				return listing, nil
			}
			return sha, nil
		}
		_, err := retireResumeRemovedWithPorts(context.Background(), home, options, ports)
		return err, deleted
	}
	held := "worktree /other\nHEAD aaa\nbranch refs/heads/topic\n"
	for name, tc := range map[string]struct {
		proof   string
		refs    map[string]string
		listing string
		want    string
	}{
		"terminal alternative with the pin":         {"terminal", map[string]string{pin: sha}, "", ""},
		"checkpoint alternative with its ref":       {"checkpoint", map[string]string{checkpoint: sha}, "", ""},
		"checkpoint alternative and a pin":          {"checkpoint", map[string]string{checkpoint: sha, pin: sha}, "", ""},
		"checkpoint alternative whose ref vanished": {"checkpoint", map[string]string{pin: sha}, "", "checkpoint ref refs/wb/checkpoints/task no longer holds"},
		"branch checked out elsewhere":              {"terminal", map[string]string{pin: sha}, held, "branch topic is checked out at /other"},
	} {
		err, deleted := run(t, tc.proof, tc.refs, tc.listing)
		if tc.want == "" && (err != nil || !deleted) || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want) || deleted) {
			t.Fatalf("%s: err=%v deleted=%v", name, err, deleted)
		}
	}
}

func TestCustodyFenceNoticesAnOwnerAppendedBetweenObservations(t *testing.T) {
	t.Parallel()
	mine := AgentIdentity{PID: 4242}
	at := time.Date(2026, 11, 29, 8, 0, 0, 0, time.UTC)
	mineOwner := OwnerView{OwnerRegistration: OwnerRegistration{PID: 4242, At: at}, PIDStatus: "active"}
	exited := OwnerView{OwnerRegistration: OwnerRegistration{PID: 7, At: at}, PIDStatus: "orphaned"}
	before, err := retireSavedLegacyCustody(ListResult{Owners: []OwnerView{mineOwner}}, mine)
	if err != nil {
		t.Fatal(err)
	}
	same, _ := retireSavedLegacyCustody(ListResult{Owners: []OwnerView{mineOwner}}, mine)
	appended, _ := retireSavedLegacyCustody(ListResult{Owners: []OwnerView{mineOwner, exited}}, mine)
	if !before.same(same) || before.same(appended) {
		t.Fatalf("fences: before=%+v same=%+v appended=%+v", before, same, appended)
	}
}

func TestSavedResumeRefusesAnUnnameableCheckpointAndProductionBranchHeldReportsGitFailures(t *testing.T) {
	t.Parallel()
	err := retireSavedResumeProof(context.Background(), RetireResult{Task: "not a ref", SavedLogProof: "checkpoint"}, retireRemovedPorts{})
	if err == nil || !strings.Contains(err.Error(), "not a safe Git ref segment") {
		t.Fatalf("unnameable checkpoint = %v", err)
	}
}

func TestSavedRetirementQuarantinesProvesAgainAndOnlyThenDeletes(t *testing.T) {
	t.Parallel()
	options, ports, fake, recorder := retireSavedFixture(t)
	options.Apply = true
	var order []string
	options.afterPhase = func(phase string) error { order = append(order, phase); return nil }
	ports.saved.quarantine = func(*cleanupWorktreeHandle) (string, error) {
		order = append(order, "quarantine")
		return ".wb-retiring-app", nil
	}
	ports.saved.captureLocal = func(source, destination string) (string, error) {
		order = append(order, "capture")
		if !strings.HasSuffix(source, filepath.Join(".wb-retiring-app", ".wb", "local")) || !strings.HasSuffix(destination, ".local") {
			t.Fatalf("capture %s -> %s", source, destination)
		}
		return "abc123", nil
	}
	ports.saved.discard = func(context.Context, *cleanupWorktreeHandle, string, string) error {
		order = append(order, "discard")
		return nil
	}
	result, err := retireWithEntryPorts(context.Background(), options, ports)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(order, ","); got != "worklog_sealed,quarantine_ready,quarantine,capture,discard" {
		t.Fatalf("order = %s", got)
	}
	if result.LocalLogDigest != "abc123" || !strings.HasSuffix(result.LocalLogDir, ".local") || result.Phase != "complete" || recorder.restored {
		t.Fatalf("result = %+v restored=%v", result, recorder.restored)
	}
	listed := 0
	for _, call := range fake.calls {
		if call[0] == "ls-files" && call[1] == "-v" {
			listed++
		}
	}
	if listed != 4 {
		t.Fatalf("the index flags were listed %d times, want once per proof (4)", listed)
	}
}

func TestSavedRetirementRefusesAndRestoresWhenTheQuarantinedCheckoutFailsItsProof(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		change  func(*retireEntryPorts, *savedFake, *savedRecorder)
		restore error
		want    string
	}{
		{"late ignored file", func(_ *retireEntryPorts, f *savedFake, r *savedRecorder) {
			f.hook = func(args []string) (string, bool, error) {
				if args[0] == "ls-files" && slices.Contains(args, "--directory") && r.quarantined {
					return ".env\x00", true, nil
				}
				return "", false, nil
			}
		}, nil, "outside the cache directories: .env"},
		{"moved head", func(_ *retireEntryPorts, f *savedFake, r *savedRecorder) {
			f.hook = func(args []string) (string, bool, error) {
				if args[0] == "rev-parse" && args[len(args)-1] != "FETCH_HEAD^{commit}" && r.quarantined {
					return "moved", true, nil
				}
				return "", false, nil
			}
		}, nil, "the quarantined checkout is not at"},
		{"head unreadable", func(_ *retireEntryPorts, f *savedFake, r *savedRecorder) {
			f.hook = func(args []string) (string, bool, error) {
				if args[0] == "rev-parse" && args[len(args)-1] != "FETCH_HEAD^{commit}" && r.quarantined {
					return "", true, errSavedBoom
				}
				return "", false, nil
			}
		}, nil, "the quarantined checkout is not at"},
		{"local log cannot be copied", func(p *retireEntryPorts, _ *savedFake, _ *savedRecorder) {
			p.saved.captureLocal = func(string, string) (string, error) { return "", errSavedBoom }
		}, nil, "cannot preserve the local Work Log"},
		{"receipt cannot be written", func(p *retireEntryPorts, _ *savedFake, r *savedRecorder) {
			p.saved.writeReport = func(RetireResult) error {
				if r.quarantined {
					return errSavedBoom
				}
				return nil
			}
		}, nil, "injected saved failure"},
		{"restore fails", func(p *retireEntryPorts, _ *savedFake, _ *savedRecorder) {
			p.saved.captureLocal = func(string, string) (string, error) { return "", errSavedBoom }
		}, errors.New("rename refused"), "the checkout is left in quarantine at .wb-retiring-app (restore failed: rename refused)"},
	}
	for _, tc := range cases {
		options, ports, fake, recorder := retireSavedFixture(t)
		options.Apply = true
		tc.change(&ports, fake, recorder)
		restoreErr := tc.restore
		ports.saved.restore = func(*cleanupWorktreeHandle, string) error { recorder.restored = true; return restoreErr }
		_, err := retireWithEntryPorts(context.Background(), options, ports)
		if err == nil || !strings.Contains(err.Error(), tc.want) || !recorder.restored || recorder.removed {
			t.Fatalf("%s: err=%v restored=%v removed=%v", tc.name, err, recorder.restored, recorder.removed)
		}
	}
}

func TestSavedRetirementLeavesTheCheckoutAloneWhenItCannotBeQuarantinedOrDiscarded(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		change func(*RetireOptions, *retireEntryPorts)
		want   string
	}{
		"hook before the move": {func(o *RetireOptions, _ *retireEntryPorts) {
			o.afterPhase = func(phase string) error {
				if phase == "quarantine_ready" {
					return errSavedBoom
				}
				return nil
			}
		}, "injected saved failure"},
		"directory swapped for an impostor": {func(_ *RetireOptions, p *retireEntryPorts) {
			p.saved.quarantine = func(*cleanupWorktreeHandle) (string, error) {
				return "", errors.New("changed after inspection; refusing mutation")
			}
		}, "refusing mutation"},
		"discard fails": {func(_ *RetireOptions, p *retireEntryPorts) {
			p.saved.discard = func(context.Context, *cleanupWorktreeHandle, string, string) error { return errSavedBoom }
		}, "discard the proven checkout in quarantine at .wb-retiring-app"},
	} {
		options, ports, _, recorder := retireSavedFixture(t)
		options.Apply = true
		tc.change(&options, &ports)
		_, err := retireWithEntryPorts(context.Background(), options, ports)
		if err == nil || !strings.Contains(err.Error(), tc.want) || recorder.removed || recorder.restored {
			t.Fatalf("%s: err=%v removed=%v restored=%v", name, err, recorder.removed, recorder.restored)
		}
	}
}

func TestSavedCleanProofRefusesIndexFlagsThatHideChanges(t *testing.T) {
	t.Parallel()
	run := func(flags string, err error) func(context.Context, string, ...string) (string, error) {
		return func(_ context.Context, _ string, args ...string) (string, error) {
			if args[0] == "ls-files" && args[1] == "-v" {
				return flags, err
			}
			return "", nil
		}
	}
	if _, err := retireSavedCleanProof(context.Background(), run("H a.go\x00H b.go\x00", nil), "/w", nil); err != nil {
		t.Fatalf("ordinary entries = %v", err)
	}
	for name, flags := range map[string]string{"assume-unchanged": "H a.go\x00h hidden.go\x00", "skip-worktree": "S sparse.go\x00"} {
		_, err := retireSavedCleanProof(context.Background(), run(flags, nil), "/w", nil)
		if err == nil || !strings.Contains(err.Error(), "the index hides changes (assume-unchanged or skip-worktree) for: ") {
			t.Fatalf("%s = %v", name, err)
		}
	}
	if _, err := retireSavedCleanProof(context.Background(), run("", errSavedBoom), "/w", nil); err == nil || !strings.Contains(err.Error(), "cannot inspect index flags") {
		t.Fatalf("listing failure = %v", err)
	}
}

func savedHeldCheckout(t *testing.T) (*cleanupWorktreeHandle, string) {
	t.Helper()
	parentPath := t.TempDir()
	worktreePath := filepath.Join(parentPath, "app")
	if err := os.Mkdir(worktreePath, 0o755); err != nil {
		t.Fatal(err)
	}
	parent, err := openAbsoluteDirectoryNoFollow(parentPath, false)
	if err != nil {
		t.Fatal(err)
	}
	worktree, err := openAbsoluteDirectoryNoFollow(worktreePath, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = parent.Close(); _ = worktree.Close() })
	return &cleanupWorktreeHandle{parent: parent, parentPath: parentPath, worktree: worktree, worktreePath: worktreePath}, parentPath
}

func TestRetireQuarantineMovesOnlyTheHeldDirectoryAndRestoresIt(t *testing.T) {
	t.Parallel()
	held, parentPath := savedHeldCheckout(t)
	writeSavedFile(t, filepath.Join(held.worktreePath, "keep"))
	name, err := retireQuarantineCheckout(held)
	if err != nil || !strings.HasPrefix(name, ".wb-retiring-app-") {
		t.Fatalf("quarantine = %q, %v", name, err)
	}
	if _, err := os.Stat(held.worktreePath); !os.IsNotExist(err) {
		t.Fatalf("the checkout path still exists: %v", err)
	}
	if _, err := os.Stat(filepath.Join(parentPath, name, "keep")); err != nil {
		t.Fatalf("the content did not move with it: %v", err)
	}
	if err := retireRestoreCheckout(held, name); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(held.worktreePath, "keep")); err != nil {
		t.Fatalf("restore lost the content: %v", err)
	}
	// An impostor at the path (another directory, same name) is refused and
	// left exactly where it is.
	if err := os.Rename(held.worktreePath, filepath.Join(parentPath, "original")); err != nil {
		t.Fatal(err)
	}
	writeSavedFile(t, filepath.Join(held.worktreePath, "impostor"))
	if _, err := retireQuarantineCheckout(held); err == nil || !strings.Contains(err.Error(), "changed after inspection") {
		t.Fatalf("impostor = %v", err)
	}
	if _, err := os.Stat(filepath.Join(held.worktreePath, "impostor")); err != nil {
		t.Fatalf("the impostor was moved or deleted: %v", err)
	}
}

func TestRetireCaptureLocalLogCopiesAndDigestsTheJournalAndPrompts(t *testing.T) {
	t.Parallel()
	source := filepath.Join(t.TempDir(), "local")
	writeSavedFile(t, filepath.Join(source, "journal", "events.jsonl"))
	writeSavedFile(t, filepath.Join(source, "prompts", "steer-1.md"))
	destination := filepath.Join(t.TempDir(), "copy")
	digest, err := retireCaptureLocalLog(source, destination)
	if err != nil || len(digest) != 64 {
		t.Fatalf("capture = %q, %v", digest, err)
	}
	for _, file := range []string{"journal/events.jsonl", "prompts/steer-1.md"} {
		if _, err := os.Stat(filepath.Join(destination, file)); err != nil {
			t.Fatalf("%s was not copied: %v", file, err)
		}
	}
	again, err := retireCaptureLocalLog(source, filepath.Join(t.TempDir(), "again"))
	if err != nil || again != digest {
		t.Fatalf("the digest is not stable: %q vs %q (%v)", again, digest, err)
	}
	if none, err := retireCaptureLocalLog(filepath.Join(t.TempDir(), "absent"), destination); err != nil || none != "" {
		t.Fatalf("a checkout without a local log = %q, %v", none, err)
	}
	if err := os.Symlink(source, filepath.Join(source, "link")); err != nil {
		t.Fatal(err)
	}
	if _, err := retireCaptureLocalLog(source, filepath.Join(t.TempDir(), "refused")); err == nil {
		t.Fatal("a symlink in the local log was followed")
	}
}

func TestRetireDiscardQuarantinedRemovesTheTreeWithoutFollowingLinks(t *testing.T) {
	t.Parallel()
	held, parentPath := savedHeldCheckout(t)
	outside := t.TempDir()
	writeSavedFile(t, filepath.Join(outside, "keep"))
	writeSavedFile(t, filepath.Join(held.worktreePath, "a", "b", "f"))
	if err := os.Symlink(outside, filepath.Join(held.worktreePath, "a", "link")); err != nil {
		t.Fatal(err)
	}
	// The prune after the removal fails here (no repository), after the tree is gone.
	if err := retireDiscardQuarantined(context.Background(), held, "app", filepath.Join(t.TempDir(), "absent")); err == nil {
		t.Fatal("a failing prune was ignored")
	}
	if _, err := os.Lstat(filepath.Join(parentPath, "app")); !os.IsNotExist(err) {
		t.Fatalf("the tree remains: %v", err)
	}
	if _, err := os.Stat(filepath.Join(outside, "keep")); err != nil {
		t.Fatalf("a link was followed: %v", err)
	}
	if err := retireDiscardQuarantined(context.Background(), held, "missing", "/c"); err == nil {
		t.Fatal("a missing quarantine was ignored")
	}
	if os.Geteuid() == 0 {
		return
	}
	writeSavedFile(t, filepath.Join(parentPath, "locked", "inner", "f"))
	if err := os.Chmod(filepath.Join(parentPath, "locked", "inner"), 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(parentPath, "locked", "inner"), 0o755) })
	if err := retireRemoveTreeAt(held.parent, "locked"); err == nil {
		t.Fatal("an undeletable entry was ignored")
	}
}
