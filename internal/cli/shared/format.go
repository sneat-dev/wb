package shared

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"
)

// UsageError reports a value that a command rejects before it does any work.
// The executable maps it to ExitUsage also after the command started, where a
// plain error means a finding.
type UsageError struct{ message string }

func (e *UsageError) Error() string { return e.message }

// UsageErrorf formats a UsageError.
func UsageErrorf(format string, args ...any) error {
	return &UsageError{message: fmt.Sprintf(format, args...)}
}

// RequireOutputFormat checks an exact format name and explains the accepted
// spellings. It preserves the CLI's existing format diagnostic. A refusal is a
// UsageError.
func RequireOutputFormat(value string, allowed ...string) error {
	for _, candidate := range allowed {
		if value == candidate {
			return nil
		}
	}
	return UsageErrorf("unsupported format %q; use %s", value, strings.Join(allowed, " or "))
}

// ArgsAndFormat adds a check of the --format value to a command's argument
// check. Cobra runs it before the command starts, so a command never works,
// or changes anything, for a report that it cannot print.
func ArgsAndFormat(args cobra.PositionalArgs, format *string, allowed ...string) cobra.PositionalArgs {
	return func(command *cobra.Command, values []string) error {
		if err := args(command, values); err != nil {
			return err
		}
		if RequireOutputFormat(*format, allowed...) == nil {
			return nil
		}
		last := len(allowed) - 1
		separator := " or "
		if last > 1 {
			separator = ", or "
		}
		return UsageErrorf("unknown --format %q (want %s)", *format, strings.Join(allowed[:last], ", ")+separator+allowed[last])
	}
}
