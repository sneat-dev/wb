package savedrefs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"

	"github.com/sneat-dev/wb/internal/githubobserver"
	"github.com/sneat-dev/wb/internal/remoterun"
	"github.com/sneat-dev/wb/internal/remotestate"
	"github.com/sneat-dev/wb/internal/worktreeproof"
	"github.com/sneat-dev/wb/internal/worktrees"
)

type evidence struct {
	heads, holds, tasks map[string]string
	base                string
}

type apiRead func(context.Context, string, ...string) ([]byte, error)
type branch struct {
	Name      string
	Protected *bool
	Commit    struct{ SHA string }
}
type endpoint struct{ Ref string }
type pull struct{ Head, Base endpoint }

// gh api --paginate follows Link and prints one JSON array per page.
// Keep live, host-pinned reads on older clients as well.
func inventoryPages[T any](ctx context.Context, api apiRead, path string) ([][]T, error) {
	body, err := api(ctx, "", "api", "--hostname", "github.com", path, "--paginate")
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	var pages [][]T
	for {
		var page []T
		err = dec.Decode(&page)
		if errors.Is(err, io.EOF) && len(pages) > 0 {
			return pages, nil
		}
		if err != nil || page == nil {
			return nil, errors.New("invalid or missing GitHub inventory page")
		}
		pages = append(pages, page)
	}
}

func discover(ctx context.Context, repo string, api apiRead) (evidence, error) {
	e := evidence{heads: map[string]string{}, holds: map[string]string{}, tasks: map[string]string{}}
	path := "repos/" + repo
	var meta struct {
		FullName string `json:"full_name"`
		Default  string `json:"default_branch"`
		Fork     *bool
	}
	body, err := api(ctx, "", "api", "--hostname", "github.com", path)
	if err != nil || json.Unmarshal(body, &meta) != nil || meta.FullName != repo || meta.Default == "" || meta.Fork == nil || *meta.Fork {
		return e, errors.New("source must be an exact non-fork GitHub repository")
	}

	branches, err := inventoryPages[branch](ctx, api, path+"/branches?per_page=100")
	if err != nil {
		return e, err
	}
	for _, page := range branches {
		for _, b := range page {
			if b.Name == "" || b.Protected == nil || !worktreeproof.IsGitObjectID(b.Commit.SHA) || e.heads[b.Name] != "" {
				return e, errors.New("incomplete or inconsistent branch inventory")
			}
			e.heads[b.Name] = b.Commit.SHA
			if *b.Protected {
				e.holds[b.Name] = "protected branch"
			}
		}
	}
	if e.heads[meta.Default] == "" {
		return e, errors.New("default branch missing from inventory")
	}
	pulls, err := inventoryPages[pull](ctx, api, path+"/pulls?state=open&per_page=100")
	if err != nil {
		return e, errors.New("open PR inventory unavailable")
	}
	for _, page := range pulls {
		for _, p := range page {
			if p.Head.Ref == "" || p.Base.Ref == "" {
				return e, errors.New("open PR without head or base")
			}
			e.holds[p.Head.Ref] = "open PR head"
			e.holds[p.Base.Ref] = "open PR base"
		}
	}
	e.base = meta.Default
	return e, nil
}

func (e evidence) peers(s remotestate.StatusSnapshot, repo string, now time.Time) error {
	if len(s.Machines) == 0 {
		return errors.New("publish current WB machine snapshots before retiring refs")
	}
	for _, m := range s.Machines {
		age := now.Sub(m.Snapshot.PublishedAt)
		if m.Error != "" || age < 0 || age > 15*time.Minute || m.Snapshot.Machine == "" {
			return errors.New("refresh stale or unknown WB machine evidence before retiring refs")
		}
		for _, wt := range m.Snapshot.Worktrees {
			if strings.EqualFold(wt.Repository, repo) {
				if wt.Base == "" || wt.Branch == "" {
					return errors.New("peer worktree has no branch or base evidence")
				}
				e.holds[wt.Branch] = "peer checkout " + wt.Task
				e.holds[wt.Base] = "peer base for " + wt.Task
			}
		}
	}
	for _, c := range s.Claims {
		if c.Error != "" || c.Claim.Task == "" || c.Claim.Machine == "" {
			return errors.New("unknown peer claim")
		}
		e.tasks[c.Claim.Task] = "peer claim on " + c.Claim.Machine
	}
	return nil
}

func (e evidence) local(root, repo string, g gitRun, claims []worktrees.ActiveClaimSummary) error {
	for _, c := range claims {
		if strings.EqualFold(c.Repository, repo) {
			e.tasks[c.Task] = "active local claim"
			e.holds[c.Branch] = "local claim " + c.Task
			e.holds[c.Base] = "local base for " + c.Task
		}
	}
	dir, err := worktrees.CanonicalRepositoryPath(root, repo)
	if err != nil {
		return err
	}
	for _, args := range [][]string{{"remote", "get-url", "--all", "origin"}, {"remote", "get-url", "--push", "--all", "origin"}} {
		url, err := g(dir, "", args...)
		url = strings.TrimSuffix(url, ".git")
		if err != nil || url != "git@github.com:"+repo && url != "https://github.com/"+repo && url != "ssh://git@github.com/"+repo {
			return errors.New("source fetch and push must both name the exact GitHub repository")
		}
	}
	local, err := g(dir, "", "for-each-ref", "--format=%(refname) %(upstream)", "refs/heads")
	if err != nil {
		return err
	}
	for _, ref := range strings.Fields(local) {
		e.holds[strings.TrimPrefix(strings.TrimPrefix(ref, "refs/heads/"), "refs/remotes/origin/")] = "local branch or upstream"
	}
	trees, err := g(dir, "", "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return err
	}
	for _, field := range strings.Split(trees, "\x00") {
		if b, ok := strings.CutPrefix(field, "branch refs/heads/"); ok {
			e.holds[b] = "linked checkout"
		}
		if path, ok := strings.CutPrefix(field, "worktree "); ok && filepath.Clean(path) != dir {
			m, err := worktrees.ReadManifest(path)
			if err != nil || m.Base == "" {
				return fmt.Errorf("linked checkout lacks verified base evidence: %s", path)
			}
			e.holds[m.Base] = "dependent worktree"
		}
	}
	return nil
}

func observe(ctx context.Context, root, repo string, g gitRun) (evidence, error) {
	service := remoterun.New(remoterun.DefaultDependencies(providerError))
	return readEvidence(ctx, root, repo, g, service.Load, worktrees.ListActiveClaimSummaries)
}
func providerError(_ int, message string) error { return errors.New(message) }

func readEvidence(ctx context.Context, root, repo string, g gitRun, load func(string) (remotestate.Config, remotestate.Provider, error), active func(string, string) ([]worktrees.ActiveClaimSummary, error)) (evidence, error) {
	e, err := discover(ctx, repo, githubobserver.Read)
	if err != nil {
		return e, err
	}
	claims, err := active(root, repo)
	if err != nil {
		return e, err
	}
	if err = e.local(root, repo, g, claims); err != nil {
		return e, err
	}
	_, provider, err := load(root)
	if err != nil {
		return e, err
	}
	if !remotestate.SupportsClaims(provider) {
		return e, errors.New("WB provider lacks task claim evidence")
	}
	status, err := remotestate.ReadStatus(ctx, provider)
	if err != nil {
		return e, err
	}
	return e, e.peers(status, repo, time.Now())
}
