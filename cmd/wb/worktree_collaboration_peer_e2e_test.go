//go:build e2e

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/session"
)

type collaborationActorRequest struct {
	Binary string   `json:"binary"`
	Input  string   `json:"input,omitempty"`
	Args   []string `json:"args"`
}

type collaborationActorResult struct {
	Output string `json:"output"`
	Error  string `json:"error,omitempty"`
}

// TestE2ECollaborationPeerActor is a persistent registered ancestor of real
// wb subprocesses. Each actor has its own PID, unlike re-registering one test
// process under two WB session IDs.
func TestE2ECollaborationPeerActor(t *testing.T) {
	if os.Getenv("WB_COLLAB_PEER_ACTOR") != "1" {
		return
	}
	reader := bufio.NewScanner(os.Stdin)
	for reader.Scan() {
		var request collaborationActorRequest
		if err := json.Unmarshal(reader.Bytes(), &request); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		command := exec.CommandContext(ctx, request.Binary, request.Args...)
		command.Stdin = strings.NewReader(request.Input)
		command.Env = smokeCoverageChildEnvironment(os.Environ(), testing.CoverMode(), os.Getenv("WB_TEST_NATIVE_COVERDIR"))
		output, err := command.CombinedOutput()
		cancel()
		result := collaborationActorResult{Output: string(output)}
		if err != nil {
			result.Error = err.Error()
		}
		if err := json.NewEncoder(os.Stdout).Encode(result); err != nil {
			t.Fatal(err)
		}
	}
	if err := reader.Err(); err != nil {
		t.Fatal(err)
	}
}

type collaborationActor struct {
	command *exec.Cmd
	input   *json.Encoder
	output  *json.Decoder
	stderr  *bytes.Buffer
	binary  string
	stop    func()
}

func startCollaborationActor(t *testing.T, binary, root, id string) *collaborationActor {
	t.Helper()
	command := exec.Command(os.Args[0], "-test.run=^TestE2ECollaborationPeerActor$")
	command.Env = append(os.Environ(), "WB_COLLAB_PEER_ACTOR=1")
	stdin, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	stderr := &bytes.Buffer{}
	command.Stderr = stderr
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	var stopOnce sync.Once
	stop := func() {
		stopOnce.Do(func() {
			_ = stdin.Close()
			_ = command.Process.Kill()
			if err := command.Wait(); err != nil && !strings.Contains(err.Error(), "killed") {
				t.Errorf("actor %s exited: %v: %s", id, err, stderr)
			}
		})
	}
	t.Cleanup(stop)
	if _, err := session.Register(filepath.Join(root, ".wb", session.DirName), session.Record{
		PID: command.Process.Pid, WBSessionID: id, Runtime: "codex", NativeHarnessID: id,
	}); err != nil {
		t.Fatal(err)
	}
	if exact, live, err := session.LookupExact(filepath.Join(root, ".wb", session.DirName), command.Process.Pid); err != nil || !live || exact.WBSessionID != id {
		t.Fatalf("actor %s registration = %+v, live=%t, err=%v", id, exact, live, err)
	}
	return &collaborationActor{command: command, input: json.NewEncoder(stdin), output: json.NewDecoder(stdout), stderr: stderr, binary: binary, stop: stop}
}

func (actor *collaborationActor) run(t *testing.T, args ...string) collaborationActorResult {
	t.Helper()
	return actor.withInput(t, "", args...)
}
func (actor *collaborationActor) withInput(t *testing.T, input string, args ...string) collaborationActorResult {
	t.Helper()
	request := collaborationActorRequest{Binary: actor.binary, Args: args, Input: input}
	if err := actor.input.Encode(request); err != nil {
		t.Fatalf("send actor request: %v: %s", err, actor.stderr)
	}
	var result collaborationActorResult
	if err := actor.output.Decode(&result); err != nil {
		t.Fatalf("read actor result: %v: %s", err, actor.stderr)
	}
	return result
}

func requireCollaborationActorSuccess(t *testing.T, phase string, result collaborationActorResult) string {
	t.Helper()
	if result.Error != "" {
		t.Fatalf("%s: %s: %s", phase, result.Error, result.Output)
	}
	return result.Output
}

func markFixtureAsLegacy(t *testing.T, worktree string) {
	t.Helper()
	path := filepath.Join(worktree, ".wb", "local", "manifest.yaml")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// Model the immutable manifest emitted by the pre-MessageBoard binary
	// in this disposable fixture.
	data = bytes.Replace(data, []byte("messageboard: true\n"), nil, 1)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func createIsolatedPilotFixture(t *testing.T) (string, string, string) {
	t.Helper()
	root := newPilotTestRoot(t)
	projects := filepath.Join(root, "projects")
	if err := os.MkdirAll(filepath.Join(projects, ".wb", "messageboard"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WB_MESSAGEBOARD_PILOT_ROOT", projects)
	return initGCFixtureAt(t, root)
}

func TestE2ECollaborationDistinctRegisteredProcessesExchangeAndTransfer(t *testing.T) {
	// initGCFixture uses t.Setenv and a real local Git remote; the two actor
	// processes below remain live until all CLI calls have completed.
	projects, home, worktree := initGCFixture(t)
	markFixtureAsLegacy(t, worktree)
	binary := buildWB(t)
	claimPaths, err := filepath.Glob(filepath.Join(home, "worklogs", "*", "runs", "*", "claims", "*.json"))
	if err != nil || len(claimPaths) == 0 {
		t.Fatalf("fixture claim paths = %v, %v", claimPaths, err)
	}
	claimsBefore := make(map[string][]byte, len(claimPaths))
	for _, path := range claimPaths {
		claimsBefore[path], err = os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
	}
	headBefore, err := exec.Command("git", "-C", worktree, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	owner := startCollaborationActor(t, binary, projects, "wbs-native-owner")
	peer := startCollaborationActor(t, binary, projects, "wbs-native-peer")
	if owner.command.Process.Pid == peer.command.Process.Pid {
		t.Fatal("native actors shared a PID")
	}
	service, err := newCollaborationService(&invocation{projectsRoot: projects})
	if err != nil {
		t.Fatal(err)
	}
	checkout, err := service.Ports.Resolve(context.Background(), worktree)
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := service.Ports.ObserveLegacy(checkout)
	if err != nil || legacy.ID == "" {
		t.Fatalf("legacy owner = %+v, %v", legacy, err)
	}
	if output := requireCollaborationActorSuccess(t, "owner take", owner.run(t, "worktree", "take-ownership", checkout.ID,
		"--expected-owner", legacy.ID, "--force", "--reason", "native handoff")); !strings.Contains(output, "owner wbs-native-owner") {
		t.Fatalf("owner take output = %q", output)
	}
	if output := requireCollaborationActorSuccess(t, "peer join", peer.run(t, "worktree", "join", worktree)); !strings.Contains(output, "owner wbs-native-owner") {
		t.Fatalf("peer join output = %q", output)
	}
	messageFile := filepath.Join(t.TempDir(), "peer-message")
	if err := os.WriteFile(messageFile, []byte("native peer message"), 0o600); err != nil {
		t.Fatal(err)
	}
	sent := requireCollaborationActorSuccess(t, "owner send", owner.run(t, "msg", "send", "--about-worktree", worktree,
		"--to-session", "wbs-native-peer", "--idempotency-key", "native-message-one", "--message-file", messageFile))
	fields := strings.Fields(sent)
	if len(fields) < 2 || fields[0] != "message" {
		t.Fatalf("send receipt = %q", sent)
	}
	messageID := fields[1]
	if output := requireCollaborationActorSuccess(t, "durable retry", owner.run(t, "msg", "send", "--about-worktree", worktree,
		"--to-session", "wbs-native-peer", "--idempotency-key", "native-message-one", "--message-file", messageFile)); !strings.Contains(output, "replay=true") || !strings.Contains(output, messageID) {
		t.Fatalf("retry = %q", output)
	}

	for _, args := range [][]string{
		{"worktree", "message", "inbox", worktree, "--non-interactive"},
		{"worktree", "message", "ack", worktree, messageID},
	} {
		result := peer.run(t, args...)
		if result.Error != "exit status 2" || !strings.Contains(result.Output, `unknown command "message" for "wb worktree"`) {
			t.Fatalf("removed command %v = %+v, want unknown command usage error", args, result)
		}
	}
	inbox := requireCollaborationActorSuccess(t, "peer inbox", peer.run(t, "msg", "inbox", "--worktree", worktree))
	if !strings.Contains(inbox, messageID) || !strings.Contains(inbox, "native peer message") {
		t.Fatalf("peer inbox omitted recorded message: %q", inbox)
	}
	if output := requireCollaborationActorSuccess(t, "peer ack", peer.run(t, "msg", "ack", "--worktree", worktree, messageID)); !strings.Contains(output, "consumed through") {
		t.Fatalf("ack = %q", output)
	}
	if output := requireCollaborationActorSuccess(t, "empty peer inbox", peer.run(t, "msg", "inbox", "--worktree", worktree)); output != "" {
		t.Fatalf("acknowledged message remained visible: %q", output)
	}
	if output := requireCollaborationActorSuccess(t, "owner transfer", owner.run(t, "worktree", "transfer-ownership", worktree,
		"--to-session", "wbs-native-peer")); !strings.Contains(output, "owner wbs-native-peer") {
		t.Fatalf("transfer = %q", output)
	}
	stale := owner.run(t, "worktree", "take-ownership", worktree, "--expected-owner", "wbs-native-owner", "--force", "--reason", "stale")
	if stale.Error == "" || !strings.Contains(stale.Output, "wbs-native-peer") {
		t.Fatalf("stale expected-owner CAS accepted or hid current owner: %+v", stale)
	}
	if output := requireCollaborationActorSuccess(t, "former owner leave", owner.run(t, "worktree", "leave", worktree)); !strings.Contains(output, "left") {
		t.Fatalf("leave = %q", output)
	}
	view, err := service.Inspect(context.Background(), worktree)
	if err != nil || view.Owner != "wbs-native-peer" || len(view.Joined) != 1 || view.Joined[0].SessionID != "wbs-native-peer" {
		t.Fatalf("final view = %+v, %v", view, err)
	}
	headAfter, err := exec.Command("git", "-C", worktree, "rev-parse", "HEAD").Output()
	if err != nil || !bytes.Equal(headBefore, headAfter) {
		t.Fatalf("coordination changed checkout HEAD: before=%q after=%q err=%v", headBefore, headAfter, err)
	}
	claimPathsAfter, err := filepath.Glob(filepath.Join(home, "worklogs", "*", "runs", "*", "claims", "*.json"))
	if err != nil || !slices.Equal(claimPaths, claimPathsAfter) {
		t.Fatalf("coordination changed immutable claim set: before=%v after=%v err=%v", claimPaths, claimPathsAfter, err)
	}
	for path, before := range claimsBefore {
		after, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(before, after) {
			t.Fatalf("coordination changed immutable claim %s: %v", path, err)
		}
	}
}

func TestE2EMessageBoardPilotBroadcastRespectsCheckoutMembership(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("pilot requires private POSIX state")
	}
	projects, home, worktree := createIsolatedPilotFixture(t)
	for _, path := range []string{projects, home} {
		if err := os.Chmod(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(home, "messageboard"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WB_MESSAGEBOARD_PILOT_ROOT", projects)
	t.Setenv(messageboardPilotKeyEnv, "invalid")
	invalid := runWB(t, "msg", "inbox", "--worktree", worktree)
	if invalid.exitCode == exitOK || !strings.Contains(invalid.stderr, messageboardPilotKeyEnv) {
		t.Fatalf("invalid isolated key: %+v", invalid)
	}
	t.Setenv(messageboardPilotKeyEnv, strings.Repeat("b4", 32))
	binary := buildWB(t)
	owner := startCollaborationActor(t, binary, projects, "wbs-pilot-owner")
	peer := startCollaborationActor(t, binary, projects, "wbs-pilot-peer")
	other := startCollaborationActor(t, binary, projects, "wbs-pilot-other")
	offline := startCollaborationActor(t, binary, projects, "wbs-pilot-offline")
	ctx := context.Background()
	service, err := newCollaborationService(&invocation{projectsRoot: projects})
	if err != nil {
		t.Fatal(err)
	}
	checkout, err := service.Ports.Resolve(ctx, worktree)
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := service.Ports.ObserveLegacy(checkout)
	if err != nil || legacy.ID == "" {
		t.Fatalf("legacy = %+v, %v", legacy, err)
	}
	requireCollaborationActorSuccess(t, "owner takes checkout", owner.run(t, "worktree", "take-ownership", checkout.ID,
		"--expected-owner", legacy.ID, "--force", "--reason", "isolated pilot fixture"))
	for _, actor := range []*collaborationActor{peer, other, offline} {
		requireCollaborationActorSuccess(t, "peer joins", actor.run(t, "worktree", "join", worktree))
	}
	offline.stop()
	sendArgs := []string{"msg", "send", "--board", "local", "--to-worktree", worktree, "--idempotency-key", "pilot-broadcast", "--format", "json", "pilot checks passed"}
	out := requireCollaborationActorSuccess(t, "atomic broadcast", owner.run(t, sendArgs...))
	var receipt struct {
		ID         string
		Replay     bool
		Recipients []string
	}
	if err := json.Unmarshal([]byte(out), &receipt); err != nil || receipt.ID == "" || receipt.Replay ||
		!slices.Equal(receipt.Recipients, []string{"wbs-pilot-offline", "wbs-pilot-other", "wbs-pilot-peer"}) {
		t.Fatalf("broadcast receipt = %q, err=%v", out, err)
	}
	for _, actor := range []*collaborationActor{peer, other} {
		out := requireCollaborationActorSuccess(t, "readable broadcast", actor.run(t, "msg", "inbox", "--worktree", worktree, "--format", "json"))
		if !strings.Contains(out, receipt.ID) || !strings.Contains(out, "pilot checks passed") {
			t.Fatalf("joined peer cannot see broadcast: %q", out)
		}
	}
	out = requireCollaborationActorSuccess(t, "owner sees history, no incoming delivery", owner.run(t, "msg", "inbox", "--worktree", worktree, "--format", "json"))
	if strings.Contains(out, receipt.ID) {
		t.Fatalf("owner received their own broadcast: %q", out)
	}
	out = requireCollaborationActorSuccess(t, "reply delivered", peer.run(t, "msg", "reply", receipt.ID, "--worktree", worktree, "review complete"))
	if !strings.Contains(out, "message ") {
		t.Fatalf("reply receipt = %q", out)
	}
	requireCollaborationActorSuccess(t, "read", peer.run(t, "msg", "read", receipt.ID, "--worktree", worktree))
	requireCollaborationActorSuccess(t, "ack", peer.run(t, "msg", "ack", receipt.ID, "--worktree", worktree))
	out = requireCollaborationActorSuccess(t, "search keeps authorized history", peer.run(t, "msg", "search", "checks passed", "--worktree", worktree))
	if !strings.Contains(out, receipt.ID) {
		t.Fatalf("search result = %q", out)
	}
	out = requireCollaborationActorSuccess(t, "thread shows reply", owner.run(t, "msg", "thread", receipt.ID, "--worktree", worktree))
	if !strings.Contains(out, "review complete") {
		t.Fatalf("thread result = %q", out)
	}
	requireCollaborationActorSuccess(t, "prune the dead session registration", owner.run(t, "session", "prune", "--projects-root", projects))
	if _, found := session.LookupByWBSessionID(filepath.Join(home, session.DirName), "wbs-pilot-offline"); found {
		t.Fatal("dead session registry entry was not pruned before removal")
	}
	if result := owner.run(t, "msg", "remove", "--worktree", worktree, "--session", "wbs-pilot-other"); result.Error == "" {
		t.Fatalf("pilot owner removed a live peer: %q", result.Output)
	}
	if result := peer.run(t, "msg", "remove", "--worktree", worktree, "--session", "wbs-pilot-offline"); result.Error == "" {
		t.Fatalf("non-owner removed a dead peer: %q", result.Output)
	}
	requireCollaborationActorSuccess(t, "owner removes exact dead peer", owner.run(t, "msg", "remove", "--worktree", worktree, "--session", "wbs-pilot-offline"))
	requireCollaborationActorSuccess(t, "peer leaves", peer.run(t, "worktree", "leave", worktree))
	requireCollaborationActorSuccess(t, "peer joins anew", peer.run(t, "worktree", "join", worktree))
	out = requireCollaborationActorSuccess(t, "rejoin hides earlier history", peer.run(t, "msg", "history", "--worktree", worktree))
	if strings.Contains(out, receipt.ID) || strings.Contains(out, "review complete") {
		t.Fatalf("rejoin exposed prior mail: %q", out)
	}
	if result := owner.run(t, "msg", "reply", receipt.ID, "must fail closed"); result.Error == "" {
		t.Fatalf("changed original audience accepted reply: %q", result.Output)
	}
	if result := peer.run(t, "msg", "wait", "--worktree", worktree, "--timeout", "20ms", "--format", "json"); result.Error == "" ||
		!strings.Contains(result.Output, `"status":"timeout"`) {
		t.Fatalf("wait did not return timeout: %+v", result)
	}
	if result := owner.run(t, "msg", "inbox", "--board", "team"); result.Error == "" || !strings.Contains(result.Output, "shared boards are unavailable") {
		t.Fatalf("shared board fallback: %+v", result)
	}
	requireCollaborationActorSuccess(t, "owner transfer", owner.run(t, "worktree", "transfer-ownership", worktree, "--to-session", "wbs-pilot-peer"))
	out = requireCollaborationActorSuccess(t, "pilot owner notice", peer.run(t, "msg", "inbox", "--worktree", worktree, "--format", "json"))
	if !strings.Contains(out, `"notices":[`) || !strings.Contains(out, `"current":"wbs-pilot-peer"`) {
		t.Fatalf("pilot inbox omitted independent owner notice: %q", out)
	}
	t.Setenv("WB_MESSAGEBOARD_PILOT_ROOT", "")
	if result := runWB(t, "msg", "inbox", "--projects-root", projects, "--worktree", worktree); result.exitCode == exitOK ||
		!strings.Contains(result.stderr, "WB_MESSAGEBOARD_PILOT_ROOT") {
		t.Fatalf("missing opt-in fell back to legacy authority: %+v", result)
	}
}

//nolint:paralleltest // Repository fixtures select the WB configuration through environment variables.
func TestE2EDefaultBoardCoexistsWithLegacyCheckouts(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("default MessageBoard requires native POSIX coordination")
	}
	projects, home, fresh := initGCFixture(t)
	t.Setenv("XDG_CACHE_HOME", projects)
	t.Setenv("HOME", filepath.Dir(projects))
	for _, task := range []string{"older", "uninitialized"} {
		result := runWB(t, "worktree", "create", task, "acme/app", "--projects-root", projects,
			"--model", "unknown", "--mode", "manual", "--initiator", "wb-test",
			"--original-prompt-file", writeOriginalPromptFixture(t, "legacy checkout fixture"))
		if result.exitCode != exitOK {
			t.Fatalf("create %s: %v", task, result)
		}
		markFixtureAsLegacy(t, filepath.Join(projects, "acme", "app", ".worktrees", task))
	}
	older := filepath.Join(projects, "acme", "app", ".worktrees", "older")
	uninitialized := filepath.Join(projects, "acme", "app", ".worktrees", "uninitialized")
	binary := buildWB(t)
	owner := startCollaborationActor(t, binary, projects, "wbs-default-owner")
	peer := startCollaborationActor(t, binary, projects, "wbs-default-peer")
	service, err := newCollaborationService(&invocation{projectsRoot: projects})
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{fresh, older} {
		checkout, err := service.Ports.Resolve(t.Context(), path)
		if err != nil {
			t.Fatal(err)
		}
		legacy, err := service.Ports.ObserveLegacy(checkout)
		if err != nil {
			t.Fatal(err)
		}
		requireCollaborationActorSuccess(t, "take", owner.run(t, "worktree", "take-ownership", path,
			"--expected-owner", legacy.ID, "--force", "--reason", "default board fixture"))
		requireCollaborationActorSuccess(t, "join", peer.run(t, "worktree", "join", path))
	}
	requireCollaborationActorSuccess(t, "broadcast", owner.run(t, "msg", "send", "--to-worktree", fresh, "new board delivery"))
	legacyReceipt := requireCollaborationActorSuccess(t, "legacy send", owner.run(t, "msg", "send", "--about-worktree", older,
		"--to-session", "wbs-default-peer", "legacy delivery"))
	legacyID := strings.Fields(legacyReceipt)[1]
	hook := func(id string) string {
		input := `{"hook_event_name":"PostToolUse","session_id":"` + id + `"}`
		return requireCollaborationActorSuccess(t, "inbox hook", peer.withInput(t, input, "hooks", "agent", "inbox"))
	}
	if out := hook("another-codex-thread"); out != "" {
		t.Fatalf("cross-thread reminder: %s", out)
	}
	if out := hook("wbs-default-peer"); !strings.Contains(out, "1 unread") || strings.Contains(out, "delivery") {
		t.Fatalf("expected count-only reminder: %q", out)
	}
	if out := hook("wbs-default-peer"); out != "" {
		t.Fatalf("duplicate reminder: %s", out)
	}
	boardInbox := requireCollaborationActorSuccess(t, "unscoped board inbox", peer.run(t, "msg", "inbox", "--unread"))
	if !strings.Contains(boardInbox, "new board delivery") || strings.Contains(boardInbox, "legacy delivery") {
		t.Fatalf("mixed inbox crossed authorities: %s", boardInbox)
	}
	empty := peer.run(t, "msg", "inbox", "--worktree", uninitialized)
	if empty.Error == "" || !strings.Contains(empty.Output, "not initialized") {
		t.Fatalf("uninitialized legacy inbox: %+v", empty)
	}
	key := filepath.Join(home, "messageboard", "cursor.key")
	if err := os.Remove(key); err != nil {
		t.Fatal(err)
	}
	lost := peer.run(t, "msg", "inbox", "--worktree", fresh)
	if lost.Error == "" {
		t.Fatalf("marked checkout without key downgraded: %+v", lost)
	}
	legacyInbox := requireCollaborationActorSuccess(t, "legacy inbox after unrelated key loss", peer.run(t, "msg", "inbox", "--worktree", older))
	if !strings.Contains(legacyInbox, legacyID) {
		t.Fatalf("legacy delivery was lost: %s", legacyInbox)
	}
	requireCollaborationActorSuccess(t, "legacy ack", peer.run(t, "msg", "ack", legacyID, "--worktree", older))
}
