package cockpitaction

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"io"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/cockpitapproval"
	"github.com/sneat-dev/wb/internal/githubchecks"
	"github.com/sneat-dev/wb/internal/githubobserver"
)

func testPorts() Ports {
	return Ports{Remote: func(context.Context, string, string) (string, error) { return "remote-head", nil }, Now: func() time.Time { return time.Unix(100, 0) }, Read: func(_ context.Context, _ string, _ string, args ...string) (string, error) {
		switch args[0] {
		case "status":
			return "", nil
		case "rev-parse":
			return "head", nil
		case "symbolic-ref":
			return "feature", nil
		case "worktree":
			return "", nil
		case "ls-remote":
			return "head\trefs/heads/feature", nil
		}
		return "", errors.New("unexpected read")
	}, PR: func(context.Context, string, string) (githubchecks.PullRequestView, error) {
		var p githubchecks.PullRequestView
		p.Head.Ref = "feature"
		p.Head.SHA = "head"
		p.Base.Ref = "main"
		p.Base.SHA = "base"
		p.Base.Repo = &struct {
			FullName string `json:"full_name"`
		}{FullName: "org/repo"}
		p.State = "open"
		return p, nil
	}, Run: func(context.Context, string, string, []string, io.Writer, io.Writer) error { return nil }}
}
func testSnapshot() Snapshot {
	return Snapshot{Kind: "worktree", ID: "exact", Repository: "org/repo", Branch: "feature", Path: "/checkout", Task: "task"}
}
func testPayload(t *testing.T, action string) Payload {
	t.Helper()
	p := testPorts()
	s := testSnapshot()
	if strings.HasPrefix(action, "pr.") {
		s.Kind = "pull_request"
		s.Number = 7
	}
	if action == "branch.delete" {
		s.Kind = "branch"
	}
	s, e := Observe(context.Background(), s, p)
	if e != nil {
		t.Fatal(e)
	}
	return Payload{Action: action, Target: s, Comment: "", Root: "/projects", Worker: "native", Key: "request-1", Expires: time.Unix(200, 0).UTC()}
}
func TestSignedActionRejectsTamperingExpiryAndCredentialRotation(t *testing.T) {
	t.Parallel()
	p := testPayload(t, "worktree.retire")
	public, secret, _ := ed25519.GenerateKey(rand.Reader)
	signed, e := Sign(p, secret)
	if e != nil {
		t.Fatal(e)
	}
	got, e := Verify(signed, public, time.Unix(100, 0))
	if e != nil || !reflect.DeepEqual(p, got) {
		t.Fatalf("verify: %+v %v", got, e)
	}
	for _, tc := range []struct {
		raw string
		key []byte
		now time.Time
	}{{signed, []byte("short"), time.Unix(100, 0)}, {"missing", public, time.Unix(100, 0)}, {"!bad.abcd", public, time.Unix(100, 0)}, {signed + "f", public, time.Unix(100, 0)}, {signed, []byte(strings.Repeat("b", 32)), time.Unix(100, 0)}, {signed, public, time.Unix(201, 0)}, {strings.Repeat("a", 24001), public, time.Unix(100, 0)}} {
		if _, e := Verify(tc.raw, tc.key, tc.now); e == nil {
			t.Errorf("accepted altered action %+v", tc)
		}
	}
	if _, e = Sign(p, []byte("short")); e == nil {
		t.Fatal("signed without credential")
	}
}
func TestWorkerExecutesOnlyFixedDispositionForApprovedSnapshot(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"worktree.retire", "branch.delete", "pr.land", "pr.close", "pr.comment"} {
		t.Run(action, func(t *testing.T) {
			p := testPayload(t, action)
			if action == "pr.comment" {
				p.Comment = "Exact operator comment; $(no-shell)"
			}
			ports := testPorts()
			var name string
			var argv []string
			ports.Run = func(ctx context.Context, _ string, n string, a []string, _ io.Writer, _ io.Writer) error {
				if action == "worktree.retire" || action == "branch.delete" {
					env := ctx.Value(approvalEnvironment{}).([]string)
					for _, binding := range []string{"ACTION=" + action, "PATH=" + p.Target.Path, "TASK=" + p.Target.Task} {
						if !slices.Contains(env, "WB_COCKPIT_APPROVED_"+binding) {
							t.Fatalf("worker command lost signed target binding %s", binding)
						}
					}
				}
				name = n
				argv = a
				return nil
			}
			if e := Execute(context.Background(), p, "/wb", ports, io.Discard, io.Discard); e != nil {
				t.Fatal(e)
			}
			if action == "pr.close" || action == "pr.comment" {
				if name != "gh" || argv[0] != "api" {
					t.Fatalf("provider action: %s %v", name, argv)
				}
			} else {
				if name != "/wb" || strings.Contains(strings.Join(argv, " "), "force") {
					t.Fatalf("unguarded action %s %v", name, argv)
				}
			}
			if action == "pr.land" && (!slices.Contains(argv, "--no-auto-merge") || !slices.Contains(argv, "--no-update-branch")) {
				t.Fatalf("landing can outlive or replace the approved head: %v", argv)
			}
			if action == "pr.comment" && argv[len(argv)-1] != "body="+p.Comment {
				t.Fatal("comment altered")
			}
		})
	}
}
func TestWorkerRefusesHeadDriftDirtyContentMissingEvidenceAndExpiry(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"dirty", "head", "remote", "branch", "git-error", "provider-head", "expired"} {
		t.Run(kind, func(t *testing.T) {
			action := "worktree.retire"
			if kind == "provider-head" {
				action = "pr.close"
			}
			payload := testPayload(t, action)
			ports := testPorts()
			original := ports.Read
			ports.Read = func(ctx context.Context, dir, name string, args ...string) (string, error) {
				switch {
				case kind == "dirty" && args[0] == "status":
					return "?? unsaved", nil
				case kind == "head" && args[0] == "rev-parse":
					return "changed", nil
				case kind == "remote" && args[0] == "ls-remote":
					return "changed", nil
				case kind == "branch" && args[0] == "symbolic-ref":
					return "other", nil
				case kind == "git-error":
					return "", errors.New("unavailable")
				}
				return original(ctx, dir, name, args...)
			}
			if kind == "provider-head" {
				originalPR := ports.PR
				ports.PR = func(ctx context.Context, r, s string) (githubchecks.PullRequestView, error) {
					v, e := originalPR(ctx, r, s)
					v.Head.SHA = "changed"
					return v, e
				}
			}
			if kind == "remote" {
				ports.Remote = func(context.Context, string, string) (string, error) { return "changed", nil }
			}
			if kind == "expired" {
				payload.Expires = time.Unix(1, 0)
			}
			called := false
			ports.Run = func(context.Context, string, string, []string, io.Writer, io.Writer) error { called = true; return nil }
			if e := Execute(context.Background(), payload, "/wb", ports, io.Discard, io.Discard); e == nil || called {
				t.Fatalf("unsafe execution error=%v called=%v", e, called)
			}
		})
	}
}
func TestActionKindAndCommentBoundaries(t *testing.T) {
	t.Parallel()
	s := testSnapshot()
	for _, tc := range []struct {
		action  string
		s       Snapshot
		comment string
	}{{"unknown", s, ""}, {"pr.close", s, ""}, {"branch.delete", s, ""}, {"worktree.retire", Snapshot{Kind: "worktree", Canonical: true}, ""}, {"worktree.retire", Snapshot{Kind: "worktree"}, ""}, {"pr.comment", Snapshot{Kind: "pull_request", Number: 1}, ""}, {"pr.comment", Snapshot{Kind: "pull_request", Number: 1}, strings.Repeat("a", 4001)}, {"pr.close", Snapshot{Kind: "pull_request", Number: 1, State: "closed"}, ""}, {"worktree.retire", s, "unaccepted parameter"}} {
		if e := ValidateAction(tc.action, tc.s, tc.comment); e == nil {
			t.Fatalf("accepted %+v", tc)
		}
	}
	if e := ValidateAction("review.run", s, ""); e != nil {
		t.Fatal(e)
	}
}

func TestObservationRefusesUnavailableOrMismatchedSourceEvidence(t *testing.T) {
	t.Parallel()
	for _, failure := range []string{"identity", "local-read", "remote-read", "branch-owners-unavailable", "checked-out", "pr-number", "provider-read", "provider-identity"} {
		t.Run(failure, func(t *testing.T) {
			s := testSnapshot()
			ports := testPorts()
			read := ports.Read
			ports.Read = func(ctx context.Context, dir, name string, args ...string) (string, error) {
				if (failure == "local-read" && args[0] == "rev-parse") || (failure == "remote-read" && args[0] == "ls-remote") || (failure == "branch-owners-unavailable" && args[0] == "worktree") {
					return "", errors.New("read refused")
				}
				if failure == "checked-out" && args[0] == "worktree" {
					return "worktree /other\nbranch refs/heads/feature", nil
				}
				return read(ctx, dir, name, args...)
			}
			switch failure {
			case "identity":
				s.Path = "relative"
			case "branch-owners-unavailable", "checked-out":
				s.Kind = "branch"
			case "pr-number", "provider-read", "provider-identity":
				s.Kind = "pull_request"
				s.Number = 7
			}
			if failure == "remote-read" {
				ports.Remote = func(context.Context, string, string) (string, error) { return "", errors.New("unavailable") }
			}
			if failure == "pr-number" {
				s.Number = 0
			}
			if failure == "provider-read" {
				ports.PR = func(context.Context, string, string) (githubchecks.PullRequestView, error) {
					return githubchecks.PullRequestView{}, errors.New("provider unavailable")
				}
			}
			if failure == "provider-identity" {
				ports.PR = func(context.Context, string, string) (githubchecks.PullRequestView, error) {
					return githubchecks.PullRequestView{}, nil
				}
			}
			if _, e := Observe(context.Background(), s, ports); e == nil {
				t.Fatalf("accepted missing %s evidence", failure)
			}
		})
	}
	ports := testPorts()
	read := ports.PR
	ports.PR = func(ctx context.Context, r, s string) (githubchecks.PullRequestView, error) {
		v, e := read(ctx, r, s)
		v.Merged = true
		return v, e
	}
	s := testSnapshot()
	s.Kind = "pull_request"
	s.Number = 7
	observed, e := Observe(context.Background(), s, ports)
	if e != nil || observed.State != "merged" {
		t.Fatalf("merged=%+v %v", observed, e)
	}
}
func TestInvalidActionCannotReachExecutor(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"pr.close", "unknown", "review.run"} {
		p := testPayload(t, "worktree.retire")
		p.Action = action
		ports := testPorts()
		ports.Run = func(context.Context, string, string, []string, io.Writer, io.Writer) error {
			t.Fatal("invalid action invoked process")
			return nil
		}
		if e := Execute(context.Background(), p, "/wb", ports, io.Discard, io.Discard); e == nil {
			t.Fatalf("accepted %s", action)
		}
	}
	if e := ValidateAction("review.run", testSnapshot(), "unexpected"); e == nil {
		t.Fatal("review accepted comment")
	}
	p := testPayload(t, "worktree.retire")
	p.Expires = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
	_, secret, _ := ed25519.GenerateKey(rand.Reader)
	if _, e := Sign(p, secret); e == nil {
		t.Fatal("accepted unencodable deadline")
	}
}

func TestWorkerHelperUsesPublicAssignmentKeyWithoutCredentialFiles(t *testing.T) {
	ports := DefaultPorts()
	ports.Remote = func(context.Context, string, string) (string, error) { return "remote-head", nil }
	root := t.TempDir()
	dir := filepath.Join(root, "repo")
	remote := filepath.Join(root, "origin")
	for _, args := range [][]string{{"init", "--initial-branch", "feature", dir}, {"init", "--bare", remote}, {"-C", dir, "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "--allow-empty", "-m", "fixture"}, {"-C", dir, "remote", "add", "origin", remote}} {
		if b, e := exec.Command("git", args...).CombinedOutput(); e != nil {
			t.Fatalf("fixture: %v %s", e, b)
		}
	}
	snapshot := testSnapshot()
	snapshot.Path = dir
	snapshot, e := Observe(context.Background(), snapshot, ports)
	if e != nil {
		t.Fatal(e)
	}
	payload := Payload{Action: "worktree.retire", Target: snapshot, Root: root, Worker: "local", Key: "test-operation", Expires: time.Now().Add(time.Minute)}
	public, private, _ := ed25519.GenerateKey(rand.Reader)
	signed, e := Sign(payload, private)
	if e != nil {
		t.Fatal(e)
	}
	key := base64.RawURLEncoding.EncodeToString(public)
	t.Setenv("WB_OPERATION_ID", "")
	if e = ApplySigned(context.Background(), key, signed, "/unused", io.Discard, io.Discard); e == nil {
		t.Fatal("accepted ungoverned helper")
	}
	t.Setenv("WB_OPERATION_ID", "test-operation")
	if e = ApplySigned(context.Background(), "invalid!", signed, "/unused", io.Discard, io.Discard); e == nil {
		t.Fatal("accepted invalid assignment key")
	}
	if e = ApplySigned(context.Background(), key, signed+"x", "/unused", io.Discard, io.Discard); e == nil {
		t.Fatal("accepted forged assignment")
	}
	// The test executable consumes no lifecycle action: true is only a harmless
	// subprocess stand-in used to verify inherited output/error plumbing.
	executable, e := exec.LookPath("true")
	if e != nil {
		t.Fatal(e)
	}
	if e = applySigned(context.Background(), key, signed, executable, ports, io.Discard, io.Discard); e != nil {
		t.Fatal(e)
	}
	var output bytes.Buffer
	if e = ports.Run(context.Background(), root, "/bin/sh", []string{"-c", "printf worker-output"}, &output, io.Discard); e != nil || output.String() != "worker-output" {
		t.Fatalf("output=%s %v", output.String(), e)
	}
	ports.Run = func(_ context.Context, _, _ string, _ []string, out, _ io.Writer) error {
		_, _ = io.WriteString(out, `{"refusal_code":"head-changed","body":"PRIVATE PROVIDER BODY"}`)
		return errors.New("exit status 1")
	}
	output.Reset()
	e = applySigned(context.Background(), key, signed, executable, ports, &output, io.Discard)
	if e == nil || !strings.Contains(output.String(), "head-changed") || strings.Contains(output.String(), "PRIVATE PROVIDER BODY") {
		t.Fatalf("refusal receipt = %s, error = %v", output.String(), e)
	}
}

func TestRemoteEvidenceUsesFixedProviderEndpointAndRejectsUnreadableResponse(t *testing.T) {
	t.Parallel()
	head := strings.Repeat("a", 40)
	match := `{"ref":"refs/heads/feature/part","object":{"sha":"` + head + `"}}`
	similar := `{"ref":"refs/heads/feature/partial","object":{"sha":"` + head + `"}}`
	for _, tc := range []struct {
		status  int
		body    string
		link    string
		failure bool
		want    string
	}{
		{200, "[" + similar + "," + match + "]", "", false, head},
		{200, "[" + similar + "]", "", false, ""},
		{200, "[]", "", false, ""},
		{200, "[]", "<next>; rel=next", true, ""},
		{404, "", "", true, ""},
		{500, "", "", true, ""},
		{200, `{broken`, "", true, ""},
		{200, `null`, "", true, ""},
		{200, `[{}]`, "", true, ""},
		{200, `[{"ref":"refs/heads/feature/part","object":{"sha":"unverified"}}]`, "", true, ""},
	} {
		ports := defaultPorts(func(_ context.Context, r githubobserver.GetRequest) (githubobserver.Response, error) {
			if r.Endpoint != "repos/org/repo/git/matching-refs/heads/feature%2Fpart" || r.Dir != "" || r.FreshWindow != 0 {
				t.Fatalf("unsafe remote selector %+v", r)
			}
			response := githubobserver.Response{StatusCode: tc.status, Body: []byte(tc.body), Headers: map[string]string{"link": tc.link}}
			if tc.status == 500 {
				return response, errors.New("private provider error")
			}
			return response, nil
		})
		got, e := ports.Remote(context.Background(), "org/repo", "feature/part")
		if got != tc.want || (e != nil) != tc.failure {
			t.Fatalf("remote=%q error=%v", got, e)
		}
	}
	if _, e := DefaultPorts().Read(context.Background(), "/unused", "sh", "-c", "echo unsafe"); e == nil {
		t.Fatal("allowed arbitrary read command")
	}
}

func TestWorkerSubprocessReceivesOnlySignedApprovalEnvironment(t *testing.T) {
	t.Setenv("WB_COCKPIT_APPROVED_HEAD", "forged-parent")
	t.Setenv("WB_COCKPIT_APPROVED_EXTRA", "untrusted")
	approved := cockpitapproval.Environment(cockpitapproval.Snapshot{Action: "worktree.retire", Repository: "org/repo", Branch: "feature", Head: "signed-head", Remote: "signed-remote"})
	ctx := context.WithValue(context.Background(), approvalEnvironment{}, approved)
	var output bytes.Buffer
	if e := DefaultPorts().Run(ctx, t.TempDir(), "/bin/sh", []string{"-c", `printf '%s|%s|%s|%s' "$WB_COCKPIT_APPROVED_HEAD" "$WB_COCKPIT_APPROVED_REMOTE" "$WB_COCKPIT_APPROVED_REPOSITORY" "$WB_COCKPIT_APPROVED_EXTRA"`}, &output, io.Discard); e != nil {
		t.Fatal(e)
	}
	if output.String() != "signed-head|signed-remote|org/repo|" {
		t.Fatalf("approval not projected safely: %s", output.String())
	}
	output.Reset()
	if e := DefaultPorts().Run(context.Background(), t.TempDir(), "/bin/sh", []string{"-c", `printf '%s' "$WB_COCKPIT_APPROVED_HEAD"`}, &output, io.Discard); e != nil || output.String() != "" {
		t.Fatalf("unapproved parent environment leaked: %s %v", output.String(), e)
	}
}

func TestMutationSummaryKeepsOnlyBoundedReceiptFields(t *testing.T) {
	t.Parallel()
	p := testPayload(t, "pr.land")
	body := []byte(`{"merge_sha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","report_path":"/private/local/report.json","refusal_code":"head-changed","body":"SECRET provider output","title":"SECRET"}`)
	summary := actionSummary(p, body, true)
	for _, required := range []string{"pr.land org/repo#7", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "/private/local/report.json", "head-changed"} {
		if !strings.Contains(summary, required) {
			t.Fatalf("missing receipt %s in %s", required, summary)
		}
	}
	if strings.Contains(summary, "SECRET") {
		t.Fatal("raw provider text leaked")
	}
	if got := actionSummary(p, body, false); !strings.Contains(got, "refused") || !strings.Contains(got, "head-changed") {
		t.Fatal(got)
	}
	if got := actionSummary(p, []byte("malformed SECRET"), true); strings.Contains(got, "SECRET") || !strings.Contains(got, "Receipt details unavailable") {
		t.Fatal(got)
	}
	p.Target.Number = 0
	p.Action = "pr.close"
	if got := actionSummary(p, []byte(`{"state":"closed"}`), true); !strings.Contains(got, "Provider confirmed closed") {
		t.Fatal(got)
	}
	p.Action = "pr.comment"
	if got := actionSummary(p, []byte(`{"id":42}`), true); !strings.Contains(got, "comment receipt 42") {
		t.Fatal(got)
	}
	var output boundedOutput
	if n, e := output.Write([]byte(strings.Repeat("a", 70000))); n != 70000 || e != nil || output.Len() != 64<<10 {
		t.Fatalf("output bound %d %d %v", n, output.Len(), e)
	}
	if n, e := output.Write([]byte("tail")); n != 4 || e != nil || output.Len() != 64<<10 {
		t.Fatalf("drain %d %v", n, e)
	}
}
