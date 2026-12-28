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
	LocalSHA   string `json:"local_sha,omitempty"`
}

type Row struct {
	Tip
	Owner                string `json:"owner"`
	Outcome              string `json:"outcome"`
	Reason               string `json:"reason"`
	Current              string `json:"current,omitempty"`
	Recovery             string `json:"recovery,omitempty"`
	HandoffID            string `json:"handoff_id,omitempty"`
	handoffReceipt       worktreeretire.ReportSnapshot
	Generation           int `json:"generation,omitempty"`
	bound, handoff, held bool
}

func (r Row) branch() string { return strings.TrimPrefix(r.Ref, "refs/heads/") }

func digest(value any) string {
	raw, _ := json.Marshal(value)
	return fmt.Sprintf("%x", sha256.Sum256(raw))
}

func inventory(home, repo, task string) ([]Row, error) {
	filter := ""
	if repo == "" {
		filter = task
	}
	rows, err := list(home, repo, filter, os.ReadDir)
	held := map[string]bool{}
	for _, r := range rows {
		if r.handoff {
			held[r.Repository+" "+r.Ref] = true
		}
	}
	selected := rows[:0]
	for _, r := range rows {
		if task == "" || r.Task == task {
			r.held = held[r.Repository+" "+r.Ref]
			selected = append(selected, r)
		}
	}
	return selected, err
}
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
			if !strings.HasSuffix(f.Name(), ".json") || repo != "" && !strings.HasPrefix(strings.ToLower(f.Name()), strings.ReplaceAll(strings.ToLower(repo), "/", "-")+".") {
				continue
			}
			snapshot, err := worktreeretire.ReadReportSnapshot(filepath.Join(path, f.Name()))
			t := snapshot.Transaction
			if err != nil {
				return nil, fmt.Errorf("read saved retirement %s: %w", f.Name(), err)
			}
			if t.Preserve == worktreeretire.PreserveSaved && repo != "" && t.Repository != repo && strings.EqualFold(t.Repository, repo) {
				return nil, fmt.Errorf("repository case mismatch, use --repo %s", t.Repository)
			}
			if t.Preserve != worktreeretire.PreserveSaved || repo != "" && t.Repository != repo {
				continue
			}
			if t.Task != dir.Name() || !worktreelayout.ValidSafeSegment(t.Task) {
				return nil, errors.New("saved retirement task mismatch")
			}
			row := bind(home, t)
			if row.handoff {
				released, err := worktreeretire.HandoffReleased(home, snapshot, false)
				if err != nil {
					return nil, err
				}
				row.handoff = !released
				if !released {
					row.HandoffID = snapshot.SHA256
					row.handoffReceipt = snapshot
				}
			}
			rows = append(rows, row)
		}
	}
	return rows, nil
}

// Match old receipts without run IDs only to a unique sealed terminal. A
// missing or ambiguous identity remains visible but cannot authorize a write.
func bind(home string, t worktreeretire.Transaction) Row {
	r := Row{Tip: Tip{t.Repository, "refs/heads/" + t.Branch, t.SourceSHA, t.Task, t.RunID, t.ClaimID, t.RemoteBase, ""}, Owner: t.RemoteOwner, handoff: t.RemoteOutcome == "handed_off" && t.RemoteOwner != "" && t.HandoffReason != ""}
	// Only the task's own proof can establish its observed remote SHA.
	observed := t.OriginalRemoteSHA
	if t.SavedProofRef == r.Ref {
		observed = t.SavedProofSHA
	}
	if observed != "" && observed != t.SourceSHA {
		r.LocalSHA, r.SHA = t.SourceSHA, observed
	}
	effort := t.EffortID
	if effort == "" {
		effort = t.Task
	}
	valid := worktreelayout.ValidSafeSegment
	if !valid(effort) || t.Phase != "complete" && t.Phase != "removing_local" {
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
	Restore bool   `json:"restore,omitempty"`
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
		return filewrite.WriteJSONImmutableAt(dir, name+".json", value, !strings.HasPrefix(name, "attempt-"), nil)
	}
	return filewrite.ReadJSONAt(dir, name+".json", value)
}

// Reserve a new generation before each remote transaction. A lost response,
// rejected atomic batch or restore must never replay a previous authorization.
func (r Row) attempt() string { return fmt.Sprintf("attempt-%s-%d", digest(r.Tip), r.Generation) }

func (r *Row) reconcile(home string, automatic bool) error {
	var prior receipt
	for {
		var next receipt
		err := record(home, r.attempt(), &next, false)
		if errors.Is(err, os.ErrNotExist) {
			break
		}
		if err != nil {
			return err
		}
		prior = next
		r.Generation++
	}
	if r.Generation == 0 {
		return nil
	}
	r.Recovery = prior.Commit
	if r.Outcome == "absent" && !prior.Restore {
		r.Outcome, r.Reason = "landed", "leased retirement observed"
		if prior.Archive != "" {
			r.Outcome = "archived"
		}
	}
	if r.Outcome == "candidate" && automatic {
		r.Outcome, r.Reason = "blocked", "prior attempt or restore, review a new plan"
	}
	return nil
}
