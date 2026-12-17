package cmdworktree

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/cli/shared"
	"github.com/sneat-dev/wb/internal/worktrees"
	"github.com/spf13/cobra"
)

// Astra M6: `wb agent run` archives its task as both the original prompt
// and the creation brief; the bare log JSON then prints that text as a
// digest only, while a different original prompt keeps its body. The text
// log, and the bootstrap command it prints, keep the exact prompt.
func TestBareWorkLogPrintsTheCreationBriefOnlyAsADigest(t *testing.T) {
	t.Parallel()
	for _, format := range []string{"json", "text"} {
		r := &journalRecording{}
		operations := journalOps(r)
		operations.Load = func(context.Context, worktrees.LoadWorkLogOptions) (worktrees.WorkLogView, error) {
			return worktrees.WorkLogView{
				Claim:          &worktrees.WorkLogClaimView{BriefDigest: "task-sha"},
				OriginalPrompt: &worktrees.OriginalPromptView{Source: "archive", SHA256: "task-sha", Body: "the private task"},
				Prompts:        []worktrees.PromptRecord{{Name: "0000", SHA256: "task-sha", Body: "the private task"}, {Name: "0001", SHA256: "steer-sha", Body: "a later steer"}},
				Brief:          &worktrees.BriefView{SHA256: "task-sha"},
			}, nil
		}
		flags := shared.Flags{}
		command := NewWorkLog(journalRuntime(&flags), operations, func(*cobra.Command, bool) (worktrees.AgentIdentity, func(), error) {
			return worktrees.AgentIdentity{}, func() {}, nil
		})
		var out bytes.Buffer
		if err := journalExecute(command, nil, &out, "--format", format); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out.String(), "the private task") != (format == "text") || !strings.Contains(out.String(), "a later steer") || !strings.Contains(out.String(), "task-sha") {
			t.Fatalf("%s:\n%s", format, out.String())
		}
	}
}
