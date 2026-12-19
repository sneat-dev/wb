package runner

import (
	"fmt"
	"strings"
)

// redactedValue replaces every environment value RunOptions prints.
const redactedValue = "<redacted>"

// Format prints RunOptions with every Env value redacted, in every verb
// (%v, %+v, %#v, %s, %q, ...) and wherever fmt reaches it: directly, through
// a pointer, or as an exported field or element of a value being printed.
// Env carries the caller's whole process environment, API tokens included,
// and a test's failure message that printed an options value with %+v once
// wrote those tokens into logs and transcripts. Each entry keeps its name,
// so a message still shows which variables were passed: NAME=<redacted>. An
// entry with no '=' is redacted whole.
//
// fmt calls no method on an unexported field, so a struct that holds
// RunOptions in an unexported field and is printed with %v still prints the
// raw environment: keep options in exported fields, or print their fields.
func (o RunOptions) Format(state fmt.State, verb rune) {
	type plain RunOptions // the same fields without this method
	safe := plain(o)
	safe.Env = redactEnv(o.Env)
	text := fmt.Sprintf(fmt.FormatString(state, verb), safe)
	if verb == 'v' && state.Flag('#') {
		text = strings.Replace(text, "runner.plain{", "runner.RunOptions{", 1)
	}
	_, _ = state.Write([]byte(text))
}

// redactEnv returns env with each value replaced by redactedValue, keeping
// the variable names. Nil stays nil, so %#v still tells nil from empty.
func redactEnv(env []string) []string {
	if env == nil {
		return nil
	}
	redacted := make([]string, len(env))
	for i, entry := range env {
		name, _, found := strings.Cut(entry, "=")
		if !found {
			redacted[i] = redactedValue
			continue
		}
		redacted[i] = name + "=" + redactedValue
	}
	return redacted
}
