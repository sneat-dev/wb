package umbrella

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

// VerifyMembers verifies each member's authoritative remote completion state
// against GitHub through this provider's gh executor.
func (p *GitHubProvider) VerifyMembers(ctx context.Context, members []Member) []Member {
	return VerifyGitHubMembers(ctx, p.exec, members)
}

// VerifyGitHubMembers verifies each member with a single containment question
// answered by GitHub: is the member's final head SHA contained in
//   - (a) the repository's default branch, or
//   - (b) a remote refs/heads/retired/*, refs/tags/retired/*, or
//     refs/tags/archive/* ref whose name includes the claim's task or branch slug.
//
// Any missing head SHA, gh error, unexpected compare status, or unparsable
// response refuses the member.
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
		matchingRefs:    make(map[string][]string),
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
	matchingRefs    map[string][]string
}

type githubRepoPayload struct {
	DefaultBranch string `json:"default_branch"`
}

type githubGitRefPayload struct {
	Ref string `json:"ref"`
}

type githubComparePayload struct {
	Status string `json:"status"`
}

var refSlugUnsafePattern = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

var retiredArchiveRefPrefixes = []string{
	"heads/retired/",
	"tags/retired/",
	"tags/archive/",
}

func (v *gitHubMemberVerifier) verify(ctx context.Context, member Member) Member {
	verified := member
	verified.ReadyToClose = false
	verified.LandedSHA = ""
	verified.ArchiveRef = ""
	verified.RestorePointer = ""
	verified.BlockingReason = ""

	owner, repo, hasSlash := strings.Cut(strings.TrimSpace(member.Repository), "/")
	if !hasSlash || owner == "" || repo == "" || strings.Contains(repo, "/") {
		verified.BlockingReason = "missing or invalid repository metadata"
		return verified
	}
	headSHA := strings.TrimSpace(member.HeadSHA)
	if !isGitSHA(headSHA) {
		if reason := strings.TrimSpace(member.BlockingReason); reason != "" {
			verified.BlockingReason = reason
		} else {
			verified.BlockingReason = "missing final head SHA (unpushed or unverifiable)"
		}
		return verified
	}

	defBranch, err := v.defaultBranch(ctx, owner, repo)
	if err != nil {
		verified.BlockingReason = fmt.Sprintf("cannot fetch default branch for %s: %v", member.Repository, err)
		return verified
	}

	// (a) Check containment in the repository's default branch.
	defaultStatus, err := v.compareStatus(ctx, owner, repo, defBranch, headSHA)
	if err != nil {
		verified.BlockingReason = fmt.Sprintf("cannot verify final head %s against %s: %v", shortSHA(headSHA), defBranch, err)
		return verified
	}
	if isContainedStatus(defaultStatus) {
		verified.State = "landed in " + defBranch
		verified.LandedSHA = headSHA
		verified.ReadyToClose = true
		return verified
	}

	// (b) Check containment in matching remote retired/archive refs.
	if slugs := memberRefSlugs(member); len(slugs) > 0 {
		archiveRef, err := v.findContainingArchiveRef(ctx, owner, repo, headSHA, slugs)
		if err != nil {
			verified.BlockingReason = fmt.Sprintf("cannot verify final head %s against retired/archive refs: %v", shortSHA(headSHA), err)
			return verified
		}
		if archiveRef != "" {
			shortRef := strings.TrimPrefix(strings.TrimPrefix(archiveRef, "refs/heads/"), "refs/tags/")
			verified.State = "archived at " + shortRef
			verified.ArchiveRef = archiveRef
			verified.RestorePointer = archiveRef
			verified.ReadyToClose = true
			return verified
		}
	}

	if defaultStatus == "diverged" {
		verified.BlockingReason = fmt.Sprintf("final head %s diverged from %s and is not contained in %s or any retired/archive ref (squash-merged? archive it with wb worktree retire --preserve tag)", shortSHA(headSHA), defBranch, defBranch)
	} else {
		verified.BlockingReason = fmt.Sprintf("final head %s is not contained in %s or any retired/archive ref (squash-merged? archive it with wb worktree retire --preserve tag)", shortSHA(headSHA), defBranch)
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

func (v *gitHubMemberVerifier) compareStatus(ctx context.Context, owner, repo, baseRef, headSHA string) (string, error) {
	endpoint := fmt.Sprintf("repos/%s/%s/compare/%s...%s", owner, repo, escapeRefPath(baseRef), url.PathEscape(headSHA))
	res := v.exec(ctx, "api", endpoint)
	if res.Err != nil {
		return "", fmt.Errorf("%s", commandErrorDetail(res))
	}
	var cmp githubComparePayload
	if err := json.Unmarshal(res.Stdout, &cmp); err != nil {
		return "", err
	}
	switch cmp.Status {
	case "identical", "behind", "ahead", "diverged":
		return cmp.Status, nil
	default:
		return "", fmt.Errorf("unexpected compare status %q", cmp.Status)
	}
}

func (v *gitHubMemberVerifier) findContainingArchiveRef(ctx context.Context, owner, repo, headSHA string, slugs []string) (string, error) {
	for _, prefix := range retiredArchiveRefPrefixes {
		refs, err := v.listMatchingRefs(ctx, owner, repo, prefix)
		if err != nil {
			return "", err
		}
		for _, refName := range refs {
			suffix := strings.TrimPrefix(refName, "refs/"+prefix)
			if !refSuffixMatchesSlugs(suffix, slugs) {
				continue
			}
			status, cmpErr := v.compareStatus(ctx, owner, repo, refName, headSHA)
			if cmpErr != nil {
				return "", cmpErr
			}
			if isContainedStatus(status) {
				return refName, nil
			}
		}
	}
	return "", nil
}

func (v *gitHubMemberVerifier) listMatchingRefs(ctx context.Context, owner, repo, prefix string) ([]string, error) {
	key := strings.ToLower(owner+"/"+repo) + "\x00" + prefix
	if cached, ok := v.matchingRefs[key]; ok {
		return cached, nil
	}
	res := v.exec(ctx, "api", fmt.Sprintf("repos/%s/%s/git/matching-refs/%s", owner, repo, prefix))
	if res.Err != nil {
		return nil, fmt.Errorf("%s", commandErrorDetail(res))
	}
	var payload []githubGitRefPayload
	if err := json.Unmarshal(res.Stdout, &payload); err != nil {
		return nil, err
	}
	fullPrefix := "refs/" + prefix
	refs := make([]string, 0, len(payload))
	for _, item := range payload {
		if strings.HasPrefix(item.Ref, fullPrefix) {
			refs = append(refs, item.Ref)
		}
	}
	v.matchingRefs[key] = refs
	return refs, nil
}

func isContainedStatus(status string) bool {
	return status == "identical" || status == "behind"
}

func escapeRefPath(ref string) string {
	parts := strings.Split(ref, "/")
	for i, part := range parts {
		parts[i] = url.PathEscape(part)
	}
	return strings.Join(parts, "/")
}

func memberRefSlugs(member Member) []string {
	seen := map[string]bool{}
	var slugs []string
	add := func(raw string) {
		s := strings.ToLower(strings.TrimSpace(raw))
		if s == "" || seen[s] {
			return
		}
		seen[s] = true
		slugs = append(slugs, s)
	}
	for _, raw := range []string{member.Task, member.Branch} {
		add(raw)
		flat := strings.Trim(refSlugUnsafePattern.ReplaceAllString(strings.ReplaceAll(raw, "/", "-"), "-"), "-.")
		add(flat)
	}
	return slugs
}

func refSuffixMatchesSlugs(suffix string, slugs []string) bool {
	lower := strings.ToLower(suffix)
	for _, slug := range slugs {
		if strings.Contains(lower, slug) {
			return true
		}
	}
	return false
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
