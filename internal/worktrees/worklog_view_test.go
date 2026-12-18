package worktrees

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeWorkLogPromptFile(t *testing.T, contents string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "original-prompt.txt")
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadWorkLogViewIncludesInitialPromptAndClaim(t *testing.T) {
	fixture := newGitFixture(t)
	promptBody := "implement wb worktree log for agent bootstrap\n"
	promptPath := writeWorkLogPromptFile(t, promptBody)
	created, err := Create(context.Background(), []string{"acme/app"}, CreateOptions{
		ProjectsRoot: fixture.projectsRoot,
		Operation:    "agent-worklog",
		WorkLog: WorkLogOptions{
			RunID: "agent-worklog-run", Model: "unknown",
			OriginalPrompt: promptPath, RequireOriginalPrompt: true,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(created) != 1 {
		t.Fatalf("created = %#v", created)
	}
	worktree := created[0].WorktreeDir
	if _, err := AppendPrompt(worktree, PromptHeader{Source: PromptSourceHuman}, []byte("also record this steering note")); err != nil {
		t.Fatal(err)
	}

	view, err := LoadWorkLogView(context.Background(), LoadWorkLogOptions{
		ProjectsRoot: fixture.projectsRoot, Worktree: worktree, IncludePromptBodies: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if view.Manifest == nil || view.Manifest.EffortID != "agent-worklog" {
		t.Fatalf("manifest = %#v", view.Manifest)
	}
	if view.Claim == nil || view.Claim.RunID != "agent-worklog-run" || view.Claim.Lifecycle != "active" {
		t.Fatalf("claim = %#v", view.Claim)
	}
	if view.OriginalPrompt == nil || view.OriginalPrompt.Body != promptBody {
		t.Fatalf("original prompt = %#v", view.OriginalPrompt)
	}
	if len(view.Prompts) != 2 {
		t.Fatalf("prompts = %#v", view.Prompts)
	}
	if view.Prompts[0].Body != promptBody {
		t.Fatalf("prompt 0 body = %q", view.Prompts[0].Body)
	}
	if view.Prompts[1].Body != "also record this steering note\n" && view.Prompts[1].Body != "also record this steering note" {
		t.Fatalf("prompt 1 body = %q", view.Prompts[1].Body)
	}
	digest := sha256.Sum256([]byte(promptBody))
	if view.OriginalPrompt.SHA256 != hex.EncodeToString(digest[:]) {
		t.Fatalf("original digest = %s", view.OriginalPrompt.SHA256)
	}

	text := FormatWorkLogViewText(view)
	for _, want := range []string{
		"# WB work log",
		"## Original prompt",
		promptBody,
		"also record this steering note",
		"## Claim",
		"agent-worklog-run",
		"## Git",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("text dump missing %q:\n%s", want, text)
		}
	}
}

func TestLoadWorkLogViewFallsBackToArchiveWhenJournalPromptsMissing(t *testing.T) {
	fixture := newGitFixture(t)
	promptBody := "recover me from the private archive\n"
	promptPath := writeWorkLogPromptFile(t, promptBody)
	created, err := Create(context.Background(), []string{"acme/app"}, CreateOptions{
		ProjectsRoot: fixture.projectsRoot,
		Operation:    "archive-fallback",
		WorkLog: WorkLogOptions{
			RunID: "archive-fallback-run", Model: "unknown",
			OriginalPrompt: promptPath, RequireOriginalPrompt: true,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	worktree := created[0].WorktreeDir
	if err := os.RemoveAll(filepath.Join(worktree, journalRootDirectory, journalLocalDirectory, promptsDirectory)); err != nil {
		t.Fatal(err)
	}

	view, err := LoadWorkLogView(context.Background(), LoadWorkLogOptions{
		ProjectsRoot: fixture.projectsRoot, Worktree: worktree, IncludePromptBodies: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if view.OriginalPrompt == nil || view.OriginalPrompt.Source != "archive" || view.OriginalPrompt.Body != promptBody {
		t.Fatalf("original prompt = %#v", view.OriginalPrompt)
	}
	if len(view.Prompts) != 0 {
		t.Fatalf("expected empty journal prompts, got %#v", view.Prompts)
	}
}

func TestLoadWorkLogViewWithoutBodiesKeepsHeadersOnly(t *testing.T) {
	worktree := newJournalWorktree(t)
	if err := WriteManifest(worktree, newCreatedManifest("headers-only")); err != nil {
		t.Fatal(err)
	}
	if _, err := AppendPrompt(worktree, PromptHeader{Source: PromptSourceHuman}, []byte("secret instruction")); err != nil {
		t.Fatal(err)
	}
	view, err := LoadWorkLogView(context.Background(), LoadWorkLogOptions{
		Worktree: worktree, IncludePromptBodies: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	if view.OriginalPrompt != nil {
		t.Fatalf("original prompt must stay redacted: %#v", view.OriginalPrompt)
	}
	if len(view.Prompts) != 1 || view.Prompts[0].Body != "" || view.Prompts[0].SHA256 == "" {
		t.Fatalf("prompts = %#v", view.Prompts)
	}
	text := FormatWorktreeInfoText(view)
	for _, want := range []string{
		"# WB worktree info",
		"headers-only",
		"sha256=",
		"wb worktree log",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("info text missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "secret instruction") {
		t.Fatalf("info text leaked prompt body:\n%s", text)
	}
}

func TestObserveWorkLogGitLeavesFailedStatusUnobserved(t *testing.T) {
	t.Parallel()
	path := t.TempDir() // No Git repository: all three observations fail.
	local := observeLocalGit(context.Background(), path)
	view := observeWorkLogGit(context.Background(), path)
	if local.StatusSHA != "" || local.Status != "" || local.Dirty {
		t.Fatalf("failed local Git status was recorded as successful: %+v", local)
	}
	if view.Branch != "" || view.Head != "" || view.Status != "" || view.Dirty {
		t.Fatalf("failed Git observation leaked into work-log view: %+v", view)
	}
}

func createBriefedWorktree(t *testing.T, fixture *gitFixture, task string, brief []byte) string {
	t.Helper()
	created, err := Create(context.Background(), []string{"acme/app"}, CreateOptions{
		ProjectsRoot: fixture.projectsRoot,
		Operation:    task,
		WorkLog: WorkLogOptions{
			RunID: task + "-run", Model: "unknown",
			OriginalPrompt: writeWorkLogPromptFile(t, "the founder's request\n"), RequireOriginalPrompt: true,
			Brief: brief,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return created[0].WorktreeDir
}

//nolint:paralleltest // newGitFixture sets process-wide WB and HOME variables with t.Setenv.
func TestTheLogViewCarriesAnIntactBriefsSHA256(t *testing.T) {
	fixture := newGitFixture(t)
	brief := "# Brief\n\nFix the 403 on /spaces.\n"
	worktree := createBriefedWorktree(t, fixture, "briefed-work", []byte(brief))
	digest := sha256.Sum256([]byte(brief))
	want := hex.EncodeToString(digest[:])
	view, err := LoadWorkLogView(context.Background(), LoadWorkLogOptions{ProjectsRoot: fixture.projectsRoot, Worktree: worktree, IncludePromptBodies: true})
	if err != nil {
		t.Fatal(err)
	}
	if view.Brief == nil || view.Brief.SHA256 != want || view.Brief.Archive != "brief.md" || view.Claim.BriefDigest != want {
		t.Fatalf("view = %+v / %+v", view.Brief, view.Claim)
	}
	if view.Brief.Body != "" {
		t.Fatalf("the brief text was loaded without IncludeBriefBody")
	}
	withBody, err := LoadWorkLogView(context.Background(), LoadWorkLogOptions{ProjectsRoot: fixture.projectsRoot, Worktree: worktree, IncludeBriefBody: true})
	if err != nil || withBody.Brief == nil || withBody.Brief.Body != brief || withBody.Brief.SHA256 != want {
		t.Fatalf("brief with body = %+v, err = %v", withBody.Brief, err)
	}
	if text := FormatWorkLogViewText(view); !strings.Contains(text, "creation_brief_sha256: "+want) {
		t.Fatalf("text dump lacks the brief digest:\n%s", text)
	}
}

// Sol M7 / Astra M6: the bare agent dump (`wb worktree log --format json`)
// loads prompt bodies but never the brief body; it carries the digest only.
//
//nolint:paralleltest // newGitFixture sets process-wide WB and HOME variables with t.Setenv.
func TestWorkLogDumpCarriesTheBriefDigestButNeverItsBody(t *testing.T) {
	fixture := newGitFixture(t)
	brief := "# Brief\n\nA private brief body.\n"
	worktree := createBriefedWorktree(t, fixture, "digest-only-work", []byte(brief))
	view, err := LoadWorkLogView(context.Background(), LoadWorkLogOptions{ProjectsRoot: fixture.projectsRoot, Worktree: worktree, IncludePromptBodies: true})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte(brief))
	if view.Brief == nil || view.Brief.SHA256 != hex.EncodeToString(digest[:]) || strings.Contains(string(raw), "A private brief body") || view.OriginalPrompt == nil || view.OriginalPrompt.Body == "" {
		t.Fatalf("dump = %s", raw)
	}
}

// Round 2 ruling 2 (Astra M6): when the original prompt is the creation
// brief's bytes, as a dispatched task is, the loaded view stripped for the
// bare log carries neither as text; the creation brief is a digest only.
//
//nolint:paralleltest // newGitFixture sets process-wide WB and HOME variables with t.Setenv.
func TestTheBareLogViewCarriesACreationBriefPromptAsADigestOnly(t *testing.T) {
	fixture := newGitFixture(t)
	task := "the dispatched task, private\n"
	created, err := Create(context.Background(), []string{"acme/app"}, CreateOptions{
		ProjectsRoot: fixture.projectsRoot,
		Operation:    "dispatched-work",
		WorkLog: WorkLogOptions{
			RunID: "dispatched-work-run", Model: "unknown",
			OriginalPrompt: writeWorkLogPromptFile(t, task), RequireOriginalPrompt: true,
			Brief: []byte(task),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	view, err := LoadWorkLogView(context.Background(), LoadWorkLogOptions{ProjectsRoot: fixture.projectsRoot, Worktree: created[0].WorktreeDir, IncludePromptBodies: true})
	if err != nil || view.OriginalPrompt == nil || view.OriginalPrompt.Body != task {
		t.Fatalf("view = %+v, err = %v", view.OriginalPrompt, err)
	}
	raw, err := json.Marshal(WithoutCreationBriefBodies(view))
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte(task))
	if strings.Contains(string(raw), "the dispatched task") || !strings.Contains(string(raw), `"creation_brief":{"sha256":"`+hex.EncodeToString(digest[:])+`"}`) {
		t.Fatalf("bare log JSON = %s", raw)
	}
}

//nolint:paralleltest // newGitFixture sets process-wide WB and HOME variables with t.Setenv.
func TestTheLogViewHasNoBriefWithoutOne(t *testing.T) {
	fixture := newGitFixture(t)
	worktree := createBriefedWorktree(t, fixture, "unbriefed-work", nil)
	view, err := LoadWorkLogView(context.Background(), LoadWorkLogOptions{ProjectsRoot: fixture.projectsRoot, Worktree: worktree})
	if err != nil || view.Brief != nil || view.Claim == nil || view.Claim.BriefDigest != "" {
		t.Fatalf("view = %+v, err = %v", view.Brief, err)
	}
}

//nolint:paralleltest // newGitFixture sets process-wide WB and HOME variables with t.Setenv.
func TestTheLogViewDropsATamperedOrMissingBriefArchive(t *testing.T) {
	fixture := newGitFixture(t)
	worktree := createBriefedWorktree(t, fixture, "tampered-work", []byte("original brief\n"))
	var archive string
	_ = filepath.WalkDir(filepath.Join(fixture.projectsRoot, ".wb"), func(path string, entry os.DirEntry, err error) error {
		if err == nil && entry.Name() == "brief.md" {
			archive = path
		}
		return nil
	})
	if archive == "" {
		t.Fatal("brief archive not found under the WB home")
	}
	if err := os.Chmod(archive, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(archive, []byte("edited brief\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	original := sha256.Sum256([]byte("original brief\n"))
	view, err := LoadWorkLogView(context.Background(), LoadWorkLogOptions{ProjectsRoot: fixture.projectsRoot, Worktree: worktree})
	if err != nil || view.Brief != nil || !strings.Contains(strings.Join(view.Notes, "\n"), "does not match its recorded sha256") || !strings.Contains(FormatWorkLogViewText(view), "creation_brief_sha256: "+hex.EncodeToString(original[:])) {
		t.Fatalf("a tampered archive still shows its recorded digest: brief %+v, err %v", view.Brief, err)
	}
	if err := os.Remove(archive); err != nil {
		t.Fatal(err)
	}
	if view, err := LoadWorkLogView(context.Background(), LoadWorkLogOptions{ProjectsRoot: fixture.projectsRoot, Worktree: worktree}); err != nil || view.Brief != nil || !strings.Contains(strings.Join(view.Notes, "\n"), "brief unavailable") {
		t.Fatalf("a missing archive read as a brief: %+v, err %v", view.Brief, err)
	}
}

func TestLoadBriefRefusesUnsafeNamesAndMissingRuns(t *testing.T) {
	t.Parallel()
	if _, err := loadBrief(t.TempDir(), &WorkLogClaimView{BriefArchive: "../brief.md"}); err == nil || !strings.Contains(err.Error(), "unexpected brief archive name") {
		t.Fatalf("err = %v", err)
	}
	if _, err := loadBrief(t.TempDir(), &WorkLogClaimView{EffortID: "e", RunID: "r", BriefArchive: "brief.md"}); err == nil {
		t.Fatal("a missing run read as a brief")
	}
}

func TestArchiveBriefKeepsTheFirstBriefOfARun(t *testing.T) {
	t.Parallel()
	dir, err := os.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dir.Close() })
	if archive, digest, err := archiveBrief(dir, nil); archive != "" || digest != "" || err != nil {
		t.Fatalf("empty brief archived: %q %q %v", archive, digest, err)
	}
	if _, _, err := archiveBrief(dir, []byte("first")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := archiveBrief(dir, []byte("first")); err != nil {
		t.Fatalf("same bytes refused: %v", err)
	}
	if _, _, err := archiveBrief(dir, []byte("second")); err == nil || !strings.Contains(err.Error(), "archive brief") {
		t.Fatalf("different bytes accepted: %v", err)
	}
}

//nolint:paralleltest // newGitFixture sets process-wide WB and HOME variables with t.Setenv.
func TestARunKeepsTheFirstBriefItArchived(t *testing.T) {
	fixture := newGitFixture(t)
	prompt := writeWorkLogPromptFile(t, "the shared request\n")
	create := func(task string, brief string) error {
		_, err := Create(context.Background(), []string{"acme/app"}, CreateOptions{
			ProjectsRoot: fixture.projectsRoot,
			Operation:    task,
			WorkLog: WorkLogOptions{
				EffortID: "shared-effort", RunID: "shared-run", Model: "unknown",
				OriginalPrompt: prompt, RequireOriginalPrompt: true, Brief: []byte(brief),
			},
		})
		return err
	}
	if err := create("first-task", "brief one\n"); err != nil {
		t.Fatal(err)
	}
	if err := create("second-task", "brief two\n"); err == nil || !strings.Contains(err.Error(), "already bound to a different brief") {
		t.Fatalf("a second brief in the same run: err = %v", err)
	}
	// Opus m10: the refusal comes while the options are prepared, before any
	// checkout or claim is created, so nothing needs rolling back.
	var checkouts []string
	_ = filepath.WalkDir(fixture.home, func(path string, entry os.DirEntry, err error) error {
		if err == nil && entry.Name() == ".git" && strings.Contains(path, "second-task") {
			checkouts = append(checkouts, path)
		}
		return nil
	})
	if len(checkouts) != 0 {
		t.Fatalf("the refused create left a checkout behind: %v", checkouts)
	}
}
