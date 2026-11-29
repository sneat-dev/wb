package worktrees

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/umbrella"
	"github.com/sneat-dev/wb/internal/wbhome"
	"github.com/sneat-dev/wb/internal/worktreeclaims"
)

// captureScanWarnings swaps umbrellaScanWarn; callers must not be parallel.
func captureScanWarnings(t *testing.T) *[]string {
	t.Helper()
	var got []string
	old := umbrellaScanWarn
	umbrellaScanWarn = func(message string) { got = append(got, message) }
	t.Cleanup(func() { umbrellaScanWarn = old })
	return &got
}

// corruptBinding writes a zero-byte binding sidecar beside claim (sneat-dev/wb#1035).
func corruptBinding(t *testing.T, home string, claim workLogClaim) string {
	t.Helper()
	path := filepath.Join(home, "worklogs", claim.EffortID, "runs", claim.RunID, "claims", claim.ClaimID+worktreeclaims.PullRequestBindingSuffix)
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestUnrelatedCorruptEffortDoesNotBlockSetShowClose(t *testing.T) { //nolint:paralleltest // swaps the package-level umbrellaScanWarn hook (captureScanWarnings)
	warnings := captureScanWarnings(t)
	root := t.TempDir()
	home, _ := wbhome.Root(root)
	now := time.Now().UTC()
	ref := umbrella.Ref{Registry: "github", ID: "acme/app#7"}
	other := umbrella.Ref{Registry: "github", ID: "acme/app#8"}

	makeUmbrellaTestClaim(t, root, "mine", "acme/app", "mine", "", now)
	member := makeUmbrellaTestClaim(t, root, "member", "acme/app", "member", ref.String(), now)
	unrelated := makeUmbrellaTestClaim(t, root, "done", "acme/app", "done", "", now)
	otherEffort := makeUmbrellaTestClaim(t, root, "elsewhere", "acme/app", "elsewhere", "", now)
	writeUmbrellaTestJSON(t, filepath.Join(home, "worklogs", "elsewhere", effortUmbrellaFileName), EffortUmbrella{Version: 1, Ref: other.String(), SetAt: now})
	badUnrelated := corruptBinding(t, home, unrelated)
	badOther := corruptBinding(t, home, otherEffort)

	// set reads only the target task's efforts.
	res, err := SetTaskUmbrella(context.Background(), root, "mine", ref)
	if err != nil || res.Claims != 1 {
		t.Fatalf("SetTaskUmbrella = %+v, %v", res, err)
	}
	// show/close read only candidate efforts.
	members, err := UmbrellaMembers(root, ref)
	if err != nil || len(members) != 2 {
		t.Fatalf("UmbrellaMembers = %+v, %v", members, err)
	}
	if got := members[0].ClaimID + members[1].ClaimID; !strings.Contains(got, member.ClaimID) {
		t.Fatalf("member missing from %+v", members)
	}
	if _, taskMembers, err := TaskUmbrellaMembers(root, "mine"); err != nil || len(taskMembers) != 1 {
		t.Fatalf("TaskUmbrellaMembers = %+v, %v", taskMembers, err)
	}
	joined := strings.Join(*warnings, "\n")
	for _, want := range []string{"skipping unrelated work-log effort done", badUnrelated, "skipping unrelated work-log effort elsewhere", badOther} {
		if !strings.Contains(joined, want) {
			t.Fatalf("warnings %q missing %q", joined, want)
		}
	}
}

func TestCorruptCandidateEffortStillRefuses(t *testing.T) { //nolint:paralleltest // swaps the package-level umbrellaScanWarn hook (captureScanWarnings)
	captureScanWarnings(t)
	root := t.TempDir()
	home, _ := wbhome.Root(root)
	now := time.Now().UTC()
	ref := umbrella.Ref{Registry: "github", ID: "acme/app#7"}

	// Candidate through umbrella.json.
	viaFile := makeUmbrellaTestClaim(t, root, "via-file", "acme/app", "via-file", "", now)
	writeUmbrellaTestJSON(t, filepath.Join(home, "worklogs", "via-file", effortUmbrellaFileName), EffortUmbrella{Version: 1, Ref: ref.String(), SetAt: now})
	path := corruptBinding(t, home, viaFile)
	if _, err := UmbrellaMembers(root, ref); err == nil || !strings.Contains(err.Error(), path) {
		t.Fatalf("corrupt umbrella.json candidate err = %v", err)
	}
	if err := os.RemoveAll(filepath.Join(home, "worklogs", "via-file")); err != nil {
		t.Fatal(err)
	}

	// Candidate through a claim that carries the umbrella.
	viaClaim := makeUmbrellaTestClaim(t, root, "via-claim", "acme/app", "via-claim", ref.String(), now)
	path = corruptBinding(t, home, viaClaim)
	if _, err := UmbrellaMembers(root, ref); err == nil || !strings.Contains(err.Error(), path) {
		t.Fatalf("corrupt claim candidate err = %v", err)
	}
	// The same corrupt effort is a candidate of its own task for set.
	if _, err := SetTaskUmbrella(context.Background(), root, "via-claim", ref); err == nil || !strings.Contains(err.Error(), path) {
		t.Fatalf("set on corrupt own task err = %v", err)
	}
	if err := os.RemoveAll(filepath.Join(home, "worklogs", "via-claim")); err != nil {
		t.Fatal(err)
	}

	// An unreadable umbrella.json cannot prove an effort unrelated to show/close,
	// but is unrelated to a task set.
	warnings := captureScanWarnings(t)
	makeUmbrellaTestClaim(t, root, "bad-umb", "acme/app", "bad-umb", "", now)
	writeUmbrellaTestJSON(t, filepath.Join(home, "worklogs", "bad-umb", effortUmbrellaFileName), EffortUmbrella{Version: 9, Ref: ref.String(), SetAt: now})
	if _, err := UmbrellaMembers(root, ref); err == nil || !strings.Contains(err.Error(), effortUmbrellaFileName) {
		t.Fatalf("corrupt umbrella.json err = %v", err)
	}
	makeUmbrellaTestClaim(t, root, "mine", "acme/app", "mine", "", now)
	if _, err := SetTaskUmbrella(context.Background(), root, "mine", ref); err != nil || len(*warnings) != 1 {
		t.Fatalf("set with unrelated corrupt umbrella.json: %v, warnings %v", err, *warnings)
	}

	// An effort whose claims cannot be read cannot be proven unrelated.
	home2Root := t.TempDir()
	home2, _ := wbhome.Root(home2Root)
	broken := makeUmbrellaTestClaim(t, home2Root, "broken", "acme/app", "broken", "", now)
	claimPath := filepath.Join(home2, "worklogs", "broken", "runs", "run-1", "claims", broken.ClaimID+".json")
	if err := os.WriteFile(claimPath, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := UmbrellaMembers(home2Root, ref); err == nil {
		t.Fatal("unreadable claim effort was skipped")
	}
	if _, err := SetTaskUmbrella(context.Background(), home2Root, "other", ref); err == nil {
		t.Fatal("unreadable claim effort was skipped for set")
	}
}

func TestClaimScopePredicates(t *testing.T) {
	t.Parallel()
	task := taskClaimScope("t")
	claims := []workLogClaim{{Task: "x"}, {Task: "t"}}
	for name, tc := range map[string]struct {
		effort string
		claims []workLogClaim
		probed bool
		want   bool
	}{
		"effort id":  {"t", nil, true, true},
		"unprobed":   {"e", nil, false, true},
		"task match": {"e", claims, true, true},
		"unrelated":  {"e", claims[:1], true, false},
	} {
		if got := task.candidate(tc.effort, "", false, nil, tc.claims, tc.probed); got != tc.want {
			t.Fatalf("task scope %s = %v", name, got)
		}
	}
	scope := umbrellaClaimScope("github:a/b#1")
	for name, tc := range map[string]struct {
		umb    string
		has    bool
		umbErr error
		claims []workLogClaim
		probed bool
		want   bool
	}{
		"umb error":     {"", false, errors.New("x"), nil, true, true},
		"file match":    {"GITHUB:a/b#1", true, nil, nil, true, true},
		"file mismatch": {"github:a/b#2", true, nil, []workLogClaim{{Umbrella: "github:a/b#1"}}, true, false},
		"unprobed":      {"", false, nil, nil, false, true},
		"claim match":   {"", false, nil, []workLogClaim{{Umbrella: " github:a/b#1 "}}, true, true},
		"unrelated":     {"", false, nil, []workLogClaim{{Umbrella: "github:a/b#2"}}, true, false},
	} {
		if got := scope.candidate("e", tc.umb, tc.has, tc.umbErr, tc.claims, tc.probed); got != tc.want {
			t.Fatalf("umbrella scope %s = %v", name, got)
		}
	}
}

func TestProbeEffortClaimsFailureBranches(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	worklogs := filepath.Join(root, "worklogs")
	mk := func(parts ...string) string {
		path := filepath.Join(append([]string{worklogs}, parts...)...)
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
		return path
	}
	file := func(parts ...string) string {
		path := filepath.Join(append([]string{worklogs}, parts...)...)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	mk("noruns")
	file("runsfile", "runs")
	mk("badrun", "runs", "bad run")
	file("runfile", "runs", "run-1")
	mk("noclaims", "runs", "run-1")
	file("claimsfile", "runs", "run-1", "claims")
	file("badclaim", "runs", "run-1", "claims", strings.Repeat("a", 64)+".json")
	if err := os.WriteFile(filepath.Join(worklogs, "badclaim", "runs", "run-1", "claims", strings.Repeat("a", 64)+".json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	id := strings.Repeat("a", 64)
	validClaim := `{"claim_id":"` + id + `","effort_id":"good","run_id":"run-1","task":"t","repository":"acme/app"}`
	put := func(effort, name, content string) {
		path := filepath.Join(worklogs, effort, "runs", "run-1", "claims", name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	put("good", ".scratch.json", "{")
	put("good", id+".pull_request.json", "")
	put("good", id+".json", validClaim)
	put("readerr", id+".json", validClaim)
	put("emptyclaim", id+".json", "{}")
	put("nullclaim", id+".json", "null")
	put("wrongeffort", id+".json", strings.Replace(validClaim, `"good"`, `"other"`, 1))
	put("orphan", id+".pull_request.json", "")
	put("nonjson", "note.txt", "x")
	put("shortname", "c1.json", validClaim)

	dir, err := os.Open(worklogs)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dir.Close() })
	all := func(d *os.File) ([]string, error) { return d.Readdirnames(-1) }
	failing := func(d *os.File) ([]string, error) { return nil, errors.New("readdir boom") }
	for name, tc := range map[string]struct {
		effort string
		read   func(*os.File) ([]string, error)
		ok     bool
		claims int
	}{
		"missing effort":  {"absent", all, false, 0},
		"no runs":         {"noruns", all, true, 0},
		"runs is file":    {"runsfile", all, false, 0},
		"runs readdir":    {"badrun", failing, false, 0},
		"unsafe run name": {"badrun", all, false, 0},
		"run is file":     {"runfile", all, false, 0},
		"no claims":       {"noclaims", all, true, 0},
		"claims is file":  {"claimsfile", all, false, 0},
		"claims readdir": {"good", func(d *os.File) ([]string, error) {
			if strings.HasSuffix(d.Name(), "claims") {
				return nil, errors.New("claims readdir boom")
			}
			return d.Readdirnames(-1)
		}, false, 0},
		"corrupt claim":  {"badclaim", all, false, 0},
		"empty claim":    {"emptyclaim", all, false, 0},
		"null claim":     {"nullclaim", all, false, 0},
		"wrong effort":   {"wrongeffort", all, false, 0},
		"orphan sidecar": {"orphan", all, false, 0},
		"non-json file":  {"nonjson", all, false, 0},
		"short stem":     {"shortname", all, false, 0},
		"good":           {"good", all, true, 1},
	} {
		claims, ok := probeEffortClaims(dir, tc.effort, tc.read)
		if ok != tc.ok || len(claims) != tc.claims {
			t.Fatalf("%s: claims=%d ok=%v", name, len(claims), ok)
		}
	}
}

func TestCollectClaimsInHomeScopedCandidateFailureReturnsError(t *testing.T) { //nolint:paralleltest // swaps the package-level umbrellaScanWarn hook (captureScanWarnings)
	captureScanWarnings(t)
	root := t.TempDir()
	home, _ := wbhome.Root(root)
	now := time.Now().UTC()
	makeUmbrellaTestClaim(t, root, "t", "acme/app", "t", "", now)
	runsPath := filepath.Join(home, "worklogs", "t", "runs")
	if err := os.RemoveAll(runsPath); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(runsPath, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := collectClaimsInHomeScoped(home, readDirNames, taskClaimScope("t")); err == nil {
		t.Fatal("candidate effort failure was swallowed")
	}
	// Its claims cannot be probed, so it cannot be proven unrelated to any task.
	if _, err := collectClaimsInHomeScoped(home, readDirNames, taskClaimScope("other")); err == nil {
		t.Fatal("unprobeable effort was skipped")
	}
}

func TestCollectClaimsDefaultTierEdges(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	home, _ := wbhome.Root(root)
	now := time.Now().UTC()
	claim := makeUmbrellaTestClaim(t, root, "t", "acme/app", "t", "", now)
	// Atomic-write scratch beside a claim is ignored.
	scratch := filepath.Join(home, "worklogs", "t", "runs", claim.RunID, "claims", ".scratch.tmp")
	if err := os.WriteFile(scratch, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	// An effort without runs holds no claims.
	if err := os.MkdirAll(filepath.Join(home, "worklogs", "empty"), 0o700); err != nil {
		t.Fatal(err)
	}
	if recs, err := collectClaimsInHome(home); err != nil || len(recs) != 1 {
		t.Fatalf("collect = %v, %v", recs, err)
	}
	if _, _, err := TaskUmbrellaMembers("bad\x00root", "t"); err == nil {
		t.Fatal("TaskUmbrellaMembers accepted NUL projectsRoot")
	}
	// An unreadable worklogs directory refuses.
	rootBad := t.TempDir()
	homeBad, _ := wbhome.Root(rootBad)
	if err := os.MkdirAll(homeBad, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(homeBad, "worklogs"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := collectClaimsInHome(homeBad); err == nil {
		t.Fatal("worklogs file accepted")
	}
}

// TestCloseRefusesWhenInvalidLegacyClaimMayHideMember is the Astra round 1
// major: an unfinished legacy member whose claim is invalid, or missing behind
// an orphan sidecar, must leave membership unknown so close never runs its
// provider checks on a partial member list.
func TestCloseRefusesWhenInvalidLegacyClaimMayHideMember(t *testing.T) { //nolint:paralleltest // swaps the package-level umbrellaScanWarn hook (captureScanWarnings)
	captureScanWarnings(t)
	ref := umbrella.Ref{Registry: "github", ID: "acme/app#7"}
	for name, tc := range map[string]func(t *testing.T, claimPath string){
		"empty object": func(t *testing.T, p string) { writeRaw(t, p, "{}") },
		"null":         func(t *testing.T, p string) { writeRaw(t, p, "null") },
		"orphan sidecar": func(t *testing.T, p string) {
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}
			writeRaw(t, strings.TrimSuffix(p, ".json")+worktreeclaims.PullRequestBindingSuffix, "")
		},
	} {
		root := t.TempDir()
		home, _ := wbhome.Root(root)
		now := time.Now().UTC()
		hidden := makeUmbrellaTestClaim(t, root, "hidden", "acme/app", "hidden", ref.String(), now)
		makeUmbrellaTestClaim(t, root, "complete", "acme/app", "complete", "", now)
		writeUmbrellaTestJSON(t, filepath.Join(home, "worklogs", "complete", effortUmbrellaFileName), EffortUmbrella{Version: 1, Ref: ref.String(), SetAt: now})
		tc(t, filepath.Join(home, "worklogs", "hidden", "runs", hidden.RunID, "claims", hidden.ClaimID+".json"))

		providerCalls := 0
		members, err := UmbrellaMembers(root, ref)
		if err == nil {
			umbrella.VerifyGitHubMembers(context.Background(), func(context.Context, ...string) umbrella.CommandResult {
				providerCalls++
				return umbrella.CommandResult{}
			}, members)
		}
		if err == nil || providerCalls != 0 {
			t.Fatalf("%s: close proceeded with %+v (provider calls %d)", name, members, providerCalls)
		}
	}
}

func writeRaw(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}
