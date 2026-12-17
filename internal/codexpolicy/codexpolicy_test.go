package codexpolicy

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestHardeningNeverPromptsAndKeepsCredentialsFromShellCommands(t *testing.T) {
	t.Parallel()
	args := HardeningOverrides()
	values := map[string]string{}
	for index := 0; index < len(args); index += 2 {
		if args[index] != "-c" {
			t.Fatalf("args = %v", args)
		}
		key, value, _ := strings.Cut(args[index+1], "=")
		values[key] = value
	}
	if values["approval_policy"] != `"never"` || values["shell_environment_policy.inherit"] != `"core"` {
		t.Fatalf("values = %v", values)
	}
	var patterns []string
	if err := json.Unmarshal([]byte(values["shell_environment_policy.exclude"]), &patterns); err != nil || strings.Join(patterns, ",") != strings.Join(CredentialPatterns, ",") {
		t.Fatalf("exclude = %v, %v", patterns, err)
	}
}
