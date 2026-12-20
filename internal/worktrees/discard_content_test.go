package worktrees

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// contentPorts answers hash-object with an identity derived from each file's
// bytes, so a rewrite changes the digest, and the staged diff with staged.
func contentPorts(worktree, staged string, failures ...string) discardPorts {
	return discardPorts{
		readlink: os.Readlink,
		git: func(_ context.Context, _ string, _ []string, args ...string) (string, error) {
			joined := strings.Join(args, " ")
			for _, failure := range failures {
				if strings.Contains(joined, failure) {
					return "", errors.New("injected " + failure)
				}
			}
			if args[0] == "diff" {
				return staged, nil
			}
			var hashes []string
			for _, path := range args[3:] {
				content, err := os.ReadFile(filepath.Join(worktree, path))
				if err != nil {
					return "", err
				}
				hashes = append(hashes, "h"+strings.Join(strings.Fields(string(content)), "_"))
			}
			return strings.Join(hashes, "\n"), nil
		},
	}
}

func TestDiscardContentDigestBindsEveryPathAndItsContent(t *testing.T) {
	t.Parallel()
	worktree := t.TempDir()
	writeDiscardFile(t, filepath.Join(worktree, "shown.txt"), "shown")
	for _, directory := range []string{"build/deep", ".wb/local"} {
		if err := os.MkdirAll(filepath.Join(worktree, directory), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeDiscardFile(t, filepath.Join(worktree, "build", "deep", "out.bin"), "out")
	writeDiscardFile(t, filepath.Join(worktree, ".wb", "local", "state"), "wb")
	if err := os.Symlink("shown.txt", filepath.Join(worktree, "build", "link")); err != nil {
		t.Fatal(err)
	}
	entries := []discardStatusEntry{{"??", "shown.txt"}, {"!!", "build/"}, {"!!", ".wb/"}, {" D", "gone.txt"}}
	digest := func(staged string) string {
		t.Helper()
		got, err := discardContentDigest(context.Background(), contentPorts(worktree, staged), worktree, entries)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	base := digest("")
	if again := digest(""); again != base {
		t.Fatal("the digest is not stable")
	}
	// WB's own metadata inside a walked directory does not move the digest.
	writeDiscardFile(t, filepath.Join(worktree, ".wb", "local", "state"), "rewritten-by-WB")
	if digest("") != base {
		t.Fatal("WB's own metadata moved the digest")
	}
	for name, change := range map[string]func(){
		"rewrite": func() { writeDiscardFile(t, filepath.Join(worktree, "shown.txt"), "rewritten") },
		"walked":  func() { writeDiscardFile(t, filepath.Join(worktree, "build", "deep", "new.bin"), "new") },
		"link": func() {
			_ = os.Remove(filepath.Join(worktree, "build", "link"))
			_ = os.Symlink("elsewhere", filepath.Join(worktree, "build", "link"))
		},
	} {
		change()
		if next := digest(""); next == base {
			t.Errorf("%s left the digest unchanged", name)
		} else {
			base = next
		}
	}
	if digest(":100644 100644 a b M\x00shown.txt\x00") == base {
		t.Error("a staged blob left the digest unchanged")
	}
}

func TestDiscardContentDigestFailsOnEveryUnreadableInput(t *testing.T) {
	t.Parallel()
	worktree := t.TempDir()
	writeDiscardFile(t, filepath.Join(worktree, "a.txt"), "a")
	if err := os.Symlink("a.txt", filepath.Join(worktree, "link")); err != nil {
		t.Fatal(err)
	}
	file := []discardStatusEntry{{"??", "a.txt"}}
	for name, test := range map[string]struct {
		ports   discardPorts
		entries []discardStatusEntry
		want    string
	}{
		"hash":    {contentPorts(worktree, "", "hash-object"), file, "hash the dirty files"},
		"staged":  {contentPorts(worktree, "", "diff --cached"), file, "read the staged changes"},
		"inspect": {contentPorts(worktree, ""), []discardStatusEntry{{"??", "a.txt/child"}}, "inspect a.txt/child"},
		"readlink": {func() discardPorts {
			ports := contentPorts(worktree, "")
			ports.readlink = func(string) (string, error) { return "", errors.New("no link") }
			return ports
		}(), []discardStatusEntry{{"??", "link"}}, "read the link link"},
		"count": {func() discardPorts {
			ports := contentPorts(worktree, "")
			ports.git = func(context.Context, string, []string, ...string) (string, error) { return "", nil }
			return ports
		}(), file, "returned 0 identities"},
	} {
		if _, err := discardContentDigest(context.Background(), test.ports, worktree, test.entries); err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: %v, want %q", name, err, test.want)
		}
	}
	if os.Geteuid() == 0 || filepath.Separator == '\\' {
		return // directory permissions are not enforced here
	}
	locked := filepath.Join(worktree, "locked")
	if err := os.MkdirAll(filepath.Join(locked, "inner"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(locked, "inner"), 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(locked, "inner"), 0o700) })
	if _, err := discardContentDigest(context.Background(), contentPorts(worktree, ""), worktree, []discardStatusEntry{{"!!", "locked/"}}); err == nil || !strings.Contains(err.Error(), "walk locked") {
		t.Fatalf("walk of an unsearchable directory = %v", err)
	}
}

func TestDiscardContentDigestHashesInChunks(t *testing.T) {
	t.Parallel()
	worktree := t.TempDir()
	var entries []discardStatusEntry
	for index := 0; index < discardHashChunk+1; index++ {
		name := fmt.Sprintf("f%03d.txt", index)
		writeDiscardFile(t, filepath.Join(worktree, name), name)
		entries = append(entries, discardStatusEntry{"??", name})
	}
	calls := 0
	ports := contentPorts(worktree, "")
	inner := ports.git
	ports.git = func(ctx context.Context, dir string, environment []string, args ...string) (string, error) {
		if args[0] == "hash-object" {
			calls++
		}
		return inner(ctx, dir, environment, args...)
	}
	if _, err := discardContentDigest(context.Background(), ports, worktree, entries); err != nil || calls != 2 {
		t.Fatalf("digest of %d files = %v after %d hash calls", len(entries), err, calls)
	}
}

func TestDiscardNestedRefusalFindsAnotherCheckoutOrRepository(t *testing.T) {
	t.Parallel()
	worktree := t.TempDir()
	writeDiscardFile(t, filepath.Join(worktree, ".git"), "gitdir: /elsewhere")
	if got, err := discardNestedRefusal(worktree, []discardCheckout{{path: worktree}, {path: worktree + "-sibling"}}); err != nil || got != "" {
		t.Fatalf("a linked checkout alone = %q, %v", got, err)
	}
	if got, _ := discardNestedRefusal(worktree, []discardCheckout{{path: filepath.Join(worktree, "inner")}}); !strings.Contains(got, "another checkout") {
		t.Fatalf("a registered checkout inside = %q", got)
	}
	primary := t.TempDir()
	if err := os.MkdirAll(filepath.Join(primary, ".git", "objects"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got, err := discardNestedRefusal(primary, nil); err != nil || got != "" {
		t.Fatalf("the checkout's own .git directory = %q, %v", got, err)
	}
	if err := os.MkdirAll(filepath.Join(primary, "vendor", "lib", ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got, _ := discardNestedRefusal(primary, nil); !strings.Contains(got, filepath.Join(primary, "vendor", "lib")) {
		t.Fatalf("a nested repository = %q", got)
	}
	if _, err := discardNestedRefusal(filepath.Join(primary, "missing"), nil); err == nil {
		t.Fatal("searched a missing checkout")
	}
}

func TestDiscardTagStemDropsOnlyTheDate(t *testing.T) {
	t.Parallel()
	for ref, want := range map[string]string{
		"refs/tags/retired/20261220-lane-111111111111": "lane-111111111111",
		"refs/tags/retired/lane-111111111111":          "lane-111111111111",
		"refs/tags/retired/2026122x-lane":              "2026122x-lane",
		"":                                             "",
	} {
		if got := discardTagStem(ref); got != want {
			t.Errorf("discardTagStem(%q) = %q, want %q", ref, got, want)
		}
	}
}

// A plan made with --keep-tag before midnight UTC applies after it, and
// pushes the tag under the apply day.
func TestDiscardKeepTagPlanSurvivesMidnight(t *testing.T) {
	t.Parallel()
	run := newFakeDiscard(t)
	evening := time.Date(2026, 12, 20, 23, 59, 0, 0, time.UTC)
	dry, err := discardWithPorts(context.Background(), DiscardOptions{Task: "lane", KeepTag: true, Now: func() time.Time { return evening }}, run.ports)
	if err != nil {
		t.Fatal(err)
	}
	morning := evening.Add(2 * time.Minute)
	outcome, err := discardWithPorts(context.Background(), DiscardOptions{Task: "lane", Apply: true, Plan: dry.Plan, KeepTag: true, Now: func() time.Time { return morning }}, run.ports)
	if err != nil || !outcome.Completed || !strings.Contains(outcome.Repositories[0].TagRef, "/20261221-lane-") {
		t.Fatalf("apply after midnight = %+v, %v", outcome, err)
	}
}

func TestDiscardRewriteRefusalMatchesOnlyARulePrefixingTheURL(t *testing.T) {
	t.Parallel()
	config := "core.bare\nfalse\x00remote.origin.url\nhttps://github.com/acme/app.git\x00url.git@gitlab.com:.insteadof\nhttps://gitlab.com/\x00"
	if got := discardRewriteRefusal(config, "https://github.com/acme/app.git"); got != "" {
		t.Fatalf("an unrelated rule refused: %s", got)
	}
	if got := discardRewriteRefusal(config+"url.ssh://m/.PushInsteadOf\nhttps://github.com/acme\x00", "https://github.com/acme/app.git"); !strings.Contains(got, "url.ssh://m/.PushInsteadOf") {
		t.Fatalf("a matching pushInsteadOf rule = %q", got)
	}
}

func TestDiscardJournalRetryKeepsCompletedStepsAndSealedMembers(t *testing.T) {
	t.Parallel()
	recorded := &discardJournalMember{Repository: "acme/app", Worktree: "/w", RemoteDeleted: true, CheckoutRemoved: true, BranchDeleted: true}
	outcome := &DiscardOutcome{Repositories: []DiscardEvidence{{Repository: "acme/app", Worktree: "/w", Branch: "lane", RemoteSHA: "r", recorded: recorded}}}
	sealed := discardJournalMember{Repository: "acme/lib", Worktree: "/v", Sealed: true}
	prior := &discardJournal{Members: []discardJournalMember{*recorded, sealed}}
	journal := newDiscardJournal(DiscardOptions{Task: "lane"}, outcome, prior, time.Now())
	if len(journal.Members) != 2 || !journal.Members[0].RemoteDeleted || !journal.Members[0].CheckoutRemoved || !journal.Members[0].BranchDeleted || journal.Members[1] != sealed {
		t.Fatalf("retry journal = %+v", journal.Members)
	}
	finished := &discardJournal{Members: []discardJournalMember{sealed}}
	if journal := newDiscardJournal(DiscardOptions{Task: "lane"}, &DiscardOutcome{}, finished, time.Now()); len(journal.Members) != 0 {
		t.Fatalf("a finished run's members were carried into a new run: %+v", journal.Members)
	}
}

func TestDiscardLockReclaimsOnlyAProvenDeadOwner(t *testing.T) {
	t.Parallel()
	for name, content := range map[string]string{
		"malformed": "garbage\n",
		"live":      "operation=lane\npid=" + strconv.Itoa(os.Getpid()) + "\n",
	} {
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, "lane"), 0o700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(root, "lane", ".lock")
		writeDiscardFile(t, path, content)
		if _, err := acquireDiscardLock(root, "lane"); err == nil || !strings.Contains(err.Error(), "not proven dead") {
			t.Errorf("%s lock: %v", name, err)
		}
		if got, err := os.ReadFile(path); err != nil || string(got) != content {
			t.Errorf("%s lock changed to %q, %v", name, got, err)
		}
	}
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "lane"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeDiscardFile(t, filepath.Join(root, "lane", ".lock"), "operation=lane\npid=1\n")
	lock, err := acquireDiscardLockProving(root, "lane", func(*os.File, string) (int, error) { return 1, nil })
	if err != nil {
		t.Fatalf("a proven-dead owner's lock = %v", err)
	}
	lock.release()
}

// A unit separator or newline inside a path cannot detach the path from its
// hash: rewriting such a file changes the digest.
func TestDiscardContentDigestBindsPathsWithSeparatorBytes(t *testing.T) {
	t.Parallel()
	if filepath.Separator == '\\' {
		t.Skip("Windows file names cannot hold these bytes")
	}
	for _, name := range []string{"notes\x1fprivate.txt", "notes\nprivate.txt"} {
		worktree := t.TempDir()
		writeDiscardFile(t, filepath.Join(worktree, name), "before")
		entries := []discardStatusEntry{{"??", name}}
		before, err := discardContentDigest(context.Background(), contentPorts(worktree, ""), worktree, entries)
		if err != nil {
			t.Fatal(err)
		}
		writeDiscardFile(t, filepath.Join(worktree, name), "after")
		after, err := discardContentDigest(context.Background(), contentPorts(worktree, ""), worktree, entries)
		if err != nil || after == before {
			t.Errorf("%q: rewriting the file left the digest %s unchanged (%v)", name, before, err)
		}
	}
}

func TestDiscardEncodeContentKeepsFieldsApart(t *testing.T) {
	t.Parallel()
	joined := discardEncodeContent([]discardContentRecord{{"??", "notes\x1fblob:", "blob", "h1"}}, "")
	split := discardEncodeContent([]discardContentRecord{{"??", "notes", "blob", "\x1fblob:h1"}}, "")
	if joined == split {
		t.Fatal("a separator byte in a path moved a field boundary")
	}
	if discardEncodeContent([]discardContentRecord{{"??", "b", "blob", "1"}, {"??", "a", "blob", "2"}}, "") !=
		discardEncodeContent([]discardContentRecord{{"??", "a", "blob", "2"}, {"??", "b", "blob", "1"}}, "") {
		t.Fatal("the encoding depends on record order")
	}
}

func TestDiscardNestedRefusalFindsBareAndCaseVariantRepositories(t *testing.T) {
	t.Parallel()
	bare := t.TempDir()
	for _, directory := range []string{"scratch/backup.git/objects", "scratch/backup.git/refs", "notes/objects", "notes/refs", "half"} {
		if err := os.MkdirAll(filepath.Join(bare, directory), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(bare, "notes", "HEAD"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeDiscardFile(t, filepath.Join(bare, "half", "HEAD"), "ref: refs/heads/main\n")
	if got, err := discardNestedRefusal(bare, nil); err != nil || got != "" {
		t.Fatalf("near misses (HEAD directory, HEAD without objects) = %q, %v", got, err)
	}
	writeDiscardFile(t, filepath.Join(bare, "scratch", "backup.git", "HEAD"), "ref: refs/heads/main\n")
	if got, _ := discardNestedRefusal(bare, nil); !strings.Contains(got, filepath.Join(bare, "scratch", "backup.git")) {
		t.Fatalf("a bare repository = %q", got)
	}
	linked := t.TempDir()
	for _, directory := range []string{"keep.git/objects", "keep.git/refs/heads"} {
		if err := os.MkdirAll(filepath.Join(linked, directory), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("refs/heads/main", filepath.Join(linked, "keep.git", "HEAD")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if got, _ := discardNestedRefusal(linked, nil); !strings.Contains(got, filepath.Join(linked, "keep.git")) {
		t.Fatalf("a bare repository with a symlink HEAD = %q", got)
	}
	upper := t.TempDir()
	if err := os.MkdirAll(filepath.Join(upper, "vendor", ".GIT"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got, _ := discardNestedRefusal(upper, nil); !strings.Contains(got, filepath.Join(upper, "vendor")) {
		t.Fatalf("a .GIT directory = %q", got)
	}
}

func TestDiscardRewriteRefusalRefusesARemoteNamedLikeAURL(t *testing.T) {
	t.Parallel()
	url := "https://github.com/acme/app.git"
	base := "remote.origin.url\n" + url + "\x00remote.pushdefault\norigin\x00remote.my.fork.url\nhttps://github.com/me/app.git\x00"
	if got := discardRewriteRefusal(base, url); got != "" {
		t.Fatalf("ordinary remotes refused: %s", got)
	}
	for _, name := range []string{url, "git@github.com:acme/app.git", "mirrors/app"} {
		if got := discardRewriteRefusal(base+"remote."+name+".pushurl\nhttps://mirror.example/app.git\x00", url); !strings.Contains(got, "a remote named") {
			t.Errorf("remote %q: %q", name, got)
		}
	}
}
