package cmdbrief

import (
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"github.com/sneat-dev/wb/internal/briefcheck"
	"github.com/sneat-dev/wb/internal/cli/shared"
)

func newShowCmd(runtime shared.Runtime, deps Dependencies) *cobra.Command {
	var configPath string
	var jsonOut bool
	command := &cobra.Command{
		Use:   "show <check_id>",
		Short: "Print one recorded brief or task check: brief, original prompt, digests, answers and verdict",
		Long: strings.TrimSpace(`
Print the record wb brief check stored for one check ID: the brief and the
original prompt in full, the standard, brief, question, request and arbiter
prompt digests, every voter's answers, the arbiter's rulings and the verdict.
--format json prints the stored record exactly. A task- ID prints a task
check recorded by wb task check: its inputs, digests, findings and requests.

Exit codes: 0 printed, 1 the store could not be read, 2 usage or an unknown
check ID.
`),
		Example: "  wb brief show brief-0123456789abcdef01234567\n  wb brief show brief-0123456789abcdef01234567 --format json",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			state, err := openSession(runtime, deps, configPath)
			if err != nil {
				return err
			}
			if briefcheck.IsTaskCheckID(args[0]) {
				return showTask(cmd, runtime, state, args[0], jsonOut)
			}
			record, err := state.store.Find(args[0])
			if errors.Is(err, briefcheck.ErrCheckNotFound) {
				return runtime.ExitError(shared.ExitUsage, err.Error())
			}
			if err != nil {
				return runtime.ExitError(shared.ExitFindings, err.Error())
			}
			if jsonOut {
				return writeJSON(cmd.OutOrStdout(), record)
			}
			_, err = io.WriteString(cmd.OutOrStdout(), renderRecord(record))
			return err
		},
	}
	command.Flags().StringVar(&configPath, "config", "", "path to wb.yaml (default: ~/.config/wb/wb.yaml)")
	shared.AddJSONFormatFlags(command, &jsonOut)
	return command
}

// showTask prints one recorded task check (spec/features/task-check).
func showTask(cmd *cobra.Command, runtime shared.Runtime, state session, checkID string, jsonOut bool) error {
	record, err := state.store.FindTask(checkID)
	if errors.Is(err, briefcheck.ErrCheckNotFound) {
		return runtime.ExitError(shared.ExitUsage, err.Error())
	}
	if err != nil {
		return runtime.ExitError(shared.ExitFindings, err.Error())
	}
	if jsonOut {
		return writeJSON(cmd.OutOrStdout(), record)
	}
	_, err = io.WriteString(cmd.OutOrStdout(), renderTaskRecord(record))
	return err
}

// renderRecord is the text form of a stored check: provenance and digests,
// the brief and original prompt in full, then the check report.
func renderRecord(record briefcheck.CheckRecord) string {
	var text strings.Builder
	fmt.Fprintf(&text, "check_id: %s\ntime: %s\nwb_version: %s\n", record.CheckID, record.Time.Format("2006-01-02T15:04:05Z07:00"), record.WBVersion)
	if record.Source != "" {
		fmt.Fprintf(&text, "source: %s\n", record.Source)
	}
	if len(record.Tags) > 0 {
		fmt.Fprintf(&text, "tags: %s\n", strings.Join(record.Tags, ", "))
	}
	fmt.Fprintf(&text, "standard: %s sha256 %s\n", record.StandardPath, record.StandardSHA256)
	for _, voter := range record.Voters {
		if voter.RequestSHA256 != "" {
			fmt.Fprintf(&text, "request %s: sha256 %s\n", voter.Profile, voter.RequestSHA256)
		}
	}
	if record.Arbiter != nil && record.Arbiter.PromptSHA256 != "" {
		fmt.Fprintf(&text, "arbiter prompt: sha256 %s\n", record.Arbiter.PromptSHA256)
	}
	writeText(&text, "Brief", &record.Brief)
	writeText(&text, "Original prompt", record.OriginalPrompt)
	text.WriteString("\n## Check\n")
	text.WriteString(renderOutcome(record, true))
	return text.String()
}

func writeText(out *strings.Builder, title string, text *briefcheck.Text) {
	if text == nil {
		fmt.Fprintf(out, "\n## %s\n(none recorded)\n", title)
		return
	}
	fmt.Fprintf(out, "\n## %s (%s, %d bytes, sha256 %s)\n%s", title, text.Path, text.Bytes, text.SHA256, text.Text)
	if !strings.HasSuffix(text.Text, "\n") {
		out.WriteString("\n")
	}
}
