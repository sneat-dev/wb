package worktrees

import (
	"encoding/json"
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
