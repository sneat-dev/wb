package gitwrite

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/sneat-dev/wb/internal/wbconfig"
	"golang.org/x/mod/modfile"
)

// PreflightCheckResult records one fast-fail CI-parity check before `wb git push`.
type PreflightCheckResult struct {
	Name       string `json:"name"`
	Status     string `json:"status"` // "passed", "failed", "skipped"
	DurationMS int64  `json:"duration_ms"`
	Message    string `json:"message,omitempty"`
	Remedy     string `json:"remedy,omitempty"`
}

// PreflightReport summarizes all preflight checks run for a push.
type PreflightReport struct {
	Passed       bool                   `json:"passed"`
	DurationMS   int64                  `json:"duration_ms"`
	Checks       []PreflightCheckResult `json:"checks,omitempty"`
	FailedChecks []string               `json:"failed_checks,omitempty"`
}

// RunPreflight runs language-aware CI-parity checks before pushing.
func (s *Service) RunPreflight(ctx context.Context, repoRoot string, policy wbconfig.GitPreflightConfig) PreflightReport {
	started := s.deps.Now()
	report := PreflightReport{Passed: true}

	goModPath := filepath.Join(repoRoot, "go.mod")
	goModBytes, err := os.ReadFile(goModPath)
	if err != nil {
		// Not a Go repository at repo root; nothing to check yet.
		report.DurationMS = nonNegMS(s.deps.Now().Sub(started).Milliseconds())
		return report
	}

	// Check 1: Disallowed local filesystem replace directives in go.mod.
	if policy.DisallowLocalReplace {
		cStart := s.deps.Now()
		res := checkGoLocalReplace(goModPath, goModBytes)
		res.DurationMS = nonNegMS(s.deps.Now().Sub(cStart).Milliseconds())
		report.Checks = append(report.Checks, res)
		if res.Status == "failed" {
			report.Passed = false
			report.FailedChecks = append(report.FailedChecks, res.Name)
		}
	}

	// Check 2: Go readonly CI parity — verify `go mod download all` does not dirty go.sum.
	if policy.GoModSumCheck {
		cStart := s.deps.Now()
		res := s.checkGoModSumReadonly(ctx, repoRoot)
		res.DurationMS = nonNegMS(s.deps.Now().Sub(cStart).Milliseconds())
		report.Checks = append(report.Checks, res)
		if res.Status == "failed" {
			report.Passed = false
			report.FailedChecks = append(report.FailedChecks, res.Name)
		}
	}

	report.DurationMS = nonNegMS(s.deps.Now().Sub(started).Milliseconds())
	return report
}

func checkGoLocalReplace(goModPath string, data []byte) PreflightCheckResult {
	parsed, err := modfile.Parse(goModPath, data, nil)
	if err != nil {
		return PreflightCheckResult{
			Name:    "go-local-replace",
			Status:  "failed",
			Message: fmt.Sprintf("parse go.mod: %v", err),
			Remedy:  "fix syntax errors in go.mod before pushing",
		}
	}
	var locals []string
	for _, rep := range parsed.Replace {
		if rep.New.Version == "" && strings.TrimSpace(rep.New.Path) != "" {
			locals = append(locals, fmt.Sprintf("%s => %s", rep.Old.Path, rep.New.Path))
		}
	}
	if len(locals) > 0 {
		return PreflightCheckResult{
			Name:    "go-local-replace",
			Status:  "failed",
			Message: "disallowed local replace directive(s) in go.mod: " + strings.Join(locals, ", "),
			Remedy:  "remove local replace directives from go.mod (or use `wb deps propagate local --undo`) before pushing",
		}
	}
	return PreflightCheckResult{
		Name:   "go-local-replace",
		Status: "passed",
	}
}

func (s *Service) checkGoModSumReadonly(ctx context.Context, repoRoot string) PreflightCheckResult {
	goSumPath := filepath.Join(repoRoot, "go.sum")
	origBytes, origErr := os.ReadFile(goSumPath)
	existedBefore := !errors.Is(origErr, os.ErrNotExist)
	if origErr != nil && existedBefore {
		return PreflightCheckResult{
			Name:    "go-mod-sum",
			Status:  "failed",
			Message: fmt.Sprintf("read go.sum: %v", origErr),
			Remedy:  "ensure go.sum is readable before pushing",
		}
	}
	origDigest := sha256Hex(origBytes)

	cmdRes, runErr := s.deps.RunCommand(ctx, repoRoot, []string{"GOWORK=off"}, nil, "go", "mod", "download", "all")

	afterBytes, afterErr := os.ReadFile(goSumPath)
	existsAfter := !errors.Is(afterErr, os.ErrNotExist)
	dirty := (existedBefore != existsAfter) || (existedBefore && sha256Hex(afterBytes) != origDigest)

	// Restore go.sum if `go mod download all` modified or created it so preflight never leaves dirty files behind.
	if dirty {
		if existedBefore {
			_ = os.WriteFile(goSumPath, origBytes, 0o644)
		} else {
			_ = os.Remove(goSumPath)
		}
		return PreflightCheckResult{
			Name:    "go-mod-sum",
			Status:  "failed",
			Message: "`go mod download all` dirtied go.sum (would fail readonly CI)",
			Remedy:  "run `go mod tidy` and commit the updated go.sum before pushing",
		}
	}
	if runErr != nil {
		detail := firstNonEmpty(strings.TrimSpace(cmdRes.Stderr), strings.TrimSpace(cmdRes.Stdout), runErr.Error())
		return PreflightCheckResult{
			Name:    "go-mod-sum",
			Status:  "failed",
			Message: fmt.Sprintf("`go mod download all` failed: %s", detail),
			Remedy:  "run `go mod tidy` and verify module dependencies before pushing",
		}
	}
	return PreflightCheckResult{
		Name:   "go-mod-sum",
		Status: "passed",
	}
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func nonNegMS(v int64) int64 {
	return max(int64(0), v)
}
