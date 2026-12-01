package cmdworktree

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/cli/shared"
	"github.com/sneat-dev/wb/internal/worktrees"
	"github.com/spf13/cobra"
)

func TestRepairMissingRegistrationCommandPreservesAdmissionAndExactSelection(t *testing.T) {
	t.Parallel()
	for _, format := range []string{"text", "json"} {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			var order []string
			runtime := shared.Runtime{Flags: func() shared.Flags { return shared.Flags{ProjectsRoot: "projects"} }}
			cmd := NewRepairMissingRegistration(runtime, func(_ context.Context, o worktrees.RepairMissingRegistrationOptions) (worktrees.MissingRegistrationRepair, error) {
				order = append(order, "operation")
				if o.ProjectsRoot != "projects" || o.Repository != "/repo" || o.Worktree != "/missing" || !o.Apply {
					t.Fatalf("options %+v", o)
				}
				return worktrees.MissingRegistrationRepair{Worktree: o.Worktree, Head: "head", Applied: true, Archive: "/recovery"}, nil
			}, func(_ *cobra.Command, apply bool) (func(), error) {
				order = append(order, "admit")
				if !apply {
					t.Fatal("apply not admitted")
				}
				return func() { order = append(order, "release") }, nil
			})
			out, err := adoptionExecute(cmd, "/repo", "/missing", "--apply", "--format", format)
			if err != nil || !reflect.DeepEqual(order, []string{"admit", "operation", "release"}) {
				t.Fatalf("order %v output %q err %v", order, out, err)
			}
			if format == "json" {
				var decoded worktrees.MissingRegistrationRepair
				if err := json.Unmarshal([]byte(out), &decoded); err != nil || !decoded.Applied || decoded.Archive != "/recovery" {
					t.Fatalf("json %q: %v", out, err)
				}
			} else if !strings.Contains(out, "Recovery metadata: /recovery") {
				t.Fatalf("text %q", out)
			}
		})
	}
}

func TestRepairMissingRegistrationCommandRejectsBeforeOutputAndReleasesAdmission(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"args", "format", "admission", "operation"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			called, released := false, false
			marker := errors.New("refused")
			cmd := NewRepairMissingRegistration(shared.Runtime{Flags: func() shared.Flags { return shared.Flags{} }}, func(_ context.Context, _ worktrees.RepairMissingRegistrationOptions) (worktrees.MissingRegistrationRepair, error) {
				called = true
				return worktrees.MissingRegistrationRepair{}, marker
			}, func(_ *cobra.Command, apply bool) (func(), error) {
				if apply {
					t.Fatal("dry run must not apply")
				}
				if scenario == "admission" {
					return nil, marker
				}
				return func() { released = true }, nil
			})
			args := []string{"/repo", "/missing"}
			if scenario == "args" {
				args = args[:1]
			}
			if scenario == "format" {
				args = append(args, "--format", "yaml")
			}
			out, err := adoptionExecute(cmd, args...)
			if err == nil || out != "" {
				t.Fatalf("refusal output=%q err=%v", out, err)
			}
			if called != (scenario == "operation") || released != (scenario == "operation") {
				t.Fatalf("called=%v released=%v", called, released)
			}
		})
	}
}
