// Package savedrefs reconciles local-only retirements with exact remote heads.
// Neither a same-name branch nor a closed Work Log is a deletion proof.
package savedrefs

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/sneat-dev/wb/internal/filewrite"
	"github.com/sneat-dev/wb/internal/worktreeclaims"
	"github.com/sneat-dev/wb/internal/worktreelayout"
	"github.com/sneat-dev/wb/internal/worktreeretire"
	"github.com/sneat-dev/wb/internal/worktreesecure"
)

type Tip struct {
	Repository string `json:"repository"`
	Ref        string `json:"ref"`
	SHA        string `json:"sha"`
	Task       string `json:"task"`
	Run        string `json:"run"`
	Claim      string `json:"claim"`
	Base       string `json:"base"`
}

type Row struct {
	Tip
	Owner          string `json:"owner"`
	Outcome        string `json:"outcome"`
	Reason         string `json:"reason"`
	Current        string `json:"current,omitempty"`
	Recovery       string `json:"recovery,omitempty"`
	bound, handoff bool
}

func (r Row) branch() string { return strings.TrimPrefix(r.Ref, "refs/heads/") }

func digest(value any) string {
	raw, _ := json.Marshal(value)
	return fmt.Sprintf("%x", sha256.Sum256(raw))
}

func inventory(home, repo, task string) ([]Row, error) { return list(home, repo, task, os.ReadDir) }
func list(home, repo, task string, read func(string) ([]os.DirEntry, error)) ([]Row, error) {
	root := filepath.Join(home, "reports", "worktree-retire")
	tasks, err := read(root)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	var rows []Row
	for _, dir := range tasks {
		if task != "" && dir.Name() != task || !dir.IsDir() {
			continue
		}
		path := filepath.Join(root, dir.Name())
		files, err := read(path)
		if err != nil {
			return nil, err
		}
		for _, f := range files {
			if !strings.HasSuffix(f.Name(), ".json") || repo != "" && !strings.HasPrefix(f.Name(), strings.ReplaceAll(repo, "/", "-")+".") {
				continue
			}
			t, err := worktreeretire.ReadReport(filepath.Join(path, f.Name()))
			if err != nil {
				return nil, fmt.Errorf("read saved retirement %s: %w", f.Name(), err)
			}
			if t.Preserve != worktreeretire.PreserveSaved || repo != "" && t.Repository != repo {
				continue
			}
			if t.Task != dir.Name() || !worktreelayout.ValidSafeSegment(t.Task) {
				return nil, errors.New("saved retirement task mismatch")
			}
			rows = append(rows, bind(home, t))
		}
	}
	return rows, nil
}

// Match old receipts without run IDs only to a unique sealed terminal. A
// missing or ambiguous identity remains visible but cannot authorize a write.
func bind(home string, t worktreeretire.Transaction) Row {
	r := Row{Tip: Tip{t.Repository, "refs/heads/" + t.Branch, t.SourceSHA, t.Task, t.RunID, t.ClaimID, t.RemoteBase}, Owner: t.RemoteOwner, handoff: t.RemoteOutcome == "handed_off" && t.RemoteOwner != "" && t.HandoffReason != ""}
	effort := t.EffortID
	if effort == "" {
		effort = t.Task
	}
	valid := worktreelayout.ValidSafeSegment
	if !valid(effort) || t.Phase != "complete" {
		return r
	}
	root := filepath.Join(home, "worklogs", effort, "runs")
	runs, _ := os.ReadDir(root)
	for _, run := range runs {
		if !run.IsDir() || t.RunID != "" && run.Name() != t.RunID {
			continue
		}
		files, _ := os.ReadDir(filepath.Join(root, run.Name(), "terminals"))
		for _, file := range files {
			id := strings.TrimSuffix(file.Name(), ".json")
			if !valid(id) || t.ClaimID != "" && id != t.ClaimID {
				continue
			}
			dir, _, err := worktreeclaims.OpenWorkLogRun(home, effort, run.Name(), false, valid)
			if err != nil {
				continue
			}
			term, err := worktreeclaims.ReadWorkLogTerminalAt[worktreeclaims.TerminalRecord](dir, id, valid)
			_ = dir.Close()
			if err != nil || term.Task != t.Task || term.Repository != t.Repository || term.Branch != t.Branch || term.FinalCommit != t.SourceSHA || term.Disposition != "retired" || term.EffortID != effort || term.RunID != run.Name() || term.ClaimID != id || term.Worktree != t.Worktree || t.RemoteBase != "" && t.RemoteBase != term.Base {
				continue
			}
			if r.bound {
				r.bound = false
				return r
			}
			r.Run, r.Claim, r.Base, r.bound = term.RunID, id, term.Base, true
			if r.Owner == "" {
				r.Owner = r.Run
			}
		}
	}
	return r
}

// Uploads are content-addressed. A verified receipt is immutable before
// deletion, and an attempt marker prevents a retry deleting a recreated ref.
type receipt struct {
	Source  string `json:"source"`
	Archive string `json:"archive"`
	Commit  string `json:"commit"`
	Tips    []Tip  `json:"tips"`
}

func record(home, name string, value *receipt, write bool) error {
	dir, err := worktreesecure.OpenAbsoluteDirectoryNoFollow(filepath.Join(home, "reports", "saved-refs"), write)
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	if write {
		return filewrite.WriteJSONImmutableAt(dir, name+".json", value, true, nil)
	}
	return filewrite.ReadJSONAt(dir, name+".json", value)
}
