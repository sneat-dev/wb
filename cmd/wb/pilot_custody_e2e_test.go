//go:build e2e && !windows

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/session"
	"github.com/sneat-dev/wb/internal/worktreecollab"
	"github.com/sneat-dev/wb/internal/worktreerun"
)

func enablePilotCustodyFixture(t *testing.T, projects string) string {
	t.Helper()
	projects, err := filepath.EvalSymlinks(projects)
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(projects, ".wb")
	if err := os.MkdirAll(filepath.Join(home, "messageboard"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{projects, home} {
		if err := os.Chmod(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("WB_PROJECTS_ROOT", projects)
	t.Setenv(worktreerun.PilotRootEnv, projects)
	return projects
}

func pilotCustodySnapshot(t *testing.T, service worktreecollab.Service, worktree string) worktreecollab.State {
	t.Helper()
	checkout, err := service.Ports.Resolve(t.Context(), worktree)
	if err != nil {
		t.Fatal(err)
	}
	state, found, err := service.Store.Load(checkout)
	if err != nil || !found || state.Pilot == nil {
		t.Fatalf("pilot snapshot found=%t err=%v state=%+v", found, err, state)
	}
	return state
}

//nolint:paralleltest // The Git and collaboration actor fixtures configure process-wide environment.
func TestE2EPilotRebindAndInactiveRecoveryPreserveCheckoutIncarnation(t *testing.T) {
	projects, _, worktree := initGCFixtureAt(t, newPilotTestRoot(t))
	projects = enablePilotCustodyFixture(t, projects)
	t.Setenv(messageboardPilotKeyEnv, strings.Repeat("3a", 32))
	service, err := newCollaborationService(&invocation{projectsRoot: projects})
	if err != nil {
		t.Fatal(err)
	}
	checkout, err := service.Ports.Resolve(t.Context(), worktree)
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := service.Ports.ObserveLegacy(checkout)
	if err != nil || legacy.ID == "" {
		t.Fatalf("initial owner evidence = %+v, %v", legacy, err)
	}
	binary := buildWB(t)
	owner := startCollaborationActor(t, binary, projects, "pilot-custody-owner")
	next := startCollaborationActor(t, binary, projects, "pilot-custody-successor")
	peer := startCollaborationActor(t, binary, projects, "pilot-custody-peer")
	requireCollaborationActorSuccess(t, "take", owner.run(t, "worktree", "take-ownership", checkout.Root,
		"--expected-owner", legacy.ID, "--force", "--reason", "isolated pilot fixture"))
	requireCollaborationActorSuccess(t, "join", peer.run(t, "worktree", "join", checkout.Root))
	messageFile := filepath.Join(t.TempDir(), "peer-message")
	if err := os.WriteFile(messageFile, []byte("mail surviving custody repair"), 0o600); err != nil {
		t.Fatal(err)
	}
	requireCollaborationActorSuccess(t, "send", owner.run(t, "msg", "send", "--about-worktree", checkout.Root,
		"--to-session", "pilot-custody-peer", "--idempotency-key", "pilot-custody-mail", "--message-file", messageFile))
	before := pilotCustodySnapshot(t, service, checkout.Root)
	canonical := filepath.Join(projects, "acme", "app")
	moved := filepath.Join(projects, "moved-checkout")
	gcGit(t, canonical, "worktree", "move", checkout.Root, moved)
	requireCollaborationActorSuccess(t, "rebind", owner.run(t, "worktree", "rebind", moved, "--expected-root", checkout.Root))
	rebound := pilotCustodySnapshot(t, service, moved)
	if rebound.Checkout.ID != checkout.ID || rebound.Checkout.Root != moved || *rebound.Pilot != *before.Pilot ||
		rebound.Members[before.Owner] != before.Members[before.Owner] || rebound.Revision != before.Revision+1 {
		t.Fatalf("rebind changed checkout or member incarnation: before=%+v after=%+v", before, rebound)
	}
	inbox := requireCollaborationActorSuccess(t, "inbox after rebind", peer.run(t, "msg", "inbox", "--worktree", moved))
	if !strings.Contains(inbox, "mail surviving custody repair") {
		t.Fatalf("rebind lost existing pilot mail: %q", inbox)
	}
	owner.stop()
	requireCollaborationActorSuccess(t, "prune the exited owner registration", next.run(t, "session", "prune", "--projects-root", projects))
	if _, found := session.LookupByWBSessionID(filepath.Join(projects, ".wb", session.DirName), rebound.Owner); found {
		t.Fatal("dead owner registration remained available to the recovery process")
	}
	recovered := filepath.Join(projects, "recovered-checkout")
	gcGit(t, canonical, "worktree", "move", moved, recovered)
	requireCollaborationActorSuccess(t, "recover", next.run(t, "worktree", "rebind", recovered, "--expected-root", moved,
		"--take-inactive-ownership", "--expected-owner", rebound.Owner,
		"--expected-owner-epoch", strconv.FormatUint(rebound.OwnerEpoch, 10),
		"--expected-revision", strconv.FormatUint(rebound.Revision, 10), "--reason", "previous owner exited"))
	after := pilotCustodySnapshot(t, service, recovered)
	member := after.Members["pilot-custody-successor"]
	if after.Owner != "pilot-custody-successor" || after.Checkout.Root != recovered || after.Checkout.ID != checkout.ID ||
		after.Pilot.CheckoutID != before.Pilot.CheckoutID || after.Pilot.Fence != before.Pilot.Fence ||
		after.Pilot.RosterRevision != rebound.Pilot.RosterRevision+1 || after.OwnerEpoch != rebound.OwnerEpoch+1 ||
		after.Members[before.Owner] != before.Members[before.Owner] ||
		member.JoinID == "" || member.JoinID == before.Members[before.Owner].JoinID || member.SessionFence == "" {
		t.Fatalf("recovery did not publish the same incarnation and a fresh successor grant: %+v", after)
	}
	inbox = requireCollaborationActorSuccess(t, "inbox after recovery", peer.run(t, "msg", "inbox", "--worktree", recovered))
	if !strings.Contains(inbox, "mail surviving custody repair") {
		t.Fatalf("recovery lost existing pilot mail: %q", inbox)
	}
}

//nolint:paralleltest // The retirement CLI fixture configures process-wide Git and WB environment.
func TestE2EPilotRetirementRemovesOnlyTheVerifiedCoordinationSnapshot(t *testing.T) {
	setGitIdentity(t)
	projects := enablePilotCustodyFixture(t, setUpRenameCLIFixtureAt(t, newPilotTestRoot(t)))
	configureLocalRetireRemotes(t)
	prompt := writeOriginalPromptFixture(t, "retire disposable pilot checkout")
	var stdout, stderr bytes.Buffer
	runCLI := func(args ...string) {
		t.Helper()
		stdout.Reset()
		stderr.Reset()
		if code := run(append([]string{"worktree"}, args...), &stdout, &stderr); code != exitOK {
			t.Fatalf("worktree %v exit=%d stdout=%s stderr=%s", args, code, stdout.String(), stderr.String())
		}
	}
	const task = "pilot-retire"
	runCLI("create", task, "acme/app", "--model", "unknown", "--original-prompt-file", prompt)
	_, created, ok := strings.Cut(stdout.String(), ": ")
	worktree, _, _ := strings.Cut(created, " (")
	if !ok || worktree == "" {
		t.Fatalf("missing checkout path: %q", stdout.String())
	}
	if _, err := session.Register(filepath.Join(projects, ".wb", session.DirName), session.Record{
		PID: os.Getpid(), WBSessionID: "pilot-retirement-owner", Runtime: "codex", NativeHarnessID: "pilot-retirement-owner",
	}); err != nil {
		t.Fatal(err)
	}
	service, err := newCollaborationService(&invocation{projectsRoot: projects})
	if err != nil {
		t.Fatal(err)
	}
	checkout, err := service.Ports.Resolve(t.Context(), worktree)
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := service.Ports.ObserveLegacy(checkout)
	if err != nil {
		t.Fatal(err)
	}
	expected := worktreecollab.NoOwner
	if legacy.ID != "" {
		expected = legacy.ID
	}
	runCLI("take-ownership", checkout.Root, "--expected-owner", expected, "--force", "--reason", "isolated retirement fixture")
	state := pilotCustodySnapshot(t, service, checkout.Root)
	snapshot := staleSnapshotPath(projects, checkout)
	assertGone := func(path string) {
		t.Helper()
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s remains: %v", path, err)
		}
	}

	assertRetirementRefused := func(reason string) {
		t.Helper()
		stdout.Reset()
		stderr.Reset()
		if code := run([]string{"worktree", "retire", task, "--preserve", "branch"}, &stdout, &stderr); code == exitOK ||
			!strings.Contains(stderr.String(), reason) {
			t.Fatalf("retire accepted invalid pilot custody: exit=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
		}
	}
	t.Setenv(worktreerun.PilotRootEnv, "")
	assertRetirementRefused("isolated MessageBoard requires")
	t.Setenv(worktreerun.PilotRootEnv, projects)

	raw, err := os.ReadFile(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	stale := state.Members[state.Owner]
	stale.SessionFence = "stale-generation"
	state.Members[state.Owner] = stale
	altered, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(snapshot, altered, 0o600); err != nil {
		t.Fatal(err)
	}
	assertRetirementRefused("pilot owner session generation cannot be corroborated")
	if err := os.WriteFile(snapshot, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	runCLI("retire", task, "--preserve", "branch", "--apply", "--format", "json")
	var result struct {
		Phase string `json:"phase"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil || result.Phase != "complete" || strings.Contains(stderr.String(), "not removed") {
		t.Fatalf("retirement incomplete: stdout=%s stderr=%s", stdout.String(), stderr.String())
	}
	assertGone(state.Checkout.Root)
	assertGone(snapshot)
	entries, err := os.ReadDir(filepath.Join(projects, ".wb", "messageboard"))
	if err != nil || len(entries) != 0 {
		t.Fatalf("retirement opened a MessageBoard database: entries=%v err=%v", entries, err)
	}
}
