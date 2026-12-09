package main

import (
	"time"

	"github.com/sneat-dev/wb/internal/cli/cmdgit"
	"github.com/sneat-dev/wb/internal/gitwrite"
	"github.com/sneat-dev/wb/internal/orchestrate"
	"github.com/spf13/cobra"
)

func gitDependencies() cmdgit.Dependencies {
	svc := gitwrite.NewService(gitwrite.Dependencies{
		ActiveMergeLaneClaim: func(projectsRoot, repository, branch string) (*gitwrite.MergeLaneClaimView, error) {
			claim, err := orchestrate.ActiveMergeLaneClaim(projectsRoot, repository, branch)
			if err != nil || claim == nil {
				return nil, err
			}
			return &gitwrite.MergeLaneClaimView{
				Lane:        claim.Lane,
				Target:      claim.Target,
				Status:      claim.Status,
				ReceiptPath: claim.ReceiptPath,
			}, nil
		},
		FindIntegrationReceipt: func(projectsRoot, repository, branch string) (*gitwrite.IntegrationReceiptView, error) {
			match, err := orchestrate.FindActiveIntegrationReceiptForBranch(projectsRoot, repository, branch)
			if err != nil || match == nil {
				return nil, err
			}
			return &gitwrite.IntegrationReceiptView{
				ReceiptPath:           match.ReceiptPath,
				ReceiptID:             match.ReceiptID,
				Lane:                  match.Lane,
				Target:                match.Target,
				Branch:                match.Branch,
				CandidateSHA:          match.CandidateSHA,
				PublishedCandidateSHA: match.PublishedCandidateSHA,
				PullRequest:           match.PullRequest,
				Status:                match.Status,
				LaneOwner:             match.LaneOwner,
			}, nil
		},
		SyncIntegrationReceipt: func(receiptPath, expectedPreviousSHA, newSHA string, now time.Time) error {
			_, err := orchestrate.SyncIntegrationReceiptPublishedSHA(receiptPath, expectedPreviousSHA, newSHA, now)
			return err
		},
	})
	return cmdgit.Dependencies{
		Commit: svc.Commit,
		Push:   svc.Push,
	}
}

func newGitCmd(inv *invocation) *cobra.Command {
	cmd := cmdgit.New(newCLIRuntime(inv), gitDependencies())
	if pushCmd, _, err := cmd.Find([]string{"push"}); err == nil && pushCmd != nil {
		markLandingGuard(pushCmd, landingGuardByWorktree)
	}
	return cmd
}
