package worktreeclaims

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/sneat-dev/wb/internal/filewrite"
)

const PullRequestBindingSuffix = ".pull_request.json"

type ClaimPullRequestBinding struct {
	Repository  string    `json:"repository"`
	PullRequest int       `json:"pull_request,omitempty"`
	URL         string    `json:"url"`
	RecordedAt  time.Time `json:"recorded_at"`
}
type RegisteredPullRequestBinding struct {
	Task        string
	ClaimID     string
	Repository  string
	PullRequest int
	URL         string
	RecordedAt  time.Time
}
type ActiveClaim struct {
	Task, ClaimID, Path string
}
type BindingPorts struct {
	Root       func(string) (string, error)
	Active     func(string, string) (ActiveClaim, error)
	Homes      func(string) ([]string, error)
	Walk       func(string, func(*os.File, string, string)) error
	ReadJSONAt func(*os.File, string, any) error
}

func (p BindingPorts) RecordClaimPullRequestBinding(projectsRoot, worktree string, binding ClaimPullRequestBinding) (task, claimID string, err error) {
	home, err := p.Root(projectsRoot)
	if err != nil {
		return "", "", err
	}
	claim, err := p.Active(home, worktree)
	if err != nil {
		return "", "", fmt.Errorf("resolve active work-log claim for %s: %w", worktree, err)
	}
	if err := ValidatePullRequestBindingFields(binding); err != nil {
		return "", "", err
	}
	if binding.RecordedAt.IsZero() {
		binding.RecordedAt = time.Now().UTC()
	} else {
		binding.RecordedAt = binding.RecordedAt.UTC()
	}
	encoded, err := json.MarshalIndent(binding, "", "  ")
	if err != nil {
		return "", "", fmt.Errorf("encode task-to-pull-request binding: %w", err)
	}
	sidecar := strings.TrimSuffix(claim.Path, ".json") + PullRequestBindingSuffix
	if err := writeBindingAtomic(sidecar, append(encoded, '\n'), bindingWriteInjector); err != nil {
		return "", "", fmt.Errorf("record task-to-pull-request binding: %w", err)
	}
	return claim.Task, claim.ClaimID, nil
}

// bindingWriteInjector lets a test fail one step of the binding write; nil in
// production.
var bindingWriteInjector *filewrite.Injector

// writeBindingAtomic publishes the sidecar through temp file, fsync, rename and
// directory fsync, so a crash leaves the old state or a complete record, never
// an empty or partial file (sneat-dev/wb#1035).
func writeBindingAtomic(sidecar string, content []byte, inj *filewrite.Injector) error {
	directory, err := os.Open(filepath.Dir(sidecar))
	if err != nil {
		return err
	}
	defer func() { _ = directory.Close() }()
	return filewrite.WriteBytesAtomicAtInjected(directory, filepath.Base(sidecar), content, 0o600, inj)
}
func (p BindingPorts) ListRegisteredPullRequestBindings(projectsRoot string) ([]RegisteredPullRequestBinding, error) {
	homes, err := p.Homes(projectsRoot)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(homes))
	result := make([]RegisteredPullRequestBinding, 0)
	for _, path := range homes {
		home := filepath.Clean(path)
		if seen[home] {
			continue
		}
		seen[home] = true
		bindings, err := p.ListRegisteredPullRequestBindingsInHome(home)
		if err != nil {
			return nil, err
		}
		result = append(result, bindings...)
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].Repository != result[j].Repository {
			return result[i].Repository < result[j].Repository
		}
		if result[i].Task != result[j].Task {
			return result[i].Task < result[j].Task
		}
		return result[i].ClaimID < result[j].ClaimID
	})
	return result, nil
}
func (p BindingPorts) ListRegisteredPullRequestBindingsInHome(home string) ([]RegisteredPullRequestBinding, error) {
	result := make([]RegisteredPullRequestBinding, 0)
	err := p.Walk(home, func(claims *os.File, claimID, task string) {
		var binding ClaimPullRequestBinding
		if p.ReadJSONAt(claims, claimID+PullRequestBindingSuffix, &binding) != nil {
			return
		}
		result = append(result, RegisteredPullRequestBinding{
			Task: task, ClaimID: claimID, Repository: binding.Repository,
			PullRequest: binding.PullRequest, URL: binding.URL, RecordedAt: binding.RecordedAt,
		})
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// ValidatePullRequestBindingFields refuses a binding no reader could accept:
// one without a repository, a positive pull-request number, and a URL that
// ends in that pull request's number. The writer checks it before persisting so a
// corrupt sidecar is never written (sneat-dev/wb#1007).
func ValidatePullRequestBindingFields(binding ClaimPullRequestBinding) error {
	if strings.TrimSpace(binding.Repository) == "" || binding.PullRequest <= 0 ||
		!strings.HasSuffix(strings.TrimSpace(binding.URL), "/pull/"+strconv.Itoa(binding.PullRequest)) {
		return fmt.Errorf("refusing to record pull request binding with repository %q, number %d, URL %q", binding.Repository, binding.PullRequest, binding.URL)
	}
	return nil
}

// ValidatePullRequestBindingEntryShape refuses a sidecar name that is unsafe or
// has no listed sibling claim, without reading anything.
func ValidatePullRequestBindingEntryShape(name string, claimFiles map[string]bool) error {
	claimID := strings.TrimSuffix(name, PullRequestBindingSuffix)
	if name != claimID+PullRequestBindingSuffix || !ValidClaimID(claimID) || !claimFiles[claimID+".json"] {
		return fmt.Errorf("orphaned or unsafe pull request binding %q", name)
	}
	return nil
}

// ValidatePullRequestBindingEntry proves that name, listed in a claims
// directory whose entries are claimFiles, is the registered pull request
// sidecar of a listed sibling claim, read below the held descriptor.
func ValidatePullRequestBindingEntry(claims *os.File, name string, claimFiles map[string]bool, readJSON func(*os.File, string, any) error) error {
	if err := ValidatePullRequestBindingEntryShape(name, claimFiles); err != nil || readJSON == nil {
		return fmt.Errorf("orphaned or unsafe pull request binding %q", name)
	}
	claimID := strings.TrimSuffix(name, PullRequestBindingSuffix)
	return readValidatedClaimPullRequestBinding(claims, claimID, readJSON)
}

// readValidatedClaimPullRequestBinding reads only below the caller's held
// claims descriptor and proves that owned metadata belongs to its sibling.
func readValidatedClaimPullRequestBinding(claims *os.File, claimID string, readJSON func(*os.File, string, any) error) error {
	var boundClaim Claim
	if err := readJSON(claims, claimID+".json", &boundClaim); err != nil {
		return err
	}
	if boundClaim.ClaimID != claimID {
		return fmt.Errorf("invalid pull request binding for claim %s", claimID)
	}
	_, found, err := ReadValidatedPullRequestBinding(claims, boundClaim, readJSON)
	if err != nil {
		return err
	}
	if !found {
		return os.ErrNotExist
	}
	return nil
}

// ReadValidatedPullRequestBinding reads and validates a claim's optional pull
// request binding sidecar below the caller's held claims descriptor.
func ReadValidatedPullRequestBinding(claims *os.File, claim Claim, readJSON func(*os.File, string, any) error) (ClaimPullRequestBinding, bool, error) {
	var binding ClaimPullRequestBinding
	if err := readJSON(claims, claim.ClaimID+PullRequestBindingSuffix, &binding); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return ClaimPullRequestBinding{}, false, nil
		}
		return ClaimPullRequestBinding{}, false, err
	}
	if binding.Repository != claim.Repository || ValidatePullRequestBindingFields(binding) != nil || binding.RecordedAt.IsZero() {
		return ClaimPullRequestBinding{}, false, fmt.Errorf("invalid pull request binding for claim %s", claim.ClaimID)
	}
	return binding, true, nil
}
