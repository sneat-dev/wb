package orchestrate

import (
	"context"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/runner"
)

// The reader fails closed on any record that is not exactly its framing:
// output cut before a record's NUL, a header that is not one commit ID and
// its parents separated by single spaces, or a record without its subject
// line.
func TestCommitLogRefusesAnyRecordOutsideItsFraming(t *testing.T) {
	t.Parallel()
	sha, parent := strings.Repeat("a", 40), strings.Repeat("b", 40)
	for _, output := range []string{
		sha + " " + parent + "\nsubject\nmessage",
		sha + "  " + parent + "\nsubject\nmessage\x00",
		sha + "\t" + parent + "\nsubject\nmessage\x00",
		sha + "\nsubject\nmessage\x00",
		sha + " " + parent + "\nsubject only\x00",
		sha + " " + parent + "\x00",
		sha + " " + parent + " \nsubject\nmessage\x00",
		strings.ToUpper(sha) + " \nsubject\nmessage\x00",
		sha + " \nsubject\nmessage\x00\x00",
		// Astra R2: one header, one object format.
		sha + " " + strings.Repeat("c", 64) + "\nsubject\nmessage\x00",
		strings.Repeat("c", 64) + " " + parent + "\nsubject\nmessage\x00",
		sha + " " + parent + " " + strings.Repeat("c", 64) + "\nsubject\nmessage\x00",
	} {
		git := batchGit{run: unansweredGit{Runner: runner.New(), match: "log -z", result: runner.Result{Stdout: output}}, dir: t.TempDir()}
		if entries, err := commitLog(context.Background(), git, "HEAD"); err == nil {
			t.Errorf("%q: entries %+v, want an error", output, entries)
		}
	}
}

// A root commit, a SHA-256 commit and a message with no subject frame
// exactly.
func TestCommitLogReadsRootSHA256AndEmptyMessages(t *testing.T) {
	t.Parallel()
	sha1, sha256 := strings.Repeat("a", 40), strings.Repeat("c", 64)
	output := sha1 + " \n\n\x00" + sha256 + " " + sha256 + "\ntitle joined\ntitle\njoined\n\nbody\n\x00"
	git := batchGit{run: unansweredGit{Runner: runner.New(), match: "log -z", result: runner.Result{Stdout: output}}, dir: t.TempDir()}
	entries, err := commitLog(context.Background(), git, "HEAD")
	if err != nil || len(entries) != 2 {
		t.Fatalf("entries %+v err %v", entries, err)
	}
	if root := entries[0]; root.sha != sha1 || root.parents != nil || root.subject != "" || root.message != "" {
		t.Fatalf("root %+v", root)
	}
	if child := entries[1]; child.sha != sha256 || len(child.parents) != 1 || child.subject != "title joined" || child.message != "title\njoined\n\nbody\n" {
		t.Fatalf("child %+v", child)
	}
}

// commitMessage reads exactly one commit: a failed read, and an answer that
// names no commit, are errors.
func TestCommitMessageReadsExactlyOneCommit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, run := range map[string]runner.Runner{
		"failed": failOn("log -z", 0),
		"empty":  unansweredGit{Runner: runner.New(), match: "log -z", result: runner.Result{}},
	} {
		if entry, err := commitMessage(ctx, batchGit{run: run, dir: t.TempDir()}, "HEAD"); err == nil {
			t.Errorf("%s: entry %+v, want an error", name, entry)
		}
	}
	repo := newLaneGateRepo(t)
	entry, err := commitMessage(ctx, batchGit{run: runner.New(), dir: repo.work}, repo.base)
	if err != nil || entry.sha != repo.base || entry.subject != "base" || entry.message != "base\n" {
		t.Fatalf("entry %+v err %v", entry, err)
	}
}

// Every read goes through the one hardened invocation.
func TestCommitLogCommandPinsEveryConfigurableBehaviour(t *testing.T) {
	t.Parallel()
	command := strings.Join(commitLogCommand, " ")
	for _, option := range []string{"--literal-pathspecs", "-z", "--encoding=UTF-8", "--no-show-signature", "--basic-regexp", "--format=%H %P%n%s%n%B"} {
		if !strings.Contains(command, option) {
			t.Errorf("%q lacks %s", command, option)
		}
	}
}
