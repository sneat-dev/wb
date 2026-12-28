package worktrees

import (
	"context"
	"encoding/json"
	"github.com/sneat-dev/wb/internal/wbhome"
	"github.com/sneat-dev/wb/internal/worktreeretire"
	"os"
	"strings"
	"testing"
	"time"
)

func TestGCOriginPlanAndClaimFence(t *testing.T) {
	t.Parallel()
	a, b := strings.Repeat("a", 40), strings.Repeat("b", 40)
	now := time.Now()
	for _, test := range []struct {
		name, remote, action         string
		ancestor, observed, eligible bool
	}{
		{"diverged", a, "retain", false, true, false},
		{"equal", b, "delete", false, true, true},
		{"ancestor", a, "delete", true, true, true},
		{"absent", "", "absent", false, true, true},
		{"unavailable", "", "unknown", false, false, false},
		{"active", b, "retain", false, true, false},
	} {
		r := ListResult{Task: "lane", Repository: "acme/app", Branch: "topic", WorktreeDir: t.TempDir(), RunID: "new-run", ClaimID: "new-claim", WorkLogSessionID: "same-pid", Clean: true, IntegratedAtOrigin: true, HeadSHA: b, RemoteHeadSHA: test.remote, remoteObserved: test.observed, RemoteHeadAncestorOfHead: test.ancestor, RemoteTargetSHA: b}
		if test.name == "active" {
			r.OwnerState = "active"
		}
		r.LastActivityAt = now.Add(-3 * time.Hour)
		e := classifyForGC(r, GCOptions{DeleteRemote: true, SessionFreshness: time.Hour}, now)
		if test.name == "active" && strings.Contains(strings.Join(e.Warnings, " "), "recycled") {
			t.Fatal(e.Warnings)
		}
		if e.Eligible != test.eligible || e.OriginAction != test.action || !strings.Contains(e.String(), "claim=new-claim") {
			t.Fatal(e)
		}
		if test.name == "diverged" {
			local := classifyForGC(r, GCOptions{SessionFreshness: time.Hour}, now)
			if local.Eligible || !strings.Contains(local.Reason, "independent origin tip") {
				t.Fatal(local)
			}

			g := GCOutcome{Entries: []GCEntry{e}, Totals: map[string]int{}}
			summarizeGC(&g)
			c := CleanOutcome{Worktrees: &g, Totals: map[string]int{}}
			summarizeClean(&c)
			body, err := json.Marshal(c)
			if err != nil || c.Refused() != 1 || c.Totals["worktree_origin_retained"] != 1 || !strings.Contains(string(body), `"origin_action":"retain"`) || !strings.Contains(e.String(), "origin=retain@"+a) || !strings.Contains(e.String(), "local=keep@"+b) {
				t.Fatal(string(body), err)
			}
		}
		if test.name == "equal" {
			opt := CleanupOptions{gcPlan: &e, DeleteRemote: true}
			if err := recheckGCCleanupActivity(t.Context(), opt, r, now); err != nil {
				t.Fatal(err)
			}
			r.RunID = "old-run"
			if err := recheckGCCleanupActivity(t.Context(), opt, r, now); err == nil {
				t.Fatal("shared PID closed another run")
			}
			r.RunID = e.RunID
			r.RemoteTargetSHA = a
			if err := recheckGCCleanupActivity(t.Context(), opt, r, now); err == nil {
				t.Fatal("target changed under custody")
			}
			r.RemoteTargetSHA = e.TargetSHA
			r.RemoteHeadSHA = a
			if err := recheckGCCleanupActivity(t.Context(), opt, r, now); err == nil {
				t.Fatal("origin advanced")
			}
		}
	}
}
func TestSavedHandoffAndClaimBinding(t *testing.T) {
	t.Parallel()
	o, p, _, rec := retireSavedFixture(t)
	o.HandoffTo = "reviewer"
	if _, err := retireWithEntryPorts(t.Context(), o, p); err == nil {
		t.Fatal("no reason")
	}
	o.HandoffReason = "batch seed"
	result, err := retireWithEntryPorts(t.Context(), o, p)
	if err != nil || result.RemoteOwner != "reviewer" || result.RemoteOutcome != "handed_off" || rec.reports[0].RunID != "run" {
		t.Fatal(result, err)
	}
	p.readClaim = func(string, string) (workLogClaim, workLogProjection, error) {
		return workLogClaim{}, workLogProjection{}, errSavedBoom
	}
	if _, err = retireWithEntryPorts(t.Context(), o, p); err == nil {
		t.Fatal("no claim")
	}
}

func TestGCUnavailableInventoryFailsAllScope(t *testing.T) {
	t.Parallel()
	c := CleanOutcome{Selection: CleanSelection{Scope: CleanScopeAll}, Worktrees: &GCOutcome{Diagnostics: []ListDiagnostic{{Task: "unknown"}}}, Totals: map[string]int{}}
	summarizeClean(&c)
	if c.Refused() != 1 || c.Totals["worktree_origin_unknown"] != 1 {
		t.Fatal(c.Totals)
	}
}

func TestSavedHandoffFencesSweepAndBranchInventory(t *testing.T) {
	t.Parallel()
	o, p, _, _ := retireSavedFixture(t)
	o.HandoffTo, o.HandoffReason = "reviewer", "seed"
	tr, err := retireWithEntryPorts(t.Context(), o, p)
	if err != nil {
		t.Fatal(err)
	}
	if err = writeRetireReport(tr); err != nil {
		t.Fatal(err)
	}
	home, err := wbhome.Root(o.ProjectsRoot)
	if err != nil {
		t.Fatal(err)
	}
	holds, err := worktreeretire.Handoffs(home)
	if err != nil || len(holds) != 1 {
		t.Fatal(holds, err)
	}
	e := GCEntry{Task: tr.Task, Repository: tr.Repository, Branch: tr.Branch, HeadSHA: tr.SourceSHA, RemoteHeadSHA: tr.SourceSHA, Eligible: true, OriginAction: "delete"}
	r := ListResult{Task: e.Task, Repository: e.Repository, Branch: e.Branch, HeadSHA: e.HeadSHA, RemoteHeadSHA: e.HeadSHA}
	opts := CleanupOptions{ProjectsRoot: o.ProjectsRoot, gcPlan: &e, DeleteRemote: true}
	if err = recheckGCCleanupActivity(t.Context(), opts, r, time.Now()); err == nil {
		t.Fatal("handoff ignored")
	}
	opts.gcPlan = nil
	if err = recheckGCCleanupActivity(t.Context(), opts, r, time.Now()); err == nil || !strings.Contains(err.Error(), "reviewer") {
		t.Fatal("named cleanup ignored handoff", err)
	}
	uses, err := branchInventoryService().Ports.ListInUse(t.Context(), o.ProjectsRoot, "")
	if err != nil || len(uses) == 0 {
		t.Fatal(uses, err)
	}
	if err = os.WriteFile(tr.ReportPath, []byte("corrupt"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = recheckGCCleanupActivity(t.Context(), opts, r, time.Now()); err == nil || !strings.Contains(err.Error(), "check saved handoffs") {
		t.Fatal(err)
	}
	opts.ProjectsRoot = "bad\x00"
	if err = recheckGCCleanupActivity(t.Context(), opts, r, time.Now()); err == nil {
		t.Fatal("bad root")
	}
	e.checkHandoff(holds, nil)
	if e.Eligible || e.OriginAction != "retain" || !strings.Contains(e.OriginReason, "reviewer") {
		t.Fatal(e)
	}
	e.OriginAction = "delete"
	e.reportFailedApply()
	outcome := GCOutcome{Entries: []GCEntry{e}, Totals: map[string]int{}, Apply: true}
	summarizeGC(&outcome)
	if e.OriginAction != "unknown" || outcome.Totals["origin_retained"] != 1 {
		t.Fatal(e, outcome)
	}
}
func TestContainedInRefusesUnknownSource(t *testing.T) {
	t.Parallel()
	o, p, _, _ := retireSavedFixture(t)
	o.ContainedIn = "top"
	p.remoteSHA = func(context.Context, string, string, string) (string, error) { return "", errSavedBoom }
	if _, err := retireWithEntryPorts(t.Context(), o, p); err == nil || !strings.Contains(err.Error(), "source branch head") {
		t.Fatal(err)
	}
}

func TestSavedHandoffSurvivesInterruptedRemoval(t *testing.T) {
	t.Parallel()
	o, p, _, _ := retireSavedFixture(t)
	o.HandoffTo, o.HandoffReason = "receiver", "batch"
	p.saved.writeReport = writeRetireReport
	remove := p.saved.removeLocal
	p.saved.removeLocal = func(context.Context, *cleanupTaskHandle, ListResult, *RetireResult, func(string) error, string) error {
		return errSavedBoom
	}
	tr, err := retireWithEntryPorts(t.Context(), o, p)
	if err == nil || tr.Phase != "removing_local" {
		t.Fatal(tr, err)
	}
	before, err := worktreeretire.ReadReportSnapshot(tr.ReportPath)
	if err != nil {
		t.Fatal(err)
	}
	p.saved.removeLocal = remove
	o.HandoffTo, o.HandoffReason = "", ""
	if _, err = retireWithEntryPorts(t.Context(), o, p); err == nil || !strings.Contains(err.Error(), "original --handoff-to") {
		t.Fatal(err)
	}
	after, err := worktreeretire.ReadReportSnapshot(tr.ReportPath)
	if err != nil || before.SHA256 != after.SHA256 {
		t.Fatal("lost receiver hold", err)
	}
	o.HandoffTo, o.HandoffReason = "receiver", "batch"
	if tr, err = retireWithEntryPorts(t.Context(), o, p); err != nil || tr.Phase != "complete" || tr.RemoteOwner != "receiver" {
		t.Fatal(tr, err)
	}
	if err = os.WriteFile(tr.ReportPath, []byte("corrupt"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = retireWithEntryPorts(t.Context(), o, p); err == nil || !strings.Contains(err.Error(), "prior saved receipt") {
		t.Fatal(err)
	}
}
