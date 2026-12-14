package orchestrate

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/runner"
	"github.com/sneat-dev/wb/internal/runner/runnertest"
	"github.com/sneat-dev/wb/internal/wbhome"
)

const (
	attestedBase      = "1111111111111111111111111111111111111111"
	attestedCandidate = "2222222222222222222222222222222222222222"
	attestedMerge     = "3333333333333333333333333333333333333333"
	attestedHead      = "4444444444444444444444444444444444444444"
	attestedTarget    = "5555555555555555555555555555555555555555"
	attestedPR        = "https://github.com/acme/app/pull/1070"
)

var attestedNow = time.Date(2026, 12, 14, 9, 30, 0, 123, time.UTC)

// attestedLandingReceipt persists a stranded checks_pending land receipt in a
// fresh projects root's report store, then lets mutate reshape it first.
func attestedLandingReceipt(t *testing.T, mutate func(*WorktreeMergeReceipt)) (string, WorktreeMergeReceipt) {
	t.Helper()
	root := t.TempDir()
	home, err := wbhome.Root(root)
	if err != nil {
		t.Fatal(err)
	}
	reports := filepath.Join(home, "reports", "worktree-merge")
	if err := os.MkdirAll(reports, 0o700); err != nil {
		t.Fatal(err)
	}
	receipt := WorktreeMergeReceipt{
		SchemaVersion: WorktreeMergeSchemaVersion, ID: "merge-acme-app-main-attested",
		Lane: worktreeMergeLaneID("acme/app", "main"), Phase: WorktreeMergePhaseLand, Status: WorktreeMergeChecksPending,
		Repository: "acme/app", Target: "main", TargetSHA: attestedBase,
		Candidate:             WorktreeMergeCandidate{SHA: attestedCandidate, Branch: "wb/integration/main/attested"},
		PublishedCandidateSHA: attestedCandidate, PullRequest: attestedPR,
		Route:   WorktreeMergeRouteDecision{Requested: WorktreeMergeRouteAuto, Route: WorktreeMergeRoutePullRequest},
		Sources: []WorktreeMergeSource{{Task: "source", Worktree: "/gone/source", Branch: "source", SHA: attestedCandidate}},
	}
	if mutate != nil {
		mutate(&receipt)
	}
	receipt.ReceiptPath = filepath.Join(reports, receipt.ID+".json")
	if err := persistWorktreeMergeReceipt(receipt); err != nil {
		t.Fatal(err)
	}
	return root, receipt
}

func attestedPullRequestJSON(mutate func(map[string]any)) string {
	view := map[string]any{
		"number": 1070, "url": attestedPR, "state": "MERGED", "mergedAt": "2026-12-06T18:00:00Z",
		"headRefOid": attestedHead, "baseRefName": "main", "mergeCommit": map[string]any{"oid": attestedMerge},
	}
	if mutate != nil {
		mutate(view)
	}
	data, _ := json.Marshal(view)
	return string(data)
}

func attestedReadPR(output string, err error) func(context.Context, string, ...string) (string, error) {
	return func(_ context.Context, _ string, args ...string) (string, error) {
		if len(args) != 7 || !slices.Equal(args[:4], []string{"pr", "view", "1070", "--repo"}) || args[6] != "number,url,state,mergedAt,mergeCommit,headRefOid,baseRefName" {
			return "", errors.New("unexpected gh call " + strings.Join(args, " "))
		}
		return output, err
	}
}

// attestedStep is one git call acknowledgeAttestedLanding makes, matched by
// its first distinguishing arguments.
type attestedStep struct {
	match  []string
	result runner.Result
	err    error
}

const attestedDiff = "kept.txt\x00dropped.txt\x00changed.txt\x00renamed-away.txt\x00gone.txt\x00"

func attestedSteps() []attestedStep {
	return []attestedStep{
		{match: []string{"fetch"}},
		{match: []string{"rev-parse"}, result: runner.Result{CombinedOutput: attestedTarget + "\n"}},
		{match: []string{"merge-base"}, result: runner.Result{CombinedOutput: attestedMerge + "\n"}},
		{match: []string{"cat-file"}},
		{match: []string{"diff"}, result: runner.Result{Stdout: attestedDiff}},
		{match: []string{"ls-tree", attestedCandidate}, result: runner.Result{Stdout: "100644 blob aaa\tkept.txt\x00100644 blob bbb\tdropped.txt\x00100644 blob ccc\tchanged.txt\x00100644 blob ddd\trenamed-away.txt\x00"}},
		{match: []string{"ls-tree", attestedTarget}, result: runner.Result{Stdout: "100644 blob aaa\tkept.txt\x00100644 blob eee\tchanged.txt\x00"}},
	}
}

func attestedFake(t *testing.T, override func([]attestedStep) []attestedStep) *runnertest.Fake {
	t.Helper()
	steps := attestedSteps()
	if override != nil {
		steps = override(steps)
	}
	fake := runnertest.New(t)
	for _, step := range steps {
		match := step.match
		fake.Expect(func(call runnertest.Call) bool {
			for _, arg := range match {
				if !slices.Contains(call.Args, arg) {
					return false
				}
			}
			return true
		}, step.result, step.err)
	}
	return fake
}

func setAttestedStep(key string, result runner.Result, err error) func([]attestedStep) []attestedStep {
	return func(steps []attestedStep) []attestedStep {
		for index := range steps {
			if steps[index].match[0] == key && (key != "ls-tree" || steps[index].match[1] == attestedCandidate) {
				steps[index].result, steps[index].err = result, err
			}
		}
		return steps
	}
}

func attestedOptions(root string, receipt WorktreeMergeReceipt, apply bool) WorktreeMergeAttestedLandingOptions {
	return WorktreeMergeAttestedLandingOptions{ProjectsRoot: root, Receipt: receipt.ReceiptPath, Apply: apply, Actor: " alex ", Reason: " PR merged; dropped files landed separately "}
}

func TestAttestedLandingRecordsComputedEvidenceAndReleasesTheLane(t *testing.T) {
	t.Parallel()
	root, receipt := attestedLandingReceipt(t, nil)
	now := func() time.Time { return attestedNow }
	if held, err := hasAttestedLandingAcknowledgement(receipt); err != nil || held {
		t.Fatalf("receipt without attestation reads as attested: %v %v", held, err)
	}

	dryRun, err := acknowledgeAttestedLanding(context.Background(), attestedOptions(root, receipt, false), attestedReadPR(attestedPullRequestJSON(nil), nil), attestedFake(t, nil), now)
	if err != nil {
		t.Fatal(err)
	}
	if _, statErr := os.Stat(dryRun.AcknowledgementPath); !os.IsNotExist(statErr) {
		t.Fatalf("dry run wrote the attestation: %v", statErr)
	}
	want := []WorktreeMergeAttestedLandingPath{
		{Path: "kept.txt", CandidateBlob: "aaa", TargetBlob: "aaa", State: AttestedLandingPathPresent},
		{Path: "dropped.txt", CandidateBlob: "bbb", State: AttestedLandingPathAbsent},
		{Path: "changed.txt", CandidateBlob: "ccc", TargetBlob: "eee", State: AttestedLandingPathDiffers},
		{Path: "renamed-away.txt", CandidateBlob: "ddd", State: AttestedLandingPathAbsent},
		{Path: "gone.txt", State: AttestedLandingPathPresent},
	}
	if !slices.Equal(dryRun.Paths, want) || dryRun.Actor != "alex" || dryRun.Reason != "PR merged; dropped files landed separately" ||
		dryRun.PullRequestNumber != 1070 || dryRun.MergeCommitSHA != attestedMerge || dryRun.MergedHeadSHA != attestedHead ||
		dryRun.FetchedTargetSHA != attestedTarget || dryRun.ReceiptTargetSHA != attestedBase || dryRun.CandidateSHA != attestedCandidate ||
		dryRun.Attestation != WorktreeMergeAttestedLandingAttestation || !dryRun.RecordedAt.Equal(attestedNow) {
		t.Fatalf("dry-run attestation = %+v", dryRun)
	}
	if released, err := worktreeMergeReceiptReleasedByRecordedEvidence(context.Background(), root, runnertest.New(t), receipt); err != nil || released {
		t.Fatalf("dry run released the lane: %v %v", released, err)
	}

	applied, err := acknowledgeAttestedLanding(context.Background(), attestedOptions(root, receipt, true), attestedReadPR(attestedPullRequestJSON(nil), nil), attestedFake(t, nil), now)
	if err != nil {
		t.Fatal(err)
	}
	if applied.ID != dryRun.ID {
		t.Fatalf("applied attestation %s differs from the dry run %s at the same instant", applied.ID, dryRun.ID)
	}
	reread, err := readAttestedLandingAcknowledgement(receipt)
	if err != nil || reread.ID != applied.ID || !slices.Equal(reread.Paths, want) {
		t.Fatalf("re-read attestation = %+v err=%v", reread, err)
	}
	if released, err := worktreeMergeReceiptReleasedByRecordedEvidence(context.Background(), root, runnertest.New(t), receipt); err != nil || !released {
		t.Fatalf("lane scan did not honour the attestation: %v %v", released, err)
	}
	later := func() time.Time { return attestedNow.Add(time.Hour) }
	again, err := acknowledgeAttestedLanding(context.Background(), attestedOptions(root, receipt, true), attestedReadPR(attestedPullRequestJSON(nil), nil), attestedFake(t, nil), later)
	if err != nil || again.ID != applied.ID {
		t.Fatalf("a recorded attestation was re-signed: %+v err=%v", again, err)
	}
}

func TestAttestedLandingRecordsAnEmptyCandidateChangeWithoutTreeReads(t *testing.T) {
	t.Parallel()
	root, receipt := attestedLandingReceipt(t, nil)
	fake := attestedFake(t, func(steps []attestedStep) []attestedStep {
		steps[4].result = runner.Result{}
		return steps[:5]
	})
	ack, err := acknowledgeAttestedLanding(context.Background(), attestedOptions(root, receipt, false), attestedReadPR(attestedPullRequestJSON(nil), nil), fake, time.Now)
	if err != nil || ack.Paths == nil || len(ack.Paths) != 0 {
		t.Fatalf("empty-change attestation = %+v err=%v", ack, err)
	}
}

func TestAttestedLandingRefusesUnprovedMergeOrSignOff(t *testing.T) {
	t.Parallel()
	failure := errors.New("exit status 128")
	tests := []struct {
		name    string
		receipt func(*WorktreeMergeReceipt)
		options func(*WorktreeMergeAttestedLandingOptions)
		pr      string
		prErr   error
		git     func([]attestedStep) []attestedStep
		noGit   bool
		want    string
	}{
		{name: "actor missing", options: func(o *WorktreeMergeAttestedLandingOptions) { o.Actor = "  " }, noGit: true, want: "--actor and --reason are required"},
		{name: "reason missing", options: func(o *WorktreeMergeAttestedLandingOptions) { o.Reason = "" }, noGit: true, want: "--actor and --reason are required"},
		{name: "automated actor", options: func(o *WorktreeMergeAttestedLandingOptions) { o.Actor = "WB Merger-Lane Scan" }, noGit: true, want: "is an automated WB actor"},
		{name: "receipt missing", options: func(o *WorktreeMergeAttestedLandingOptions) {
			o.Receipt = filepath.Join(o.ProjectsRoot, "missing.json")
		}, noGit: true, want: "missing.json"},
		{name: "terminal receipt", receipt: func(r *WorktreeMergeReceipt) { r.Status = WorktreeMergeComplete }, noGit: true, want: "want recoverable land receipt"},
		{name: "landing already recorded", receipt: func(r *WorktreeMergeReceipt) { r.LandingSHA = attestedMerge }, noGit: true, want: "already recorded a landing SHA"},
		{name: "direct route", receipt: func(r *WorktreeMergeReceipt) { r.Route.Route = WorktreeMergeRouteDirect }, noGit: true, want: `took route "direct"`},
		{name: "pull request URL without number", receipt: func(r *WorktreeMergeReceipt) { r.PullRequest = "https://github.com/acme/app/pulls" }, noGit: true, want: "does not end in a pull request number"},
		{name: "pull request unreadable", prErr: failure, noGit: true, want: "read pull request " + attestedPR},
		{name: "pull request undecodable", pr: "{", noGit: true, want: "decode pull request"},
		{name: "different pull request", pr: attestedPullRequestJSON(func(v map[string]any) { v["url"] = "https://github.com/acme/other/pull/1070" }), noGit: true, want: "not receipted " + attestedPR},
		{name: "pull request not merged", pr: attestedPullRequestJSON(func(v map[string]any) { v["state"] = "CLOSED" }), noGit: true, want: "is CLOSED, not MERGED"},
		{name: "base differs", pr: attestedPullRequestJSON(func(v map[string]any) { v["baseRefName"] = "release" }), noGit: true, want: "merged into release, not receipted target main"},
		{name: "merge commit missing", pr: attestedPullRequestJSON(func(v map[string]any) { v["mergeCommit"] = map[string]any{"oid": ""} }), noGit: true, want: "without a merge time, merge commit, or head"},
		{name: "repository unresolvable", receipt: func(r *WorktreeMergeReceipt) {
			r.Repository, r.Lane = "not a repository", worktreeMergeLaneID("not a repository", "main")
		}, pr: "", noGit: true, want: "repository"},
		{name: "target fetch fails", git: setAttestedStep("fetch", runner.Result{}, failure), want: "fetch exact remote target main"},
		{name: "merge commit ancestry unreadable", git: setAttestedStep("merge-base", runner.Result{}, failure), want: "prove merge commit " + attestedMerge},
		{name: "merge commit not on target", git: setAttestedStep("merge-base", runner.Result{CombinedOutput: attestedBase + "\n"}, nil), want: "does not contain pull request " + attestedPR + " merge commit " + attestedMerge},
		{name: "candidate object missing", git: setAttestedStep("cat-file", runner.Result{}, failure), want: "candidate " + attestedCandidate + " is not available"},
		{name: "changed paths unreadable", git: setAttestedStep("diff", runner.Result{Stderr: "bad revision"}, failure), want: "bad revision"},
		{name: "candidate tree unreadable", git: setAttestedStep("ls-tree", runner.Result{}, failure), want: "ls-tree"},
		{name: "candidate tree malformed", git: setAttestedStep("ls-tree", runner.Result{Stdout: "garbage\x00"}, nil), want: `unexpected entry "garbage"`},
		{name: "target tree unreadable", git: func(steps []attestedStep) []attestedStep {
			steps[6].err = failure
			return steps
		}, want: "ls-tree"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			root, receipt := attestedLandingReceipt(t, tt.receipt)
			options := attestedOptions(root, receipt, true)
			if tt.options != nil {
				tt.options(&options)
			}
			pr := tt.pr
			if pr == "" {
				pr = attestedPullRequestJSON(nil)
			}
			var fake runner.Runner = runnertest.New(t)
			if !tt.noGit {
				fake = attestedFake(t, tt.git)
			}
			ack, err := acknowledgeAttestedLanding(context.Background(), options, attestedReadPR(pr, tt.prErr), fake, time.Now)
			if err == nil || ack.ID != "" || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("attestation = %+v, %v; want refusal containing %q", ack, err, tt.want)
			}
			if held, readErr := hasAttestedLandingAcknowledgement(receipt); readErr != nil || held {
				t.Fatalf("refused attestation released the lane: %v %v", held, readErr)
			}
		})
	}
}

func TestAttestedLandingRefusesAnUnreadableReceiptAndAHeldLane(t *testing.T) {
	t.Parallel()
	root, receipt := attestedLandingReceipt(t, nil)
	broken := filepath.Join(filepath.Dir(receipt.ReceiptPath), "broken.json")
	if err := os.WriteFile(broken, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	options := attestedOptions(root, receipt, false)
	options.Receipt = broken
	if _, err := acknowledgeAttestedLanding(context.Background(), options, attestedReadPR("", nil), runnertest.New(t), time.Now); err == nil || !strings.Contains(err.Error(), "decode merge receipt") {
		t.Fatalf("undecodable receipt = %v", err)
	}
	unreadable := filepath.Join(filepath.Dir(receipt.ReceiptPath), "unreadable.json")
	if err := os.WriteFile(unreadable, []byte("{}"), 0o000); err != nil {
		t.Fatal(err)
	}
	options.Receipt = unreadable
	if _, err := acknowledgeAttestedLanding(context.Background(), options, attestedReadPR("", nil), runnertest.New(t), time.Now); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("unreadable receipt = %v", err)
	}
	lock, err := AcquireOperationLock(root, receipt.Lane, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lock.Release() })
	if _, err := acknowledgeAttestedLanding(context.Background(), attestedOptions(root, receipt, false), attestedReadPR("", nil), runnertest.New(t), time.Now); err == nil {
		t.Fatal("attestation proceeded while another operation held the lane")
	}
}

func TestAttestedLandingRefusesWhenItCannotRecordTheAttestation(t *testing.T) {
	t.Parallel()
	root, receipt := attestedLandingReceipt(t, nil)
	reports := filepath.Dir(receipt.ReceiptPath)
	if err := os.Chmod(reports, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(reports, 0o700) })
	if _, err := acknowledgeAttestedLanding(context.Background(), attestedOptions(root, receipt, true), attestedReadPR(attestedPullRequestJSON(nil), nil), attestedFake(t, nil), time.Now); err == nil {
		t.Fatal("attestation reported success without writing its record")
	}
}

// rewriteAttestation replaces the recorded attestation with a mutated copy,
// recomputing the ID unless keepID, so only the mutated field is under test.
func rewriteAttestation(t *testing.T, ack WorktreeMergeAttestedLandingAcknowledgement, keepID bool, mutate func(*WorktreeMergeAttestedLandingAcknowledgement)) {
	t.Helper()
	path := ack.AcknowledgementPath
	ack.Paths = slices.Clone(ack.Paths)
	ack.Sources = slices.Clone(ack.Sources)
	mutate(&ack)
	if !keepID {
		ack.ID = attestedLandingAcknowledgementID(ack)
	}
	data, err := json.Marshal(ack)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestAttestedLandingAcknowledgementRefusesTamperingOnRead(t *testing.T) {
	t.Parallel()
	type mutation = func(*WorktreeMergeAttestedLandingAcknowledgement)
	tests := map[string]struct {
		mutate mutation
		keepID bool
	}{
		"ID not recomputed":          {mutate: func(a *WorktreeMergeAttestedLandingAcknowledgement) { a.Reason = "edited" }, keepID: true},
		"automated actor":            {mutate: func(a *WorktreeMergeAttestedLandingAcknowledgement) { a.Actor = WorktreeMergeTargetAbsorbedScanActor }},
		"padded actor":               {mutate: func(a *WorktreeMergeAttestedLandingAcknowledgement) { a.Actor = " alex" }},
		"padded reason":              {mutate: func(a *WorktreeMergeAttestedLandingAcknowledgement) { a.Reason += " " }},
		"attestation text changed":   {mutate: func(a *WorktreeMergeAttestedLandingAcknowledgement) { a.Attestation = "proved" }},
		"schema version":             {mutate: func(a *WorktreeMergeAttestedLandingAcknowledgement) { a.SchemaVersion = 2 }},
		"status":                     {mutate: func(a *WorktreeMergeAttestedLandingAcknowledgement) { a.Status = "stranded_landing_acknowledged" }},
		"receipt hash":               {mutate: func(a *WorktreeMergeAttestedLandingAcknowledgement) { a.ReceiptSHA256 = strings.Repeat("0", 64) }},
		"candidate":                  {mutate: func(a *WorktreeMergeAttestedLandingAcknowledgement) { a.CandidateSHA = attestedHead }},
		"receipt target":             {mutate: func(a *WorktreeMergeAttestedLandingAcknowledgement) { a.ReceiptTargetSHA = attestedTarget }},
		"pull request number":        {mutate: func(a *WorktreeMergeAttestedLandingAcknowledgement) { a.PullRequestNumber = 1071 }},
		"merge commit missing":       {mutate: func(a *WorktreeMergeAttestedLandingAcknowledgement) { a.MergeCommitSHA = "" }},
		"fetched target missing":     {mutate: func(a *WorktreeMergeAttestedLandingAcknowledgement) { a.FetchedTargetSHA = "" }},
		"paths missing":              {mutate: func(a *WorktreeMergeAttestedLandingAcknowledgement) { a.Paths = nil }},
		"path state forged":          {mutate: func(a *WorktreeMergeAttestedLandingAcknowledgement) { a.Paths[1].State = AttestedLandingPathPresent }},
		"path duplicated":            {mutate: func(a *WorktreeMergeAttestedLandingAcknowledgement) { a.Paths = append(a.Paths, a.Paths[0]) }},
		"path unnamed":               {mutate: func(a *WorktreeMergeAttestedLandingAcknowledgement) { a.Paths[0].Path = "" }},
		"sources changed":            {mutate: func(a *WorktreeMergeAttestedLandingAcknowledgement) { a.Sources = nil }},
		"recorded time missing":      {mutate: func(a *WorktreeMergeAttestedLandingAcknowledgement) { a.RecordedAt = time.Time{} }},
		"acknowledgement path moved": {mutate: func(a *WorktreeMergeAttestedLandingAcknowledgement) { a.AcknowledgementPath = a.ReceiptPath }},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root, receipt := attestedLandingReceipt(t, nil)
			ack, err := acknowledgeAttestedLanding(context.Background(), attestedOptions(root, receipt, true), attestedReadPR(attestedPullRequestJSON(nil), nil), attestedFake(t, nil), func() time.Time { return attestedNow })
			if err != nil {
				t.Fatal(err)
			}
			rewriteAttestation(t, ack, tt.keepID, tt.mutate)
			if _, err := readAttestedLandingAcknowledgement(receipt); err == nil || !strings.Contains(err.Error(), "does not match receipt") {
				t.Fatalf("tampered attestation read = %v", err)
			}
			if released, err := worktreeMergeReceiptReleasedByRecordedEvidence(context.Background(), root, runnertest.New(t), receipt); err == nil || released {
				t.Fatalf("lane scan honoured a tampered attestation: %v %v", released, err)
			}
		})
	}
}

func TestAttestedLandingAcknowledgementRefusesUnknownFieldsAndAnotherReceiptRevision(t *testing.T) {
	t.Parallel()
	root, receipt := attestedLandingReceipt(t, nil)
	ack, err := acknowledgeAttestedLanding(context.Background(), attestedOptions(root, receipt, true), attestedReadPR(attestedPullRequestJSON(nil), nil), attestedFake(t, nil), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(ack.AcknowledgementPath)
	if err != nil {
		t.Fatal(err)
	}
	extended := strings.Replace(string(data), "{", `{"proved": true,`, 1)
	if err := os.WriteFile(ack.AcknowledgementPath, []byte(extended), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readAttestedLandingAcknowledgement(receipt); err == nil || !strings.Contains(err.Error(), `unknown field "proved"`) {
		t.Fatalf("attestation with an unknown field read = %v", err)
	}
	if _, err := acknowledgeAttestedLanding(context.Background(), attestedOptions(root, receipt, true), attestedReadPR(attestedPullRequestJSON(nil), nil), attestedFake(t, nil), time.Now); err == nil || !strings.Contains(err.Error(), "read attested-landing acknowledgement") {
		t.Fatalf("a corrupt attestation was overwritten: %v", err)
	}
	if err := os.WriteFile(ack.AcknowledgementPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	rewritten := receipt
	rewritten.Failure = "rewritten after the attestation"
	if err := persistWorktreeMergeReceipt(rewritten); err != nil {
		t.Fatal(err)
	}
	if held, err := hasAttestedLandingAcknowledgement(rewritten); err != nil || held {
		t.Fatalf("attestation of earlier receipt bytes released a rewritten receipt: %v %v", held, err)
	}
	if err := os.Remove(rewritten.ReceiptPath); err != nil {
		t.Fatal(err)
	}
	if _, err := readAttestedLandingAcknowledgement(rewritten); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("attestation read without its receipt = %v", err)
	}
}

func TestAttestedLandingTextShowsEveryVouchedPath(t *testing.T) {
	t.Parallel()
	ack := WorktreeMergeAttestedLandingAcknowledgement{
		Status: worktreeMergeAttestedLandingStatus, Attestation: WorktreeMergeAttestedLandingAttestation, PullRequest: attestedPR, PullRequestNumber: 1070,
		Paths: []WorktreeMergeAttestedLandingPath{
			{Path: "kept.txt", State: AttestedLandingPathPresent}, {Path: "dropped.txt", State: AttestedLandingPathAbsent},
			{Path: "changed.txt", State: AttestedLandingPathDiffers},
		},
	}
	dryRun := ack.AttestedLandingText(false)
	for _, want := range []string{"attestation: human attestation, not a proof", "pull-request: " + attestedPR + " (#1070)", "candidate-paths: 3 (present 1, absent 1, differs 1;", "  absent  dropped.txt\n", "dry-run only"} {
		if !strings.Contains(dryRun, want) {
			t.Errorf("dry-run text lacks %q:\n%s", want, dryRun)
		}
	}
	if applied := ack.AttestedLandingText(true); strings.Contains(applied, "dry-run only") {
		t.Fatalf("applied text claims a dry run:\n%s", applied)
	}
}
