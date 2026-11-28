package umbrella

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// VerifyMembers verifies each member's authoritative remote completion state
// against GitHub through this provider's gh executor.
func (p *GitHubProvider) VerifyMembers(ctx context.Context, members []Member) []Member {
	return VerifyGitHubMembers(ctx, p.exec, members)
}

// VerifyGitHubMembers checks each member's authoritative remote state on GitHub:
//   - (a) a PR bound to the branch is merged and its merge commit is on the
//     repository's default branch (with no newer open PR or remote branch drift); or
//   - (b) a refs/tags/retired/* or refs/tags/archive/* tag exists on the remote
//     at the claim's last known head, and the branch itself is gone or unchanged.
//
// Any member that is neither, or whose remote state cannot be fetched, is
// returned with ReadyToClose=false and a BlockingReason naming the cause.
func VerifyGitHubMembers(ctx context.Context, exec GitHubExecutor, members []Member) []Member {
	if len(members) == 0 {
		return nil
	}
	if exec == nil {
		exec = defaultGitHubExecutor
	}
	v := &gitHubMemberVerifier{
		exec:            exec,
		defaultBranches: make(map[string]string),
	}
	result := make([]Member, len(members))
	for i, member := range members {
		result[i] = v.verify(ctx, member)
	}
	return result
}

type gitHubMemberVerifier struct {
	exec            GitHubExecutor
	defaultBranches map[string]string
}

type githubRepoPayload struct {
	DefaultBranch string `json:"default_branch"`
}

type githubGitRefPayload struct {
	Ref    string `json:"ref"`
	Object struct {
		SHA  string `json:"sha"`
		Type string `json:"type"`
	} `json:"object"`
}

type githubTagObjectPayload struct {
	Object struct {
		SHA  string `json:"sha"`
		Type string `json:"type"`
	} `json:"object"`
}

type githubPRPayload struct {
	Number         int    `json:"number"`
	HTMLURL        string `json:"html_url"`
	State          string `json:"state"`
	Merged         bool   `json:"merged"`
	MergedAt       string `json:"merged_at"`
	MergeCommitSHA string `json:"merge_commit_sha"`
	Head           struct {
		Ref  string `json:"ref"`
		SHA  string `json:"sha"`
		Repo *struct {
			FullName string `json:"full_name"`
		} `json:"repo"`
	} `json:"head"`
}

type githubComparePayload struct {
	Status string `json:"status"`
}

func (v *gitHubMemberVerifier) verify(ctx context.Context, member Member) Member {
	verified := member
	verified.ReadyToClose = false
	verified.LandedSHA = ""
	verified.ArchiveRef = ""
	verified.RestorePointer = ""
	verified.BlockingReason = ""

	owner, repo, hasSlash := strings.Cut(strings.TrimSpace(member.Repository), "/")
	branch := strings.TrimSpace(member.Branch)
	if !hasSlash || owner == "" || repo == "" || strings.Contains(repo, "/") || branch == "" {
		verified.BlockingReason = "missing repository or branch metadata"
		return verified
	}

	remoteSHA, branchGone, err := v.branchHead(ctx, owner, repo, branch)
	if err != nil {
		verified.BlockingReason = fmt.Sprintf("cannot fetch remote branch %s: %v", branch, err)
		return verified
	}

	defBranch, err := v.defaultBranch(ctx, owner, repo)
	if err != nil {
		verified.BlockingReason = fmt.Sprintf("cannot fetch default branch for %s: %v", member.Repository, err)
		return verified
	}

	// (a) PR bound to this branch is merged and its merge commit is on default_branch.
	mergedPR, openPR, prErr := v.findBranchPR(ctx, owner, repo, member)
	if prErr != nil {
		verified.BlockingReason = fmt.Sprintf("cannot fetch pull request state: %v", prErr)
		return verified
	}
	if openPR != nil {
		verified.PullRequest = openPR.Number
		verified.PullRequestURL = openPR.HTMLURL
	} else if mergedPR != nil {
		verified.PullRequest = mergedPR.Number
		verified.PullRequestURL = mergedPR.HTMLURL
		if !branchGone && mergedPR.Head.SHA != "" && remoteSHA != mergedPR.Head.SHA {
			verified.BlockingReason = fmt.Sprintf("remote branch %s moved past merged PR #%d head", branch, mergedPR.Number)
		} else {
			onDefault, cmpErr := v.commitOnBranch(ctx, owner, repo, mergedPR.MergeCommitSHA, defBranch)
			if cmpErr != nil {
				verified.BlockingReason = fmt.Sprintf("cannot verify merge commit %s on %s: %v", shortSHA(mergedPR.MergeCommitSHA), defBranch, cmpErr)
				return verified
			}
			if onDefault {
				verified.State = "landed"
				verified.LandedSHA = mergedPR.MergeCommitSHA
				verified.ReadyToClose = true
				return verified
			}
			verified.BlockingReason = fmt.Sprintf("PR #%d merge commit %s is not on default branch %s", mergedPR.Number, shortSHA(mergedPR.MergeCommitSHA), defBranch)
		}
	}

	// (b) refs/tags/retired/* or refs/tags/archive/* on remote at claim's last
	// known head, and the branch itself is gone or unchanged.
	lastHead := ""
	if isGitSHA(member.HeadSHA) {
		lastHead = member.HeadSHA
	} else if !branchGone && isGitSHA(remoteSHA) && remoteSHA != member.BaseSHA {
		lastHead = remoteSHA
	}
	if lastHead != "" && (branchGone || remoteSHA == lastHead) {
		tagRef, tagErr := v.findArchiveTag(ctx, owner, repo, lastHead)
		if tagErr != nil {
			verified.BlockingReason = fmt.Sprintf("cannot fetch archive tags: %v", tagErr)
			return verified
		}
		if tagRef != "" {
			verified.State = "archived"
			verified.ArchiveRef = tagRef
			verified.RestorePointer = tagRef
			verified.ReadyToClose = true
			verified.BlockingReason = ""
			return verified
		}
	}

	if verified.BlockingReason == "" {
		switch {
		case openPR != nil:
			verified.BlockingReason = fmt.Sprintf("PR #%d is still open (not merged onto %s)", openPR.Number, defBranch)
		case !branchGone && isGitSHA(member.HeadSHA) && remoteSHA != member.HeadSHA:
			verified.BlockingReason = fmt.Sprintf("remote branch %s moved past last known head %s", branch, shortSHA(member.HeadSHA))
		default:
			verified.BlockingReason = fmt.Sprintf("branch %s has no merged PR on %s and no retired/archive tag at last known head", branch, defBranch)
		}
	}
	return verified
}

func (v *gitHubMemberVerifier) defaultBranch(ctx context.Context, owner, repo string) (string, error) {
	key := strings.ToLower(owner + "/" + repo)
	if cached, ok := v.defaultBranches[key]; ok {
		return cached, nil
	}
	res := v.exec(ctx, "api", fmt.Sprintf("repos/%s/%s", owner, repo))
	if res.Err != nil {
		return "", fmt.Errorf("%s", commandErrorDetail(res))
	}
	var payload githubRepoPayload
	if err := json.Unmarshal(res.Stdout, &payload); err != nil {
		return "", err
	}
	branch := strings.TrimSpace(payload.DefaultBranch)
	if branch == "" {
		return "", fmt.Errorf("repository metadata omitted default_branch")
	}
	v.defaultBranches[key] = branch
	return branch, nil
}

func (v *gitHubMemberVerifier) branchHead(ctx context.Context, owner, repo, branch string) (string, bool, error) {
	res := v.exec(ctx, "api", fmt.Sprintf("repos/%s/%s/git/ref/heads/%s", owner, repo, branch))
	if res.Err != nil {
		if isGitHubNotFound(res) {
			return "", true, nil
		}
		return "", false, fmt.Errorf("%s", commandErrorDetail(res))
	}
	var payload githubGitRefPayload
	if err := json.Unmarshal(res.Stdout, &payload); err != nil {
		return "", false, err
	}
	sha := strings.TrimSpace(payload.Object.SHA)
	if !isGitSHA(sha) {
		return "", false, fmt.Errorf("invalid remote branch head SHA %q", payload.Object.SHA)
	}
	return sha, false, nil
}

func (v *gitHubMemberVerifier) findBranchPR(ctx context.Context, owner, repo string, member Member) (merged, open *githubPRPayload, err error) {
	fullRepo := owner + "/" + repo
	if member.PullRequest > 0 {
		res := v.exec(ctx, "api", fmt.Sprintf("repos/%s/%s/pulls/%s", owner, repo, strconv.Itoa(member.PullRequest)))
		if res.Err != nil {
			return nil, nil, fmt.Errorf("%s", commandErrorDetail(res))
		}
		var pr githubPRPayload
		if err := json.Unmarshal(res.Stdout, &pr); err != nil {
			return nil, nil, err
		}
		if !prMatchesBranch(pr, fullRepo, member.Branch) {
			return nil, nil, nil
		}
		if strings.EqualFold(pr.State, "open") {
			return nil, &pr, nil
		}
		if prCoversClaim(pr, member) {
			return &pr, nil, nil
		}
		return nil, nil, nil
	}

	endpoint := fmt.Sprintf("repos/%s/%s/pulls?state=all&head=%s&per_page=100", owner, repo, url.QueryEscape(owner+":"+member.Branch))
	res := v.exec(ctx, "api", endpoint)
	if res.Err != nil {
		return nil, nil, fmt.Errorf("%s", commandErrorDetail(res))
	}
	var prs []githubPRPayload
	if err := json.Unmarshal(res.Stdout, &prs); err != nil {
		return nil, nil, err
	}
	var bestMerged *githubPRPayload
	var bestMergedAt time.Time
	for i := range prs {
		pr := prs[i]
		if !prMatchesBranch(pr, fullRepo, member.Branch) {
			continue
		}
		if strings.EqualFold(pr.State, "open") {
			copyPR := pr
			return nil, &copyPR, nil
		}
		if !prCoversClaim(pr, member) {
			continue
		}
		mergedAt, _ := time.Parse(time.RFC3339, strings.TrimSpace(pr.MergedAt))
		if bestMerged == nil || mergedAt.After(bestMergedAt) || (mergedAt.Equal(bestMergedAt) && pr.Number > bestMerged.Number) {
			copyPR := pr
			bestMerged = &copyPR
			bestMergedAt = mergedAt
		}
	}
	return bestMerged, nil, nil
}

func (v *gitHubMemberVerifier) commitOnBranch(ctx context.Context, owner, repo, commit, branch string) (bool, error) {
	endpoint := fmt.Sprintf("repos/%s/%s/compare/%s...%s", owner, repo, url.PathEscape(commit), url.PathEscape(branch))
	res := v.exec(ctx, "api", endpoint)
	if res.Err != nil {
		return false, fmt.Errorf("%s", commandErrorDetail(res))
	}
	var cmp githubComparePayload
	if err := json.Unmarshal(res.Stdout, &cmp); err != nil {
		return false, err
	}
	return cmp.Status == "identical" || cmp.Status == "ahead", nil
}

func (v *gitHubMemberVerifier) findArchiveTag(ctx context.Context, owner, repo, targetSHA string) (string, error) {
	for _, prefix := range []string{"tags/retired/", "tags/archive/"} {
		res := v.exec(ctx, "api", fmt.Sprintf("repos/%s/%s/git/matching-refs/%s", owner, repo, prefix))
		if res.Err != nil {
			if isGitHubNotFound(res) {
				continue
			}
			return "", fmt.Errorf("%s", commandErrorDetail(res))
		}
		var refs []githubGitRefPayload
		if err := json.Unmarshal(res.Stdout, &refs); err != nil {
			return "", err
		}
		for _, ref := range refs {
			if !strings.HasPrefix(ref.Ref, "refs/"+prefix) {
				continue
			}
			commitSHA := strings.TrimSpace(ref.Object.SHA)
			if ref.Object.Type == "tag" {
				tagRes := v.exec(ctx, "api", fmt.Sprintf("repos/%s/%s/git/tags/%s", owner, repo, commitSHA))
				if tagRes.Err != nil {
					return "", fmt.Errorf("%s", commandErrorDetail(tagRes))
				}
				var tagObj githubTagObjectPayload
				if err := json.Unmarshal(tagRes.Stdout, &tagObj); err != nil {
					return "", err
				}
				commitSHA = strings.TrimSpace(tagObj.Object.SHA)
			}
			if commitSHA == targetSHA {
				return ref.Ref, nil
			}
		}
	}
	return "", nil
}

func prMatchesBranch(pr githubPRPayload, repository, branch string) bool {
	if pr.Head.Ref != branch {
		return false
	}
	if pr.Head.Repo != nil && strings.TrimSpace(pr.Head.Repo.FullName) != "" &&
		!strings.EqualFold(strings.TrimSpace(pr.Head.Repo.FullName), repository) {
		return false
	}
	return true
}

func prCoversClaim(pr githubPRPayload, member Member) bool {
	if (!pr.Merged && strings.TrimSpace(pr.MergedAt) == "") || !isGitSHA(strings.TrimSpace(pr.MergeCommitSHA)) {
		return false
	}
	if !member.RecordedAt.IsZero() && strings.TrimSpace(pr.MergedAt) != "" {
		if mergedAt, err := time.Parse(time.RFC3339, strings.TrimSpace(pr.MergedAt)); err == nil && mergedAt.Before(member.RecordedAt) {
			return false
		}
	}
	return true
}

func isGitHubNotFound(res CommandResult) bool {
	if res.Err == nil {
		return false
	}
	combined := string(res.Stderr) + "\n" + string(res.Stdout) + "\n" + res.Err.Error()
	return strings.Contains(combined, "404") || strings.Contains(combined, "Not Found")
}

func isGitSHA(value string) bool {
	n := len(value)
	if n != 40 && n != 64 {
		return false
	}
	for i := 0; i < n; i++ {
		c := value[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return false
		}
	}
	return true
}
