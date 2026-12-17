package worktrees

import (
	"fmt"
	"strings"
)

// Lane-cut landing (spec/features/lane-cut, REQ lane-cleanup): a work branch
// is never merged itself. It landed when one of its recorded lane cuts
// reached the target, directly or through a merged promotion pull request,
// and the work head adds nothing to that cut. Its lanes are then retired with
// it, each under an exact lease on its recorded SHA.

// inspectLaneCuts applies the lane-cut landing rule. Evidence it cannot read
// proves nothing: the row is kept and says why, and the sweep goes on.
func (i *lifecycleInspection) inspectLaneCuts(repository string) {
	if err := i.laneCutEvidence(repository); err != nil {
		i.result.LaneCutRejection = "lane cut evidence unreadable: " + err.Error()
	}
}

// laneCutEvidence reads the worktree's recorded cuts, lists which of its
// lanes are still on origin at their recorded SHA, and, when nothing else
// proved the head landed, proves it through the newest landed cut.
func (i *lifecycleInspection) laneCutEvidence(repository string) error {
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
	if i.result.IntegratedAtOrigin {
		return nil
	}
	for index := len(cuts) - 1; index >= 0; index-- {
		cut := cuts[index]
		landing, pullRequest, err := i.laneLanding(repository, cut)
		if err != nil {
			return err
		}
		if landing == "" {
			continue
		}
		contained, err := contentContained(i.ctx, i.canonical, i.head, cut.LaneSHA)
		if err != nil || !contained {
			if err == nil {
				i.result.LaneCutRejection = "commits after last cut " + cut.Lane + " at " + shortSHA(cut.LaneSHA) + "; cut again (wb lane cut) and land it"
			}
			return err
		}
		i.result.IntegratedAtOrigin, i.result.AbsorbedAtOrigin, i.result.AbsorbedBySHA = true, true, landing
		i.result.IntegrationProof = fmt.Sprintf("landed as lane %s at %s, which holds the whole work branch", cut.Lane, shortSHA(cut.LaneSHA))
		if pullRequest != nil && i.result.MergedPullRequest == nil {
			i.result.MergedPullRequest = pullRequest
		}
		return nil
	}
	return nil
}

// laneLanding returns the commit on the target that landed cut ("" when it
// has not landed), and the merged pull request that did, if one did.
func (i *lifecycleInspection) laneLanding(repository string, cut LaneCut) (string, *PullRequest, error) {
	if !isGitObjectID(i.result.RemoteTargetSHA) {
		return "", nil, nil
	}
	if _, err := git(i.ctx, i.canonical, "rev-parse", "--verify", "--quiet", cut.LaneSHA+"^{commit}"); err != nil {
		// The lane object is not here: fetch it while origin still has it.
		if _, fetchErr := git(i.ctx, i.canonical, "fetch", "--quiet", "origin", "refs/heads/"+cut.Lane); fetchErr != nil {
			return "", nil, nil //nolint:nilerr // a lane origin no longer has, and this clone never fetched, cannot be proved landed
		}
		if _, err := git(i.ctx, i.canonical, "rev-parse", "--verify", "--quiet", cut.LaneSHA+"^{commit}"); err != nil {
			return "", nil, nil //nolint:nilerr // origin's lane moved on; the recorded commit is not here to prove anything
		}
	}
	inTarget, err := isAncestor(i.ctx, i.canonical, cut.LaneSHA, i.result.RemoteTargetSHA)
	if err != nil {
		return "", nil, err
	}
	if inTarget {
		return cut.LaneSHA, nil, nil
	}
	// A squashed promotion: the lane is in a merged pull request into the
	// target whose merge commit is on the target and absorbs it.
	pullRequests, _, err := githubPullRequestsForCommit(i.ctx, i.worktree, repository, cut.LaneSHA)
	if err != nil {
		return "", nil, err
	}
	for _, candidate := range pullRequests {
		if candidate.MergedAt == nil || candidate.Base.Ref != i.base || !isGitObjectID(candidate.MergeCommitSHA) {
			continue
		}
		onTarget, err := isAncestor(i.ctx, i.canonical, candidate.MergeCommitSHA, i.result.RemoteTargetSHA)
		if err != nil || !onTarget {
			continue //nolint:nilerr // a merge commit this clone cannot place on the target proves nothing
		}
		// A merge-tree that fails proves nothing: the lane stays unproved.
		if absorbed, err := contentAbsorbed(i.ctx, i.canonical, cut.LaneSHA, candidate.MergeCommitSHA, i.result.RemoteTargetSHA); err == nil && absorbed {
			return candidate.MergeCommitSHA, &PullRequest{Number: candidate.Number, URL: candidate.URL, State: "MERGED", Repository: repository,
				Base: candidate.Base.Ref, BaseSHA: candidate.Base.SHA, HeadSHA: candidate.Head.SHA, MergeSHA: candidate.MergeCommitSHA, Merged: candidate.MergedAt}, nil
		}
	}
	return "", nil, nil
}
