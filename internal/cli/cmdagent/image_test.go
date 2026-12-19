package cmdagent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/agents"
)

type fakeImageOperations struct {
	build    agents.ImageBuildResult
	buildErr error
	verify   agents.ImageVerifyResult
	verErr   error
	applied  bool
	ref      string
}

func (fake *fakeImageOperations) Build(_ context.Context, apply bool, progress io.Writer) (agents.ImageBuildResult, error) {
	fake.applied = apply
	_, _ = io.WriteString(progress, "step 1/1 fake: done\n")
	return fake.build, fake.buildErr
}

func (fake *fakeImageOperations) Verify(_ context.Context, ref string) (agents.ImageVerifyResult, error) {
	fake.ref = ref
	return fake.verify, fake.verErr
}

func imageDeps(fake *fakeImageOperations) Dependencies {
	deps := fakeDependencies()
	deps.Image = fake
	return deps
}

func TestImageBuildPrintsTheIDAndHowToUseIt(t *testing.T) {
	t.Parallel()
	fake := &fakeImageOperations{build: agents.ImageBuildResult{ImageID: "sha256:" + strings.Repeat("a", 64), Platform: "linux/arm64", RecipeDigest: "r", Contract: "1"}}
	code, out, errOut := runFake(t, imageDeps(fake), "agent", "image", "build")
	if code != exitOK || !strings.Contains(out, "image: sha256:") || !strings.Contains(out, "platform: linux/arm64") || !strings.Contains(out, "--apply") {
		t.Fatalf("code=%d out=%q err=%q", code, out, errOut)
	}
	if !strings.Contains(errOut, "step 1/1 fake: done") || fake.applied {
		t.Fatalf("progress %q applied=%v", errOut, fake.applied)
	}
	fake.build.Applied, fake.build.Backup = true, "/x/wb.yaml.bak"
	code, out, _ = runFake(t, imageDeps(fake), "agent", "image", "build", "--apply")
	if code != exitOK || !fake.applied || !strings.Contains(out, "applied: agents.execution.image updated (backup /x/wb.yaml.bak)") || strings.Contains(out, "rerun with --apply") {
		t.Fatalf("code=%d out=%q", code, out)
	}
	code, out, _ = runFake(t, imageDeps(fake), "agent", "image", "build", "--json")
	if code != exitOK || !strings.Contains(out, `"image_id"`) || !strings.Contains(out, `"applied": true`) {
		t.Fatalf("code=%d out=%q", code, out)
	}
}

func TestImageBuildExitsOneWithFindingsAndTwoOnUsage(t *testing.T) {
	t.Parallel()
	fake := &fakeImageOperations{build: agents.ImageBuildResult{Findings: []string{"verify.invalid", "credential.exact-value"}}}
	code, out, _ := runFake(t, imageDeps(fake), "agent", "image", "build")
	if code != exitFindings || !strings.Contains(out, "not built: verify.invalid, credential.exact-value") {
		t.Fatalf("code=%d out=%q", code, out)
	}
	if strings.Contains(out, "rejected image removed") {
		t.Fatalf("a build that made no image reports a removal: %q", out)
	}
	for _, removed := range []bool{true, false} {
		fake.build.RejectedImageRemoved = &removed
		_, out, _ = runFake(t, imageDeps(fake), "agent", "image", "build")
		if want := fmt.Sprintf("rejected image removed: %t\n", removed); !strings.Contains(out, want) {
			t.Fatalf("out=%q, want %q", out, want)
		}
	}
	fake.build.RejectedImageRemoved = nil
	if code, _, _ := runFake(t, imageDeps(fake), "agent", "image", "build", "--to", "x"); code != exitUsage {
		t.Fatalf("--to exit = %d", code)
	}
	if code, _, _ := runFake(t, imageDeps(fake), "agent", "image", "build", "extra"); code == exitOK {
		t.Fatalf("an argument exit = %d", code)
	}
	fake.buildErr = errors.New("state failure")
	if code, _, errOut := runFake(t, imageDeps(fake), "agent", "image", "build"); code != 1 || !strings.Contains(errOut, "state failure") {
		t.Fatalf("code=%d err=%q", code, errOut)
	}
}

func TestImageBuildReportsExistingImagesWithTheRemoveHintAndReuse(t *testing.T) {
	t.Parallel()
	one, two := "sha256:"+strings.Repeat("a", 64), "sha256:"+strings.Repeat("b", 64)
	fake := &fakeImageOperations{build: agents.ImageBuildResult{Findings: []string{"build.exists"}, ExistingImages: []string{one, two}}}
	code, out, _ := runFake(t, imageDeps(fake), "agent", "image", "build")
	for _, want := range []string{"not built: build.exists", "existing image: " + one, "to rebuild, remove it first: docker image rm " + one, "docker image rm " + two} {
		if code != exitFindings || !strings.Contains(out, want) {
			t.Fatalf("code=%d out=%q, want %q", code, out, want)
		}
	}
	fake.build = agents.ImageBuildResult{ImageID: one, Platform: "linux/arm64", Reused: true, Applied: true, Backup: "/x/wb.yaml.bak"}
	code, out, _ = runFake(t, imageDeps(fake), "agent", "image", "build", "--apply")
	if code != exitOK || !strings.Contains(out, "reused: the existing image of this recipe was verified, not rebuilt") {
		t.Fatalf("code=%d out=%q", code, out)
	}
	if err := printImageBuild(&limitedWriter{left: 1}, agents.ImageBuildResult{ImageID: one, Reused: true}); err == nil {
		t.Fatal("a failed write of the reused line was ignored")
	}
}

func TestImageVerifyExitCodesFollowTheStatus(t *testing.T) {
	t.Parallel()
	for status, want := range map[string]int{agents.ImageStatusCurrent: exitOK, agents.ImageStatusStale: exitFindings, agents.ImageStatusMissing: exitFindings, agents.ImageStatusInvalid: exitFindings} {
		fake := &fakeImageOperations{verify: agents.ImageVerifyResult{Status: status, ImageID: "sha256:x", RecipeDigest: "r", Findings: []string{"rule.one"}}}
		code, out, _ := runFake(t, imageDeps(fake), "agent", "image", "verify", "sha256:abc")
		if code != want || !strings.Contains(out, "status: "+status) || !strings.Contains(out, "finding: rule.one") || fake.ref != "sha256:abc" {
			t.Fatalf("%s: code=%d out=%q ref=%q", status, code, out, fake.ref)
		}
	}
	fake := &fakeImageOperations{verify: agents.ImageVerifyResult{Status: agents.ImageStatusCurrent}}
	if code, out, _ := runFake(t, imageDeps(fake), "agent", "image", "verify", "--json"); code != exitOK || !strings.Contains(out, `"status": "current"`) || fake.ref != "" {
		t.Fatalf("code=%d out=%q ref=%q", code, out, fake.ref)
	}
	if code, _, _ := runFake(t, imageDeps(fake), "agent", "image", "verify", "a", "b"); code == exitOK {
		t.Fatalf("two arguments exit = %d", code)
	}
	if code, _, _ := runFake(t, imageDeps(fake), "agent", "image", "verify", "--to", "x"); code != exitUsage {
		t.Fatalf("--to exit = %d", code)
	}
	fake.verErr = errors.New("agents.execution.image is not configured")
	if code, _, errOut := runFake(t, imageDeps(fake), "agent", "image", "verify"); code != exitUsage || !strings.Contains(errOut, "not configured") {
		t.Fatalf("code=%d err=%q", code, errOut)
	}
}

func TestImageOutputWriteFailuresAreReturned(t *testing.T) {
	t.Parallel()
	broken := failingWriter{err: errors.New("closed pipe")}
	ok := agents.ImageBuildResult{ImageID: "sha256:x", Applied: true}
	for name, run := range map[string]func() error{
		"build text":          func() error { return printImageBuild(broken, ok) },
		"build text findings": func() error { return printImageBuild(broken, agents.ImageBuildResult{Findings: []string{"a"}}) },
		"verify text":         func() error { return printImageVerify(broken, agents.ImageVerifyResult{Status: "current"}) },
		"verify findings": func() error {
			return printImageVerify(&limitedWriter{left: 1}, agents.ImageVerifyResult{Status: "invalid", Findings: []string{"a"}})
		},
		"build existing": func() error {
			return printImageBuild(&limitedWriter{left: 1}, agents.ImageBuildResult{Findings: []string{"a"}, ExistingImages: []string{"x", "y"}})
		},
		"build applied": func() error { return printImageBuild(&limitedWriter{left: 1}, ok) },
		"build hint":    func() error { return printImageBuild(&limitedWriter{left: 1}, agents.ImageBuildResult{ImageID: "x"}) },
	} {
		if err := run(); err == nil {
			t.Fatalf("%s: a failed write was ignored", name)
		}
	}
	for _, args := range [][]string{{"agent", "image", "build", "--json"}, {"agent", "image", "verify", "--json"}} {
		fake := &fakeImageOperations{build: agents.ImageBuildResult{ImageID: "sha256:x"}, verify: agents.ImageVerifyResult{Status: "current"}}
		command := New(testRuntime(), imageDeps(fake))
		command.SilenceUsage, command.SilenceErrors = true, true
		command.SetOut(broken)
		command.SetErr(io.Discard)
		command.SetArgs(args[1:])
		if err := command.ExecuteContext(t.Context()); err == nil {
			t.Fatalf("%v: a failed JSON write was ignored", args)
		}
		command = New(testRuntime(), imageDeps(fake))
		command.SilenceUsage, command.SilenceErrors = true, true
		command.SetOut(broken)
		command.SetErr(io.Discard)
		command.SetArgs(args[1 : len(args)-1])
		if err := command.ExecuteContext(t.Context()); err == nil {
			t.Fatalf("%v: a failed text write was ignored", args)
		}
	}
}

// limitedWriter accepts left writes and then fails.
type limitedWriter struct{ left int }

func (writer *limitedWriter) Write(data []byte) (int, error) {
	if writer.left <= 0 {
		return 0, errors.New("closed pipe")
	}
	writer.left--
	return len(data), nil
}
