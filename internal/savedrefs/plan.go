package savedrefs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/sneat-dev/wb/internal/wbhome"
	"github.com/sneat-dev/wb/internal/worktreebranches"
	"github.com/sneat-dev/wb/internal/worktreelayout"
	"github.com/sneat-dev/wb/internal/worktreeretire"
	"github.com/sneat-dev/wb/internal/worktrees"
)

type Options struct {
	Root, Repo, Archive, Restore, Branch, Target, Plan, Release string
	Apply                                                       bool
	auto                                                        bool
	expected                                                    string
	task                                                        string
}
type Result struct {
	Plan      string         `json:"plan,omitempty"`
	Archive   string         `json:"archive,omitempty"`
	Recovery  string         `json:"recovery,omitempty"`
	TargetSHA string         `json:"target_sha,omitempty"`
	Rows      []Row          `json:"rows"`
	Manifest  []Tip          `json:"manifest,omitempty"`
	Totals    map[string]int `json:"totals"`
}

func (r Result) String() string {
	var b strings.Builder
	for _, row := range r.Rows {
		fmt.Fprintf(&b, "%s %s@%s current=%s local=%s generation=%d handoff=%s task=%s run=%s claim=%s owner=%s %s %s recovery=%s\n", row.Repository, row.Ref, row.SHA, row.Current, row.LocalSHA, row.Generation, row.HandoffID, row.Task, row.Run, row.Claim, row.Owner, row.Outcome, row.Reason, row.Recovery)
	}
	fmt.Fprintf(&b, "totals=%v target=%s archive=%s recovery=%s plan=%s", r.Totals, r.TargetSHA, r.Archive, r.Recovery, r.Plan)
	return b.String()
}

type operations struct {
	release   func(string, worktreeretire.ReportSnapshot, bool) (bool, error)
	temp      func(string, string) (string, error)
	git       gitRun
	observe   func(context.Context, string, string, gitRun) (evidence, error)
	preflight func(context.Context, string, worktrees.RetiredArchiveInspector) (worktrees.RetiredArchivePlan, error)
}

func Run(ctx context.Context, o Options) (Result, error) {
	return run(ctx, o, operations{worktreeretire.HandoffReleased, os.MkdirTemp, isolatedGit(ctx), observe, worktrees.PlanRetiredArchivePreflight})
}

func validRepo(repo string) bool {
	owner, name, _ := strings.Cut(repo, "/")
	return worktreelayout.ValidSafeSegment(owner) && worktreelayout.ValidRepositorySegment(name)
}

func manifest(path string) ([]Tip, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	const limit = 256 * 1024
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	var tips []Tip
	if err != nil || len(b) > limit || json.Unmarshal(b, &tips) != nil || len(tips) == 0 || len(tips) > 256 {
		return nil, errors.New("archive requires a JSON array of 1–256 exact saved identities (maximum 256 KiB)")
	}
	return tips, nil
}

func selectRows(rows []Row, tips []Tip) ([]Row, error) {
	var selected []Row
	for _, tip := range tips {
		matches := 0
		for _, r := range rows {
			if r.Tip == tip {
				matches++
				selected = append(selected, r)
			}
		}
		if matches != 1 || slices.Index(tips, tip) != len(selected)-1 {
			return nil, fmt.Errorf("require exactly one saved receipt for %s@%s", tip.Ref, tip.SHA)
		}
	}
	return selected, nil
}

var receiptID = regexp.MustCompile("^[0-9a-f]{64}$")

func run(ctx context.Context, o Options, ops operations) (result Result, err error) {
	if !validRepo(o.Repo) || (o.Archive != "" && o.Restore != "") || o.Branch != "" && o.Restore == "" || (o.Archive != "" || o.Restore != "") && o.Target != "" || o.Apply && o.Plan == "" || o.Restore != "" && !receiptID.MatchString(o.Restore) {
		return result, errors.New("use --repo owner/repo with at most one of --archive <manifest>, --restore <digest> [--branch <name>] or --target <branch>. Apply requires --plan")
	}
	home, err := wbhome.Root(o.Root)
	if err != nil {
		return result, err
	}
	if o.Release != "" {
		if o.Archive != "" || o.Restore != "" || o.Target != "" {
			return result, errors.New("release a handoff separately from any remote operation")
		}
		rows, err := inventory(home, o.Repo, "")
		if err != nil {
			return result, err
		}
		for _, r := range rows {
			if r.HandoffID != o.Release || !r.bound {
				continue
			}
			result.Plan = digest([]string{"release-handoff", o.Repo, r.HandoffID})
			r.Outcome, r.Reason = "release", "acknowledge receiver completion locally, keep origin unchanged"
			if o.Apply {
				if result.Plan != o.Plan {
					return result, errors.New("handoff plan mismatch")
				}
				if _, err := ops.release(home, r.handoffReceipt, true); err != nil {
					return result, err
				}
				r.Outcome = "released"
			}
			result.Rows = []Row{r}
			result.Totals = map[string]int{r.Outcome: 1}
			return result, nil
		}
		return result, errors.New("no matching bound handoff, review saved receipts")
	}
	o.Root = filepath.Dir(home)
	var a receipt
	if o.Archive != "" || o.Restore != "" {
		p, err := ops.preflight(ctx, o.Repo, nil)
		if err != nil {
			return result, err
		}
		if p.Outcome != "planned" || p.ArchiveRepository == o.Repo || !validRepo(p.ArchiveRepository) {
			return result, fmt.Errorf("%s: %s. Configure a separate accessible private destination and check wb branch archive-target --repo %s", p.ArchiveRepository, p.Refusal, o.Repo)
		}
		result.Archive = p.ArchiveRepository
	}
	if o.Restore != "" {
		if err = record(home, o.Restore, &a, false); err != nil || digest(a) != o.Restore || a.Source != o.Repo || a.Archive != result.Archive {
			return result, errors.New("missing or mismatched private recovery receipt")
		}
		result.Recovery = o.Restore
		for _, t := range a.Tips {
			r := Row{Tip: t, bound: true}
			if o.Branch == "" || r.branch() == o.Branch {
				result.Rows = append(result.Rows, r)
			}
		}
		if len(result.Rows) == 0 {
			return result, errors.New("branch not in recovery receipt")
		}
	} else {
		result.Rows, err = inventory(home, o.Repo, o.task)
		if err != nil {
			return result, err
		}
		if o.Archive != "" {
			tips, err := manifest(o.Archive)
			if err != nil {
				return result, err
			}
			result.Rows, err = selectRows(result.Rows, tips)
			if err != nil {
				return result, err
			}
		}
	}
	if o.auto && o.Target != "" {
		result.Rows = slices.DeleteFunc(result.Rows, func(r Row) bool { return r.Base != o.Target })
	}
	result.Totals = map[string]int{}
	if len(result.Rows) == 0 {
		return result, nil
	}
	defer func() {
		for _, r := range result.Rows {
			result.Totals[r.Outcome]++
		}
	}()
	root, err := ops.temp("", "wb-saved-*")
	if err != nil {
		return result, err
	}
	defer func() { _ = os.RemoveAll(root) }()
	err = execute(ctx, o, ops, home, root, &result, a)
	return result, err
}

func (r *Row) classify(e evidence, restore bool, guardErr error) {
	name := r.branch()
	r.Current = e.heads[name]
	r.Outcome = "blocked"
	switch {
	case !r.bound:
		r.Reason = "missing or ambiguous sealed run"
	case e.base == "":
		r.Reason = "origin unavailable"
	case r.Current == "" && !restore:
		r.Outcome, r.Reason = "absent", "origin absent, no landing inferred"
	case restore && r.Current != "":
		r.Reason = "restore never overwrites an existing ref"
	case r.handoff:
		r.Outcome, r.Reason = "handed_off", "held for receiving owner"
	case r.held:
		r.Reason = "ref held by another saved handoff"
	case !restore && r.Current != r.SHA:
		r.Reason = "origin moved or name reused"
	case guardErr != nil:
		r.Reason = guardErr.Error()
	case worktreebranches.IsProtectedBranch(name, e.base, r.Base) || strings.HasPrefix(name, "retired/"):
		r.Reason = "protected or base branch"
	case e.holds[name] != "":
		r.Reason = e.holds[name]
	case e.tasks[r.Task] != "":
		r.Reason = e.tasks[r.Task]
	default:
		r.Outcome, r.Reason = "candidate", "exact unclaimed head"
	}
}
