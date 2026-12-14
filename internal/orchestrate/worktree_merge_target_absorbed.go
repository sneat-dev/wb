package orchestrate

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sneat-dev/wb/internal/filewrite"
	"github.com/sneat-dev/wb/internal/githubchecks"
	"github.com/sneat-dev/wb/internal/runner"
	"github.com/sneat-dev/wb/internal/wbhome"
	"github.com/sneat-dev/wb/internal/worktrees"
)

// worktreeMergeTargetAbsorbedAcknowledgementSuffix names the immutable
// sidecar recording that a receipt's work already reached its remote target.
//
// On 2026-10-22 receipt merge-datatug-datatug-core-main-12ea2602a26b-ebf34b0eddbc
// stayed `prepared` for ~12 hours after datatug/datatug-core#394 merged its
// candidate into main. Only `complete` released a merger lane, so every later
// lander was refused and a reviewed four-repository change could not land.
// The lane scan now proves such absorption itself, records it here, and lets
// the lane move on without rewriting the historical receipt.
//
// The file is named <receipt>.<receipt-sha256[:12]>.target-absorbed.ack.json:
// each acknowledgement binds one exact receipt revision, so a receipt that is
// later rewritten (resumed, landed) is judged afresh rather than released by
// evidence about an older revision.
const worktreeMergeTargetAbsorbedAcknowledgementSuffix = ".target-absorbed.ack.json"

const worktreeMergeTargetAbsorbedSchemaVersion = 1

// WorktreeMergeTargetAbsorbedScanActor is the actor recorded when the lane
// scan writes an acknowledgement on demand; a sweep records its operator.
const WorktreeMergeTargetAbsorbedScanActor = "wb merger-lane scan"

// WorktreeMergeTargetAbsorbedAcknowledgement is the audited proof that every
// commit a receipt recorded is an ancestor of its freshly fetched remote
// target, so the receipt has nothing left to land and no longer owns its lane.
type WorktreeMergeTargetAbsorbedAcknowledgement struct {
	RetiredPrepare *RetiredPrepareTreeProof `json:"retired_prepare,omitempty"`
	// PostTargetChecks is present only when the receipt never recorded a
	// conclusion for its landing's post-target CI and the release rests on
	// CI WB re-observed: the landing's own pass, or a strictly descending
	// target's pass when the landing misses only never-registered checks.
	PostTargetChecks *TargetAbsorptionChecksProof `json:"post_target_checks,omitempty"`
	SchemaVersion    int                          `json:"schema_version"`
	ID               string                       `json:"id"`
	ReceiptPath      string                       `json:"receipt_path"`
	ReceiptSHA256    string                       `json:"receipt_sha256"`
	ReceiptID        string                       `json:"receipt_id"`
	ReceiptStatus    WorktreeMergeStatus          `json:"receipt_status"`
	Lane             string                       `json:"lane"`
	Repository       string                       `json:"repository"`
	Target           string                       `json:"target"`
	TargetSHA        string                       `json:"target_sha"`
	ProvedCommits    []string                     `json:"proved_commits"`
	Actor            string                       `json:"actor"`
	Reason           string                       `json:"reason"`
	RecordedAt       time.Time                    `json:"recorded_at"`
}

// TargetAbsorptionChecksProof records the post-target CI WB re-observed for
// a landed receipt whose own receipt never recorded a conclusion. Landing is
// always the exact landing commit. When it passed, absorption rests on it
// alone and Descendant is nil. Otherwise Descendant is the strictly
// descending target the landing was proved absorbed into.
type TargetAbsorptionChecksProof struct {
	Landing    TargetChecksObservation  `json:"landing"`
	Descendant *TargetChecksObservation `json:"descendant,omitempty"`
}

// TargetChecksObservation is one exact-commit post-target check observation,
// made under the same rule land uses for its own post-target wait.
type TargetChecksObservation struct {
	Head                    string                             `json:"head"`
	Status                  githubchecks.PullRequestWaitStatus `json:"status"`
	ObservedTargetHead      string                             `json:"observed_target_head,omitempty"`
	Checks                  []TargetCheckOutcome               `json:"checks,omitempty"`
	RequiredChecks          []githubchecks.RequiredRemoteCheck `json:"required_checks,omitempty"`
	RequiredChecksAuthority string                             `json:"required_checks_authority,omitempty"`
	Reason                  string                             `json:"reason,omitempty"`
	ObservedAt              time.Time                          `json:"observed_at"`
}

// TargetCheckOutcome is one check registered on an observed commit.
type TargetCheckOutcome struct {
	Name   string `json:"name"`
	Bucket string `json:"bucket"`
	AppID  int64  `json:"app_id,omitempty"`
}

// targetDescendantChecksObserver observes one exact target commit's checks;
// production passes githubchecks.WaitForCommitChecks, tests a fake. A nil
// observer means the caller may not observe at all (the post-lock lane scan).
type targetDescendantChecksObserver func(context.Context, githubchecks.PullRequestWaitOptions) (githubchecks.PullRequestWaitResult, error)

// worktreeMergeTargetDescendantChecksSlice bounds each post-target CI
// observation so a lane scan never stalls the prepare that runs it for long;
// the margin lets the observer finish its last read before the context ends.
const (
	worktreeMergeTargetDescendantChecksSlice  = 2 * time.Minute
	worktreeMergeTargetDescendantChecksMargin = 15 * time.Second
)

// worktreeMergeTargetAbsorptionEligible lists the statuses a proved
// absorption may release. `preparing` is excluded because a live prepare may
// not have recorded its candidate yet; landed_post_target_ci_failed is
// excluded because its forward repair still needs the lane.
func worktreeMergeTargetAbsorptionEligible(status WorktreeMergeStatus) bool {
	switch status {
	case WorktreeMergePrepared, WorktreeMergePublished, WorktreeMergeChecksPending, WorktreeMergeChecksFailed,
		WorktreeMergeValidationFailed, WorktreeMergeConflict, WorktreeMergeLanded, WorktreeMergeCanonicalSyncBlocked:
		return true
	default:
		return false
	}
}

// worktreeMergeTargetAbsorptionQuietPeriod is how long a landed receipt must
// sit untouched before absorption may release it, so a lander still running
// its own cleanup or canonical sync finishes before the lane moves on.
const worktreeMergeTargetAbsorptionQuietPeriod = 15 * time.Minute

// worktreeMergeTargetAbsorptionFetchTimeout bounds the target fetch the lane
// scan runs; a slow remote keeps the receipt blocking rather than stalling
// the prepare that scanned it.
const worktreeMergeTargetAbsorptionFetchTimeout = 2 * time.Minute

// worktreeMergeTargetAbsorptionGate refuses a receipt whose remaining work
// still needs its lane. A landed receipt is saved before its post-target CI
// is awaited (and its checks are cleared for that wait), so it qualifies only
// once that CI passed for its exact landing commit, under the same rule land
// itself uses to skip the wait, and only after the quiet period.
func worktreeMergeTargetAbsorptionGate(receipt WorktreeMergeReceipt, now time.Time) error {
	if !worktreeMergeTargetAbsorptionEligible(receipt.Status) {
		return fmt.Errorf("receipt status %s is not eligible for target absorption", receipt.Status)
	}
	if receipt.LandingSHA == "" {
		return nil
	}
	if !worktreeMergeLandingCIPassed(receipt) {
		return fmt.Errorf("landing %s has no passed post-target CI evidence", receipt.LandingSHA)
	}
	return worktreeMergeTargetAbsorptionQuiet(receipt, now)
}

func worktreeMergeTargetAbsorptionQuiet(receipt WorktreeMergeReceipt, now time.Time) error {
	if now.Sub(receipt.UpdatedAt) < worktreeMergeTargetAbsorptionQuietPeriod {
		return fmt.Errorf("landed receipt was updated less than %s ago", worktreeMergeTargetAbsorptionQuietPeriod)
	}
	return nil
}

// worktreeMergeLandingCIPassed reports whether the receipt carries passed
// post-target CI for its own exact landing commit.
func worktreeMergeLandingCIPassed(receipt WorktreeMergeReceipt) bool {
	return receipt.Checks.Status == githubchecks.PullRequestWaitPassed && receipt.Checks.Head == receipt.LandingSHA &&
		(receipt.ValidationDeferral == nil || receipt.ValidationDeferral.Route != WorktreeMergeRouteDirect)
}

// worktreeMergeTargetAbsorptionDescendantCIEligible reports whether a landed
// receipt whose own post-target CI never concluded may have that CI
// re-observed, and, failing a pass, rest on a strictly descending target.
//
// On 2026-12-06 sneat-co/sneat-sites#137 auto-merged as 2e8232a, but its
// required check "Landings" ran only on pull_request until 2026-12-08, so it
// never registered on that commit. Receipt
// merge-sneat-co-sneat-sites-main-b183d8315331-3f9be50c02bf stayed
// checks_pending and owned its lane forever while later main commits, which
// descend from the landing, passed every required check. Any path-filtered,
// event-limited, or later-added required check locks a lane the same way.
//
// Only checks that never concluded qualify: failed checks, checks_failed
// receipts, and direct-route CI deferrals (whose own pinned workflow must
// pass) keep the lane exactly as before.
func worktreeMergeTargetAbsorptionDescendantCIEligible(receipt WorktreeMergeReceipt) bool {
	return worktreeMergeTargetAbsorptionEligible(receipt.Status) && receipt.Status != WorktreeMergeChecksFailed &&
		receipt.LandingSHA != "" &&
		(receipt.Checks.Status == "" || receipt.Checks.Status == githubchecks.PullRequestWaitPending) &&
		(receipt.ValidationDeferral == nil || receipt.ValidationDeferral.Route != WorktreeMergeRouteDirect)
}

// worktreeMergeTargetAbsorptionRoute applies the gate and reports whether a
// receipt it refuses only for missing landing CI may still be released by
// re-observing post-target CI, after the same quiet period.
func worktreeMergeTargetAbsorptionRoute(receipt WorktreeMergeReceipt, now time.Time) (bool, error) {
	err := worktreeMergeTargetAbsorptionGate(receipt, now)
	if err == nil || !worktreeMergeTargetAbsorptionDescendantCIEligible(receipt) {
		return false, err
	}
	if quietErr := worktreeMergeTargetAbsorptionQuiet(receipt, now); quietErr != nil {
		return false, quietErr
	}
	return true, nil
}

// observeWorktreeMergeTargetChecks observes one exact commit under land's
// post-target rule, bounded by one slice plus a short margin.
func observeWorktreeMergeTargetChecks(ctx context.Context, receipt WorktreeMergeReceipt, head string, observe targetDescendantChecksObserver, now func() time.Time) (TargetChecksObservation, error) {
	ctx, cancel := context.WithTimeout(ctx, worktreeMergeTargetDescendantChecksSlice+worktreeMergeTargetDescendantChecksMargin)
	defer cancel()
	result, err := observe(ctx, githubchecks.PullRequestWaitOptions{
		Repository: receipt.Repository, Target: receipt.Target, Head: head, AllowTargetDescendant: true,
		AllowUnfenced: receipt.AllowUnfenced,
		Slice:         worktreeMergeTargetDescendantChecksSlice, CheckPollInterval: githubchecks.DefaultCheckPollInterval,
	})
	if err != nil {
		return TargetChecksObservation{}, fmt.Errorf("observe post-target CI for %s: %w", head, err)
	}
	observation := TargetChecksObservation{Head: result.Head, Status: result.Status, ObservedTargetHead: result.ObservedTargetHead,
		RequiredChecks: result.RequiredChecks, RequiredChecksAuthority: result.RequiredChecksAuthority, Reason: result.Reason, ObservedAt: now().UTC()}
	for _, check := range result.Checks {
		observation.Checks = append(observation.Checks, TargetCheckOutcome{Name: targetCheckName(check.Name), Bucket: check.Bucket, AppID: check.AppID})
	}
	return observation, nil
}

func targetCheckName(name string) string {
	name = strings.TrimSpace(name)
	return strings.TrimPrefix(strings.TrimPrefix(name, "check-run:"), "status:")
}

// missingRequired lists the required checks no registered check satisfies,
// matching the producer app when the policy pins one.
func (o TargetChecksObservation) missingRequired() []string {
	var missing []string
	for _, required := range o.RequiredChecks {
		if !slices.ContainsFunc(o.Checks, func(check TargetCheckOutcome) bool {
			return check.Name == required.Name && (required.IntegrationID == 0 || check.AppID == required.IntegrationID)
		}) {
			missing = append(missing, required.Name)
		}
	}
	return missing
}

// concludedSuccessfully reports whether every registered check passed or was
// skipped.
func (o TargetChecksObservation) concludedSuccessfully() bool {
	return !slices.ContainsFunc(o.Checks, func(check TargetCheckOutcome) bool {
		return check.Bucket != "pass" && check.Bucket != "skipping"
	})
}

// onlyMissesRequired is the sneat-sites shape: the landing is pending solely
// because required checks never registered, and every check that did
// register on it concluded successfully.
func (o TargetChecksObservation) onlyMissesRequired() bool {
	return o.Status == githubchecks.PullRequestWaitPending && len(o.missingRequired()) > 0 && o.concludedSuccessfully()
}

// proves validates the evidence for landingSHA absorbed into targetSHA,
// independent of time. A passed landing proves itself. Otherwise the
// landing may miss only never-registered required checks, and the strictly
// descending target must have passed a non-empty required-check policy, with
// every check that ran on the landing also passing on it (a skipped landing
// check may be skipped there too), so a narrower descendant check set never
// stands in for checks that ran on the landing.
func (p TargetAbsorptionChecksProof) proves(landingSHA, targetSHA string) bool {
	landing, descendant := p.Landing, p.Descendant
	if landing.Head != landingSHA || landing.ObservedAt.IsZero() {
		return false
	}
	if landing.Status == githubchecks.PullRequestWaitPassed {
		return descendant == nil
	}
	if !landing.onlyMissesRequired() || descendant == nil || descendant.Head != targetSHA || descendant.Head == landingSHA ||
		descendant.Status != githubchecks.PullRequestWaitPassed || len(descendant.RequiredChecks) == 0 || descendant.ObservedAt.IsZero() ||
		len(descendant.missingRequired()) > 0 || !descendant.concludedSuccessfully() {
		return false
	}
	for _, ran := range landing.Checks {
		if !slices.ContainsFunc(descendant.Checks, func(check TargetCheckOutcome) bool {
			return check.Name == ran.Name && (check.Bucket == "pass" || check.Bucket == ran.Bucket)
		}) {
			return false
		}
	}
	return true
}

// observeWorktreeMergeTargetAbsorptionChecks re-observes the landing's own
// post-target CI and, when it is pending only on never-registered required
// checks, the post-target CI of targetSHA, which the caller already proved
// contains the landing. A failed or otherwise pending landing refuses.
func observeWorktreeMergeTargetAbsorptionChecks(ctx context.Context, receipt WorktreeMergeReceipt, targetSHA string, observe targetDescendantChecksObserver, now func() time.Time) (*TargetAbsorptionChecksProof, error) {
	if observe == nil {
		return nil, fmt.Errorf("landing %s has no passed post-target CI evidence; only a recorded acknowledgement can release it here", receipt.LandingSHA)
	}
	landing, err := observeWorktreeMergeTargetChecks(ctx, receipt, receipt.LandingSHA, observe, now)
	if err != nil {
		return nil, err
	}
	proof := &TargetAbsorptionChecksProof{Landing: landing}
	switch {
	case landing.Status == githubchecks.PullRequestWaitPassed:
	case !landing.onlyMissesRequired():
		return nil, fmt.Errorf("landing %s post-target CI is %s: %s", receipt.LandingSHA, landing.Status, landing.Reason)
	case targetSHA == receipt.LandingSHA:
		return nil, fmt.Errorf("landing %s misses required checks that never registered and %s has not moved past it", receipt.LandingSHA, receipt.Target)
	default:
		descendant, observeErr := observeWorktreeMergeTargetChecks(ctx, receipt, targetSHA, observe, now)
		if observeErr != nil {
			return nil, observeErr
		}
		proof.Descendant = &descendant
	}
	if !proof.proves(receipt.LandingSHA, targetSHA) {
		last := proof.Landing
		if proof.Descendant != nil {
			last = *proof.Descendant
		}
		return nil, fmt.Errorf("post-target CI for %s does not prove landing %s absorbed (%s): %s", last.Head, receipt.LandingSHA, last.Status, last.Reason)
	}
	return proof, nil
}

// worktreeMergeTargetAbsorptionChecksProve validates an acknowledgement's
// post-target CI evidence against the receipt: a receipt without passed CI
// for its own landing needs evidence that proves the acknowledged target.
func worktreeMergeTargetAbsorptionChecksProve(receipt WorktreeMergeReceipt, ack WorktreeMergeTargetAbsorbedAcknowledgement) bool {
	proof := ack.PostTargetChecks
	if proof == nil {
		return receipt.LandingSHA == "" || worktreeMergeLandingCIPassed(receipt)
	}
	return worktreeMergeTargetAbsorptionDescendantCIEligible(receipt) && proof.proves(receipt.LandingSHA, ack.TargetSHA)
}

// worktreeMergeTargetAbsorbedReason says what an acknowledgement proved.
func worktreeMergeTargetAbsorbedReason(receipt WorktreeMergeReceipt, targetSHA string, proof *TargetAbsorptionChecksProof) string {
	reason := fmt.Sprintf("every recorded commit is an ancestor of freshly fetched %s at %s; nothing is left to land", receipt.Target, targetSHA)
	switch {
	case proof == nil:
	case proof.Descendant == nil:
		reason += fmt.Sprintf("; landing %s passed post-target checks when re-observed", receipt.LandingSHA)
	default:
		reason += fmt.Sprintf("; landing %s has no post-target CI of its own (required %s never registered; every check that ran concluded successfully), descendant target %s passed required checks including every check that ran on the landing",
			receipt.LandingSHA, strings.Join(proof.Landing.missingRequired(), ", "), proof.Descendant.Head)
	}
	return reason
}

// worktreeMergeTargetAbsorptionCommits returns every commit the receipt
// recorded: all source heads plus any candidate, published candidate, and
// landing commit. A receipt with no sources or an unrecorded source head
// cannot be proved absorbed.
func worktreeMergeTargetAbsorptionCommits(receipt WorktreeMergeReceipt) ([]string, bool) {
	if len(receipt.Sources) == 0 {
		return nil, false
	}
	var commits []string
	for _, source := range receipt.Sources {
		sha := strings.TrimSpace(source.SHA)
		if sha == "" {
			return nil, false
		}
		commits = append(commits, sha)
	}
	for _, sha := range []string{receipt.Candidate.SHA, receipt.PublishedCandidateSHA, receipt.LandingSHA} {
		if sha = strings.TrimSpace(sha); sha != "" {
			commits = append(commits, sha)
		}
	}
	slices.Sort(commits)
	return slices.Compact(commits), true
}

func worktreeMergeTargetAbsorbedAcknowledgementPath(receiptPath, receiptSHA256 string) string {
	return receiptPath + "." + receiptSHA256[:12] + worktreeMergeTargetAbsorbedAcknowledgementSuffix
}

func worktreeMergeTargetAbsorbedAcknowledgementID(ack WorktreeMergeTargetAbsorbedAcknowledgement) string {
	hash := sha256.New()
	for _, value := range []string{ack.ReceiptPath, ack.ReceiptSHA256, ack.ReceiptID, string(ack.ReceiptStatus), ack.Lane, ack.Repository, ack.Target, ack.TargetSHA, ack.Actor, ack.Reason, ack.RecordedAt.UTC().Format(time.RFC3339Nano)} {
		_, _ = hash.Write([]byte(value))
		_, _ = hash.Write([]byte{0})
	}
	for _, commit := range ack.ProvedCommits {
		_, _ = hash.Write([]byte(commit))
		_, _ = hash.Write([]byte{0})
	}
	if ack.RetiredPrepare != nil {
		// The evidence contains only JSON scalar values and ordered slices.
		data, _ := json.Marshal(ack.RetiredPrepare)
		_, _ = hash.Write([]byte("retired-prepare-tree-v1\x00"))
		_, _ = hash.Write(data)
	}
	if ack.PostTargetChecks != nil {
		// Hashed only when present, so earlier acknowledgement IDs are unchanged.
		data, _ := json.Marshal(ack.PostTargetChecks)
		_, _ = hash.Write([]byte("target-absorption-checks-v1\x00"))
		_, _ = hash.Write(data)
	}
	return hex.EncodeToString(hash.Sum(nil))
}

// readWorktreeMergeTargetAbsorbedAcknowledgement returns the acknowledgement
// bound to the receipt's current bytes. os.ErrNotExist means none exists for
// this revision; any other error means one exists but does not prove this
// exact receipt, and must never release the lane.
func readWorktreeMergeTargetAbsorbedAcknowledgement(receipt WorktreeMergeReceipt) (WorktreeMergeTargetAbsorbedAcknowledgement, string, error) {
	receiptSHA256, err := worktreeMergeReceiptSHA256(receipt.ReceiptPath)
	if err != nil {
		return WorktreeMergeTargetAbsorbedAcknowledgement{}, "", err
	}
	path := worktreeMergeTargetAbsorbedAcknowledgementPath(receipt.ReceiptPath, receiptSHA256)
	contents, err := os.ReadFile(path)
	if err != nil {
		return WorktreeMergeTargetAbsorbedAcknowledgement{}, path, err
	}
	var ack WorktreeMergeTargetAbsorbedAcknowledgement
	decoder := json.NewDecoder(bytes.NewReader(contents))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&ack); err != nil {
		return WorktreeMergeTargetAbsorbedAcknowledgement{}, path, fmt.Errorf("read target-absorbed acknowledgement %s: %w", path, err)
	}
	commits := absorptionEvidenceCommits(receipt, ack.RetiredPrepare)
	if ack.RetiredPrepare != nil && (ack.RetiredPrepare.ReceiptSHA256 != receiptSHA256 || !ack.RetiredPrepare.matches(receipt)) {
		return ack, path, errors.New("invalid retired prepare tree proof")
	}
	if ack.SchemaVersion != worktreeMergeTargetAbsorbedSchemaVersion || ack.ReceiptPath != receipt.ReceiptPath ||
		ack.ReceiptSHA256 != receiptSHA256 || ack.ReceiptID != receipt.ID || ack.ReceiptStatus != receipt.Status ||
		ack.Lane != receipt.Lane || ack.Repository != receipt.Repository || ack.Target != receipt.Target ||
		ack.TargetSHA == "" || len(commits) == 0 || !slices.Equal(ack.ProvedCommits, commits) ||
		ack.Actor == "" || ack.Reason == "" || ack.RecordedAt.IsZero() || ack.ID != worktreeMergeTargetAbsorbedAcknowledgementID(ack) ||
		!worktreeMergeTargetAbsorptionChecksProve(receipt, ack) {
		return WorktreeMergeTargetAbsorbedAcknowledgement{}, path, fmt.Errorf("target-absorbed acknowledgement %s does not prove receipt %s", path, receipt.ReceiptPath)
	}
	return ack, path, nil
}

// proveWorktreeMergeTargetAbsorbed fetches the receipt's exact remote target
// into the canonical clone and proves every recorded commit, and every live
// head of the candidate branch, is its ancestor. A candidate branch that
// advanced past its recorded commit (a resolution or follow-up committed on
// it) therefore keeps the lane until that work lands too.
func proveWorktreeMergeTargetAbsorbed(ctx context.Context, run runner.Runner, projectsRoot string, receipt WorktreeMergeReceipt, now time.Time) (string, []string, error) {
	if err := worktreeMergeTargetAbsorptionGate(receipt, now); err != nil {
		return "", nil, err
	}
	return proveWorktreeMergeTargetAncestry(ctx, run, projectsRoot, receipt)
}

// proveWorktreeMergeTargetAbsorbedRoute proves ancestry for a receipt the
// route already admitted and, on the re-observation route, observes the
// post-target CI the receipt never recorded a conclusion for.
func proveWorktreeMergeTargetAbsorbedRoute(ctx context.Context, run runner.Runner, projectsRoot string, receipt WorktreeMergeReceipt, reobserve bool, observe targetDescendantChecksObserver, now func() time.Time) (string, []string, *TargetAbsorptionChecksProof, error) {
	targetSHA, commits, err := proveWorktreeMergeTargetAncestry(ctx, run, projectsRoot, receipt)
	if err != nil || !reobserve {
		return targetSHA, commits, nil, err
	}
	proof, err := observeWorktreeMergeTargetAbsorptionChecks(ctx, receipt, targetSHA, observe, now)
	if err != nil {
		return "", nil, nil, err
	}
	return targetSHA, commits, proof, nil
}

func proveWorktreeMergeTargetAncestry(ctx context.Context, run runner.Runner, projectsRoot string, receipt WorktreeMergeReceipt) (string, []string, error) {
	commits, ok := worktreeMergeTargetAbsorptionCommits(receipt)
	if !ok {
		return "", nil, errors.New("receipt does not record every source head")
	}
	canonical, err := worktrees.CanonicalRepositoryPath(projectsRoot, receipt.Repository)
	if err != nil {
		return "", nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, worktreeMergeTargetAbsorptionFetchTimeout)
	defer cancel()
	targetSHA, err := fetchExactMergeTargetWithRunner(ctx, run, canonical, receipt.Target)
	if err != nil {
		return "", nil, err
	}
	heads := append([]string(nil), commits...)
	if branch := strings.TrimSpace(receipt.Candidate.Branch); branch != "" {
		local, _, localErr := runCommand(ctx, run, 0, 0, canonical, "git", "for-each-ref", "--format=%(objectname)", "refs/heads/"+branch)
		if localErr != nil {
			return "", nil, localErr
		}
		remote, _, remoteErr := runCommand(ctx, run, 0, 0, canonical, "git", "ls-remote", "--heads", "origin", "refs/heads/"+branch)
		if remoteErr != nil {
			return "", nil, remoteErr
		}
		for _, line := range strings.Split(strings.TrimSpace(local)+"\n"+strings.TrimSpace(remote), "\n") {
			if fields := strings.Fields(line); len(fields) > 0 {
				heads = append(heads, fields[0])
			}
		}
	}
	for _, head := range heads {
		absorbed, ancestorErr := isMergeAncestorWithRunner(ctx, run, canonical, head, targetSHA)
		if ancestorErr != nil {
			return "", nil, ancestorErr
		}
		if !absorbed {
			return "", nil, fmt.Errorf("commit %s is not in %s at %s", head, receipt.Target, targetSHA)
		}
	}
	return targetSHA, commits, nil
}

// recordWorktreeMergeTargetAbsorbed binds proved evidence to the receipt's
// current bytes and publishes it without replacing an existing file. A
// receipt rewritten after the proof was read is refused rather than bound to
// evidence about a different revision; a concurrent writer that published
// first wins when its acknowledgement proves this exact revision too.
func recordWorktreeMergeTargetAbsorbed(proved WorktreeMergeReceipt, targetSHA string, commits []string, actor, reason string, now time.Time, checks *TargetAbsorptionChecksProof) (WorktreeMergeTargetAbsorbedAcknowledgement, string, error) {
	return recordWorktreeMergeAbsorptionAcknowledgement(proved, targetSHA, commits, actor, reason, now, nil, checks)
}

func recordWorktreeMergeAbsorptionEvidence(proved WorktreeMergeReceipt, targetSHA string, commits []string, actor, reason string, now time.Time, evidence *RetiredPrepareTreeProof) (WorktreeMergeTargetAbsorbedAcknowledgement, string, error) {
	return recordWorktreeMergeAbsorptionAcknowledgement(proved, targetSHA, commits, actor, reason, now, evidence, nil)
}

func recordWorktreeMergeAbsorptionAcknowledgement(proved WorktreeMergeReceipt, targetSHA string, commits []string, actor, reason string, now time.Time, evidence *RetiredPrepareTreeProof, checks *TargetAbsorptionChecksProof) (WorktreeMergeTargetAbsorbedAcknowledgement, string, error) {
	receiptSHA256, err := worktreeMergeReceiptSHA256(proved.ReceiptPath)
	if err != nil {
		return WorktreeMergeTargetAbsorbedAcknowledgement{}, "", err
	}
	current, err := readWorktreeMergeReceipt(proved.ReceiptPath)
	if err != nil {
		return WorktreeMergeTargetAbsorbedAcknowledgement{}, "", err
	}
	// Hash, parse, and hash again: the acknowledgement binds only bytes that
	// did not change while they were checked against the proof. A receipt
	// that vanished meanwhile hashes empty and so counts as changed.
	settledSHA256, _ := worktreeMergeReceiptSHA256(proved.ReceiptPath)
	currentCommits := absorptionEvidenceCommits(current, evidence)
	if (evidence != nil && evidence.ReceiptSHA256 != receiptSHA256) || settledSHA256 != receiptSHA256 || current.Status != proved.Status || current.ID != proved.ID || !slices.Equal(currentCommits, commits) {
		return WorktreeMergeTargetAbsorbedAcknowledgement{}, "", fmt.Errorf("receipt %s changed while its target absorption was proved", proved.ReceiptPath)
	}
	ack := WorktreeMergeTargetAbsorbedAcknowledgement{
		RetiredPrepare: evidence, PostTargetChecks: checks, SchemaVersion: worktreeMergeTargetAbsorbedSchemaVersion,
		ReceiptPath: current.ReceiptPath, ReceiptSHA256: receiptSHA256, ReceiptID: current.ID, ReceiptStatus: current.Status,
		Lane: current.Lane, Repository: current.Repository, Target: current.Target,
		TargetSHA: targetSHA, ProvedCommits: commits,
		Actor: actor, Reason: reason, RecordedAt: now.UTC(),
	}
	ack.ID = worktreeMergeTargetAbsorbedAcknowledgementID(ack)
	path := worktreeMergeTargetAbsorbedAcknowledgementPath(current.ReceiptPath, receiptSHA256)
	directory, err := os.Open(filepath.Dir(path))
	if err != nil {
		return WorktreeMergeTargetAbsorbedAcknowledgement{}, "", err
	}
	defer func() { _ = directory.Close() }()
	if writeErr := filewrite.WriteJSONImmutableAt(directory, filepath.Base(path), ack, false, nil); writeErr != nil {
		if existing, _, readErr := readWorktreeMergeTargetAbsorbedAcknowledgement(current); readErr == nil {
			return existing, path, nil
		}
		return WorktreeMergeTargetAbsorbedAcknowledgement{}, "", writeErr
	}
	return ack, path, nil
}

// worktreeMergeReceiptReleasedByTargetAbsorption reports whether receipt no
// longer owns its lane because its recorded work already reached the remote
// target. It releases only with an audited acknowledgement for the receipt's
// exact bytes: an existing one, or one it proves and records now. Every
// failure (offline fetch, missing objects, a tampered acknowledgement, a
// failed write) keeps the receipt blocking exactly as before.
func worktreeMergeReceiptReleasedByTargetAbsorption(ctx context.Context, run runner.Runner, projectsRoot string, receipt WorktreeMergeReceipt) bool {
	return worktreeMergeReceiptReleasedByTargetAbsorptionWith(ctx, run, projectsRoot, receipt, githubchecks.WaitForCommitChecks, time.Now)
}

func worktreeMergeReceiptReleasedByTargetAbsorptionWith(ctx context.Context, run runner.Runner, projectsRoot string, receipt WorktreeMergeReceipt, observe targetDescendantChecksObserver, now func() time.Time) bool {
	_, _, err := readWorktreeMergeTargetAbsorbedAcknowledgement(receipt)
	if err == nil {
		return true
	}
	if !errors.Is(err, os.ErrNotExist) {
		return false
	}
	reobserve, err := worktreeMergeTargetAbsorptionRoute(receipt, now())
	if err != nil {
		return false
	}
	targetSHA, commits, proof, err := proveWorktreeMergeTargetAbsorbedRoute(ctx, run, projectsRoot, receipt, reobserve, observe, now)
	if err != nil {
		return false
	}
	reason := worktreeMergeTargetAbsorbedReason(receipt, targetSHA, proof)
	_, _, err = recordWorktreeMergeTargetAbsorbed(receipt, targetSHA, commits, WorktreeMergeTargetAbsorbedScanActor, reason, now(), proof)
	return err == nil
}

// Outcomes reported by SweepTargetAbsorbedWorktreeMergeReceipts.
const (
	WorktreeMergeTargetAbsorbedReleased        = "released"
	WorktreeMergeTargetAbsorbedWouldRelease    = "would_release"
	WorktreeMergeTargetAbsorbedAlreadyReleased = "already_released"
	WorktreeMergeTargetAbsorbedNotAbsorbed     = "not_absorbed"
	WorktreeMergeTargetAbsorbedIneligible      = "ineligible"
)

// WorktreeMergeTargetAbsorbedSweepOptions configures
// SweepTargetAbsorbedWorktreeMergeReceipts. Empty Receipts sweeps every
// receipt in the reports directory.
type WorktreeMergeTargetAbsorbedSweepOptions struct {
	CandidateCommitFile string
	ProjectsRoot        string
	Receipts            []string
	Apply               bool
	// Actor and Reason are required with Apply and recorded on every
	// acknowledgement the sweep writes.
	Actor  string
	Reason string
	// observeChecks replaces githubchecks.WaitForCommitChecks in tests.
	observeChecks targetDescendantChecksObserver
}

// WorktreeMergeTargetAbsorbedSweepResult is one receipt's sweep outcome.
type WorktreeMergeTargetAbsorbedSweepResult struct {
	RetiredPrepare      *RetiredPrepareTreeProof     `json:"retired_prepare,omitempty"`
	PostTargetChecks    *TargetAbsorptionChecksProof `json:"post_target_checks,omitempty"`
	Receipt             string                       `json:"receipt"`
	Lane                string                       `json:"lane"`
	Status              string                       `json:"status"`
	Outcome             string                       `json:"outcome"`
	TargetSHA           string                       `json:"target_sha,omitempty"`
	AcknowledgementPath string                       `json:"acknowledgement_path,omitempty"`
	Detail              string                       `json:"detail,omitempty"`
}

// WorktreeMergeTargetAbsorbedSweep is one sweep's per-receipt outcomes.
type WorktreeMergeTargetAbsorbedSweep struct {
	Results []WorktreeMergeTargetAbsorbedSweepResult `json:"results"`
}

// SweepTargetAbsorbedWorktreeMergeReceipts proves, for every eligible
// non-complete receipt, whether its recorded work already reached the remote
// target, and with Apply records the same audited acknowledgement the lane
// scan writes on demand. It never rewrites a receipt, worktree, or branch.
func SweepTargetAbsorbedWorktreeMergeReceipts(ctx context.Context, options WorktreeMergeTargetAbsorbedSweepOptions) (WorktreeMergeTargetAbsorbedSweep, error) {
	results, err := sweepTargetAbsorbedWorktreeMergeReceipts(ctx, defaultRunner, options, time.Now)
	return WorktreeMergeTargetAbsorbedSweep{Results: results}, err
}

func sweepTargetAbsorbedWorktreeMergeReceipts(ctx context.Context, run runner.Runner, options WorktreeMergeTargetAbsorbedSweepOptions, now func() time.Time) ([]WorktreeMergeTargetAbsorbedSweepResult, error) {
	if strings.TrimSpace(options.ProjectsRoot) == "" {
		return nil, errors.New("projects root is required")
	}
	if options.Apply && (strings.TrimSpace(options.Actor) == "" || strings.TrimSpace(options.Reason) == "") {
		return nil, errors.New("--actor and --reason are required with --apply")
	}
	options.ProjectsRoot, _ = filepath.Abs(strings.TrimSpace(options.ProjectsRoot))
	if options.observeChecks == nil {
		options.observeChecks = githubchecks.WaitForCommitChecks
	}
	if options.CandidateCommitFile != "" {
		if len(options.Receipts) != 1 {
			return nil, errors.New("--candidate-commit-file requires one explicit prepare receipt")
		}
		result, err := acknowledgeRetiredPrepareTree(ctx, run, options, now(), githubRead)
		if err != nil {
			return nil, err
		}
		return []WorktreeMergeTargetAbsorbedSweepResult{result}, nil
	}
	paths, err := targetAbsorbedSweepReceiptPaths(options, wbhome.Root)
	if err != nil {
		return nil, err
	}
	var results []WorktreeMergeTargetAbsorbedSweepResult
	for _, path := range paths {
		receipt, err := readWorktreeMergeReceipt(path)
		if err != nil {
			// One unreadable file must not hide the rest of the sweep.
			results = append(results, WorktreeMergeTargetAbsorbedSweepResult{Receipt: path, Outcome: WorktreeMergeTargetAbsorbedNotAbsorbed, Detail: err.Error()})
			continue
		}
		result := WorktreeMergeTargetAbsorbedSweepResult{Receipt: path, Lane: receipt.Lane, Status: string(receipt.Status)}
		if receipt.Status == WorktreeMergeComplete {
			continue
		}
		if released, releaseErr := worktreeMergeReceiptReleasedByRecordedEvidence(ctx, options.ProjectsRoot, run, receipt); releaseErr != nil {
			result.Outcome, result.Detail = WorktreeMergeTargetAbsorbedNotAbsorbed, releaseErr.Error()
			results = append(results, result)
			continue
		} else if released {
			result.Outcome, result.Detail = WorktreeMergeTargetAbsorbedAlreadyReleased, "released by earlier recorded evidence"
			results = append(results, result)
			continue
		}
		if ack, ackPath, ackErr := readWorktreeMergeTargetAbsorbedAcknowledgement(receipt); ackErr == nil {
			result.Outcome, result.TargetSHA, result.AcknowledgementPath = WorktreeMergeTargetAbsorbedAlreadyReleased, ack.TargetSHA, ackPath
			results = append(results, result)
			continue
		} else if !errors.Is(ackErr, os.ErrNotExist) {
			result.Outcome, result.Detail = WorktreeMergeTargetAbsorbedNotAbsorbed, ackErr.Error()
			results = append(results, result)
			continue
		}
		reobserve, gateErr := worktreeMergeTargetAbsorptionRoute(receipt, now())
		if gateErr != nil {
			result.Outcome, result.Detail = WorktreeMergeTargetAbsorbedIneligible, gateErr.Error()
			results = append(results, result)
			continue
		}
		// A dry run observes post-target CI too: would_release must
		// rest on the same proof --apply records.
		targetSHA, commits, proof, proveErr := proveWorktreeMergeTargetAbsorbedRoute(ctx, run, options.ProjectsRoot, receipt, reobserve, options.observeChecks, now)
		if proveErr != nil {
			result.Outcome, result.Detail = WorktreeMergeTargetAbsorbedNotAbsorbed, proveErr.Error()
			results = append(results, result)
			continue
		}
		result.TargetSHA, result.PostTargetChecks = targetSHA, proof
		proved := worktreeMergeTargetAbsorbedReason(receipt, targetSHA, proof)
		if !options.Apply {
			result.Outcome, result.Detail = WorktreeMergeTargetAbsorbedWouldRelease, proved
			results = append(results, result)
			continue
		}
		reason := strings.TrimSpace(options.Reason) + ": " + proved
		_, ackPath, recordErr := recordWorktreeMergeTargetAbsorbed(receipt, targetSHA, commits, strings.TrimSpace(options.Actor), reason, now(), proof)
		if recordErr != nil {
			result.Outcome, result.Detail = WorktreeMergeTargetAbsorbedNotAbsorbed, recordErr.Error()
			results = append(results, result)
			continue
		}
		result.Outcome, result.AcknowledgementPath = WorktreeMergeTargetAbsorbedReleased, ackPath
		results = append(results, result)
	}
	return results, nil
}

// targetAbsorbedSweepReceiptPaths takes rootFor so the WB-home resolution
// failure, unreachable for an absolute projects root, stays testable.
func targetAbsorbedSweepReceiptPaths(options WorktreeMergeTargetAbsorbedSweepOptions, rootFor func(string) (string, error)) ([]string, error) {
	if len(options.Receipts) > 0 {
		paths := make([]string, 0, len(options.Receipts))
		for _, input := range options.Receipts {
			path, err := resolveWorktreeMergeReceiptPath(options.ProjectsRoot, input)
			if err != nil {
				return nil, err
			}
			paths = append(paths, path)
		}
		return paths, nil
	}
	home, err := rootFor(options.ProjectsRoot)
	if err != nil {
		return nil, err
	}
	reportsDir := filepath.Join(home, "reports", "worktree-merge")
	entries, err := os.ReadDir(reportsDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".json" || isWorktreeMergeReportSidecar(entry.Name()) {
			continue
		}
		paths = append(paths, filepath.Join(reportsDir, entry.Name()))
	}
	return paths, nil
}
