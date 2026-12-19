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
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sneat-dev/wb/internal/console"
	"github.com/sneat-dev/wb/internal/filewrite"
	"github.com/sneat-dev/wb/internal/runner"
	"github.com/sneat-dev/wb/internal/worktrees"
)

const (
	worktreeMergeAttestedLandingAcknowledgementSchemaVersion = 1
	worktreeMergeAttestedLandingAcknowledgementSuffix        = ".attested-landing.ack.json"
	worktreeMergeAttestedLandingStatus                       = "attested_landing_acknowledged"
	// WorktreeMergeAttestedLandingAttestation is recorded verbatim in every
	// attested-landing acknowledgement so no reader mistakes it for a proof.
	WorktreeMergeAttestedLandingAttestation = "human attestation, not a proof: the named actor vouches that the merged pull request delivered this candidate's change; WB proved only that the pull request merged into the target"
)

// Per-path states an attested-landing acknowledgement records. They compare
// whole blobs, so "differs" means not byte-identical at that path, not that
// the candidate's change is missing.
const (
	AttestedLandingPathPresent = "present"
	AttestedLandingPathAbsent  = "absent"
	AttestedLandingPathDiffers = "differs"
)

// automatedWorktreeMergeActors names the actors WB itself records; a human
// attestation may never be signed by one of them.
var automatedWorktreeMergeActors = []string{WorktreeMergeTargetAbsorbedScanActor}

// WorktreeMergeAttestedLandingPath is one path the receipted candidate
// changed, compared by blob at that exact path on the fetched target. An
// empty CandidateBlob means the candidate deleted the path; an empty
// TargetBlob means the target has no file there. The state is informational:
// it shows the attesting human what they vouch for and never gates release.
type WorktreeMergeAttestedLandingPath struct {
	Path          string `json:"path"`
	CandidateBlob string `json:"candidate_blob,omitempty"`
	TargetBlob    string `json:"target_blob,omitempty"`
	State         string `json:"state"`
}

// WorktreeMergeAttestedLandingAcknowledgement is an immutable, audited human
// override for a land receipt whose pull request GitHub reports MERGED into
// the receipted target but whose content WB cannot prove landed (incident:
// receipt merge-sneat-dev-wb-main-1cbbf49dd60f-d55d9bee9403, PR #1070,
// 2026-12-06 -- the head was rebased and narrowed, and a file the candidate
// changed was later renamed on main). WB proves only the merge and that the
// freshly fetched target contains the merge commit; the release itself rests
// on the named actor's attestation. Every evidence field is computed, never
// taken from input, and the record is bound to the receipt's exact bytes.
type WorktreeMergeAttestedLandingAcknowledgement struct {
	SchemaVersion       int                                `json:"schema_version"`
	ID                  string                             `json:"id"`
	Status              string                             `json:"status"`
	Attestation         string                             `json:"attestation"`
	ReceiptPath         string                             `json:"receipt_path"`
	AcknowledgementPath string                             `json:"acknowledgement_path"`
	ReceiptID           string                             `json:"receipt_id"`
	ReceiptSHA256       string                             `json:"receipt_sha256"`
	ReceiptStatus       WorktreeMergeStatus                `json:"receipt_status"`
	Lane                string                             `json:"lane"`
	Repository          string                             `json:"repository"`
	Target              string                             `json:"target"`
	ReceiptTargetSHA    string                             `json:"receipt_target_sha"`
	CandidateSHA        string                             `json:"candidate_sha"`
	PullRequest         string                             `json:"pull_request"`
	PullRequestNumber   int                                `json:"pull_request_number"`
	MergedAt            string                             `json:"merged_at"`
	MergeCommitSHA      string                             `json:"merge_commit_sha"`
	MergedHeadSHA       string                             `json:"merged_head_sha"`
	FetchedTargetSHA    string                             `json:"fetched_target_sha"`
	Paths               []WorktreeMergeAttestedLandingPath `json:"paths"`
	Sources             []WorktreeMergeSource              `json:"sources"`
	Actor               string                             `json:"actor"`
	Reason              string                             `json:"reason"`
	RecordedAt          time.Time                          `json:"recorded_at"`
}

// WorktreeMergeAttestedLandingOptions configures AcknowledgeAttestedLanding.
type WorktreeMergeAttestedLandingOptions struct {
	ProjectsRoot string
	Receipt      string
	Apply        bool
	Actor        string
	Reason       string
}

// AcknowledgeAttestedLanding records a named human's attestation that a
// stranded land receipt's merged pull request delivered its candidate, after
// WB itself proves the receipt's shape, that GitHub reports the pull request
// MERGED into exactly the receipted target with a merge commit, and that the
// freshly fetched target contains that merge commit. It is a dry run unless
// Apply is set; a dry run returns exactly what would be recorded.
func AcknowledgeAttestedLanding(ctx context.Context, options WorktreeMergeAttestedLandingOptions) (WorktreeMergeAttestedLandingAcknowledgement, error) {
	return acknowledgeAttestedLanding(ctx, options, githubRead, defaultRunner, time.Now)
}

func acknowledgeAttestedLanding(ctx context.Context, options WorktreeMergeAttestedLandingOptions, readPR func(context.Context, string, ...string) (string, error), run runner.Runner, now func() time.Time) (WorktreeMergeAttestedLandingAcknowledgement, error) {
	actor, reason := strings.TrimSpace(options.Actor), strings.TrimSpace(options.Reason)
	if err := validateAttestedLandingSigner(actor, reason); err != nil {
		return WorktreeMergeAttestedLandingAcknowledgement{}, err
	}
	receiptPath, err := resolveWorktreeMergeReceiptPath(options.ProjectsRoot, options.Receipt)
	if err != nil {
		return WorktreeMergeAttestedLandingAcknowledgement{}, err
	}
	receipt, receiptSHA256, err := readAttestedLandingReceipt(receiptPath)
	if err != nil {
		return WorktreeMergeAttestedLandingAcknowledgement{}, err
	}
	if err := validateAttestedLandingReceipt(receipt, receiptPath); err != nil {
		return WorktreeMergeAttestedLandingAcknowledgement{}, err
	}
	lock, err := AcquireOperationLock(options.ProjectsRoot, receipt.Lane, true)
	if err != nil {
		return WorktreeMergeAttestedLandingAcknowledgement{}, err
	}
	defer func() { _ = lock.Release() }()

	view, number, err := readAttestedLandingPullRequest(ctx, readPR, receipt)
	if err != nil {
		return WorktreeMergeAttestedLandingAcknowledgement{}, err
	}
	canonical, err := worktrees.CanonicalRepositoryPath(options.ProjectsRoot, receipt.Repository)
	if err != nil {
		return WorktreeMergeAttestedLandingAcknowledgement{}, err
	}
	fetchCtx, cancel := context.WithTimeout(ctx, worktreeMergeTargetAbsorptionFetchTimeout)
	defer cancel()
	fetched, err := fetchExactMergeTargetWithRunner(fetchCtx, run, canonical, receipt.Target)
	if err != nil {
		return WorktreeMergeAttestedLandingAcknowledgement{}, err
	}
	contained, err := isMergeAncestorWithRunner(fetchCtx, run, canonical, view.MergeCommit.OID, fetched)
	if err != nil {
		return WorktreeMergeAttestedLandingAcknowledgement{}, fmt.Errorf("prove merge commit %s on fetched %s: %w", view.MergeCommit.OID, receipt.Target, err)
	}
	if !contained {
		return WorktreeMergeAttestedLandingAcknowledgement{}, fmt.Errorf("fetched %s at %s does not contain pull request %s merge commit %s", receipt.Target, fetched, receipt.PullRequest, view.MergeCommit.OID)
	}
	paths, err := attestedLandingPaths(fetchCtx, run, canonical, receipt.TargetSHA, receipt.Candidate.SHA, fetched)
	if err != nil {
		return WorktreeMergeAttestedLandingAcknowledgement{}, err
	}

	ack := WorktreeMergeAttestedLandingAcknowledgement{
		SchemaVersion: worktreeMergeAttestedLandingAcknowledgementSchemaVersion, Status: worktreeMergeAttestedLandingStatus,
		Attestation: WorktreeMergeAttestedLandingAttestation,
		ReceiptPath: receiptPath, AcknowledgementPath: attestedLandingAcknowledgementPath(receiptPath, receiptSHA256),
		ReceiptID: receipt.ID, ReceiptSHA256: receiptSHA256, ReceiptStatus: receipt.Status, Lane: receipt.Lane,
		Repository: receipt.Repository, Target: receipt.Target, ReceiptTargetSHA: receipt.TargetSHA, CandidateSHA: receipt.Candidate.SHA,
		PullRequest: receipt.PullRequest, PullRequestNumber: number, MergedAt: view.MergedAt,
		MergeCommitSHA: view.MergeCommit.OID, MergedHeadSHA: view.HeadRefOID, FetchedTargetSHA: fetched, Paths: paths,
		Sources: append([]WorktreeMergeSource(nil), receipt.Sources...),
		Actor:   actor, Reason: reason, RecordedAt: now().UTC(),
	}
	ack.ID = attestedLandingAcknowledgementID(ack)
	// An attestation already recorded for these exact receipt bytes is
	// returned unchanged: it is immutable and never re-signed.
	if existing, readErr := readAttestedLandingAcknowledgement(receipt); readErr == nil {
		return existing, nil
	} else if !errors.Is(readErr, os.ErrNotExist) {
		return WorktreeMergeAttestedLandingAcknowledgement{}, readErr
	}
	if !options.Apply {
		return ack, nil
	}
	if err := persistMergeAcknowledgement(ack.AcknowledgementPath, ".attested-landing-ack-*.tmp", ack, func(temporaryPath, path string, inj *filewrite.Injector) error {
		return publishMergeAcknowledgementAndSyncDirectory(temporaryPath, path, inj, os.Open)
	}, nil); err != nil {
		return WorktreeMergeAttestedLandingAcknowledgement{}, err
	}
	return ack, nil
}

// validateAttestedLandingSigner requires a named, non-automated actor and a
// reason: the release rests on them alone.
func validateAttestedLandingSigner(actor, reason string) error {
	if actor == "" || reason == "" {
		return errors.New("--actor and --reason are required: an attested landing rests on a named person's audited sign-off")
	}
	for _, automated := range automatedWorktreeMergeActors {
		if strings.EqualFold(actor, automated) {
			return fmt.Errorf("actor %q is an automated WB actor; an attested landing must be signed by a named person", actor)
		}
	}
	return nil
}

// validateAttestedLandingReceipt admits exactly the receipts the stranded
// verb would (non-terminal land phase, recoverable status, no landing SHA, a
// published pull request and candidate) that also took the pull-request
// route.
func validateAttestedLandingReceipt(receipt WorktreeMergeReceipt, receiptPath string) error {
	if err := validateStrandedLandingReceipt(receipt, receiptPath); err != nil {
		return err
	}
	if receipt.Route.Route != WorktreeMergeRoutePullRequest {
		return fmt.Errorf("receipt %s took route %q, want %q: only a pull-request landing can be attested", receiptPath, receipt.Route.Route, WorktreeMergeRoutePullRequest)
	}
	return nil
}

// readAttestedLandingReceipt hashes and decodes the same bytes, so the
// acknowledgement binds exactly the receipt revision it checked.
func readAttestedLandingReceipt(path string) (WorktreeMergeReceipt, string, error) {
	contents, err := os.ReadFile(path)
	if err != nil {
		return WorktreeMergeReceipt{}, "", err
	}
	receipt, err := decodeWorktreeMergeReceipt(path, contents)
	if err != nil {
		return WorktreeMergeReceipt{}, "", err
	}
	digest := sha256.Sum256(contents)
	return receipt, hex.EncodeToString(digest[:]), nil
}

type attestedLandingPullRequestView struct {
	Number      int    `json:"number"`
	URL         string `json:"url"`
	State       string `json:"state"`
	MergedAt    string `json:"mergedAt"`
	HeadRefOID  string `json:"headRefOid"`
	BaseRefName string `json:"baseRefName"`
	MergeCommit struct {
		OID string `json:"oid"`
	} `json:"mergeCommit"`
}

// attestedLandingPullRequestNumber reads the number from the receipt's own
// pull request URL; GitHub's answer must then name that same URL.
func attestedLandingPullRequestNumber(pullRequest string) (int, error) {
	number, err := strconv.Atoi(pullRequest[strings.LastIndex(pullRequest, "/")+1:])
	if err != nil || number <= 0 {
		return 0, fmt.Errorf("pull request %s does not end in a pull request number", pullRequest)
	}
	return number, nil
}

func readAttestedLandingPullRequest(ctx context.Context, readPR func(context.Context, string, ...string) (string, error), receipt WorktreeMergeReceipt) (attestedLandingPullRequestView, int, error) {
	number, err := attestedLandingPullRequestNumber(receipt.PullRequest)
	if err != nil {
		return attestedLandingPullRequestView{}, 0, err
	}
	output, err := readPR(ctx, "", "pr", "view", strconv.Itoa(number), "--repo", receipt.Repository,
		"--json", "number,url,state,mergedAt,mergeCommit,headRefOid,baseRefName")
	if err != nil {
		return attestedLandingPullRequestView{}, 0, fmt.Errorf("read pull request %s: %w", receipt.PullRequest, err)
	}
	var view attestedLandingPullRequestView
	if err := json.Unmarshal([]byte(output), &view); err != nil {
		return attestedLandingPullRequestView{}, 0, fmt.Errorf("decode pull request %s: %w", receipt.PullRequest, err)
	}
	switch {
	case view.Number != number || view.URL != receipt.PullRequest:
		return attestedLandingPullRequestView{}, 0, fmt.Errorf("GitHub returned pull request %d at %s, not receipted %s", view.Number, view.URL, receipt.PullRequest)
	case view.State != "MERGED":
		return attestedLandingPullRequestView{}, 0, fmt.Errorf("pull request %s is %s, not MERGED", receipt.PullRequest, view.State)
	case view.BaseRefName != receipt.Target:
		return attestedLandingPullRequestView{}, 0, fmt.Errorf("pull request %s merged into %s, not receipted target %s", receipt.PullRequest, view.BaseRefName, receipt.Target)
	case view.MergedAt == "" || view.MergeCommit.OID == "" || view.HeadRefOID == "":
		return attestedLandingPullRequestView{}, 0, fmt.Errorf("pull request %s reports MERGED without a merge time, merge commit, or head", receipt.PullRequest)
	}
	return view, number, nil
}

// attestedLandingPaths lists the candidate's own changed paths since the
// receipted target and compares each one's candidate-side blob with the
// blob at that exact path on the fetched target.
func attestedLandingPaths(ctx context.Context, run runner.Runner, canonical, base, candidate, target string) ([]WorktreeMergeAttestedLandingPath, error) {
	if _, err := runCommandStatus(ctx, run, 0, 0, canonical, "git", "cat-file", "-e", candidate+"^{commit}"); err != nil {
		return nil, fmt.Errorf("candidate %s is not available in canonical clone %s: %w", candidate, canonical, err)
	}
	diff, err := attestedLandingGit(ctx, run, canonical, "diff", "--name-only", "-z", "--no-renames", "--no-ext-diff", "--no-relative", base, candidate)
	if err != nil {
		return nil, err
	}
	names := splitNUL(diff)
	if len(names) == 0 {
		return []WorktreeMergeAttestedLandingPath{}, nil
	}
	candidateBlobs, err := attestedLandingBlobs(ctx, run, canonical, candidate, names)
	if err != nil {
		return nil, err
	}
	targetBlobs, err := attestedLandingBlobs(ctx, run, canonical, target, names)
	if err != nil {
		return nil, err
	}
	paths := make([]WorktreeMergeAttestedLandingPath, 0, len(names))
	for _, name := range names {
		path := WorktreeMergeAttestedLandingPath{Path: name, CandidateBlob: candidateBlobs[name], TargetBlob: targetBlobs[name]}
		path.State = attestedLandingPathState(path.CandidateBlob, path.TargetBlob)
		paths = append(paths, path)
	}
	return paths, nil
}

// attestedLandingPathState is present when the target holds exactly the
// candidate-side blob (or, for a path the candidate deleted, also has no
// file), absent when the target has no file where the candidate has one, and
// differs otherwise.
func attestedLandingPathState(candidateBlob, targetBlob string) string {
	switch {
	case candidateBlob == targetBlob:
		return AttestedLandingPathPresent
	case targetBlob == "":
		return AttestedLandingPathAbsent
	default:
		return AttestedLandingPathDiffers
	}
}

func attestedLandingGit(ctx context.Context, run runner.Runner, canonical string, args ...string) (string, error) {
	result, err := run.RunOpts(ctx, canonical, runner.RunOptions{Env: console.Env()}, "git", args...)
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(result.Stderr))
	}
	return result.Stdout, nil
}

// attestedLandingBlobs maps each named path to its object at commit; a path
// with no entry there is simply missing from the map.
func attestedLandingBlobs(ctx context.Context, run runner.Runner, canonical, commit string, names []string) (map[string]string, error) {
	args := append([]string{"--literal-pathspecs", "ls-tree", "-r", "-z", "--full-tree", commit, "--"}, names...)
	output, err := attestedLandingGit(ctx, run, canonical, args...)
	if err != nil {
		return nil, err
	}
	blobs := map[string]string{}
	for _, entry := range splitNUL(output) {
		meta, name, ok := strings.Cut(entry, "\t")
		fields := strings.Fields(meta)
		if !ok || len(fields) != 3 {
			return nil, fmt.Errorf("git ls-tree %s returned unexpected entry %q", commit, entry)
		}
		blobs[name] = fields[2]
	}
	return blobs, nil
}

func splitNUL(output string) []string {
	var parts []string
	for _, part := range strings.Split(output, "\x00") {
		if part != "" {
			parts = append(parts, part)
		}
	}
	return parts
}

func attestedLandingAcknowledgementPath(receiptPath, receiptSHA256 string) string {
	return receiptPath + "." + receiptSHA256[:12] + worktreeMergeAttestedLandingAcknowledgementSuffix
}

// attestedLandingAcknowledgementID hashes every field but the ID itself.
func attestedLandingAcknowledgementID(ack WorktreeMergeAttestedLandingAcknowledgement) string {
	ack.ID = ""
	// The record holds only strings, ints, ordered slices, and a time, so it
	// always marshals.
	data, _ := json.Marshal(ack)
	digest := sha256.Sum256(append([]byte("attested-landing-v1\x00"), data...))
	return hex.EncodeToString(digest[:])
}

// readAttestedLandingAcknowledgement returns the acknowledgement bound to
// the receipt's current bytes. os.ErrNotExist means none exists for this
// revision; any other error means one exists but does not match this exact
// receipt, and must never release the lane. Validation never reads the clock.
func readAttestedLandingAcknowledgement(receipt WorktreeMergeReceipt) (WorktreeMergeAttestedLandingAcknowledgement, error) {
	receiptSHA256, err := worktreeMergeReceiptSHA256(receipt.ReceiptPath)
	if err != nil {
		return WorktreeMergeAttestedLandingAcknowledgement{}, err
	}
	path := attestedLandingAcknowledgementPath(receipt.ReceiptPath, receiptSHA256)
	contents, err := os.ReadFile(path)
	if err != nil {
		return WorktreeMergeAttestedLandingAcknowledgement{}, err
	}
	var ack WorktreeMergeAttestedLandingAcknowledgement
	decoder := json.NewDecoder(bytes.NewReader(contents))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&ack); err != nil {
		return WorktreeMergeAttestedLandingAcknowledgement{}, fmt.Errorf("read attested-landing acknowledgement %s: %w", path, err)
	}
	number, numberErr := attestedLandingPullRequestNumber(receipt.PullRequest)
	if numberErr != nil || validateAttestedLandingReceipt(receipt, receipt.ReceiptPath) != nil ||
		validateAttestedLandingSigner(ack.Actor, ack.Reason) != nil || ack.Actor != strings.TrimSpace(ack.Actor) || ack.Reason != strings.TrimSpace(ack.Reason) ||
		ack.SchemaVersion != worktreeMergeAttestedLandingAcknowledgementSchemaVersion || ack.Status != worktreeMergeAttestedLandingStatus ||
		ack.Attestation != WorktreeMergeAttestedLandingAttestation || ack.AcknowledgementPath != path ||
		ack.ReceiptPath != receipt.ReceiptPath || ack.ReceiptID != receipt.ID || ack.ReceiptSHA256 != receiptSHA256 ||
		ack.ReceiptStatus != receipt.Status || ack.Lane != receipt.Lane || ack.Repository != receipt.Repository || ack.Target != receipt.Target ||
		ack.ReceiptTargetSHA != receipt.TargetSHA || ack.CandidateSHA != receipt.Candidate.SHA ||
		ack.PullRequest != receipt.PullRequest || ack.PullRequestNumber != number ||
		ack.MergedAt == "" || ack.MergeCommitSHA == "" || ack.MergedHeadSHA == "" || ack.FetchedTargetSHA == "" ||
		!validAttestedLandingPaths(ack.Paths) || !sameWorktreeMergeSources(ack.Sources, receipt.Sources) ||
		ack.RecordedAt.IsZero() || ack.ID != attestedLandingAcknowledgementID(ack) {
		return WorktreeMergeAttestedLandingAcknowledgement{}, fmt.Errorf("attested-landing acknowledgement %s does not match receipt %s", path, receipt.ReceiptPath)
	}
	return ack, nil
}

// validAttestedLandingPaths requires distinct named paths whose recorded
// state is exactly the one their recorded blobs imply.
func validAttestedLandingPaths(paths []WorktreeMergeAttestedLandingPath) bool {
	if paths == nil {
		return false
	}
	seen := make([]string, 0, len(paths))
	for _, path := range paths {
		if path.Path == "" || slices.Contains(seen, path.Path) || path.State != attestedLandingPathState(path.CandidateBlob, path.TargetBlob) {
			return false
		}
		seen = append(seen, path.Path)
	}
	return true
}

// hasAttestedLandingAcknowledgement reports whether receipt carries a valid
// attested-landing acknowledgement, which releases its lane exactly as a
// stranded-landing acknowledgement does.
func hasAttestedLandingAcknowledgement(receipt WorktreeMergeReceipt) (bool, error) {
	_, err := readAttestedLandingAcknowledgement(receipt)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// AttestedLandingText renders exactly what the acknowledgement records,
// including every path the attesting human vouches for.
func (a WorktreeMergeAttestedLandingAcknowledgement) AttestedLandingText(apply bool) string {
	var text strings.Builder
	fmt.Fprintf(&text, "status: %s\nattestation: %s\nreceipt: %s\npull-request: %s (#%d)\nmerged-at: %s\nmerge-commit: %s\nmerged-head: %s\ncandidate: %s\nreceipt-target: %s\nfetched-target: %s\nactor: %s\nreason: %s\nacknowledgement: %s\n",
		a.Status, a.Attestation, a.ReceiptPath, a.PullRequest, a.PullRequestNumber, a.MergedAt, a.MergeCommitSHA, a.MergedHeadSHA,
		a.CandidateSHA, a.ReceiptTargetSHA, a.FetchedTargetSHA, a.Actor, a.Reason, a.AcknowledgementPath)
	counts := map[string]int{}
	for _, path := range a.Paths {
		counts[path.State]++
	}
	fmt.Fprintf(&text, "candidate-paths: %d (present %d, absent %d, differs %d; whole-blob comparison, informational only)\n",
		len(a.Paths), counts[AttestedLandingPathPresent], counts[AttestedLandingPathAbsent], counts[AttestedLandingPathDiffers])
	for _, path := range a.Paths {
		fmt.Fprintf(&text, "  %-7s %s\n", path.State, path.Path)
	}
	if !apply {
		text.WriteString("dry-run only, pass --apply to record this attestation\n")
	}
	return text.String()
}
