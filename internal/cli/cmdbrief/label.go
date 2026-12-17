package cmdbrief

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/sneat-dev/wb/internal/briefcheck"
	"github.com/sneat-dev/wb/internal/cli/shared"
)

func newLabelCmd(runtime shared.Runtime, deps Dependencies) *cobra.Command {
	var note, configPath string
	command := &cobra.Command{
		Use:   "label <check_id> <question> yes|no",
		Short: "Record a person's ground-truth answer to one question of a past check",
		Long: strings.TrimSpace(`
Append a human ground-truth label for one question of a recorded check, so
wb brief stats can report each model's, the arbiter's and the consensus'
accuracy. Past records are never rewritten: a later label for the same check
and question supersedes an earlier one.

Exit codes: 0 recorded, 1 the store could not be read or written, 2 usage.
`),
		Example: "  wb brief label brief-0123456789abcdef01234567 P_verify no --note \"AC5 has no test\"",
		Args:    cobra.ExactArgs(3),
		RunE: func(cmd *cobra.Command, args []string) error {
			checkID, question, answer := args[0], args[1], strings.ToLower(args[2])
			if answer != "yes" && answer != "no" {
				return runtime.ExitError(shared.ExitUsage, fmt.Sprintf("the answer must be yes or no, got %q", args[2]))
			}
			state, err := openSession(runtime, deps, configPath)
			if err != nil {
				return err
			}
			records, err := state.store.Read()
			if err != nil {
				return runtime.ExitError(shared.ExitFindings, err.Error())
			}
			if err := requireQuestion(records, checkID, question); err != nil {
				return runtime.ExitError(shared.ExitUsage, err.Error())
			}
			label := briefcheck.LabelRecord{
				Kind: briefcheck.KindLabel, CheckID: checkID, Question: question, Yes: answer == "yes",
				Note: note, Time: deps.Now().UTC(), WBVersion: deps.Version,
			}
			if err := state.store.Append(label); err != nil {
				return runtime.ExitError(shared.ExitFindings, err.Error())
			}
			return shared.WriteFormat(cmd.OutOrStdout(), "labelled %s %s: %s\n", checkID, question, answer)
		},
	}
	command.Flags().StringVar(&note, "note", "", "why, recorded with the label")
	command.Flags().StringVar(&configPath, "config", "", "path to wb.yaml (default: ~/.config/wb/wb.yaml)")
	return command
}

// requireQuestion accepts only a recorded check and a noul question it asked.
func requireQuestion(records briefcheck.Records, checkID, question string) error {
	for _, check := range records.Checks {
		if check.CheckID != checkID {
			continue
		}
		var keys []string
		for _, outcome := range check.Questions {
			if outcome.Type != briefcheck.TypeNoul {
				continue
			}
			if outcome.Key == question {
				return nil
			}
			keys = append(keys, outcome.Key)
		}
		return fmt.Errorf("check %s asked no yes/no question %q; its questions: %s", checkID, question, strings.Join(keys, ", "))
	}
	return fmt.Errorf("no recorded check %s", checkID)
}
