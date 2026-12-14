package orchestrate

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/githubchecks"
)

func TestTargetAbsorptionGateHoldsLandedReceiptsUntilPostTargetCIPassedAndSettled(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 22, 12, 0, 0, 0, time.UTC)
	landed := WorktreeMergeReceipt{Status: WorktreeMergeLanded, LandingSHA: "abc", UpdatedAt: now.Add(-time.Hour),
		Checks: githubchecks.PullRequestWaitResult{Status: githubchecks.PullRequestWaitPassed, Head: "abc"}}
	if err := worktreeMergeTargetAbsorptionGate(landed, now); err != nil {
		t.Fatalf("settled landed receipt with passed target CI = %v", err)
	}
	if err := worktreeMergeTargetAbsorptionGate(WorktreeMergeReceipt{Status: WorktreeMergePrepared}, now); err != nil {
		t.Fatalf("unlanded prepared receipt = %v", err)
	}
	for name, edit := range map[string]func(*WorktreeMergeReceipt){
		"ineligible status":     func(r *WorktreeMergeReceipt) { r.Status = WorktreeMergePostTargetCIFailed },
		"target CI pending":     func(r *WorktreeMergeReceipt) { r.Checks.Status = githubchecks.PullRequestWaitPending },
		"checks for other head": func(r *WorktreeMergeReceipt) { r.Checks.Head = "other" },
		"direct CI deferral": func(r *WorktreeMergeReceipt) {
			r.ValidationDeferral = &WorktreeMergeValidationDeferral{Route: WorktreeMergeRouteDirect}
		},
		"recently updated": func(r *WorktreeMergeReceipt) { r.UpdatedAt = now.Add(-time.Minute) },
	} {
		receipt := landed
		edit(&receipt)
		if err := worktreeMergeTargetAbsorptionGate(receipt, now); err == nil {
			t.Errorf("%s: landed receipt passed the gate", name)
		}
	}
}

func TestTargetAbsorptionEligibilityAndRecordedCommits(t *testing.T) {
	t.Parallel()
	for status, want := range map[WorktreeMergeStatus]bool{
		WorktreeMergePrepared: true, WorktreeMergeLanded: true, WorktreeMergeCanonicalSyncBlocked: true,
		WorktreeMergePreparing: false, WorktreeMergePostTargetCIFailed: false, WorktreeMergeComplete: false,
	} {
		if got := worktreeMergeTargetAbsorptionEligible(status); got != want {
			t.Errorf("eligible(%s) = %t, want %t", status, got, want)
		}
	}
	if _, ok := worktreeMergeTargetAbsorptionCommits(WorktreeMergeReceipt{}); ok {
		t.Error("a receipt without sources yielded commits")
	}
	commits, ok := worktreeMergeTargetAbsorptionCommits(WorktreeMergeReceipt{
		Sources:   []WorktreeMergeSource{{SHA: "b"}, {SHA: "a"}},
		Candidate: WorktreeMergeCandidate{SHA: "c"}, PublishedCandidateSHA: "c", LandingSHA: "d",
	})
	if !ok || strings.Join(commits, ",") != "a,b,c,d" {
		t.Errorf("commits = %v, %t; want sorted unique a,b,c,d", commits, ok)
	}
}

// descendantCIReceipt is the 2026-12-06 sneat-sites shape: landed by PR, its
// required check never registered on the landing commit, so its own
// post-target CI stays pending forever.
func descendantCIReceipt(now time.Time) WorktreeMergeReceipt {
	return WorktreeMergeReceipt{Status: WorktreeMergeChecksPending, Repository: "o/r", Target: "main", LandingSHA: "landing",
		UpdatedAt:          now.Add(-time.Hour),
		Checks:             githubchecks.PullRequestWaitResult{Status: githubchecks.PullRequestWaitPending, Head: "landing"},
		ValidationDeferral: &WorktreeMergeValidationDeferral{Route: WorktreeMergeRoutePullRequest}}
}

func TestTargetAbsorptionRouteAdmitsOnlyLandingsWhoseOwnCINeverConcluded(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	if descendant, err := worktreeMergeTargetAbsorptionRoute(descendantCIReceipt(now), now); err != nil || !descendant {
		t.Fatalf("pending landing CI route = %t, %v; want descendant route", descendant, err)
	}
	unrecorded := descendantCIReceipt(now)
	unrecorded.Checks = githubchecks.PullRequestWaitResult{}
	if descendant, err := worktreeMergeTargetAbsorptionRoute(unrecorded, now); err != nil || !descendant {
		t.Fatalf("unrecorded landing CI route = %t, %v; want descendant route", descendant, err)
	}
	passed := descendantCIReceipt(now)
	passed.Checks.Status = githubchecks.PullRequestWaitPassed
	if descendant, err := worktreeMergeTargetAbsorptionRoute(passed, now); err != nil || descendant {
		t.Fatalf("own passed landing CI route = %t, %v; want the ordinary route", descendant, err)
	}
	for name, test := range map[string]struct {
		edit func(*WorktreeMergeReceipt)
		want string
	}{
		"failed checks":       {func(r *WorktreeMergeReceipt) { r.Checks.Status = githubchecks.PullRequestWaitFailed }, "no passed post-target CI"},
		"checks_failed":       {func(r *WorktreeMergeReceipt) { r.Status = WorktreeMergeChecksFailed }, "no passed post-target CI"},
		"post-target failure": {func(r *WorktreeMergeReceipt) { r.Status = WorktreeMergePostTargetCIFailed }, "not eligible"},
		"passed other head": {func(r *WorktreeMergeReceipt) {
			r.Checks = githubchecks.PullRequestWaitResult{Status: githubchecks.PullRequestWaitPassed, Head: "other"}
		}, "no passed post-target CI"},
		"direct CI deferral": {func(r *WorktreeMergeReceipt) {
			r.ValidationDeferral = &WorktreeMergeValidationDeferral{Route: WorktreeMergeRouteDirect}
		}, "no passed post-target CI"},
		"recently updated": {func(r *WorktreeMergeReceipt) { r.UpdatedAt = now.Add(-time.Minute) }, "updated less than"},
	} {
		receipt := descendantCIReceipt(now)
		test.edit(&receipt)
		if descendant, err := worktreeMergeTargetAbsorptionRoute(receipt, now); descendant || err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: route = %t, %v; want refusal containing %q", name, descendant, err, test.want)
		}
	}
}

func TestDescendantTargetChecksObservationUsesLandsPostTargetRuleAndRequiresPassed(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	receipt := descendantCIReceipt(now)
	receipt.AllowUnfenced = true
	clock := func() time.Time { return now }
	observed := func(result githubchecks.PullRequestWaitResult, err error) targetDescendantChecksObserver {
		return func(_ context.Context, options githubchecks.PullRequestWaitOptions) (githubchecks.PullRequestWaitResult, error) {
			want := githubchecks.PullRequestWaitOptions{Repository: "o/r", Target: "main", Head: "descendant", AllowTargetDescendant: true, AllowUnfenced: true,
				Slice: worktreeMergeTargetDescendantChecksSlice, CheckPollInterval: githubchecks.DefaultCheckPollInterval}
			if !reflect.DeepEqual(options, want) {
				t.Errorf("observation options = %+v, want %+v", options, want)
			}
			return result, err
		}
	}
	required := []githubchecks.RequiredRemoteCheck{{Name: "Landings", IntegrationID: 15368}}
	passed := githubchecks.PullRequestWaitResult{Status: githubchecks.PullRequestWaitPassed, Head: "descendant", ObservedTargetHead: "later",
		RequiredChecks: required, RequiredChecksAuthority: "ruleset"}
	proof, err := observeWorktreeMergeTargetDescendantChecks(context.Background(), receipt, "descendant", observed(passed, nil), clock)
	want := &TargetDescendantChecksProof{Head: "descendant", Status: githubchecks.PullRequestWaitPassed, ObservedTargetHead: "later",
		RequiredChecks: required, RequiredChecksAuthority: "ruleset", ObservedAt: now}
	if err != nil || !reflect.DeepEqual(proof, want) {
		t.Fatalf("passed descendant proof = %+v, %v; want %+v", proof, err, want)
	}
	if _, err := observeWorktreeMergeTargetDescendantChecks(context.Background(), receipt, "landing", nil, clock); err == nil || !strings.Contains(err.Error(), "has not moved past it") {
		t.Errorf("target at the landing itself = %v", err)
	}
	for name, test := range map[string]struct {
		result githubchecks.PullRequestWaitResult
		err    error
		want   string
	}{
		"pending":       {githubchecks.PullRequestWaitResult{Status: githubchecks.PullRequestWaitPending, Head: "descendant", Reason: "not registered"}, nil, "not registered"},
		"failed":        {githubchecks.PullRequestWaitResult{Status: githubchecks.PullRequestWaitFailed, Head: "descendant"}, nil, "has not passed"},
		"other head":    {githubchecks.PullRequestWaitResult{Status: githubchecks.PullRequestWaitPassed, Head: "other"}, nil, "has not passed"},
		"observer fail": {githubchecks.PullRequestWaitResult{}, errors.New("github down"), "github down"},
	} {
		if proof, err := observeWorktreeMergeTargetDescendantChecks(context.Background(), receipt, "descendant", observed(test.result, test.err), clock); proof != nil || err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: proof = %+v, %v; want refusal containing %q", name, proof, err, test.want)
		}
	}
}

func TestDescendantTargetChecksEvidenceValidatesAgainstReceiptAndAcknowledgedTarget(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	receipt := descendantCIReceipt(now)
	valid := WorktreeMergeTargetAbsorbedAcknowledgement{TargetSHA: "descendant",
		DescendantTargetChecks: &TargetDescendantChecksProof{Head: "descendant", Status: githubchecks.PullRequestWaitPassed, ObservedAt: now}}
	if !worktreeMergeTargetDescendantChecksProve(receipt, valid) {
		t.Fatal("passed descendant evidence was refused")
	}
	if worktreeMergeTargetDescendantChecksProve(receipt, WorktreeMergeTargetAbsorbedAcknowledgement{TargetSHA: "descendant"}) {
		t.Error("an acknowledgement without evidence released a receipt lacking its own landing CI")
	}
	ownPassed := receipt
	ownPassed.Checks.Status = githubchecks.PullRequestWaitPassed
	if !worktreeMergeTargetDescendantChecksProve(ownPassed, WorktreeMergeTargetAbsorbedAcknowledgement{TargetSHA: "landing"}) {
		t.Error("an acknowledgement without evidence for a receipt with its own passed CI was refused")
	}
	if !worktreeMergeTargetDescendantChecksProve(WorktreeMergeReceipt{Status: WorktreeMergePrepared}, WorktreeMergeTargetAbsorbedAcknowledgement{TargetSHA: "t"}) {
		t.Error("an acknowledgement for an unlanded receipt was refused")
	}
	for name, edit := range map[string]func(*WorktreeMergeReceipt, *TargetDescendantChecksProof){
		"head is not the target": func(_ *WorktreeMergeReceipt, p *TargetDescendantChecksProof) { p.Head = "other" },
		"status not passed": func(_ *WorktreeMergeReceipt, p *TargetDescendantChecksProof) {
			p.Status = githubchecks.PullRequestWaitPending
		},
		"no observation time": func(_ *WorktreeMergeReceipt, p *TargetDescendantChecksProof) { p.ObservedAt = time.Time{} },
		"head is the landing": func(r *WorktreeMergeReceipt, _ *TargetDescendantChecksProof) { r.LandingSHA = "descendant" },
		"receipt checks failed": func(r *WorktreeMergeReceipt, _ *TargetDescendantChecksProof) {
			r.Checks.Status = githubchecks.PullRequestWaitFailed
		},
		"receipt own CI passed": func(r *WorktreeMergeReceipt, _ *TargetDescendantChecksProof) {
			r.Checks.Status = githubchecks.PullRequestWaitPassed
		},
		"direct-route CI pending": func(r *WorktreeMergeReceipt, _ *TargetDescendantChecksProof) {
			r.ValidationDeferral.Route = WorktreeMergeRouteDirect
		},
	} {
		tampered, proof := receipt, *valid.DescendantTargetChecks
		deferral := *receipt.ValidationDeferral
		tampered.ValidationDeferral = &deferral
		edit(&tampered, &proof)
		ack := valid
		ack.DescendantTargetChecks = &proof
		if worktreeMergeTargetDescendantChecksProve(tampered, ack) {
			t.Errorf("%s: evidence was accepted", name)
		}
	}
}

func TestTargetAbsorbedAcknowledgementIDIsUnchangedWithoutDescendantEvidence(t *testing.T) {
	t.Parallel()
	ack := WorktreeMergeTargetAbsorbedAcknowledgement{ReceiptPath: "/r.json", ReceiptSHA256: "sha", ReceiptID: "id", ReceiptStatus: WorktreeMergeLanded,
		Lane: "lane", Repository: "o/r", Target: "main", TargetSHA: "t", ProvedCommits: []string{"a", "b"}, Actor: "actor", Reason: "reason",
		RecordedAt: time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)}
	// Pinned from the implementation before descendant evidence existed.
	const pinned = "2d4df310c9e31cbfd17adc32f3579c3c23711ab043620ea57799355987113abc"
	if got := worktreeMergeTargetAbsorbedAcknowledgementID(ack); got != pinned {
		t.Fatalf("acknowledgement ID = %s, want unchanged %s", got, pinned)
	}
	ack.DescendantTargetChecks = &TargetDescendantChecksProof{Head: "t", Status: githubchecks.PullRequestWaitPassed}
	if worktreeMergeTargetAbsorbedAcknowledgementID(ack) == pinned {
		t.Fatal("descendant evidence is not bound into the acknowledgement ID")
	}
}

func TestTargetAbsorbedReasonNamesDescendantProof(t *testing.T) {
	t.Parallel()
	receipt := WorktreeMergeReceipt{Target: "main", LandingSHA: "landing"}
	if got := worktreeMergeTargetAbsorbedReason(receipt, "t", nil); got != "every recorded commit is an ancestor of freshly fetched main at t; nothing is left to land" {
		t.Errorf("ordinary reason = %q", got)
	}
	got := worktreeMergeTargetAbsorbedReason(receipt, "t", &TargetDescendantChecksProof{Head: "t"})
	if !strings.HasSuffix(got, "; landing landing has no post-target CI of its own, descendant target t passed required checks") {
		t.Errorf("descendant reason = %q", got)
	}
}
