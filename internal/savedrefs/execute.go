package savedrefs

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"

	"github.com/sneat-dev/wb/internal/worktreeproof"
	"github.com/sneat-dev/wb/internal/worktrees"
)

func execute(ctx context.Context, o Options, ops operations, home, root string, result *Result, a receipt) error {
	e, guardErr := ops.observe(ctx, o.Root, o.Repo, ops.git)
	if e.base == "" {
		for i := range result.Rows {
			result.Rows[i].classify(e, false, guardErr)
		}
		return guardErr
	}
	restore := o.Restore != ""
	dir := root
	var err error
	if restore {
		dir, err = verify(ops.git, root, a)
		if err != nil {
			return err
		}
	} else if o.Archive == "" {
		if o.Target == "" {
			o.Target = e.base
		}
		result.TargetSHA = e.heads[o.Target]
	}
	var selected []Tip
	seen := map[string]bool{}
	for i := range result.Rows {
		r := &result.Rows[i]
		r.classify(e, restore, guardErr)
		if !restore {
			var prior receipt
			err = record(home, "attempt-"+digest(r.Tip), &prior, false)
			if err == nil {
				r.Recovery = prior.Commit
				if r.Outcome == "absent" {
					r.Outcome, r.Reason = "landed", "leased retirement observed"
					if prior.Archive != "" {
						r.Outcome = "archived"
					}
				} else {
					r.Outcome, r.Reason = "blocked", "prior attempt, inspect recovery and any recreated ref"
				}
			} else if !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		if r.Outcome != "candidate" {
			continue
		}
		if r.Ref != "refs/heads/"+r.branch() || !worktreeproof.IsGitObjectID(r.SHA) || !worktrees.ValidBranchName(r.branch()) || r.Repository != o.Repo || seen[r.Ref] || r.branch() == o.Target {
			r.Outcome, r.Reason = "blocked", "invalid, duplicate or target ref"
			continue
		}
		seen[r.Ref] = true
		switch {
		case restore:
			r.Outcome, r.Reason = "restore", "verified recovery, destination absent"
		case o.Archive != "":
			r.Outcome, r.Reason = "archive", "preserve exact history privately before removal"
		default:
			if result.TargetSHA == "" || r.Base != o.Target && o.Target != e.base {
				r.Outcome, r.Reason = "blocked", "target missing or outside this integration"
				continue
			}
			if dir == root {
				dir, err = initBare(ops.git, root, "landed")
				if err != nil {
					return err
				}
				if _, err = ops.git(dir, "", "fetch", "--no-tags", github(o.Repo), result.TargetSHA); err != nil {
					return err
				}
			}
			if _, err = ops.git(dir, "", "merge-base", "--is-ancestor", r.SHA, result.TargetSHA); err != nil {
				r.Outcome, r.Reason = "blocked", "landing unproved, review for private archive or handoff"
				result.Manifest = append(result.Manifest, r.Tip)
				continue
			}
			r.Outcome, r.Reason = "retire", "contained in "+o.Target+" at "+result.TargetSHA
		}
		selected = append(selected, r.Tip)
	}
	if len(selected) == 0 {
		return nil
	}
	result.Plan = digest([]any{o.Repo, o.Target, result.TargetSHA, result.Archive, o.Restore, selected})
	if o.auto && (o.expected == "" || o.expected == result.TargetSHA) {
		o.Apply, o.Plan = true, result.Plan
	}
	if !o.Apply {
		return nil
	}
	if o.Plan != result.Plan {
		return errors.New("saved plan changed, review a new preview")
	}
	if o.Archive != "" {
		a = receipt{Source: o.Repo, Archive: result.Archive, Tips: selected}
		if err = upload(ops.git, root, &a); err != nil {
			return err
		}
		dir, err = verify(ops.git, root, a)
		if err != nil {
			return err
		}
		result.Recovery = digest(a)
		if err = record(home, result.Recovery, &a, true); err != nil {
			return err
		}
	}
	return apply(ctx, o, ops, home, dir, result, selected)
}

func apply(ctx context.Context, o Options, ops operations, home, dir string, result *Result, selected []Tip) error {
	restore := o.Restore != ""
	if result.Archive != "" {
		p, err := ops.preflight(ctx, o.Repo, nil)
		if err != nil || p.Outcome != "planned" || p.ArchiveRepository != result.Archive {
			return errors.New("archive target changed, check wb branch archive-target")
		}
	}
	if !restore {
		rows, err := inventory(home, o.Repo, o.task)
		if err != nil {
			return err
		}
		current, err := selectRows(rows, selected)
		if err != nil {
			return err
		}
		for _, r := range current {
			if !r.bound || r.handoff {
				return errors.New("saved claim changed")
			}
		}
	}
	fresh, err := ops.observe(ctx, o.Root, o.Repo, ops.git)
	if err != nil {
		return err
	}
	if result.TargetSHA != "" && fresh.heads[o.Target] != result.TargetSHA {
		return errors.New("landing target changed")
	}
	var ready []Tip
	for i := range result.Rows {
		r := &result.Rows[i]
		if !slices.Contains(selected, r.Tip) {
			continue
		}
		r.classify(fresh, restore, nil)
		r.Recovery = result.Recovery
		if r.Outcome != "candidate" {
			continue
		}
		if !restore {
			marker := receipt{Source: o.Repo, Archive: result.Archive, Commit: result.Recovery, Tips: []Tip{r.Tip}}
			if err = record(home, "attempt-"+digest(r.Tip), &marker, true); err != nil {
				return err
			}
		}
		ready = append(ready, r.Tip)
		r.Outcome, r.Reason = "blocked", "mutation unconfirmed, check origin before retry"
	}
	if len(ready) == 0 {
		return nil
	}
	pushErr := push(ops.git, dir, o.Repo, ready, restore)
	final, err := ops.observe(ctx, o.Root, o.Repo, ops.git)
	if err != nil {
		return fmt.Errorf("verify final origin inventory: %w", err)
	}
	for i := range result.Rows {
		r := &result.Rows[i]
		r.Current = final.heads[r.branch()]
		if !slices.Contains(ready, r.Tip) {
			continue
		}
		switch {
		case restore && r.Current == r.SHA:
			r.Outcome = "restored"
		case !restore && r.Current == "" && result.Recovery != "":
			r.Outcome = "archived"
		case !restore && r.Current == "":
			r.Outcome = "landed"
		default:
			continue
		}
		r.Reason = "verified on origin"
	}
	return pushErr
}
