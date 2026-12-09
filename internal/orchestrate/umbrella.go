package orchestrate

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/sneat-dev/wb/internal/githubchecks"
	"github.com/sneat-dev/wb/internal/gitwrite"
	"github.com/sneat-dev/wb/internal/umbrella"
	"github.com/sneat-dev/wb/internal/worktrees"
)

func resolveUmbrellaProviders(custom *umbrella.Registry) *umbrella.Registry {
	if custom != nil {
		return custom
	}
	return umbrella.DefaultProviders(nil)
}

func pullRequestHeadRepository(view githubchecks.PullRequestView) string {
	if view.Head.Repo != nil {
		return strings.TrimSpace(view.Head.Repo.FullName)
	}
	return ""
}

func commitMessageWithUmbrella(projectsRoot, worktree, message string) string {
	raw := worktrees.UmbrellaForWorktree(projectsRoot, worktree)
	if raw == "" {
		return message
	}
	ref, err := umbrella.Parse(raw, "")
	if err != nil {
		return message
	}
	return umbrella.AppendTrailer(message, ref)
}

func commitMessageWithTaskUmbrella(projectsRoot, task, message string) string {
	raw := worktrees.UmbrellaForTask(projectsRoot, task)
	if raw == "" {
		return message
	}
	ref, err := umbrella.Parse(raw, "")
	if err != nil {
		return message
	}
	return umbrella.AppendTrailer(message, ref)
}

func worktreeMergeIntegrationArgs(projectsRoot string, sources []WorktreeMergeSource, subject, sha string) []string {
	seen := map[string]umbrella.Ref{}
	for _, source := range sources {
		raw := ""
		if source.Worktree != "" {
			raw = worktrees.UmbrellaForWorktree(projectsRoot, source.Worktree)
		}
		if raw == "" && source.Task != "" {
			raw = worktrees.UmbrellaForTask(projectsRoot, source.Task)
		}
		if raw == "" {
			continue
		}
		ref, err := umbrella.Parse(raw, "")
		if err != nil {
			continue
		}
		seen[ref.String()] = ref
	}
	if len(seen) == 0 {
		return []string{"merge", "--no-edit", sha}
	}
	keys := make([]string, 0, len(seen))
	for k := range seen {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	msg := subject
	for _, k := range keys {
		msg = umbrella.AppendTrailer(msg, seen[k])
	}
	return []string{"merge", "--no-edit", "-m", msg, sha}
}

func pullRequestUmbrellaLink(projectsRoot, worktree string, providers *umbrella.Registry) (string, umbrella.Ref, error) {
	raw := worktrees.UmbrellaForWorktree(projectsRoot, worktree)
	if raw == "" {
		return "", umbrella.Ref{}, nil
	}
	ref, err := umbrella.Parse(raw, "")
	if err != nil {
		return "", umbrella.Ref{}, err
	}
	link, err := resolveUmbrellaProviders(providers).RenderLink(ref)
	if err != nil {
		return "", umbrella.Ref{}, err
	}
	return link, ref, nil
}

func pullRequestBodyWithUmbrella(projectsRoot, worktree, body string, providers *umbrella.Registry) (string, string, error) {
	link, ref, err := pullRequestUmbrellaLink(projectsRoot, worktree, providers)
	if err != nil || link == "" {
		return body, "", err
	}
	return umbrella.WithPartOf(body, link, ref), ref.String(), nil
}

func reportPullRequestLandedUmbrella(ctx context.Context, options PullRequestLandOptions, result *PullRequestLandResult, headRepo, number string) {
	if result == nil {
		return
	}
	if options.ProjectsRoot != "" {
		_ = gitwrite.RecordLandingTelemetry(options.ProjectsRoot, options.Repository, result.HeadRef, result.MergeSHA, result.URL, result.PullRequest, "", time.Now().UTC())
	}
	ref, task, ok := worktrees.UmbrellaForPullRequest(options.ProjectsRoot, options.Repository, result.PullRequest, headRepo, result.HeadRef, result.CleanedTasks)
	if !ok {
		return
	}
	result.Umbrella = ref.String()
	line := umbrella.FormatStatusLine(umbrella.StatusUpdate{
		Task:        task,
		Repository:  options.Repository,
		PullRequest: "#" + number,
		Outcome:     "landed",
		LandedSHA:   result.MergeSHA,
	})
	if err := resolveUmbrellaProviders(options.UmbrellaProviders).AppendStatus(ctx, ref, line); err != nil {
		result.Evidence["umbrella_status_error"] = err.Error()
	} else {
		result.Evidence["umbrella_status"] = "posted"
	}
}

func reportWorktreeMergeLandedUmbrella(ctx context.Context, projectsRoot string, providers *umbrella.Registry, receipt *WorktreeMergeReceipt) {
	if receipt == nil || receipt.LandingSHA == "" {
		return
	}
	if projectsRoot != "" {
		prNum := 0
		if receipt.PullRequest != "" {
			if num, err := githubchecks.PullRequestNumber(receipt.PullRequest); err == nil {
				_, _ = fmt.Sscanf(num, "%d", &prNum)
			}
		}
		_ = gitwrite.RecordLandingTelemetry(projectsRoot, receipt.Repository, receipt.Candidate.Branch, receipt.LandingSHA, receipt.PullRequest, prNum, receipt.ID, time.Now().UTC())
	}
	reg := resolveUmbrellaProviders(providers)
	prLabel := ""
	if receipt.PullRequest != "" {
		if num, err := githubchecks.PullRequestNumber(receipt.PullRequest); err == nil && num != "" {
			prLabel = "#" + num
		}
	}
	type postedKey struct{ ref, task string }
	seen := map[postedKey]bool{}
	for _, source := range receipt.Sources {
		raw := worktrees.UmbrellaForTask(projectsRoot, source.Task)
		if raw == "" && source.Worktree != "" {
			raw = worktrees.UmbrellaForWorktree(projectsRoot, source.Worktree)
		}
		if raw == "" {
			continue
		}
		ref, err := umbrella.Parse(raw, "")
		if err != nil {
			continue
		}
		key := postedKey{ref: ref.String(), task: source.Task}
		if seen[key] {
			continue
		}
		seen[key] = true
		if receipt.Umbrella == "" {
			receipt.Umbrella = ref.String()
		}
		line := umbrella.FormatStatusLine(umbrella.StatusUpdate{
			Task:        source.Task,
			Repository:  receipt.Repository,
			PullRequest: prLabel,
			Outcome:     "landed",
			LandedSHA:   receipt.LandingSHA,
		})
		if err := reg.AppendStatus(ctx, ref, line); err != nil {
			receipt.Findings = append(receipt.Findings, WorktreeMergeFinding{
				Code:    "umbrella-status-error",
				Message: fmt.Sprintf("failed to post landed status to umbrella %s: %v", ref.String(), err),
			})
		}
	}
}

func appendPullRequestUmbrellaTrailer(projectsRoot, repository string, pullRequest int, headRepo, headRef, body string) string {
	ref, _, ok := worktrees.UmbrellaForPullRequest(projectsRoot, repository, pullRequest, headRepo, headRef, nil)
	if !ok {
		return body
	}
	return strings.TrimRight(umbrella.AppendTrailer(body, ref), "\n") + "\n"
}
