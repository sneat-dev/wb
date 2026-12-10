package runexec

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os/user"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/sneat-dev/wb/internal/runqueue"
	"github.com/sneat-dev/wb/internal/worktrees"
)

func TestResolvePrincipalPrecedenceAndFallbacks(t *testing.T) {
	t.Parallel()
	emailSum := sha256.Sum256([]byte("alice@example.com"))
	wantEmailPrincipal := "git:" + hex.EncodeToString(emailSum[:])

	cases := []struct {
		name string
		ops  principalOperations
		want string
	}{
		{
			name: "explicit-env-wins",
			ops: principalOperations{
				LookupEnv: func(key string) (string, bool) {
					if key == "WB_CCI_PRINCIPAL" {
						return "  explicit-principal  ", true
					}
					return "", false
				},
				CurrentIdentity: func() worktrees.AgentIdentity { return worktrees.AgentIdentity{WBSessionID: "wbs-1"} },
				GitUserEmail:    func() string { return "alice@example.com" },
				CurrentUser:     func() (*user.User, error) { return &user.User{Username: "alex", Uid: "501"}, nil },
			},
			want: "explicit-principal",
		},
		{
			name: "registered-session-id",
			ops: principalOperations{
				LookupEnv:       func(string) (string, bool) { return "   ", true },
				CurrentIdentity: func() worktrees.AgentIdentity { return worktrees.AgentIdentity{WBSessionID: "wbs-active"} },
				GitUserEmail:    func() string { return "alice@example.com" },
				CurrentUser:     func() (*user.User, error) { return &user.User{Username: "alex"}, nil },
			},
			want: "session:wbs-active",
		},
		{
			name: "env-session-id-fallback",
			ops: principalOperations{
				LookupEnv: func(key string) (string, bool) {
					if key == worktrees.EnvSessionID {
						return "wbs-env", true
					}
					return "", false
				},
				CurrentIdentity: func() worktrees.AgentIdentity { return worktrees.AgentIdentity{} },
				GitUserEmail:    func() string { return "alice@example.com" },
				CurrentUser:     func() (*user.User, error) { return &user.User{Username: "alex"}, nil },
			},
			want: "session:wbs-env",
		},
		{
			name: "declared-agent-identity",
			ops: principalOperations{
				LookupEnv: func(string) (string, bool) { return "", false },
				CurrentIdentity: func() worktrees.AgentIdentity {
					return worktrees.AgentIdentity{Runtime: "claude-code", AgentID: "agent-7"}
				},
				GitUserEmail: func() string { return "alice@example.com" },
				CurrentUser:  func() (*user.User, error) { return &user.User{Username: "alex"}, nil },
			},
			want: "agent:claude-code/agent-7",
		},
		{
			name: "git-email-hash",
			ops: principalOperations{
				LookupEnv:       func(string) (string, bool) { return "", false },
				CurrentIdentity: func() worktrees.AgentIdentity { return worktrees.AgentIdentity{} },
				GitUserEmail:    func() string { return "  Alice@Example.COM  " },
				CurrentUser:     func() (*user.User, error) { return &user.User{Username: "alex"}, nil },
			},
			want: wantEmailPrincipal,
		},
		{
			name: "os-username-fallback",
			ops: principalOperations{
				LookupEnv:       func(string) (string, bool) { return "", false },
				CurrentIdentity: func() worktrees.AgentIdentity { return worktrees.AgentIdentity{} },
				GitUserEmail:    func() string { return "" },
				CurrentUser:     func() (*user.User, error) { return &user.User{Username: "alex", Uid: "501"}, nil },
			},
			want: "user:alex",
		},
		{
			name: "os-uid-fallback",
			ops: principalOperations{
				LookupEnv:       func(string) (string, bool) { return "", false },
				CurrentIdentity: func() worktrees.AgentIdentity { return worktrees.AgentIdentity{} },
				GitUserEmail:    func() string { return "" },
				CurrentUser:     func() (*user.User, error) { return &user.User{Username: "  ", Uid: "501"}, nil },
			},
			want: "uid:501",
		},
		{
			name: "unavailable-fallback",
			ops: principalOperations{
				LookupEnv:       func(string) (string, bool) { return "", false },
				CurrentIdentity: func() worktrees.AgentIdentity { return worktrees.AgentIdentity{} },
				GitUserEmail:    func() string { return "" },
				CurrentUser:     func() (*user.User, error) { return nil, errors.New("no user") },
			},
			want: "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := resolvePrincipalWith(tc.ops); got != tc.want {
				t.Fatalf("resolvePrincipalWith() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestGitGlobalUserEmailReadsOutputOrReturnsEmptyOnFailure(t *testing.T) {
	t.Parallel()
	var gotName string
	var gotArgs []string
	email := gitGlobalUserEmail(func(name string, args ...string) ([]byte, error) {
		gotName = name
		gotArgs = append([]string(nil), args...)
		return []byte("dev@example.com\n"), nil
	})
	if gotName != "git" || !reflect.DeepEqual(gotArgs, []string{"config", "--global", "--get", "user.email"}) {
		t.Fatalf("unexpected git command: %s %v", gotName, gotArgs)
	}
	if email != "dev@example.com" {
		t.Fatalf("gitGlobalUserEmail() = %q, want dev@example.com", email)
	}

	if empty := gitGlobalUserEmail(func(string, ...string) ([]byte, error) {
		return nil, errors.New("not configured")
	}); empty != "" {
		t.Fatalf("gitGlobalUserEmail(err) = %q, want empty", empty)
	}
}

func TestDefaultPrincipalOperationsExerciseRealSeams(t *testing.T) {
	t.Parallel()
	ops := defaultPrincipalOperations()
	_ = ops.GitUserEmail()
	_, _ = ops.LookupEnv("PATH")
	_ = ops.CurrentIdentity()
	current, err := ops.CurrentUser()
	if err != nil || current == nil || (current.Username == "" && current.Uid == "") {
		t.Fatalf("CurrentUser() = (%+v, %v), want valid user", current, err)
	}
}

func TestExecutorPropagatesCCIEnvIndependentlyOfWorktree(t *testing.T) {
	t.Parallel()
	runInWorktree := func(worktree string, baseEnv []string) []string {
		ops := fakeExecuteOperations(t)
		ops.Getwd = func() (string, error) { return worktree, nil }
		ops.Principal = func() string { return "session:wbs-shared" }
		ops.Environment = func([]string, string, int) []string { return baseEnv }
		var captured []string
		ops.StartChild = func(_ context.Context, _ ExecuteRequest, env []string, _ bool) (func() childResult, error) {
			captured = append([]string(nil), env...)
			return func() childResult { return childResult{} }, nil
		}
		if _, err := (Executor{ops: &ops}).Run(context.Background(), ExecuteRequest{
			Argv:         []string{"git", "status"},
			ProjectsRoot: "/projects",
		}); err != nil {
			t.Fatalf("Run(%s) failed: %v", worktree, err)
		}
		return captured
	}

	first := runInWorktree("/projects/.worktrees/wt-a/repo", []string{"WB_OPERATION_ID=op-1"})
	second := runInWorktree("/projects/.worktrees/wt-b/repo", []string{"WB_OPERATION_ID=op-2"})

	wantDir := filepath.Join("/projects", ".wb", "cci")
	if got := runqueue.LookupEnv(first, "WB_CCI_DIR"); got != wantDir {
		t.Fatalf("first WB_CCI_DIR = %q, want %q", got, wantDir)
	}
	if got := runqueue.LookupEnv(first, "WB_CCI_PRINCIPAL"); got != "session:wbs-shared" {
		t.Fatalf("first WB_CCI_PRINCIPAL = %q", got)
	}
	if got := runqueue.LookupEnv(first, "WB_WORKTREE"); got != "/projects/.worktrees/wt-a/repo" {
		t.Fatalf("first WB_WORKTREE = %q", got)
	}
	if got := runqueue.LookupEnv(second, "WB_CCI_PRINCIPAL"); got != runqueue.LookupEnv(first, "WB_CCI_PRINCIPAL") {
		t.Fatalf("principal differed across worktrees: %q vs %q", runqueue.LookupEnv(first, "WB_CCI_PRINCIPAL"), got)
	}
	if got := runqueue.LookupEnv(second, "WB_WORKTREE"); got != "/projects/.worktrees/wt-b/repo" {
		t.Fatalf("second WB_WORKTREE = %q", got)
	}

	overridden := runInWorktree("/projects/.worktrees/wt-c/repo", []string{
		"WB_OPERATION_ID=op-3",
		"WB_CCI_DIR=/caller/cci",
		"WB_CCI_PRINCIPAL=caller-principal",
	})
	if got := runqueue.LookupEnv(overridden, "WB_CCI_DIR"); got != "/caller/cci" {
		t.Fatalf("caller WB_CCI_DIR overridden: %q", got)
	}
	if got := runqueue.LookupEnv(overridden, "WB_CCI_PRINCIPAL"); got != "caller-principal" {
		t.Fatalf("caller WB_CCI_PRINCIPAL overridden: %q", got)
	}
}
