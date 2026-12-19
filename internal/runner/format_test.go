package runner

import (
	"encoding/hex"
	"fmt"
	"strings"
	"testing"
)

// syntheticSecret stands in for a real token. Tests never read the real
// environment for this: the value only has to be recognisable.
const syntheticSecret = "synthetic-token-7f3a9c0d"

// assertNoSecret fails when text carries syntheticSecret in any form fmt
// can produce from a string: raw, quoted, or hex-encoded.
func assertNoSecret(t *testing.T, label, text string) {
	t.Helper()
	for _, form := range []string{syntheticSecret, hex.EncodeToString([]byte(syntheticSecret)), "7f3a9c0d"} {
		if strings.Contains(text, form) {
			t.Fatalf("%s printed the environment value: %q", label, text)
		}
	}
}

func TestRunOptionsPrintsEnvironmentNamesButNeverValuesInAnyVerb(t *testing.T) {
	t.Parallel()
	opts := RunOptions{
		CaptureCombined: true,
		Env:             []string{"SERVICE_API_KEY=" + syntheticSecret, "PATH=/usr/bin", "BARE" + syntheticSecret},
		DiscardStdout:   true,
	}
	type holder struct {
		Label string
		Opts  RunOptions
	}
	values := map[string]any{
		"value":   opts,
		"pointer": &opts,
		"slice":   []RunOptions{{}, opts},
		"struct":  holder{Label: "nested", Opts: opts},
		"map":     map[string]RunOptions{"call": opts},
	}
	for name, value := range values {
		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%X", "%30v"} {
			text := fmt.Sprintf(verb, value)
			assertNoSecret(t, name+" "+verb, text)
			if verb != "%x" && verb != "%X" && !strings.Contains(text, "SERVICE_API_KEY=<redacted>") {
				t.Fatalf("%s %s = %q, want the variable name kept", name, verb, text)
			}
		}
	}
	if text := fmt.Sprintf("%+v", opts); !strings.Contains(text, "CaptureCombined:true") || !strings.Contains(text, "DiscardStdout:true") || !strings.Contains(text, "PATH=<redacted>") {
		t.Fatalf("%%+v = %q, want every other field printed as usual", text)
	}
	if text := fmt.Sprintf("%#v", opts); !strings.HasPrefix(text, "runner.RunOptions{") {
		t.Fatalf("%%#v = %q, want the options type named", text)
	}
	if text := fmt.Sprintf("%#v", RunOptions{}); !strings.Contains(text, "Env:[]string(nil)") {
		t.Fatalf("%%#v of zero options = %q, want a nil environment shown as nil", text)
	}
	if fmt.Sprint(opts.Env[0]) != "SERVICE_API_KEY="+syntheticSecret {
		t.Fatal("formatting redacted the caller's own environment slice")
	}
}
