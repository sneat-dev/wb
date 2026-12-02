// Package cockpitaction binds browser-approved dispositions to exact, signed
// snapshots. Its payload is held by the existing durable operation queue.
package cockpitaction

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	cockpitfleet "github.com/sneat-dev/wb/internal/cockpit/fleet"
	"github.com/sneat-dev/wb/internal/cockpitapproval"
	"github.com/sneat-dev/wb/internal/githubchecks"
	"github.com/sneat-dev/wb/internal/githubobserver"
	"github.com/sneat-dev/wb/internal/process"
)

// Snapshot is the immutable identity approved by the operator.
type Snapshot struct {
	Kind, ID, Repository, Branch, Path, Task string
	Number                                   int
	Canonical                                bool
	Head, LocalHead, RemoteHead, Base, State string
}

// Payload contains no credential and accepts no user-supplied command.
type Payload struct {
	Action                     string
	Target                     Snapshot
	Comment, Root, Worker, Key string
	Expires                    time.Time
}

// Ports keeps unit tests entirely away from real GitHub and fleet mutations.
type Ports struct {
	Read   func(context.Context, string, string, ...string) (string, error)
	PR     func(context.Context, string, string) (githubchecks.PullRequestView, error)
	Run    func(context.Context, string, string, []string, io.Writer, io.Writer) error
	Remote func(context.Context, string, string) (string, error)
	Now    func() time.Time
}

func DefaultPorts() Ports { return defaultPorts(githubobserver.Get) }
func defaultPorts(get func(context.Context, githubobserver.GetRequest) (githubobserver.Response, error)) Ports {
	return Ports{
		Read: func(ctx context.Context, dir, name string, args ...string) (string, error) {
			if name != "git" {
				return "", errors.New("only local Git reads are allowed")
			}
			body, e := cockpitfleet.ReadLocalGit(ctx, nil, "git", dir, args...)
			return strings.TrimSpace(string(body)), e
		},
		PR: githubchecks.ReadPullRequest,
		Remote: func(ctx context.Context, repo, branch string) (string, error) {
			// A missing ref and an inaccessible private repository can both return
			// 404. Only an authoritative listing can establish that a ref is absent.
			endpoint := "repos/" + repo + "/git/matching-refs/heads/" + url.PathEscape(branch)
			response, err := get(ctx, githubobserver.GetRequest{Repository: repo, Target: branch, Endpoint: endpoint, FreshWindow: 0})
			if err != nil || response.StatusCode != http.StatusOK || response.Headers["link"] != "" {
				return "", errors.New("remote ref could not be established")
			}
			var refs []struct {
				Ref    string `json:"ref"`
				Object struct {
					SHA string `json:"sha"`
				} `json:"object"`
			}
			if json.Unmarshal(response.Body, &refs) != nil || refs == nil {
				return "", errors.New("remote ref response invalid")
			}
			wanted := "refs/heads/" + branch
			for _, ref := range refs {
				if !strings.HasPrefix(ref.Ref, wanted) || len(ref.Object.SHA) != 40 || strings.Trim(ref.Object.SHA, "0123456789abcdef") != "" {
					return "", errors.New("remote ref response invalid")
				}
				if ref.Ref == wanted {
					return ref.Object.SHA, nil
				}
			}
			return "", nil
		},
		Run: func(ctx context.Context, dir, name string, args []string, out, errOut io.Writer) error {
			c := process.CommandContext(ctx, name, args...)
			c.Dir = dir
			c.Stdout = out
			c.Stderr = errOut
			c.Env = make([]string, 0, len(os.Environ())+8)
			for _, entry := range os.Environ() {
				if !strings.HasPrefix(entry, "WB_COCKPIT_APPROVED_") {
					c.Env = append(c.Env, entry)
				}
			}
			if approved, ok := ctx.Value(approvalEnvironment{}).([]string); ok {
				c.Env = append(c.Env, approved...)
			}
			return c.Run()
		},
		Now: time.Now,
	}
}
func validIdentity(s Snapshot) bool {
	return (s.Kind == "worktree" || s.Kind == "branch" || s.Kind == "pull_request") && filepath.IsAbs(s.Path) && s.ID != "" && len(strings.Split(s.Repository, "/")) == 2 && !strings.HasPrefix(s.Branch, "-") && s.Branch != ""
}

// Observe requires a clean checkout and takes fresh local and remote ref reads.
// A branch or provider head change invalidates the operator's preview.
func Observe(ctx context.Context, s Snapshot, p Ports) (Snapshot, error) {
	if !validIdentity(s) {
		return Snapshot{}, errors.New("invalid target identity")
	}
	status, e := p.Read(ctx, s.Path, "git", "status", "--porcelain=v1", "--untracked-files=all")
	if e != nil || status != "" {
		return Snapshot{}, errors.New("target must be clean; retain dirty work for review")
	}
	head, e := p.Read(ctx, s.Path, "git", "rev-parse", "--verify", "refs/heads/"+s.Branch)
	if e != nil {
		return Snapshot{}, errors.New("local branch is unavailable")
	}
	if s.Kind == "branch" {
		registered, err := p.Read(ctx, s.Path, "git", "worktree", "list", "--porcelain")
		if err != nil {
			return Snapshot{}, errors.New("cannot establish branch checkout ownership")
		}
		for _, line := range strings.Split(registered, "\n") {
			if line == "branch refs/heads/"+s.Branch {
				return Snapshot{}, errors.New("branch is checked out; select its worktree for retirement")
			}
		}
	}
	s.LocalHead = head
	s.Head = head
	if s.Kind == "worktree" {
		branch, e := p.Read(ctx, s.Path, "git", "symbolic-ref", "--short", "HEAD")
		if e != nil || branch != s.Branch {
			return Snapshot{}, errors.New("worktree branch changed")
		}
	}
	remote, e := p.Remote(ctx, s.Repository, s.Branch)
	if e != nil {
		return Snapshot{}, errors.New("cannot establish current remote branch")
	}
	s.RemoteHead = remote
	if s.Kind == "pull_request" {
		if s.Number < 1 {
			return Snapshot{}, errors.New("invalid pull request")
		}
		view, e := p.PR(ctx, s.Repository, strconv.Itoa(s.Number))
		if e != nil {
			return Snapshot{}, errors.New("cannot establish current provider head")
		}
		if view.Head.Ref != s.Branch || view.Head.SHA == "" || view.Base.Repo == nil || view.Base.Repo.FullName != s.Repository {
			return Snapshot{}, errors.New("provider identity differs from selected target")
		}
		s.Head = view.Head.SHA
		s.Base = view.Base.Ref + "@" + view.Base.SHA
		s.State = view.State
		if view.Merged {
			s.State = "merged"
		}
	}
	return s, nil
}

// ValidateAction permits only the explicitly selected kind and bounded comment.
func ValidateAction(action string, s Snapshot, comment string) error {
	switch action {
	case "review.run":
		if comment != "" {
			return errors.New("review takes no comment")
		}
		return nil
	case "worktree.retire":
		if s.Kind != "worktree" || s.Canonical || s.Task == "" {
			return errors.New("only a managed local task worktree can be retired")
		}
	case "branch.delete":
		if s.Kind != "branch" {
			return errors.New("select a local branch")
		}
	case "pr.land", "pr.close", "pr.comment":
		if s.Kind != "pull_request" || s.Number < 1 {
			return errors.New("select an exact pull request")
		}
		if action != "pr.comment" && s.State != "open" {
			return errors.New("pull request is no longer open")
		}
	default:
		return errors.New("unknown action")
	}
	if action == "pr.comment" {
		if strings.TrimSpace(comment) == "" || len(comment) > 4000 {
			return errors.New("comment must contain 1 to 4000 bytes")
		}
	} else if comment != "" {
		return errors.New("this action takes no comment")
	}
	return nil
}

// Sign binds every byte of the approved action to the existing owner credential.
func Sign(p Payload, private []byte) (string, error) {
	if len(private) != ed25519.PrivateKeySize {
		return "", errors.New("signing key unavailable")
	}
	body, e := json.Marshal(p)
	if e != nil {
		return "", e
	}
	signature := ed25519.Sign(private, body)
	return base64.RawURLEncoding.EncodeToString(body) + "." + base64.RawURLEncoding.EncodeToString(signature), nil
}
func Verify(raw string, public []byte, now time.Time) (Payload, error) {
	var p Payload
	if len(raw) > 24000 || len(public) != ed25519.PublicKeySize {
		return p, errors.New("invalid signed action")
	}
	data, sig, ok := strings.Cut(raw, ".")
	if !ok {
		return p, errors.New("invalid signed action")
	}
	body, e := base64.RawURLEncoding.DecodeString(data)
	if e != nil {
		return p, errors.New("invalid signed action")
	}
	signature, e := base64.RawURLEncoding.DecodeString(sig)
	if e != nil || !ed25519.Verify(public, body, signature) {
		return p, errors.New("invalid signed action")
	}
	if json.Unmarshal(body, &p) != nil || !p.Expires.After(now) || !validIdentity(p.Target) || p.Root == "" || p.Worker == "" || p.Key == "" {
		return Payload{}, errors.New("action expired or invalid")
	}
	return p, nil
}

// Execute rechecks approved refs on the assigned worker immediately before the
// typed disposition. WB lifecycle commands retain all their own locks, fresh
// target checks, archive receipts and exact-ref deletion guards.
type approvalEnvironment struct{}

func Execute(ctx context.Context, p Payload, executable string, ports Ports, out, errOut io.Writer) error {
	if !p.Expires.After(ports.Now()) {
		return errors.New("action expired; obtain a new preview")
	}
	fresh, e := Observe(ctx, p.Target, ports)
	if e != nil {
		return e
	}
	if fresh != p.Target {
		return errors.New("target changed after preview; no action executed")
	}
	if e = ValidateAction(p.Action, fresh, p.Comment); e != nil {
		return e
	}
	ctx = context.WithValue(ctx, approvalEnvironment{}, cockpitapproval.Environment(cockpitapproval.Snapshot{Action: p.Action, Repository: fresh.Repository, Branch: fresh.Branch, Head: fresh.LocalHead, Remote: fresh.RemoteHead, Base: fresh.Base, Number: fresh.Number}))
	if p.Action == "pr.land" {
		ctx = context.WithValue(ctx, approvalEnvironment{}, cockpitapproval.Environment(cockpitapproval.Snapshot{Action: p.Action, Repository: fresh.Repository, Branch: fresh.Branch, Head: fresh.Head, Base: fresh.Base, Number: fresh.Number}))
	}
	argv := []string{"--projects-root", p.Root, "--filter", fresh.Repository}
	switch p.Action {
	case "pr.land":
		argv = append(argv, "pr", "land", fmt.Sprintf("%s#%d", fresh.Repository, fresh.Number), "--no-update-branch", "--no-auto-merge", "--format", "json")
	case "worktree.retire":
		argv = append(argv, "worktree", "retire", fresh.Task, "--apply", "--remote", "--format", "json")
	case "branch.delete":
		argv = append(argv, "worktree", "retire", fresh.Branch, "--repo", fresh.Repository, "--apply", "--remote", "--format", "json")
	case "pr.close":
		return ports.Run(ctx, fresh.Path, "gh", []string{"api", "--method", "PATCH", fmt.Sprintf("repos/%s/pulls/%d", fresh.Repository, fresh.Number), "-f", "state=closed"}, out, errOut)
	case "pr.comment":
		return ports.Run(ctx, fresh.Path, "gh", []string{"api", "--method", "POST", fmt.Sprintf("repos/%s/issues/%d/comments", fresh.Repository, fresh.Number), "-f", "body=" + p.Comment}, out, errOut)
	default:
		return errors.New("this action is not a disposition")
	}
	return ports.Run(ctx, fresh.Path, executable, argv, out, errOut)
}

// ApplySigned receives its public key and immutable payload through the existing
// authenticated worker assignment. This is not a standalone authorization API:
// the queue controls both arguments and a worker operation must already exist.
func ApplySigned(ctx context.Context, publicKey, signed, executable string, out, errOut io.Writer) error {
	return applySigned(ctx, publicKey, signed, executable, DefaultPorts(), out, errOut)
}
func applySigned(ctx context.Context, publicKey, signed, executable string, ports Ports, out, errOut io.Writer) (err error) {
	action := ""
	label, task, receiptSummary := "", "", ""
	defer func() {
		state := "completed"
		summary := receiptSummary
		if summary == "" {
			summary = "Action did not produce a verified receipt."
		}
		message := ""
		if err != nil {
			state = "failed"
			summary = "Action did not complete; inspect the local operation before retrying."
			message = err.Error()
		}
		_ = json.NewEncoder(out).Encode(struct {
			Action  string `json:"action"`
			State   string `json:"state"`
			Summary string `json:"summary"`
			Error   string `json:"error,omitempty"`
			Label   string `json:"label,omitempty"`
			Task    string `json:"task,omitempty"`
		}{action, state, summary, message, label, task})
	}()

	if os.Getenv("WB_OPERATION_ID") == "" {
		return errors.New("a governed worker operation is required")
	}
	public, e := base64.RawURLEncoding.DecodeString(publicKey)
	if e != nil {
		return errors.New("invalid public verification key")
	}
	p, e := Verify(signed, public, ports.Now())
	if e != nil {
		return e
	}
	action = p.Action
	label = p.Target.Branch
	task = p.Target.Task
	if task != "" {
		label = task + " · " + label
	}
	var captured boundedOutput
	err = Execute(ctx, p, executable, ports, &captured, errOut)
	receiptSummary = actionSummary(p, captured.Bytes(), err == nil)
	return err
}

// boundedOutput retains only a small private prefix while draining the child.
// Raw output never becomes a web response.
type boundedOutput struct{ bytes.Buffer }

func (b *boundedOutput) Write(p []byte) (int, error) {
	n := len(p)
	remaining := (64 << 10) - b.Len()
	if remaining > 0 {
		if len(p) > remaining {
			p = p[:remaining]
		}
		_, _ = b.Buffer.Write(p)
	}
	return n, nil
}
func actionSummary(p Payload, body []byte, succeeded bool) string {
	identity := p.Target.Repository + " · " + p.Target.Branch
	if p.Target.Number > 0 {
		identity = fmt.Sprintf("%s#%d", p.Target.Repository, p.Target.Number)
	}
	summary := p.Action + " " + identity + " at " + p.Target.Head + ". "
	if !succeeded {
		summary += "WB/provider refused or interrupted the action; inspect its private operation record."
	} else {
		summary += "Guarded command completed."
	}
	var result struct {
		Outcome  string `json:"outcome"`
		Refusal  string `json:"refusal_code"`
		MergeSHA string `json:"merge_sha"`
		Report   string `json:"report_path"`
		State    string `json:"state"`
		ID       int64  `json:"id"`
	}
	if json.Unmarshal(body, &result) != nil {
		return summary + " Receipt details unavailable; inspect the local operation record."
	}
	if len(result.MergeSHA) == 40 && strings.Trim(result.MergeSHA, "0123456789abcdef") == "" {
		summary += " Merge commit " + result.MergeSHA + "."
	}
	if result.Report != "" && filepath.IsAbs(result.Report) && len(result.Report) < 1024 {
		summary += " Audit report: " + result.Report
	}
	if result.Refusal != "" && len(result.Refusal) < 100 && strings.Trim(result.Refusal, "abcdefghijklmnopqrstuvwxyz0123456789-") == "" {
		summary += " Refusal: " + result.Refusal
	}
	if p.Action == "pr.close" && result.State == "closed" {
		summary += " Provider confirmed closed."
	}
	if p.Action == "pr.comment" && result.ID > 0 {
		summary += fmt.Sprintf(" Provider comment receipt %d.", result.ID)
	}
	return summary
}
