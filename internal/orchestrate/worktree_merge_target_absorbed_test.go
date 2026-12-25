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
	reverted, ok := worktreeMergeTargetAbsorptionCommits(WorktreeMergeReceipt{
		RevertOf: &WorktreeMergeRevertReceipt{CandidateSHA: "a"}, Candidate: WorktreeMergeCandidate{SHA: "c"},
	})
	if !ok || strings.Join(reverted, ",") != "c" {
		t.Errorf("revert commits = %v, %t; want its own candidate c", reverted, ok)
	}
	if _, ok := worktreeMergeTargetAbsorptionCommits(WorktreeMergeReceipt{RevertOf: &WorktreeMergeRevertReceipt{CandidateSHA: "a"}}); ok {
		t.Error("a revert without a candidate yielded commits")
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

// The checks below mirror sneat-co/sneat-sites on 2026-12-14: landing
// 2e8232a carried deploy and CodeQL checks but never the required
// "Landings", which every later main commit ran and passed.
var (
	sneatSitesLandings     = githubchecks.RequiredRemoteCheck{Name: "Landings", IntegrationID: 15368}
	sneatSitesLandingRan   = []githubchecks.RemoteCheck{{Name: "deploy", Bucket: "pass", AppID: 15368}, {Name: "check-run:Analyze", Bucket: "pass", AppID: 15368}, {Name: "status:lint", Bucket: "skipping"}}
	sneatSitesDescendantOK = []githubchecks.RemoteCheck{{Name: "Landings", Bucket: "pass", AppID: 15368}, {Name: "deploy", Bucket: "pass", AppID: 15368}, {Name: "Analyze", Bucket: "pass", AppID: 15368}, {Name: "lint", Bucket: "skipping"}}
)

func postTargetResult(status githubchecks.PullRequestWaitStatus, head string, checks []githubchecks.RemoteCheck, required ...githubchecks.RequiredRemoteCheck) githubchecks.PullRequestWaitResult {
	return githubchecks.PullRequestWaitResult{Status: status, Head: head, Checks: checks, RequiredChecks: required, Reason: string(status) + " reason"}
}

type scriptedObservation struct {
	result githubchecks.PullRequestWaitResult
	err    error
}

// scriptedChecks answers each observed head from script and records the heads
// in order, asserting every call uses land's post-target options.
func scriptedChecks(t *testing.T, script map[string]scriptedObservation, heads *[]string) targetDescendantChecksObserver {
	return func(ctx context.Context, options githubchecks.PullRequestWaitOptions) (githubchecks.PullRequestWaitResult, error) {
		*heads = append(*heads, options.Head)
		want := githubchecks.PullRequestWaitOptions{Repository: "o/r", Target: "main", Head: options.Head, AllowTargetDescendant: true, AllowUnfenced: true,
			Slice: worktreeMergeTargetDescendantChecksSlice, CheckPollInterval: githubchecks.DefaultCheckPollInterval}
		if !reflect.DeepEqual(options, want) {
			t.Errorf("observation options = %+v, want %+v", options, want)
		}
		if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > worktreeMergeTargetDescendantChecksSlice+worktreeMergeTargetDescendantChecksMargin {
			t.Errorf("observation deadline = %v, %t; want at most one slice plus margin", deadline, ok)
		}
		answer := script[options.Head]
		return answer.result, answer.err
	}
}

func sneatSitesScript() map[string]scriptedObservation {
	return map[string]scriptedObservation{
		"landing":    {result: postTargetResult(githubchecks.PullRequestWaitPending, "landing", sneatSitesLandingRan, sneatSitesLandings)},
		"descendant": {result: postTargetResult(githubchecks.PullRequestWaitPassed, "descendant", sneatSitesDescendantOK, sneatSitesLandings)},
	}
}

func observeSneatSites(t *testing.T, edit func(map[string]scriptedObservation), targetSHA string) (*TargetAbsorptionChecksProof, []string, error) {
	t.Helper()
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	receipt := descendantCIReceipt(now)
	receipt.AllowUnfenced = true
	script := sneatSitesScript()
	if edit != nil {
		edit(script)
	}
	var heads []string
	proof, err := observeWorktreeMergeTargetAbsorptionChecks(context.Background(), receipt, targetSHA, scriptedChecks(t, script, &heads), func() time.Time { return now })
	return proof, heads, err
}

func TestTargetAbsorptionChecksRestOnDescendantOnlyWhenLandingMissesOnlyUnregisteredRequiredChecks(t *testing.T) {
	t.Parallel()
	proof, heads, err := observeSneatSites(t, nil, "descendant")
	if err != nil || proof == nil || proof.Descendant == nil || strings.Join(heads, ",") != "landing,descendant" {
		t.Fatalf("sneat-sites shape = %+v, heads %v, %v; want a descendant proof after observing the landing first", proof, heads, err)
	}
	if got := proof.Landing.missingRequired(); strings.Join(got, ",") != "Landings" {
		t.Errorf("landing missing required = %v, want Landings", got)
	}
	if names := []string{proof.Landing.Checks[1].Name, proof.Landing.Checks[2].Name}; strings.Join(names, ",") != "Analyze,lint" {
		t.Errorf("recorded check names = %v, want check-run:/status: prefixes stripped", names)
	}

	landingPassed, heads, err := observeSneatSites(t, func(s map[string]scriptedObservation) {
		s["landing"] = scriptedObservation{result: postTargetResult(githubchecks.PullRequestWaitPassed, "landing", sneatSitesDescendantOK, sneatSitesLandings)}
	}, "descendant")
	if err != nil || landingPassed.Descendant != nil || landingPassed.Landing.Status != githubchecks.PullRequestWaitPassed || len(heads) != 1 {
		t.Fatalf("passed landing = %+v, heads %v, %v; want the landing's own pass without a descendant observation", landingPassed, heads, err)
	}
	if _, _, err := observeSneatSites(t, func(s map[string]scriptedObservation) {
		s["landing"] = scriptedObservation{result: postTargetResult(githubchecks.PullRequestWaitPassed, "landing", nil)}
	}, "landing"); err != nil {
		t.Errorf("passed landing that is the target itself = %v, want released by the normal route", err)
	}

	withLanding := func(status githubchecks.PullRequestWaitStatus, checks []githubchecks.RemoteCheck, required ...githubchecks.RequiredRemoteCheck) func(map[string]scriptedObservation) {
		return func(s map[string]scriptedObservation) {
			s["landing"] = scriptedObservation{result: postTargetResult(status, "landing", checks, required...)}
		}
	}
	withDescendant := func(result githubchecks.PullRequestWaitResult) func(map[string]scriptedObservation) {
		return func(s map[string]scriptedObservation) { s["descendant"] = scriptedObservation{result: result} }
	}
	docsOnly := []githubchecks.RemoteCheck{{Name: "Landings", Bucket: "pass", AppID: 15368}, {Name: "Analyze", Bucket: "pass", AppID: 15368}, {Name: "lint", Bucket: "skipping"}}
	skippedDeploy := []githubchecks.RemoteCheck{{Name: "Landings", Bucket: "pass", AppID: 15368}, {Name: "deploy", Bucket: "skipping"}, {Name: "Analyze", Bucket: "pass"}, {Name: "lint", Bucket: "skipping"}}
	for name, test := range map[string]struct {
		edit   func(map[string]scriptedObservation)
		target string
		want   string
	}{
		"landing failed": {withLanding(githubchecks.PullRequestWaitFailed, []githubchecks.RemoteCheck{{Name: "go", Bucket: "fail"}}, sneatSitesLandings), "descendant", "post-target CI is failed"},
		"landing extra check pending": {withLanding(githubchecks.PullRequestWaitPending,
			append([]githubchecks.RemoteCheck{{Name: "go", Bucket: "pending"}}, sneatSitesLandingRan...), sneatSitesLandings), "descendant", "post-target CI is pending"},
		"landing extra check failed": {withLanding(githubchecks.PullRequestWaitPending,
			append([]githubchecks.RemoteCheck{{Name: "go", Bucket: "fail"}}, sneatSitesLandingRan...), sneatSitesLandings), "descendant", "post-target CI is pending"},
		"landing pending without missing required": {withLanding(githubchecks.PullRequestWaitPending, sneatSitesLandingRan), "descendant", "post-target CI is pending"},
		"landing passed for another head": {func(s map[string]scriptedObservation) {
			s["landing"] = scriptedObservation{result: postTargetResult(githubchecks.PullRequestWaitPassed, "other", nil)}
		}, "descendant", "does not prove"},
		"target is the landing":             {nil, "landing", "has not moved past it"},
		"descendant lacks a landing check":  {withDescendant(postTargetResult(githubchecks.PullRequestWaitPassed, "descendant", docsOnly, sneatSitesLandings)), "descendant", "does not prove"},
		"descendant skipped a landing pass": {withDescendant(postTargetResult(githubchecks.PullRequestWaitPassed, "descendant", skippedDeploy, sneatSitesLandings)), "descendant", "does not prove"},
		"descendant empty policy":           {withDescendant(postTargetResult(githubchecks.PullRequestWaitPassed, "descendant", nil)), "descendant", "does not prove"},
		"descendant pending":                {withDescendant(postTargetResult(githubchecks.PullRequestWaitPending, "descendant", sneatSitesDescendantOK, sneatSitesLandings)), "descendant", "(pending)"},
		"descendant other head":             {withDescendant(postTargetResult(githubchecks.PullRequestWaitPassed, "other", sneatSitesDescendantOK, sneatSitesLandings)), "descendant", "does not prove"},
		"landing observer error": {func(s map[string]scriptedObservation) {
			s["landing"] = scriptedObservation{err: errors.New("github down")}
		}, "descendant", "github down"},
		"descendant observer error": {func(s map[string]scriptedObservation) {
			s["descendant"] = scriptedObservation{err: errors.New("github down")}
		}, "descendant", "observe post-target CI for descendant: github down"},
	} {
		if proof, _, err := observeSneatSites(t, test.edit, test.target); proof != nil || err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: proof = %+v, %v; want refusal containing %q", name, proof, err, test.want)
		}
	}
	if _, err := observeWorktreeMergeTargetAbsorptionChecks(context.Background(), descendantCIReceipt(time.Now()), "descendant", nil, time.Now); err == nil || !strings.Contains(err.Error(), "only a recorded acknowledgement") {
		t.Errorf("observation without an observer = %v", err)
	}
}

func TestTargetAbsorptionChecksEvidenceValidatesPersistedInvariantsOnRead(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	receipt := descendantCIReceipt(now)
	valid, _, err := observeSneatSites(t, nil, "descendant")
	if err != nil {
		t.Fatal(err)
	}
	ack := func(proof *TargetAbsorptionChecksProof) WorktreeMergeTargetAbsorbedAcknowledgement {
		return WorktreeMergeTargetAbsorbedAcknowledgement{TargetSHA: "descendant", PostTargetChecks: proof}
	}
	if !worktreeMergeTargetAbsorptionChecksProve(receipt, ack(valid)) {
		t.Fatal("valid descendant evidence was refused")
	}
	landingPassed := &TargetAbsorptionChecksProof{Landing: TargetChecksObservation{Head: "landing", Status: githubchecks.PullRequestWaitPassed, ObservedAt: now}}
	if !worktreeMergeTargetAbsorptionChecksProve(receipt, ack(landingPassed)) {
		t.Error("evidence of the landing's own re-observed pass was refused")
	}
	if worktreeMergeTargetAbsorptionChecksProve(receipt, ack(nil)) {
		t.Error("an acknowledgement without evidence released a receipt lacking its own landing CI")
	}
	ownPassed := receipt
	ownPassed.Checks.Status = githubchecks.PullRequestWaitPassed
	if !worktreeMergeTargetAbsorptionChecksProve(ownPassed, ack(nil)) {
		t.Error("an acknowledgement without evidence for a receipt with its own passed CI was refused")
	}
	if !worktreeMergeTargetAbsorptionChecksProve(WorktreeMergeReceipt{Status: WorktreeMergePrepared}, ack(nil)) {
		t.Error("an acknowledgement for an unlanded receipt was refused")
	}
	if worktreeMergeTargetAbsorptionChecksProve(ownPassed, ack(valid)) {
		t.Error("evidence was accepted for a receipt that recorded its own landing CI")
	}
	for name, edit := range map[string]func(*TargetAbsorptionChecksProof){
		"landing head is not the landing": func(p *TargetAbsorptionChecksProof) { p.Landing.Head = "other" },
		"landing not observed":            func(p *TargetAbsorptionChecksProof) { p.Landing.ObservedAt = time.Time{} },
		"landing missing nothing":         func(p *TargetAbsorptionChecksProof) { p.Landing.RequiredChecks = nil },
		"landing check failed": func(p *TargetAbsorptionChecksProof) {
			p.Landing.Checks = append([]TargetCheckOutcome{{Name: "go", Bucket: "fail"}}, p.Landing.Checks...)
		},
		"no descendant":                  func(p *TargetAbsorptionChecksProof) { p.Descendant = nil },
		"descendant is not the target":   func(p *TargetAbsorptionChecksProof) { p.Descendant.Head = "other" },
		"descendant is the landing":      func(p *TargetAbsorptionChecksProof) { p.Descendant.Head = "landing" },
		"descendant not passed":          func(p *TargetAbsorptionChecksProof) { p.Descendant.Status = githubchecks.PullRequestWaitPending },
		"descendant empty policy":        func(p *TargetAbsorptionChecksProof) { p.Descendant.RequiredChecks = nil },
		"descendant not observed":        func(p *TargetAbsorptionChecksProof) { p.Descendant.ObservedAt = time.Time{} },
		"descendant misses its required": func(p *TargetAbsorptionChecksProof) { p.Descendant.Checks = p.Descendant.Checks[1:] },
		"descendant check failed": func(p *TargetAbsorptionChecksProof) {
			p.Descendant.Checks = append([]TargetCheckOutcome{{Name: "extra", Bucket: "fail"}}, p.Descendant.Checks...)
		},
		"landing check absent on descendant": func(p *TargetAbsorptionChecksProof) {
			p.Landing.Checks = append([]TargetCheckOutcome{{Name: "go", Bucket: "pass"}}, p.Landing.Checks...)
		},
		"landing passed with a descendant": func(p *TargetAbsorptionChecksProof) { p.Landing.Status = githubchecks.PullRequestWaitPassed },
	} {
		tampered := *valid
		descendant := *valid.Descendant
		tampered.Descendant = &descendant
		edit(&tampered)
		if worktreeMergeTargetAbsorptionChecksProve(receipt, ack(&tampered)) {
			t.Errorf("%s: evidence was accepted", name)
		}
	}
}

func TestTargetAbsorbedAcknowledgementIDIsUnchangedWithoutPostTargetEvidence(t *testing.T) {
	t.Parallel()
	ack := WorktreeMergeTargetAbsorbedAcknowledgement{ReceiptPath: "/r.json", ReceiptSHA256: "sha", ReceiptID: "id", ReceiptStatus: WorktreeMergeLanded,
		Lane: "lane", Repository: "o/r", Target: "main", TargetSHA: "t", ProvedCommits: []string{"a", "b"}, Actor: "actor", Reason: "reason",
		RecordedAt: time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)}
	// Recomputed independently from the pre-change hash layout: each scalar
	// field and each proved commit followed by a NUL byte.
	const pinned = "2d4df310c9e31cbfd17adc32f3579c3c23711ab043620ea57799355987113abc"
	if got := worktreeMergeTargetAbsorbedAcknowledgementID(ack); got != pinned {
		t.Fatalf("acknowledgement ID = %s, want unchanged %s", got, pinned)
	}
	ack.PostTargetChecks = &TargetAbsorptionChecksProof{Landing: TargetChecksObservation{Head: "landing", Status: githubchecks.PullRequestWaitPassed}}
	if worktreeMergeTargetAbsorbedAcknowledgementID(ack) == pinned {
		t.Fatal("post-target evidence is not bound into the acknowledgement ID")
	}
}

func TestTargetAbsorbedReasonNamesWhatPostTargetCIProved(t *testing.T) {
	t.Parallel()
	receipt := WorktreeMergeReceipt{Target: "main", LandingSHA: "landing"}
	if got := worktreeMergeTargetAbsorbedReason(receipt, "t", nil); got != "every recorded commit is an ancestor of freshly fetched main at t; nothing is left to land" {
		t.Errorf("ordinary reason = %q", got)
	}
	if got := worktreeMergeTargetAbsorbedReason(receipt, "landing", &TargetAbsorptionChecksProof{}); !strings.HasSuffix(got, "; landing landing passed post-target checks when re-observed") {
		t.Errorf("re-observed landing reason = %q", got)
	}
	got := worktreeMergeTargetAbsorbedReason(receipt, "t", &TargetAbsorptionChecksProof{
		Landing:    TargetChecksObservation{RequiredChecks: []githubchecks.RequiredRemoteCheck{sneatSitesLandings}},
		Descendant: &TargetChecksObservation{Head: "t"},
	})
	if !strings.Contains(got, "required Landings never registered") || !strings.Contains(got, "descendant target t passed required checks") {
		t.Errorf("descendant reason = %q", got)
	}
}
