package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/cli/cmdsession"
	"github.com/sneat-dev/wb/internal/cli/shared"
	"github.com/sneat-dev/wb/internal/sessionrun"
	"io"

	"github.com/sneat-dev/wb/internal/session"
	"github.com/sneat-dev/wb/internal/wbhome"
	"github.com/sneat-dev/wb/internal/worktrees"
)

// withSessionWorktreeLister installs a fixture in place of the real
// worktrees.List call for the duration of one test, restoring the original
// afterwards so later tests still exercise the real seam.

// registerTestSession writes a real session record through the session
// package's own API, so fixtures exercise the same StartedAt stamping
// production sessions get.
func registerTestSession(t *testing.T, dir string, pid int) session.Record {
	t.Helper()
	record, err := session.Register(dir, session.Record{PID: pid, Runtime: "test"})
	if err != nil {
		t.Fatalf("session.Register: %v", err)
	}
	return record
}

func lastFields(row string, n int) []string {
	fields := strings.Fields(row)
	if len(fields) < n {
		return fields
	}
	return fields[len(fields)-n:]
}

func TestSessionListRendersDerivedColumns(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	record := registerTestSession(t, dir, os.Getpid())
	results := []worktrees.ListResult{
		{
			Task: "task-7", Branch: "agent/task-7", WorktreeDir: "/wt/task-7/acme/x",
			Owners: []worktrees.OwnerView{
				{OwnerRegistration: worktrees.OwnerRegistration{
					PID: record.PID, Effort: "wb-claims-e2e", At: time.Now().Add(time.Minute),
				}},
			},
		},
	}
	lister := func(context.Context, worktrees.ListOptions) ([]worktrees.ListResult, error) {
		return results, nil
	}

	var out, errOut bytes.Buffer
	if err := runListCase(t, lister, dir, "unused", false, false, &out, &errOut); err != nil {
		t.Fatalf("runSessionList: %v", err)
	}
	if errOut.Len() != 0 {
		t.Fatalf("stderr = %q, want empty", errOut.String())
	}

	lines := strings.Split(strings.TrimRight(out.String(), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("output lines = %d, want header+row: %q", len(lines), out.String())
	}
	header := lines[0]
	position := func(word string) int {
		index := strings.Index(header, word)
		if index < 0 {
			t.Fatalf("header %q missing %q", header, word)
		}
		return index
	}
	effortsAt, worktreesAt, branchesAt, stateAt := position("EFFORTS"), position("WORKTREES"), position("BRANCHES"), position("STATE")
	if effortsAt >= worktreesAt || worktreesAt >= branchesAt || branchesAt >= stateAt {
		t.Fatalf("header columns out of order: %q", header)
	}

	row := lines[1]
	for _, want := range []string{"wb-claims-e2e", "agent/task-7", "live"} {
		if !strings.Contains(row, want) {
			t.Errorf("row %q missing %q", row, want)
		}
	}
	// EFFORTS, WORKTREES, BRANCHES, STATE, WAITING.
	columns := lastFields(row, 5)
	if columns[1] != "1" {
		t.Errorf("WORKTREES column = %q, want 1: row=%q", columns[1], row)
	}
	if columns[4] != "-" {
		t.Errorf("WAITING column = %q, want '-' with no outstanding wait: row=%q", columns[4], row)
	}
}

func TestSessionListJSONCarriesFullLists(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	registerTestSession(t, dir, os.Getpid())
	lister := func(context.Context, worktrees.ListOptions) ([]worktrees.ListResult, error) {
		return nil, nil
	}

	var out, errOut bytes.Buffer
	if err := runListCase(t, lister, dir, "unused", false, true, &out, &errOut); err != nil {
		t.Fatalf("runSessionList: %v", err)
	}
	if errOut.Len() != 0 {
		t.Fatalf("stderr = %q, want empty", errOut.String())
	}

	var rows []sessionrun.Row
	if err := json.Unmarshal(out.Bytes(), &rows); err != nil {
		t.Fatalf("decode json: %v\n%s", err, out.String())
	}
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1", len(rows))
	}
	if rows[0].Efforts == nil || rows[0].Worktrees == nil || rows[0].Branches == nil {
		t.Fatalf("row lists must be non-nil arrays: %+v", rows[0])
	}
	if !strings.Contains(out.String(), `"efforts":[]`) && !strings.Contains(out.String(), `"efforts": []`) {
		t.Fatalf("json must render an empty array, not null: %s", out.String())
	}
}

func TestSessionListJSONExposesParkedSessionIDForResume(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	record := registerTestSession(t, dir, os.Getpid())
	if _, err := session.MarkParked(dir, record.PID, "park-discoverable"); err != nil {
		t.Fatal(err)
	}
	lister := func(context.Context, worktrees.ListOptions) ([]worktrees.ListResult, error) {
		return nil, nil
	}

	var out, errOut bytes.Buffer
	if err := runListCase(t, lister, dir, "unused", false, true, &out, &errOut); err != nil {
		t.Fatal(err)
	}
	var rows []sessionrun.Row
	if err := json.Unmarshal(out.Bytes(), &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].State != session.StateParked || rows[0].ParkedSessionID != "park-discoverable" {
		t.Fatalf("rows = %#v, want one parked row with its resumable ID", rows)
	}
}

func TestSessionListDegradesWhenWorktreesScanFails(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	registerTestSession(t, dir, os.Getpid())
	scanErr := errors.New("boom: unreadable worktrees root")
	lister := func(context.Context, worktrees.ListOptions) ([]worktrees.ListResult, error) {
		return nil, scanErr
	}

	var out, errOut bytes.Buffer
	if err := runListCase(t, lister, dir, "unused", false, false, &out, &errOut); err != nil {
		t.Fatalf("runSessionList returned error, want nil: %v", err)
	}
	if !strings.Contains(errOut.String(), "derive worktree attribution:") {
		t.Fatalf("stderr = %q, want the derivation warning", errOut.String())
	}
	if !strings.Contains(errOut.String(), scanErr.Error()) {
		t.Fatalf("stderr = %q, want the underlying error", errOut.String())
	}

	lines := strings.Split(strings.TrimRight(out.String(), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("output lines = %d, want header+row: %q", len(lines), out.String())
	}
	columns := lastFields(lines[1], 5)
	if columns[0] != "-" || columns[1] != "-" || columns[2] != "-" {
		t.Fatalf("EFFORTS/WORKTREES/BRANCHES = %v, want all '-': row=%q", columns[:3], lines[1])
	}
	if columns[3] != "live" {
		t.Fatalf("STATE = %q, want live: row=%q", columns[3], lines[1])
	}
}

func TestSessionListShowsWhatAPartialScanFound(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	registerTestSession(t, dir, os.Getpid())
	lister := func(context.Context, worktrees.ListOptions) ([]worktrees.ListResult, error) {
		return []worktrees.ListResult{{
			Branch: "agent/task-7", WorktreeDir: "/wt/task-7/acme/x",
			Owners: []worktrees.OwnerView{{OwnerRegistration: worktrees.OwnerRegistration{
				PID: os.Getpid(), Effort: "effort-7", At: time.Now().Add(time.Minute),
			}}},
		}}, errors.New("1 clones or checkouts cannot be read")
	}

	var out, errOut bytes.Buffer
	if err := runListCase(t, lister, dir, "unused", false, false, &out, &errOut); err != nil {
		t.Fatalf("runSessionList: %v", err)
	}
	if !strings.Contains(out.String(), "effort-7") || !strings.Contains(out.String(), "agent/task-7") {
		t.Fatalf("stdout = %q, want the owner that was found", out.String())
	}
	if got := strings.Count(errOut.String(), "derive worktree attribution:"); got != 1 {
		t.Fatalf("stderr = %q, want one warning", errOut.String())
	}
}

func TestSessionListNoSessionsSkipsScan(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	lister := func(context.Context, worktrees.ListOptions) ([]worktrees.ListResult, error) {
		panic("worktrees.List must not be called when no sessions have registered")
	}

	var out, errOut bytes.Buffer
	if err := runListCase(t, lister, dir, "unused", false, false, &out, &errOut); err != nil {
		t.Fatalf("runSessionList: %v", err)
	}
	if !strings.Contains(out.String(), "no session has registered") {
		t.Fatalf("stdout = %q, want the no-sessions message", out.String())
	}
	if errOut.Len() != 0 {
		t.Fatalf("stderr = %q, want empty", errOut.String())
	}
}

// TestSessionListWithRealWorktreesLister exercises the production worktree
// reader (not the fixture indirection) against an empty temp WB_HOME, so the
// production wiring itself — not just the join logic — is proven to degrade
// cleanly when there is simply nothing to find.
func TestSessionListWithRealWorktreesLister(t *testing.T) {
	t.Parallel()
	projectsRoot := t.TempDir()
	lister := sessionrun.DefaultListDependencies().Worktrees
	dir := t.TempDir()
	registerTestSession(t, dir, os.Getpid())

	var out, errOut bytes.Buffer
	if err := runListCase(t, lister, dir, projectsRoot, false, false, &out, &errOut); err != nil {
		t.Fatalf("runSessionList: %v", err)
	}
	if errOut.Len() != 0 {
		t.Fatalf("stderr = %q, want empty", errOut.String())
	}
	lines := strings.Split(strings.TrimRight(out.String(), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("output lines = %d, want header+row: %q", len(lines), out.String())
	}
	columns := lastFields(lines[1], 5)
	if columns[0] != "-" || columns[1] != "-" || columns[2] != "-" {
		t.Fatalf("EFFORTS/WORKTREES/BRANCHES = %v, want all '-' on an empty home: row=%q", columns[:3], lines[1])
	}
}

func TestSessionListJSONWithZeroSessionsEmitsEmptyArray(t *testing.T) {
	t.Parallel()
	lister := func(context.Context, worktrees.ListOptions) ([]worktrees.ListResult, error) {
		panic("worktrees.List must not be called when no sessions have registered")
	}
	var out, errOut bytes.Buffer
	if err := runListCase(t, lister, t.TempDir(), t.TempDir(), false, true, &out, &errOut); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(out.String()); got != "[]" {
		t.Fatalf("stdout = %q, want []", got)
	}
	if !strings.Contains(errOut.String(), "no session has registered") {
		t.Fatalf("stderr = %q, want guidance", errOut.String())
	}
}

// Every other test in this file calls runSessionList directly, bypassing the
// cobra wiring; this proves wb session list itself reaches it with
// inv.projectsRoot threaded through.
func TestSessionListCLIWiresProjectsRootIntoRunSessionList(t *testing.T) {
	t.Parallel()
	var receivedRoot string
	var received bool
	lister := func(_ context.Context, options worktrees.ListOptions) ([]worktrees.ListResult, error) {
		received = true
		receivedRoot = options.ProjectsRoot
		return nil, nil
	}
	root := t.TempDir()
	// runSessionList only reaches the worktree lister once at least one
	// session has registered (an empty session list short-circuits before
	// it), so a session must be registered here for the lister - and
	// therefore the wired ProjectsRoot - to be reachable at all.
	home, err := wbhome.Root(root)
	if err != nil {
		t.Fatal(err)
	}
	registerTestSession(t, filepath.Join(home, session.DirName), os.Getpid())

	var out, errOut bytes.Buffer
	err = runListCase(t, lister, filepath.Join(home, session.DirName), root, false, true, &out, &errOut)
	stdout := out.String()
	if err != nil {
		t.Fatalf("wb session list: %v", err)
	}
	if strings.TrimSpace(stdout) == "[]" || strings.TrimSpace(stdout) == "" {
		t.Fatalf("wb session list json = %q, want the registered session's row", stdout)
	}
	// The output above does not by itself prove root reached the lister
	// (mutation M19, sneat-dev/wb#760 review B5): the fake lister ignores
	// its argument entirely, so only inspecting what it actually received
	// proves the wiring.
	if !received {
		t.Fatal("wb session list never called the injected worktree lister")
	}
	if receivedRoot != root {
		t.Fatalf("worktree lister received ProjectsRoot = %q, want %q", receivedRoot, root)
	}
}

// runListCase composes the real family and service with a case-owned attribution effect.
func runListCase(t *testing.T, lister func(context.Context, worktrees.ListOptions) ([]worktrees.ListResult, error), dir, root string, live, json bool, out, errOut io.Writer) error {
	t.Helper()
	deps := sessionrun.DefaultListDependencies()
	deps.Directory = func(string) (string, error) { return dir, nil }
	deps.Worktrees = lister
	// Explicit private home replaces ambient WB state; real wait registry stays authoritative.
	home := t.TempDir()
	deps.Home = func(string) (string, error) { return home, nil }
	command := cmdsession.NewList(shared.Runtime{Flags: func() shared.Flags { return shared.Flags{ProjectsRoot: root} }}, cmdsession.Dependencies{List: sessionrun.NewList(deps).List})
	args := []string{}
	if live {
		args = append(args, "--live")
	}
	if json {
		args = append(args, "--format", "json")
	}
	command.SetArgs(args)
	command.SetOut(out)
	command.SetErr(errOut)
	return command.Execute()
}
