package orchestrate

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/sneat-dev/wb/internal/githubchecks"
	"github.com/sneat-dev/wb/internal/githubobserver"
)

// enablePullRequestAutoMerge asks GitHub to merge this pull request once its
// required checks pass, without WB present.
//
// It exists because a bounded wait has to end somewhere, and the two ways it
// can end are not equal. Returning "checks are still pending" leaves a complete,
// green-pending change stranded on the next person to remember it — which is
// the failure this whole area exists to remove. Arming auto-merge instead means
// the wait ending is not the work stopping.
//
// This is a durable authorization: it outlives the invocation and merges with
// nobody watching. It is therefore armed only where the caller already carried
// authority to merge now — the same approval, the same lane, the same
// server-enforced required checks — and never as a way to land something that
// could not have been landed directly.
func enablePullRequestAutoMerge(ctx context.Context, repository, number, mergeMethod, head, subject, body string) string {
	method := strings.ToUpper(strings.TrimSpace(mergeMethod))
	switch method {
	case "MERGE", "SQUASH", "REBASE":
	default:
		method = "MERGE"
	}
	// The pull request's node id is what the mutation addresses; the REST
	// number is not accepted.
	nodeID, reason := pullRequestNodeID(ctx, repository, number)
	if reason != "" {
		return reason
	}
	// expectedHeadOid pins the arming to the head WB observed, and the commit
	// message is WB's own: when GitHub performs the merge it uses what it was
	// armed with, not the subject and body WB would have sent.
	mutation := "mutation($id:ID!,$method:PullRequestMergeMethod!,$head:GitObjectID!,$subject:String!,$body:String!){" +
		"enablePullRequestAutoMerge(input:{pullRequestId:$id,mergeMethod:$method,expectedHeadOid:$head,commitHeadline:$subject,commitBody:$body}){" +
		"pullRequest{autoMergeRequest{enabledAt}}}}"
	response := githubExecute(ctx, "", "api", "graphql",
		"-f", "query="+mutation,
		"-f", "id="+nodeID,
		"-f", "method="+method,
		"-f", "head="+head,
		"-f", "subject="+subject,
		"-f", "body="+body)
	if response.ExitCode != 0 {
		message := githubobserver.CommandDiagnostic(response)
		return fmt.Sprintf("enable auto-merge: %s", message)
	}
	return ""
}

// disablePullRequestAutoMerge turns GitHub auto-merge off for one pull
// request. It returns "" on success and the reason on failure.
func disablePullRequestAutoMerge(ctx context.Context, repository, number string) string {
	nodeID, reason := pullRequestNodeID(ctx, repository, number)
	if reason != "" {
		return reason
	}
	mutation := "mutation($id:ID!){disablePullRequestAutoMerge(input:{pullRequestId:$id}){pullRequest{autoMergeRequest{enabledAt}}}}"
	response := githubExecute(ctx, "", "api", "graphql", "-f", "query="+mutation, "-f", "id="+nodeID)
	if response.ExitCode != 0 {
		return "disable auto-merge: " + githubobserver.CommandDiagnostic(response)
	}
	return ""
}

// autoMergeArmedByWB reports whether an auto-merge request carries the
// commit message a WB landing of this exact pull request arms with: its
// "Pull request: <repository>#<n>" and "Review: " lines (see
// aggregatedCommitMessage). A request that was already on counts as this
// landing's own only when it also was enabled by the account WB acts as
// (autoMergeEnabledByViewer): an earlier invocation that ended with checks
// still pending. Any other request was enabled by someone else and is never
// touched.
func autoMergeArmedByWB(request *githubchecks.PullRequestAutoMerge, repository string, number int) bool {
	if request == nil {
		return false
	}
	message := "\n" + strings.ToLower(strings.ReplaceAll(request.CommitMessage, "\r\n", "\n")) + "\n"
	marker := strings.ToLower(fmt.Sprintf("\nPull request: %s#%d\nReview: ", strings.TrimSpace(repository), number))
	return strings.Contains(message, marker)
}

// disableAutoMergeCommand is the command an operator runs when WB could not
// turn auto-merge off itself.
func disableAutoMergeCommand(repository, number string) string {
	return "gh pr merge " + number + " --repo " + repository + " --disable-auto"
}

// withdrawAutoMergeTimeout bounds a withdrawal that runs after the landing's
// own context was cancelled.
const withdrawAutoMergeTimeout = 2 * time.Minute

// withdrawAutoMerge turns off an auto-merge this landing owns because the
// landing ended without merging, and returns the sentence that says what
// happened. A pull request that is already merged has nothing to withdraw.
// When the disable call fails and a fresh read still shows auto-merge on (or
// cannot tell), the returned sentence is an alarm naming the pull request
// and the command that turns it off: GitHub would otherwise merge the next
// head that passes the required checks, reviewed or not.
func withdrawAutoMerge(ctx context.Context, repository, number string, owns func(*githubchecks.PullRequestAutoMerge) bool) (note string, withdrawn bool) {
	// The landing may be ending because its context was cancelled or ran out
	// of time; the withdrawal must still reach GitHub.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), withdrawAutoMergeTimeout)
	defer cancel()
	if view, err := githubchecks.ReadPullRequest(ctx, repository, number); err == nil && view.Merged {
		return "", false
	} else if err == nil && view.AutoMerge != nil && owns != nil && autoMergeReplacedByAnother(ctx, view.AutoMerge, owns) {
		// Someone replaced this landing's request since it was armed: theirs
		// is not this landing's to turn off.
		return "auto-merge was re-enabled by " + autoMergeEnabler(view.AutoMerge) + " after this landing armed it, and is left as it is", false
	}
	reason := disablePullRequestAutoMerge(ctx, repository, number)
	if reason == "" {
		return "auto-merge, which this landing armed, has been turned off, so nothing merges until the landing is run again", true
	}
	if view, err := githubchecks.ReadPullRequest(ctx, repository, number); err == nil && view.Merged {
		return "", false
	} else if err == nil && view.AutoMerge == nil {
		return "auto-merge is off", true
	}
	return fmt.Sprintf("WARNING: AUTO-MERGE IS STILL ON for %s#%s and WB could not turn it off (%s); GitHub will merge the next head that passes the required checks, reviewed or not. Turn it off now: %s",
		repository, number, reason, disableAutoMergeCommand(repository, number)), false
}

// pullRequestNodeID reads the GraphQL node id for one pull request.
func pullRequestNodeID(ctx context.Context, repository, number string) (string, string) {
	output, err := githubGet(ctx, "", repository, "", "", "repos/"+repository+"/pulls/"+number)
	if err != nil {
		return "", fmt.Sprintf("read pull request node id: %v", err)
	}
	var view struct {
		NodeID string `json:"node_id"`
	}
	if err := json.Unmarshal(output, &view); err != nil {
		return "", fmt.Sprintf("decode pull request node id: %v", err)
	}
	if strings.TrimSpace(view.NodeID) == "" {
		return "", "pull request response carried no node id"
	}
	return view.NodeID, ""
}

// autoMergeBypassesAGuard names the guard arming auto-merge would skip, or
// returns "" when arming is safe.
//
// Auto-merge hands the merge to GitHub, which enforces only what the target's
// branch protection enforces. Two things this verb guarantees are not branch
// protection: --keep-commits merges a branch WB rebuilds first, so GitHub would
// merge the original instead; and on a target without a strict up-to-date
// policy, green checks prove only that the head was green, which is exactly
// what --allow-unfenced exists to make an explicit choice.
func autoMergeBypassesAGuard(ctx context.Context, options PullRequestLandOptions, target string) string {
	if len(options.KeepCommits) > 0 {
		return "--keep-commits merges a rebuilt branch, not this head"
	}
	if options.AllowUnfenced {
		// REQ waiver-on-unfenced-target: where GitHub enforces no required
		// check, a waiver is judged by WB alone, so GitHub must not merge
		// before that verdict.
		if options.hasWaivers() {
			if required, _, reason := options.resolveInspector().RequiredChecks(ctx, options.Repository, target, false); reason != "" || len(required) == 0 {
				return "waivers on a target without server-enforced required checks are judged by WB before it merges"
			}
		}
		return ""
	}
	_, freshnessAuthority, reason := githubchecks.RequiredChecks(ctx, options.Repository, target, true)
	if reason != "" {
		return "target policy unreadable: " + reason
	}
	if freshnessAuthority == "" {
		return target + " has no strict up-to-date policy; pass --allow-unfenced to arm anyway"
	}
	return ""
}

// autoMergeReplacedByAnother reports whether there is positive evidence that
// the auto-merge request now on is not the one this landing armed: a commit
// title or message that is not this landing's own (ours), or an enabling
// account that is not the one WB acts as. Without such evidence (GitHub
// returns no message for a rebase, or the account cannot be read) the
// request is treated as this landing's, because the failure to fear is
// leaving an auto-merge on, not turning one off that was just re-enabled.
func autoMergeReplacedByAnother(ctx context.Context, request *githubchecks.PullRequestAutoMerge, ours func(*githubchecks.PullRequestAutoMerge) bool) bool {
	if strings.TrimSpace(request.CommitTitle+request.CommitMessage) != "" && !ours(request) {
		return true
	}
	enabler := strings.TrimSpace(request.EnabledBy.Login)
	if enabler == "" {
		return false
	}
	viewer, known := viewerLogin(ctx)
	return known && !strings.EqualFold(viewer, enabler)
}

// autoMergeTitled recognises an auto-merge request armed with commit title
// subject: the request this landing itself sent.
func autoMergeTitled(subject string) func(*githubchecks.PullRequestAutoMerge) bool {
	return func(request *githubchecks.PullRequestAutoMerge) bool {
		return request.CommitTitle == subject
	}
}

// viewerLogin reads the account WB acts as.
func viewerLogin(ctx context.Context) (string, bool) {
	response := githubExecute(ctx, "", "api", "user")
	if response.ExitCode != 0 {
		return "", false
	}
	var viewer struct {
		Login string `json:"login"`
	}
	if err := json.Unmarshal(response.Stdout, &viewer); err != nil {
		return "", false
	}
	login := strings.TrimSpace(viewer.Login)
	return login, login != ""
}

// autoMergeEnabledByViewer reports whether the account WB is acting as
// enabled request. Any failure to tell is a no: an auto-merge WB cannot
// prove it enabled is never withdrawn.
func autoMergeEnabledByViewer(ctx context.Context, request *githubchecks.PullRequestAutoMerge) bool {
	login, known := viewerLogin(ctx)
	return known && strings.EqualFold(login, strings.TrimSpace(request.EnabledBy.Login))
}

// autoMergeEnabler names who enabled an auto-merge request, for evidence.
func autoMergeEnabler(request *githubchecks.PullRequestAutoMerge) string {
	if login := strings.TrimSpace(request.EnabledBy.Login); login != "" {
		return login
	}
	return "an unknown account"
}
