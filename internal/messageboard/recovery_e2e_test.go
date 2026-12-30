//go:build e2e && !windows

package messageboard

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
)

func TestE2EMessageBoardChildProcess(t *testing.T) {
	t.Parallel()
	root := os.Getenv("WB_MESSAGEBOARD_TEST_ROOT")
	if root == "" {
		return
	}
	auth := &testAuthority{Roster{CheckoutID: "checkout", Incarnation: "inc", Revision: 1, Members: map[string]string{"alice": "j1", "bob": "j2"}}}
	board, err := Open(t.Context(), root, auth, make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = board.Close() }()
	mode := os.Getenv("WB_MESSAGEBOARD_TEST_MODE")
	switch mode {
	case "crash":
		err := board.db.RunReadwriteTransaction(t.Context(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			request := outgoing{key: "interrupted", kind: "peer", author: "alice", body: "interrupted send", roster: auth.roster,
				input:   requestFingerprint("bob", "peer", "interrupted send", "inc", false),
				members: []Member{{Actor: "alice", Join: "j1"}, {Actor: "bob", Join: "j2"}}}
			if _, err := request.commit(ctx, tx, time.Now().UTC()); err != nil {
				return err
			}
			os.Exit(23)
			return nil
		})
		t.Fatalf("interrupted transaction did not exit: %v", err)
	default:
		req := SendRequest{Session: "bob", Key: mode, Body: "another process"}
		if _, err := board.Send(t.Context(), "alice", req); err != nil {
			t.Fatal(err)
		}
	}
}

func subprocess(t *testing.T, board *Board, mode string) *exec.Cmd {
	t.Helper()
	root := filepath.Clean(filepath.Join(board.path, "..", "..", ".."))
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), binary, "-test.run=^TestE2EMessageBoardChildProcess$")
	cmd.Env = append(os.Environ(), "WB_MESSAGEBOARD_TEST_ROOT="+root, "WB_MESSAGEBOARD_TEST_MODE="+mode)
	return cmd
}

func TestE2EWaitObservesDurableWritesFromAnotherProcessAndSurvivesReopen(t *testing.T) {
	t.Parallel()
	board, auth := testBoard(t)
	before, err := board.List(t.Context(), "bob", ListRequest{Inbox: true, Worktree: "checkout", Unread: true})
	if err != nil || len(before.Messages) != 0 {
		t.Fatalf("inbox %+v: %v", before, err)
	}
	result := make(chan error, 1)
	go func() {
		out, err := board.Wait(t.Context(), "bob", ListRequest{Cursor: before.Cursor}, 10*time.Second)
		if err == nil && (len(out.Messages) != 1 || out.Messages[0].Body != "another process") {
			err = fmt.Errorf("cross-process wait returned %+v", out)
		}
		result <- err
	}()
	cmd := subprocess(t, board, "first-process")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("child: %v\n%s", err, output)
	}
	if err := <-result; err != nil {
		t.Fatal(err)
	}

	reopened, err := Open(t.Context(), filepath.Join(board.path, "..", "..", ".."), auth, make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	resumed, err := reopened.Wait(t.Context(), "bob", ListRequest{Cursor: before.Cursor}, time.Second)
	if err != nil || len(resumed.Messages) != 1 {
		t.Fatalf("reopened wait %+v: %v", resumed, err)
	}
	failed, err := reopened.Wait(t.Context(), "bob", ListRequest{Cursor: before.Cursor, UnreadSet: true}, time.Second)
	if !errors.Is(err, ErrResync) || len(failed.Messages) != 0 {
		t.Fatalf("changed unread %+v: %v", failed, err)
	}
}

func TestE2ESQLiteRecoversFromTerminationBeforeCommit(t *testing.T) {
	t.Parallel()
	board, _ := testBoard(t)
	cmd := subprocess(t, board, "crash")
	output, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 23 {
		t.Fatalf("child: %v\n%s", err, output)
	}
	for _, actor := range []string{"alice", "bob"} {
		p, err := board.List(t.Context(), actor, ListRequest{})
		if err != nil || len(p.Messages) != 0 {
			t.Fatalf("%s after rollback %+v: %v", actor, p, err)
		}
	}
	req := SendRequest{Session: "bob", Key: "interrupted", Body: "interrupted send"}
	got := sendTestMessage(t, board, req)
	if got.Replay || got.ID == "" {
		t.Fatalf("retry %+v", got)
	}
	again := sendTestMessage(t, board, req)
	if !again.Replay || again.ID != got.ID {
		t.Fatalf("committed replay %+v", again)
	}
}

func TestE2EConcurrentProcessesCommitOneReceiptForOneKey(t *testing.T) {
	t.Parallel()
	board, _ := testBoard(t)
	procs := []*exec.Cmd{subprocess(t, board, "same-key"), subprocess(t, board, "same-key")}
	for i, cmd := range procs {
		var output bytes.Buffer
		cmd.Stdout, cmd.Stderr = &output, &output
		if err := cmd.Start(); err != nil {
			for _, started := range procs[:i] {
				_ = started.Process.Kill()
				_ = started.Wait()
			}
			t.Fatal(err)
		}
	}
	for _, cmd := range procs {
		if err := cmd.Wait(); err != nil {
			t.Errorf("process: %v\n%s", err, cmd.Stdout)
		}
	}
	p, err := board.List(t.Context(), "bob", ListRequest{Inbox: true})
	if err != nil || len(p.Messages) != 1 {
		t.Fatalf("concurrent delivery %+v: %v", p, err)
	}
}
