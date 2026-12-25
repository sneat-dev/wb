//go:build e2e

package worktrees

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// conflictJourney is one Work Log, worked on through the public verbs only.
type conflictJourney struct {
	t        *testing.T
	fixture  *gitFixture
	worktree string
	events   int
}

// recorded reads back what the last verb wrote. A record WB cannot read
// again blocks every later verb on that worktree.
func (j *conflictJourney) recorded(verb, conflict string, err error) {
	j.t.Helper()
	if err != nil {
		j.t.Fatalf("%s: %v", verb, err)
	}
	events, err := readLocalEvents(j.worktree)
	if err != nil || len(events) <= j.events {
		j.t.Fatalf("%s: read back %d events after %d, %v", verb, len(events), j.events, err)
	}
	j.events = len(events)
	stored, err := readLocalProjection(j.worktree)
	if err != nil {
		j.t.Fatalf("%s: read back projection: %v", verb, err)
	}
	folded, err := rebuildLocalProjection(events)
	if err != nil {
		j.t.Fatal(err)
	}
	if stored.LastSeq != folded.LastSeq || stored.LastType != folded.LastType || stored.Conflict != folded.Conflict ||
		!reflect.DeepEqual(stored.LastTarget, folded.LastTarget) || stored.Conflict != conflict {
		j.t.Fatalf("%s: projection = %#v, events fold to %#v; want conflict %q", verb, stored, folded, conflict)
	}
}

func (j *conflictJourney) checkpoint(conflict string) {
	j.t.Helper()
	_, err := LogCheckpoint(context.Background(), LogCheckpointOptions{ProjectsRoot: j.fixture.projectsRoot, Worktree: j.worktree, Message: "clean checkpoint"})
	j.recorded("checkpoint", conflict, err)
}

func (j *conflictJourney) refresh(conflict string) {
	j.t.Helper()
	_, err := LogRefresh(context.Background(), LogRefreshOptions{ProjectsRoot: j.fixture.projectsRoot, Worktree: j.worktree, Base: "main"})
	j.recorded("refresh", conflict, err)
}

func (j *conflictJourney) integrate(conflict string) {
	j.t.Helper()
	_, err := LogIntegrate(context.Background(), LogIntegrateOptions{ProjectsRoot: j.fixture.projectsRoot, Worktree: j.worktree, Base: "main", Strategy: "merge"})
	j.recorded("integrate", conflict, err)
}

func (j *conflictJourney) commit(dir, contents string) {
	j.t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte(contents), 0o600); err != nil {
		j.t.Fatal(err)
	}
	gitTest(j.t, dir, "add", "README.md")
	gitTest(j.t, dir, "commit", "-m", strings.TrimSpace(contents))
}

func (j *conflictJourney) failFetch() {
	j.t.Helper()
	remote := strings.TrimSpace(gitTestOutput(j.t, j.worktree, "remote", "get-url", "origin"))
	gitTest(j.t, j.worktree, "remote", "set-url", "origin", filepath.Join(j.t.TempDir(), "missing"))
	j.refresh("fetch_failed")
	gitTest(j.t, j.worktree, "remote", "set-url", "origin", remote)
}

func (j *conflictJourney) conflictingIntegrate() {
	j.t.Helper()
	j.commit(j.worktree, "source\n")
	j.checkpoint("")
	j.commit(j.fixture.canonical, "target\n")
	gitTest(j.t, j.fixture.canonical, "push", "origin", "main")
	j.integrate("integrate_conflict")
}

// resolveConflict merges whatever target the Work Log names last.
func (j *conflictJourney) resolveConflict() {
	j.t.Helper()
	projection, err := readLocalProjection(j.worktree)
	if err != nil {
		j.t.Fatal(err)
	}
	if _, err := gitTestRun(j.worktree, "merge", "--no-edit", projection.LastTarget.SHA); err == nil {
		j.t.Fatal("the recorded conflict did not reproduce")
	}
	j.commit(j.worktree, "source and target\n")
	j.checkpoint("integrate_conflict")
}

// TestE2EEveryWorkLogConflictHasAWayOut records each conflict value WB can write
// and then integrates again through supported verbs. The values are read from
// the source, so a new one without a journey fails here.
//
//nolint:paralleltest // newGitFixture calls t.Setenv while constructing an isolated real-Git fixture
func TestE2EEveryWorkLogConflictHasAWayOut(t *testing.T) {
	journeys := map[string][]func(*conflictJourney){
		"fetch_failed": {
			func(j *conflictJourney) {
				j.checkpoint("")
				j.failFetch()
				j.refresh("")
				j.integrate("")
			},
		},
		"integrate_conflict": {
			func(j *conflictJourney) {
				j.conflictingIntegrate()
				j.resolveConflict()
				j.integrate("resolved")
			},
			// The target moves, and a fetch fails, before the resolution.
			func(j *conflictJourney) {
				j.conflictingIntegrate()
				j.failFetch()
				j.commit(j.fixture.canonical, "later target\n")
				gitTest(j.t, j.fixture.canonical, "push", "origin", "main")
				j.refresh("integrate_conflict")
				j.resolveConflict()
				j.integrate("resolved")
			},
		},
		"resolved": {
			func(j *conflictJourney) {
				j.conflictingIntegrate()
				j.resolveConflict()
				j.integrate("resolved")
				j.integrate("resolved")
			},
		},
	}
	values := workLogConflictValues(t)
	if len(values) == 0 {
		t.Fatal("no Work Log conflict values found in the source")
	}
	for _, value := range values {
		if len(journeys[value]) == 0 {
			t.Errorf("Work Log conflict %q has no journey that integrates again", value)
		}
	}
	for value, ways := range journeys {
		if !slices.Contains(values, value) {
			t.Errorf("no code writes Work Log conflict %q", value)
		}
		for index, journey := range ways {
			//nolint:paralleltest // newGitFixture calls t.Setenv.
			t.Run(value+" "+strconv.Itoa(index), func(t *testing.T) {
				fixture := newGitFixture(t)
				created, err := Create(context.Background(), []string{"acme/app"}, CreateOptions{
					ProjectsRoot: fixture.projectsRoot, Operation: "conflict-way-out", WorkLog: WorkLogOptions{Model: "unknown"},
				})
				if err != nil {
					t.Fatal(err)
				}
				events, err := readLocalEvents(created[0].WorktreeDir)
				if err != nil {
					t.Fatal(err)
				}
				journey(&conflictJourney{t: t, fixture: fixture, worktree: created[0].WorktreeDir, events: len(events)})
			})
		}
	}
}

// workLogConflictValues lists every string this package stores in the
// Conflict field of a local Work Log event, except "".
func workLogConflictValues(t *testing.T) []string {
	t.Helper()
	paths, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var values []string
	add := func(expression ast.Expr) bool {
		literal, ok := expression.(*ast.BasicLit)
		if !ok {
			return false
		}
		value, err := strconv.Unquote(literal.Value)
		if err != nil {
			t.Fatal(err)
		}
		if value != "" && !slices.Contains(values, value) {
			values = append(values, value)
		}
		return true
	}
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, declaration := range file.Decls {
			function, ok := declaration.(*ast.FuncDecl)
			if !ok {
				continue
			}
			for _, written := range writtenConflicts(function) {
				if add(written) {
					continue
				}
				variable, ok := written.(*ast.Ident)
				if !ok {
					t.Errorf("%s: %s writes a Work Log conflict this test cannot read; use a literal or a local variable", path, function.Name.Name)
					continue
				}
				for _, assigned := range assignedTo(function, variable.Name) {
					if !add(assigned) {
						t.Errorf("%s: %s assigns a Work Log conflict this test cannot read; use a literal", path, function.Name.Name)
					}
				}
			}
		}
	}
	return values
}

func writtenConflicts(function *ast.FuncDecl) []ast.Expr {
	var written []ast.Expr
	ast.Inspect(function, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.CompositeLit:
			if name, ok := node.Type.(*ast.Ident); !ok || name.Name != "LocalWorkLogEvent" {
				return true
			}
			for _, element := range node.Elts {
				if pair, ok := element.(*ast.KeyValueExpr); ok && pair.Key.(*ast.Ident).Name == "Conflict" {
					written = append(written, pair.Value)
				}
			}
		case *ast.AssignStmt:
			for index, target := range node.Lhs {
				if field, ok := target.(*ast.SelectorExpr); ok && field.Sel.Name == "Conflict" {
					written = append(written, node.Rhs[min(index, len(node.Rhs)-1)])
				}
			}
		}
		return true
	})
	return written
}

func assignedTo(function *ast.FuncDecl, variable string) []ast.Expr {
	var assigned []ast.Expr
	ast.Inspect(function, func(node ast.Node) bool {
		if assignment, ok := node.(*ast.AssignStmt); ok {
			for index, target := range assignment.Lhs {
				if name, ok := target.(*ast.Ident); ok && name.Name == variable {
					assigned = append(assigned, assignment.Rhs[min(index, len(assignment.Rhs)-1)])
				}
			}
		}
		return true
	})
	return assigned
}
