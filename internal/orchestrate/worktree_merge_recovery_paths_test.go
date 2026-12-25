package orchestrate

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/githubchecks"
	"github.com/sneat-dev/wb/internal/runner"
)

// This file answers one question for every state a merge receipt can persist:
// which supported command moves it on, or gives its lane back? A receipt
// without such a command holds its (repository, target) lane forever.
//
// Phases and statuses are read from the source, so a new one without a row
// fails here. Each exit runs the command's own eligibility function, so a
// narrowed gate fails here too. Those functions judge the receipt alone; the
// test named beside each exit covers the Git and GitHub evidence.

// recoveryLoss is something that can happen to the work outside the receipt.
type recoveryLoss string

const (
	nothingLost     recoveryLoss = "nothing lost"
	candidateGone   recoveryLoss = "candidate worktree gone"
	sourceGone      recoveryLoss = "source worktree gone"
	pullRequestShut recoveryLoss = "pull request closed unmerged"
	targetAdvanced  recoveryLoss = "target advanced"
	alreadyInTarget recoveryLoss = "work already in the target"
)

// recoveryExit is the way out of one row after one loss. Exactly one of gate,
// becomes and gap is set.
type recoveryExit struct {
	verb  string // subcommand of `wb worktree merge`
	gate  func(*testing.T, WorktreeMergeReceipt) error
	proof string // end-to-end test of the evidence the gate cannot see
	// becomes names the row that resume records before it stops. That row
	// must have its own way out after the same loss.
	becomes string
	// gap explains a loss that has no way out yet.
	gap string
}

type recoveryRow struct {
	name   string
	phases []WorktreeMergePhase
	status WorktreeMergeStatus
	writer string // function that persists the state, or writtenByOlderVersions
	shape  func(*WorktreeMergeReceipt)
	exits  map[recoveryLoss]recoveryExit
	// asRevert also checks the same state of a forward revert, which has no
	// source branches.
	asRevert bool
}

const writtenByOlderVersions = "an older WB version"

var (
	prepareOnly = []WorktreeMergePhase{WorktreeMergePhasePrepare}
	landOnly    = []WorktreeMergePhase{WorktreeMergePhaseLand}
	revertOnly  = []WorktreeMergePhase{WorktreeMergePhaseRevert}
	// A pull request merged while its receipt was still in prepare is recorded
	// as landed without leaving that phase.
	landedPhases = []WorktreeMergePhase{WorktreeMergePhasePrepare, WorktreeMergePhaseLand}
)

const sourceGoneGap = "acknowledge-unpublished-conflict releases a lane only while every source checkout is preserved. " +
	"Releasing it without one needs a weaker proof, which is a design decision."

func resumeWith(proof string) recoveryExit {
	return recoveryExit{verb: "resume", gate: resumeGate, proof: proof}
}

func resumeRecords(row, proof string) recoveryExit {
	return recoveryExit{verb: "resume", becomes: row, proof: proof}
}

var (
	restartPrepare = recoveryExit{
		verb: "prepare", proof: "TestE2ELosingACheckoutLeavesAnUnpublishedReceiptAWayOut",
		gate: func(_ *testing.T, receipt WorktreeMergeReceipt) error {
			if !prepareRestartsReceipt(receipt) {
				return errors.New("prepare does not restart this receipt")
			}
			return nil
		},
	}
	// The next prepare on the lane skips the receipt.
	releaseUnpublished = recoveryExit{verb: "prepare", gate: releasedGate, proof: "TestE2ELosingACheckoutLeavesAnUnpublishedReceiptAWayOut"}
	releaseAbsorbed    = recoveryExit{verb: "prepare", gate: absorbedGate, proof: "TestE2ESweepTargetAbsorbedReceiptsDryRunThenApply"}
	revertAgain        = recoveryExit{verb: "revert", gate: revertGate, proof: "TestE2EStoppedRevertCanBeResumedOrPreparedAgain"}
	revertLanding      = recoveryExit{verb: "revert", gate: revertGate, proof: "TestE2EConflictingRevertLeavesTheLandedReceiptAndCanRunAgain"}
	// With the candidate gone, the operator closes the pull request first.
	retirePublication = recoveryExit{
		verb: "acknowledge-retired-publication", proof: "TestAcknowledgeRetiredPublicationProvesClosedPullRequestAndFreesLane",
		gate: func(_ *testing.T, receipt WorktreeMergeReceipt) error {
			return validateRetiredPublicationReceipt(receipt, receipt.ReceiptPath)
		},
	}
	acknowledgeConflict = recoveryExit{
		verb: "acknowledge-unpublished-conflict", proof: "TestE2EUnpublishedConflictAcknowledgementPreservesWorkAndReleasesExactLane",
		gate: func(_ *testing.T, receipt WorktreeMergeReceipt) error {
			return validateUnpublishedConflictReceipt(receipt)
		},
	}
	unprovedSourceLoss = recoveryExit{gap: sourceGoneGap}
)

func recoveryRows() []recoveryRow {
	const (
		conflictWithoutSHA = "prepare conflict without a recorded candidate"
		prepareConflict    = "unpublished prepare conflict"
		publishedPrepare   = "published prepare conflict"
		landConflict       = "unpublished land conflict"
		publishedLand      = "published land conflict"
		revertConflict     = "conflicted revert"

		lostCheckout = "TestE2ELosingACheckoutLeavesAnUnpublishedReceiptAWayOut"
		closedPR     = "TestE2EResumeHandsAClosedPullRequestToItsAcknowledgement"
		driftRebase  = "TestE2ELandWorktreeMergeAlreadyContainedAfterTargetDriftRebase"
		driftRefresh = "TestE2ELandWorktreeMergeRefreshesPublishedCandidateForTargetDrift"
		interrupted  = "TestE2EOrdinaryPreparingPlanFailureResumesNormalJourney"
		revalidated  = "TestE2ELandWorktreeMergeLandPhaseResumeRevalidatesAdvancedCandidateThenPushes"
		validated    = "TestLandWorktreeMergeRevalidatesValidationFailedReceiptThenPublishes"
		advanced     = "TestE2EResumeWorktreeMergeAdvancesResolvedConflictCandidateDescendant"
		withoutSHA   = "TestE2EResumeWorktreeMergeRecoversResolvedConflictWithEmptyCandidateSHA"
		failedPR     = "TestE2EResumeOpensThePullRequestThatFailedToOpenAfterThePush"
		landedDrift  = "TestE2EResumeWorktreeMergeAcceptsPostLandingTargetDescendant"
		landedTail   = "TestE2ELandOwnerResumedLandingPreservesCanonicalAndCleanupFailures"
		landedChecks = "TestE2ELandOwnerResumedTargetChecksKeepPendingAndHardFailureReceipts"
		goneCleanup  = "TestAcknowledgeMissingCleanupRecoversOnlyAfterExactAssetsAreGone"
	)
	noSHA := func(r *WorktreeMergeReceipt) { r.Candidate.SHA = "" }
	published := func(r *WorktreeMergeReceipt) {
		r.PullRequest, r.PublishedCandidateSHA = "https://github.com/acme/app/pull/7", r.Candidate.SHA
	}
	landed := func(r *WorktreeMergeReceipt) {
		published(r)
		r.PreviousTargetSHA, r.LandingSHA, r.Cleanup = r.TargetSHA, "landing", true
		r.Checks = githubchecks.PullRequestWaitResult{Status: githubchecks.PullRequestWaitPassed, Head: "landing"}
	}
	revert := func(r *WorktreeMergeReceipt) {
		r.RevertOf = &WorktreeMergeRevertReceipt{PreviousTargetSHA: "before", LandingSHA: "landed", CandidateSHA: "reverted"}
		r.Sources = nil
	}
	// The usual way out of an open receipt, by what it already published.
	unpublished := func(row, resumed, drifted string) map[recoveryLoss]recoveryExit {
		return map[recoveryLoss]recoveryExit{
			nothingLost: resumeWith(resumed), targetAdvanced: resumeWith(drifted), alreadyInTarget: releaseAbsorbed,
			candidateGone: resumeRecords(row, lostCheckout), sourceGone: resumeRecords(row, lostCheckout),
		}
	}
	open := func(row, resumed string) map[recoveryLoss]recoveryExit {
		return map[recoveryLoss]recoveryExit{
			nothingLost: resumeWith(resumed), targetAdvanced: resumeWith(driftRefresh), alreadyInTarget: releaseAbsorbed,
			candidateGone: resumeRecords(row, closedPR), sourceGone: resumeRecords(row, lostCheckout), pullRequestShut: resumeRecords(row, closedPR),
		}
	}
	stopped := func(resumed string) map[recoveryLoss]recoveryExit {
		return map[recoveryLoss]recoveryExit{
			nothingLost: resumeWith(resumed), targetAdvanced: resumeWith(driftRefresh), alreadyInTarget: releaseAbsorbed,
			candidateGone: retirePublication, sourceGone: retirePublication, pullRequestShut: retirePublication,
		}
	}
	afterLanding := func(resumed string) map[recoveryLoss]recoveryExit {
		return map[recoveryLoss]recoveryExit{
			nothingLost: resumeWith(resumed), targetAdvanced: resumeWith(landedDrift),
			candidateGone: resumeWith(goneCleanup), sourceGone: resumeWith(goneCleanup),
		}
	}
	unpublishedRevert := map[recoveryLoss]recoveryExit{
		nothingLost:     resumeWith("TestE2EStoppedRevertCanBeResumedOrPreparedAgain"),
		targetAdvanced:  resumeWith("TestE2EStoppedRevertCanBeResumedOrPreparedAgain"),
		alreadyInTarget: resumeWith("TestE2EResumeRetiresARevertTheTargetAlreadyHas"), candidateGone: revertAgain,
	}

	interruptedPrepare := func(row string) map[recoveryLoss]recoveryExit {
		exits := unpublished(row, interrupted, interrupted)
		exits[alreadyInTarget] = resumeWith("TestE2ELandWorktreeMergeAlreadyContainedBeforePrepare")
		return exits
	}
	beforeCandidate := interruptedPrepare(conflictWithoutSHA)
	for _, loss := range []recoveryLoss{nothingLost, targetAdvanced, alreadyInTarget} {
		beforeCandidate[loss] = recoveryExit{verb: "prepare", gate: samePrepareGate, proof: interrupted}
	}
	interruptedRefresh := open(publishedPrepare, interrupted)
	interruptedRefresh[alreadyInTarget] = resumeWith("TestE2ELandWorktreeMergeAlreadyContainedBeforePrepare")
	releasedConflict := func(resumed string) map[recoveryLoss]recoveryExit {
		return map[recoveryLoss]recoveryExit{
			nothingLost: resumeWith(resumed), targetAdvanced: resumeWith("TestE2EResumeWorktreeMergeRecoversResolvedTargetDriftConflictWithHistoricalClaimBase"),
			alreadyInTarget: releaseAbsorbed, candidateGone: releaseUnpublished, sourceGone: releaseUnpublished,
		}
	}
	heldConflict := func(nothing recoveryExit) map[recoveryLoss]recoveryExit {
		return map[recoveryLoss]recoveryExit{
			nothingLost: nothing, targetAdvanced: nothing, alreadyInTarget: releaseAbsorbed,
			candidateGone: restartPrepare, sourceGone: unprovedSourceLoss,
		}
	}

	return []recoveryRow{
		{name: "interrupted before the candidate", phases: prepareOnly, status: WorktreeMergePreparing, writer: "newPreparingWorktreeMergeReceipt", shape: noSHA, exits: beforeCandidate},
		{name: "interrupted before validation", phases: prepareOnly, status: WorktreeMergePreparing, writer: "prepareWorktreeMerge", exits: interruptedPrepare(prepareConflict)},
		{name: "interrupted refresh of a published candidate", phases: prepareOnly, status: WorktreeMergePreparing, writer: "newPreparingWorktreeMergeReceipt", shape: published, exits: interruptedRefresh},
		{name: "prepared", phases: prepareOnly, status: WorktreeMergePrepared, writer: "prepareWorktreeMerge", exits: unpublished(prepareConflict, "TestLandWorktreeMergeDirectWalksExactRemoteJourney", driftRebase)},
		{name: "prepared refresh", phases: prepareOnly, status: WorktreeMergePrepared, writer: "prepareWorktreeMerge", shape: published, exits: open(publishedPrepare, driftRefresh)},
		{name: "failed validation of a recovered candidate", phases: prepareOnly, status: WorktreeMergeValidationFailed, writer: "landWorktreeMerge", shape: noSHA, exits: unpublished(conflictWithoutSHA, withoutSHA, withoutSHA)},
		{name: "failed validation", phases: prepareOnly, status: WorktreeMergeValidationFailed, writer: "prepareWorktreeMerge", exits: unpublished(prepareConflict, validated, validated)},
		{name: "failed validation of a refresh", phases: prepareOnly, status: WorktreeMergeValidationFailed, writer: "prepareWorktreeMerge", shape: published, exits: stopped(validated)},
		{name: conflictWithoutSHA, phases: prepareOnly, status: WorktreeMergeConflict, writer: "prepareWorktreeMerge", shape: noSHA, exits: releasedConflict(withoutSHA)},
		{name: prepareConflict, phases: prepareOnly, status: WorktreeMergeConflict, writer: "prepareWorktreeMerge", exits: releasedConflict(advanced)},
		{name: publishedPrepare, phases: prepareOnly, status: WorktreeMergeConflict, writer: "prepareWorktreeMerge", shape: published, exits: stopped("TestE2EPublishedPrepareConflictRecoveryResumesExistingPullRequest")},
		{name: "published prepare conflict without a recorded candidate", phases: prepareOnly, status: WorktreeMergeConflict, writer: writtenByOlderVersions,
			shape: func(r *WorktreeMergeReceipt) { published(r); noSHA(r) }, exits: stopped("TestE2EPublishedPrepareConflictRecoveryResumesExistingPullRequest")},
		{name: "unreadable pull request before landing", phases: prepareOnly, status: WorktreeMergeChecksPending, writer: "landWorktreeMerge", shape: published, exits: open(publishedPrepare, "TestResumeWorktreeMergeAdoptsExistingExactHeadPullRequest")},

		{name: "ready to publish", phases: landOnly, status: WorktreeMergePrepared, writer: "landWorktreeMerge", exits: unpublished(landConflict, "TestE2EUnpublishedPrePushConflictRerunsHookOnResume", driftRebase)},
		{name: "ready to publish again", phases: landOnly, status: WorktreeMergePrepared, writer: "landWorktreeMerge", shape: published, exits: open(publishedLand, driftRefresh), asRevert: true},
		{name: "failed validation while landing", phases: landOnly, status: WorktreeMergeValidationFailed, writer: "landWorktreeMerge", exits: unpublished(landConflict, revalidated, revalidated)},
		{name: "failed validation of a published candidate", phases: landOnly, status: WorktreeMergeValidationFailed, writer: "landWorktreeMerge", shape: published, exits: stopped(revalidated), asRevert: true},
		{name: "refused pre-push gate", phases: landOnly, status: WorktreeMergeConflict, writer: "landWorktreeMerge", shape: func(r *WorktreeMergeReceipt) {
			r.Failure = "managed pre-push gate failed before opening the push connection"
		}, exits: heldConflict(resumeWith("TestE2EUnpublishedPrePushConflictRerunsHookOnResume"))},
		{name: landConflict, phases: landOnly, status: WorktreeMergeConflict, writer: "landWorktreeMerge", exits: heldConflict(acknowledgeConflict)},
		{name: "pushed without a pull request", phases: landOnly, status: WorktreeMergeConflict, writer: "landWorktreeMerge", shape: func(r *WorktreeMergeReceipt) {
			r.PublishedCandidateSHA = r.Candidate.SHA
		}, exits: func() map[recoveryLoss]recoveryExit {
			exits := heldConflict(resumeWith(failedPR))
			restart := restartPrepare
			restart.proof = "TestE2EPrepareRestartsAPushedCandidateThatWasDiscarded"
			exits[candidateGone] = restart
			return exits
		}()},
		{name: publishedLand, phases: landOnly, status: WorktreeMergeConflict, writer: "landWorktreeMerge", shape: published, exits: stopped(driftRefresh), asRevert: true},
		{name: "conflict after a recorded landing", phases: landedPhases, status: WorktreeMergeConflict, writer: writtenByOlderVersions, shape: landed,
			exits: afterLanding("TestE2EResumeKeepsALandingWhoseConflictCandidateHadAdvanced"), asRevert: true},
		{name: "published", phases: landOnly, status: WorktreeMergePublished, writer: "landWorktreeMerge", shape: published, exits: open(publishedLand, "TestResumeWorktreeMergeAdoptsExistingExactHeadPullRequest"), asRevert: true},
		{name: "waiting for pull-request checks", phases: landOnly, status: WorktreeMergeChecksPending, writer: "landWorktreeMergePullRequest", shape: published, exits: open(publishedLand, "TestResumeWorktreeMergeAdoptsExistingExactHeadPullRequest"), asRevert: true},
		{name: "waiting for target checks", phases: landedPhases, status: WorktreeMergeChecksPending, writer: "landWorktreeMerge", shape: landed, exits: afterLanding(landedChecks), asRevert: true},
		{name: "failed pull-request checks", phases: landOnly, status: WorktreeMergeChecksFailed, writer: "landWorktreeMergePullRequest", shape: published, exits: stopped(driftRefresh), asRevert: true},
		{name: "landed", phases: landedPhases, status: WorktreeMergeLanded, writer: "landWorktreeMerge", shape: landed, exits: afterLanding(landedTail), asRevert: true},
		{name: "blocked canonical sync", phases: landedPhases, status: WorktreeMergeCanonicalSyncBlocked, writer: "landWorktreeMerge", shape: landed, exits: afterLanding(landedTail), asRevert: true},
		{name: "failed target checks", phases: landedPhases, status: WorktreeMergePostTargetCIFailed, writer: "landWorktreeMerge", shape: func(r *WorktreeMergeReceipt) {
			landed(r)
			r.Checks.Status = githubchecks.PullRequestWaitFailed
		}, exits: map[recoveryLoss]recoveryExit{
			nothingLost: revertLanding, targetAdvanced: revertLanding, candidateGone: revertLanding, sourceGone: revertLanding,
		}, asRevert: true},

		{name: "prepared revert", phases: revertOnly, status: WorktreeMergePrepared, writer: "prepareWorktreeMergeRevertWithRunner", shape: revert, exits: map[recoveryLoss]recoveryExit{
			nothingLost: unpublishedRevert[nothingLost], targetAdvanced: unpublishedRevert[targetAdvanced], alreadyInTarget: unpublishedRevert[alreadyInTarget],
			candidateGone: resumeRecords(revertConflict, "TestE2EStoppedRevertCanBeResumedOrPreparedAgain"),
		}},
		{name: "failed validation of a revert", phases: revertOnly, status: WorktreeMergeValidationFailed, writer: "landWorktreeMerge", shape: revert, exits: unpublishedRevert},
		{name: revertConflict, phases: []WorktreeMergePhase{WorktreeMergePhaseRevert, WorktreeMergePhaseLand}, status: WorktreeMergeConflict, writer: "landWorktreeMerge", shape: revert, exits: unpublishedRevert},
		{name: "revert ready to publish", phases: landOnly, status: WorktreeMergePrepared, writer: "landWorktreeMerge", shape: revert, exits: unpublishedRevert},
		{name: "failed validation of a landing revert", phases: landOnly, status: WorktreeMergeValidationFailed, writer: "landWorktreeMerge", shape: revert, exits: unpublishedRevert},
	}
}

// unreachableRecoveryStates names the (phase, status) pairs nothing persists.
func unreachableRecoveryStates() map[WorktreeMergePhase]map[WorktreeMergeStatus]string {
	const (
		landFirst   = "landWorktreeMerge records the land phase before it publishes or observes checks"
		prepareOnly = "only prepare records an interrupted candidate, and it starts in the prepare phase"
		noRevertPR  = "a revert enters the land phase before it can have a pull request or a landing"
	)
	return map[WorktreeMergePhase]map[WorktreeMergeStatus]string{
		WorktreeMergePhasePrepare: {WorktreeMergePublished: landFirst, WorktreeMergeChecksFailed: landFirst},
		WorktreeMergePhaseLand:    {WorktreeMergePreparing: prepareOnly},
		WorktreeMergePhaseRevert: {
			WorktreeMergePreparing: prepareOnly, WorktreeMergePublished: noRevertPR, WorktreeMergeChecksPending: noRevertPR,
			WorktreeMergeChecksFailed: noRevertPR, WorktreeMergeLanded: noRevertPR, WorktreeMergeCanonicalSyncBlocked: noRevertPR,
			WorktreeMergePostTargetCIFailed: noRevertPR,
		},
	}
}

// resumeGate runs the checks by which LandWorktreeMerge decides, from the
// receipt alone, that it can never continue.
func resumeGate(t *testing.T, receipt WorktreeMergeReceipt) error {
	t.Helper()
	if receipt.Candidate.SHA == "" {
		if publishedPrepareConflictShaped(receipt) {
			return validatePublishedPrepareConflictReceipt(receipt)
		}
		return validateResolvedCandidateRecoveryReceipt(receipt)
	}
	if receipt.Status == WorktreeMergePreparing {
		return validatePreparingWorktreeMergeCandidateWithRunner(t.Context(), cleanCheckoutRunner(receipt), receipt)
	}
	if _, err := ownsConflictCandidateAdvance(receipt); err != nil {
		return err
	}
	_, err := conflictCandidateAdvanceNeedsValidation(receipt)
	return err
}

func samePrepareGate(t *testing.T, receipt WorktreeMergeReceipt) error {
	t.Helper()
	return validateExactPreparingWorktreeMergeReceiptWithRunner(t.Context(), cleanCheckoutRunner(receipt), receipt, receipt.Lane, receipt.ID, receipt.Sources)
}

func releasedGate(t *testing.T, receipt WorktreeMergeReceipt) error {
	t.Helper()
	released, err := worktreeMergeReceiptReleasedByRecordedEvidence(t.Context(), t.TempDir(), cleanCheckoutRunner(receipt), receipt)
	if err == nil && !released {
		err = errors.New("the receipt still holds its lane")
	}
	return err
}

func absorbedGate(_ *testing.T, receipt WorktreeMergeReceipt) error {
	if _, err := worktreeMergeTargetAbsorptionRoute(receipt, time.Now()); err != nil {
		return err
	}
	if _, ok := worktreeMergeTargetAbsorptionCommits(receipt); !ok {
		return errors.New("the receipt records no commits to prove absorbed")
	}
	return nil
}

func revertGate(_ *testing.T, receipt WorktreeMergeReceipt) error {
	_, err := forwardRevertIdentity(receipt)
	return err
}

// recoveryRunner answers Git for checkouts that are clean and at their
// recorded heads, and for a remote without the candidate branch.
type recoveryRunner struct {
	runner.Runner
	head string
}

func cleanCheckoutRunner(receipt WorktreeMergeReceipt) runner.Runner {
	return recoveryRunner{head: receipt.Candidate.SHA}
}

func (r recoveryRunner) RunOpts(_ context.Context, _ string, _ runner.RunOptions, name string, args ...string) (runner.Result, error) {
	switch {
	case name == "git" && args[0] == "status", name == "git" && args[0] == "ls-remote":
		return runner.Result{}, nil
	case name == "git" && args[0] == "rev-parse":
		return runner.Result{Stdout: r.head + "\n"}, nil
	case name == "git" && args[0] == "merge-base":
		return runner.Result{Stdout: args[1] + "\n"}, nil
	}
	return runner.Result{}, fmt.Errorf("unexpected command %s %v", name, args)
}

func recoveryReceipt(t *testing.T, row recoveryRow, phase WorktreeMergePhase, asRevert bool) WorktreeMergeReceipt {
	t.Helper()
	lane := worktreeMergeLaneID("acme/app", "main")
	sources := []WorktreeMergeSource{{Task: "source", Worktree: "/worktrees/source", Branch: "wb/source", SHA: "source"}}
	id := worktreeMergeOperationID(lane, sources)
	receipt := WorktreeMergeReceipt{
		SchemaVersion: WorktreeMergeSchemaVersion, ID: id, Lane: lane, Phase: phase, Status: row.status,
		Repository: "acme/app", Target: "main", TargetSHA: "target", Sources: sources,
		Candidate:   WorktreeMergeCandidate{Task: id, Worktree: "/worktrees/candidate", Branch: "wb/integration/main/candidate", SHA: "candidate"},
		Route:       WorktreeMergeRouteDecision{Route: WorktreeMergeRoutePullRequest},
		ReceiptPath: filepath.Join(t.TempDir(), "receipt.json"), UpdatedAt: time.Now().Add(-24 * time.Hour),
	}
	if row.shape != nil {
		row.shape(&receipt)
	}
	if asRevert {
		receipt.RevertOf = &WorktreeMergeRevertReceipt{PreviousTargetSHA: "before", LandingSHA: "landed", CandidateSHA: "reverted"}
		receipt.Sources = nil
	}
	return receipt
}

// lossesFor lists what can still go wrong for the work this receipt records.
func lossesFor(receipt WorktreeMergeReceipt) []recoveryLoss {
	losses := []recoveryLoss{nothingLost, candidateGone, targetAdvanced}
	if len(receipt.Sources) != 0 {
		losses = append(losses, sourceGone)
	}
	if receipt.LandingSHA == "" {
		losses = append(losses, alreadyInTarget)
		if receipt.PullRequest != "" {
			losses = append(losses, pullRequestShut)
		}
	}
	return losses
}

func TestEveryMergeReceiptStateHasAWayOut(t *testing.T) {
	t.Parallel()
	source := parseRecoverySource(t)
	capabilities, err := os.ReadFile(filepath.Join("..", "..", "ai", "capabilities.json"))
	if err != nil {
		t.Fatal(err)
	}
	rows := recoveryRows()
	byName := map[string]recoveryRow{}
	covered := map[string]bool{}
	for _, row := range rows {
		if _, duplicate := byName[row.name]; duplicate {
			t.Fatalf("two rows are named %q", row.name)
		}
		byName[row.name] = row
		for _, phase := range row.phases {
			covered[string(phase)+"/"+string(row.status)] = true
		}
		if row.writer != writtenByOlderVersions && !source.functionMentions(row.writer, source.statuses[string(row.status)]) {
			t.Errorf("row %q: %s does not write %s", row.name, row.writer, row.status)
		}
	}

	unreachable := unreachableRecoveryStates()
	for phase := range source.phases {
		for status := range source.statuses {
			if status == string(WorktreeMergeComplete) {
				continue // terminal: it holds nothing
			}
			reason := unreachable[WorktreeMergePhase(phase)][WorktreeMergeStatus(status)]
			if key := phase + "/" + status; covered[key] == (reason != "") {
				t.Errorf("%s needs either a row with its ways out or a reason why nothing persists it (row %t, reason %q)", key, covered[key], reason)
			}
		}
	}

	for _, row := range rows {
		for _, phase := range row.phases {
			for _, asRevert := range []bool{false, true} {
				if asRevert && !row.asRevert {
					continue
				}
				t.Run(fmt.Sprintf("%s/%s/revert %t", row.name, phase, asRevert), func(t *testing.T) {
					t.Parallel()
					receipt := recoveryReceipt(t, row, phase, asRevert)
					for _, loss := range lossesFor(receipt) {
						checkRecoveryExit(t, source, string(capabilities), byName, row, receipt, loss, asRevert)
					}
				})
			}
		}
	}
}

func checkRecoveryExit(t *testing.T, source recoverySource, capabilities string, rows map[string]recoveryRow, row recoveryRow, receipt WorktreeMergeReceipt, loss recoveryLoss, asRevert bool) {
	t.Helper()
	exit := row.exits[loss]
	if exit.gap != "" {
		return
	}
	if !strings.Contains(capabilities, strconv.Quote("wb worktree merge "+exit.verb)) {
		t.Errorf("%s: %q is not a supported merge command", loss, exit.verb)
	}
	if !source.tests[exit.proof] {
		t.Errorf("%s: test %q does not exist", loss, exit.proof)
	}
	if exit.becomes != "" {
		next, ok := rows[exit.becomes]
		if !ok || next.status != WorktreeMergeConflict || next.exits[loss].becomes != "" {
			t.Errorf("%s: %q is not a recorded conflict with its own way out", loss, exit.becomes)
			return
		}
		phase := next.phases[0]
		checkRecoveryExit(t, source, capabilities, rows, next, recoveryReceipt(t, next, phase, asRevert), loss, asRevert)
		return
	}
	if exit.gate == nil {
		t.Errorf("%s: %s/%s has no way out", loss, receipt.Phase, receipt.Status)
		return
	}
	if err := exit.gate(t, receipt); err != nil {
		t.Errorf("%s: %s refuses %s/%s: %v", loss, exit.verb, receipt.Phase, receipt.Status, err)
	}
}

// recoverySource is what the table is checked against: the declared phases and
// statuses, every production function, and every test in this package.
type recoverySource struct {
	phases, statuses map[string]string // value to constant name
	functions        map[string]*ast.FuncDecl
	tests            map[string]bool
}

func (s recoverySource) functionMentions(name, identifier string) bool {
	function := s.functions[name]
	if function == nil || identifier == "" {
		return false
	}
	found := false
	ast.Inspect(function, func(node ast.Node) bool {
		if use, ok := node.(*ast.Ident); ok && use.Name == identifier {
			found = true
		}
		return !found
	})
	return found
}

func parseRecoverySource(t *testing.T) recoverySource {
	t.Helper()
	source := recoverySource{phases: map[string]string{}, statuses: map[string]string{}, functions: map[string]*ast.FuncDecl{}, tests: map[string]bool{}}
	paths, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range paths {
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, declaration := range file.Decls {
			switch declaration := declaration.(type) {
			case *ast.FuncDecl:
				if strings.HasSuffix(path, "_test.go") {
					source.tests[declaration.Name.Name] = true
				} else if declaration.Recv == nil {
					source.functions[declaration.Name.Name] = declaration
				}
			case *ast.GenDecl:
				if declaration.Tok != token.CONST || strings.HasSuffix(path, "_test.go") {
					continue
				}
				for _, spec := range declaration.Specs {
					source.addConstant(t, spec.(*ast.ValueSpec))
				}
			}
		}
	}
	if len(source.phases) == 0 || len(source.statuses) == 0 {
		t.Fatal("no receipt phases or statuses found in the source")
	}
	return source
}

func (s recoverySource) addConstant(t *testing.T, spec *ast.ValueSpec) {
	t.Helper()
	kind, ok := spec.Type.(*ast.Ident)
	if !ok || kind.Name != "WorktreeMergePhase" && kind.Name != "WorktreeMergeStatus" {
		return
	}
	for index, name := range spec.Names {
		value, err := strconv.Unquote(spec.Values[index].(*ast.BasicLit).Value)
		if err != nil {
			t.Fatal(err)
		}
		if kind.Name == "WorktreeMergePhase" {
			s.phases[value] = name.Name
		} else {
			s.statuses[value] = name.Name
		}
	}
}
