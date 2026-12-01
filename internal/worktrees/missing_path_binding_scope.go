package worktrees

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/sneat-dev/wb/internal/worktreeclaims"
)

type missingClaimScopeIO struct {
	capture    func(*os.File, string, *missingRegistrationSnapshot) error
	resolve    func(string) (legacyClaimPathSlot, error)
	afterProof func()
}

// A projection may be irrelevant only after its immutable Worktree subject is
// positively outside this exact repair's physical slot. Normal source readers
// retain their strict projection validation; no terminal/inactivity inference
// or repository-label-only exclusion is made here.
func proveDisjointMissingPathSubject(home, effort, run string, claims *os.File, name string, files map[string]bool, selected string, ports missingClaimScopeIO) error {
	claimName := name
	if strings.HasSuffix(name, worktreeclaims.PullRequestBindingSuffix) {
		if err := worktreeclaims.ValidatePullRequestBindingEntryShape(name, files); err != nil {
			return err
		}
		claimName = strings.TrimSuffix(name, worktreeclaims.PullRequestBindingSuffix) + ".json"
	}
	runDirectory, runPath, err := openWorkLogRun(home, effort, run, false)
	if err != nil {
		return err
	}
	defer func() { _ = runDirectory.Close() }()
	if !directoryEntryStillMatches(runDirectory, "claims", claims) {
		return fmt.Errorf("immutable subject directory is not current authority")
	}
	claimID := strings.TrimSuffix(claimName, ".json")
	if !validClaimID(claimID) || claimName != claimID+".json" || !files[claimName] {
		return fmt.Errorf("unknown immutable subject filename")
	}
	if ports.capture == nil {
		ports.capture = func(dir *os.File, file string, snapshot *missingRegistrationSnapshot) error {
			return readMissingRegistrationFile(dir, file, file, snapshot, missingRegistrationMetadataIO{}.defaults())
		}
	}
	snapshot := missingRegistrationSnapshot{files: map[string][]byte{}, identities: map[string]os.FileInfo{}}
	names := []string{claimName}
	if name != claimName {
		names = append(names, name)
	}
	for _, file := range names {
		if err := ports.capture(claims, file, &snapshot); err != nil {
			return err
		}
	}
	var claim workLogClaim
	if err := json.Unmarshal(snapshot.files[claimName], &claim); err != nil {
		return err
	}
	if claim.ClaimID != claimID || !validSafeSegment(claim.Task) || claim.Mode == ClaimModeCanonical {
		return fmt.Errorf("unknown or canonical subject cannot be excluded by Worktree slot")
	}
	if _, _, err := splitRepository(claim.Repository); err != nil {
		return err
	}
	if err := validateStaticWorkLogClaim(claim, effort, run); err != nil {
		return err
	}
	return proveDisjointClaimSlots(claim.Worktree, selected, missingClaimScopeIO{resolve: ports.resolve, afterProof: ports.afterProof}, func() error {
		if !directoryStillMatches(runPath, runDirectory) || !directoryEntryStillMatches(runDirectory, "claims", claims) {
			return fmt.Errorf("immutable subject authority directory changed")
		}
		current := missingRegistrationSnapshot{files: map[string][]byte{}, identities: map[string]os.FileInfo{}}
		for file := range snapshot.files {
			if err := ports.capture(claims, file, &current); err != nil {
				return err
			}
		}
		if !sameMissingRegistrationSnapshot(snapshot, current) {
			return fmt.Errorf("immutable subject/projection selection changed during proof")
		}
		return nil
	})
}

// Hold and re-resolve both deepest existing parents. A Stat error is unknown,
// never positive disjointness. Missing non-ASCII components remain unknown
// because case folding does not establish filesystem normalization semantics.
func proveDisjointClaimSlots(claimedPath, selectedPath string, ports missingClaimScopeIO, recheck func() error) error {
	if !filepath.IsAbs(claimedPath) || filepath.Clean(claimedPath) != claimedPath || !filepath.IsAbs(selectedPath) || filepath.Clean(selectedPath) != selectedPath || strings.EqualFold(claimedPath, selectedPath) {
		return fmt.Errorf("exact-path or unknown claim slot cannot be excluded")
	}
	if ports.resolve == nil {
		ports.resolve = resolveLegacyClaimPathSlot
	}
	claimed, err := ports.resolve(claimedPath)
	if err != nil {
		return err
	}
	defer func() { _ = claimed.directory.Close() }()
	selected, err := ports.resolve(selectedPath)
	if err != nil {
		return err
	}
	defer func() { _ = selected.directory.Close() }()
	same, err := sameLegacyClaimPathSlot(claimed, selected, true)
	if err != nil {
		return err
	}
	if same {
		return fmt.Errorf("claim aliases the selected missing slot")
	}
	if ports.afterProof != nil {
		ports.afterProof()
	}
	if recheck != nil {
		if err := recheck(); err != nil {
			return err
		}
	}
	for _, check := range []struct {
		path   string
		before legacyClaimPathSlot
	}{{claimedPath, claimed}, {selectedPath, selected}} {
		current, err := ports.resolve(check.path)
		if err != nil {
			return err
		}
		same, comparisonErr := sameLegacyClaimPathSlot(check.before, current, false)
		_ = current.directory.Close()
		if comparisonErr != nil {
			return comparisonErr
		}
		if !same {
			return fmt.Errorf("claim slot parent/remainder changed during proof")
		}
	}
	return nil
}
