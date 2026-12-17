package orchestrate

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/sneat-dev/wb/internal/githubchecks"
	"github.com/sneat-dev/wb/internal/githubobserver"
)

// LandRefusalAutoMergeStillOn is an auto-merge wb armed earlier (WB's own
// commit message for this pull request, enabled by the account wb acts as)
// that WB could not turn off: it would merge the next green head, reviewed or
// not, so the landing refuses until it is off.
const LandRefusalAutoMergeStillOn = "auto-merge-still-on"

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
// commit message an earlier WB landing of this exact pull request armed it
// with: its "Pull request: <repository>#<n>" and "Review: " lines (see
// aggregatedCommitMessage). wb pr land no longer arms auto-merge; such a
// request was left by an older wb, and together with
// autoMergeEnabledByViewer it is the only kind wb turns off.
func autoMergeArmedByWB(request *githubchecks.PullRequestAutoMerge, repository string, number int) bool {
	if request == nil {
		return false
	}
	message := "\n" + strings.ToLower(strings.ReplaceAll(request.CommitMessage, "\r\n", "\n")) + "\n"
	marker := strings.ToLower(fmt.Sprintf("\nPull request: %s#%d\nReview: ", strings.TrimSpace(repository), number))
	return strings.Contains(message, marker)
}

// autoMergeStillOnRefusal refuses a landing while an auto-merge wb may have
// armed earlier is still on. Its command only turns that auto-merge off; the
// operator then reruns their own wb pr land invocation, with its own flags.
func autoMergeStillOnRefusal(repository, number, why string) *landRefusal {
	return &landRefusal{
		code: LandRefusalAutoMergeStillOn,
		reason: "an auto-merge wb may have armed earlier is still on for " + repository + "#" + number + " (" + why +
			"); GitHub would merge the next head that passes the required checks, reviewed or not. Turn it off, then rerun the same wb pr land invocation",
		command: disableAutoMergeCommand(repository, number),
	}
}

// disableAutoMergeCommand is the command an operator runs when WB could not
// turn off an auto-merge it armed earlier. It sends the same GraphQL mutation
// WB does rather than `gh pr merge --disable-auto`, which WB's own agent guard
// refuses as a landing outside WB's verbs.
func disableAutoMergeCommand(repository, number string) string {
	return "gh api graphql -f query='mutation($id:ID!){disablePullRequestAutoMerge(input:{pullRequestId:$id}){clientMutationId}}'" +
		" -f id=\"$(gh api repos/" + repository + "/pulls/" + number + " --jq .node_id)\""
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

// autoMergeEnabler names who enabled an auto-merge request, for evidence.
func autoMergeEnabler(request *githubchecks.PullRequestAutoMerge) string {
	if login := strings.TrimSpace(request.EnabledBy.Login); login != "" {
		return login
	}
	return "an unknown account"
}

// retireEarlierAutoMerge deals with an auto-merge that is already on when
// wb pr land starts. wb pr land never relies on GitHub auto-merge: it waits
// for the checks and merges the reviewed head itself. A request an earlier wb
// armed, enabled by the account wb acts as, is turned off, because it would
// merge the next green head whether or not anyone reviewed it; if turning it
// off fails, the landing refuses, naming the command to run. Anyone else's
// request is reported and left as it is.
func retireEarlierAutoMerge(ctx context.Context, repository, number string, view githubchecks.PullRequestView) (evidence string, stillOn bool, refusal *landRefusal) {
	if view.AutoMerge == nil {
		return "", false, nil
	}
	leftAlone := "on, enabled by " + autoMergeEnabler(view.AutoMerge) + "; wb pr land does not rely on it and leaves it as it is"
	if !autoMergeArmedByWB(view.AutoMerge, repository, view.Number) {
		return leftAlone, true, nil
	}
	login, known := viewerLogin(ctx)
	if !known {
		// WB's own message, but whether WB's account enabled it is unknown:
		// neither leave a possibly-WB authorization on nor turn off one
		// that may be someone else's.
		reason := "it carries WB's commit message, but the account WB acts as could not be read to tell whether WB enabled it"
		return "possibly armed by wb earlier: " + reason, true, autoMergeStillOnRefusal(repository, number, reason)
	}
	if !strings.EqualFold(login, strings.TrimSpace(view.AutoMerge.EnabledBy.Login)) {
		return leftAlone, true, nil
	}
	if reason := disablePullRequestAutoMerge(ctx, repository, number); reason != "" {
		return "wb armed it earlier and it could not be turned off: " + reason, true, autoMergeStillOnRefusal(repository, number, "WB could not turn it off: "+reason)
	}
	return "turned off: wb armed it earlier, and wb pr land now waits and merges the reviewed head itself", false, nil
}
