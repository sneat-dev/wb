package worktrees

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"

	"github.com/sneat-dev/wb/internal/console"
)

// Lane-cut landing (spec/features/lane-cut, REQ lane-cleanup): a work branch
// is never merged itself. It landed through lane evidence only when, exactly,
// (a) its local and origin heads are the work head its last cut recorded,
// (b) that lane is history of origin's default branch, and (c) the lane
// entered history as the second parent of a merge whose diff against its
// first parent is the lane's own diff. No content-containment judgement is
// made, and lane evidence never replaces an explicit --absorbed-by result.

// inspectLaneCuts applies the lane-cut landing rule. Evidence it cannot read
// proves nothing: the row is kept and says why, and the sweep goes on.
func (i *lifecycleInspection) inspectLaneCuts() {
	if err := i.laneCutEvidence(); err != nil {
		i.result.LaneCutRejection = "lane cut evidence unreadable: " + err.Error()
	}
}

// laneCutEvidence reads the worktree's recorded cuts, lists which of its
// lanes are still on origin at their recorded SHA, and, when nothing else
// proved the head landed, applies the exact rule to the last cut.
func (i *lifecycleInspection) laneCutEvidence() error {
	events, err := readLocalEvents(i.worktree)
	if err != nil {
		return nil //nolint:nilerr // an unreadable journal is reported by the Work Log checks; it only means no lane evidence
	}
	cuts := laneCutsIn(events)
	if len(cuts) == 0 || i.result.Task == "" {
		return nil
	}
	recorded := map[string]string{}
	for _, cut := range cuts {
		recorded[cut.Lane] = cut.LaneSHA
	}
	prefix := "refs/heads/lane/" + i.result.Task + "/"
	raw, err := git(i.ctx, i.canonical, "ls-remote", "origin", prefix+"*")
	if err != nil {
		return err
	}
	for _, line := range strings.Split(strings.TrimSpace(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && strings.EqualFold(recorded[strings.TrimPrefix(fields[1], "refs/heads/")], fields[0]) {
			i.result.LaneBranches = append(i.result.LaneBranches, LaneCut{Lane: strings.TrimPrefix(fields[1], "refs/heads/"), LaneSHA: fields[0]})
		}
	}
	if i.result.IntegratedAtOrigin || i.absorbedBy != "" || i.result.AbsorbedByRejection != "" {
		return nil
	}
	last := cuts[len(cuts)-1]
	if !strings.EqualFold(i.head, last.WorkHead) || !strings.EqualFold(i.result.RemoteHeadSHA, last.WorkHead) {
		i.result.LaneCutRejection = fmt.Sprintf("the work branch is not exactly the work head %s its last cut %s recorded; cut again (wb lane cut) and land it",
			shortSHA(last.WorkHead), last.Lane)
		return nil
	}
	merge, reason, err := i.laneMergedIntoTrunk(last)
	if err != nil || reason != "" {
		i.result.LaneCutRejection = reason
		return err
	}
	i.result.IntegratedAtOrigin, i.result.AbsorbedAtOrigin, i.result.AbsorbedBySHA = true, true, last.LaneSHA
	i.result.IntegrationProof = fmt.Sprintf("landed as lane %s at %s, merged unchanged by %s", last.Lane, shortSHA(last.LaneSHA), shortSHA(merge))
	return nil
}

// laneMergedIntoTrunk returns the merge that brought cut's lane into
// origin's default branch with the lane's own diff, or why there is none.
func (i *lifecycleInspection) laneMergedIntoTrunk(cut LaneCut) (string, string, error) {
	notLanded := fmt.Sprintf("the last cut %s at %s has not reached origin's default branch through a merge commit", cut.Lane, shortSHA(cut.LaneSHA))
	if _, err := git(i.ctx, i.canonical, "rev-parse", "--verify", "--quiet", cut.LaneSHA+"^{commit}"); err != nil {
		// The lane object is not here: fetch it while origin still has it.
		if _, fetchErr := git(i.ctx, i.canonical, "fetch", "--quiet", "origin", "refs/heads/"+cut.Lane); fetchErr != nil {
			return "", notLanded, nil //nolint:nilerr // a lane origin no longer has, and this clone never fetched, cannot be proved landed
		}
		if _, err := git(i.ctx, i.canonical, "rev-parse", "--verify", "--quiet", cut.LaneSHA+"^{commit}"); err != nil {
			return "", notLanded, nil //nolint:nilerr // origin's lane moved on; the recorded commit is not here to prove anything
		}
	}
	trunk, err := i.defaultBranchSHA()
	if err != nil {
		return "", "", err
	}
	if in, err := isAncestor(i.ctx, i.canonical, cut.LaneSHA, trunk); err != nil || !in {
		return "", notLanded, err
	}
	merges, listErr := git(i.ctx, i.canonical, "rev-list", "--merges", "--ancestry-path", "--parents", cut.LaneSHA+".."+trunk)
	want, diffErr := diffPatchID(i.ctx, i.canonical, cut.LaneSHA+"^", cut.LaneSHA)
	if err := errors.Join(listErr, diffErr); err != nil {
		return "", "", err
	}
	for _, line := range strings.Split(merges, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 || !strings.EqualFold(fields[2], cut.LaneSHA) {
			continue
		}
		got, err := diffPatchID(i.ctx, i.canonical, fields[1], fields[0])
		if err == nil && got == want {
			return fields[0], "", nil
		}
		return "", fmt.Sprintf("merge %s of the last cut %s does not carry the lane's own diff; a conflict resolution changed it", shortSHA(fields[0]), cut.Lane), err
	}
	return "", notLanded, nil
}

// defaultBranchSHA is origin's default branch head: the inspected target when
// that is the default branch, else the default branch fetched now.
func (i *lifecycleInspection) defaultBranchSHA() (string, error) {
	trunk, err := remoteDefaultBranch(i.ctx, i.canonical)
	if err != nil {
		return "", err
	}
	if trunk == i.base && isGitObjectID(i.result.RemoteTargetSHA) {
		return i.result.RemoteTargetSHA, nil
	}
	return fetchRemoteTargetHead(i.ctx, i.canonical, trunk)
}

// diffPatchID is the stable patch-id of `git diff from to`: the same change
// has the same id wherever it applies, whatever its hunk offsets or blob ids.
func diffPatchID(ctx context.Context, repository, from, to string) (string, error) {
	diff, err := git(ctx, repository, "diff", "--binary", "--no-renames", "--no-ext-diff", "--no-color", from, to)
	if err != nil {
		return "", err
	}
	command := exec.CommandContext(ctx, "git", "-C", repository, "patch-id", "--stable")
	command.Env, command.Stdin = console.Env(), strings.NewReader(diff+"\n")
	output, err := command.Output()
	id, _, _ := strings.Cut(strings.TrimSpace(string(output)), " ")
	return id, err
}
