// Package quality runs read-only coverage and verification checks for a local
// repository fleet. It deliberately reports every selected repository instead
// of stopping at the first failure, so people and AI agents can act on one
// complete index.
package quality

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"golang.org/x/mod/modfile"

	"github.com/sneat-dev/wb/internal/filewrite"
)

// CoverageReport is a deterministic, machine-readable coverage index.
type CoverageReport struct {
	SchemaVersion int                  `yaml:"schema_version" json:"schema_version"`
	Repositories  []RepositoryCoverage `yaml:"repositories" json:"repositories"`
	Statements    int                  `yaml:"statements" json:"statements"`
	Covered       int                  `yaml:"covered" json:"covered"`
	Percentage    float64              `yaml:"percentage" json:"percentage"`
}

// RepositoryCoverage records aggregate Go coverage for one repository.
type RepositoryCoverage struct {
	Repository string              `yaml:"repository" json:"repository"`
	Path       string              `yaml:"path" json:"path"`
	Status     Status              `yaml:"status" json:"status"`
	Modules    []ModuleCoverage    `yaml:"modules,omitempty" json:"modules,omitempty"`
	Statements int                 `yaml:"statements" json:"statements"`
	Covered    int                 `yaml:"covered" json:"covered"`
	Percentage float64             `yaml:"percentage" json:"percentage"`
	Error      string              `yaml:"error,omitempty" json:"error,omitempty"`
	Diagnostic *CoverageDiagnostic `yaml:"diagnostic,omitempty" json:"diagnostic,omitempty"`
}

// CoverageDiagnostic points at the private manifest containing lossless raw
// output for failed coverage jobs.
type CoverageDiagnostic struct {
	Manifest string `yaml:"manifest" json:"manifest"`
	SHA256   string `yaml:"sha256" json:"sha256"`
}

// ModuleCoverage records the statement totals from one Go module's generated
// coverage profile.
type ModuleCoverage struct {
	Path       string  `yaml:"path" json:"path"`
	Statements int     `yaml:"statements" json:"statements"`
	Covered    int     `yaml:"covered" json:"covered"`
	Percentage float64 `yaml:"percentage" json:"percentage"`
	Attempts   int     `yaml:"attempts,omitempty" json:"attempts,omitempty"`
}

// Status is the outcome of a repository or a discrete verification command.
type Status string

const (
	StatusPassed  Status = "passed"
	StatusFailed  Status = "failed"
	StatusSkipped Status = "skipped"
)

// CoverWithOptions measures coverage with a deadline and retries for each Go
// module's test command.
func CoverWithOptions(ctx context.Context, repository, path string, options RunOptions) RepositoryCoverage {
	return coverWithOptionsRun(ctx, repository, path, options, runCoverageWithOptions)
}

func coverWithOptionsRun(ctx context.Context, repository, path string, options RunOptions, run func(context.Context, RunOptions, string, string) (string, int, error)) RepositoryCoverage {
	if options.CoverageDiagnosticsRepository == "" {
		options.CoverageDiagnosticsRepository = repository
	}
	report := RepositoryCoverage{Repository: repository, Path: path}
	modules, err := goModules(path)
	if err != nil {
		report.Status = StatusFailed
		report.Error = err.Error()
		return report
	}
	if len(modules) == 0 {
		report.Status = StatusSkipped
		return report
	}
	if options.CoverageProfile != "" && len(modules) != 1 {
		report.Status = StatusFailed
		report.Error = "--coverage-profile requires exactly one Go module"
		return report
	}
	report.Status = StatusPassed
	for _, module := range modules {
		profilePath, removeProfile, err := coverageProfilePath(options.CoverageProfile)
		if err != nil {
			report.Status = StatusFailed
			report.Error = err.Error()
			return report
		}
		command := coverageCommandDescription(options)
		reportQualityProgress(options, Progress{
			Language: "go", Module: relativePath(path, module), Check: CheckTest,
			Command: command, State: ProgressStarted,
		})
		output, attempts, err := run(ctx, options, module, profilePath)
		if err != nil {
			if removeProfile {
				_ = os.Remove(profilePath)
			}
			report.Status = StatusFailed
			report.Error = commandError(command, output, err)
			if options.CoverageDiagnosticsDir != "" {
				var commandFailure *coverageCommandError
				if errors.As(err, &commandFailure) {
					report.Diagnostic = coverageDiagnosticFromPath(commandFailure.manifestPath)
				} else {
					report.Diagnostic = coverageDiagnosticFor(options.CoverageDiagnosticsDir, repository, module)
				}
			}
			reportQualityProgress(options, Progress{
				Language: "go", Module: relativePath(path, module), Check: CheckTest,
				Command: command, State: ProgressCompleted, Status: StatusFailed, Attempts: attempts,
			})
			return report
		}
		statements, covered, err := profileTotals(profilePath)
		if removeProfile {
			_ = os.Remove(profilePath)
		}
		if err != nil {
			report.Status = StatusFailed
			report.Error = err.Error()
			return report
		}
		moduleReport := ModuleCoverage{
			Path:       relativePath(path, module),
			Statements: statements,
			Covered:    covered,
			Percentage: percent(covered, statements),
			Attempts:   attempts,
		}
		report.Modules = append(report.Modules, moduleReport)
		report.Statements += statements
		report.Covered += covered
		reportQualityProgress(options, Progress{
			Language: "go", Module: relativePath(path, module), Check: CheckTest,
			Command: command, State: ProgressCompleted, Status: StatusPassed, Attempts: attempts,
		})
	}
	report.Percentage = percent(report.Covered, report.Statements)
	return report
}

func coverageProfilePath(retain string) (path string, remove bool, err error) {
	return coverageProfilePathInjected(retain, nil)
}

// coverageProfilePathInjected is coverageProfilePath's test seam (task-9
// PR-9): every production call site reaches it only through
// coverageProfilePath, which always passes a nil *filewrite.Injector, so
// production behaviour is unchanged. A test passes its own Injector to
// reach the scratch reservation's create/close failure branches
// deterministically.
func coverageProfilePathInjected(retain string, inj *filewrite.Injector) (path string, remove bool, err error) {
	return coverageProfilePathWithAbs(retain, inj, filepath.Abs)
}

func coverageProfilePathWithAbs(retain string, inj *filewrite.Injector, absolute func(string) (string, error)) (path string, remove bool, err error) {
	if retain != "" {
		resolved, err := absolute(retain)
		if err != nil {
			return "", false, err
		}
		return resolved, false, nil
	}
	path, err = filewrite.CreateScratch("", "wb-coverage-*.out", 0, nil, inj)
	if err != nil {
		if path != "" {
			_ = os.Remove(path)
		}
		return "", false, err
	}
	return path, true, nil
}

func coverageCommandDescription(options RunOptions) string {
	packages := strings.Join(goCoveragePackagePatterns(options), ",")
	if options.IncludeE2E {
		return "default and native E2E/contract coverage for " + packages
	}
	if options.GoTestShards > 1 {
		return fmt.Sprintf("go test -coverprofile … %s (%d process-isolated shards for %s)", packages, options.GoTestShards, strings.Join(options.GoShardPackages, ","))
	}
	return fmt.Sprintf("go test -coverprofile … %s", packages)
}

// NewCoverageReport aggregates reports in deterministic repository order.
func NewCoverageReport(repositories []RepositoryCoverage) CoverageReport {
	report := CoverageReport{SchemaVersion: 1, Repositories: append([]RepositoryCoverage(nil), repositories...)}
	sort.Slice(report.Repositories, func(i, j int) bool {
		return report.Repositories[i].Repository < report.Repositories[j].Repository
	})
	for _, repository := range report.Repositories {
		report.Statements += repository.Statements
		report.Covered += repository.Covered
	}
	report.Percentage = percent(report.Covered, report.Statements)
	return report
}

func goModules(root string) ([]string, error) {
	return goModulesWithAbs(root, filepath.Abs)
}

func goModulesWithAbs(root string, absolute func(string) (string, error)) ([]string, error) {
	workspacePath := filepath.Join(root, "go.work")
	workspace, err := os.ReadFile(workspacePath)
	if err == nil {
		parsed, parseErr := modfile.ParseWork(workspacePath, workspace, nil)
		if parseErr != nil {
			return nil, fmt.Errorf("parse go.work: %w", parseErr)
		}
		modules := make([]string, 0, len(parsed.Use))
		for _, use := range parsed.Use {
			module := use.Path
			if !filepath.IsAbs(module) {
				module = filepath.Join(root, module)
			}
			module, absErr := absolute(module)
			if absErr != nil {
				return nil, fmt.Errorf("resolve go.work use %q: %w", use.Path, absErr)
			}
			if _, statErr := os.Stat(filepath.Join(module, "go.mod")); statErr != nil {
				return nil, fmt.Errorf("go.work use %q has no readable go.mod: %w", use.Path, statErr)
			}
			modules = append(modules, module)
		}
		sort.Strings(modules)
		return modules, nil
	}
	if !os.IsNotExist(err) {
		return nil, fmt.Errorf("read go.work: %w", err)
	}
	var modules []string
	err = filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			switch entry.Name() {
			case ".git", "vendor", "node_modules":
				return filepath.SkipDir
			}
			return nil
		}
		if entry.Name() == "go.mod" {
			modules = append(modules, filepath.Dir(path))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(modules)
	return modules, nil
}

func profileTotals(path string) (statements, covered int, err error) {
	blocks, err := parseCoverageProfile(path, true)
	if err != nil {
		return 0, 0, err
	}
	for _, block := range blocks {
		statements += block.Statements
		if block.Count > 0 {
			covered += block.Statements
		}
	}
	return statements, covered, nil
}

func percent(covered, statements int) float64 {
	if statements == 0 {
		return 0
	}
	return float64(covered) * 100 / float64(statements)
}

// relativePath names path from root. Either may be relative to the working
// directory: a go.work makes module directories absolute whatever root is.
func relativePath(root, path string) string {
	root, _ = filepath.Abs(root)
	path, _ = filepath.Abs(path)
	relative, err := filepath.Rel(root, path)
	if err != nil || relative == "." {
		return "."
	}
	return filepath.ToSlash(relative)
}
