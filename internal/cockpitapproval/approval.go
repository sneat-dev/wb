// Package cockpitapproval supplies additional fail-closed exact-head fences to
// existing WB lifecycle custody boundaries. It never grants any permission.
package cockpitapproval

import (
	"errors"
	"os"
	"strconv"
)

const prefix = "WB_COCKPIT_APPROVED_"

type Snapshot struct {
	Action, Repository, Branch, Head, Remote, Base, Path, Task string
	Number                                                     int
}

func Environment(s Snapshot) []string {
	return []string{
		prefix + "ACTION=" + s.Action,
		prefix + "REPOSITORY=" + s.Repository,
		prefix + "BRANCH=" + s.Branch,
		prefix + "HEAD=" + s.Head,
		prefix + "REMOTE=" + s.Remote,
		prefix + "BASE=" + s.Base,
		prefix + "PATH=" + s.Path,
		prefix + "TASK=" + s.Task,
		prefix + "NUMBER=" + strconv.Itoa(s.Number),
	}
}

func current() Snapshot {
	number, _ := strconv.Atoi(os.Getenv(prefix + "NUMBER"))
	return Snapshot{
		Action: os.Getenv(prefix + "ACTION"), Repository: os.Getenv(prefix + "REPOSITORY"),
		Branch: os.Getenv(prefix + "BRANCH"), Head: os.Getenv(prefix + "HEAD"),
		Remote: os.Getenv(prefix + "REMOTE"), Base: os.Getenv(prefix + "BASE"),
		Path: os.Getenv(prefix + "PATH"), Task: os.Getenv(prefix + "TASK"), Number: number,
	}
}

func retirement(s Snapshot) bool { return s.Action == "worktree.retire" || s.Action == "branch.delete" }

// Ref runs at the existing CAS deletion boundary, after ownership/eligibility
// rechecks. Every deletion must still name precisely the approved ref and SHA.
func Ref(branch, head string, remote bool) error { return checkRef(current(), branch, head, remote) }
func checkRef(s Snapshot, branch, head string, remote bool) error {
	if !retirement(s) {
		return nil
	}
	expected := s.Head
	if remote {
		expected = s.Remote
	}
	if branch != s.Branch || head == "" || head != expected {
		return errors.New("the Cockpit approval changed: exact branch or head differs; obtain a new preview")
	}
	return nil
}

// SelectsBareBranch distinguishes a typed branch approval from the CLI's
// usual task-or-branch name resolution.
func SelectsBareBranch(name string) bool {
	s := current()
	return s.Action == "branch.delete" && name == s.Branch
}

// RetirementTarget checks the freshly resolved target at the mutation boundary.
// The retirement CLI can resolve the same name as a task, a checkout or a bare
// branch. Its resolution must preserve the kind and location the user approved.
func RetirementTarget(action, repository, path, task string) error {
	s := current()
	if !retirement(s) {
		return nil
	}
	if action != s.Action || repository != s.Repository || path == "" || path != s.Path {
		return errors.New("the Cockpit approval does not include this retirement target")
	}
	if action == "worktree.retire" && (task == "" || task != s.Task) {
		return errors.New("the Cockpit approval does not include this worktree task")
	}
	return nil
}

// PullRequest is checked by every authoritative PR read used during landing.
// WB's provider mutation already sends its observed immutable head as a CAS.
func PullRequest(repository string, number int, branch, head, base string, merged bool) error {
	return checkPR(current(), repository, number, branch, head, base, merged)
}
func checkPR(s Snapshot, repository string, number int, branch, head, base string, merged bool) error {
	if s.Action != "pr.land" {
		return nil
	}
	if repository != s.Repository || number != s.Number {
		return nil
	}
	if head != s.Head || branch != s.Branch || (!merged && base != s.Base) {
		return errors.New("the Cockpit approval changed: pull request head or target differs; obtain a new preview")
	}
	return nil
}
