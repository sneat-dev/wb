package shared

import (
	"fmt"
	"strings"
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
